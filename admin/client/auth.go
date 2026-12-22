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
	Identities      IdentityLookup
	Logger          *logger.Logger
	TrustedAccounts []string
}

// IdentityLookup finds the identity (user, agent or service) behind a
// token's subject in an account; *admin.Store satisfies it. With one, a
// bearer is refused when the token has no expiry, when no identity of the
// account has the subject's public key, and when the token was issued
// before the identity's TokensValidAfter. There is no cache: a deletion
// or a revocation acts on the next request.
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
	auth.trustedAccounts = authConfig.TrustedAccounts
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
// On success it returns r with the token's subject as the context's user,
// ValidTokenFromContext true and the claims; otherwise it has answered 401.
func (auth *Auth) bearer(w http.ResponseWriter, r *http.Request, credential string) (*http.Request, bool) {
	publicKey := AccountPublicKeyFromContext(r.Context())
	if !auth.IsPublicKeyTrusted(publicKey) {
		auth.l.InfoE().Str("publicKey", publicKey).Msg("authorization failed: account public key is not trusted")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	claims, err := user.ValidateUserToken(credential, publicKey)
	if err != nil {
		auth.l.InfoE().Err(err).Msg("authorization failed: error validating token from token string")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	if ids := auth.lookup(); ids != nil {
		if claims.Expires == 0 {
			auth.l.InfoE().Str("subject", claims.Subject).Msg("authorization failed: the token has no expiry")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
		id, err := ids.GetUserByPublicKey(AccountIDFromContext(r.Context()), claims.Subject)
		if err != nil || id == nil || id.PublicKey == "" || id.PublicKey != claims.Subject {
			auth.l.InfoE().Str("subject", claims.Subject).Msg("authorization failed: no identity on record")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
		if claims.IssuedAt < id.TokensValidAfter {
			auth.l.InfoE().Str("subject", claims.Subject).Msg("authorization failed: the token was issued before the identity's sessions were revoked")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return nil, false
		}
	}
	ctx := context.WithValue(r.Context(), idContextUserID, claims.Subject)
	ctx = context.WithValue(ctx, authContextValidTokenKey, true)
	ctx = context.WithValue(ctx, authContextClaimsKey, claims)
	return r.WithContext(ctx), true
}

type AuthContextKey struct {
	Key string
}

var (
	authContextNoAuthKey         AuthContextKey = AuthContextKey{Key: "noauth"}
	authContextValidTokenKey     AuthContextKey = AuthContextKey{Key: "validtoken"}
	authContextClaimsKey         AuthContextKey = AuthContextKey{Key: "claims"}
	authContextValidBasicAuthKey AuthContextKey = AuthContextKey{Key: "validbasicauth"}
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
			auth.l.Info("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Basic":
			if rr, ok := auth.basicSignIn(w, r, credential); ok {
				h(w, rr)
			}
		case "Bearer":
			auth.l.Info("authorization failed: basic auth only supported on this endpoint")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		default:
			auth.l.InfoE().Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		}
	}
}

// Bearer Auth Only
func (auth *Auth) Bearer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorizationHeader := r.Header.Get("authorization")
		if authorizationHeader == "" {
			auth.l.Info("authorization failed: bearer token required but not provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		scheme, credential, ok := splitAuthorization(authorizationHeader)
		if !ok {
			auth.l.Info("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Bearer":
			if rr, ok := auth.bearer(w, r, credential); ok {
				h(w, rr)
			}
		case "Basic":
			auth.l.Info("authorization failed: basic auth not supported on this endpoint")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		default:
			auth.l.InfoE().Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
			http.Error(w, unauthorized, http.StatusUnauthorized)
		}
	}
}

// Basic -or- Bearer
func (auth *Auth) BasicOrBearer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorizationHeader := r.Header.Get("authorization")
		if authorizationHeader == "" {
			auth.l.Info("authorization failed: bearer token required but not provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		scheme, credential, ok := splitAuthorization(authorizationHeader)
		if !ok {
			auth.l.Info("authorization failed: no authorization scheme provided")
			http.Error(w, unauthorized, http.StatusUnauthorized)
			return
		}
		switch scheme {
		case "Basic":
			if rr, ok := auth.basicSignIn(w, r, credential); ok {
				h(w, rr)
			}
		case "Bearer":
			if rr, ok := auth.bearer(w, r, credential); ok {
				h(w, rr)
			}
		default:
			auth.l.InfoE().Str("scheme", logName(scheme)).Msg("authorization failed: authorization scheme not supported")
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
// account. ok is false without a store and for any other identity.
func (auth *Auth) userOnRecord(r *http.Request) (*user.User, bool) {
	st := auth.store()
	if st == nil {
		return nil, false
	}
	accountID := AccountIDFromContext(r.Context())
	publicKey := UserIDFromContext(r.Context())
	if accountID == "" || publicKey == "" {
		return nil, false
	}
	u, err := st.GetUserByPublicKey(accountID, publicKey)
	if err != nil || u == nil || u.PublicKey != publicKey || u.Email == "" {
		return nil, false
	}
	return u, true
}

// IsSuperAdmin reports whether the caller of a request the Bearer middleware
// passed is a super administrator: a user on record of the ADMIN account
// with the administrator role. Being in the ADMIN account is not enough, and
// agents and services never are, whatever their account or roles. The role
// is the record's, read now, never the token's. False without a store.
func (auth *Auth) IsSuperAdmin(r *http.Request, adminAccountID string) bool {
	if adminAccountID == "" || AccountIDFromContext(r.Context()) != adminAccountID {
		return false
	}
	u, ok := auth.userOnRecord(r)
	return ok && user.HasRole(u.Roles, user.RoleAdministrator)
}

// RequireSuperAdmin wraps a Bearer-authenticated handler and only allows
// super administrators (IsSuperAdmin): users on record of the ADMIN account
// with the administrator role. Without a store every caller gets 403.
func (auth *Auth) RequireSuperAdmin(adminAccountID string, h http.HandlerFunc) http.HandlerFunc {
	return auth.Bearer(func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsSuperAdmin(r, adminAccountID) {
			auth.l.InfoE().Str("accountID", AccountIDFromContext(r.Context())).Msg("authorization failed: super admin required")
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
// store.
func (auth *Auth) RequireRole(adminAccountID string, role string, h http.HandlerFunc) http.HandlerFunc {
	return auth.Bearer(func(w http.ResponseWriter, r *http.Request) {
		accountID := AccountIDFromContext(r.Context())
		u, ok := auth.userOnRecord(r)
		if !ok {
			auth.l.InfoE().Str("accountID", accountID).Msg("authorization failed: a user on record is required")
			http.Error(w, forbidden, http.StatusForbidden)
			return
		}
		if !auth.IsSuperAdmin(r, adminAccountID) && !user.HasRole(u.Roles, role) {
			auth.l.InfoE().Str("userID", u.PublicKey).Str("role", role).Msg("authorization failed: user does not have required role")
			http.Error(w, forbidden, http.StatusForbidden)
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
		auth.l.Info("authorization failed: basic auth not supported on this endpoint")
		http.Error(w, unauthorized, http.StatusUnauthorized)
		return nil, false
	}
	if ok, wait := auth.limits().take(clientip.FromRequest(r).String()); !ok {
		auth.l.Info("authorization failed: too many sign-in attempts from the address")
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
// credential; ok is false unless the header is exactly two fields.
func splitAuthorization(header string) (scheme, credential string, ok bool) {
	field := strings.Split(header, " ")
	if len(field) != 2 {
		return "", "", false
	}
	return field[0], field[1], true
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
// maxLoggedName bytes, on a rune boundary, before it is logged.
func logName(s string) string {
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
