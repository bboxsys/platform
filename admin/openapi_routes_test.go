package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routesNotDocumented are the /api/v1 routes openapi.json does not
// describe: placeholders that answer 501, the document itself, and older
// routes not yet written up. Do not add to it: document a new route.
var routesNotDocumented = map[string]bool{
	"PUT /api/v1/accounts/{accountID}": true, "GET /api/v1/accounts/{accountID}": true,
	"PUT /api/v1/accounts": true, "DELETE /api/v1/accounts": true,
	"PUT /api/v1/admin": true, "DELETE /api/v1/admin": true,
	"GET /api/v1/register": true, "GET /api/v1/openapi.json": true,
	"PUT /api/v1/users": true, "PUT /api/v1/users/{userID}": true, "DELETE /api/v1/users/{id}": true,
	"GET /api/v1/users/{userID}/token": true, "PUT /api/v1/users/{userID}/token": true, "DELETE /api/v1/users/{userID}/token": true,
	"PUT /api/v1/serviceendpoints/{endpointURL}": true,
	"GET /api/v1/oidc/config":                    true, "GET /api/v1/oidc/connection": true, "PUT /api/v1/oidc/connection": true,
	"DELETE /api/v1/oidc/connection": true, "GET /api/v1/oidc/{slug}/authorize": true, "GET /api/v1/oidc/{slug}/callback": true,
}

// TestOpenAPIDocumentsRoutes checks the router's /api/v1 routes against
// admin/openapi.json: every route outside routesNotDocumented is
// documented, and the agent and secret routes are both routed and
// documented.
func TestOpenAPIDocumentsRoutes(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminServer.AddHandlers()

	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(openapiSpec, &spec))
	documented := map[string]bool{}
	for p, item := range spec.Paths {
		for m := range item {
			documented[strings.ToUpper(m)+" "+p] = true
		}
	}
	routed := map[string]bool{}
	require.NoError(t, adminServer.Router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || !strings.HasPrefix(tpl, "/api/v1/") {
			return nil
		}
		methods, err := route.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			routed[m+" "+tpl] = true
		}
		return nil
	}))
	for r := range routed {
		if !routesNotDocumented[r] {
			assert.True(t, documented[r], "%s is routed but not in openapi.json", r)
		}
	}
	for _, r := range []string{
		"GET /api/v1/managed-agents",
		"GET /api/v1/pairing-tokens", "POST /api/v1/pairing-tokens", "DELETE /api/v1/pairing-tokens/{id}",
		"POST /api/v1/agents/pair", "POST /api/v1/agents/signin", "POST /api/v1/agents/renew",
		"GET /api/v1/agents/me/secrets",
		"GET /api/v1/secrets", "GET /api/v1/secrets/{name}", "PUT /api/v1/secrets/{name}", "DELETE /api/v1/secrets/{name}",
		"GET /api/v1/secrets/{name}/value", "GET /api/v1/secrets/{name}/audit",
		"PUT /api/v1/secrets/{name}/grants/{identity}", "DELETE /api/v1/secrets/{name}/grants/{identity}",
		"GET /api/v1/nodes/pairing-tokens", "POST /api/v1/nodes/pairing-tokens", "DELETE /api/v1/nodes/pairing-tokens/{id}",
		"GET /api/v1/nodes", "GET /api/v1/nodes/{name}", "DELETE /api/v1/nodes/{name}", "POST /api/v1/nodes/pair",
	} {
		assert.True(t, routed[r], "%s is not routed", r)
		assert.True(t, documented[r], "%s is not in openapi.json", r)
	}
}

// TestAssistantNeverHandlesAgentCredentials keeps the routes that mint
// agent credentials, pairing tokens or carry secret values out of the
// assistant's tools (they are tagged Auth).
func TestAssistantNeverHandlesAgentCredentials(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/agents/pair"}, {"POST", "/api/v1/agents/signin"}, {"POST", "/api/v1/agents/renew"},
		{"POST", "/api/v1/pairing-tokens"}, {"GET", "/api/v1/secrets/db/value"}, {"PUT", "/api/v1/secrets/db"},
		{"POST", "/api/v1/nodes/pair"}, {"POST", "/api/v1/nodes/pairing-tokens"},
	} {
		assert.False(t, include(c.method, c.path), "%s %s", c.method, c.path)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/secrets"}, {"GET", "/api/v1/managed-agents"}, {"GET", "/api/v1/secrets/db/audit"},
	} {
		assert.True(t, include(c.method, c.path), "%s %s", c.method, c.path)
	}
}
