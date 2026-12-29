package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyRefusedToo are the operations that refuse an API key although the table
// calls them Bearer: they are registered with BearerSession inside Bearer,
// and the table has one wrapper for a line, the one that decides the level.
var keyRefusedToo = map[string]bool{"POST /api/v1/oauth/accounts": true}

// TestTheConsolesOperationsTable checks admin/ui/src/lib/adminOperations.json,
// what the console says each operation of the admin requires, against the
// router itself. Every /api/v1 route is called as a viewer, a user, an
// account administrator and a super administrator, and answers 403 to
// exactly those the table refuses (operationNeed in access.ts, repeated
// here). Without a bearer every route but an open one answers 401, and an
// API key of a user is refused for being one where the table says
// BearerSession or BasicOrBearer (and keyRefusedToo) and nowhere else a user
// may go. A route with no line fails, and a line with no route.
//
// The assistant relay (routesNotDocumented) is no operation and has no line.
func TestTheConsolesOperationsTable(t *testing.T) {
	raw, err := os.ReadFile("ui/src/lib/adminOperations.json")
	require.NoError(t, err)
	var table struct {
		Wrappers map[string]string `json:"wrappers"`
		Handlers map[string]string `json:"handlers"`
	}
	require.NoError(t, json.Unmarshal(raw, &table))
	require.NotEmpty(t, table.Wrappers)
	need := func(operation string) string {
		if n, ok := table.Handlers[operation]; ok {
			return n
		}
		switch table.Wrappers[operation] {
		case "RequireSuperAdmin":
			return "superAdministrator"
		case "RequireAdmin":
			return "administrator"
		case "RequireCapability":
			return "service"
		case "Bearer":
			method, _, _ := strings.Cut(operation, " ")
			if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				return "signedIn"
			}
			return "write"
		case "open", "Basic", "BasicOrBearer", "BearerViewer", "BearerSession":
			return "signedIn"
		}
		t.Errorf("%s: %q is no wrapper", operation, table.Wrappers[operation])
		return ""
	}
	// "agent" is a route an agent calls for itself, "service" one a service
	// of the installation does: every user is refused.
	levels := []string{"signedIn", "write", "administrator", "superAdministrator", "agent", "service"}
	for operation := range table.Handlers {
		assert.Equal(t, "Bearer", table.Wrappers[operation], operation+": a handler's line is for a Bearer route")
	}

	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	// What a host turns on, so that no 403 is for a feature that is off.
	as.oauthConfig = &OAuthConfig{AllowSelfServiceAccounts: true}
	require.NoError(t, as.EnableTelegram(TelegramOptions{MayLink: func(*user.User) bool { return true }}))
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir()}))
	as.MountAssistantGateway(AssistantGatewayOptions{})
	tenant := makeAccount(t, as, "tenant-table")
	as.auth.AddTrustedAccount(tenant)
	callers := []struct {
		level, account string
		user           tokenTestUser
	}{
		{"signedIn", tenant, makeTokenTestUser(t, as, tenant, "viewer@example.com", []string{user.RoleViewer})},
		{"write", tenant, makeTokenTestUser(t, as, tenant, "member@example.com", []string{user.RoleUser})},
		{"administrator", tenant, makeTokenTestUser(t, as, tenant, "admin@example.com", []string{user.RoleAdministrator})},
		{"superAdministrator", as.AdminAccountID(), makeTokenTestUser(t, as, as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})},
	}
	keyHolder := makeTokenTestUser(t, as, tenant, "holder@example.com", []string{user.RoleUser})
	_, key, err := as.Store().addAPIKey(apiKeyRecord{Account: tenant, PublicKey: keyHolder.user.PublicKey, Kind: IdentityKindUser, Identity: keyHolder.user.ID, Name: "table"}, 0)
	require.NoError(t, err)

	var operations []string
	routed := map[string]bool{}
	require.NoError(t, as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		template, err := r.GetPathTemplate()
		if err != nil {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			// A route for any method: the table lists the one it documents.
			for operation := range table.Wrappers {
				if m, path, _ := strings.Cut(operation, " "); path == template {
					methods = append(methods, m)
				}
			}
		}
		for _, m := range methods {
			operation := m + " " + template
			_, listed := table.Wrappers[operation]
			if routed[operation] || (!listed && !strings.HasPrefix(template, "/api/v1/")) || routesNotDocumented[operation] || routesRetired[operation] {
				continue
			}
			routed[operation] = true
			if !listed {
				t.Errorf("%s has no line in admin/ui/src/lib/adminOperations.json", operation)
				continue
			}
			operations = append(operations, operation)
		}
		return nil
	}))
	for operation := range table.Wrappers {
		assert.True(t, routed[operation], "%s has a line and no route", operation)
	}
	assert.Greater(t, len(operations), 150)
	// The last ends the callers' own sessions.
	const last = "POST /api/v1/users/me/revoke-sessions"
	sort.Slice(operations, func(i, j int) bool {
		if (operations[i] == last) != (operations[j] == last) {
			return operations[j] == last
		}
		return operations[i] < operations[j]
	})

	call := func(operation, account, bearer string) *httptest.ResponseRecorder {
		method, template, _ := strings.Cut(operation, " ")
		if operation == "POST /api/v1/accounts/{accountID}/users/{userID}/unlock" {
			// The account is in the path: an administrator's is its own.
			template = strings.Replace(template, "{accountID}", account, 1)
		}
		r := httptest.NewRequest(method, pathVar.ReplaceAllString(template, "x"), nil)
		if account != "" {
			r.Header.Set("X-Blackbox-AccountID", account)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		rr := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { defer close(done); as.Router.ServeHTTP(rr, r) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not answer", operation)
		}
		return rr
	}
	refusals := 0
	for _, operation := range operations {
		wrapper := table.Wrappers[operation]
		required := slices.Index(levels, need(operation))
		require.GreaterOrEqual(t, required, 0, operation)
		if wrapper != "open" {
			assert.Equal(t, http.StatusUnauthorized, call(operation, tenant, "").Code, operation+" without a bearer")
		}
		if required <= 1 {
			refused := strings.Contains(call(operation, tenant, key).Body.String(), "a sign-in is required")
			assert.Equal(t, wrapper == "BearerSession" || wrapper == "BasicOrBearer" || keyRefusedToo[operation], refused, operation+" with an API key")
		}
		for _, c := range callers {
			rr := call(operation, c.account, c.user.bearer)
			body := strings.TrimSpace(rr.Body.String())
			refused := slices.Index(levels, c.level) < required
			if refused {
				refusals++
			}
			assert.Equal(t, refused, rr.Code == http.StatusForbidden, "%s as %s, which the table says needs %s: %d %s", operation, c.level, need(operation), rr.Code, body)
			if wrapper != "open" && wrapper != "Basic" && wrapper != "BasicOrBearer" {
				assert.NotEqual(t, http.StatusUnauthorized, rr.Code, operation+" as "+c.level)
			}
		}
	}
	assert.Greater(t, refusals, 200)
}
