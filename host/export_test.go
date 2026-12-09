package host

import "time"

// SetRenewalTimesForTest sets how long the agent waits after a failed
// renewal and how close to its expiry the JWT is no longer sent as the
// bearer, for tests whose JWTs last seconds.
func SetRenewalTimesForTest(a *Agent, retry, proofWithin time.Duration) {
	a.renewRetry = retry
	a.proofWithin = proofWithin
}
