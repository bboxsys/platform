package client

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// audienceFixture is an account with a user, an agent and a service, and the
// tokens of each: good everywhere, and made for the library and the gate.
type audienceFixture struct {
	account string
	store   *fakeStore
	tokens  map[string]map[string]string // kind, audience
}

func newAudienceFixture(t *testing.T) *audienceFixture {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	account, err := kp.PublicKey()
	require.NoError(t, err)
	f := &audienceFixture{account: account, store: newFakeStore(), tokens: map[string]map[string]string{}}
	for kind, email := range map[string]string{"user": "person@example.com", "agent": ""} {
		u, _, err := user.NewUser(&user.UserConfig{Email: "person@example.com", Password: "pw", Roles: []string{user.RoleAdministrator}, AccountID: account}, kp)
		require.NoError(t, err)
		u.Email = email
		f.store.usersByPubKey[key(account, u.PublicKey)] = u
		whole, err := u.MintUserToken(kp, time.Hour)
		require.NoError(t, err)
		f.tokens[kind] = map[string]string{"": whole}
		for _, audience := range []string{"library", "gate"} {
			f.tokens[kind][audience], err = u.MintBoundToken(kp, audience, time.Now().Add(time.Minute))
			require.NoError(t, err)
		}
	}
	return f
}

func (f *audienceFixture) call(h http.HandlerFunc, token string) *httptest.ResponseRecorder {
	r := ctxReq(f.account, f.account, "")
	r.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

// A token made for a service is good there and nowhere else, whatever
// wrapper a route has; one good everywhere is taken as it always was.
func TestATokenIsTakenAtItsOwnServiceAlone(t *testing.T) {
	f := newAudienceFixture(t)
	for _, audience := range []string{"", "library", "gate"} {
		auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Audience: audience, TrustedAccounts: []string{f.account}})
		for wrapper, w := range wrappersOf(auth, f.account) {
			if wrapper == "RequireCapability" {
				continue // nobody here holds one
			}
			for made, token := range f.tokens["user"] {
				called := false
				rr := f.call(w.wrap(okHandler(&called)), token)
				taken := made == "" || made == audience
				want := http.StatusUnauthorized
				if taken {
					want = http.StatusOK
				}
				assert.Equal(t, want, rr.Code, "%s of %q with a token for %q", wrapper, audience, made)
				assert.Equal(t, taken, called, "%s of %q with a token for %q", wrapper, audience, made)
			}
		}
	}
	// Without identities on record the same holds.
	auth := NewAuth(AuthConfig{Logger: testLogger(), Audience: "library", TrustedAccounts: []string{f.account}})
	called := false
	assert.Equal(t, http.StatusUnauthorized, f.call(auth.Bearer(okHandler(&called)), f.tokens["user"]["gate"]).Code)
	assert.Equal(t, http.StatusOK, f.call(auth.Bearer(okHandler(&called)), f.tokens["user"]["library"]).Code)
}

func TestARouteTakesTheTokensOfTheServicesItNames(t *testing.T) {
	f := newAudienceFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.account}})
	names := []string{"library"}
	called := false
	route := AlsoFor(func() []string { return names }, auth.BearerSession(okHandler(&called)))
	assert.Equal(t, http.StatusOK, f.call(route, f.tokens["user"]["library"]).Code)
	assert.Equal(t, http.StatusOK, f.call(route, f.tokens["user"][""]).Code)
	assert.Equal(t, http.StatusUnauthorized, f.call(route, f.tokens["user"]["gate"]).Code)
	names = nil
	assert.Equal(t, http.StatusUnauthorized, f.call(route, f.tokens["user"]["library"]).Code)
}

// Where only bound tokens are taken a person's whole one is a 403 that says
// what to do, and no 401, which ends a console's session. Machines are taken
// as before.
func TestAUsersWholeTokenIsRefusedOnlyWhereBoundOnesAreRequired(t *testing.T) {
	f := newAudienceFixture(t)
	told := 0
	for _, required := range []bool{false, true} {
		told = 0
		auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Audience: "library", RequireBound: required,
			Unbound: func() { told++ }, TrustedAccounts: []string{f.account}})
		called := false
		rr := f.call(auth.Bearer(okHandler(&called)), f.tokens["user"][""])
		if required {
			assert.Equal(t, http.StatusForbidden, rr.Code)
			assert.JSONEq(t, BoundRequiredBody, rr.Body.String())
			assert.False(t, called)
		} else {
			assert.Equal(t, http.StatusOK, rr.Code)
		}
		assert.Equal(t, 1, told)
		for _, token := range []string{f.tokens["user"]["library"], f.tokens["agent"][""], f.tokens["agent"]["library"]} {
			assert.Equal(t, http.StatusOK, f.call(auth.Bearer(okHandler(&called)), token).Code)
		}
		assert.Equal(t, 1, told, "of a person's whole token alone")
	}
}

// oneKey is a KeyLookup of one key.
type oneKey struct{ APIKey }

func (k oneKey) LookupAPIKey(string) (APIKey, bool) { return k.APIKey, true }

// An API key that names services is taken at those and where a route takes
// their tokens too, whatever wrapper it has; one that names none is taken
// everywhere, and a service without a name takes none that names any.
func TestAnAPIKeyIsTakenAtTheServicesItNames(t *testing.T) {
	f := newAudienceFixture(t)
	claims, err := user.DecodeUserClaims(f.tokens["user"][""])
	require.NoError(t, err)
	for _, c := range []struct {
		names             []string
		audience, keyName string
		also              []string
		taken             bool
	}{
		{nil, "", "", nil, true},
		{nil, "library", "", nil, true},
		{[]string{"library"}, "library", "", nil, true},
		{[]string{"gate", "library"}, "library", "", nil, true},
		{[]string{"gate"}, "library", "", nil, false},
		{[]string{"gate"}, "library", "", []string{"gate"}, true},
		{[]string{"gate"}, "", "", nil, false},
		{[]string{""}, "", "", nil, false},
		{[]string{"admin"}, "", "admin", nil, true},
		{[]string{"library"}, "", "admin", nil, false},
	} {
		auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Audience: c.audience, KeyName: c.keyName, TrustedAccounts: []string{f.account},
			Keys: oneKey{APIKey{ID: "k", AccountID: f.account, PublicKey: claims.Subject, Services: c.names}}})
		for wrapper, h := range map[string]func(http.HandlerFunc) http.HandlerFunc{"Bearer": auth.Bearer, "BearerViewer": auth.BearerViewer} {
			called := false
			route := h(okHandler(&called))
			if c.also != nil {
				route = AlsoFor(func() []string { return c.also }, route)
			}
			rr := f.call(route, APIKeyPrefix+"secret")
			assert.Equal(t, c.taken, called, "%s: %+v", wrapper, c)
			if !c.taken {
				assert.Equal(t, http.StatusUnauthorized, rr.Code, "%s: %+v", wrapper, c)
			}
		}
	}
}
