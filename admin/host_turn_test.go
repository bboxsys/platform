package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/apitool"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserToken(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	member := makeTokenTestUser(t, adminServer, tenant, "member@tenant.local", []string{user.RoleUser, user.RoleAdministrator})
	accountKey, err := adminServer.Store().GetAccountPublicKey(tenant)
	require.NoError(t, err)

	before, err := adminServer.Store().GetUserByID(tenant, member.user.ID)
	require.NoError(t, err)
	beforeActivity, beforeErr := adminServer.Store().GetActivity(tenant, member.user.ID)

	start := time.Now()
	token, err := adminServer.UserToken(tenant, member.user.ID, 10*time.Minute)
	require.NoError(t, err)

	t.Run("claims", func(t *testing.T) {
		claims, err := user.ValidateUserToken(token, accountKey)
		require.NoError(t, err, "signed and issued by the account")
		assert.Equal(t, before.PublicKey, claims.Subject)
		assert.Equal(t, accountKey, claims.Issuer)
		for _, role := range []string{user.RoleUser, user.RoleAdministrator} {
			assert.True(t, claims.Tags.Contains(role), "role %s", role)
		}
		exp := time.Unix(claims.Expires, 0)
		assert.WithinDuration(t, start.Add(10*time.Minute), exp, 5*time.Second)
	})

	t.Run("authenticates like a sign-in's", func(t *testing.T) {
		rr := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tokenTestUser{user: member.user, bearer: token}, http.MethodGet, "/api/v1/roles", "", nil))
		assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	})

	t.Run("writes nothing", func(t *testing.T) {
		after, err := adminServer.Store().GetUserByID(tenant, member.user.ID)
		require.NoError(t, err)
		assert.Equal(t, before, after, "the stored user is unchanged")
		afterActivity, afterErr := adminServer.Store().GetActivity(tenant, member.user.ID)
		assert.Equal(t, beforeErr == nil, afterErr == nil)
		assert.Equal(t, beforeActivity, afterActivity, "no activity or login count")
		// Two tokens are two tokens: the claims read are not shared.
		again, err := adminServer.UserToken(tenant, member.user.ID, time.Minute)
		require.NoError(t, err)
		assert.NotEqual(t, token, again)
	})

	t.Run("refusals", func(t *testing.T) {
		cases := []struct {
			name            string
			account, userID string
			ttl             time.Duration
			wantTTL         bool
		}{
			{"zero ttl", tenant, member.user.ID, 0, true},
			{"negative ttl", tenant, member.user.ID, -time.Minute, true},
			{"ttl over an hour", tenant, member.user.ID, time.Hour + time.Nanosecond, true},
			{"unknown user", tenant, tenant + ":nobody@tenant.local", time.Minute, false},
			{"empty user", tenant, "", time.Minute, false},
			{"user of another account", adminServer.AdminAccountID(), member.user.ID, time.Minute, false},
			{"unknown account", "ANOSUCHACCOUNT", member.user.ID, time.Minute, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tok, err := adminServer.UserToken(tc.account, tc.userID, tc.ttl)
				require.Error(t, err)
				assert.Empty(t, tok)
				assert.Equal(t, tc.wantTTL, err == ErrUserTokenTTL, err.Error())
			})
		}
		tok, err := adminServer.UserToken(tenant, member.user.ID, MaxUserTokenTTL)
		require.NoError(t, err, "an hour is allowed")
		assert.NotEmpty(t, tok)
	})
}

