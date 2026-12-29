package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyFixture is an admin with one tenant: an administrator, a user, a
// viewer and a service, and helpers that call the router with a sign-in's
// token or with an API key.
type keyFixture struct {
	as                    *AdminServer
	tenant                string
	admin, member, viewer tokenTestUser
	service               *user.Service
}

func newKeyFixture(t *testing.T) *keyFixture {
	t.Helper()
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	tenant := makeAccount(t, as, "tenant-keys")
	as.auth.AddTrustedAccount(tenant)
	svc, err := as.Store().NewService(&user.UserConfig{AccountID: tenant, Name: "importer"})
	require.NoError(t, err)
	return &keyFixture{
		as: as, tenant: tenant, service: svc,
		admin:  makeTokenTestUser(t, as, tenant, "admin@tenant-keys.example.com", []string{user.RoleAdministrator}),
		member: makeTokenTestUser(t, as, tenant, "member@tenant-keys.example.com", []string{user.RoleUser}),
		viewer: makeTokenTestUser(t, as, tenant, "viewer@tenant-keys.example.com", []string{user.RoleViewer}),
	}
}

// do sends one request with the bearer; account is the X-Blackbox-AccountID
// header, left out when "".
func (f *keyFixture) do(bearer, account, method, path, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if account != "" {
		r.Header.Set("X-Blackbox-AccountID", account)
	}
	r.Header.Set("Authorization", "Bearer "+bearer)
	rr := httptest.NewRecorder()
	f.as.Router.ServeHTTP(rr, r)
	return rr
}

// makeKey makes a key as the user through the route and returns it.
func (f *keyFixture) makeKey(t *testing.T, u tokenTestUser, path, body string) APIKeyCreated {
	t.Helper()
	rr := f.do(u.bearer, f.tenant, http.MethodPost, path, body)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var k APIKeyCreated
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &k))
	require.True(t, strings.HasPrefix(k.Key, APIKeyPrefix), "the secret is answered once")
	require.Len(t, k.Key, len(APIKeyPrefix)+apiKeySecretChars)
	return k
}

