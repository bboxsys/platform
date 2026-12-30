package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bound exchanges a bearer at the route.
func (f *vaultFixture) bound(t *testing.T, bearer, account, audience string) (client.ServiceToken, vaultReply) {
	t.Helper()
	r := f.do(t, bearer, account, "POST", client.ServiceTokenPath, client.ServiceTokenRequest{Audience: audience})
	var out client.ServiceToken
	if r.status == http.StatusOK {
		r.decode(t, &out)
	}
	return out, r
}

// TestATokenForOneServiceIsRefusedByTheAdminServer walks every route of the
// admin with a super administrator's token that was made for a service: each
// route that takes a bearer answers 401, but for the caller's own step-up,
// which a service asks on behalf of who it serves.
func TestATokenForOneServiceIsRefusedByTheAdminServer(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.SetTokenAudiences([]string{"library", "gate"}))
	token, r := f.bound(t, f.super.bearer, f.adminAccount, "library")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	refused := 0
	for _, rt := range walkAdminRoutes(t, f.as) {
		path := pathVar.ReplaceAllString(rt[1], "walkvalue")
		body := map[string]any{}
		without := f.send(t, "", f.adminAccount, rt[0], path, body)
		got := f.send(t, token.Token, f.adminAccount, rt[0], path, body)
		name := rt[0] + " " + rt[1]
		switch {
		case rt[1] == stepUpRoute:
			assert.Equal(t, http.StatusNotFound, got.Code, "%s: it is off, and says so", name)
		case without.Code == http.StatusUnauthorized && rt[1] != "/api/v1/services/renew" && rt[1] != "/api/v1/agents/renew":
			assert.Equal(t, http.StatusUnauthorized, got.Code, name)
			refused++
		default:
			// It takes no bearer: one changes nothing.
			assert.Equal(t, without.Code, got.Code, name)
		}
	}
	assert.Greater(t, refused, 120, "the walk found the routes that take a bearer")
}

