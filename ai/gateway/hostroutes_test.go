package gateway

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A host's route is behind what the model routes are behind: the
// gateway's sign-in and a grant, and the handler hears who calls.
func TestAHostsRouteTakesACallerWithAGrantAlone(t *testing.T) {
	keys := map[string]admin.APIKey{}
	f := newFixture(t, func(o *Options) { o.IdentityStore = apiKeys{o.IdentityStore.(*identities), keys} })
	f.gw.HandleCaller(http.MethodGet, "/export/v1/state", func(w http.ResponseWriter, _ *http.Request, _ Caller) {
		w.WriteHeader(http.StatusAccepted)
	})
	var got []Caller
	var bodies []string
	f.gw.HandleCaller(http.MethodPost, "/export/v1/things", func(w http.ResponseWriter, r *http.Request, c Caller) {
		raw, _ := io.ReadAll(r.Body)
		got, bodies = append(got, c), append(bodies, string(raw))
		w.WriteHeader(http.StatusAccepted)
	})
	const path = "/export/v1/things"
	key := f.createKey(t, f.user, "exporter", 0)
	for _, c := range []struct {
		name   string
		id     identity
		header bool
		status int
		who    string
		kind   string
		key    bool
	}{
		{"a gateway key", asKey(key.Key), false, http.StatusAccepted, f.user.identity, CallerUser, true},
		{"a user's token", f.user, true, http.StatusAccepted, f.user.identity, CallerUser, false},
		{"a token without the account header", f.user, false, http.StatusAccepted, f.user.identity, CallerUser, false},
		{"an agent's token, granted by the configuration", f.agent, true, http.StatusAccepted, f.agent.identity, CallerMachine, false},
		{"an administrator", f.admin, true, http.StatusAccepted, f.admin.identity, CallerUser, false},
		{"a user without a grant", f.nobody, true, http.StatusForbidden, "", "", false},
		{"a user of an account the gateway does not trust", f.stranger, true, http.StatusUnauthorized, "", "", false},
		{"a key that is none", asKey(KeyPrefix + "nothing"), false, http.StatusUnauthorized, "", "", false},
		{"nobody", identity{}, false, http.StatusUnauthorized, "", "", false},
	} {
		got, bodies = nil, nil
		r := f.do(t, c.id, http.MethodPost, path, map[string]any{"a": 1}, c.header)
		assert.Equal(t, c.status, r.status, c.name)
		if c.who == "" {
			assert.Empty(t, got, c.name)
			continue
		}
		require.Len(t, got, 1, c.name)
		assert.Equal(t, c.who, got[0].Identity, c.name)
		assert.Equal(t, c.kind, got[0].Kind, c.name)
		assert.Equal(t, c.key, got[0].KeyID != "", c.name)
		assert.Equal(t, f.home.id, got[0].Account, c.name)
		assert.JSONEq(t, `{"a":1}`, bodies[0], c.name)
	}
	// A viewer and a read-only API key read and do not write, whatever
	// their grant; a gateway key of a viewer's is no way around it.
	viewer := mint(t, f.ids, f.home, "viewer@example.com", false, user.RoleViewer)
	require.NoError(t, f.gw.putGrant(Grant{Identity: viewer.identity, Aliases: []string{"embed"}}))
	viewerKey := f.createKey(t, viewer, "mine", 0)
	keys["bbk_reader"] = admin.APIKey{ID: "k1", AccountID: f.home.id, PublicKey: f.user.key, ReadOnly: true}
	keys["bbk_writer"] = admin.APIKey{ID: "k2", AccountID: f.home.id, PublicKey: f.user.key}
	for name, c := range map[string]struct {
		id    identity
		write int
	}{
		"a viewer":                {viewer, http.StatusForbidden},
		"a viewer's gateway key":  {asKey(viewerKey.Key), http.StatusForbidden},
		"a read-only API key":     {identity{account: f.home.id, token: "bbk_reader"}, http.StatusForbidden},
		"an API key that writes":  {identity{account: f.home.id, token: "bbk_writer"}, http.StatusAccepted},
		"a gateway key of a user": {asKey(key.Key), http.StatusAccepted},
	} {
		assert.Equal(t, c.write, f.do(t, c.id, http.MethodPost, path, map[string]any{}, c.id.account != "").status, name)
		assert.Equal(t, http.StatusAccepted, f.do(t, c.id, http.MethodGet, "/export/v1/state", nil, c.id.account != "").status, name)
	}
	assert.Equal(t, http.StatusMethodNotAllowed, f.do(t, f.user, http.MethodGet, path, nil, true).status)
	assert.NotContains(t, string(f.gw.contract.Document()), path, "the host documents its route")
	assert.Empty(t, f.usage.records, "no usage of the gateway's own")
}

