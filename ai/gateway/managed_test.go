package gateway

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagedGrants(t *testing.T) {
	f := newFixture(t)
	managedBy := "BrianAgent brian/reader"

	// A managed grant lets its identity call its aliases.
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: f.nobody.identity, Aliases: []string{"rerank", "rerank"}, ManagedBy: managedBy}))
	assert.Equal(t, http.StatusOK, f.do(t, f.nobody, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}, true).status)

	// The list shows it as managed.
	var grants []GrantInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).decode(t, &grants)
	var found bool
	for _, g := range grants {
		if g.Identity == f.nobody.identity {
			found = true
			assert.Equal(t, managedBy, g.ManagedBy)
			assert.Equal(t, []string{"rerank"}, g.Aliases)
		}
	}
	assert.True(t, found)

	// The routes refuse to change or remove it.
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.nobody.identity, GrantInput{Aliases: []string{"embed"}}, true)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Contains(t, r.body, "managed by "+managedBy)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "DELETE", "/api/v1/gateway/grants/"+f.nobody.identity, nil, true).status)

	// A host replaces and removes it.
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: f.nobody.identity, Aliases: []string{"embed"}, ManagedBy: managedBy}))
	g, err := f.gw.getGrant(f.nobody.identity)
	require.NoError(t, err)
	assert.Equal(t, []string{"embed"}, g.Aliases)
	require.NoError(t, f.gw.DeleteManagedGrant(f.nobody.identity))
	require.NoError(t, f.gw.DeleteManagedGrant(f.nobody.identity), "deleting one that is gone is not an error")
	assert.Equal(t, http.StatusForbidden, f.do(t, f.nobody, "GET", "/v1/models", nil, true).status)

	// An administrator's grant is never overwritten or removed by a host.
	assert.ErrorIs(t, f.gw.PutManagedGrant(Grant{Identity: f.user.identity, Aliases: []string{"embed"}, ManagedBy: managedBy}), ErrNotManaged)
	assert.ErrorIs(t, f.gw.DeleteManagedGrant(f.user.identity), ErrNotManaged)
	_, err = f.gw.getGrant(f.user.identity)
	assert.NoError(t, err)

	// Bad input.
	assert.Error(t, f.gw.PutManagedGrant(Grant{Identity: f.nobody.identity, Aliases: []string{"nope"}, ManagedBy: managedBy}))
	assert.Error(t, f.gw.PutManagedGrant(Grant{Identity: f.nobody.identity, Aliases: []string{"embed"}}))
	assert.Error(t, f.gw.PutManagedGrant(Grant{Identity: "a/b", Aliases: []string{"embed"}, ManagedBy: managedBy}))
}