// TestAnAPIKeyActsAsItsIdentity: a key needs no account header, reads and
// writes as its holder may, and stops with a revocation, an expiry and the
// deletion of its holder.
func TestAnAPIKeyActsAsItsIdentity(t *testing.T) {
	f := newKeyFixture(t)
	k := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"laptop"}`)
	assert.Equal(t, IdentityKindUser, k.Kind)
	assert.Equal(t, f.member.user.ID, k.Identity)
	assert.Equal(t, f.member.user.ID, k.CreatedBy)
	assert.False(t, k.ReadOnly)
	assert.Nil(t, k.ExpiresAt)

	// Only the hash is stored.
	var raw []json.RawMessage
	require.NoError(t, f.as.Store().Get(apiKeyRecordPrefix, &raw))
	require.Len(t, raw, 1)
	assert.NotContains(t, string(raw[0]), strings.TrimPrefix(k.Key, APIKeyPrefix))

	// It reads and writes as the user, with and without the header.
	assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	assert.Equal(t, http.StatusOK, f.do(k.Key, f.tenant, http.MethodGet, "/api/v1/apitokens", "").Code)
	rr := f.do(k.Key, "", http.MethodPost, "/api/v1/apitokens", "{}")
	assert.NotEqual(t, http.StatusUnauthorized, rr.Code)
	assert.NotEqual(t, http.StatusForbidden, rr.Code, rr.Body.String())
	// A header that names another account, and a malformed or unknown key.
	assert.Equal(t, http.StatusUnauthorized, f.do(k.Key, f.as.AdminAccountID(), http.MethodGet, "/api/v1/roles", "").Code)
	assert.Equal(t, http.StatusUnauthorized, f.do(APIKeyPrefix+"short", "", http.MethodGet, "/api/v1/roles", "").Code)
	other, _, err := newAPIKey()
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, f.do(other, "", http.MethodGet, "/api/v1/roles", "").Code)

	// Its use is recorded.
	rr = f.do(f.member.bearer, f.tenant, http.MethodGet, "/api/v1/apikeys", "")
	require.Equal(t, http.StatusOK, rr.Code)
	var mine []APIKeyView
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &mine))
	require.Len(t, mine, 1)
	assert.Equal(t, k.ID, mine[0].ID)
	assert.NotNil(t, mine[0].LastUsedAt)
	assert.NotContains(t, rr.Body.String(), "bbk_")
	assert.NotContains(t, rr.Body.String(), "hash")

	// The role on record counts at each request: made a viewer, the key
	// reads only.
	setRoles := func(roles ...string) {
		_, err := f.as.Store().UpdateUser(f.tenant, f.member.user.ID, func(u *user.User) error { u.SetRoles(roles); return nil })
		require.NoError(t, err)
	}
	setRoles(user.RoleViewer)
	rr = f.do(k.Key, "", http.MethodPost, "/api/v1/apitokens", "{}")
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.Contains(t, rr.Body.String(), "read only")
	assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	setRoles(user.RoleUser)

	// An expired key.
	short := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"short","expires_in_days":1}`)
	require.NotNil(t, short.ExpiresAt)
	assert.WithinDuration(t, time.Now().AddDate(0, 0, 1), *short.ExpiresAt, time.Minute)
	past := time.Now().Add(-time.Hour)
	var rec apiKeyRecord
	require.NoError(t, f.as.Store().GetOne(apiKeyRecordPrefix+apiKeyHash(short.Key), &rec))
	rec.ExpiresAt = &past
	require.NoError(t, f.as.Store().Update(func(tx *store.Tx) error { return tx.PutJSON(apiKeyRecordPrefix+rec.Hash, rec) }))
	assert.Equal(t, http.StatusUnauthorized, f.do(short.Key, "", http.MethodGet, "/api/v1/roles", "").Code)

	// Revoked.
	rr = f.do(f.member.bearer, f.tenant, http.MethodDelete, "/api/v1/apikeys/"+k.ID, "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.JSONEq(t, `{"id":"`+k.ID+`","deleted":true}`, rr.Body.String())
	assert.Equal(t, http.StatusUnauthorized, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	rr = f.do(f.member.bearer, f.tenant, http.MethodDelete, "/api/v1/apikeys/"+k.ID, "")
	assert.JSONEq(t, `{"id":"`+k.ID+`","deleted":false}`, rr.Body.String())

	// The holder deleted: its key stops, and its record goes.
	last := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"last"}`)
	require.Equal(t, http.StatusOK, f.do(last.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	rr = f.do(f.admin.bearer, f.tenant, http.MethodDelete, "/api/v1/users/"+f.member.user.ID, "")
	require.Equal(t, http.StatusNoContent, rr.Code, rr.Body.String())
	assert.Equal(t, http.StatusUnauthorized, f.do(last.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	left, err := f.as.Store().apiKeys(func(k apiKeyRecord) bool { return k.PublicKey == f.member.user.PublicKey })
	require.NoError(t, err)
	assert.Empty(t, left)
}

// TestAReadOnlyKeyReadsOnly: read_only takes the writes away whatever the
// holder's role, and a viewer's key reads only without it.
func TestAReadOnlyKeyReadsOnly(t *testing.T) {
	f := newKeyFixture(t)
	for name, k := range map[string]APIKeyCreated{
		"a user's read-only key":           f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"dashboard","read_only":true}`),
		"an administrator's read-only key": f.makeKey(t, f.admin, "/api/v1/apikeys", `{"name":"report","read_only":true}`),
		"a viewer's key":                   f.makeKey(t, f.viewer, "/api/v1/apikeys", `{"name":"mine"}`),
	} {
		assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/apitokens", "").Code, name)
		for _, w := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/apitokens"},
			{http.MethodPut, "/api/v1/secrets/x"},
			{http.MethodPost, "/api/v1/pairing-tokens"},
			{http.MethodDelete, "/api/v1/apitokens/x"},
		} {
			rr := f.do(k.Key, "", w.method, w.path, "{}")
			assert.Equal(t, http.StatusForbidden, rr.Code, "%s: %s %s", name, w.method, w.path)
			assert.Contains(t, rr.Body.String(), "read only", "%s: %s %s", name, w.method, w.path)
		}
	}
	rr := f.do(f.member.bearer, f.tenant, http.MethodGet, "/api/v1/apikeys", "")
	var mine []APIKeyView
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &mine))
	require.Len(t, mine, 1)
	assert.True(t, mine[0].ReadOnly)
}

