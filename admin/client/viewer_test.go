package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// viewerFixture is one account with a user of each set of roles, each with
// a token as a sign-in mints it (its roles as tags).
type viewerFixture struct {
	accountPK string
	store     *fakeStore
	users     map[string]*user.User
	tokens    map[string]string
}

func newViewerFixture(t *testing.T) *viewerFixture {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountPK, err := kp.PublicKey()
	require.NoError(t, err)
	f := &viewerFixture{accountPK: accountPK, store: newFakeStore(), users: map[string]*user.User{}, tokens: map[string]string{}}
	for name, roles := range map[string][]string{
		"viewer":          {user.RoleViewer},
		"legacy viewer":   {"viewers"},
		"user":            {user.RoleUser},
		"administrator":   {user.RoleAdministrator},
		"viewer and user": {user.RoleViewer, user.RoleUser},
		"no role":         nil,
	} {
		u, _, err := user.NewUser(&user.UserConfig{Email: strings.ReplaceAll(name, " ", "-") + "@test.local", Password: "pw", Roles: roles, AccountID: accountPK}, kp)
		require.NoError(t, err)
		token, err := u.MintUserToken(kp, time.Hour)
		require.NoError(t, err)
		f.users[name], f.tokens[name] = u, token
		f.store.usersByPubKey[key(accountPK, u.PublicKey)] = u
	}
	return f
}

// call sends one request of the named caller through the wrapped handler
// and reports the status, the body and whether the handler ran.
func (f *viewerFixture) call(wrap func(http.HandlerFunc) http.HandlerFunc, caller, method string) (int, string, bool) {
	called := false
	r := ctxReq(f.accountPK, f.accountPK, "")
	r.Method = method
	r.Header.Set("authorization", "Bearer "+f.tokens[caller])
	rr := httptest.NewRecorder()
	wrap(okHandler(&called)).ServeHTTP(rr, r)
	return rr.Code, rr.Body.String(), called
}

var (
	readMethods  = []string{http.MethodGet, http.MethodHead, http.MethodOptions}
	writeMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
)

// A viewer reads through Bearer and writes nothing; everyone else is as
// before, an identity with no role included.
func TestBearerRefusesAViewersWrites(t *testing.T) {
	f := newViewerFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.accountPK}})
	for caller := range f.tokens {
		viewer := caller == "viewer" || caller == "legacy viewer"
		for _, method := range readMethods {
			code, _, called := f.call(auth.Bearer, caller, method)
			assert.Equal(t, http.StatusOK, code, "%s %s", caller, method)
			assert.True(t, called, "%s %s", caller, method)
		}
		for _, method := range writeMethods {
			code, body, called := f.call(auth.Bearer, caller, method)
			if viewer {
				assert.Equal(t, http.StatusForbidden, code, "%s %s", caller, method)
				assert.Contains(t, body, "read only", "%s %s", caller, method)
				assert.False(t, called, "%s %s", caller, method)
				continue
			}
			assert.Equal(t, http.StatusOK, code, "%s %s", caller, method)
			assert.True(t, called, "%s %s", caller, method)
		}
	}
}

// BearerViewer and BasicOrBearer let a viewer through whatever the method,
// and the handler can still ask who it has.
func TestBearerViewerTakesAViewersWrites(t *testing.T) {
	f := newViewerFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.accountPK}})
	for name, wrap := range map[string]func(http.HandlerFunc) http.HandlerFunc{"BearerViewer": auth.BearerViewer, "BasicOrBearer": auth.BasicOrBearer} {
		for _, method := range writeMethods {
			code, _, called := f.call(wrap, "viewer", method)
			assert.Equal(t, http.StatusOK, code, "%s %s", name, method)
			assert.True(t, called, "%s %s", name, method)
		}
	}
	for caller, want := range map[string]bool{"viewer": true, "legacy viewer": true, "user": false, "administrator": false, "viewer and user": false, "no role": false} {
		var got bool
		r := ctxReq(f.accountPK, f.accountPK, "")
		r.Method = http.MethodPost
		r.Header.Set("authorization", "Bearer "+f.tokens[caller])
		auth.BearerViewer(func(w http.ResponseWriter, r *http.Request) { got = ReadOnlyFromContext(r.Context()) }).ServeHTTP(httptest.NewRecorder(), r)
		assert.Equal(t, want, got, caller)
	}
	assert.False(t, ReadOnlyFromContext(ctxReq(f.accountPK, f.accountPK, "").Context()), "a request no bearer check passed")
}

