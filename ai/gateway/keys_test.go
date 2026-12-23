package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createKey makes a gateway key as id and returns the answer.
func (f *fixture) createKey(t *testing.T, id identity, name string, days int) KeyCreated {
	t.Helper()
	r := f.do(t, id, "POST", "/api/v1/gateway/keys", KeyInput{Name: name, ExpiresInDays: days}, true)
	require.Equal(t, http.StatusCreated, r.status, r.body)
	var k KeyCreated
	r.decode(t, &k)
	return k
}

// asKey is a request identity that authenticates with a gateway key and,
// like an OpenAI-style client, sends no account header.
func asKey(secret string) identity { return identity{token: secret} }

func (f *fixture) models(t *testing.T, id identity) (int, []string) {
	t.Helper()
	r := f.do(t, id, "GET", "/v1/models", nil, id.account != "")
	if r.status != http.StatusOK {
		return r.status, nil
	}
	var list ModelList
	r.decode(t, &list)
	out := []string{}
	for _, m := range list.Data {
		out = append(out, m.ID)
	}
	return r.status, out
}

func (f *fixture) listKeys(t *testing.T, id identity) []KeyInfo {
	t.Helper()
	r := f.do(t, id, "GET", "/api/v1/gateway/keys", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ks []KeyInfo
	r.decode(t, &ks)
	return ks
}

func keyIDs(ks []KeyInfo) []string {
	out := []string{}
	for _, k := range ks {
		out = append(out, k.ID)
	}
	return out
}

func TestKeysCreateListRevoke(t *testing.T) {
	f := newFixture(t)

	k := f.createKey(t, f.user, "laptop", 0)
	require.True(t, strings.HasPrefix(k.Key, KeyPrefix))
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(k.Key, KeyPrefix))
	require.NoError(t, err)
	assert.Len(t, raw, 32)
	assert.Len(t, k.ID, 16)
	assert.Equal(t, "laptop", k.Name)
	assert.Equal(t, f.user.identity, k.Identity)
	assert.Equal(t, f.home.id, k.Account)
	assert.Nil(t, k.ExpiresAt)

	// The key calls the model routes as its identity.
	status, names := f.models(t, asKey(k.Key))
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"embed", "embed-local"}, names)
	r := f.do(t, asKey(k.Key), "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": secretText}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, f.user.identity, f.usage.last(t).UserID)
	assert.Equal(t, f.home.id, f.usage.last(t).AccountID)
	// x-api-key stands for the bearer, as for a platform token.
	req, _ := http.NewRequest("GET", f.http.URL+"/v1/models", nil)
	req.Header.Set("x-api-key", k.Key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// The secret is never listed, and its use is recorded.
	r = f.do(t, f.user, "GET", "/api/v1/gateway/keys", nil, true)
	assert.NotContains(t, r.body, k.Key)
	assert.NotContains(t, r.body, keyHash(k.Key))
	ks := f.listKeys(t, f.user)
	require.Len(t, ks, 1)
	assert.Equal(t, k.ID, ks[0].ID)
	require.NotNil(t, ks[0].LastUsedAt)

	// Own keys for everyone, every key for an administrator of the
	// gateway's account; a tenant's administrator is not one.
	ka := f.createKey(t, f.agent, "build host", 30)
	require.NotNil(t, ka.ExpiresAt)
	assert.WithinDuration(t, time.Now().AddDate(0, 0, 30), *ka.ExpiresAt, time.Minute)
	kt := f.createKey(t, f.tenant, "tenant", 0)
	assert.Equal(t, []string{k.ID}, keyIDs(f.listKeys(t, f.user)))
	assert.Equal(t, []string{ka.ID}, keyIDs(f.listKeys(t, f.agent)))
	assert.Equal(t, []string{kt.ID}, keyIDs(f.listKeys(t, f.tenant)))
	assert.ElementsMatch(t, []string{k.ID, ka.ID, kt.ID}, keyIDs(f.listKeys(t, f.admin)))
	var page ListPage[KeyInfo]
	f.do(t, f.admin, "GET", "/api/v1/gateway/keys?limit=1&offset=2", nil, true).decode(t, &page)
	assert.Equal(t, 3, page.Total)
	require.Len(t, page.Items, 1)

	// No grant, no key.
	assert.Equal(t, http.StatusForbidden, f.do(t, f.nobody, "POST", "/api/v1/gateway/keys", KeyInput{Name: "x"}, true).status)

	// Someone else's key answers as an unknown one, and keeps working.
	var del KeyDeleted
	f.do(t, f.user, "DELETE", "/api/v1/gateway/keys/"+ka.ID, nil, true).decode(t, &del)
	assert.Equal(t, KeyDeleted{ID: ka.ID, Deleted: false}, del)
	f.do(t, f.user, "DELETE", "/api/v1/gateway/keys/0123456789abcdef", nil, true).decode(t, &del)
	assert.Equal(t, KeyDeleted{ID: "0123456789abcdef", Deleted: false}, del)
	f.do(t, f.tenant, "DELETE", "/api/v1/gateway/keys/"+ka.ID, nil, true).decode(t, &del)
	assert.False(t, del.Deleted)
	status, _ = f.models(t, asKey(ka.Key))
	assert.Equal(t, http.StatusOK, status)

	// The owner revokes its own; an administrator anyone's.
	f.do(t, f.user, "DELETE", "/api/v1/gateway/keys/"+k.ID, nil, true).decode(t, &del)
	assert.True(t, del.Deleted)
	f.do(t, f.admin, "DELETE", "/api/v1/gateway/keys/"+ka.ID, nil, true).decode(t, &del)
	assert.True(t, del.Deleted)
	f.do(t, f.admin, "DELETE", "/api/v1/gateway/keys/"+ka.ID, nil, true).decode(t, &del)
	assert.False(t, del.Deleted)
	for _, secret := range []string{k.Key, ka.Key} {
		status, _ = f.models(t, asKey(secret))
		assert.Equal(t, http.StatusUnauthorized, status)
	}
	assert.Equal(t, []string{kt.ID}, keyIDs(f.listKeys(t, f.admin)))

	// Not an id: answered as an unknown one, without a log line of its
	// own.
	f.do(t, f.user, "DELETE", "/api/v1/gateway/keys/not-a-key-id", nil, true).decode(t, &del)
	assert.Equal(t, KeyDeleted{ID: "not-a-key-id", Deleted: false}, del)

	logs := f.logs.all()
	assert.Contains(t, logs, "gateway: key create")
	assert.Contains(t, logs, "gateway: key revoke")
	assert.NotContains(t, logs, `"keyID":"not-a-key-id"`)
	for _, secret := range []string{k.Key, ka.Key, kt.Key} {
		assert.NotContains(t, logs, secret)
		assert.NotContains(t, logs, strings.TrimPrefix(secret, KeyPrefix))
	}
	f.noLeak(t)
}