// faultyIdentities is an identity store that cannot be read while err is
// set, and whose accounts or API keys cannot while theirs is.
type faultyIdentities struct {
	apiKeys
	err, accountErr, keyErr error
}

func (f *faultyIdentities) GetAccountByID(id string) (user.Account, error) {
	if f.accountErr != nil {
		return user.Account{}, f.accountErr
	}
	return f.apiKeys.GetAccountByID(id)
}

func (f *faultyIdentities) ReadAPIKey(secret string) (admin.APIKey, bool, error) {
	if f.keyErr != nil {
		return admin.APIKey{}, false, f.keyErr
	}
	k, ok := f.LookupAPIKey(secret)
	return k, ok, nil
}

func (f *faultyIdentities) LookupAPIKey(secret string) (admin.APIKey, bool) {
	if f.keyErr != nil {
		return admin.APIKey{}, false
	}
	return f.apiKeys.LookupAPIKey(secret)
}

func (f *faultyIdentities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.apiKeys.GetUserByPublicKey(accountID, publicKey)
}

// A caller the gateway could not judge, because a store did not answer, is
// told to come again and is not refused; a caller it refuses stays refused.
func TestACallerWhoseGrantOrIdentityCannotBeReadIsAskedToTryAgain(t *testing.T) {
	keys := map[string]admin.APIKey{}
	ids := &faultyIdentities{}
	f := newFixture(t, func(o *Options) {
		ids.apiKeys = apiKeys{o.IdentityStore.(*identities), keys}
		o.IdentityStore = ids
	})
	calls := 0
	f.gw.HandleCaller(http.MethodPost, "/export", func(http.ResponseWriter, *http.Request, Caller) { calls++ })
	keys["bbk_writer"] = admin.APIKey{ID: "k1", AccountID: f.home.id, PublicKey: f.user.key}
	key := f.createKey(t, f.user, "exporter", 0)
	post := func(id identity) *http.Response {
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/export", strings.NewReader("{}"))
		require.NoError(t, err)
		if id.token != "" {
			req.Header.Set("Authorization", "Bearer "+id.token)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp
	}
	callers := map[string]identity{"a token": f.user, "a gateway key": asKey(key.Key), "an API key": asKey("bbk_writer")}
	each := func(what string, status int) {
		t.Helper()
		calls = 0
		for name, id := range callers {
			resp := post(id)
			assert.Equal(t, status, resp.StatusCode, "%s: %s", what, name)
			if status == http.StatusServiceUnavailable {
				assert.NotEmpty(t, resp.Header.Get("Retry-After"), "%s: %s", what, name)
			}
		}
		if status == http.StatusOK {
			assert.Equal(t, len(callers), calls, what)
		} else {
			assert.Zero(t, calls, what)
		}
	}
	each("all is well", http.StatusOK)

	ids.err = errors.New("the store did not answer")
	each("the identities cannot be read", http.StatusServiceUnavailable)
	for name, id := range map[string]identity{"nobody": {}, "no token": {token: "x.y.z"}, "a key that is none": asKey(KeyPrefix + "nothing")} {
		assert.Equal(t, http.StatusUnauthorized, post(id).StatusCode, name)
	}
	ids.err = badger.ErrKeyNotFound
	each("an identity that is not on record", http.StatusUnauthorized)
	ids.err = nil

	// A grant whose record cannot be read.
	require.NoError(t, f.gw.st.Update(func(tx *store.Tx) error { return tx.Put(grantPrefix+f.user.identity, []byte("not json")) }))
	each("the grant cannot be read", http.StatusServiceUnavailable)
	require.NoError(t, f.gw.st.DeleteOneByKey(grantPrefix+f.user.identity))
	each("no grant", http.StatusForbidden)
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"embed"}}))
	each("the grant is back", http.StatusOK)

	// A gateway key whose record cannot be read.
	require.NoError(t, f.gw.st.Update(func(tx *store.Tx) error { return tx.Put(keyPrefix+keyHash(key.Key), []byte("not json")) }))
	assert.Equal(t, http.StatusServiceUnavailable, post(asKey(key.Key)).StatusCode)
}