// TestTurnThroughTheAdminAssistant runs ai.Service.Turn on the admin's own
// assistant as a host would: as a user, with a token from UserToken, an
// approval hook that shows each write with apitool.Describe on the tools
// exactly as the assistant holds them, and a Tools rewrite.
func TestTurnThroughTheAdminAssistant(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})
	provider := &aiFakeProvider{}
	factory := func(ai.Credential) (ai.Provider, error) { return provider, nil }
	require.NoError(t, adminServer.StartAI(AIOptions{
		Dir:       t.TempDir(),
		Providers: map[string]ai.ProviderFactory{ai.ProviderAnthropic: factory},
		Charts:    true,
		// AllowWrites is ignored by a turn with Approve.
		AllowWrites: true,
	}))
	rr := httptest.NewRecorder()
	adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tenantAdmin, http.MethodPost, "/api/v1/accounts/me/apitokens",
		`{"name":"claude","type":"bearer","token":"sk-test-key","metadata":{"resource_type":"ai_model","tags":{"ai_provider":"anthropic","ai_model":"claude-test"}}}`, nil))
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())

	token, err := adminServer.UserToken(tenant, tenantAdmin.user.ID, 5*time.Minute)
	require.NoError(t, err)
	caller := ai.Caller{AccountID: tenant, UserID: tenantAdmin.user.PublicKey, Bearer: token}

	// Describe on the tool set the instance builds for a run.
	tools, err := adminServer.AIInstance().Tools(ai.WithCaller(context.Background(), caller), caller)
	require.NoError(t, err)
	byName := map[string]ai.Tool{}
	for _, tool := range tools {
		byName[tool.Name()] = tool
	}
	describeCases := []struct {
		tool, input string
		want        *apitool.Request
	}{
		{"admin_get_user", `{"userID":"a b:c"}`, &apitool.Request{Method: "GET", Path: "/api/v1/users/a%20b:c"}},
		// A path parameter is one segment: a slash is refused.
		{"admin_get_user", `{"userID":"a b/c"}`, nil},
		{"admin_delete_user", `{"userID":"x"}`, &apitool.Request{Method: "DELETE", Path: "/api/v1/users/x"}},
		{"admin_api_request", `{"method":"post","path":"/api/v1/roles","query":{"a":"1"},"body":{"x":1}}`,
			&apitool.Request{Method: "POST", Path: "/api/v1/roles", Query: url.Values{"a": {"1"}}, Body: json.RawMessage(`{"x":1}`)}},
		{"admin_api_request", `{"method":"GET","path":"/api/v1/users/U1/token"}`, nil},
		{"admin_api_request", `{"method":"GET","path":"/api/v1/ai/status"}`, nil},
		{"admin_get_user", `{}`, nil},
		{"memory", `{"command":"view","path":"/memories"}`, nil},
	}
	for _, tc := range describeCases {
		tool := byName[tc.tool]
		require.NotNil(t, tool, tc.tool)
		got, ok := apitool.Describe(tool, json.RawMessage(tc.input))
		if tc.want == nil {
			assert.False(t, ok, "%s %s: %+v", tc.tool, tc.input, got)
			continue
		}
		if assert.True(t, ok, "%s %s", tc.tool, tc.input) {
			assert.Equal(t, *tc.want, got, tc.tool)
		}
	}

	// A turn: a read runs without asking, two writes are shown and refused.
	var mu sync.Mutex
	var shown []apitool.Request
	var offered []string
	provider.script(
		aiFakeStep{text: "Looking", calls: []ai.ToolCall{aiCall("r1", "admin_list_roles", `{}`)}},
		aiFakeStep{calls: []ai.ToolCall{aiCall("w1", "admin_create_user", `{"body":{"email":"new@tenant.local"}}`)}},
		aiFakeStep{calls: []ai.ToolCall{aiCall("w2", "admin_api_request", `{"method":"DELETE","path":"/api/v1/users/x"}`)}},
		aiFakeStep{text: "I did not change anything."},
	)
	var results []ai.ToolResult
	res, err := adminServer.AI().Turn(context.Background(), caller, ai.TurnRequest{
		Prompt:       "add a user",
		Plain:        true,
		Instructions: []string{"Answer in plain text for a chat."},
		Tools: func(tools []ai.Tool) []ai.Tool {
			for _, t := range tools {
				offered = append(offered, t.Name())
			}
			return tools
		},
		Approve: func(_ context.Context, call ai.ToolCall, tool ai.Tool) bool {
			req, ok := apitool.Describe(tool, call.Input)
			require.True(t, ok, call.Name)
			mu.Lock()
			shown = append(shown, req)
			mu.Unlock()
			return false
		},
		Emit: func(e ai.Event) {
			if e.Type == ai.EventToolResult {
				results = append(results, *e.Result)
			}
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "I did not change anything.", res.Text)
	assert.Equal(t, 3, res.ToolCalls)
	assert.Empty(t, res.Error)
	assert.Contains(t, offered, "admin_list_roles")
	require.Len(t, shown, 2, "only the writes reach Approve")
	assert.Equal(t, apitool.Request{Method: "POST", Path: "/api/v1/users", Body: json.RawMessage(`{"email":"new@tenant.local"}`)}, shown[0])
	assert.Equal(t, apitool.Request{Method: "DELETE", Path: "/api/v1/users/x"}, shown[1])
	require.Len(t, results, 3)
	assert.False(t, results[0].Denied)
	assert.False(t, results[0].Result.IsError, "the UserToken bearer reads: %s", results[0].Result.Content)
	assert.True(t, results[1].Denied)
	assert.True(t, results[2].Denied)

	provider.mu.Lock()
	system := provider.inputs[0].System
	provider.mu.Unlock()
	assert.NotContains(t, system, "echarts", "Plain leaves the chart guidance off")
	assert.True(t, strings.HasSuffix(system, "Answer in plain text for a chat.\n"), system)

	// The turn is an ordinary session of the user.
	rr = httptest.NewRecorder()
	adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tenantAdmin, http.MethodGet, "/api/v1/ai/sessions/"+res.SessionID, "", nil))
	assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
}

