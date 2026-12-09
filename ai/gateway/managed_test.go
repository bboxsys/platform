package gateway

import (
	"net/http"
	"strings"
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

func TestPutManagedGrantUnchangedKeepsUpdatedAt(t *testing.T) {
	f := newFixture(t)
	managedBy := "BrianAgent brian/reader"
	id := f.nobody.identity
	budget := &Budget{DailyUSD: "2.50"}
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: id, Aliases: []string{"rerank", "embed"}, Budget: budget, ManagedBy: managedBy}))
	first, err := f.gw.getGrant(id)
	require.NoError(t, err)

	// The stored grant is aged, so a rewrite would show in UpdatedAt.
	first.UpdatedAt = "2026-01-02T03:04:05Z"
	require.NoError(t, f.gw.putGrant(first))
	lines := strings.Count(f.logs.all(), "managed grant set")

	// The same grant, written in another order and form, writes nothing.
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: id, Aliases: []string{" embed", "rerank", "rerank"}, Budget: &Budget{DailyUSD: "2.5"}, ManagedBy: managedBy}))
	g, err := f.gw.getGrant(id)
	require.NoError(t, err)
	assert.Equal(t, "2026-01-02T03:04:05Z", g.UpdatedAt)
	assert.Equal(t, lines, strings.Count(f.logs.all(), "managed grant set"), "no line for an unchanged grant")

	// Each difference writes, once.
	for _, change := range []Grant{
		{Identity: id, Aliases: []string{"embed"}, Budget: budget, ManagedBy: managedBy},
		{Identity: id, Aliases: []string{"embed"}, ManagedBy: managedBy},
		{Identity: id, Aliases: []string{"embed"}, Budget: &Budget{MonthlyUSD: "3"}, ManagedBy: managedBy},
		{Identity: id, Aliases: []string{"embed"}, Budget: &Budget{MonthlyUSD: "3"}, ManagedBy: "BrianAgent brian/other"},
	} {
		require.NoError(t, f.gw.putGrant(Grant{Identity: id, Aliases: g.Aliases, Budget: g.Budget, ManagedBy: g.ManagedBy, UpdatedAt: "2026-01-02T03:04:05Z"}))
		require.NoError(t, f.gw.PutManagedGrant(change))
		g, err = f.gw.getGrant(id)
		require.NoError(t, err)
		assert.NotEqual(t, "2026-01-02T03:04:05Z", g.UpdatedAt, "a change is written")
		assert.Equal(t, change.ManagedBy, g.ManagedBy)
		lines++
		assert.Equal(t, lines, strings.Count(f.logs.all(), "managed grant set"), "one line per change")
	}
}
