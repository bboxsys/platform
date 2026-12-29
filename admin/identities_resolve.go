package admin

import "net/http"

// identityResolves is what the resolve route keeps between its log lines: a
// count per caller, written once a minute.
type identityResolves struct{}

// close writes the counts that are left. Called before the store closes.
func (c *identityResolves) close() {}

// ResolveIdentities serves POST /api/v1/identities/resolve for the holders
// of identities.resolve: whose a public key, an API key or a service's name
// is.
func (adminServer *AdminServer) ResolveIdentities(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}
