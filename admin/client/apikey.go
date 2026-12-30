package client

import (
	"context"
	"net/http"
	"slices"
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
	// Services are the services the key is good at, by the name each has in
	// a token made for it (AuthConfig.Audience, or KeyName); none is every
	// service.
	Services []string
}

// takesKey reports whether a key is good at this service for the request of
// ctx: it names none, or this one, or one whose tokens the route takes too
// (AlsoFor), which passes on what it was sent.
func (auth *Auth) takesKey(ctx context.Context, key APIKey) bool {
	if len(key.Services) == 0 {
		return true
	}
	name := auth.keyName
	if name == "" {
		name = auth.audience
	}
	also, _ := ctx.Value(audienceContextKey{}).([]string)
	return slices.ContainsFunc(key.Services, func(s string) bool {
		return s != "" && (s == name || slices.Contains(also, s))
	})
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

// plainKeys is a KeyLookup as a KeyResolver: one that always answers.
type plainKeys struct{ KeyLookup }

func (k plainKeys) ResolveAPIKey(secret string) (APIKey, bool, error) {
	key, ok := k.LookupAPIKey(secret)
	return key, ok, nil
}

// keyResolver returns v as the lookup of API keys, a KeyResolver before a
// KeyLookup, nil when it is neither.
func keyResolver(v any) KeyResolver {
	switch keys := v.(type) {
	case KeyResolver:
		return keys
	case KeyLookup:
		return plainKeys{keys}
	}
	return nil
}

// ResolveRequestAPIKey asks keys whose the API key that came with r is, with
// the request when keys is a RequestKeyResolver.
func ResolveRequestAPIKey(keys KeyResolver, r *http.Request, secret string) (APIKey, bool, error) {
	if k, ok := keys.(RequestKeyResolver); ok {
		return k.ResolveRequestAPIKey(r, secret)
	}
	return keys.ResolveAPIKey(secret)
}

// keyLookup returns the key lookup, nil when the Auth has none.
func (auth *Auth) keyLookup() KeyResolver {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	return auth.keys
}

// keyBearer checks an API key as bearer does a token. The key must resolve
// (KeyLookup), be good at this service (takesKey), its account must be trusted and, when the request names an
// account, be that one; and the identity it acts as must be on record
// now, so a deleted identity's keys stop at once. Its roles are the
// record's at the request. On success the context has the key's account
// and identity, as a token's would, and APIKeyFromContext names the key;
// otherwise it has answered 401, or 503 when whose the key is cannot be told
// now (refuseUnavailable). Without a key lookup and identities no key is
// taken.
func (auth *Auth) keyBearer(w http.ResponseWriter, r *http.Request, credential string) (*http.Request, bool) {
	refuse := func(reason string) (*http.Request, bool) {
		auth.l.RefusedE(r).Str("reason", reason).Msg("authorization failed: api key")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	keys, ids := auth.keyLookup(), auth.lookup()
	if keys == nil || ids == nil {
		return refuse("api keys are not taken here")
	}
	key, ok, err := ResolveRequestAPIKey(keys, r, credential)
	if auth.refuseUnavailable(w, r, err) {
		return nil, false
	}
	if err != nil || !ok || key.ID == "" || key.AccountID == "" || key.PublicKey == "" {
		return refuse("not valid")
	}
	if !auth.takesKey(r.Context(), key) {
		return refuse("the key is for other services")
	}
	if named := AccountIDFromContext(r.Context()); named != "" && named != key.AccountID {
		return refuse("another account is named")
	}
	if !auth.IsPublicKeyTrusted(key.AccountID) {
		return refuse("the account is not trusted")
	}
	id, err := ids.GetUserByPublicKey(key.AccountID, key.PublicKey)
	if auth.refuseUnavailable(w, r, err) {
		return nil, false
	}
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
	auth.l.RefusedE(r).Str("subject", UserIDFromContext(r.Context())).Msg("authorization failed: a sign-in is required, not an api key")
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
