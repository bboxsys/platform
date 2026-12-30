package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pausedStore is the admin's store as its Auth sees it, with something
// between a check and what the route does once it has passed: checked runs
// once, after the bearer's identity has been read or the password was found
// right, and before the answer reaches the route.
type pausedStore struct {
	*Store
	checked atomic.Pointer[func()]
}

func pauseChecks(as *AdminServer) *pausedStore {
	p := &pausedStore{Store: as.Store()}
	as.auth.SetStore(p)
	return p
}

func (p *pausedStore) after(f func()) { p.checked.Store(&f) }

func (p *pausedStore) pause() {
	if f := p.checked.Swap(nil); f != nil {
		(*f)()
	}
}

func (p *pausedStore) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	u, err := p.Store.GetUserByPublicKey(accountID, publicKey)
	p.pause()
	return u, err
}

func (p *pausedStore) ValidateUserPassword(accountID, userID, password string) (bool, error) {
	ok, err := p.Store.ValidateUserPassword(accountID, userID, password)
	if ok {
		p.pause()
	}
	return ok, err
}

func theNextSecond() {
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
}

// passwordRequest is a request with the member's password ("pw" unless it is
// changed), through the admin's whole handler chain.
func passwordRequest(f *vaultFixture, u *user.User, method, path, password string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", basicAuthorization(u.Email, password))
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return rr
}

// passwordSignIns are the routes that answer a token for a password.
func passwordSignIns(u *user.User) map[string][2]string {
	return map[string][2]string{
		"login": {http.MethodGet, "/api/v1/login"},
		"token": {http.MethodPost, "/api/v1/users/" + url.PathEscape(u.ID) + "/token"},
	}
}

// TestNoCredentialsFileOutlivesARevocation: a session that is revoked between
// its check and the signing of the caller's credentials file gets 401 and no
// file, and a new session gets one.
func TestNoCredentialsFileOutlivesARevocation(t *testing.T) {
	f := newVaultFixture(t)
	paused := pauseChecks(f.as)
	const route = "/api/v1/users/me/credentials"
	require.Equal(t, http.StatusOK, f.as_(f.member, f.tenant, http.MethodPost, route, nil, t).status)

	theNextSecond() // the session is from before the revocation's second
	revoked := false
	paused.after(func() {
		_, err := f.as.revokeUserSessions(f.tenant, f.member.user)
		require.NoError(t, err)
		revoked = true
		theNextSecond()
	})
	r := f.as_(f.member, f.tenant, http.MethodPost, route, nil, t)
	require.True(t, revoked)
	assert.Equal(t, http.StatusUnauthorized, r.status, "a file made once the session was revoked")
	assert.NotContains(t, string(r.body), "BEGIN NATS")

	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	again, err := f.member.user.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	r = f.do(t, again, f.tenant, http.MethodPost, route, nil)
	assert.Equal(t, http.StatusOK, r.status, string(r.body))
	f.noLeak(t, []string{f.member.user.Seed, again})
}

// TestNoSignInOutlivesThePasswordItWasMadeWith: a sign-in whose password is
// changed, or whose user's sessions are revoked, between the check of the
// password and the signing gets 401 and no token, and one made after it the
// session it asks for.
func TestNoSignInOutlivesThePasswordItWasMadeWith(t *testing.T) {
	changes := map[string]struct {
		change   func(t *testing.T, f *vaultFixture)
		password string // the one that is good after it
	}{
		"the password is changed": {func(t *testing.T, f *vaultFixture) {
			r := f.as_(f.member, f.tenant, http.MethodPut, "/api/v1/users/me/password", map[string]string{"current_password": "pw", "new_password": "another-one"}, t)
			require.Equal(t, http.StatusOK, r.status, string(r.body))
		}, "another-one"},
		// The change stores the password first and ends the sessions then.
		"the password is stored and the sessions still stand": {func(t *testing.T, f *vaultFixture) {
			require.NoError(t, f.as.Store().PutUserPassword(f.tenant, &user.UserPassword{
				ID: f.member.user.ID, HashCost: user.PasswordHashCost, PasswordHash: user.PasswordHashAndSalt("another-one", user.PasswordHashCost),
			}))
		}, "another-one"},
		"the sessions are revoked": {func(t *testing.T, f *vaultFixture) {
			_, err := f.as.revokeUserSessions(f.tenant, f.member.user)
			require.NoError(t, err)
		}, "pw"},
	}
	for name, c := range changes {
		t.Run(name, func(t *testing.T) {
			f := newVaultFixture(t)
			paused := pauseChecks(f.as)
			// One password change goes by the member's session, which each
			// change ends: every route gets one of its own.
			for route, at := range passwordSignIns(f.member.user) {
				kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
				require.NoError(t, err)
				f.member.bearer, err = f.member.user.MintUserToken(kp, time.Hour)
				require.NoError(t, err)
				require.NoError(t, f.as.Store().PutUserPassword(f.tenant, &user.UserPassword{
					ID: f.member.user.ID, HashCost: user.PasswordHashCost, PasswordHash: user.PasswordHashAndSalt("pw", user.PasswordHashCost),
				}))
				before, _ := f.as.Store().GetActivity(f.tenant, f.member.user.ID)
				changed := false
				paused.after(func() {
					c.change(t, f)
					changed = true
					theNextSecond()
				})
				rr := passwordRequest(f, f.member.user, at[0], at[1], "pw")
				require.True(t, changed, route)
				assert.Equal(t, http.StatusUnauthorized, rr.Code, route)
				assert.NotContains(t, rr.Body.String(), "eyJ", "%s: no token", route)
				after, _ := f.as.Store().GetActivity(f.tenant, f.member.user.ID)
				assert.Equal(t, before.LoginCount, after.LoginCount, "%s: no sign-in is counted", route)
				assert.Zero(t, after.FailedLoginCount, "%s: nor a wrong password", route)

				rr = passwordRequest(f, f.member.user, at[0], at[1], c.password)
				require.Less(t, rr.Code, 300, "%s: signed in again: %s", route, rr.Body.String())
				var got struct{ Token string }
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
				assert.Equal(t, http.StatusOK, f.do(t, got.Token, f.tenant, http.MethodGet, "/api/v1/roles", nil).status, route)
			}
		})
	}
}

