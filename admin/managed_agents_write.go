package admin

import "net/http"

// PutManagedAgent serves PUT /api/v1/managed-agents/{account}/{name} for the
// holders of agents.manage: ApplyManagedAgent.
func (adminServer *AdminServer) PutManagedAgent(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// RemoveManagedAgent serves DELETE /api/v1/managed-agents/{account}/{name}
// for the holders of agents.manage: DeleteManagedAgent.
func (adminServer *AdminServer) RemoveManagedAgent(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// AgentBySignIn is the managed agent whose SignIn is subject. known is
// false while some managed kubernetes agent was stored without one: whose
// an unmatched subject is cannot be said then, and the verifier answers
// ErrSignInUnavailable and no refusal.
func (adminServer *AdminServer) AgentBySignIn(subject string) (accountID, name string, known bool, err error) {
	return "", "", false, errNotBuilt
}
