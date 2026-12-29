package gateway

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/installation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// grantHolders is an identity store that knows capabilities, by public key.
type grantHolders struct {
	*identities
	held map[string]string
}

func (c *grantHolders) HasCapability(accountID, publicKey, capability string) (bool, error) {
	u, err := c.GetUserByPublicKey(accountID, publicKey)
	if err != nil {
		return false, err
	}
	return u.PublicKey == publicKey && c.held[publicKey] == capability, nil
}

// newManagedGrantsFixture is a gateway with a service that holds agents.manage
// and one that holds another capability.
func newManagedGrantsFixture(t *testing.T) (f *fixture, holder, other identity) {
	t.Helper()
	ids := &grantHolders{held: map[string]string{}}
	f = newFixture(t, func(o *Options) {
		ids.identities = o.IdentityStore.(*identities)
		o.IdentityStore = ids
	})
	holder = mint(t, f.ids, f.home, "holder@example.com", true)
	other = mint(t, f.ids, f.home, "other@example.com", true)
	ids.held[holder.key], ids.held[other.key] = admin.CapabilityAgentsManage, admin.CapabilityGatewayRead
	return f, holder, other
}

func TestOnlyAHolderOfAgentsManageWritesManagedGrants(t *testing.T) {
	f, holder, other := newManagedGrantsFixture(t)
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: "UTHERE", Aliases: []string{"embed"}, ManagedBy: "test"}))
	in := ManagedGrantInput{Aliases: []string{"*"}, ManagedBy: "stranger"}
	for name, c := range map[string]identity{
		"an administrator": f.admin, "a user": f.user, "an agent": f.agent, "a user without a grant": f.nobody,
		"another account's administrator": f.tenant, "an account nobody trusts": f.stranger,
		"a service that holds another capability": other, "no bearer": {account: f.home.id},
	} {
		for _, target := range []string{"UTHERE", "UNEW", c.identity} {
			if target == "" {
				continue
			}
			for _, method := range []string{"PUT", "DELETE"} {
				r := f.do(t, c, method, "/api/v1/gateway/managed-grants/"+target, in, true)
				assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, r.status, "%s: %s", name, method)
			}
		}
	}
	g, err := f.gw.getGrant("UTHERE")
	require.NoError(t, err)
	assert.Equal(t, "test", g.ManagedBy)
	_, err = f.gw.getGrant("UNEW")
	assert.ErrorIs(t, err, errGrantNotFound)

	// A gateway key of the holder is no sign-in of it.
	key := f.do(t, holder, "POST", "/api/v1/gateway/keys", map[string]any{"name": "program"}, true)
	var made struct{ Key string }
	if key.status == http.StatusCreated {
		key.decode(t, &made)
		r := f.do(t, identity{account: holder.account, token: made.Key}, "PUT", "/api/v1/gateway/managed-grants/UNEW", in, true)
		assert.Equal(t, http.StatusForbidden, r.status)
	}

	// The capability opens the managed grants and no administrator's route.
	assert.Equal(t, http.StatusOK, f.do(t, holder, "PUT", "/api/v1/gateway/managed-grants/UNEW", ManagedGrantInput{Aliases: []string{"embed"}, ManagedBy: "test"}, true).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, holder, "PUT", "/api/v1/gateway/grants/UNEW", GrantInput{Aliases: []string{"*"}}, true).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, holder, "GET", "/api/v1/gateway/grants", nil, true).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, holder, "GET", "/api/v1/gateway/upstreams", nil, true).status)
}

