package client

import (
	"context"
	"net/http"
	"strings"

	"github.com/bboxsys/platform/user"
)

// APIKeyPrefix starts every API key, so the bearer check tells one from a
// token without a store read.
const APIKeyPrefix = "bbk_"

// IsAPIKey reports whether a bearer credential is an API key.
func IsAPIKey(credential string) bool {
	return strings.HasPrefix(credential, APIKeyPrefix)
}

// APIKey is what a key stands for: the identity that holds it. The key has
// the rights that identity has at each request and never more; ReadOnly
// takes the writes away as well.
type APIKey struct {
	// ID names the key in lists, logs and revocation. Never the secret.
	ID string
	// AccountID and PublicKey are the identity the key acts as: a user's
	// or a service's.
	AccountID string
	PublicKey string
	// ReadOnly makes a request with the key a viewer's, whatever the
	// identity's roles.
	ReadOnly bool
}

// KeyLookup resolves the secret of an API key; *admin.Store satisfies it.
// False for a key that is malformed, unknown, revoked or expired. It never
// logs the secret and keeps nothing of it.
type KeyLookup interface {
	LookupAPIKey(secret string) (APIKey, bool)
}

// KeyReader is a KeyLookup that tells a key it could not read from one
// that is none: err is set when the store did not answer, which says
// nothing about the key. *admin.Store is one.
type KeyReader interface {
	ReadAPIKey(secret string) (key APIKey, ok bool, err error)
}

// sessionRequiredBody is the body of the 403 an API key is answered where
// only a sign-in's token is taken.
const sessionRequiredBody = `{"result":"error", "message": "a sign-in is required"}`

// keyLookup returns the key lookup, nil when the Auth has none.
func (auth *Auth) keyLookup() KeyLookup {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	return auth.keys
}

// keyBearer checks an API key as bearer does a token. The key must resolve
// (KeyLookup), its account must be trusted and, when the request names an
// account, be that one; and the identity it acts as must be on record
// now, so a deleted identity's keys stop at once. Its roles are the
// record's at the request. On success the context has the key's account
// and identity, as a token's would, and APIKeyFromContext names the key;
// otherwise it has answered 401. Without a key lookup and identities (a
// service in another process) no key is taken.
func (auth *Auth) keyBearer(w http.ResponseWriter, r *http.Request, credential string) (*http.Request, bool) {
	refuse := func(reason string) (*http.Request, bool) {
		auth.l.InfoE().Str("reason", reason).Msg("authorization failed: api key")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	keys, ids := auth.keyLookup(), auth.lookup()
	if keys == nil || ids == nil {
		return refuse("api keys are not taken here")
	}
	key, ok := keys.LookupAPIKey(credential)
	if !ok || key.ID == "" || key.AccountID == "" || key.PublicKey == "" {
		return refuse("not valid")
	}
	if named := AccountIDFromContext(r.Context()); named != "" && named != key.AccountID {
		return refuse("another account is named")
	}
	if !auth.IsPublicKeyTrusted(key.AccountID) {
		return refuse("the account is not trusted")
	}
	id, err := ids.GetUserByPublicKey(key.AccountID, key.PublicKey)
	if err != nil || id == nil || id.PublicKey == "" || id.PublicKey != key.PublicKey {
		return refuse("no identity on record")
	}
	ctx := context.WithValue(r.Context(), idContextAccountID, key.AccountID)
	ctx = context.WithValue(ctx, idContextAccountPublicKey, key.AccountID)
	ctx = context.WithValue(ctx, idContextUserID, key.PublicKey)
	ctx = context.WithValue(ctx, authContextValidTokenKey, true)
	ctx = context.WithValue(ctx, authContextReadOnlyKey, key.ReadOnly || user.ReadOnly(id.Roles))
	ctx = context.WithValue(ctx, authContextAPIKeyKey, key.ID)
	return r.WithContext(ctx), true
}

// APIKeyFromContext returns the id of the API key that authenticated the
// request, "" for a request with a sign-in's token. A key acts as its
// identity on the routes that take one, with these limits, which the
// wrappers keep: it never passes for an administrator (IsSuperAdmin,
// RequireSuperAdmin, RequireAdmin), and it is refused where a sign-in is
// required (BearerSession, BasicOrBearer). A service's own administrator
// check asks this too.
func APIKeyFromContext(ctx context.Context) string {
	id, _ := ctx.Value(authContextAPIKeyKey).(string)
	return id
}

// refuseKey answers 403 "a sign-in is required" and reports true when an
// API key authenticated r.
func (auth *Auth) refuseKey(w http.ResponseWriter, r *http.Request) bool {
	if APIKeyFromContext(r.Context()) == "" {
		return false
	}
	auth.l.InfoE().Str("subject", UserIDFromContext(r.Context())).Msg("authorization failed: a sign-in is required, not an api key")
	http.Error(w, sessionRequiredBody, http.StatusForbidden)
	return true
}

// BearerSession is BearerViewer for a route that takes a sign-in's token
// alone: an API key is answered 403 "a sign-in is required". It is for
// what a person does to their own sign-in and profile (the password, the
// second factor, the sessions, the credentials file) and for the routes
// that make and revoke keys: a key never mints a session, changes a
// password or makes another key.
func (auth *Auth) BearerSession(h http.HandlerFunc) http.HandlerFunc {
	return auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) {
		if !auth.refuseKey(w, r) {
			h(w, r)
		}
	})
}
