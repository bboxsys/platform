package admin

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routesNotDocumented are the /api/v1 routes openapi.json does not
// describe: the document itself. Do not add to it: document a new route.
//
// The assistant relay, /api/v1/ai/services/{service}/{path}, is not on the
// list because the walk never sees it: it is registered without a method
// and passes any request to a product's conversation routes, so it is not
// one operation to describe.
var routesNotDocumented = map[string]bool{
	"GET /api/v1/openapi.json": true,
}

// routesRetired are routed only to answer 410 and are not in openapi.json:
// the GET authorize forms, retired in platform v0.41.0 for their POST.
var routesRetired = map[string]bool{
	"GET /api/v1/oauth/google/authorize": true,
	"GET /api/v1/oidc/{slug}/authorize":  true,
}

// TestOpenAPIDocumentsRoutes checks the router's /api/v1 routes, with the
// assistant's (StartAI) and the assistant gateway's
// (MountAssistantGateway), against admin/openapi.json: every route outside
// routesNotDocumented and routesRetired is documented, a retired one is
// routed and not documented, and the agent and secret routes are both
// routed and documented.
func TestOpenAPIDocumentsRoutes(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminServer.AddHandlers()
	require.NoError(t, adminServer.StartAI(AIOptions{Dir: t.TempDir()}))
	adminServer.MountAssistantGateway(AssistantGatewayOptions{})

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
		if !routesNotDocumented[r] && !routesRetired[r] {
			assert.True(t, documented[r], "%s is routed but not in openapi.json", r)
		}
	}
	for r := range routesRetired {
		assert.True(t, routed[r], "%s is not routed: it answers 410", r)
		assert.False(t, documented[r], "%s is retired and still in openapi.json", r)
	}
	for _, r := range []string{
		"GET /api/v1/managed-agents",
		"GET /api/v1/pairing-tokens", "POST /api/v1/pairing-tokens", "DELETE /api/v1/pairing-tokens/{id}",
		"POST /api/v1/agents/pair", "POST /api/v1/agents/signin", "POST /api/v1/agents/renew",
		"GET /api/v1/agents/me/secrets", "GET /api/v1/agents/me/config", "POST /api/v1/agents/me/status",
		"GET /api/v1/secrets", "GET /api/v1/secrets/{name}", "PUT /api/v1/secrets/{name}", "DELETE /api/v1/secrets/{name}",
		"GET /api/v1/secrets/{name}/value", "GET /api/v1/secrets/{name}/audit",
		"PUT /api/v1/secrets/{name}/grants/{identity}", "DELETE /api/v1/secrets/{name}/grants/{identity}",
		"GET /api/v1/nodes/pairing-tokens", "POST /api/v1/nodes/pairing-tokens", "DELETE /api/v1/nodes/pairing-tokens/{id}",
		"GET /api/v1/nodes", "GET /api/v1/nodes/{name}", "DELETE /api/v1/nodes/{name}", "POST /api/v1/nodes/pair",
		// The processes beside the admin server (docs/INSTALLATION.md).
		"GET /api/v1/services/processes", "GET /api/v1/services/pairing-tokens", "POST /api/v1/services/pairing-tokens",
		"DELETE /api/v1/services/pairing-tokens/{id}", "POST /api/v1/services/pair", "POST /api/v1/services/signin",
		"POST /api/v1/services/renew", "POST /api/v1/services/me/status", "POST /api/v1/identities/resolve",
		"PUT /api/v1/managed-agents/{account}/{name}", "DELETE /api/v1/managed-agents/{account}/{name}",
		"GET /api/v1/managed-agents/removals", "GET /api/v1/ai/upstream-keys/{name}", "PUT /api/v1/ai/upstream-keys/{name}", "POST /api/v1/ai/usage/records",
		"GET /api/v1/users/me/step-up", "POST /api/v1/users/me/step-up", "POST /api/v1/service-tokens",
		// The assistant's routes.
		"POST /api/v1/ai/credentials/models", "PATCH /api/v1/ai/sessions/{id}", "GET /api/v1/ai/services",
		// Credentials files and the invitation token in the body.
		"POST /api/v1/users/me/credentials", "POST /api/v1/services/{id}/credentials",
		"POST /api/v1/invitations/lookup", "POST /api/v1/invitations/redeem",
		"POST /api/v1/oauth/google/authorize", "POST /api/v1/oidc/{slug}/authorize",
		"GET /api/v1/invitations/{invitation}", "POST /api/v1/invitations/{invitation}/accept", "DELETE /api/v1/invitations/{invitation}",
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
		{"GET", "/api/v1/oidc/config"}, {"GET", "/api/v1/oidc/connection"}, {"PUT", "/api/v1/oidc/connection"},
		{"GET", "/api/v1/servicecredentials/a/b"}, {"POST", "/api/v1/agents/me/status"},
		{"POST", "/api/v1/services/pair"}, {"POST", "/api/v1/services/signin"}, {"POST", "/api/v1/services/renew"},
		{"POST", "/api/v1/services/pairing-tokens"}, {"POST", "/api/v1/identities/resolve"},
		{"PUT", "/api/v1/managed-agents/a/b"}, {"DELETE", "/api/v1/managed-agents/a/b"},
		{"GET", "/api/v1/managed-agents/removals"},
		{"GET", "/api/v1/ai/upstream-keys/a"}, {"PUT", "/api/v1/ai/upstream-keys/a"}, {"POST", "/api/v1/ai/usage/records"},
		{"GET", "/api/v1/users/me/step-up"}, {"POST", "/api/v1/users/me/step-up"}, {"POST", "/api/v1/service-tokens"},
	} {
		assert.False(t, include(c.method, c.path), "%s %s", c.method, c.path)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/secrets"}, {"GET", "/api/v1/managed-agents"}, {"GET", "/api/v1/secrets/db/audit"},
	} {
		assert.True(t, include(c.method, c.path), "%s %s", c.method, c.path)
	}
}

// TestDeniedReadsAreMarkedNotReadOnly: every GET or HEAD of the
// document that the assistant is never offered, by a path of
// aiDeniedRoutes or by the aiDeniedTag, carries x-ai-read-only: false, so
// a client that runs only reads (the console's API page, a generated
// tool) does not send it either.
func TestDeniedReadsAreMarkedNotReadOnly(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(openapiSpec, &doc))
	var unmarked []string
	denied := 0
	for path, item := range doc.Paths {
		for method, raw := range item {
			m := strings.ToUpper(method)
			if (m != http.MethodGet && m != http.MethodHead) || include(m, path) {
				continue
			}
			denied++
			var op struct {
				ID       string `json:"operationId"`
				ReadOnly *bool  `json:"x-ai-read-only"`
			}
			require.NoError(t, json.Unmarshal(raw, &op), "%s %s", m, path)
			if op.ReadOnly == nil || *op.ReadOnly {
				unmarked = append(unmarked, m+" "+path+" ("+op.ID+")")
			}
		}
	}
	sort.Strings(unmarked)
	assert.Empty(t, unmarked, "denied to the assistant and not marked x-ai-read-only: false")
	assert.GreaterOrEqual(t, denied, 16, "the denied reads found")
}