// TestASignInWithoutAPasswordReadsNoUser: a request to a password route that
// brings no Basic credential names its user in a header, so nothing is read
// for it and its words reach no error line. A Basic one signs in however its
// header is spelled.
func TestASignInWithoutAPasswordReadsNoUser(t *testing.T) {
	f := newVaultFixture(t)
	const word = "a-word-of-the-caller"
	basic := strings.TrimPrefix(basicAuthorization(f.member.user.Email, "pw"), "Basic ")
	for route, at := range passwordSignIns(f.member.user) {
		for _, header := range []string{"", "Digest abc", "Basic", "Bearer abc"} {
			r := httptest.NewRequest(at[0], at[1], nil)
			r.Header.Set("X-Blackbox-AccountID", "no:account")
			r.Header.Set("X-Blackbox-UserID", word)
			if header != "" {
				r.Header.Set("Authorization", header)
			}
			rr := httptest.NewRecorder()
			f.as.Srv.Handler.ServeHTTP(rr, r)
			assert.Equal(t, http.StatusUnauthorized, rr.Code, "%s: %q", route, header)
		}
		for _, header := range []string{"Basic " + basic, "BASIC  " + basic} {
			r := httptest.NewRequest(at[0], at[1], nil)
			r.Header.Set("Authorization", header)
			rr := httptest.NewRecorder()
			f.as.Srv.Handler.ServeHTTP(rr, r)
			assert.Less(t, rr.Code, 300, "%s: %s", route, rr.Body.String())
		}
	}
	assert.NotContains(t, f.logs.all(), "error reading the user before the password")
}

// TestNothingIsSignedWhileARevocationIsStored stops a revocation between the
// moment it takes its time and the moment it is stored, past the turn of a
// second: a credentials file and a sign-in whose check has passed meanwhile
// wait for it, and are refused.
func TestNothingIsSignedWhileARevocationIsStored(t *testing.T) {
	f := newVaultFixture(t)
	paused := pauseChecks(f.as)
	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	ask := map[string]func() int{
		"credentials": func() int {
			return f.as_(f.member, f.tenant, http.MethodPost, "/api/v1/users/me/credentials", nil, t).status
		},
	}
	for route, at := range passwordSignIns(f.member.user) {
		ask[route] = func() int { return passwordRequest(f, f.member.user, at[0], at[1], "pw").Code }
	}
	for route, ask := range ask {
		f.member.bearer, err = f.member.user.MintUserToken(kp, time.Hour)
		require.NoError(t, err)
		theNextSecond()
		passed, goOn := make(chan struct{}), make(chan struct{})
		paused.after(func() { close(passed); <-goOn })
		answered := make(chan int, 1)
		go func() { answered <- ask() }()
		<-passed
		begun, write, stored := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_, err := f.as.Store().UpdateUser(f.tenant, f.member.user.ID, func(u *user.User) error {
				u.TokensValidAfter = time.Now().Unix()
				close(begun)
				<-write
				return nil
			})
			stored <- err
		}()
		<-begun
		theNextSecond()
		close(goOn)
		select {
		case status := <-answered:
			answered <- status
		case <-time.After(300 * time.Millisecond):
		}
		close(write)
		require.NoError(t, <-stored)
		assert.Equal(t, http.StatusUnauthorized, <-answered, route)
	}
}