// TestAKeyNeverAdministersOrSignsIn: an administrator's key passes no
// administrator's route, and no key mints a session, reads a credentials
// file, changes a password or a second factor, or lists, makes or revokes
// keys.
func TestAKeyNeverAdministersOrSignsIn(t *testing.T) {
	f := newKeyFixture(t)
	k := f.makeKey(t, f.admin, "/api/v1/apikeys", `{"name":"automation"}`)
	root, _, err := f.as.Store().GetUserByEmail(testAdminEmail)
	require.NoError(t, err)
	super := f.makeSuperKey(t, root)

	// The administrator's own token passes; its key does not.
	require.Equal(t, http.StatusOK, f.do(f.admin.bearer, f.tenant, http.MethodGet, "/api/v1/users", "").Code)
	for name, key := range map[string]string{"an administrator's key": k.Key, "a super administrator's key": super} {
		for _, a := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/users", ""},
			{http.MethodPost, "/api/v1/users", `{"email":"made@tenant-keys.example.com","password":"pw","roles":["administrator"]}`},
			{http.MethodGet, "/api/v1/accounts", ""},
			{http.MethodPost, "/api/v1/invitations", `{"email":"asked@tenant-keys.example.com"}`},
			{http.MethodGet, "/api/v1/accounts/me/apikeys", ""},
			{http.MethodPost, "/api/v1/services/" + f.service.ID + "/apikeys", `{"name":"x"}`},
			{http.MethodPost, "/api/v1/pairing-tokens", `{"name":"host"}`},
			{http.MethodPut, "/api/v1/secrets/x", `{"value":"v"}`},
			{http.MethodGet, "/api/v1/secrets", ""},
		} {
			rr := f.do(key, "", a.method, a.path, a.body)
			assert.Equal(t, http.StatusForbidden, rr.Code, "%s: %s %s: %s", name, a.method, a.path, rr.Body.String())
		}
		for _, s := range []struct{ method, path, body string }{
			{http.MethodPost, "/api/v1/users/x/token", ""},
			{http.MethodGet, "/api/v1/logout", ""},
			{http.MethodPost, "/api/v1/users/me/credentials", ""},
			{http.MethodPost, "/api/v1/users/me/revoke-sessions", ""},
			{http.MethodPut, "/api/v1/users/me/password", `{"current_password":"pw","new_password":"another-password-1"}`},
			{http.MethodPut, "/api/v1/users/me/preferences/density", `{"value":"compact"}`},
			{http.MethodPost, "/api/v1/users/me/totp", ""},
			{http.MethodPost, "/api/v1/users/me/totp/remove", ""},
			{http.MethodPost, "/api/v1/telegram/codes", ""},
			{http.MethodGet, "/api/v1/apikeys", ""},
			{http.MethodPost, "/api/v1/apikeys", `{"name":"another"}`},
			{http.MethodDelete, "/api/v1/apikeys/" + k.ID, ""},
			{http.MethodPost, "/api/v1/oauth/accounts", `{"account_name":"x","oauth_subject":"y"}`},
		} {
			rr := f.do(key, "", s.method, s.path, s.body)
			assert.Equal(t, http.StatusForbidden, rr.Code, "%s: %s %s", name, s.method, s.path)
			assert.Contains(t, rr.Body.String(), "a sign-in is required", "%s: %s %s", name, s.method, s.path)
		}
	}
	// Nothing was made on the way, and the key still stands.
	_, _, err = f.as.Store().GetUserByEmail("made@tenant-keys.example.com")
	assert.Error(t, err)
	assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
}

// makeSuperKey makes a key for the first administrator of the ADMIN
// account.
func (f *keyFixture) makeSuperKey(t *testing.T, root *user.User) string {
	t.Helper()
	k, secret, err := f.as.Store().addAPIKey(apiKeyRecord{Account: f.as.AdminAccountID(), PublicKey: root.PublicKey, Kind: IdentityKindUser, Identity: root.ID, Name: "root"}, 0)
	require.NoError(t, err)
	require.NotEmpty(t, k.ID)
	return secret
}

