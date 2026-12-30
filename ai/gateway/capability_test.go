package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holderIdentities is the identity store of a gateway whose services hold
// capabilities, by public key. away makes every lookup of its kind fail as
// one that could not be made.
type holderIdentities struct {
	*identities
	held                              map[string][]string
	keys                              map[string]admin.APIKey
	usersAway, accountsAway, heldAway bool
	keysAway                          bool
	told                              atomic.Int64
}

var errAway = fmt.Errorf("asking the admin server: %w", admin.ErrIdentitiesUnavailable)

func (c *holderIdentities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if c.usersAway {
		return nil, errAway
	}
	return c.identities.GetUserByPublicKey(accountID, publicKey)
}

func (c *holderIdentities) GetAccountByID(id string) (user.Account, error) {
	if c.accountsAway {
		return user.Account{}, errAway
	}
	return c.identities.GetAccountByID(id)
}

func (c *holderIdentities) HasCapability(accountID, publicKey, capability string) (bool, error) {
	if c.heldAway {
		return false, errAway
	}
	u, err := c.identities.GetUserByPublicKey(accountID, publicKey)
	if err != nil || u.PublicKey != publicKey {
		return false, err
	}
	for _, h := range c.held[publicKey] {
		if h == capability {
			return true, nil
		}
	}
	return false, nil
}

func (c *holderIdentities) ResolveAPIKey(secret string) (admin.APIKey, bool, error) {
	if c.keysAway {
		return admin.APIKey{}, false, errAway
	}
	k, ok := c.keys[secret]
	return k, ok, nil
}

// ResolveRequestAPIKey counts the keys that came with a request.
func (c *holderIdentities) ResolveRequestAPIKey(r *http.Request, secret string) (admin.APIKey, bool, error) {
	if r.RemoteAddr != "" {
		c.told.Add(1)
	}
	return c.ResolveAPIKey(secret)
}

func newHoldersFixture(t *testing.T, mutate ...func(*Options)) (*fixture, *holderIdentities) {
	t.Helper()
	c := &holderIdentities{held: map[string][]string{}, keys: map[string]admin.APIKey{}}
	f := newFixture(t, append([]func(*Options){func(o *Options) {
		c.identities = o.IdentityStore.(*identities)
		o.IdentityStore = c
	}}, mutate...)...)
	return f, c
}

