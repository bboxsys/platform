// Authentication and Authorization Middleware
package client

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bboxsys/platform/clientip"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
)

type AuthConfig struct {
	BasicAuth bool
	// Store serves Basic sign-in and the role gates. A Store also serves as
	// Identities when that is nil.
	Store IdentityStore
	// Identities, when set, makes every bearer check ask whether the
	// token's identity is on record (IdentityLookup). Without it a bearer
	// is checked as before: signature, issuer, lifetime, trusted account.
	Identities IdentityLookup
	// Keys, when set, lets a bearer be an API key (KeyLookup). A Store or
	// Identities that is also a KeyLookup serves as Keys when this is nil.
	// Keys are taken only together with Identities. One that is also a
	// KeyResolver is asked through that, and a Store or Identities that is a
	// KeyResolver alone serves too.
	Keys KeyLookup
	// Capabilities says which service identities hold a capability
	// (CapabilityLookup), for RequireCapability and HasCapability. A Store or
	// Identities that is also one serves when this is nil. Without any,
	// nobody holds a capability.
	Capabilities CapabilityLookup
	// Audience is the name this service has in a token made for one service
	// (audience.go): such a token is taken only when it names it. "" takes
	// none. Tokens good everywhere are taken as before, whatever it is.
	Audience string
	// KeyName is the name of this service in the list of an API key that
	// names services (APIKey.Services), where it is not its Audience: the
	// admin server's, which takes no token made for a service. A service with
	// neither name takes no such key.
	KeyName string
	// RequireBound refuses a user's token that is good everywhere: 403
	// BoundRequiredBody. An agent's, a service's and an API key are taken as
	// before. It needs Identities, which say who is a user.
	RequireBound bool
	// Unbound, when set, is told of each request that passed with a user's
	// token that is good everywhere, or was refused for it. It must not
	// block.
	Unbound         func()
	Logger          *logger.Logger
	TrustedAccounts []string
}

// IdentityLookup finds the identity (user, agent or service) behind a
// token's subject in an account; *admin.Store satisfies it. With one, a
// bearer is refused when the token has no expiry, when no identity of the
// account has the subject's public key, and when the token was issued
// before the identity's TokensValidAfter. There is no cache: a deletion
// or a revocation acts on the next request. *installation.Identities is one
// for a process without the store, with the cache its documentation states.
// An error that wraps ErrIdentitiesUnavailable is no answer: the bearer is
// neither passed nor refused, and gets a 503 with Retry-After.
type IdentityLookup interface {
	GetUserByPublicKey(accountID, publicKey string) (*user.User, error)
}

// Store is optional when middleware is used by distributed
// service API endpoint - validates JWTs issued by trusted
// accounts. Authorization using JWT claims.
type Auth struct {
	basicAuth       bool
	st              IdentityStore
	identities      IdentityLookup
	keys            KeyResolver
	capabilities    CapabilityLookup
	audience        string
	keyName         string
	requireBound    bool
	unbound         func()
	l               *logger.Logger
	trustedAccounts []string
	mu              sync.RWMutex
	// loginMu orders the read-modify-write of failed sign-ins, and guards
	// checking and loginDone.
	loginMu sync.Mutex
	// checking counts the password checks running per user (loginKey).
	checking map[string]int
	// loginDone is signalled, on loginMu, when a password check ends.
	loginDone *sync.Cond
	limiter   *signInLimiter
	now       func() time.Time
}

func (auth *Auth) IsPublicKeyTrusted(publicKey string) bool {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	for _, key := range auth.trustedAccounts {
		if publicKey == key {
			return true
		}
	}
	return false
}

