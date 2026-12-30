package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// awayStore is a fakeStore, a KeyResolver and a CapabilityLookup that stops
// answering: after reads more identity reads, and at once for keys and
// capabilities when told so.
type awayStore struct {
	*fakeStore
	err                error
	reads              int
	keysAway, capsAway bool
	key                APIKey
}

func (s *awayStore) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if s.reads--; s.reads < 0 {
		return nil, s.err
	}
	return s.fakeStore.GetUserByPublicKey(accountID, publicKey)
}

func (s *awayStore) ResolveAPIKey(string) (APIKey, bool, error) {
	if s.keysAway {
		return APIKey{}, false, s.err
	}
	return s.key, true, nil
}

func (s *awayStore) HasCapability(string, string, string) (bool, error) {
	if s.capsAway {
		return false, s.err
	}
	return true, nil
}

var errAway = fmt.Errorf("asking: %w", ErrIdentitiesUnavailable)

// wrappersOf is every wrapper that checks a bearer. extra counts the reads of
// the caller's record it makes after the bearer check's own.
func wrappersOf(auth *Auth, adminAccountID string) map[string]struct {
	wrap  func(http.HandlerFunc) http.HandlerFunc
	extra int
	key   bool // it takes an API key as far as the lookups
} {
	type w = struct {
		wrap  func(http.HandlerFunc) http.HandlerFunc
		extra int
		key   bool
	}
	return map[string]w{
		"Bearer":        {auth.Bearer, 0, true},
		"BearerViewer":  {auth.BearerViewer, 0, true},
		"BearerSession": {auth.BearerSession, 0, true},
		"BasicOrBearer": {auth.BasicOrBearer, 0, true},
		"RequireRole": {func(h http.HandlerFunc) http.HandlerFunc {
			return auth.RequireRole(adminAccountID, user.RoleUser, h)
		}, 1, true},
		"RequireAdmin":      {func(h http.HandlerFunc) http.HandlerFunc { return auth.RequireAdmin(adminAccountID, h) }, 1, true},
		"RequireSuperAdmin": {func(h http.HandlerFunc) http.HandlerFunc { return auth.RequireSuperAdmin(adminAccountID, h) }, 1, false},
		"RequireCapability": {func(h http.HandlerFunc) http.HandlerFunc {
			return auth.RequireCapability(CapabilityIdentitiesResolve, h)
		}, 0, true},
	}
}

func TestEveryWrapperAnswersALookupThatIsAwayWith503(t *testing.T) {
	f := newViewerFixture(t)
	token := f.tokens["administrator"]
	const apiKey = APIKeyPrefix + "secret"
	st := &awayStore{fakeStore: f.store, err: errAway, key: APIKey{ID: "k1", AccountID: f.accountPK, PublicKey: f.users["administrator"].PublicKey}}
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: st, TrustedAccounts: []string{f.accountPK}})

	send := func(wrap func(http.HandlerFunc) http.HandlerFunc, credential string) (*httptest.ResponseRecorder, bool) {
		called := false
		r := ctxReq(f.accountPK, f.accountPK, "")
		r.Header.Set("authorization", "Bearer "+credential)
		rr := httptest.NewRecorder()
		wrap(okHandler(&called)).ServeHTTP(rr, r)
		return rr, called
	}
	unavailable := func(name string, wrap func(http.HandlerFunc) http.HandlerFunc, credential string) {
		t.Helper()
		rr, called := send(wrap, credential)
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, name)
		assert.Equal(t, "5", rr.Header().Get("Retry-After"), name)
		assert.Equal(t, UnavailableBody+"\n", rr.Body.String(), name)
		assert.False(t, called, name)
	}
	for name, w := range wrappersOf(auth, f.accountPK) {
		st.keysAway, st.capsAway = false, false
		// There: the token passes.
		st.reads = 100
		rr, called := send(w.wrap, token)
		assert.Equal(t, http.StatusOK, rr.Code, name)
		assert.True(t, called, name)

		// Away at the bearer check's read, and at each read after it.
		for reads := 0; reads <= w.extra; reads++ {
			st.reads = reads
			unavailable(fmt.Sprintf("%s, a token, away after %d reads", name, reads), w.wrap, token)
		}
		st.reads = 0
		unavailable(name+", an API key, its identity", w.wrap, apiKey)
		if w.extra > 0 && w.key {
			st.reads = 1
			unavailable(name+", an API key, its role", w.wrap, apiKey)
		}
		st.reads, st.keysAway = 100, true
		unavailable(name+", an API key", w.wrap, apiKey)
		st.keysAway = false

		// What is refused without asking anybody stays refused.
		st.reads = 0
		for what, credential := range map[string]string{"a malformed token": "x.y.z", "a token of no account trusted": otherToken(t)} {
			rr, called := send(w.wrap, credential)
			assert.Equal(t, http.StatusUnauthorized, rr.Code, name+", "+what)
			assert.False(t, called)
		}
	}
	st.reads, st.capsAway = 100, true
	unavailable("RequireCapability, the capabilities", wrappersOf(auth, f.accountPK)["RequireCapability"].wrap, token)

	// No wrapper takes the caller for a super administrator meanwhile.
	st.capsAway, st.reads = false, 1
	auth.Bearer(func(w http.ResponseWriter, r *http.Request) {
		assert.False(t, auth.IsSuperAdmin(r, f.accountPK))
	})(httptest.NewRecorder(), bearerReq(f.accountPK, token))
}

