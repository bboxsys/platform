package admin

import "net/http"

// usageIntake is what the usage route keeps between two requests: each
// sender's rate.
type usageIntake struct{}

// PostAIUsageRecord serves POST /api/v1/ai/usage/records: a usage record of
// the calling agent or service, with the checks of the collector.
func (adminServer *AdminServer) PostAIUsageRecord(w http.ResponseWriter, r *http.Request) {
	if c := adminServer.callerOf(r); (c.Kind != IdentityKindAgent && c.Kind != IdentityKindService) || c.KeyID != "" {
		writeErrorJSON(w, http.StatusForbidden, "an agent or a service is required")
		return
	}
	answerNotBuilt(w)
}