func TestATokenForOneServiceIsTheCallersOwn(t *testing.T) {
	f := newVaultFixture(t)
	_, r := f.bound(t, f.member.bearer, f.tenant, "library")
	assert.Equal(t, http.StatusNotFound, r.status, "off until the host names the services")
	_, err := f.as.BindToken(t.Context(), f.tenant, f.member.bearer, "library")
	assert.Error(t, err)

	assert.Error(t, f.as.SetTokenAudiences([]string{"library", "no such name"}))
	require.NoError(t, f.as.SetTokenAudiences([]string{"library", "gate"}))
	_, agent := f.agentToken(t, f.tenant, "reader")
	sv := f.namedService(t, f.tenant, "worker")
	inProcess := func(bearer string) client.ServiceToken {
		token, err := f.as.BindToken(t.Context(), f.tenant, bearer, "library")
		require.NoError(t, err)
		claims, err := user.ValidateBoundToken(token, f.tenant)
		require.NoError(t, err)
		return client.ServiceToken{Token: token, Audience: claims.Audience, ExpiresIn: claims.Expires - time.Now().Unix()}
	}
	for name, bearer := range map[string]string{"a user": f.member.bearer, "an agent": agent, "a service": f.bearerOfService(t, f.tenant, sv)} {
		whole, err := user.ValidateUserToken(bearer, f.tenant)
		require.NoError(t, err)
		overRoute, r := f.bound(t, bearer, f.tenant, "library")
		require.Equal(t, http.StatusOK, r.status, "%s: %s", name, r.body)
		for _, token := range []client.ServiceToken{overRoute, inProcess(bearer)} {
			_, err = user.ValidateUserToken(token.Token, f.tenant)
			assert.ErrorIs(t, err, user.ErrTokenBound, "%s: no checker of whole tokens takes it", name)
			claims, err := user.ValidateBoundToken(token.Token, f.tenant)
			require.NoError(t, err, name)
			assert.Equal(t, "library", claims.Audience, name)
			assert.Equal(t, "library", token.Audience, name)
			assert.Equal(t, whole.Subject, claims.Subject, name)
			assert.Equal(t, whole.Tags, claims.Tags, name)
			assert.InDelta(t, claims.Expires-time.Now().Unix(), token.ExpiresIn, 5, name)
			assert.LessOrEqual(t, claims.Expires, time.Now().Add(BoundTokenLifetime).Unix(), name)
			p := user.PermissionsFromClaims(&claims.UserClaims)
			assert.Equal(t, &user.NATSPermissions{PublishDeny: []string{">"}, SubscribeDeny: []string{">"}}, p, "%s: nothing on NATS", name)
			// It is exchanged for no other.
			_, r = f.bound(t, token.Token, f.tenant, "gate")
			assert.Equal(t, http.StatusUnauthorized, r.status, name)
			same, err := f.as.BindToken(t.Context(), f.tenant, token.Token, "gate")
			assert.NoError(t, err, name)
			assert.Equal(t, token.Token, same, name)
		}
	}
	for _, audience := range []string{"", "admin_service", "elsewhere"} {
		_, r = f.bound(t, f.member.bearer, f.tenant, audience)
		assert.Equal(t, http.StatusBadRequest, r.status, audience)
		_, err = f.as.BindToken(t.Context(), f.tenant, f.member.bearer, audience)
		assert.Error(t, err, audience)
	}
	// An API key is not exchanged.
	_, key := f.apiKeyOf(t, f.tenant, f.member.user.PublicKey, IdentityKindUser, f.member.user.ID, false)
	_, r = f.bound(t, key, f.tenant, "library")
	assert.Equal(t, http.StatusForbidden, r.status)
	same, err := f.as.BindToken(t.Context(), f.tenant, key, "library")
	assert.NoError(t, err)
	assert.Equal(t, key, same)

	// It ends with the token it was exchanged for.
	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	short, err := f.member.user.MintUserToken(kp, time.Minute)
	require.NoError(t, err)
	token, _ := f.bound(t, short, f.tenant, "library")
	assert.LessOrEqual(t, token.ExpiresIn, int64(60))
	assert.Greater(t, token.ExpiresIn, int64(30))
	// Nobody's token of another account, and none that nobody signed.
	for _, bearer := range []string{f.otherAdmin.bearer, "x", ""} {
		_, err = f.as.BindToken(t.Context(), f.tenant, bearer, "library")
		assert.Error(t, err)
	}
	f.noLeak(t, []string{token.Token, short, key})
}

// A revocation of the sessions ends the tokens made before it, and an
// identity that is gone gets none.
func TestARevocationEndsTheTokensForServices(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.SetTokenAudiences([]string{"library"}))
	token, r := f.bound(t, f.member.bearer, f.tenant, "library")
	require.Equal(t, http.StatusOK, r.status)
	library := NewAuth(AuthConfig{Logger: f.as.Logger, Identities: f.as.Store(), Audience: "library", TrustedAccounts: []string{f.tenant}})
	ask := func() int {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("X-Blackbox-AccountID", f.tenant)
		req.Header.Set("Authorization", "Bearer "+token.Token)
		rr := httptest.NewRecorder()
		id := NewID(IDConfig{Logger: f.as.Logger})
		id.Middleware(library.Bearer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(rr, req)
		return rr.Code
	}
	assert.Equal(t, http.StatusOK, ask())
	revokedAt := func(at time.Time) {
		t.Helper()
		_, err := f.as.Store().UpdateUser(f.tenant, f.member.user.ID, func(u *user.User) error {
			u.TokensValidAfter = at.Unix()
			return nil
		})
		require.NoError(t, err)
	}
	// Revoked in the very second it was made in: it may be from before.
	claims, err := user.ValidateBoundToken(token.Token, f.tenant)
	require.NoError(t, err)
	revokedAt(time.Unix(claims.IssuedAt, 0))
	assert.Equal(t, http.StatusUnauthorized, ask())
	// Who signs in again at once gets one that is good.
	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	now := time.Now()
	revokedAt(now)
	again, err := f.member.user.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	token, r = f.bound(t, again, f.tenant, "library")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, http.StatusOK, ask())

	revokedAt(time.Now().Add(time.Second))
	assert.Equal(t, http.StatusUnauthorized, ask())
	_, r = f.bound(t, f.member.bearer, f.tenant, "library")
	assert.Equal(t, http.StatusUnauthorized, r.status)
	_, err = f.as.BindToken(t.Context(), f.tenant, f.member.bearer, "library")
	assert.ErrorIs(t, err, errBindRefused)
}