// TestServiceAPIKeys: an administrator makes a key for a service of its
// account; it acts as the service, which no role wrapper lets through, and
// an administrator of another account neither sees nor revokes it.
func TestServiceAPIKeys(t *testing.T) {
	f := newKeyFixture(t)
	path := "/api/v1/services/" + f.service.ID + "/apikeys"
	assert.Equal(t, http.StatusForbidden, f.do(f.member.bearer, f.tenant, http.MethodPost, path, `{"name":"nightly"}`).Code)
	assert.Equal(t, http.StatusNotFound, f.do(f.admin.bearer, f.tenant, http.MethodPost, "/api/v1/services/nobody/apikeys", `{"name":"nightly"}`).Code)
	assert.Equal(t, http.StatusBadRequest, f.do(f.admin.bearer, f.tenant, http.MethodPost, path, `{"name":""}`).Code)
	assert.Equal(t, http.StatusBadRequest, f.do(f.admin.bearer, f.tenant, http.MethodPost, path, `{"name":"x","expires_in_days":4000}`).Code)

	k := f.makeKey(t, f.admin, path, `{"name":"nightly","read_only":true,"expires_in_days":30}`)
	assert.Equal(t, IdentityKindService, k.Kind)
	assert.Equal(t, f.service.ID, k.Identity)
	assert.Equal(t, f.admin.user.ID, k.CreatedBy)
	assert.True(t, k.ReadOnly)

	// It acts as the service: a bearer route answers it, a role wrapper
	// does not, and a key route asks for a user's sign-in.
	assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	assert.Equal(t, http.StatusForbidden, f.do(k.Key, "", http.MethodGet, "/api/v1/users", "").Code)
	assert.Equal(t, http.StatusForbidden, f.do(k.Key, "", http.MethodGet, "/api/v1/apikeys", "").Code)

	var listed []APIKeyView
	rr := f.do(f.admin.bearer, f.tenant, http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &listed))
	require.Len(t, listed, 1)
	mine := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"mine"}`)
	rr = f.do(f.admin.bearer, f.tenant, http.MethodGet, "/api/v1/accounts/me/apikeys", "")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &listed))
	assert.Len(t, listed, 2, "the account's administrator sees its users' and its services' keys")

	// Another account's administrator, and a user of the same account.
	elsewhere := makeAccount(t, f.as, "tenant-elsewhere")
	f.as.auth.AddTrustedAccount(elsewhere)
	stranger := makeTokenTestUser(t, f.as, elsewhere, "admin@tenant-elsewhere.example.com", []string{user.RoleAdministrator})
	rr = f.do(stranger.bearer, elsewhere, http.MethodGet, "/api/v1/accounts/me/apikeys", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.JSONEq(t, `[]`, rr.Body.String())
	for _, who := range []struct {
		u       tokenTestUser
		account string
	}{{stranger, elsewhere}, {f.viewer, f.tenant}} {
		for _, id := range []string{k.ID, mine.ID} {
			rr = f.do(who.u.bearer, who.account, http.MethodDelete, "/api/v1/apikeys/"+id, "")
			assert.JSONEq(t, `{"id":"`+id+`","deleted":false}`, rr.Body.String())
		}
	}
	// A super administrator names the account.
	root, _, err := f.as.Store().GetUserByEmail(testAdminEmail)
	require.NoError(t, err)
	kp, err := f.as.Store().GetAccountKeyPair(f.as.AdminAccountID())
	require.NoError(t, err)
	rootToken, err := root.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	rr = f.do(rootToken, f.as.AdminAccountID(), http.MethodGet, "/api/v1/accounts/me/apikeys?account_id="+f.tenant, "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &listed))
	assert.Len(t, listed, 2)

	// The account's administrator revokes a user's key and the service's.
	for _, id := range []string{k.ID, mine.ID} {
		rr = f.do(f.admin.bearer, f.tenant, http.MethodDelete, "/api/v1/apikeys/"+id, "")
		assert.JSONEq(t, `{"id":"`+id+`","deleted":true}`, rr.Body.String())
	}
	assert.Equal(t, http.StatusUnauthorized, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)

	// The service deleted: a key made for it stops.
	again := f.makeKey(t, f.admin, path, `{"name":"again"}`)
	require.NoError(t, f.as.Store().DeleteService(f.tenant, f.service.ID))
	assert.Equal(t, http.StatusUnauthorized, f.do(again.Key, "", http.MethodGet, "/api/v1/roles", "").Code, "no identity on record")
	f.as.identityDeleted(f.tenant, IdentityKindService, f.service.PublicKey)
	left, err := f.as.Store().apiKeys(func(k apiKeyRecord) bool { return k.PublicKey == f.service.PublicKey })
	require.NoError(t, err)
	assert.Empty(t, left)
}

// TestAPIKeyLimit: an identity holds at most MaxAPIKeysPerIdentity keys.
func TestAPIKeyLimit(t *testing.T) {
	f := newKeyFixture(t)
	for i := 0; i < MaxAPIKeysPerIdentity; i++ {
		f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"k"}`)
	}
	rr := f.do(f.member.bearer, f.tenant, http.MethodPost, "/api/v1/apikeys", `{"name":"one more"}`)
	assert.Equal(t, http.StatusConflict, rr.Code)
	// Another identity is not counted with it.
	f.makeKey(t, f.viewer, "/api/v1/apikeys", `{"name":"k"}`)
}

