// Middleware for IDs
package client

import (
	"context"
	"net/http"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
)

type IDConfig struct {
	BasicAuth bool
	Store     IdentityStore
	Logger    *logger.Logger
}

type ID struct {
	basicAuth bool
	st        IdentityStore
	l         *logger.Logger
}

func NewID(idConfig IDConfig) ID {
	var id ID
	if idConfig.BasicAuth {
		id.basicAuth = true
		id.st = idConfig.Store
	} else {
		id.basicAuth = false
	}
	id.l = idConfig.Logger
	return id
}

type IDContextKey struct {
	Key string
}

var (
	idContextUserID           IDContextKey = IDContextKey{Key: "userID"}
	idContextAccountID        IDContextKey = IDContextKey{Key: "accountID"}
	idContextAccountPublicKey IDContextKey = IDContextKey{Key: "accountPublicKey"}
)

// Middleware puts the account and the user of a request in its context.
// The account comes from the X-Blackbox-AccountID header, else the path, else
// the query. For a request with Basic credentials the user (and its account)
// is taken from the pair's e-mail address alone, never from a header, the
// path or the query, so that the password checked is that user's. Otherwise
// the user comes from the X-Blackbox-UserID header, the path, the query, or
// the subject of a bearer token, in that order.
func (id *ID) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		q := r.URL.Query()
		userID := ""
		accountID := ""
		accountPublicKey := ""
		accountIDHeader := r.Header.Get("X-Blackbox-AccountID")
		if accountIDHeader != "" {
			accountID = accountIDHeader
		} else if vars["accountID"] != "" {
			accountID = vars["accountID"]
		} else if q.Get("accountID") != "" {
			accountID = q.Get("accountID")
		}
		accountPublicKey = accountID
		scheme, credential, _ := splitAuthorization(r.Header.Get("authorization"))
		if scheme == "Basic" {
			if id.basicAuth && id.st != nil {
				if name, _, ok := decodeBasic(credential); ok {
					if u, acctID, err := id.st.GetUserByEmail(name); err != nil {
						id.l.RefusedE(r).Str("email", logName(name)).Err(err).Msg("id failed: error getting user id via email")
					} else {
						userID = u.ID
						accountID = acctID
					}
				}
			}
		} else if userIDHeader := r.Header.Get("X-Blackbox-UserID"); userIDHeader != "" {
			userID = userIDHeader
		} else if vars["userID"] != "" {
			userID = vars["userID"]
		} else if q.Get("userID") != "" {
			userID = q.Get("userID")
		} else if scheme == "Bearer" && IsAPIKey(credential) {
			// An API key names its identity and its account itself, once
			// the bearer check has resolved it.
		} else if scheme == "Bearer" {
			// Whom it names; whether it is taken here the bearer check says.
			if claims, err := user.ValidateBoundToken(credential, accountPublicKey); err != nil {
				id.l.RefusedE(r).Err(err).Msg("unable to get id from token")
			} else {
				userID = claims.Subject
			}
		}
		ea := r.WithContext(context.WithValue(r.Context(), idContextUserID, userID))
		eb := r.WithContext(context.WithValue(ea.Context(), idContextAccountID, accountID))
		next.ServeHTTP(w, eb.WithContext(context.WithValue(eb.Context(), idContextAccountPublicKey, accountPublicKey)))
	})
}

// Account ID
func AccountIDFromContext(ctx context.Context) string {
	// ctx.Value returns nil if ctx has no value for the key;
	if accountID, ok := ctx.Value(idContextAccountID).(string); ok {
		return accountID
	}
	return ""
}

// User ID
func UserIDFromContext(ctx context.Context) string {
	// ctx.Value returns nil if ctx has no value for the key;
	if userID, ok := ctx.Value(idContextUserID).(string); ok {
		return userID
	}
	return ""
}
func AccountPublicKeyFromContext(ctx context.Context) string {
	// ctx.Value returns nil if ctx has no value for the key;
	if accountPublicKey, ok := ctx.Value(idContextAccountPublicKey).(string); ok {
		return accountPublicKey
	}
	return ""
}