// The role is the record's, read at the request: a user made a viewer
// loses its writes with the token it already holds, and one given the user
// role gains them.
func TestTheViewerRuleReadsTheRecord(t *testing.T) {
	f := newViewerFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.accountPK}})

	f.users["user"].Roles = []string{user.RoleViewer}
	code, _, called := f.call(auth.Bearer, "user", http.MethodPost)
	assert.Equal(t, http.StatusForbidden, code)
	assert.False(t, called)

	f.users["viewer"].Roles = []string{user.RoleUser}
	code, _, called = f.call(auth.Bearer, "viewer", http.MethodPost)
	assert.Equal(t, http.StatusOK, code)
	assert.True(t, called)
}

// A service in another process has no identities to ask: the token's own
// role tags decide.
func TestTheViewerRuleWithoutIdentitiesReadsTheToken(t *testing.T) {
	f := newViewerFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), TrustedAccounts: []string{f.accountPK}})
	for caller, refused := range map[string]bool{"viewer": true, "legacy viewer": true, "user": false, "administrator": false, "viewer and user": false, "no role": false} {
		code, _, called := f.call(auth.Bearer, caller, http.MethodDelete)
		if refused {
			assert.Equal(t, http.StatusForbidden, code, caller)
			assert.False(t, called, caller)
		} else {
			assert.Equal(t, http.StatusOK, code, caller)
			assert.True(t, called, caller)
		}
		code, _, called = f.call(auth.Bearer, caller, http.MethodGet)
		assert.Equal(t, http.StatusOK, code, caller)
		assert.True(t, called, caller)
	}
}

// A role wrapper names its role, and that is the whole rule: the viewer
// check is not applied on top of it.
func TestRequireRoleNamesItsOwnRule(t *testing.T) {
	f := newViewerFixture(t)
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.accountPK}})
	viewers := func(h http.HandlerFunc) http.HandlerFunc { return auth.RequireRole("ADMIN-ACCT", user.RoleViewer, h) }
	code, _, called := f.call(viewers, "viewer", http.MethodPost)
	assert.Equal(t, http.StatusOK, code)
	assert.True(t, called)

	admins := func(h http.HandlerFunc) http.HandlerFunc { return auth.RequireAdmin("ADMIN-ACCT", h) }
	code, _, called = f.call(admins, "viewer", http.MethodGet)
	assert.Equal(t, http.StatusForbidden, code)
	assert.False(t, called)
}

func TestReadOnlyRoles(t *testing.T) {
	for _, tc := range []struct {
		roles []string
		want  bool
	}{
		{nil, false},
		{[]string{user.RoleViewer}, true},
		{[]string{"viewers"}, true},
		{[]string{user.RoleUser}, false},
		{[]string{user.RoleAdministrator}, false},
		{[]string{user.RoleViewer, user.RoleUser}, false},
		{[]string{user.RoleViewer, "administrators"}, false},
		{[]string{"something else"}, false},
	} {
		assert.Equal(t, tc.want, user.ReadOnly(tc.roles), "%v", tc.roles)
	}
}

// fakeKeys is a KeyLookup of one key.
type fakeKeys struct {
	secret string
	key    APIKey
}

func (f fakeKeys) LookupAPIKey(secret string) (APIKey, bool) {
	return f.key, secret == f.secret
}

