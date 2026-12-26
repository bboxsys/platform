package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatewayAnswer is the Messages stream the stand-in gateway answers.
var gatewayAnswer = strings.Join([]string{
	"event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"output_tokens":1}}}`,
	"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Through "}}`,
	"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"the gateway."}}`,
	"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}`,
	"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":6}}`,
	"event: message_stop\ndata: " + `{"type":"message_stop"}`,
}, "\n\n") + "\n\n"

// standInGateway is an HTTPS server that answers POST /v1/messages as the
// model gateway would, after checking the bearer against the admin
// account the way the gateway's Bearer middleware does. With a key
// (newKeyedStandInGateway) it stands for the gateway of another deployment
// instead: the bearer must be that gateway key, and GET /v1/models lists
// the aliases.
type standInGateway struct {
	srv        *httptest.Server
	accountKey string
	mu         sync.Mutex
	key        string
	aliases    []instance.GatewayAlias
	listings   int
	bearers    []string
	subjects   []string
	models     []string
	problems   []string
}

func newStandInGateway(t *testing.T, accountKey string) *standInGateway {
	t.Helper()
	g := &standInGateway{accountKey: accountKey}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.key != "" && r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			g.listings++
			if r.Header.Get("Authorization") != "Bearer "+g.key {
				g.problems = append(g.problems, "listing bearer refused")
				http.Error(w, `{"error":{"message":"no"}}`, http.StatusUnauthorized)
				return
			}
			data := []map[string]string{}
			for _, a := range g.aliases {
				data = append(data, map[string]string{"id": a.Name, "object": "model", "owned_by": "gateway", "type": a.Type, "model": a.Name})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			g.problems = append(g.problems, r.Method+" "+r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Api-Key") != "" {
			g.problems = append(g.problems, "x-api-key sent")
		}
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		subject := ""
		if g.key != "" {
			ok = ok && bearer == g.key
		} else if claims, err := user.ValidateUserToken(bearer, g.accountKey); err != nil {
			ok = false
		} else {
			subject = claims.Subject
		}
		if !ok {
			g.problems = append(g.problems, "bearer refused")
			http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"no"}}`, http.StatusUnauthorized)
			return
		}
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		if !body.Stream {
			g.problems = append(g.problems, "not streamed")
		}
		g.bearers = append(g.bearers, bearer)
		g.subjects = append(g.subjects, subject)
		g.models = append(g.models, body.Model)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, gatewayAnswer)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// newKeyedStandInGateway is the stand-in for another deployment's gateway,
// which takes key as the bearer and lists aliases.
func newKeyedStandInGateway(t *testing.T, key string, aliases ...instance.GatewayAlias) *standInGateway {
	t.Helper()
	g := newStandInGateway(t, "")
	g.mu.Lock()
	g.key, g.aliases = key, aliases
	g.mu.Unlock()
	return g
}

// listed is how often the aliases were asked for.
func (g *standInGateway) listed() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listings
}

// logCapture records every log entry the admin's logger emits.
type logCapture struct {
	mu      sync.Mutex
	entries []string
}

func (c *logCapture) PublishRaw(_ string, data []byte) error {
	c.mu.Lock()
	c.entries = append(c.entries, string(data))
	c.mu.Unlock()
	return nil
}

func (c *logCapture) IsConnected() bool { return true }

func (c *logCapture) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.entries, "\n")
}