func TestKeyValidation(t *testing.T) {
	f := newFixture(t)
	for _, in := range []any{
		KeyInput{Name: ""},
		KeyInput{Name: "   "},
		KeyInput{Name: strings.Repeat("n", 65)},
		KeyInput{Name: "tab\there"},
		KeyInput{Name: "x", ExpiresInDays: -1},
		KeyInput{Name: "x", ExpiresInDays: 3651},
		"not an object",
	} {
		r := f.do(t, f.user, "POST", "/api/v1/gateway/keys", in, true)
		assert.Equal(t, http.StatusBadRequest, r.status, "%v: %s", in, r.body)
	}
	k := f.createKey(t, f.user, strings.Repeat("n", 64), 3650)
	assert.Len(t, k.Name, 64)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, identity{}, "GET", "/api/v1/gateway/keys", nil, false).status)
}

func TestAKeyNeverManagesKeys(t *testing.T) {
	f := newFixture(t)
	k := f.createKey(t, f.admin, "admin laptop", 0)
	other := f.createKey(t, f.user, "laptop", 0)
	key := asKey(k.Key)
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/gateway/keys", nil},
		{"POST", "/api/v1/gateway/keys", KeyInput{Name: "more"}},
		{"DELETE", "/api/v1/gateway/keys/" + k.ID, nil},
		{"DELETE", "/api/v1/gateway/keys/" + other.ID, nil},
	} {
		r := f.do(t, key, tc.method, tc.path, tc.body, false)
		assert.Equal(t, http.StatusForbidden, r.status, "%s %s: %s", tc.method, tc.path, r.body)
	}
	assert.Len(t, f.listKeys(t, f.admin), 2)
}

func TestKeyUnknownExpiredAndMalformed(t *testing.T) {
	f := newFixture(t)
	k := f.createKey(t, f.user, "short-lived", 1)
	status, _ := f.models(t, asKey(k.Key))
	require.Equal(t, http.StatusOK, status)

	// Expired: the record's expiry has passed.
	var rec keyRecord
	require.NoError(t, f.gw.st.GetOne(keyPrefix+keyHash(k.Key), &rec))
	past := time.Now().Add(-time.Second)
	rec.ExpiresAt = &past
	require.NoError(t, f.gw.st.PutOne(keyPrefix+keyHash(k.Key), rec))
	status, _ = f.models(t, asKey(k.Key))
	assert.Equal(t, http.StatusUnauthorized, status)

	// Unknown, malformed.
	for _, bad := range []string{
		KeyPrefix + base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		KeyPrefix + "short",
		KeyPrefix + strings.Repeat("*", 43),
		KeyPrefix,
	} {
		status, _ = f.models(t, asKey(bad))
		assert.Equal(t, http.StatusUnauthorized, status, bad)
	}

	// A request naming another account than the key's is refused.
	k2 := f.createKey(t, f.user, "laptop", 0)
	r := f.do(t, identity{token: k2.Key, account: f.tenant.account}, "GET", "/v1/models", nil, true)
	assert.Equal(t, http.StatusUnauthorized, r.status)
	r = f.do(t, identity{token: k2.Key, account: f.home.id}, "GET", "/v1/models", nil, true)
	assert.Equal(t, http.StatusOK, r.status)
}

