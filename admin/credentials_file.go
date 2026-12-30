package admin

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

// The credentials routes hand a NATS credentials file once, in their one
// answer: a JWT minted at the call that expires after the session lifetime,
// and the identity's seed. Nothing keeps the file and no list carries it.
// A user gets only their own; an administrator gets a service's of an
// account they administer, never another user's or an agent's. A service's
// file carries user.ServiceFilePermissions: its own inbox and the API of its
// own name, unless an administrator wrote the service's lists.

// MyCredentials serves POST /api/v1/users/me/credentials: the caller's own
// file. Only a user on record may call it.
func (adminServer *AdminServer) MyCredentials(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		adminServer.logCredentials(c, c.PublicKey, "refused: not a user")
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	u, file, err := adminServer.signOwnCredentials(c, ClaimsFromContext(r.Context()))
	switch {
	case errors.Is(err, ErrUserNotFound):
		adminServer.logCredentials(c, c.ID, "not found")
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	case errors.Is(err, errSessionOver):
		// Revoked since the bearer check read the record.
		adminServer.logCredentials(c, c.ID, "refused: the session was revoked")
		writeErrorJSON(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	adminServer.writeCredentialsFile(w, c, u.ID, u.Email, file, err)
}

// errSessionOver is a session that was revoked before the file it asked for
// was signed.
var errSessionOver = errors.New("admin: the session was revoked")

// signOwnCredentials makes the caller's own file: claims are those of the
// session that asks for it. The record is read and the JWT signed under the
// lock every write of a user takes, as signServiceBearer does, so a file is
// refused where the session was revoked, or ends with a revocation that
// follows. ErrUserNotFound and errSessionOver are its refusals; with any
// other error the user is answered too.
func (adminServer *AdminServer) signOwnCredentials(c idCaller, claims *user.UserClaims) (*user.User, []byte, error) {
	adminServer.st.users.RLock()
	defer adminServer.st.users.RUnlock()
	u, err := adminServer.st.GetUserByPublicKey(c.Account, c.PublicKey)
	if err != nil || u == nil || u.PublicKey != c.PublicKey {
		return nil, nil, ErrUserNotFound
	}
	if claims == nil || claims.IssuedAt < u.TokensValidAfter {
		return nil, nil, errSessionOver
	}
	file, err := adminServer.signCredentialsFile(c.Account, &u.UserBase, u.Email, true)
	return u, file, err
}

// ServiceCredentialsFile serves POST /api/v1/services/{id}/credentials: a
// service's file, for an administrator of its account. {id} is the
// service's id, looked up in the caller's account or, for a super
// administrator, the one ?account_id= names. An identity the host names in a
// service process, or named in one at any start before, answers 403 to
// anybody but a super administrator: who holds the seed holds what the host
// gives the identity, now or at its next start.
func (adminServer *AdminServer) ServiceCredentialsFile(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	id := mux.Vars(r)["id"]
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		adminServer.logCredentials(c, id, "refused")
		return
	}
	svc, err := adminServer.st.GetServiceByID(account, id)
	if err != nil || svc == nil || svc.ID != id || svc.PublicKey == "" {
		adminServer.logCredentials(c, id, "not found")
		writeErrorJSON(w, http.StatusNotFound, "service not found")
		return
	}
	if !c.Super && adminServer.everNamed(account, svc.PublicKey) {
		adminServer.logCredentials(c, id, "refused: a service process's identity")
		writeErrorJSON(w, http.StatusForbidden, "a super administrator is required for the credentials of a service process")
		return
	}
	file, err := adminServer.signCredentialsFile(account, &svc.UserBase, svc.Name, false)
	adminServer.writeCredentialsFile(w, c, svc.ID, svc.Name, file, err)
}

// signCredentialsFile is credentialsFile with the account's key and the
// session lifetime.
func (adminServer *AdminServer) signCredentialsFile(account string, id *user.UserBase, name string, isUser bool) ([]byte, error) {
	kp, err := adminServer.st.GetAccountKeyPair(account)
	if err != nil {
		return nil, fmt.Errorf("reading the account key: %w", err)
	}
	return credentialsFile(id, name, isUser, kp, time.Duration(adminServer.tokenMinutes)*time.Minute)
}

// writeCredentialsFile answers the file, named {name}.creds, or 500 for the
// err it could not be made with.
func (adminServer *AdminServer) writeCredentialsFile(w http.ResponseWriter, c idCaller, targetID, name string, file []byte, err error) {
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("target", targetID).Msg("credentials: minting failed")
		adminServer.logCredentials(c, targetID, "failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the credentials could not be made")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="`+credentialsFileName(name)+`.creds"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file)
	adminServer.logCredentials(c, targetID, "issued")
}

// credentialsFile mints the identity's JWT for ttl (a user's with
// MintUserToken, a service's with user.ServiceFilePermissions for the
// name) and formats it with the seed as a NATS credentials file.
func credentialsFile(id *user.UserBase, name string, isUser bool, kp nkeys.KeyPair, ttl time.Duration) ([]byte, error) {
	var token string
	var err error
	switch {
	case ttl <= 0:
		err = errors.New("credentials: a file needs a lifetime")
	case isUser:
		token, err = id.MintUserToken(kp, ttl)
	default:
		// The file leaves the process: its holder hears its own inbox and
		// the API of its own name, never the whole account.
		token, err = id.IssueToken(kp, user.ServiceFilePermissions(id.Permissions, id.PublicKey, name), time.Now().Add(ttl))
	}
	if err != nil {
		return nil, err
	}
	return jwt.FormatUserConfig(token, []byte(id.Seed))
}

// credentialsFileName keeps a name to the characters a file name in a
// header may hold.
func credentialsFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '_', r == '-', r == '@', r == '+':
			return r
		}
		return '_'
	}, name)
	if strings.Trim(name, ".") == "" {
		return "credentials"
	}
	return name
}

// logCredentials writes the one line of a credentials call: who, whose,
// and the outcome. Never the file.
func (adminServer *AdminServer) logCredentials(c idCaller, targetID, outcome string) {
	adminServer.Logger.InfoE().
		Str("caller", c.ID).
		Str("target", targetID).
		Str("outcome", outcome).
		Msg("credentials file")
}
