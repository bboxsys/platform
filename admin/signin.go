package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
)

// Signing a session. A sign-in checks who somebody is first and signs their
// token later. The user's record is read before the check, and the token is
// signed under the lock every write of a user takes, only while the record
// still says what it said: its key, its TokensValidAfter and, for a sign-in
// with a password, the password. A revocation takes its time under that lock
// (revokeUserSessions), so it is either seen here, or dated no earlier than
// the token.

// errSignInOver is a sign-in whose user was deleted, whose sessions were
// revoked or whose password was changed before its token was signed. It is
// made again.
var errSignInOver = errors.New("the sessions were ended or the password was changed during the sign-in: sign in again")

// passwordSignIn is what a sign-in with a password rests on: the user's
// record and the hash of the password, as they were before the check.
type passwordSignIn struct {
	user *user.User
	hash string
}

type passwordSignInKey struct{}

// beforePassword reads the record and the password of the user a request
// with Basic credentials names, before h checks the password. It wraps every
// route that answers a token for a password (Login, CreateToken). Of any other
// request it reads nothing: its user is a header's or the query's word.
func (adminServer *AdminServer) beforePassword(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		accountID, userID := AccountIDFromContext(r.Context()), UserIDFromContext(r.Context())
		if accountID != "" && userID != "" && isBasic(r.Header.Get("Authorization")) {
			u, err := adminServer.st.GetUserByID(accountID, userID)
			if err == nil {
				var password user.UserPassword
				if password, err = adminServer.st.GetUserPassword(accountID, userID); err == nil {
					r = r.WithContext(context.WithValue(r.Context(), passwordSignInKey{}, &passwordSignIn{user: u, hash: password.PasswordHash}))
				}
			}
			if err != nil && !notOnRecord(err) {
				adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("sign-in: error reading the user before the password")
			}
		}
		h(w, r)
	}
}

// isBasic reports whether an Authorization header is a Basic one, as the
// wrappers of Auth read it: two fields, the scheme in any case.
func isBasic(header string) bool {
	field := strings.Fields(header)
	return len(field) == 2 && strings.EqualFold(field[0], "Basic")
}

// passwordSignInOf is what beforePassword read, nil when it read nothing.
func passwordSignInOf(r *http.Request) *passwordSignIn {
	s, _ := r.Context().Value(passwordSignInKey{}).(*passwordSignIn)
	return s
}

// signSession signs the token of a sign-in: u is the user as the sign-in
// read it, password what one with a password rests on, nil for any other. It
// answers the record as it is now and the token, or errSignInOver.
func (adminServer *AdminServer) signSession(u *user.User, password *passwordSignIn) (*user.User, string, error) {
	adminServer.st.users.RLock()
	defer adminServer.st.users.RUnlock()
	now, err := adminServer.st.GetUserByID(u.AccountID, u.ID)
	if notOnRecord(err) {
		return nil, "", errSignInOver
	}
	if err != nil {
		return nil, "", err
	}
	if now.PublicKey != u.PublicKey || now.TokensValidAfter != u.TokensValidAfter {
		return nil, "", errSignInOver
	}
	if password != nil {
		stored, err := adminServer.st.GetUserPassword(u.AccountID, u.ID)
		if notOnRecord(err) || err == nil && stored.PasswordHash != password.hash {
			return nil, "", errSignInOver
		}
		if err != nil {
			return nil, "", err
		}
	}
	kp, err := adminServer.st.GetAccountKeyPair(u.AccountID)
	if err != nil {
		return nil, "", err
	}
	token, err := now.MintToken(kp, time.Duration(adminServer.tokenMinutes)*time.Minute)
	if err != nil {
		return nil, "", err
	}
	return now, token, nil
}

// refuseSignInOver answers 401, as a wrong password is answered, and reports
// true when err is errSignInOver.
func (adminServer *AdminServer) refuseSignInOver(w http.ResponseWriter, u *user.User, err error) bool {
	if !errors.Is(err, errSignInOver) {
		return false
	}
	adminServer.Logger.InfoE().Str("userID", u.ID).Msg("sign-in: refused, the sessions were ended or the password was changed meanwhile")
	http.Error(w, server.Unauthorized, http.StatusUnauthorized)
	return true
}