// NewAuth returns a *Auth. It returns a pointer (not a value) because Auth
// contains a sync.RWMutex and must not be copied.
func NewAuth(authConfig AuthConfig) *Auth {
	auth := &Auth{}
	auth.trustedAccounts = make([]string, 0)
	auth.basicAuth = authConfig.BasicAuth
	// The store serves Basic auth and the role gates alike, so it is kept
	// whether or not Basic auth is enabled.
	auth.st = authConfig.Store
	auth.identities = authConfig.Identities
	if auth.identities == nil && authConfig.Store != nil {
		auth.identities = authConfig.Store
	}
	auth.keys = keyResolver(authConfig.Keys)
	if auth.keys == nil {
		auth.keys = keyResolver(authConfig.Store)
	}
	if auth.keys == nil {
		auth.keys = keyResolver(authConfig.Identities)
	}
	auth.capabilities = authConfig.Capabilities
	if auth.capabilities == nil {
		if held, ok := authConfig.Store.(CapabilityLookup); ok {
			auth.capabilities = held
		} else if held, ok := authConfig.Identities.(CapabilityLookup); ok {
			auth.capabilities = held
		}
	}
	auth.trustedAccounts = authConfig.TrustedAccounts
	auth.keyName = authConfig.KeyName
	auth.audience, auth.requireBound, auth.unbound = authConfig.Audience, authConfig.RequireBound, authConfig.Unbound
	auth.l = authConfig.Logger
	return auth
}
func (auth *Auth) AddTrustedAccount(id string) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	auth.trustedAccounts = append(auth.trustedAccounts, id)
}

// RemoveTrustedAccount stops trusting the account's tokens at once: a
// bearer it issued is refused from the next request on.
func (auth *Auth) RemoveTrustedAccount(id string) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	kept := make([]string, 0, len(auth.trustedAccounts))
	for _, key := range auth.trustedAccounts {
		if key != id {
			kept = append(kept, key)
		}
	}
	auth.trustedAccounts = kept
}

// SetStore attaches an admin Store handle to the auth middleware so
// RequireRole can look up users by their NATS public key and check
// their roles. Used by services that share a process with the admin
// server (the media server, for example) and need to gate handlers by
// the user's role on their own tenant account, not just by whether
// the caller is in the super-admin ADMIN account. The store also becomes
// the Identities every bearer check asks (AuthConfig.Identities).
func (auth *Auth) SetStore(st IdentityStore) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	auth.st = st
	if st != nil {
		auth.identities = st
		if keys := keyResolver(st); keys != nil {
			auth.keys = keys
		}
		if held, ok := st.(CapabilityLookup); ok {
			auth.capabilities = held
		}
	}
}

// lookup returns the identities the bearer check asks, nil when none.
func (auth *Auth) lookup() IdentityLookup {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	return auth.identities
}