// TestTheGatewaysCapabilities is the table of who the routes that name a
// capability let in. The lists and the spend stay open to the gateway's own
// administrators; the managed grants are the capability's alone.
func TestTheGatewaysCapabilities(t *testing.T) {
	f, ids := newHoldersFixture(t)
	other := account{id: f.tenant.account}
	reader := mint(t, f.ids, f.home, "reader@example.com", true)
	manager := mint(t, f.ids, f.home, "manager@example.com", true)
	plain := mint(t, f.ids, f.home, "plain@example.com", true, user.RoleAdministrator)
	keyIdentity := mint(t, f.ids, f.home, "keys@example.com", true)
	ids.held[reader.key] = []string{admin.CapabilityGatewayRead}
	ids.held[manager.key] = []string{admin.CapabilityAgentsManage}
	ids.held[keyIdentity.key] = []string{admin.CapabilityGatewayKeys, admin.CapabilityIdentitiesResolve}
	// Somebody has spent, and it is not the reader.
	f.gw.budgetCharge(Caller{Identity: f.user.identity}, "openrouter", 1000)

	// A gateway key and an API key of the holder are not the holder.
	require.NoError(t, f.gw.putGrant(Grant{Identity: reader.identity, Aliases: []string{"embed"}}))
	require.NoError(t, f.gw.putGrant(Grant{Identity: manager.identity, Aliases: []string{"embed"}}))
	readerKey := asKey(f.createKey(t, reader, "exporter", 0).Key)
	managerKey := asKey(f.createKey(t, manager, "exporter", 0).Key)

	const (
		upstreams = "/api/v1/gateway/upstreams"
		aliases   = "/api/v1/gateway/aliases"
		spend     = "/api/v1/gateway/spend"
		grants    = "/api/v1/gateway/grants"
		managed   = "/api/v1/gateway/managed-grants/UAGENT"
	)
	type answers struct{ lists, wholeSpend, grants, managed bool }
	for _, c := range []struct {
		name   string
		id     identity
		header bool
		want   answers
	}{
		{"an administrator of the gateway's account", f.admin, true, answers{lists: true, wholeSpend: true, grants: true}},
		{"a service that holds gateway.read", reader, true, answers{lists: true, wholeSpend: true}},
		{"the same, without the account header", reader, false, answers{lists: true, wholeSpend: true}},
		{"a service that holds agents.manage", manager, true, answers{managed: true}},
		{"a service that holds the others", keyIdentity, true, answers{}},
		{"a service with the administrator role", plain, true, answers{}},
		{"an agent", f.agent, true, answers{}},
		{"a user", f.user, true, answers{}},
		{"an administrator of another account", f.tenant, true, answers{}},
		{"a gateway key of a holder of gateway.read", readerKey, false, answers{}},
		{"a gateway key of a holder of agents.manage", managerKey, false, answers{}},
	} {
		is := func(open bool) int {
			if open {
				return http.StatusOK
			}
			return http.StatusForbidden
		}
		for _, path := range []string{upstreams, aliases} {
			r := f.do(t, c.id, http.MethodGet, path, nil, c.header)
			assert.Equal(t, is(c.want.lists), r.status, "%s: %s: %s", c.name, path, r.body)
		}
		assert.Equal(t, is(c.want.grants), f.do(t, c.id, http.MethodGet, grants, nil, c.header).status, c.name)
		var rows []SpendInfo
		r := f.do(t, c.id, http.MethodGet, spend, nil, c.header)
		require.Equal(t, http.StatusOK, r.status, c.name)
		r.decode(t, &rows)
		seen := false
		for _, row := range rows {
			seen = seen || row.Identity == f.user.identity
		}
		assert.Equal(t, c.want.wholeSpend || c.id.identity == f.user.identity, seen, "%s sees another's spend", c.name)
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			got := f.do(t, c.id, method, managed, ManagedGrantInput{Aliases: []string{}, ManagedBy: "a host"}, c.header).status
			assert.Equal(t, c.want.managed, got != http.StatusForbidden, "%s: %s: %d", c.name, method, got)
			assert.NotEqual(t, http.StatusUnauthorized, got, c.name)
		}
	}

	// A capability is for one key in one account.
	ids.held[f.tenant.key] = nil
	assert.Equal(t, http.StatusUnauthorized, f.do(t, identity{account: other.id, token: reader.token}, http.MethodGet, aliases, nil, true).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, identity{}, http.MethodGet, aliases, nil, false).status)

	// What cannot be told is no refusal, and lets nobody through.
	ids.heldAway = true
	for _, r := range [][2]string{{http.MethodGet, upstreams}, {http.MethodGet, aliases}, {http.MethodGet, spend}, {http.MethodPut, managed}, {http.MethodDelete, managed}} {
		status, header := f.status(t, reader, r[0], r[1])
		assert.Equal(t, http.StatusServiceUnavailable, status, r[1])
		assert.Equal(t, "5", header.Get("Retry-After"), r[1])
	}
}

// status answers the status and the headers of a request without a body.
func (f *fixture) status(t *testing.T, id identity, method, path string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, f.http.URL+path, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+id.token)
	if id.account != "" {
		req.Header.Set(AccountHeader, id.account)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header
}

