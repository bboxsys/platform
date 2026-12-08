package admin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signInFixture sends requests through the admin's whole handler chain,
// each from an address of its own unless the test names one, so that the
// address limit is under test only where a test means it.
type signInFixture struct {
	as    *AdminServer
	tries int
}

func newSignInFixture(t *testing.T) *signInFixture {
	t.Helper()
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	return &signInFixture{as: as}
}

func basicAuthorization(name, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":"+password))
}

func (f *signInFixture) send(method, path, authorization string, header map[string]string) *httptest.ResponseRecorder {
	f.tries++
	r := httptest.NewRequest(method, path, nil)
	r.RemoteAddr = fmt.Sprintf("198.51.%d.%d:40000", f.tries/250, f.tries%250+1)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return rr
}

func (f *signInFixture) login(email, password string) *httptest.ResponseRecorder {
	return f.send(http.MethodGet, "/api/v1/login", basicAuthorization(email, password), nil)
}

// TestMalformedBasicOnTheRouter: the four cells (two headers, two routes) answer 401
// through the admin's handler chain.
func TestMalformedBasicOnTheRouter(t *testing.T) {
	f := newSignInFixture(t)
	for _, header := range []string{"Basic !!!!", "Basic " + base64.StdEncoding.EncodeToString([]byte("no-colon"))} {
		for _, path := range []string{"/api/v1/login", "/api/v1/noop"} {
			assert.Equal(t, http.StatusUnauthorized, f.send(http.MethodGet, path, header, nil).Code, "%s %s", path, header)
		}
	}
}

// TestSignInLockoutOnTheRouter covers 0041 with the real store: the first
// administrator, a user made in the store (no activity record, as an
// invited user has none) and a user made through the API are refused from
// the sixth try with 403 and Retry-After, and sign in again once the lock's
// time has passed. An administrator unlocks a user that has no record.
func TestSignInLockoutOnTheRouter(t *testing.T) {
	f := newSignInFixture(t)
	st := f.as.Store()
	admin := f.as.AdminAccountID()
	tenant := makeAccount(t, f.as, "tenant-lock")
	_, err := st.NewUser(&user.UserConfig{Email: "stored@tenant-lock.example.com", Password: "stored-pass", AccountID: tenant, Roles: []string{user.RoleUser}})
	require.NoError(t, err)

	root := f.login(testAdminEmail, testAdminPassword)
	require.Equal(t, http.StatusOK, root.Code, root.Body.String())
	var session SessionResponse
	require.NoError(t, json.Unmarshal(root.Body.Bytes(), &session))
	body := `{"email":"api@tenant-lock.example.com","password":"api-pass-1","roles":["user"],"account_id":"` + tenant + `"}`
	r := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+session.Token)
	r.Header.Set("X-Blackbox-AccountID", admin)
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())

	for _, u := range []struct{ email, password, account string }{
		{testAdminEmail, testAdminPassword, admin},
		{"stored@tenant-lock.example.com", "stored-pass", tenant},
		{"api@tenant-lock.example.com", "api-pass-1", tenant},
	} {
		t.Run(u.email, func(t *testing.T) {
			for i := 0; i < 5; i++ {
				require.Equal(t, http.StatusUnauthorized, f.login(u.email, "wrong-password").Code, "try %d", i+1)
			}
			locked := f.login(u.email, u.password)
			require.Equal(t, http.StatusForbidden, locked.Code)
			assert.JSONEq(t, `{"error":"account locked"}`, locked.Body.String())
			assert.NotEmpty(t, locked.Header().Get("Retry-After"))

			// The lock's time passes.
			id := u.account + ":" + u.email
			if found, _, err := st.GetUserByEmail(u.email); err == nil {
				id = found.ID
			}
			a, err := st.GetActivity(u.account, id)
			require.NoError(t, err)
			require.True(t, a.Locked)
			a.LockedAt = a.LockedAt.Add(-16 * time.Minute)
			require.NoError(t, st.PutActivity(u.account, a))
			require.Equal(t, http.StatusOK, f.login(u.email, u.password).Code, "the lock ends by itself")
		})
	}

	t.Run("unlock makes the record", func(t *testing.T) {
		u, err := st.NewUser(&user.UserConfig{Email: "norecord@tenant-lock.example.com", Password: "pw-norecord", AccountID: tenant, Roles: []string{user.RoleUser}})
		require.NoError(t, err)
		_, err = st.GetActivity(tenant, u.ID)
		require.Error(t, err, "no record before")
		path := "/api/v1/accounts/" + tenant + "/users/" + url.PathEscape(u.ID) + "/unlock"
		rr := f.send(http.MethodPost, path, "Bearer "+session.Token, map[string]string{"X-Blackbox-AccountID": admin})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		_, err = st.GetActivity(tenant, u.ID)
		require.NoError(t, err)
		rr = f.send(http.MethodPost, "/api/v1/accounts/"+tenant+"/users/nobody/unlock", "Bearer "+session.Token, map[string]string{"X-Blackbox-AccountID": admin})
		require.Equal(t, http.StatusNotFound, rr.Code)
	})
}

