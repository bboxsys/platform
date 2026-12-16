package admin

import (
	"bytes"
	"io"
	"net/http"
	"net/url"

	"github.com/bboxsys/platform/ai/gateway"
	"github.com/gorilla/mux"
)

// The console's AI > Gateway page reads the model gateway through these
// routes, which proxy to the service endpoint of kind model_gateway
// (gateway.EndpointKind) with the caller's bearer and account headers, as
// the Queue page reads the queue. The gateway checks the token and its own
// administrator rule; the proxy adds no authority. Without a model_gateway
// endpoint they answer 503 {"error": "model gateway not configured"}, which
// the page shows as an empty state.

var gatewayTarget = proxyTarget{kind: gateway.EndpointKind, label: "model gateway", shield401: true}

// gatewayListPath forwards the paging parameters of a list route and
// nothing else.
func gatewayListPath(r *http.Request, path string) string {
	q := url.Values{}
	for _, k := range []string{"limit", "offset"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// GetGatewayUpstreams proxies GET /api/v1/ai/gateway/upstreams.
func (adminServer *AdminServer) GetGatewayUpstreams(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, gatewayListPath(r, "/api/v1/gateway/upstreams"), nil)
}

// GetGatewayAliases proxies GET /api/v1/ai/gateway/aliases.
func (adminServer *AdminServer) GetGatewayAliases(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, gatewayListPath(r, "/api/v1/gateway/aliases"), nil)
}

// GetGatewayGrants proxies GET /api/v1/ai/gateway/grants.
func (adminServer *AdminServer) GetGatewayGrants(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, gatewayListPath(r, "/api/v1/gateway/grants"), nil)
}

// PutGatewayGrant proxies PUT /api/v1/ai/gateway/grants/{identity}.
func (adminServer *AdminServer) PutGatewayGrant(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/grants/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyGatewayBody(w, r, http.MethodPut, path)
}

// proxyGatewayBody forwards a request with its JSON body (at most 1 MiB).
func (adminServer *AdminServer) proxyGatewayBody(w http.ResponseWriter, r *http.Request, method, path string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, `{"error":"the request body could not be read"}`, http.StatusBadRequest)
		return
	}
	adminServer.proxyEndpoint(w, r, gatewayTarget, method, path, bytes.NewReader(body))
}

// DeleteGatewayGrant proxies DELETE /api/v1/ai/gateway/grants/{identity}.
func (adminServer *AdminServer) DeleteGatewayGrant(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/grants/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}

// GetGatewayKeys proxies GET /api/v1/ai/gateway/keys: the caller's gateway
// keys, never their secrets.
func (adminServer *AdminServer) GetGatewayKeys(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, gatewayListPath(r, "/api/v1/gateway/keys"), nil)
}

// PostGatewayKey proxies POST /api/v1/ai/gateway/keys. The answer carries
// the new key once; it passes through and is not kept or logged.
func (adminServer *AdminServer) PostGatewayKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	adminServer.proxyGatewayBody(w, r, http.MethodPost, "/api/v1/gateway/keys")
}

// DeleteGatewayKey proxies DELETE /api/v1/ai/gateway/keys/{id}.
func (adminServer *AdminServer) DeleteGatewayKey(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/keys/" + url.PathEscape(mux.Vars(r)["id"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}

// GetGatewayBudgets proxies GET /api/v1/ai/gateway/budgets: the default
// budget, configured and overridden, and every identity's override.
func (adminServer *AdminServer) GetGatewayBudgets(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, "/api/v1/gateway/budgets", nil)
}

// PutGatewayDefaultBudget proxies PUT /api/v1/ai/gateway/budgets/default.
func (adminServer *AdminServer) PutGatewayDefaultBudget(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyGatewayBody(w, r, http.MethodPut, "/api/v1/gateway/budgets/default")
}

// DeleteGatewayDefaultBudget proxies DELETE /api/v1/ai/gateway/budgets/default.
func (adminServer *AdminServer) DeleteGatewayDefaultBudget(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, "/api/v1/gateway/budgets/default", nil)
}

// PutGatewayIdentityBudget proxies PUT
// /api/v1/ai/gateway/budgets/identities/{identity}.
func (adminServer *AdminServer) PutGatewayIdentityBudget(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/budgets/identities/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyGatewayBody(w, r, http.MethodPut, path)
}

// DeleteGatewayIdentityBudget proxies DELETE
// /api/v1/ai/gateway/budgets/identities/{identity}.
func (adminServer *AdminServer) DeleteGatewayIdentityBudget(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/budgets/identities/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}

// GetGatewaySpend proxies GET /api/v1/ai/gateway/spend: today's and this
// month's spend per identity against its budget.
func (adminServer *AdminServer) GetGatewaySpend(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, gatewayListPath(r, "/api/v1/gateway/spend"), nil)
}

// GetGatewayConsole proxies GET /api/v1/ai/gateway/console: the console's
// upstreams and aliases that do not apply, and why.
func (adminServer *AdminServer) GetGatewayConsole(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodGet, "/api/v1/gateway/console", nil)
}

// PutGatewayUpstream proxies PUT /api/v1/ai/gateway/upstreams/{name}: a
// console upstream, its api_key passed through once to the gateway, which
// imports it into the vault.
func (adminServer *AdminServer) PutGatewayUpstream(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/upstreams/" + url.PathEscape(mux.Vars(r)["name"])
	adminServer.proxyGatewayBody(w, r, http.MethodPut, path)
}

// DeleteGatewayUpstream proxies DELETE /api/v1/ai/gateway/upstreams/{name}.
func (adminServer *AdminServer) DeleteGatewayUpstream(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/upstreams/" + url.PathEscape(mux.Vars(r)["name"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}

// PutGatewayAlias proxies PUT /api/v1/ai/gateway/aliases/{name}.
func (adminServer *AdminServer) PutGatewayAlias(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/aliases/" + url.PathEscape(mux.Vars(r)["name"])
	adminServer.proxyGatewayBody(w, r, http.MethodPut, path)
}

// DeleteGatewayAlias proxies DELETE /api/v1/ai/gateway/aliases/{name}.
func (adminServer *AdminServer) DeleteGatewayAlias(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/aliases/" + url.PathEscape(mux.Vars(r)["name"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}
