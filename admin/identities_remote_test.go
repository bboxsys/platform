package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// splitFixture is a service in a process without the admin's store: its
// bearer checks go over HTTPS to the admin server of the fixture, on a clock
// of its own.
type splitFixture struct {
	*resolveFixture
	srv   *httptest.Server
	ids   *installation.Identities
	auth  *client.Auth
	clock *testClock
}

func newSplitFixture(t *testing.T) *splitFixture {
	t.Helper()
	f := &splitFixture{resolveFixture: newResolveFixture(t), clock: newTestClock()}
	f.srv = httptest.NewTLSServer(f.as.Srv.Handler)
	t.Cleanup(f.srv.Close)
	var err error
	f.ids, err = installation.NewIdentities(installation.IdentitiesOptions{AdminURL: f.srv.URL, Client: f.srv.Client(), Account: f.adminAccount,
		Token: func() (string, error) { return f.bearerOfService(t, f.adminAccount, f.resolver), nil }, Now: f.clock.now})
	require.NoError(t, err)
	f.auth = client.NewAuth(client.AuthConfig{Identities: f.ids, TrustedAccounts: []string{f.adminAccount, f.tenant},
		Logger: logger.NewLogger("unit_testing", "split")})
	return f
}

// send calls a route of the split service.
func (f *splitFixture) send(bearer, account, method string) *httptest.ResponseRecorder {
	id := client.NewID(client.IDConfig{Logger: logger.NewLogger("unit_testing", "split")})
	r := httptest.NewRequest(method, "/api/v1/things", nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	if account != "" {
		r.Header.Set("X-Blackbox-AccountID", account)
	}
	rr := httptest.NewRecorder()
	id.Middleware(f.auth.Bearer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Key-ID", client.APIKeyFromContext(r.Context()))
	})).ServeHTTP(rr, r)
	return rr
}

func TestIdentitiesOverTheNetworkAreThoseOfTheStore(t *testing.T) {
	f := newSplitFixture(t)
	agent, _ := f.agentToken(t, f.tenant, "reader")
	sv := f.namedService(t, f.tenant, "writer")
	keys := []string{f.member.user.PublicKey, agent.PublicKey, sv.PublicKey, f.otherAdmin.user.PublicKey}
	for _, key := range keys {
		stored, err := f.as.st.GetUserByPublicKey(f.tenant, key)
		require.NoError(t, err)
		remote, err := f.ids.GetUserByPublicKey(f.tenant, key)
		require.NoError(t, err)
		// What the store has and the network does not carry.
		want := user.User{UserBase: user.UserBase{ID: stored.ID, AccountID: stored.AccountID, PublicKey: stored.PublicKey, Roles: stored.Roles,
			TokensValidAfter: stored.TokensValidAfter}, Email: stored.Email, FirstName: stored.FirstName, LastName: stored.LastName}
		assert.EqualExportedValues(t, want, *remote)
		assert.Empty(t, remote.Seed)
	}
	stored, err := f.as.st.IdentitiesByPublicKey(f.tenant, keys)
	require.NoError(t, err)
	remote, err := f.ids.IdentitiesByPublicKey(f.tenant, keys)
	require.NoError(t, err)
	assert.Equal(t, stored, remote)
	account, err := f.ids.GetAccountByID(f.tenant)
	require.NoError(t, err)
	assert.Equal(t, "tenant", account.Name)
	held, err := f.ids.HasCapability(f.adminAccount, f.resolver.PublicKey, "example.read")
	require.NoError(t, err)
	assert.True(t, held)
	services, err := f.ids.Services(f.tenant, []string{"writer", "none"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"writer": sv.PublicKey}, services)
}

func TestARevokedIdentityIsRefusedByASplitServiceWithinTheCache(t *testing.T) {
	f := newSplitFixture(t)
	_, secret := f.apiKeyOf(t, f.tenant, f.member.user.PublicKey, IdentityKindUser, f.member.user.ID, true)
	require.Equal(t, http.StatusOK, f.send(f.member.bearer, f.tenant, "GET").Code)
	byKey := f.send(secret, "", "GET")
	require.Equal(t, http.StatusOK, byKey.Code)
	assert.NotEmpty(t, byKey.Header().Get("Key-ID"))
	assert.Equal(t, http.StatusForbidden, f.send(secret, "", "POST").Code, "a read-only key")
	_, err := f.as.st.UpdateUser(f.tenant, f.member.user.ID, func(u *user.User) error {
		u.TokensValidAfter = time.Now().Add(time.Hour).Unix()
		return nil
	})
	require.NoError(t, err)
	f.clock.add(10 * time.Second)
	assert.Equal(t, http.StatusUnauthorized, f.send(f.member.bearer, f.tenant, "GET").Code, "sessions revoked")
	assert.Equal(t, http.StatusOK, f.send(secret, "", "GET").Code, "a revocation of the sessions is not one of the keys")

	require.Equal(t, http.StatusOK, f.send(f.tenantAdmin.bearer, f.tenant, "POST").Code)
	require.NoError(t, f.as.st.DeleteUser(f.tenant, f.tenantAdmin.user.ID))
	require.NoError(t, f.as.st.DeleteUser(f.tenant, f.member.user.ID))
	f.clock.add(10 * time.Second)
	assert.Equal(t, http.StatusUnauthorized, f.send(f.tenantAdmin.bearer, f.tenant, "GET").Code, "deleted")
	assert.Equal(t, http.StatusUnauthorized, f.send(secret, "", "GET").Code, "and its keys")
}

