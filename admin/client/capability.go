package client

import (
	"net/http"
	"regexp"
)

// Capabilities (docs/INSTALLATION.md): named rights of a service identity on
// the routes of the admin server and of the services that ask for them. A
// person has roles, an agent has grants, a service process has capabilities.
const (
	// CapabilityIdentitiesResolve opens POST /api/v1/identities/resolve.
	CapabilityIdentitiesResolve = "identities.resolve"
	// CapabilityAgentsManage opens the writes of the managed agents, their
	// list over every account, and the gateway's managed grants.
	CapabilityAgentsManage = "agents.manage"
	// CapabilityGatewayKeys opens /api/v1/ai/upstream-keys/{name}.
	CapabilityGatewayKeys = "gateway.keys"
	// CapabilityGatewayRead opens the gateway's lists of upstreams and
	// aliases and its spend, whole.
	CapabilityGatewayRead = "gateway.read"
)

// maxCapabilityLength bounds the name of a capability.
const maxCapabilityLength = 64

var capabilityName = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$`)

// ValidCapability reports whether s can name a capability, the platform's
// or a product's own: two or more words joined by dots, such as
// "agents.manage", at most 64 characters.
func ValidCapability(s string) bool {
	return len(s) <= maxCapabilityLength && capabilityName.MatchString(s)
}

// CapabilityLookup says whether a service identity holds a capability.
// *admin.Store and *installation.Identities are ones. False is an answer:
// the identity does not hold it, or is no service on record. An error is
// none, and nobody is let through on one; one that wraps
// ErrIdentitiesUnavailable says to ask again.
type CapabilityLookup interface {
	HasCapability(accountID, publicKey, capability string) (bool, error)
}

// capabilityLookup returns the capability lookup, nil when the Auth has
// none.
func (auth *Auth) capabilityLookup() CapabilityLookup {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	return auth.capabilities
}

// HasCapability reports whether the caller of a request the Bearer
// middleware passed holds the capability. The caller is the subject of the
// token that was checked, in the account that signed it: nothing else of the
// request is read. False for an API key, whoever holds it, for a request
// that carried no token, and for an Auth without a CapabilityLookup or
// without Identities.
func (auth *Auth) HasCapability(r *http.Request, capability string) (bool, error) {
	ctx := r.Context()
	accountID, claims := AccountPublicKeyFromContext(ctx), ClaimsFromContext(ctx)
	if !ValidTokenFromContext(ctx) || APIKeyFromContext(ctx) != "" || claims == nil {
		return false, nil
	}
	held := auth.capabilityLookup()
	if held == nil || auth.lookup() == nil || accountID == "" || claims.Subject == "" || !ValidCapability(capability) {
		return false, nil
	}
	return held.HasCapability(accountID, claims.Subject, capability)
}

// RequireCapability wraps a Bearer-authenticated handler and lets through
// only the service identities that hold the capability: 403 "forbidden" for
// every other caller (a super administrator, an agent, an API key of a
// holder, a service that holds another one), 503 when it cannot be told now.
func (auth *Auth) RequireCapability(capability string, h http.HandlerFunc) http.HandlerFunc {
	return auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) {
		ok, err := auth.HasCapability(r, capability)
		if err != nil {
			auth.l.ErrorE().Err(err).Str("capability", capability).Msg("authorization: the capabilities cannot be read now")
			w.Header().Set("Retry-After", UnavailableRetryAfter)
			http.Error(w, UnavailableBody, http.StatusServiceUnavailable)
			return
		}
		if !ok {
			auth.l.RefusedE(r).Str("accountID", AccountIDFromContext(r.Context())).Str("subject", UserIDFromContext(r.Context())).
				Str("capability", capability).Msg("authorization failed: a capability is required")
			http.Error(w, forbidden, http.StatusForbidden)
			return
		}
		h(w, r)
	})
}