// TestGetMeAnswersTheRolesOfNow: a caller reads its own record with the
// roles it has at the request, and a key is never a super administrator.
func TestGetMeAnswersTheRolesOfNow(t *testing.T) {
	f := newKeyFixture(t)
	me := func(bearer, account string) (int, MeResponse) {
		rr := f.do(bearer, account, http.MethodGet, "/api/v1/users/me", "")
		var out MeResponse
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return rr.Code, out
	}
	code, got := me(f.viewer.bearer, f.tenant)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, got.User)
	assert.Equal(t, f.viewer.user.Email, got.User.Email)
	assert.Equal(t, []string{user.RoleViewer}, got.User.Roles)
	assert.False(t, got.IsSuperAdmin)

	// Promoted: the same token reads the new role.
	_, err := f.as.Store().UpdateUser(f.tenant, f.viewer.user.ID, func(u *user.User) error { u.SetRoles([]string{user.RoleAdministrator}); return nil })
	require.NoError(t, err)
	code, got = me(f.viewer.bearer, f.tenant)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, []string{user.RoleAdministrator}, got.User.Roles)
	assert.False(t, got.IsSuperAdmin, "an administrator of a tenant is not a super administrator")

	// The first administrator is one with its token and not with its key.
	root, _, err := f.as.Store().GetUserByEmail(testAdminEmail)
	require.NoError(t, err)
	kp, err := f.as.Store().GetAccountKeyPair(f.as.AdminAccountID())
	require.NoError(t, err)
	rootToken, err := root.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	code, got = me(rootToken, f.as.AdminAccountID())
	require.Equal(t, http.StatusOK, code)
	assert.True(t, got.IsSuperAdmin)
	code, got = me(f.makeSuperKey(t, root), "")
	require.Equal(t, http.StatusOK, code)
	assert.False(t, got.IsSuperAdmin)

	// No secret of the record is answered, and a service is not a user.
	rr := f.do(f.viewer.bearer, f.tenant, http.MethodGet, "/api/v1/users/me", "")
	for _, word := range []string{"seed", "token", "password"} {
		assert.NotContains(t, rr.Body.String(), `"`+word+`"`)
	}
	svcKey := f.makeKey(t, f.admin, "/api/v1/services/"+f.service.ID+"/apikeys", `{"name":"svc"}`)
	code, _ = me(svcKey.Key, "")
	assert.Equal(t, http.StatusForbidden, code)
}

