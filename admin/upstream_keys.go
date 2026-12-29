package admin

import "net/http"

// upstreamKeys is what the routes of the upstreams' keys keep between two
// requests.
type upstreamKeys struct{}

// GetUpstreamKey serves GET /api/v1/ai/upstream-keys/{name} for the holders
// of gateway.keys: the key of an ai_upstream credential of the admin
// account, and nothing else of the vault.
func (adminServer *AdminServer) GetUpstreamKey(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// PutUpstreamKey serves PUT /api/v1/ai/upstream-keys/{name} for the holders
// of gateway.keys: GatewayKeyVault.Import.
func (adminServer *AdminServer) PutUpstreamKey(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}