// TestAnIdentityStoreThatIsAwayIsNoRefusal: with the store of another
// process silent, a gateway key, an API key and an account that would be
// trusted at its first request are answered 503 and never 401, on the
// gateway's own routes and a host's; and an account that could not be read
// is trusted once it can be.
func TestAnIdentityStoreThatIsAwayIsNoRefusal(t *testing.T) {
	f, ids := newHoldersFixture(t, func(o *Options) { o.TrustAllAccounts, o.TrustedKeys = true, nil })
	f.gw.HandleCaller(http.MethodGet, "/export/v1/state", func(w http.ResponseWriter, _ *http.Request, _ Caller) { w.WriteHeader(http.StatusOK) })
	key := asKey(f.createKey(t, f.user, "exporter", 0).Key)
	ids.keys["bbk_user"] = admin.APIKey{ID: "k1", AccountID: f.home.id, PublicKey: f.user.key}
	apiKey := identity{token: "bbk_user"}
	models, host := "/v1/models", "/export/v1/state"
	check := func(name string, id identity, path string, want int) {
		t.Helper()
		status, header := f.status(t, id, http.MethodGet, path)
		assert.Equal(t, want, status, name+" "+path)
		if want == http.StatusServiceUnavailable {
			assert.Equal(t, "5", header.Get("Retry-After"), name+" "+path)
		}
	}

	ids.usersAway = true
	check("a gateway key", key, models, http.StatusServiceUnavailable)
	check("a gateway key", key, host, http.StatusServiceUnavailable)
	ids.usersAway = false
	check("a gateway key", key, models, http.StatusOK)

	ids.keysAway = true
	check("an API key", apiKey, models, http.StatusServiceUnavailable)
	check("an API key", apiKey, host, http.StatusServiceUnavailable)
	ids.keysAway = false
	check("an API key", apiKey, host, http.StatusOK)
	check("an API key nobody has", identity{token: "bbk_nobody"}, host, http.StatusUnauthorized)

	ids.accountsAway = true
	check("an account's first request", f.tenant, models, http.StatusServiceUnavailable)
	check("an account trusted already", f.user, models, http.StatusOK)
	ids.accountsAway = false
	check("an account's first request", f.tenant, models, http.StatusOK)
	check("an account nobody knows", f.stranger, models, http.StatusUnauthorized)
}

// TestTheGatewayTellsWhichRequestAKeyCameWith: wherever the gateway asks whose
// an API key is, the identity store is told the request.
func TestTheGatewayTellsWhichRequestAKeyCameWith(t *testing.T) {
	f, ids := newHoldersFixture(t, func(o *Options) { o.TrustAllAccounts, o.TrustedKeys = true, nil })
	f.gw.HandleCaller(http.MethodGet, "/export/v1/state", func(w http.ResponseWriter, _ *http.Request, _ Caller) { w.WriteHeader(http.StatusOK) })
	ids.keys["bbk_user"] = admin.APIKey{ID: "k1", AccountID: f.home.id, PublicKey: f.user.key}
	for _, path := range []string{"/v1/models", "/export/v1/state"} {
		ids.told.Store(0)
		status, _ := f.status(t, identity{token: "bbk_user"}, http.MethodGet, path)
		assert.Equal(t, http.StatusOK, status, path)
		// Once for the account to trust, and once for the caller.
		assert.EqualValues(t, 2, ids.told.Load(), path)
	}
}

// awayVault is a vault in another process that does not answer.
type awayVault struct{}

func (awayVault) Key(context.Context, string) (string, error) {
	return "", fmt.Errorf("the key of %q: %w", "openrouter", ErrKeysUnavailable)
}

func (awayVault) Import(context.Context, string, string) error { return ErrKeysUnavailable }

// TestAVaultThatIsAwayIsAskedAgain: a call whose key cannot be read now is a
// 503 with Retry-After; a credential that is not there is one without.
func TestAVaultThatIsAwayIsAskedAgain(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.Keys = awayVault{} })
	body := map[string]any{"model": "embed", "input": []string{"a"}}
	send := func() (int, string) {
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/v1/embeddings", newBody(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+f.user.token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Retry-After")
	}
	status, retry := send()
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "5", retry)
	assert.Zero(t, f.up.calls())

	f.gw.opts.Keys = newVault()
	status, retry = send()
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Empty(t, retry)
}

func newBody(v any) *strings.Reader { return strings.NewReader(mustJSON(v)) }