// TestAIThroughModelGateway runs the admin's assistant against a stand-in
// for the model gateway: the model call reaches {URL}/messages with a
// bearer minted for the assistant's own service identity and the alias as
// the model, the stream reaches the caller, no vault credential is needed,
// the usage record names the gateway and carries no cost, and no log line
// carries the bearer or the identity's seed.
func TestAIThroughModelGateway(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	logs := &logCapture{}
	adminServer.Logger.AttachPublisher(logs, "admin_server", 0)
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})
	require.NoError(t, adminServer.InitAIUsageStore(t.TempDir()+"/ai_usage.db", 0))

	adminAccount := adminServer.AdminAccountID()
	accountKey, err := adminServer.Store().GetAccountPublicKey(adminAccount)
	require.NoError(t, err)
	gw := newStandInGateway(t, accountKey)

	identity, err := adminServer.AIGatewayIdentity()
	require.NoError(t, err)
	require.NotEmpty(t, identity)
	again, err := adminServer.AIGatewayIdentity()
	require.NoError(t, err)
	assert.Equal(t, identity, again, "one identity, made once")
	services, err := adminServer.Store().GetServices(adminAccount)
	require.NoError(t, err)
	var seed string
	n := 0
	for _, s := range *services {
		if s.Name == AIServiceName {
			n++
			seed = s.Seed
			assert.Equal(t, identity, s.PublicKey)
		}
	}
	require.Equal(t, 1, n, "a service identity of the admin account")

	const alias = "claude-opus-5-5"
	require.NoError(t, adminServer.StartAI(AIOptions{
		Dir:          t.TempDir(),
		ModelGateway: &instance.ModelGateway{URL: gw.srv.URL + "/v1", Alias: alias, HTTPClient: gw.srv.Client()},
	}))
	_, started := adminServer.aiStarted()
	require.NotNil(t, started.ModelGateway.Token, "the admin's own token source is filled in")

	do := func(method, target, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tenantAdmin, method, target, body, nil))
		return rr
	}

	rr := do(http.MethodGet, "/api/v1/ai/status", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var st ai.Status
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
	assert.True(t, st.Enabled, "no vault credential is needed")
	require.NotNil(t, st.Model)
	assert.Equal(t, ai.CredentialRef{Name: alias, Provider: ai.ProviderGateway, Model: alias, Kind: ai.ProviderAnthropic}, *st.Model)
	assert.Len(t, st.Models, 1)

	rr = do(http.MethodPost, "/api/v1/ai/sessions", `{"title":"gw"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var session ai.Session
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
	assert.Equal(t, ai.ProviderAnthropic, session.Provider, "the wire format is the Messages API")
	assert.Equal(t, alias, session.Model)

	for i := 0; i < 2; i++ {
		rr = do(http.MethodPost, "/api/v1/ai/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		events := parseAISSE(t, rr.Body.String())
		assert.Equal(t, []string{"text", "text", "usage", "done"}, aiEventTypes(events))
		assert.Equal(t, "Through ", events[0].Text)
		assert.Equal(t, "the gateway.", events[1].Text)
	}

	gw.mu.Lock()
	assert.Empty(t, gw.problems)
	require.Len(t, gw.bearers, 2)
	assert.Equal(t, []string{identity, identity}, gw.subjects, "the assistant calls as its own identity, whoever asks")
	assert.Equal(t, []string{alias, alias}, gw.models)
	assert.Equal(t, gw.bearers[0], gw.bearers[1], "the bearer is reused while it is fresh")
	bearer := gw.bearers[0]
	gw.mu.Unlock()
	claims, err := jwt.DecodeUserClaims(bearer)
	require.NoError(t, err)
	assert.Equal(t, accountKey, claims.Issuer)
	assert.InDelta(t, time.Now().Add(ServiceJWTLifetime).Unix(), claims.Expires, 60, "a bearer that expires")

	// The model list builds a provider from what the caller sends; the
	// gateway's, which would send the assistant's bearer, is not offered.
	elsewhere := newStandInGateway(t, accountKey)
	rr = do(http.MethodPost, "/api/v1/ai/credentials/models", `{"provider":"gateway","endpoint":"`+elsewhere.srv.URL+`/v1"}`)
	assert.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	elsewhere.mu.Lock()
	assert.Empty(t, elsewhere.bearers)
	assert.Empty(t, elsewhere.problems, "nothing reached another endpoint")
	elsewhere.mu.Unlock()

	recs, err := adminServer.AIInstance().Usage().Records(context.Background(), time.Time{}, 10)
	require.NoError(t, err)
	require.Len(t, recs, 2)
	for _, r := range recs {
		assert.Equal(t, ai.ProviderGateway, r.Provider)
		assert.Equal(t, alias, r.Alias)
		assert.Equal(t, alias, r.Model)
		assert.Empty(t, r.Credential)
		assert.Zero(t, r.Usage.CostMicros, "the gateway records the cost")
		assert.Equal(t, int64(40), r.Usage.InputTokens)
		assert.Equal(t, tenantAdmin.user.PublicKey, r.UserID, "the record keeps who asked")
	}

	// Log entries are published asynchronously; the start line shows the
	// capture works.
	require.Eventually(t, func() bool { return strings.Contains(logs.all(), "assistant started") }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	all := logs.all()
	assert.NotContains(t, all, bearer)
	assert.NotContains(t, all, seed)
}

// TestAIGatewayTokenIsTheSessions: the assistant's bearer is its
// identity's ServiceSession JWT, the same on every call, valid and of that
// identity; the session closes with the server.
func TestAIGatewayTokenIsTheSessions(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	accountKey, err := adminServer.Store().GetAccountPublicKey(adminServer.AdminAccountID())
	require.NoError(t, err)
	identity, err := adminServer.AIGatewayIdentity()
	require.NoError(t, err)

	ctx := context.Background()
	first, err := adminServer.aiGatewayToken(ctx)
	require.NoError(t, err)
	same, err := adminServer.aiGatewayToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, first, same, "one session, its current JWT")
	claims, err := user.ValidateUserToken(first, accountKey)
	require.NoError(t, err)
	assert.Equal(t, identity, claims.Subject)
	assert.InDelta(t, time.Now().Add(ServiceJWTLifetime).Unix(), claims.Expires, 60)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = adminServer.aiGatewayToken(cancelled)
	assert.Error(t, err)

	adminServer.closeAISession()
	adminServer.aiSessionMu.Lock()
	assert.Nil(t, adminServer.aiSession)
	adminServer.aiSessionMu.Unlock()
}

// TestAIGatewayOptions checks that a ModelGateway the instance cannot use
// fails the start, naming the field and not its value.
func TestAIGatewayOptions(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminServer.AddHandlers()
	err := adminServer.StartAI(AIOptions{Dir: t.TempDir(), ModelGateway: &instance.ModelGateway{URL: "https://gateway.example.com/v1"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ModelGateway.Alias")
	err = adminServer.StartAI(AIOptions{Dir: t.TempDir(), ModelGateway: &instance.ModelGateway{URL: "https://gateway.example.com/secret-path", Alias: "a"}})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-path")
	assert.Nil(t, adminServer.AI())
}
