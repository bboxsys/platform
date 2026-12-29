package admin

import (
	"net/http"

	"github.com/bboxsys/platform/admin/client"
)

// maxUsageRecordBody bounds the body of POST /api/v1/ai/usage/records: a
// message of maxCollectedUsageBytes and its subject.
const maxUsageRecordBody = 2 * maxCollectedUsageBytes

// usageRetryAfter is the Retry-After, in seconds, of a record that may be
// sent again: a sender's bucket has 50 more by then.
const usageRetryAfter = "1"

// PostAIUsageRecord serves POST /api/v1/ai/usage/records: a usage record, or
// a heartbeat, of the calling agent or service, as its recorder publishes it
// on NATS and with the checks of the collector and its rate, one for what a
// sender gives either way (AIUsageStore.gate). 204 says that the record is
// stored, now or before. 400 is for a record refused for what it is, 429
// for one over the rate, and 409 for one that may be taken later: it is
// dated ahead, or another sender reports as its instance. The records of the
// one holder of gateway.keys, the installation's gateway, count under the
// account and the identity they name; anyone else's under the sender's own.
func (adminServer *AdminServer) PostAIUsageRecord(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if (c.Kind != IdentityKindAgent && c.Kind != IdentityKindService) || c.KeyID != "" {
		writeErrorJSON(w, http.StatusForbidden, "an agent or a service is required")
		return
	}
	us := adminServer.aiUsageStore
	if us == nil {
		w.Header().Set("Retry-After", client.UnavailableRetryAfter)
		http.Error(w, aiUsageNotInitialized, http.StatusServiceUnavailable)
		return
	}
	var in client.UsageRecordInput
	if !decodeJSONBody(w, r, maxUsageRecordBody, &in) {
		return
	}
	vouched, err := adminServer.st.HasCapability(c.Account, c.PublicKey, CapabilityGatewayKeys)
	if err != nil {
		w.Header().Set("Retry-After", client.UnavailableRetryAfter)
		writeErrorJSON(w, http.StatusServiceUnavailable, "whose the record is cannot be told now")
		return
	}
	kind, sender, reason, err := us.collectFrom(c.Account, c.PublicKey, in.Subject, in.Data, vouched)
	refuse := func(status int, msg string) {
		writeJSONBody(w, status, map[string]string{"error": msg, "reason": reason})
	}
	switch {
	case err != nil:
		adminServer.Logger.ErrorE().Err(err).Str("sender", c.PublicKey).Msg("ai usage: a record could not be stored")
		w.Header().Set("Retry-After", client.UnavailableRetryAfter)
		writeErrorJSON(w, http.StatusInternalServerError, "the record could not be stored")
	case reason == "":
		w.WriteHeader(http.StatusNoContent)
	case reason == dropRate:
		w.Header().Set("Retry-After", usageRetryAfter)
		refuse(http.StatusTooManyRequests, "too many records")
	case reason == dropAhead, reason == dropReserved, reason == dropSender:
		// Nothing is lost yet, so nothing is counted as dropped.
		refuse(http.StatusConflict, "the record cannot be taken now")
	default:
		_ = us.gate.drop(c.Account, sender, kind, reason)
		refuse(http.StatusBadRequest, "the record is refused")
	}
}