// An API key or an account whose record cannot be read says nothing about
// the caller either. What a caller makes up is refused all the same.
func TestACallerWhoseKeyOrAccountCannotBeReadIsAskedToTryAgain(t *testing.T) {
	keys := map[string]admin.APIKey{}
	ids := &faultyIdentities{}
	f := newFixture(t, func(o *Options) {
		ids.apiKeys = apiKeys{o.IdentityStore.(*identities), keys}
		o.IdentityStore, o.TrustAllAccounts = ids, true
	})
	calls := 0
	f.gw.HandleCaller(http.MethodPost, "/export", func(http.ResponseWriter, *http.Request, Caller) { calls++ })
	keys["bbk_writer"] = admin.APIKey{ID: "k1", AccountID: f.home.id, PublicKey: f.user.key}
	post := func(id identity) int { return f.do(t, id, http.MethodPost, "/export", map[string]any{}, false).status }

	assert.Equal(t, http.StatusOK, post(asKey("bbk_writer")))
	assert.Equal(t, http.StatusUnauthorized, post(asKey("bbk_other")))
	ids.keyErr = errors.New("the store did not answer")
	assert.Equal(t, http.StatusServiceUnavailable, post(asKey("bbk_writer")))
	assert.Equal(t, http.StatusOK, post(f.user), "a token reads no key")
	ids.keyErr = nil

	// An account the gateway comes to trust at its first request.
	assert.Equal(t, http.StatusUnauthorized, post(f.stranger), "an account not on record")
	f.ids.accounts[f.stranger.account] = true
	ids.accountErr = errors.New("the store did not answer")
	assert.Equal(t, http.StatusServiceUnavailable, post(f.stranger))
	assert.Equal(t, http.StatusOK, post(f.user), "an account trusted already is not asked for")
	assert.Equal(t, http.StatusUnauthorized, post(identity{}))
	assert.Equal(t, http.StatusUnauthorized, post(identity{token: "x.y.z"}))
	assert.Equal(t, http.StatusUnauthorized, post(asKey(KeyPrefix+"nothing")))
	assert.Equal(t, 3, calls)
	ids.accountErr = nil
	assert.Equal(t, http.StatusOK, post(f.stranger))
}

// A host cannot take a path of the gateway's, by any method, nor register
// one twice or once the gateway runs.
func TestAHostsRouteTakesNoPathOfTheGateways(t *testing.T) {
	f := newFixture(t)
	h := func(http.ResponseWriter, *http.Request, Caller) {}
	for _, c := range [][2]string{
		{"POST", "/v1/messages"}, {"GET", "/v1/messages"}, {"PUT", "/api/v1/models"}, {"POST", "/api/v1/openapi.json"},
		{"GET", "/api/v1/gateway/grants/{identity}"}, {"POST", "/api/v1/gateway/keys"},
	} {
		assert.Panics(t, func() { f.gw.HandleCaller(c[0], c[1], h) }, strings.Join(c[:], " "))
	}
	assert.NotPanics(t, func() { f.gw.HandleCaller("POST", "/export", h) })
	assert.NotPanics(t, func() { f.gw.HandleCaller("GET", "/export", h) }, "another method of the host's own path")
	assert.Panics(t, func() { f.gw.HandleCaller("GET", "/export", h) }, "twice")
	assert.Panics(t, func() { f.gw.HandleCaller("get", "/export", h) }, "twice, spelled another way")
	assert.Panics(t, func() { f.gw.HandleCaller("GET", "export", h) })
	assert.Panics(t, func() { f.gw.HandleCaller("GET", "/export/{id", h) }, "no route: the router would pass over it")
	assert.Panics(t, func() { f.gw.HandleCaller("GET", "/other", nil) })
	f.gw.mu.Lock()
	f.gw.ready = true
	f.gw.mu.Unlock()
	assert.Panics(t, func() { f.gw.HandleCaller("GET", "/late", h) })
	f.gw.mu.Lock()
	f.gw.ready = false
	f.gw.mu.Unlock()
}

// The month counters are seeded from the money spent: a notional record in
// the store adds nothing.
func TestTheMonthCountersSkipANotionalRecord(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	for i, notional := range []bool{false, true} {
		rec := usage.Record{ID: ulid.Make().String(), Instance: UsageInstance, At: now, RunRecord: ai.RunRecord{
			Provider: "openrouter", Started: now, Notional: notional, Usage: ai.Usage{CostMicros: int64(100 + i)}}}
		require.NoError(t, f.gw.st.PutOne(usage.RecordPrefix+rec.ID, rec))
	}
	require.NoError(t, f.gw.st.Update(func(tx *store.Tx) error { return tx.Delete(upstreamSpendSeeded) }))
	require.NoError(t, f.gw.seedUpstreamSpend(now))
	micros, err := f.gw.counter(upstreamMonthKey("openrouter", now))
	require.NoError(t, err)
	assert.Equal(t, int64(100), micros)
}