func TestAManagedGrantIsWrittenAlikeInTheProcessAndOverTheNetwork(t *testing.T) {
	type managedGrants interface {
		PutManagedGrant(Grant) error
		DeleteManagedGrant(identity string) error
	}
	test := func(t *testing.T, f *fixture, grants managedGrants) {
		const by = "test reader"
		id := f.nobody.identity // a store id, with a colon and an @
		require.NoError(t, grants.PutManagedGrant(Grant{Identity: id, Aliases: []string{" rerank", "embed", "embed"}, Budget: &Budget{DailyUSD: "2.50"}, ManagedBy: by}))
		g, err := f.gw.getGrant(id)
		require.NoError(t, err)
		assert.Equal(t, []string{"embed", "rerank"}, g.Aliases)
		assert.Equal(t, by, g.ManagedBy)
		require.NotNil(t, g.Budget)

		// The same grant again writes nothing.
		g.UpdatedAt = "2026-01-02T03:04:05Z"
		require.NoError(t, f.gw.putGrant(g))
		require.NoError(t, grants.PutManagedGrant(Grant{Identity: id, Aliases: []string{"rerank", "embed"}, Budget: &Budget{DailyUSD: "2.5"}, ManagedBy: by}))
		same, err := f.gw.getGrant(id)
		require.NoError(t, err)
		assert.Equal(t, "2026-01-02T03:04:05Z", same.UpdatedAt)

		// A budget taken away is no budget, and not the one before.
		require.NoError(t, grants.PutManagedGrant(Grant{Identity: id, Aliases: []string{"*"}, ManagedBy: by}))
		g, err = f.gw.getGrant(id)
		require.NoError(t, err)
		assert.Nil(t, g.Budget)
		assert.Equal(t, []string{"*"}, g.Aliases)

		for name, bad := range map[string]Grant{
			"an alias that is none":         {Identity: id, Aliases: []string{"nope"}, ManagedBy: by},
			"no managed_by":                 {Identity: id, Aliases: []string{"embed"}, ManagedBy: " "},
			"an identity with a slash":      {Identity: "a/b", Aliases: []string{"embed"}, ManagedBy: by},
			"no identity":                   {Aliases: []string{"embed"}, ManagedBy: by},
			"a budget that is no amount":    {Identity: id, Aliases: []string{"embed"}, Budget: &Budget{DailyUSD: "much"}, ManagedBy: by},
			"a budget that is less than no": {Identity: id, Aliases: []string{"embed"}, Budget: &Budget{MonthlyUSD: "-1"}, ManagedBy: by},
		} {
			err := grants.PutManagedGrant(bad)
			require.Error(t, err, name)
			assert.NotErrorIs(t, err, installation.ErrUnavailable, "%s: a refusal is an answer", name)
			assert.NotErrorIs(t, err, ErrNotManaged, name)
		}
		g, err = f.gw.getGrant(id)
		require.NoError(t, err)
		assert.Equal(t, []string{"*"}, g.Aliases, "nothing refused was stored")

		// An administrator's grant is neither replaced nor removed.
		assert.ErrorIs(t, grants.PutManagedGrant(Grant{Identity: f.user.identity, Aliases: []string{"*"}, ManagedBy: by}), ErrNotManaged)
		assert.ErrorIs(t, grants.DeleteManagedGrant(f.user.identity), ErrNotManaged)
		g, err = f.gw.getGrant(f.user.identity)
		require.NoError(t, err)
		assert.Empty(t, g.ManagedBy)

		require.NoError(t, grants.DeleteManagedGrant(id))
		require.NoError(t, grants.DeleteManagedGrant(id), "one that is gone is no error")
		_, err = f.gw.getGrant(id)
		assert.ErrorIs(t, err, errGrantNotFound)
	}
	t.Run("in the process", func(t *testing.T) { f := newFixture(t); test(t, f, f.gw) })
	t.Run("over the network", func(t *testing.T) {
		f, holder, _ := newManagedGrantsFixture(t)
		web := httptest.NewTLSServer(f.gw.Srv.Handler)
		defer web.Close()
		test(t, f, NewRemoteGrants(RemoteOptions{BaseURL: web.URL, Client: web.Client(), Account: holder.account, Token: func() (string, error) { return holder.token, nil }}))
	})
}

func TestTheAnswerOfAManagedGrantIsTheGrant(t *testing.T) {
	f, holder, _ := newManagedGrantsFixture(t)
	r := f.do(t, holder, "PUT", "/api/v1/gateway/managed-grants/UAGENT", map[string]any{"aliases": []string{}, "budget": nil, "managed_by": "test"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var g GrantInfo
	r.decode(t, &g)
	assert.Equal(t, "UAGENT", g.Identity)
	assert.Contains(t, r.body, `"aliases":[]`)
	for _, deleted := range []bool{true, false} {
		r = f.do(t, holder, "DELETE", "/api/v1/gateway/managed-grants/UAGENT", nil, true)
		require.Equal(t, http.StatusOK, r.status, r.body)
		var gone GrantDeleted
		r.decode(t, &gone)
		assert.Equal(t, GrantDeleted{Identity: "UAGENT", Deleted: deleted}, gone)
	}
	// managed_by is the caller's own word: the log says who it was.
	for _, message := range []string{"gateway: managed grant set", "gateway: managed grant deleted"} {
		require.Eventually(t, func() bool {
			return slices.ContainsFunc(strings.Split(f.logs.all(), "\n"), func(line string) bool {
				return strings.Contains(line, message) && strings.Contains(line, `"by":"`+holder.key+`"`)
			})
		}, 5*time.Second, 5*time.Millisecond, message)
	}
}
