package admin

import "net/http"

// The first credentials of a service process and their renewal
// (docs/INSTALLATION.md).

// CreateServicePairingToken serves POST /api/v1/services/pairing-tokens.
func (adminServer *AdminServer) CreateServicePairingToken(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// GetServicePairingTokens serves GET /api/v1/services/pairing-tokens.
func (adminServer *AdminServer) GetServicePairingTokens(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// DeleteServicePairingToken serves DELETE /api/v1/services/pairing-tokens/{id}.
func (adminServer *AdminServer) DeleteServicePairingToken(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// PairService serves POST /api/v1/services/pair, which carries no bearer.
func (adminServer *AdminServer) PairService(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// SignInService serves POST /api/v1/services/signin, which carries no
// bearer.
func (adminServer *AdminServer) SignInService(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// RenewService serves POST /api/v1/services/renew. It carries no bearer: the
// body is the proof.
func (adminServer *AdminServer) RenewService(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}
