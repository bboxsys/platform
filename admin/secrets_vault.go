package admin

import "time"

// Contract stubs: docs/AGENT_PAIRING_AND_SECRETS.md.

// DefaultSecretOverlap is how long an earlier version of a secret stays
// readable after a new one is written.
const DefaultSecretOverlap = 24 * time.Hour

// SetSecretOverlap sets the overlap; zero or less restores the default.
func (adminServer *AdminServer) SetSecretOverlap(d time.Duration) {}

// ImportSecret writes a new version of a secret when values differ from
// its current version's, recorded as written by "import:"+source.
func (adminServer *AdminServer) ImportSecret(accountID, name, description string, values map[string]string, source string) (version int, changed bool, err error) {
	return 0, false, ErrNotImplemented
}