// A write a host names in AIOptions.AllowWriteTools runs in the admin
// assistant though AllowWrites is off; one it does not name is refused, and
// a caller that reads only runs neither.
func TestTheAdminAssistantRunsTheWritesTheHostNames(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})
	var ran []string
	write := func(name string) ai.Tool {
		return ai.NewTool(name, name, nil, false, func(context.Context, json.RawMessage) (ai.Result, error) {
			ran = append(ran, name)
			return ai.Result{Content: "saved"}, nil
		})
	}
	provider := &aiFakeProvider{}
	require.NoError(t, adminServer.StartAI(AIOptions{
		Dir:       t.TempDir(),
		Providers: map[string]ai.ProviderFactory{ai.ProviderAnthropic: func(ai.Credential) (ai.Provider, error) { return provider, nil }},
		Tools: func(context.Context, ai.Caller) ([]ai.Tool, error) {
			return []ai.Tool{write("save_draft"), write("delete_all")}, nil
		},
		AllowWriteTools: []string{"save_draft"},
	}))
	rr := httptest.NewRecorder()
	adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tenantAdmin, http.MethodPost, "/api/v1/accounts/me/apitokens",
		`{"name":"claude","type":"bearer","token":"sk-test-key","metadata":{"resource_type":"ai_model","tags":{"ai_provider":"anthropic","ai_model":"claude-test"}}}`, nil))
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())

	for _, tc := range []struct {
		name     string
		readOnly bool
		want     []string
	}{
		{"a user", false, []string{"save_draft"}},
		{"a viewer", true, nil},
	} {
		ran = nil
		provider.script(
			aiFakeStep{calls: []ai.ToolCall{aiCall("w1", "save_draft", `{}`)}},
			aiFakeStep{calls: []ai.ToolCall{aiCall("w2", "delete_all", `{}`)}},
			aiFakeStep{text: "done"},
		)
		caller := ai.Caller{AccountID: tenant, UserID: tenantAdmin.user.PublicKey, ReadOnly: tc.readOnly}
		_, err := adminServer.AI().Turn(context.Background(), caller, ai.TurnRequest{Prompt: "go"})
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, ran, tc.name)
	}
}