// An API key is taken as its identity where there are identities to ask,
// never passes for an administrator and never where a sign-in is required.
func TestAnAPIKeyIsABearerWithLimits(t *testing.T) {
	f := newViewerFixture(t)
	admin := f.users["administrator"]
	const secret = APIKeyPrefix + "secret"
	keys := fakeKeys{secret: secret, key: APIKey{ID: "k1", AccountID: f.accountPK, PublicKey: admin.PublicKey}}
	call := func(auth *Auth, wrap func(http.HandlerFunc) http.HandlerFunc, credential, account, method string) (int, string, *http.Request) {
		var seen *http.Request
		r := ctxReq(account, account, "")
		r.Method = method
		r.Header.Set("authorization", "Bearer "+credential)
		rr := httptest.NewRecorder()
		wrap(func(w http.ResponseWriter, r *http.Request) { seen = r }).ServeHTTP(rr, r)
		return rr.Code, rr.Body.String(), seen
	}
	auth := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: keys, TrustedAccounts: []string{f.accountPK}})

	// No account named: the key carries it.
	code, _, seen := call(auth, auth.Bearer, secret, "", http.MethodPost)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, seen)
	assert.Equal(t, f.accountPK, AccountIDFromContext(seen.Context()))
	assert.Equal(t, admin.PublicKey, UserIDFromContext(seen.Context()))
	assert.Equal(t, "k1", APIKeyFromContext(seen.Context()))
	assert.False(t, ReadOnlyFromContext(seen.Context()))
	assert.False(t, auth.IsSuperAdmin(seen, f.accountPK), "a key never administers")

	// Its own account named passes; another, an unknown key and an
	// untrusted account do not.
	code, _, _ = call(auth, auth.Bearer, secret, f.accountPK, http.MethodGet)
	assert.Equal(t, http.StatusOK, code)
	code, _, _ = call(auth, auth.Bearer, secret, "ANOTHER", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)
	code, _, _ = call(auth, auth.Bearer, APIKeyPrefix+"other", "", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)
	untrusted := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: keys})
	code, _, _ = call(untrusted, untrusted.Bearer, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)

	// Where a sign-in is required, and for the administrator role.
	for name, wrap := range map[string]func(http.HandlerFunc) http.HandlerFunc{
		"BearerSession": auth.BearerSession,
		"BasicOrBearer": auth.BasicOrBearer,
		"RequireAdmin":  func(h http.HandlerFunc) http.HandlerFunc { return auth.RequireAdmin("ADMIN-ACCT", h) },
		"RequireSuperAdmin": func(h http.HandlerFunc) http.HandlerFunc {
			return auth.RequireSuperAdmin(f.accountPK, h)
		},
	} {
		code, body, seen := call(auth, wrap, secret, "", http.MethodGet)
		assert.Equal(t, http.StatusForbidden, code, name)
		assert.Nil(t, seen, name)
		if name != "RequireSuperAdmin" {
			assert.Contains(t, body, "a sign-in is required", name)
		}
		// The administrator's own token passes the same wrapper.
		code, _, _ = call(auth, wrap, f.tokens["administrator"], f.accountPK, http.MethodGet)
		assert.Equal(t, http.StatusOK, code, name)
	}

	// A read-only key, and a viewer's key, read only.
	ro := keys
	ro.key.ReadOnly = true
	readOnly := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: ro, TrustedAccounts: []string{f.accountPK}})
	code, body, _ := call(readOnly, readOnly.Bearer, secret, "", http.MethodPost)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, "read only")
	code, _, _ = call(readOnly, readOnly.Bearer, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusOK, code)
	viewers := keys
	viewers.key.PublicKey = f.users["viewer"].PublicKey
	ofViewer := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: viewers, TrustedAccounts: []string{f.accountPK}})
	code, _, _ = call(ofViewer, ofViewer.Bearer, secret, "", http.MethodDelete)
	assert.Equal(t, http.StatusForbidden, code)

	// A role wrapper lets a key through for a role its holder has, but a
	// read-only one never writes there either.
	readers := keys
	readers.key.PublicKey, readers.key.ReadOnly = f.users["user"].PublicKey, true
	ofUser := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: readers, TrustedAccounts: []string{f.accountPK}})
	users := func(h http.HandlerFunc) http.HandlerFunc { return ofUser.RequireRole("ADMIN-ACCT", user.RoleUser, h) }
	code, _, _ = call(ofUser, users, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusOK, code)
	code, body, seen = call(ofUser, users, secret, "", http.MethodPost)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, "read only")
	assert.Nil(t, seen)
	readers.key.ReadOnly = false
	ofUser = NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, Keys: readers, TrustedAccounts: []string{f.accountPK}})
	code, _, _ = call(ofUser, users, secret, "", http.MethodPost)
	assert.Equal(t, http.StatusOK, code)

	// The identity gone: the key stops at once.
	delete(f.store.usersByPubKey, key(f.accountPK, admin.PublicKey))
	code, _, _ = call(auth, auth.Bearer, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)

	// Without identities (a service in another process) no key is taken,
	// and without a key lookup none either.
	alone := NewAuth(AuthConfig{Logger: testLogger(), Keys: keys, TrustedAccounts: []string{f.accountPK}})
	code, _, _ = call(alone, alone.Bearer, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)
	none := NewAuth(AuthConfig{Logger: testLogger(), Store: f.store, TrustedAccounts: []string{f.accountPK}})
	code, _, _ = call(none, none.Bearer, secret, "", http.MethodGet)
	assert.Equal(t, http.StatusUnauthorized, code)
}