// bearer checks a bearer credential: the request's account is trusted,
// the token is signed by it and within its lifetime, and with Identities
// the token has an expiry, its subject is an identity of the account on
// record, and it was not issued before that identity's TokensValidAfter.
// A token made for one service is taken at that service alone, and where
// the route says so (AlsoFor).
// A credential that is an API key (IsAPIKey) is checked by keyBearer.
// On success it returns r with the token's subject as the context's user,
// ValidTokenFromContext true and the claims; otherwise it has answered 401,
// or 503 when whose the token is cannot be told now (refuseUnavailable).
func (auth *Auth) bearer(w http.ResponseWriter, r *http.Request, credential string) (*http.Request, bool) {
	if IsAPIKey(credential) {
		return auth.keyBearer(w, r, credential)
	}
	publicKey := AccountPublicKeyFromContext(r.Context())
	if !auth.IsPublicKeyTrusted(publicKey) {
		auth.l.RefusedE(r).Str("publicKey", logName(publicKey)).Msg("authorization failed: account public key is not trusted")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	claims, err := user.ValidateBoundToken(credential, publicKey)
	if err != nil {
		auth.l.RefusedE(r).Err(err).Msg("authorization failed: error validating token from token string")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	if !auth.takesAudience(r.Context(), claims.Audience) {
		auth.l.RefusedE(r).Str("subject", claims.Subject).Msg("authorization failed: the token was made for another service")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	// Without Identities the roles are the token's own tags, as they were
	// when it was issued.
	roles := []string(claims.Tags)
	if ids := auth.lookup(); ids != nil {
		if claims.Expires == 0 {
			auth.l.RefusedE(r).Str("subject", claims.Subject).Msg("authorization failed: the token has no expiry")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
		id, err := ids.GetUserByPublicKey(AccountIDFromContext(r.Context()), claims.Subject)
		if auth.refuseUnavailable(w, r, err) {
			return nil, false
		}
		if err != nil || id == nil || id.PublicKey == "" || id.PublicKey != claims.Subject {
			auth.l.RefusedE(r).Str("subject", claims.Subject).Msg("authorization failed: no identity on record")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
		if claims.IssuedAt < id.TokensValidAfter || claims.Audience != "" && claims.IssuedAt == id.TokensValidAfter {
			// A sign-in of the second of the revocation came after it, by a
			// route that revokes and then signs. A token made for a service
			// is made by none of those: it may be from before.
			auth.l.RefusedE(r).Str("subject", claims.Subject).Msg("authorization failed: the token was issued before the identity's sessions were revoked")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
		if claims.Audience == "" && id.Email != "" && auth.refuseUnbound(w, r, claims.Subject) {
			return nil, false
		}
		// The record's roles, read now: a role changed since the token
		// was issued counts at once.
		roles = id.Roles
	}
	ctx := context.WithValue(r.Context(), idContextUserID, claims.Subject)
	ctx = context.WithValue(ctx, authContextValidTokenKey, true)
	ctx = context.WithValue(ctx, authContextClaimsKey, claims)
	ctx = context.WithValue(ctx, authContextReadOnlyKey, user.ReadOnly(roles))
	return r.WithContext(ctx), true
}

// refuseUnavailable answers 503 with Retry-After and reports true when err
// wraps ErrIdentitiesUnavailable: nothing is known of the caller now. It is
// never a 401 or a 403, which a console takes for the end of its session and
// an agent for the loss of its identity, and never a pass.
func (auth *Auth) refuseUnavailable(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, ErrIdentitiesUnavailable) {
		return false
	}
	auth.l.RefusedE(r).Msg("authorization: whose the bearer is cannot be told now")
	w.Header().Set("Retry-After", UnavailableRetryAfter)
	http.Error(w, UnavailableBody, http.StatusServiceUnavailable)
	return true
}

// readOnlyBody is the body of the 403 a viewer's write is answered with.
const readOnlyBody = `{"result":"error", "message": "read only"}`

// readMethod reports whether an HTTP method reads: GET, HEAD and OPTIONS.
func readMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// refuseViewerWrite answers 403 "read only" and reports true when r, which
// the bearer check passed, is a viewer's (ReadOnlyFromContext) and its
// method does not read.
func (auth *Auth) refuseViewerWrite(w http.ResponseWriter, r *http.Request) bool {
	if readMethod(r.Method) || !ReadOnlyFromContext(r.Context()) {
		return false
	}
	auth.l.RefusedE(r).Str("subject", UserIDFromContext(r.Context())).Str("method", logName(r.Method)).Msg("authorization failed: a viewer reads only")
	http.Error(w, readOnlyBody, http.StatusForbidden)
	return true
}

// ReadOnlyFromContext reports whether the caller of a request the bearer
// check passed is a viewer (user.ReadOnly): with Identities by the roles of
// its record at the request, otherwise by the role tags of its token. Bearer
// refuses a viewer's writes itself; a handler behind BearerViewer asks this
// when part of what it does is a write.
func ReadOnlyFromContext(ctx context.Context) bool {
	readOnly, _ := ctx.Value(authContextReadOnlyKey).(bool)
	return readOnly
}

type AuthContextKey struct {
	Key string
}

var (
	authContextNoAuthKey         AuthContextKey = AuthContextKey{Key: "noauth"}
	authContextValidTokenKey     AuthContextKey = AuthContextKey{Key: "validtoken"}
	authContextClaimsKey         AuthContextKey = AuthContextKey{Key: "claims"}
	authContextValidBasicAuthKey AuthContextKey = AuthContextKey{Key: "validbasicauth"}
	authContextReadOnlyKey       AuthContextKey = AuthContextKey{Key: "readonly"}
	authContextAPIKeyKey         AuthContextKey = AuthContextKey{Key: "apikey"}
	unauthorized                                = `{"result":"error", "message": "unauthorized"}`
)

// Basic Auth Only: the sign-in route. A request without an Authorization
// header passes with NoAuthFromContext true; the handler decides.
func (auth *Auth) Basic(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorizationHeader := r.Header.Get("authorization")
		if authorizationHeader == "" {
			h(w, r.WithContext(context.WithValue(r.Context(), authContextNoAuthKey, true)))
			return
		}
		scheme, credential, ok := splitAuthorization(authorizationHeader)
		if !ok {
			auth.l.RefusedE(r).Msg("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Basic":
			if rr, ok := auth.basicSignIn(w, r, credential); ok {
				h(w, rr)
			}
		case "Bearer":
			auth.l.RefusedE(r).Msg("authorization failed: basic auth only supported on this endpoint")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		default:
			auth.l.RefusedE(r).Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		}
	}
}

// Bearer Auth Only. A viewer (user.ReadOnly: the viewer role and neither
// user nor administrator) reads only: a request of its that is not GET,
// HEAD or OPTIONS is answered 403 "read only" before the handler runs. A
// route a viewer may call whatever its method takes BearerViewer.
func (auth *Auth) Bearer(h http.HandlerFunc) http.HandlerFunc {
	return auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) {
		if !auth.refuseViewerWrite(w, r) {
			h(w, r)
		}
	})
}

// BearerViewer is Bearer for a route a viewer may call whatever its
// method: one that changes only the caller's own sign-in or profile (its
// password, its preferences, its sessions), a read that takes a body (a
// search), or one whose handler runs each step through routes that check
// for themselves (a conversation whose tools call the API with the
// caller's bearer). Anything that writes what others read takes Bearer.
func (auth *Auth) BearerViewer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorizationHeader := r.Header.Get("authorization")
		if authorizationHeader == "" {
			auth.l.RefusedE(r).Msg("authorization failed: bearer token required but not provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		scheme, credential, ok := splitAuthorization(authorizationHeader)
		if !ok {
			auth.l.RefusedE(r).Msg("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Bearer":
			if rr, ok := auth.bearer(w, r, credential); ok {
				h(w, rr)
			}
		case "Basic":
			auth.l.RefusedE(r).Msg("authorization failed: basic auth not supported on this endpoint")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		default:
			auth.l.RefusedE(r).Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		}
	}
}

// Basic -or- Bearer: the routes of a sign-in (a session's token, the
// sign-out). The viewer check of Bearer is not applied here, and an API key
// is refused (403): a key never mints a session.
func (auth *Auth) BasicOrBearer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorizationHeader := r.Header.Get("authorization")
		if authorizationHeader == "" {
			auth.l.RefusedE(r).Msg("authorization failed: bearer token required but not provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		scheme, credential, ok := splitAuthorization(authorizationHeader)
		if !ok {
			auth.l.RefusedE(r).Msg("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Basic":
			if rr, ok := auth.basicSignIn(w, r, credential); ok {
				h(w, rr)
			}
		case "Bearer":
			if rr, ok := auth.bearer(w, r, credential); ok && !auth.refuseKey(w, rr) {
				h(w, rr)
			}
		default:
			auth.l.RefusedE(r).Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		}
	}
}

// forbidden is the body of every 403 the wrappers answer.
const forbidden = `{"result":"error", "message": "forbidden"}`

// clock is the time the lockout and the sign-in limit read.
func (auth *Auth) clock() time.Time {
	if auth.now != nil {
		return auth.now()
	}
	return time.Now()
}

// limits returns the sign-in limiter, made on first use so that a zero Auth
// works too.
func (auth *Auth) limits() *signInLimiter {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	if auth.limiter == nil {
		auth.limiter = newSignInLimiter(auth.clock)
	}
	return auth.limiter
}

// store returns the identity store, nil when the Auth has none.
func (auth *Auth) store() IdentityStore {
	auth.mu.RLock()
	defer auth.mu.RUnlock()
	return auth.st
}

// userOnRecord returns the user record of a request the Bearer middleware
// passed: a user (an identity with an e-mail address, never an agent or a
// service) whose public key is the token's subject, in the request's
// account. ok is false without a store and for any other identity. err is
// set when the store cannot tell now (ErrIdentitiesUnavailable), and for no
// other failure.
func (auth *Auth) userOnRecord(r *http.Request) (u *user.User, ok bool, err error) {
	st := auth.store()
	if st == nil {
		return nil, false, nil
	}
	accountID := AccountIDFromContext(r.Context())
	publicKey := UserIDFromContext(r.Context())
	if accountID == "" || publicKey == "" {
		return nil, false, nil
	}
	u, err = st.GetUserByPublicKey(accountID, publicKey)
	if errors.Is(err, ErrIdentitiesUnavailable) {
		return nil, false, err
	}
	if err != nil || u == nil || u.PublicKey != publicKey || u.Email == "" {
		return nil, false, nil
	}
	return u, true, nil
}

// IsSuperAdmin reports whether the caller of a request the Bearer middleware
// passed is a super administrator: a user on record of the ADMIN account
// with the administrator role. Being in the ADMIN account is not enough, and
// agents and services never are, whatever their account or roles. The role
// is the record's, read now, never the token's. False without a store, and
// for a request an API key authenticated: a key never administers. False
// too when the store cannot tell now; RequireSuperAdmin answers 503 then.
func (auth *Auth) IsSuperAdmin(r *http.Request, adminAccountID string) bool {
	super, err := auth.superAdmin(r, adminAccountID)
	return super && err == nil
}

// superAdmin is IsSuperAdmin that can say it does not know (userOnRecord).
func (auth *Auth) superAdmin(r *http.Request, adminAccountID string) (bool, error) {
	if !inAdminAccount(r, adminAccountID) {
		return false, nil
	}
	u, ok, err := auth.userOnRecord(r)
	return ok && user.HasRole(u.Roles, user.RoleAdministrator), err
}

// inAdminAccount reports whether a request can be a super administrator's by
// its account and its credential: the ADMIN account, and no API key.
func inAdminAccount(r *http.Request, adminAccountID string) bool {
	return adminAccountID != "" && AccountIDFromContext(r.Context()) == adminAccountID && APIKeyFromContext(r.Context()) == ""
}

// RequireSuperAdmin wraps a Bearer-authenticated handler and only allows
// super administrators (IsSuperAdmin): users on record of the ADMIN account
// with the administrator role. Without a store every caller gets 403.
func (auth *Auth) RequireSuperAdmin(adminAccountID string, h http.HandlerFunc) http.HandlerFunc {
	return auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) {
		super, err := auth.superAdmin(r, adminAccountID)
		if auth.refuseUnavailable(w, r, err) {
			return
		}
		if !super {
			auth.l.RefusedE(r).Str("accountID", AccountIDFromContext(r.Context())).Msg("authorization failed: super admin required")
			http.Error(w, forbidden, http.StatusForbidden)
			return
		}
		h(w, r)
	})
}

// RequireRole wraps a Bearer-authenticated handler and allows super
// administrators (IsSuperAdmin) or users on record with the specified role in
// their own account, the ADMIN account included. Agents and services never pass, whatever their
// roles. Uses user.HasRole which accepts both singular and legacy plural role
// names. Returns 403 for all other callers, and for every caller without a
// store. The role named is the whole rule: the viewer check of Bearer is not
// applied on top of it, but for an API key: a read-only one, a viewer's
// included, is refused a write (403 "read only"). An API key never passes for the administrator role
// (403 "a sign-in is required"), so RequireAdmin and RequireSuperAdmin take
// a sign-in's token alone.
func (auth *Auth) RequireRole(adminAccountID string, role string, h http.HandlerFunc) http.HandlerFunc {
	return auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) {
		accountID := AccountIDFromContext(r.Context())
		u, ok, err := auth.userOnRecord(r)
		if auth.refuseUnavailable(w, r, err) {
			return
		}
		if !ok {
			auth.l.RefusedE(r).Str("accountID", accountID).Msg("authorization failed: a user on record is required")
			http.Error(w, forbidden, http.StatusForbidden)
			return
		}
		super := inAdminAccount(r, adminAccountID) && user.HasRole(u.Roles, user.RoleAdministrator)
		if !super && !user.HasRole(u.Roles, role) {
			auth.l.RefusedE(r).Str("userID", u.PublicKey).Str("role", role).Msg("authorization failed: user does not have required role")
			http.Error(w, forbidden, http.StatusForbidden)
			return
		}
		// A key never administers, whatever its holder's roles, and a
		// read-only key never writes, whatever the role named.
		if role == user.RoleAdministrator && auth.refuseKey(w, r) {
			return
		}
		if APIKeyFromContext(r.Context()) != "" && auth.refuseViewerWrite(w, r) {
			return
		}
		h(w, r)
	})
}

// RequireAdmin wraps a Bearer-authenticated handler and allows users on
// record with the administrator role in their own account; those of the ADMIN
// account are the super administrators. Returns 403 for all other callers.
func (auth *Auth) RequireAdmin(adminAccountID string, h http.HandlerFunc) http.HandlerFunc {
	return auth.RequireRole(adminAccountID, user.RoleAdministrator, h)
}

// Does the request have a valid token?
func ValidTokenFromContext(ctx context.Context) bool {
	// ctx.Value returns nil if ctx has no value for the key;
	// the net.IP type assertion returns ok=false for nil.
	if validtoken, ok := ctx.Value(authContextValidTokenKey).(bool); ok {
		return validtoken
	}
	return false
}

// ClaimsFromContext returns the validated user claims attached by the Bearer
// middleware, or nil if the request was not bearer-authenticated. The claims
// are stored as *user.UserClaims (see Bearer/BasicOrBearer), so this must
// assert that concrete type.
func ClaimsFromContext(ctx context.Context) *user.UserClaims {
	if claims, ok := ctx.Value(authContextClaimsKey).(*user.UserClaims); ok {
		return claims
	}
	return nil
}

// If notoken is attached to the context, there was no token attached to the request.
func NoAuthFromContext(ctx context.Context) bool {
	// ctx.Value returns nil if ctx has no value for the key;
	// the net.IP type assertion returns ok=false for nil.
	if noauth, ok := ctx.Value(authContextNoAuthKey).(bool); ok {
		return noauth
	}
	return true
}

// Is the user valid - from Basis Authentication with email:password.
func ValidBasicAuthFromContext(ctx context.Context) bool {
	// ctx.Value returns nil if ctx has no value for the key;
	// the net.IP type assertion returns ok=false for nil.
	if valid, ok := ctx.Value(authContextValidBasicAuthKey).(bool); ok {
		return valid
	}
	return false
}

// basicSignIn checks the Basic credential of r, in this order: the address's
// sign-in bucket (429), the pair (401), the user's lock (403), the password
// (401). On success it returns r with ValidBasicAuthFromContext true and the
// context's user the store ID the ID middleware found for the pair's e-mail;
// otherwise it has answered and returns false.
func (auth *Auth) basicSignIn(w http.ResponseWriter, r *http.Request, credential string) (*http.Request, bool) {
	if !auth.basicAuth {
		auth.l.RefusedE(r).Msg("authorization failed: basic auth not supported on this endpoint")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	if ok, wait := auth.limits().take(clientip.FromRequest(r).String()); !ok {
		auth.l.RefusedE(r).Msg("authorization failed: too many sign-in attempts from the address")
		w.Header().Set("Retry-After", retryAfter(wait))
		http.Error(w, `{"error":"too many sign-in attempts"}`, http.StatusTooManyRequests)
		return nil, false
	}
	name, password, ok := decodeBasic(credential)
	if !ok {
		auth.l.Info("authorization failed: malformed basic credential")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	st := auth.store()
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	if st == nil || accountID == "" || userID == "" {
		auth.l.InfoE().Str("user", logName(name)).Msg("authorization failed: user and password combination not valid")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	until, locked := auth.beginPasswordCheck(st, accountID, userID)
	if locked {
		auth.l.InfoE().Str("userID", userID).Msg("authorization failed: account locked")
		w.Header().Set("Retry-After", retryAfter(until.Sub(auth.clock())))
		http.Error(w, `{"error":"account locked"}`, http.StatusForbidden)
		return nil, false
	}
	valid, err := auth.checkPassword(st, accountID, userID, password)
	if err != nil || !valid {
		event := auth.l.InfoE().Str("user", logName(name)).Str("userID", userID)
		if err != nil {
			event = event.Err(err)
		}
		event.Msg("authorization failed: user and password combination not valid")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	return r.WithContext(context.WithValue(r.Context(), authContextValidBasicAuthKey, true)), true
}

// loginKey names a user in Auth.checking.
func loginKey(accountID, userID string) string {
	return accountID + "\x00" + userID
}

// beginPasswordCheck answers the user's lock, or reserves one of the
// password checks the lock allows: the failures in the window and the
// checks running never pass LoginFailureLimit together, so no more than
// that many passwords are checked before the lock holds, however many
// tries arrive at once. A try past the limit waits for a running check to
// end and looks again: it then finds the lock, or a count a success reset.
// A try never waits while no check of the user runs. A reservation is
// ended by checkPassword.
func (auth *Auth) beginPasswordCheck(st IdentityStore, accountID, userID string) (time.Time, bool) {
	key := loginKey(accountID, userID)
	auth.loginMu.Lock()
	defer auth.loginMu.Unlock()
	if auth.loginDone == nil {
		auth.loginDone = sync.NewCond(&auth.loginMu)
	}
	if auth.checking == nil {
		auth.checking = map[string]int{}
	}
	for {
		now := auth.clock()
		a, err := st.GetActivity(accountID, userID)
		if err != nil {
			a = user.Activity{}
		}
		if until, locked := activityLock(a, now); locked {
			return until, true
		}
		// With no check running there is nothing to wait for: a count at
		// the limit without its lock (a write of the activity that failed)
		// gets one check, whose failure sets the lock.
		if running := auth.checking[key]; running == 0 || failuresInWindow(a, now)+running < LoginFailureLimit {
			auth.checking[key]++
			return time.Time{}, false
		}
		auth.loginDone.Wait()
	}
}

// checkPassword checks the password under the reservation
// beginPasswordCheck made, then, under the same lock that ends the
// reservation, counts a failure or clears the count.
func (auth *Auth) checkPassword(st IdentityStore, accountID, userID, password string) (valid bool, err error) {
	failed := true
	defer func() {
		key := loginKey(accountID, userID)
		auth.loginMu.Lock()
		defer auth.loginMu.Unlock()
		if failed {
			auth.recordFailedLoginLocked(st, accountID, userID)
		} else {
			auth.clearFailedLoginsLocked(st, accountID, userID)
		}
		if auth.checking[key]--; auth.checking[key] <= 0 {
			delete(auth.checking, key)
		}
		auth.loginDone.Broadcast()
	}()
	valid, err = st.ValidateUserPassword(accountID, userID, password)
	failed = err != nil || !valid
	return valid, err
}

// LockedError is CheckPassword's answer while the user's password sign-in
// is locked: no password was checked. Wait is how long the lock still
// holds.
type LockedError struct {
	Until time.Time
	Wait  time.Duration
}

func (e *LockedError) Error() string { return "account locked" }

// RetryAfter is the Retry-After value of the wait, in whole seconds, at
// least one.
func (e *LockedError) RetryAfter() string { return retryAfter(e.Wait) }

// CheckPassword checks a user's password as a password sign-in does, for a
// route that asks a signed-in user for it again (a password change). While
// the user's lock holds it answers a *LockedError and checks nothing; it
// waits, as a sign-in does, while other checks of the user run; a wrong
// password counts toward the lock and a right one clears the count.
// userID is the user's store ID ({accountID}:{email}).
func (auth *Auth) CheckPassword(accountID, userID, password string) (bool, error) {
	st := auth.store()
	if st == nil {
		return false, errors.New("auth: no identity store")
	}
	until, locked := auth.beginPasswordCheck(st, accountID, userID)
	if locked {
		return false, &LockedError{Until: until, Wait: until.Sub(auth.clock())}
	}
	return auth.checkPassword(st, accountID, userID, password)
}

// splitAuthorization splits an Authorization header into its scheme and
// credential; ok is false unless the header is exactly two fields. A scheme
// is matched whatever its case (RFC 9110, section 11.1): "bearer" and
// "BASIC" are answered as "Bearer" and "Basic", any other scheme as it came.
func splitAuthorization(header string) (scheme, credential string, ok bool) {
	field := strings.Fields(header)
	if len(field) != 2 {
		return "", "", false
	}
	scheme = field[0]
	for _, known := range []string{"Basic", "Bearer"} {
		if strings.EqualFold(scheme, known) {
			scheme = known
		}
	}
	return scheme, field[1], true
}

// BearerCredential returns the credential of an Authorization header whose
// scheme is Bearer, in any case, and "" for any other header. It reads the
// header as the wrappers of Auth do, so code that needs the bearer itself
// (to pass it on, or to tell a key by its prefix) never disagrees with them.
func BearerCredential(header string) string {
	scheme, credential, ok := splitAuthorization(header)
	if !ok || scheme != "Bearer" {
		return ""
	}
	return credential
}

// decodeBasic decodes a Basic credential into its user name and password;
// ok is false when it is not base64 or holds no colon.
func decodeBasic(credential string) (name, password string, ok bool) {
	b, err := base64.StdEncoding.DecodeString(credential)
	if err != nil {
		return "", "", false
	}
	return strings.Cut(string(b), ":")
}

// maxLoggedName is the most bytes of a user name a log line carries: the
// longest e-mail address there is.
const maxLoggedName = 254

// logName cuts an attempted user name (or any caller's word) to
// maxLoggedName bytes, on a rune boundary, before it is logged. A key sent
// in the place of a name (curl -u KEY:) is written as its prefix alone.
func logName(s string) string {
	s = logger.RedactKeys(s)
	if len(s) <= maxLoggedName {
		return s
	}
	cut := maxLoggedName
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// retryAfter is a Retry-After value in whole seconds, at least one.
func retryAfter(d time.Duration) string {
	secs := int64((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return strconv.FormatInt(secs, 10)
}

// Sign-in lockout: LoginFailureLimit failed passwords for one user within
// LoginFailureWindow lock its password sign-in for LoginLockDuration from
// the lock; the lock then ends by itself. A successful sign-in clears the
// count.
const (
	LoginFailureWindow = 15 * time.Minute
	LoginFailureLimit  = 5
	LoginLockDuration  = 15 * time.Minute
)

// activityLock reports whether the activity's lock holds at now, and until
// when.
func activityLock(a user.Activity, now time.Time) (time.Time, bool) {
	if !a.Locked {
		return time.Time{}, false
	}
	until := a.LockedAt.Add(LoginLockDuration)
	return until, now.Before(until)
}

// failuresInWindow is the count of failed passwords that still counts at
// now: none once a lock has ended or the window has passed, as
// recordFailedLoginLocked counts them.
func failuresInWindow(a user.Activity, now time.Time) int {
	if a.Locked && !now.Before(a.LockedAt.Add(LoginLockDuration)) {
		return 0
	}
	if a.FirstFailedLogin.IsZero() || now.Sub(a.FirstFailedLogin) > LoginFailureWindow {
		return 0
	}
	return a.FailedLoginCount
}

// recordFailedLoginLocked counts a failed password for the user, creating
// its activity record when there is none, and sets the lock at the
// LoginFailureLimit-th failure within LoginFailureWindow. The caller holds
// loginMu.
func (auth *Auth) recordFailedLoginLocked(st IdentityStore, accountID, userID string) {
	now := auth.clock()
	a, err := st.GetActivity(accountID, userID)
	if err != nil {
		a = user.Activity{ID: userID}
	}
	if a.Locked && !now.Before(a.LockedAt.Add(LoginLockDuration)) {
		// The lock has ended: the count starts again.
		a.Locked = false
		a.LockedAt = time.Time{}
		a.FailedLoginCount = 0
	}
	if a.FirstFailedLogin.IsZero() || now.Sub(a.FirstFailedLogin) > LoginFailureWindow || a.FailedLoginCount == 0 {
		a.FirstFailedLogin = now
		a.FailedLoginCount = 0
	}
	a.FailedLoginCount++
	a.LastFailedLogin = now
	if a.FailedLoginCount >= LoginFailureLimit && !a.Locked {
		a.Locked = true
		a.LockedAt = now
		auth.l.InfoE().Int("failedAttempts", a.FailedLoginCount).Str("userID", userID).Msg("account locked after failed attempts")
	}
	if err := st.PutActivity(accountID, a); err != nil {
		auth.l.InfoE().Str("userID", userID).Err(err).Msg("failed login: error updating activity")
	}
}

// clearFailedLoginsLocked ends the user's count and any lock after a
// successful password sign-in. The caller holds loginMu.
func (auth *Auth) clearFailedLoginsLocked(st IdentityStore, accountID, userID string) {
	a, err := st.GetActivity(accountID, userID)
	if err != nil || (a.FailedLoginCount == 0 && !a.Locked && a.FirstFailedLogin.IsZero()) {
		return
	}
	a.FailedLoginCount = 0
	a.FirstFailedLogin = time.Time{}
	a.Locked = false
	a.LockedAt = time.Time{}
	if err := st.PutActivity(accountID, a); err != nil {
		auth.l.InfoE().Str("userID", userID).Err(err).Msg("sign-in: error clearing failed logins")
	}
}