func TestKeyFollowsItsIdentity(t *testing.T) {
	f := newFixture(t)
	k := f.createKey(t, f.user, "laptop", 0)
	key := asKey(k.Key)

	// Promoted to administrator: every alias.
	u := f.ids.users[f.user.key]
	u.Roles = []string{user.RoleAdministrator}
	_, names := f.models(t, key)
	assert.Equal(t, []string{"embed", "embed-free", "embed-local", "rerank"}, names)
	u.Roles = nil
	_, names = f.models(t, key)
	assert.Equal(t, []string{"embed", "embed-local"}, names)

	// Its grant removed: 403, as for its token.
	_, err := f.gw.deleteGrant(f.user.identity)
	require.NoError(t, err)
	status, _ := f.models(t, key)
	assert.Equal(t, http.StatusForbidden, status)

	// The identity deleted: the key stops working.
	delete(f.ids.users, f.user.key)
	status, _ = f.models(t, key)
	assert.Equal(t, http.StatusUnauthorized, status)

	// An agent's key works while the agent exists.
	ka := f.createKey(t, f.agent, "agent", 0)
	_, names = f.models(t, asKey(ka.Key))
	assert.Equal(t, []string{"rerank"}, names)
	delete(f.ids.users, f.agent.key)
	status, _ = f.models(t, asKey(ka.Key))
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestKeyWithoutIdentityStore(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IdentityStore = nil })
	// Every caller is keyed by its public key and none is an
	// administrator.
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.admin.key, Aliases: []string{"rerank"}}))
	k := f.createKey(t, f.admin, "laptop", 0)
	assert.Equal(t, f.admin.key, k.Identity)
	_, names := f.models(t, asKey(k.Key))
	assert.Equal(t, []string{"rerank"}, names)
	assert.Len(t, f.listKeys(t, f.admin), 1)
}

func TestKeyLimit(t *testing.T) {
	f := newFixture(t)
	for i := range MaxKeysPerIdentity {
		f.createKey(t, f.user, fmt.Sprintf("key %d", i), 0)
	}
	r := f.do(t, f.user, "POST", "/api/v1/gateway/keys", KeyInput{Name: "one too many"}, true)
	assert.Equal(t, http.StatusConflict, r.status, r.body)
	// Another identity is not affected; a revoke makes room.
	f.createKey(t, f.admin, "admin", 0)
	ks := f.listKeys(t, f.user)
	require.Len(t, ks, MaxKeysPerIdentity)
	var del KeyDeleted
	f.do(t, f.user, "DELETE", "/api/v1/gateway/keys/"+ks[0].ID, nil, true).decode(t, &del)
	require.True(t, del.Deleted)
	f.createKey(t, f.user, "again", 0)
}

func TestKeyContract(t *testing.T) {
	f := newFixture(t)
	resp, err := http.Get(f.http.URL + "/api/v1/openapi.json")
	require.NoError(t, err)
	defer resp.Body.Close()
	var doc map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&doc))
	paths, _ := doc["paths"].(map[string]any)
	for _, p := range []string{"/api/v1/gateway/keys", "/api/v1/gateway/keys/{id}", "/api/v1/gateway/spend"} {
		assert.Contains(t, paths, p)
	}
	assert.Equal(t, http.StatusBadRequest, f.do(t, f.user, "GET", "/api/v1/gateway/keys?colour=blue", nil, true).status)
}

// An administrator's key calls models but not the administrators' routes.
func TestAKeyNeverAdministers(t *testing.T) {
	f := newFixture(t)
	k := f.createKey(t, f.admin, "laptop", 0)
	key := asKey(k.Key)
	status, _ := f.models(t, key)
	assert.Equal(t, http.StatusOK, status)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/gateway/grants"},
		{http.MethodGet, "/api/v1/gateway/upstreams"},
		{http.MethodPut, "/api/v1/gateway/grants/" + f.nobody.identity},
	} {
		r := f.do(t, key, tc.method, tc.path, GrantInput{Aliases: []string{"*"}}, false)
		assert.Equal(t, http.StatusForbidden, r.status, tc.path)
	}
	_, err := f.gw.getGrant(f.nobody.identity)
	assert.ErrorIs(t, err, errGrantNotFound)
}

