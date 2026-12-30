package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
)

// Bearers for one service (docs/INSTALLATION.md): a caller exchanges its own
// token for one that is good at a single service, where the services of a
// product are processes apart. The admin server signs it with the account's
// key as it does every token; the name of the service is its audience.
//
// The exchange widens nothing: the token is the caller's own, with the roles
// on record, no right on NATS, and it ends with the token it was exchanged
// for at the latest. One made for a service is never exchanged again.

// BoundTokenLifetime is how long such a token lasts at most. A client asks
// for the next one before that.
const BoundTokenLifetime = 10 * time.Minute

// serviceTokenBodyLimit bounds the body of POST service-tokens.
const serviceTokenBodyLimit = 1 << 10

var audienceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// The errors of BindToken. None carries a token.
var (
	errBindOff     = errors.New("admin: tokens for one service are not turned on")
	errBindUnknown = errors.New("admin: no such service")
	errBindRefused = errors.New("admin: the bearer is not valid")
)

// tokenAudiences are the services a token can be made for; nil is off.
type tokenAudiences struct {
	mu   sync.RWMutex
	list []string
}

func (a *tokenAudiences) all() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.list // replaced whole, never written to
}

// SetTokenAudiences names the services a bearer can be exchanged for, by the
// name each is given as AuthConfig.Audience, and turns POST service-tokens
// on; an empty list turns it off, and without a call it is off. A name is
// lower-case letters, digits and underscores, at most 64. The step-up's
// routes take the tokens of the services named: a service asks them with the
// bearer of the person whose request it has.
func (adminServer *AdminServer) SetTokenAudiences(names []string) error {
	for _, name := range names {
		if !audienceName.MatchString(name) {
			return errors.New("admin: the name of a service in a token is lower-case letters, digits and underscores")
		}
	}
	a := &adminServer.audiences
	a.mu.Lock()
	defer a.mu.Unlock()
	a.list = slices.Clone(names)
	return nil
}

// BindToken exchanges a bearer for one that is good at the service audience
// alone (client.TokenBinder), for the process that hosts the admin server.
// An API key, and a token made for a service already, is answered as it is.
func (adminServer *AdminServer) BindToken(_ context.Context, accountID, bearer, audience string) (string, error) {
	if IsAPIKey(bearer) {
		return bearer, nil
	}
	claims, err := user.ValidateBoundToken(bearer, accountID)
	if err != nil {
		return "", errBindRefused
	}
	if claims.Audience != "" {
		return bearer, nil
	}
	t, err := adminServer.mintServiceBearer(accountID, claims, audience)
	return t.Token, err
}

// mintServiceBearer makes the token of the identity the claims name.
func (adminServer *AdminServer) mintServiceBearer(accountID string, claims *user.UserClaims, audience string) (client.ServiceToken, error) {
	names := adminServer.audiences.all()
	if len(names) == 0 {
		return client.ServiceToken{}, errBindOff
	}
	if !slices.Contains(names, audience) {
		return client.ServiceToken{}, errBindUnknown
	}
	if claims.Audience != "" || claims.Expires == 0 || !adminServer.auth.IsPublicKeyTrusted(accountID) {
		return client.ServiceToken{}, errBindRefused
	}
	for {
		token, wait, err := adminServer.signServiceBearer(accountID, claims, audience)
		if err != nil || wait == 0 {
			return token, err
		}
		time.Sleep(wait)
	}
}

// signServiceBearer reads the identity's record and signs its token, both
// under the lock every write of a user takes. A revocation takes its time
// under that lock (revokeUserSessions), so it is either stored already and
// seen here, or dated no earlier than the token, which ends with it. A wait
// above zero is how long to let go of the lock before the next try; there is
// no token then.
func (adminServer *AdminServer) signServiceBearer(accountID string, claims *user.UserClaims, audience string) (client.ServiceToken, time.Duration, error) {
	adminServer.st.users.RLock()
	defer adminServer.st.users.RUnlock()
	id, err := adminServer.st.GetUserByPublicKey(accountID, claims.Subject)
	if err != nil {
		return client.ServiceToken{}, 0, errors.New("admin: the identity could not be read")
	}
	if id == nil || id.PublicKey == "" || id.PublicKey != claims.Subject || claims.IssuedAt < id.TokensValidAfter {
		return client.ServiceToken{}, 0, errBindRefused
	}
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return client.ServiceToken{}, 0, errors.New("admin: the account's key could not be read")
	}
	now := time.Now()
	// One of the second of a revocation is refused (Auth.bearer): who signed
	// in again at once waits for the next.
	if now.Unix() == id.TokensValidAfter {
		return client.ServiceToken{}, max(time.Until(now.Truncate(time.Second).Add(time.Second)), 1), nil
	}
	expires := now.Add(BoundTokenLifetime)
	if end := time.Unix(claims.Expires, 0); end.Before(expires) {
		expires = end
	}
	token, err := id.MintBoundToken(kp, audience, expires)
	if err != nil {
		return client.ServiceToken{}, 0, errors.New("admin: the token could not be signed")
	}
	return client.ServiceToken{Token: token, Audience: audience, ExpiresIn: int64(time.Until(expires) / time.Second)}, 0, nil
}

// CreateServiceToken serves POST /api/v1/service-tokens: the caller's own
// token, good at the one service the body names. Any identity's sign-in or
// renewed token may ask; an API key may not, and a token made for a service
// is refused before this runs.
func (adminServer *AdminServer) CreateServiceToken(w http.ResponseWriter, r *http.Request) {
	if len(adminServer.audiences.all()) == 0 {
		writeErrorJSON(w, http.StatusNotFound, "tokens for one service are not turned on")
		return
	}
	var in client.ServiceTokenRequest
	if !decodeJSONBody(w, r, serviceTokenBodyLimit, &in) {
		return
	}
	claims := ClaimsFromContext(r.Context())
	if claims == nil {
		writeErrorJSON(w, http.StatusForbidden, "a sign-in is required")
		return
	}
	token, err := adminServer.mintServiceBearer(AccountIDFromContext(r.Context()), claims, in.Audience)
	switch {
	case errors.Is(err, errBindUnknown):
		writeErrorJSON(w, http.StatusBadRequest, "no such service")
		return
	case errors.Is(err, errBindRefused):
		// Revoked or deleted since the bearer check read it.
		writeErrorJSON(w, http.StatusUnauthorized, "unauthorized")
		return
	case err != nil:
		adminServer.Logger.ErrorE().Err(err).Msg("service token: none was made")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be made")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, http.StatusOK, token)
}