// A revocation while a token is being made ends it too: the token would be
// dated after it.
func TestARevocationMeanwhileLeavesNoTokenForAService(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.SetTokenAudiences([]string{"library"}))
	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	revokedAt := func(second int64) {
		_, err := f.as.Store().UpdateUser(f.tenant, f.member.user.ID, func(u *user.User) error {
			u.TokensValidAfter = second
			return nil
		})
		require.NoError(t, err)
	}
	// In the second of a revocation the exchange waits for the next, so that
	// early in one there is time for another revocation. A host too slow for
	// that says nothing, and it is tried again.
	for range 20 {
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
		second := time.Now().Unix()
		revokedAt(second)
		again, err := f.member.user.MintUserToken(kp, time.Hour)
		require.NoError(t, err)
		refused := make(chan error, 1)
		go func() {
			_, err := f.as.BindToken(t.Context(), f.tenant, again, "library")
			refused <- err
		}()
		time.Sleep(300 * time.Millisecond)
		revokedAt(second + 1)
		inTime := time.Now().Unix() == second
		if err := <-refused; inTime {
			assert.ErrorIs(t, err, errBindRefused)
			return
		}
	}
	t.Fatal("no second was long enough")
}

// TestNoTokenMadeOnceARevocationHasBegunIsGood stops a revocation between the
// moment it takes its time and the moment it is stored, for longer than the
// turn of a second: a token for one service asked for meanwhile is dated after
// that time, and must not be good once the revocation is stored.
func TestNoTokenMadeOnceARevocationHasBegunIsGood(t *testing.T) {
	setUp := func(t *testing.T) (*vaultFixture, func(token string) int) {
		f := newVaultFixture(t)
		require.NoError(t, f.as.SetTokenAudiences([]string{"library"}))
		library := NewAuth(AuthConfig{Logger: f.as.Logger, Identities: f.as.Store(), Audience: "library", TrustedAccounts: []string{f.tenant}})
		id := NewID(IDConfig{Logger: f.as.Logger})
		return f, func(token string) int {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("X-Blackbox-AccountID", f.tenant)
			req.Header.Set("Authorization", "Bearer "+token)
			rr := httptest.NewRecorder()
			id.Middleware(library.Bearer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(rr, req)
			return rr.Code
		}
	}
	nextSecond := func() { time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) }

	// The write is stopped with the time taken: who asks for a token waits for
	// the write, and is refused.
	t.Run("a token asked for before the write", func(t *testing.T) {
		f, ask := setUp(t)
		nextSecond() // the session is from before the revocation's second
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
		nextSecond()
		type answer struct {
			token string
			err   error
		}
		made := make(chan answer, 1)
		go func() {
			token, err := f.as.BindToken(t.Context(), f.tenant, f.member.bearer, "library")
			made <- answer{token, err}
		}()
		var got answer
		early := false
		select {
		case got = <-made:
			early = true
		case <-time.After(300 * time.Millisecond):
		}
		close(write)
		require.NoError(t, <-stored)
		if !early {
			got = <-made
		}
		if got.err == nil {
			assert.Equal(t, http.StatusUnauthorized, ask(got.token), "a token made once the revocation had begun")
		}
		assert.ErrorIs(t, got.err, errBindRefused)
	})

	// The revocation waits for the lock while a token is made under it: its
	// time is not from before the wait.
	t.Run("a revocation that waits for a token", func(t *testing.T) {
		f, ask := setUp(t)
		st := f.as.Store()
		kp, err := st.GetAccountKeyPair(f.tenant)
		require.NoError(t, err)
		u, err := st.GetUserByID(f.tenant, f.member.user.ID)
		require.NoError(t, err)
		revoked := make(chan error, 1)
		st.users.RLock()
		go func() {
			_, err := f.as.revokeUserSessions(f.tenant, u)
			revoked <- err
		}()
		time.Sleep(200 * time.Millisecond)
		nextSecond()
		token, err := f.member.user.MintBoundToken(kp, "library", time.Now().Add(time.Minute))
		good := ask(token)
		st.users.RUnlock()
		require.NoError(t, <-revoked)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, good, "until the revocation")
		assert.Equal(t, http.StatusUnauthorized, ask(token), "a token made once the revocation had begun")
	})
}