// apiKeys is an identity store that resolves platform API keys too, as
// *admin.Store does.
type apiKeys struct {
	*identities
	keys map[string]admin.APIKey
}

func (a apiKeys) LookupAPIKey(secret string) (admin.APIKey, bool) {
	k, ok := a.keys[secret]
	return k, ok
}

// A platform API key calls models as its identity and manages no gateway
// keys, whatever its holder's roles; a viewer that holds a grant makes one
// of its own, which calls the models of the grant and no more.
func TestPlatformKeysAndViewersAtTheKeyRoutes(t *testing.T) {
	keys := map[string]admin.APIKey{}
	f := newFixture(t, func(o *Options) { o.IdentityStore = apiKeys{o.IdentityStore.(*identities), keys} })
	add := func(secret string, id identity, readOnly bool) identity {
		claims, err := user.DecodeUserClaims(id.token)
		require.NoError(t, err)
		keys[secret] = admin.APIKey{ID: "id-" + secret, AccountID: id.account, PublicKey: claims.Subject, ReadOnly: readOnly}
		return asKey(secret)
	}
	const pasted = "bbk_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	own := f.createKey(t, f.user, "own", 0)
	// An administrator calls every alias by its role, which its key does not
	// carry: the key needs a grant of the identity.
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.admin.identity, Aliases: []string{"rerank"}}))
	for name, k := range map[string]identity{
		"a user's":                 add("bbk_user", f.user, false),
		"a user's read-only":       add("bbk_reader", f.user, true),
		"an administrator's":       add("bbk_admin", f.admin, false),
		"the same, named in a try": add(pasted, f.admin, false),
	} {
		status, names := f.models(t, k)
		assert.Equal(t, http.StatusOK, status, name)
		assert.NotEmpty(t, names, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, k, "GET", "/api/v1/gateway/keys", nil, false).status, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, k, "POST", "/api/v1/gateway/keys", KeyInput{Name: "x"}, false).status, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, k, "DELETE", "/api/v1/gateway/keys/"+own.ID, nil, false).status, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, k, "DELETE", "/api/v1/gateway/keys/"+pasted, nil, false).status, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, k, "GET", "/api/v1/gateway/grants", nil, false).status, name)
	}
	assert.NotContains(t, f.logs.all(), strings.TrimPrefix(pasted, "bbk_"), "a refused revoke logs no secret either")
	assert.Len(t, f.listKeys(t, f.user), 1)

	viewer := mint(t, f.ids, f.home, "viewer@example.com", false, user.RoleViewer)
	assert.Equal(t, http.StatusForbidden, f.do(t, viewer, "POST", "/api/v1/gateway/keys", KeyInput{Name: "x"}, true).status, "no grant, no key")
	require.NoError(t, f.gw.putGrant(Grant{Identity: viewer.identity, Aliases: []string{"embed"}}))
	k := f.createKey(t, viewer, "mine", 0)
	status, names := f.models(t, asKey(k.Key))
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"embed"}, names)
	assert.Equal(t, http.StatusNotFound, f.do(t, asKey(k.Key), "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"d"}}, false).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, asKey(k.Key), "POST", "/api/v1/gateway/keys", KeyInput{Name: "x"}, false).status)
}

// With TrustAllAccounts an API key's account is trusted on its first
// request, as a token's issuer is.
func TestTrustAllAccountsTakesAnAPIKey(t *testing.T) {
	keys := map[string]admin.APIKey{}
	f := newFixture(t, func(o *Options) {
		o.TrustAllAccounts = true
		o.IdentityStore = apiKeys{o.IdentityStore.(*identities), keys}
	})
	acct := newAccount(t)
	id := mint(t, f.ids, acct, "late@example.com", false, user.RoleUser)
	claims, err := user.DecodeUserClaims(id.token)
	require.NoError(t, err)
	keys["bbk_late"] = admin.APIKey{ID: "k", AccountID: acct.id, PublicKey: claims.Subject}
	status, _ := f.models(t, asKey("bbk_late"))
	assert.Equal(t, http.StatusUnauthorized, status, "an account not on record")
	f.ids.accounts[acct.id] = true
	require.NoError(t, f.gw.putGrant(Grant{Identity: id.identity, Aliases: []string{"embed"}}))
	status, names := f.models(t, asKey("bbk_late"))
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"embed"}, names)
}

// The bearer's scheme is matched whatever its case, for a gateway key and
// for a token.
func TestTheBearerSchemeInAnyCase(t *testing.T) {
	f := newFixture(t)
	k := f.createKey(t, f.user, "k", 0)
	for _, credential := range []string{k.Key, f.user.token} {
		for _, scheme := range []string{"Bearer ", "bearer ", "BEARER "} {
			req, err := http.NewRequest(http.MethodGet, f.http.URL+"/v1/models", nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", scheme+credential)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode, scheme)
		}
	}
}