func otherToken(t *testing.T) string {
	t.Helper()
	_, _, _, token := makeAccountUserToken(t, []string{user.RoleAdministrator}, 5)
	return token
}

func bearerReq(account, credential string) *http.Request {
	r := ctxReq(account, account, "")
	r.Header.Set("authorization", "Bearer "+credential)
	return r
}

// Every other failure of a lookup refuses, as before.
func TestALookupThatFailsOtherwiseStillRefuses(t *testing.T) {
	f := newViewerFixture(t)
	st := &awayStore{fakeStore: f.store, err: errors.New("the store is broken"), keysAway: true}
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: st, TrustedAccounts: []string{f.accountPK}})
	for credential, reads := range map[string]int{f.tokens["administrator"]: 0, APIKeyPrefix + "secret": 100} {
		st.reads = reads
		called := false
		rr := httptest.NewRecorder()
		auth.Bearer(okHandler(&called))(rr, bearerReq(f.accountPK, credential))
		assert.Equal(t, http.StatusUnauthorized, rr.Code)
		assert.False(t, called)
	}
	st.reads = 1
	called := false
	rr := httptest.NewRecorder()
	auth.RequireAdmin(f.accountPK, okHandler(&called))(rr, bearerReq(f.accountPK, f.tokens["administrator"]))
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.False(t, called)
}

// remoteIdentities is what a process without a store is given: identities
// and a KeyResolver, and no KeyLookup.
type remoteIdentities struct {
	lookupOnly
	key APIKey
	err error
}

func (r remoteIdentities) ResolveAPIKey(secret string) (APIKey, bool, error) {
	return r.key, secret == APIKeyPrefix+"known", r.err
}

func TestIdentitiesThatAreAKeyResolverTakeAPIKeys(t *testing.T) {
	f := newViewerFixture(t)
	u := f.users["user"]
	ids := remoteIdentities{lookupOnly: lookupOnly{ids: map[string]*user.User{key(f.accountPK, u.PublicKey): u}},
		key: APIKey{ID: "k1", AccountID: f.accountPK, PublicKey: u.PublicKey}}
	auth := NewAuth(AuthConfig{Logger: testLogger(), Identities: ids, TrustedAccounts: []string{f.accountPK}})
	for secret, want := range map[string]int{"known": http.StatusOK, "other": http.StatusUnauthorized} {
		called := false
		rr := httptest.NewRecorder()
		auth.Bearer(okHandler(&called))(rr, bearerReq("", APIKeyPrefix+secret))
		assert.Equal(t, want, rr.Code, secret)
	}
	// A resolver is asked before the plain lookup of the same store.
	both := struct {
		fakeKeys
		remoteIdentities
	}{fakeKeys{secret: APIKeyPrefix + "known", key: ids.key}, remoteIdentities{lookupOnly: ids.lookupOnly, err: errAway}}
	auth = NewAuth(AuthConfig{Logger: testLogger(), Identities: ids, Keys: both, TrustedAccounts: []string{f.accountPK}})
	called := false
	rr := httptest.NewRecorder()
	auth.Bearer(okHandler(&called))(rr, bearerReq("", APIKeyPrefix+"known"))
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
}

// requestIdentities is remoteIdentities that is told the request.
type requestIdentities struct {
	remoteIdentities
	told *[]string
}

func (r requestIdentities) ResolveRequestAPIKey(req *http.Request, secret string) (APIKey, bool, error) {
	*r.told = append(*r.told, req.RemoteAddr)
	return r.ResolveAPIKey(secret)
}

func TestTheBearerCheckTellsWhichRequestAKeyCameWith(t *testing.T) {
	f := newViewerFixture(t)
	u := f.users["user"]
	var told []string
	ids := requestIdentities{remoteIdentities{lookupOnly: lookupOnly{ids: map[string]*user.User{key(f.accountPK, u.PublicKey): u}},
		key: APIKey{ID: "k1", AccountID: f.accountPK, PublicKey: u.PublicKey}}, &told}
	auth := NewAuth(AuthConfig{Logger: testLogger(), Identities: ids, TrustedAccounts: []string{f.accountPK}})
	called := false
	rr := httptest.NewRecorder()
	r := bearerReq("", APIKeyPrefix+"known")
	r.RemoteAddr = "192.0.2.7:1000"
	auth.Bearer(okHandler(&called))(rr, r)
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, []string{"192.0.2.7:1000"}, told)
}
