package admin

import (
	"errors"
	"fmt"
	"time"
)

// MaxUserTokenTTL bounds the lifetime UserToken gives a token.
const MaxUserTokenTTL = time.Hour

// ErrUserTokenTTL is UserToken's error for a ttl that is not more than
// zero and at most MaxUserTokenTTL.
var ErrUserTokenTTL = fmt.Errorf("admin: a user token's ttl must be more than zero and at most %s", MaxUserTokenTTL)

// UserToken returns a user JWT for a user of accountID, as a sign-in
// issues one (the user's stored claims and roles, signed by the account's
// key, issued by the account), valid for ttl, which must be more than
// zero and at most MaxUserTokenTTL. It is for a process that hosts the
// admin and acts as a user it has authenticated another way (a chat bot,
// for a linked user; docs/TELEGRAM.md section 4). It is a method, never a
// route or an assistant tool: it writes nothing (not the user record, the
// activity or a login count), logs nothing, and no error of it carries
// the token. userID is the user's id as GetUserByID takes it. An unknown
// account or user is an error.
func (adminServer *AdminServer) UserToken(accountID, userID string, ttl time.Duration) (string, error) {
	if ttl <= 0 || ttl > MaxUserTokenTTL {
		return "", ErrUserTokenTTL
	}
	if accountID == "" || userID == "" {
		return "", errors.New("admin: user token: an account and a user are required")
	}
	if _, err := adminServer.st.GetAccountByID(accountID); err != nil {
		return "", errors.New("admin: user token: no such account")
	}
	u, err := adminServer.st.GetUserByID(accountID, userID)
	if err != nil || u.ID == "" || u.AccountID != accountID || u.Claims == nil {
		return "", errors.New("admin: user token: no such user")
	}
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return "", errors.New("admin: user token: reading the account key failed")
	}
	issuer, err := kp.PublicKey()
	if err != nil {
		return "", errors.New("admin: user token: reading the account key failed")
	}
	// user.NewUserToken writes the expiry and issuer into the user's own
	// claims; a copy is encoded instead, so the user read here is left as
	// it was (Encode writes the copy's issuer, issue time and id).
	claims := *u.Claims
	claims.Expires = time.Now().Add(ttl).Unix()
	claims.IssuerAccount = issuer
	token, err := claims.Encode(kp)
	if err != nil {
		return "", errors.New("admin: user token: signing failed")
	}
	return token, nil
}