// A service reads and opens the step-up of the person whose token it was
// sent, and no one else's.
func TestAServiceAsksTheStepUpWithATokenMadeForIt(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	require.NoError(t, f.as.SetTokenAudiences([]string{"library"}))
	token, r := f.bound(t, f.member.bearer, f.tenant, "library")
	require.Equal(t, http.StatusOK, r.status)
	served := tokenTestUser{user: f.member.user, bearer: token.Token}
	assert.True(t, f.stepUpState(t, served, f.tenant).Until.IsZero())
	require.Equal(t, http.StatusOK, f.openStepUp(t, served, f.tenant, codeAt(t, secret, clock.now(), 0)).status)
	assert.False(t, f.stepUpState(t, served, f.tenant).Until.IsZero())

	// One made for a service the host names no more is none of them.
	require.NoError(t, f.as.SetTokenAudiences([]string{"gate"}))
	assert.Equal(t, http.StatusUnauthorized, f.as_(served, f.tenant, "GET", stepUpRoute, nil, t).status)
}

// The console's pages of another service go through the admin server, which
// sends a service that is a process apart a token for it alone.
func TestTheProxySendsAServiceApartATokenForIt(t *testing.T) {
	f := newVaultFixture(t)
	var sent []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, BearerCredential(r.Header.Get("Authorization")))
		_, _ = w.Write([]byte(`[]`))
	}))
	defer gw.Close()
	const page = "/api/v1/ai/gateway/upstreams"
	require.NoError(t, f.as.Store().PutServiceEndpoint(ServiceEndpoint{Kind: gateway.EndpointKind, URL: gw.URL}))
	require.Equal(t, http.StatusOK, f.as_(f.super, f.adminAccount, "GET", page, nil, t).status)
	require.NoError(t, f.as.Store().PutServiceEndpoint(ServiceEndpoint{Kind: gateway.EndpointKind, URL: gw.URL, Audience: gateway.EndpointKind}))
	assert.Equal(t, http.StatusInternalServerError, f.as_(f.super, f.adminAccount, "GET", page, nil, t).status, "no token for it: nothing is sent")
	require.NoError(t, f.as.SetTokenAudiences([]string{gateway.EndpointKind}))
	require.Equal(t, http.StatusOK, f.as_(f.super, f.adminAccount, "GET", page, nil, t).status)
	require.Len(t, sent, 2)
	assert.Equal(t, f.super.bearer, sent[0])
	claims, err := user.ValidateBoundToken(sent[1], f.adminAccount)
	require.NoError(t, err)
	assert.Equal(t, gateway.EndpointKind, claims.Audience)
	assert.Equal(t, f.super.user.PublicKey, claims.Subject)
}