// TestAPastedSecretIsNotLogged: a revoke whose path holds a secret in the
// place of a key id answers deleted: false, and the request line names the
// route's template, never the path.
func TestAPastedSecretIsNotLogged(t *testing.T) {
	f := newKeyFixture(t)
	k := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"pasted"}`)
	logged := func(segment string) (string, string) {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/apikeys/"+segment, nil)
		r.Header.Set("X-Blackbox-AccountID", f.tenant)
		r.Header.Set("Authorization", "Bearer "+f.member.bearer)
		r, path := logger.TrackPath(r)
		rr := httptest.NewRecorder()
		f.as.Router.ServeHTTP(rr, r)
		return path(), rr.Body.String()
	}
	path, body := logged(k.Key)
	assert.Equal(t, apiKeyPathLog, path)
	assert.NotContains(t, path, strings.TrimPrefix(k.Key, APIKeyPrefix))
	assert.Contains(t, body, `"deleted":false`)
	// The key still stands, and its id is logged as it is.
	assert.Equal(t, http.StatusOK, f.do(k.Key, "", http.MethodGet, "/api/v1/roles", "").Code)
	path, body = logged(k.ID)
	assert.Equal(t, "/api/v1/apikeys/"+k.ID, path)
	assert.Contains(t, body, `"deleted":true`)
}

// TestARefusedRevokeLogsNoSecret: a revoke whose path holds a secret and
// that a wrapper refuses before the handler runs (no sign-in, a key in the
// place of a sign-in) is logged without it too.
func TestARefusedRevokeLogsNoSecret(t *testing.T) {
	f := newKeyFixture(t)
	k := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"pasted"}`)
	for bearer, want := range map[string]int{k.Key: http.StatusForbidden, "nothing": http.StatusUnauthorized} {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/apikeys/"+k.Key, nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		r, path := logger.TrackPath(r)
		rr := httptest.NewRecorder()
		f.as.Router.ServeHTTP(rr, r)
		assert.Equal(t, want, rr.Code)
		assert.Equal(t, "/api/v1/apikeys/bbk_...", path())
	}
}

// TestAccountHooksFollowAccounts: a service in the process that keeps its
// own list of trusted accounts is told of an account made or deleted while
// it runs.
func TestAccountHooksFollowAccounts(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	var made, gone []string
	as.OnAccountCreated(func(id, name string) { made = append(made, name+"="+id) })
	as.OnAccountDeleted(func(id string) { gone = append(gone, id) })
	as.OnAccountCreated(nil)
	as.accountCreated(user.Account{ID: "ACCT1", Name: "later"})
	assert.Equal(t, []string{"later=ACCT1"}, made)
	as.accountHooks.deleted("ACCT1")
	assert.Equal(t, []string{"ACCT1"}, gone)
}

// A record that cannot be read says nothing about the key or the identity:
// the store tells it from one that is not there (client.KeyReader, which
// the gateway's host routes answer 503 by), while the bearer check refuses
// both alike.
func TestAKeyOrAnIdentityThatCannotBeReadIsToldFromNone(t *testing.T) {
	f := newKeyFixture(t)
	st := f.as.Store()
	var reader client.KeyReader = st
	made := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"exporter"}`)
	k, ok, err := reader.ReadAPIKey(made.Key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, f.member.user.PublicKey, k.PublicKey)
	for _, none := range []string{"", "bbk_short", client.APIKeyPrefix + strings.Repeat("A", apiKeySecretChars)} {
		_, ok, err = reader.ReadAPIKey(none)
		assert.NoError(t, err)
		assert.False(t, ok)
	}
	require.NoError(t, st.Update(func(tx *store.Tx) error { return tx.Put(apiKeyRecordPrefix+apiKeyHash(made.Key), []byte("not json")) }))
	_, ok, err = reader.ReadAPIKey(made.Key)
	assert.Error(t, err)
	assert.False(t, ok)
	_, ok = st.LookupAPIKey(made.Key)
	assert.False(t, ok)

	// An agent's record: the user lookup finds nothing, and the agent's fails.
	agent, err := st.NewAgent(&user.UserConfig{AccountID: f.tenant, HostID: "h1", Hostname: "host-1"})
	require.NoError(t, err)
	_, err = st.GetUserByPublicKey(f.tenant, agent.PublicKey)
	require.NoError(t, err)
	prefix, err := scopedRecordPrefix(f.tenant, "agent")
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error {
		var keys []string
		if err := tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, _ []byte) error {
			keys = append(keys, key)
			return nil
		}); err != nil {
			return err
		}
		return tx.Put(keys[0], []byte(`{"publicKey":"`+agent.PublicKey+`","hostname":7}`))
	}))
	_, err = st.GetUserByPublicKey(f.tenant, agent.PublicKey)
	assert.Error(t, err)
	u, err := st.GetUserByPublicKey(f.tenant, "UNKNOWN")
	assert.NoError(t, err)
	assert.Empty(t, u.PublicKey)
}
