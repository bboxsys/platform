package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInvitationTokenStaysOutOfTheLog (0045): lookup, redeem and revoke
// answer as they should, both retired routes answer 410 and change
// nothing, and no log entry holds an invitation's token.
func TestInvitationTokenStaysOutOfTheLog(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	logs := &logCapture{}
	as.Logger.AttachPublisher(logs, "admin_server", 0)
	tenant := makeAccount(t, as, "tenant-inv")
	other := makeAccount(t, as, "other-inv")
	as.AddHandlers()
	admin := makeTokenTestUser(t, as, tenant, "admin@tenant-inv.example.com", []string{user.RoleAdministrator})
	otherAdmin := makeTokenTestUser(t, as, other, "admin@other-inv.example.com", []string{user.RoleAdministrator})
	member := makeTokenTestUser(t, as, tenant, "member@tenant-inv.example.com", nil)
	super := makeTokenTestUser(t, as, as.AdminAccountID(), "super@example.com", []string{user.RoleAdministrator})

	requests := 0
	send := func(u *tokenTestUser, account, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		requests++
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if u != nil {
			r.Header.Set("X-Blackbox-AccountID", account)
			r.Header.Set("Authorization", "Bearer "+u.bearer)
		}
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	var tokens []string
	invite := func(email string) user.Invitation {
		t.Helper()
		rr := send(&admin, tenant, http.MethodPost, "/api/v1/invitations", `{"email":"`+email+`"}`)
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		var inv user.Invitation
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &inv))
		require.NotEmpty(t, inv.Token)
		tokens = append(tokens, inv.Token)
		return inv
	}
	noToken := func(t *testing.T, rr *httptest.ResponseRecorder) {
		t.Helper()
		var m map[string]any
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &m))
		assert.NotContains(t, m, "token")
	}

	t.Run("lookup", func(t *testing.T) {
		inv := invite("lookup@example.com")
		rr := send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{"token":"`+inv.Token+`"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		noToken(t, rr)
		assert.Contains(t, rr.Body.String(), `"id":"`+inv.ID+`"`)
		assert.Contains(t, rr.Body.String(), `"account_name":"tenant-inv"`)
		assert.Empty(t, rr.Header().Get("Deprecation"))

		assert.Equal(t, http.StatusNotFound, send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{"token":"no-such-token"}`).Code)
		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{}`).Code)
		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `not json`).Code)
		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{"token":"`+strings.Repeat("a", 1100)+`"}`).Code, "1 KiB at most")

		rr = send(nil, "", http.MethodGet, "/api/v1/invitations/"+inv.Token, "")
		require.Equal(t, http.StatusGone, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"error":"moved to POST /api/v1/invitations/lookup"}`, rr.Body.String())
		assert.Equal(t, http.StatusGone, send(nil, "", http.MethodGet, "/api/v1/invitations/no-such-token", "").Code)
	})

	t.Run("redeem", func(t *testing.T) {
		inv := invite("redeem@example.com")
		rr := send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"`+inv.Token+`","password":"pw-redeem","firstname":"Re","lastname":"Deem"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.NotContains(t, rr.Body.String(), `"seed"`)
		var session struct {
			User  map[string]any `json:"user"`
			Token string         `json:"token"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
		assert.Equal(t, "redeem@example.com", session.User["email"])
		assert.NotContains(t, session.User, "token")
		assert.NotEmpty(t, session.Token, "the new session")

		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"`+inv.Token+`","password":"pw"}`).Code, "accepted already")
		assert.Equal(t, http.StatusNotFound, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"no-such-token","password":"pw"}`).Code)
		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"password":"pw"}`).Code, "no token")
		second := invite("nopassword@example.com")
		assert.Equal(t, http.StatusBadRequest, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"`+second.Token+`"}`).Code, "no password")

		// The retired accept creates no user and leaves the invitation
		// pending.
		inv = invite("accept@example.com")
		rr = send(nil, "", http.MethodPost, "/api/v1/invitations/"+inv.Token+"/accept", `{"password":"pw-accept"}`)
		require.Equal(t, http.StatusGone, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"error":"moved to POST /api/v1/invitations/redeem"}`, rr.Body.String())
		assert.Equal(t, http.StatusGone, send(nil, "", http.MethodPost, "/api/v1/invitations/no-such-token/accept", `{"password":"pw"}`).Code)
		rr = send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{"token":"`+inv.Token+`"}`)
		assert.Contains(t, rr.Body.String(), `"status":"pending"`)
		u, _ := as.Store().GetUserByID(tenant, tenant+":accept@example.com")
		assert.True(t, u == nil || u.ID == "", "no user was created")

		third := invite("taken@example.com")
		require.Equal(t, http.StatusOK, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"`+third.Token+`","email":"dup@example.com","password":"pw"}`).Code)
		fourth := invite("dup@example.com")
		assert.Equal(t, http.StatusConflict, send(nil, "", http.MethodPost, "/api/v1/invitations/redeem", `{"token":"`+fourth.Token+`","password":"pw"}`).Code)
	})

	t.Run("revoke by id", func(t *testing.T) {
		inv := invite("revoke@example.com")
		assert.Equal(t, http.StatusNotFound, send(&admin, tenant, http.MethodDelete, "/api/v1/invitations/"+inv.Token, "").Code, "a token is not an id")
		assert.Equal(t, http.StatusNotFound, send(&otherAdmin, other, http.MethodDelete, "/api/v1/invitations/"+inv.ID, "").Code, "another account's")
		assert.Equal(t, http.StatusNotFound, send(&super, as.AdminAccountID(), http.MethodDelete, "/api/v1/invitations/"+inv.ID, "").Code, "a super administrator names the account")
		assert.Equal(t, http.StatusNoContent, send(&admin, tenant, http.MethodDelete, "/api/v1/invitations/"+inv.ID, "").Code)
		rr := send(nil, "", http.MethodPost, "/api/v1/invitations/lookup", `{"token":"`+inv.Token+`"}`)
		assert.Contains(t, rr.Body.String(), `"status":"revoked"`)

		inv = invite("revoke2@example.com")
		assert.Equal(t, http.StatusNoContent, send(&super, as.AdminAccountID(), http.MethodDelete, "/api/v1/invitations/"+inv.ID+"?account_id="+tenant, "").Code)
		assert.Equal(t, http.StatusUnauthorized, send(nil, "", http.MethodDelete, "/api/v1/invitations/"+inv.ID, "").Code)

		// Refused before the handler, as an old console's revoke by token
		// is when its session has ended: the access line still names the
		// template.
		inv = invite("revoke3@example.com")
		assert.Equal(t, http.StatusUnauthorized, send(nil, "", http.MethodDelete, "/api/v1/invitations/"+inv.Token, "").Code)
		assert.Equal(t, http.StatusForbidden, send(&member, tenant, http.MethodDelete, "/api/v1/invitations/"+inv.Token, "").Code)
	})

	require.Eventually(t, func() bool {
		return strings.Count(logs.all(), `"http request"`) >= requests
	}, 5*time.Second, 20*time.Millisecond, "every request's access line")
	all := logs.all()
	for _, tok := range tokens {
		assert.NotContains(t, all, tok, "no log entry holds an invitation token")
	}
	assert.Regexp(t, `"uri":"/api/v1/invitations/(\{|%7B)invitation(\}|%7D)/accept"`, all, "the retired routes name their template")
	assert.Regexp(t, `"uri":"/api/v1/invitations/(\{|%7B)invitation(\}|%7D)"`, all)
}
