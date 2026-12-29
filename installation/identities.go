package installation

import (
	"errors"
	"net/http"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
)

// Identities answers the bearer checks of a process without the admin's
// store. It is client.IdentityLookup, client.KeyResolver,
// client.CapabilityLookup, and has what a job list and a gateway ask.
type Identities struct{}

var (
	_ client.IdentityLookup   = (*Identities)(nil)
	_ client.KeyResolver      = (*Identities)(nil)
	_ client.CapabilityLookup = (*Identities)(nil)
)

// IdentitiesOptions configure NewIdentities.
type IdentitiesOptions struct {
	AdminURL string
	Token    func() (string, error) // of an identity with identities.resolve
	Account  string                 // that identity's account
	Client   *http.Client
	Log      *logger.Logger
	Now      func() time.Time
}

// errIdentitiesNotBuilt is no answer, as an admin server that is silent
// gives none.
var errIdentitiesNotBuilt = errors.Join(client.ErrIdentitiesUnavailable, errNotBuilt)

// NewIdentities is an error without AdminURL or Token.
func NewIdentities(o IdentitiesOptions) (*Identities, error) { return nil, errNotBuilt }

// GetUserByPublicKey answers what the admin's store does: a user, or an
// agent or a service folded into a user.User without an e-mail, or an empty
// user when nobody has the key.
func (i *Identities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	return nil, errIdentitiesNotBuilt
}

// ResolveAPIKey says whose an API key is.
func (i *Identities) ResolveAPIKey(secret string) (client.APIKey, bool, error) {
	return client.APIKey{}, false, errIdentitiesNotBuilt
}

// HasCapability says whether a service identity holds a capability.
func (i *Identities) HasCapability(accountID, publicKey, capability string) (bool, error) {
	return false, errIdentitiesNotBuilt
}

// IdentitiesByPublicKey names the identities of the account the keys are of.
func (i *Identities) IdentitiesByPublicKey(accountID string, keys []string) (map[string]client.IdentityName, error) {
	return nil, errIdentitiesNotBuilt
}

// GetAccountByID returns an account.
func (i *Identities) GetAccountByID(id string) (user.Account, error) {
	return user.Account{}, errIdentitiesNotBuilt
}

// Services answers name to public key, never cached.
func (i *Identities) Services(accountID string, names []string) (map[string]string, error) {
	return nil, errIdentitiesNotBuilt
}

// Available reports whether the last request was answered.
func (i *Identities) Available() bool { return false }