// Made-up API keys keep no valid one out of a split service, however many
// come: each is a 401, and a key the service never saw is let in.
func TestMadeUpAPIKeysKeepNoValidOneOut(t *testing.T) {
	f := newSplitFixture(t)
	key := func() string {
		_, secret := f.apiKeyOf(t, f.tenant, f.member.user.PublicKey, IdentityKindUser, f.member.user.ID, false)
		return secret
	}
	seen, unseen := key(), key()
	require.Equal(t, http.StatusOK, f.send(seen, "", "GET").Code)
	for n := range manyUnknownAPIKeys + 20 {
		made, _, err := newAPIKey()
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, f.send(made, "", "GET").Code, "the made-up key %d", n)
	}
	assert.Equal(t, http.StatusOK, f.send(unseen, "", "GET").Code, "a key the service never saw")
	assert.Equal(t, http.StatusOK, f.send(f.member.bearer, f.tenant, "GET").Code)
	f.clock.add(10 * time.Second)
	assert.Equal(t, http.StatusOK, f.send(seen, "", "GET").Code, "one it asks for again")
}

func TestASplitServiceNeverTrustsATokenAlone(t *testing.T) {
	f := newSplitFixture(t)
	require.Equal(t, http.StatusOK, f.send(f.member.bearer, f.tenant, "GET").Code)
	unavailable := func(why string, rr *httptest.ResponseRecorder) {
		t.Helper()
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, why)
		assert.Equal(t, "5", rr.Header().Get("Retry-After"), why)
	}
	// The capability goes: the service is refused, which is about itself and
	// no word of whose the bearer is.
	f.holdCapabilities(t, f.adminAccount, nil)
	unavailable("never seen", f.send(f.tenantAdmin.bearer, f.tenant, "GET"))
	f.clock.add(59 * time.Second)
	assert.Equal(t, http.StatusOK, f.send(f.member.bearer, f.tenant, "GET").Code, "seen 59 s ago")
	f.clock.add(time.Second)
	unavailable("seen 60 s ago", f.send(f.member.bearer, f.tenant, "GET"))
	f.srv.Close()
	f.clock.add(time.Second)
	unavailable("the server is gone", f.send(f.member.bearer, f.tenant, "GET"))
	unavailable("an API key", f.send("bbk_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", "", "GET"))
	assert.Equal(t, http.StatusUnauthorized, f.send("x.y.z", f.tenant, "GET").Code, "no token of anybody")
}

func TestAnUnlockInOneProcessOpensTheOthers(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	srv := httptest.NewTLSServer(f.as.Srv.Handler)
	defer srv.Close()
	one := installation.NewStepUp(installation.StepUpClientOptions{AdminURL: srv.URL, Client: srv.Client()})
	other := installation.NewStepUp(installation.StepUpClientOptions{AdminURL: srv.URL, Client: srv.Client()})
	code := codeAt(t, secret, clock.now(), 0)
	opened, err := one.Open(t.Context(), f.tenant, f.member.bearer, code)
	require.NoError(t, err)
	assert.False(t, opened.Until.IsZero())
	state, err := other.State(t.Context(), f.tenant, f.member.bearer)
	require.NoError(t, err)
	assert.Equal(t, opened, state)

	refusal := (*client.StepUpRefusal)(nil)
	_, err = other.Open(t.Context(), f.tenant, f.member.bearer, code)
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, client.StepUpInvalid, refusal.Reason, "replayed")
	_, err = other.Open(t.Context(), f.tenant, f.tenantAdmin.bearer, code)
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, client.StepUpNotEnrolled, refusal.Reason)

	// A service's own bearer states nobody's.
	sv := f.namedService(t, f.tenant, "worker")
	for _, ask := range []func() (client.StepUpState, error){
		func() (client.StepUpState, error) {
			return one.State(t.Context(), f.tenant, f.bearerOfService(t, f.tenant, sv))
		},
		func() (client.StepUpState, error) {
			return one.Open(t.Context(), f.tenant, f.bearerOfService(t, f.tenant, sv), code)
		},
	} {
		state, err := ask()
		assert.ErrorIs(t, err, installation.ErrUnavailable)
		assert.Zero(t, state)
	}
	f.noLeak(t, []string{code})
}