// TestSignInLimitOnTheRouter: from one address the eleventh password try
// within a minute is answered 429 before any password check.
func TestSignInLimitOnTheRouter(t *testing.T) {
	f := newSignInFixture(t)
	try := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/login", nil)
		r.RemoteAddr = "203.0.113.50:40000"
		r.Header.Set("Authorization", basicAuthorization("nobody@example.com", "x"))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	for i := 0; i < 10; i++ {
		require.Equal(t, http.StatusUnauthorized, try().Code)
	}
	rr := try()
	require.Equal(t, http.StatusTooManyRequests, rr.Code)
	assert.JSONEq(t, `{"error":"too many sign-in attempts"}`, rr.Body.String())
	assert.NotEmpty(t, rr.Header().Get("Retry-After"))
}

// TestCreateTokenOnlyForTheSignedInUser covers 0024: POST
// /api/v1/users/{userID}/token answers a token only when the Basic pair, the
// path and the X-Blackbox-UserID header (when sent) all name one user. Any
// other combination answers 401 or 403 and no token; another account's user
// in the path answers 403, not 500.
func TestCreateTokenOnlyForTheSignedInUser(t *testing.T) {
	f := newSignInFixture(t)
	st := f.as.Store()
	tenant := makeAccount(t, f.as, "tenant-token")
	other := makeAccount(t, f.as, "tenant-token-other")
	member, err := st.NewUser(&user.UserConfig{Email: "member@tenant-token.example.com", Password: "member-pass", AccountID: tenant, Roles: []string{user.RoleUser}})
	require.NoError(t, err)
	tenantAdmin, err := st.NewUser(&user.UserConfig{Email: "admin@tenant-token.example.com", Password: "admin-pass", AccountID: tenant, Roles: []string{user.RoleAdministrator}})
	require.NoError(t, err)
	stranger, err := st.NewUser(&user.UserConfig{Email: "admin@other.example.com", Password: "other-pass", AccountID: other, Roles: []string{user.RoleAdministrator}})
	require.NoError(t, err)

	ids := map[string]string{"member": member.ID, "admin": tenantAdmin.ID, "stranger": stranger.ID}
	pairs := map[string]string{
		"member":   basicAuthorization(member.Email, "member-pass"),
		"admin":    basicAuthorization(tenantAdmin.Email, "admin-pass"),
		"wrong":    basicAuthorization(member.Email, "not-the-password"),
		"stranger": basicAuthorization(stranger.Email, "other-pass"),
	}
	for pairName, pair := range pairs {
		for pathName, pathID := range ids {
			for _, headerName := range []string{"", "member", "admin", "stranger"} {
				name := fmt.Sprintf("pair=%s path=%s header=%s", pairName, pathName, headerName)
				t.Run(name, func(t *testing.T) {
					header := map[string]string{"X-Blackbox-AccountID": tenant}
					if headerName != "" {
						header["X-Blackbox-UserID"] = ids[headerName]
					}
					rr := f.send(http.MethodPost, "/api/v1/users/"+url.PathEscape(pathID)+"/token", pair, header)
					// The wrong pair's failures must not lock the member
					// for the cases that follow.
					require.NoError(t, st.PutActivity(tenant, user.Activity{ID: member.ID}))
					same := pairName == pathName && (headerName == "" || headerName == pathName)
					if same {
						require.Equal(t, http.StatusCreated, rr.Code)
						var tok struct {
							Token string `json:"token"`
						}
						require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &tok))
						require.NotEmpty(t, tok.Token)
						return
					}
					assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, rr.Code)
					assert.False(t, strings.Contains(rr.Body.String(), "token"), "no token")
					if pairName != "wrong" && pathName != pairName {
						assert.Equal(t, http.StatusForbidden, rr.Code)
					}
				})
			}
		}
	}
}