// TestNoFederatedSignInOutlivesARevocation: a sign-in through an identity
// provider gets no session when the user's sessions are revoked while the
// provider is asked, nor when they are once the user has been read, by
// somebody else than the sign-in itself, which ends those of an administrator
// it demotes.
func TestNoFederatedSignInOutlivesARevocation(t *testing.T) {
	f := newVaultFixture(t)
	const issuer = "https://idp.example.com"
	idp := newSigningIdP(t, f.as, issuer)
	conn := user.NewOIDCConnection(f.tenant, "tenant-sso", issuer, "client", "secret", "https://console.example.com/api/v1/oidc/tenant-sso/callback")
	require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))
	member := f.member.user
	signIn := func() string {
		t.Helper()
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oidc/tenant-sso/authorize", strings.NewReader(`{"return_to":"/"}`)))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var out struct{ URL string }
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &out))
		at, err := url.Parse(out.URL)
		require.NoError(t, err)
		idp.assert("client", "pat", member.Email, true, at.Query().Get("nonce"))
		rr = httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/oidc/tenant-sso/callback?code=c&state="+url.QueryEscape(at.Query().Get("state")), nil))
		require.Equal(t, http.StatusFound, rr.Code, rr.Body.String())
		return rr.Header().Get("Location")
	}
	require.Contains(t, signIn(), "#session=")

	revoked := false
	idp.meanwhile(func() {
		theNextSecond()
		_, err := f.as.revokeUserSessions(f.tenant, member)
		revoked = assert.NoError(t, err)
		theNextSecond()
	})
	assert.Equal(t, "/#oidc_error=sign_in_failed", signIn())
	require.True(t, revoked)
	require.Contains(t, signIn(), "#session=", "signed in again")

	// Once the user has been read.
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	read := func() *user.User {
		t.Helper()
		u, _, err := f.as.syncFederatedUser(conn, &OIDCClaims{Subject: "pat", Email: member.Email, EmailVerified: true, AskedAt: time.Now()}, f.tenant, nil)
		require.NoError(t, err)
		return u
	}
	u := read()
	theNextSecond()
	_, err := f.as.revokeUserSessions(f.tenant, member)
	require.NoError(t, err)
	// The revocation of a demotion comes after somebody else's: it is no
	// reason to go on.
	theNextSecond()
	f.as.endDemotedSessions(f.tenant, u, true)
	_, err = f.as.issueSession(u, request, false, "")
	assert.ErrorIs(t, err, errSignInOver)
	// The sign-in's own alone is one.
	u = read()
	theNextSecond()
	f.as.endDemotedSessions(f.tenant, u, true)
	session, err := f.as.issueSession(u, request, false, "")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, f.do(t, session.Token, f.tenant, http.MethodGet, "/api/v1/roles", nil).status)

	// A user that is gone, or another one of the same address, is none it
	// signs in.
	first := makeTokenTestUser(t, f.as, f.tenant, "pat@tenant.example.com", []string{user.RoleUser}).user
	require.NoError(t, f.as.Store().DeleteUser(f.tenant, first.ID))
	_, err = f.as.issueSession(first, request, false, "")
	assert.ErrorIs(t, err, errSignInOver)
	second := makeTokenTestUser(t, f.as, f.tenant, first.Email, []string{user.RoleUser}).user
	require.Equal(t, first.ID, second.ID)
	_, err = f.as.issueSession(first, request, false, "")
	assert.ErrorIs(t, err, errSignInOver)
	_, err = f.as.issueSession(second, request, false, "")
	assert.NoError(t, err)
}

// TestTheGoogleCallbackAnswers401ForAnEndedSignIn: the callback that answers
// the session itself, and not by a redirect, says so with 401 when the
// sessions were revoked while Google was asked, and signs in the next time.
func TestTheGoogleCallbackAnswers401ForAnEndedSignIn(t *testing.T) {
	f := newVaultFixture(t)
	f.as.oauthConfig = &OAuthConfig{Enabled: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}
	google := newSigningIdP(t, f.as, user.GoogleIssuerURL)
	u := makeTokenTestUser(t, f.as, f.adminAccount, "sam@example.com", []string{user.RoleUser}).user
	post := func(path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rr
	}
	signIn := func() *httptest.ResponseRecorder {
		t.Helper()
		rr := post("/api/v1/oauth/google/authorize", `{}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var out struct{ URL string }
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &out))
		at, err := url.Parse(out.URL)
		require.NoError(t, err)
		google.assert("google-client", "sam", u.Email, true, at.Query().Get("nonce"))
		return post("/api/v1/oauth/google/callback", `{"code":"c","state":"`+at.Query().Get("state")+`"}`)
	}
	revoked := false
	google.meanwhile(func() {
		theNextSecond()
		_, err := f.as.revokeUserSessions(f.adminAccount, u)
		revoked = assert.NoError(t, err)
	})
	rr := signIn()
	require.True(t, revoked)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
	assert.NotContains(t, rr.Body.String(), "eyJ")
	theNextSecond()
	assert.Equal(t, http.StatusOK, signIn().Code, "signed in again")
}
