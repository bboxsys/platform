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
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, `{"error":"the request body could not be read"}`, http.StatusBadRequest)
		return
	}
	path := "/api/v1/gateway/grants/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodPut, path, bytes.NewReader(body))
}

// DeleteGatewayGrant proxies DELETE /api/v1/ai/gateway/grants/{identity}.
func (adminServer *AdminServer) DeleteGatewayGrant(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/gateway/grants/" + url.PathEscape(mux.Vars(r)["identity"])
	adminServer.proxyEndpoint(w, r, gatewayTarget, http.MethodDelete, path, nil)
}
