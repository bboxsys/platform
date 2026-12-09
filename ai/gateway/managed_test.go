package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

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
	// Log lines are published in order, after the write.
	lines := func() int { return strings.Count(f.logs.all(), "managed grant set") }
	waitLines := func(n int) {
		t.Helper()
		require.Eventually(t, func() bool { return lines() >= n }, 2*time.Second, 5*time.Millisecond)
		assert.Equal(t, n, lines(), "one line per change")
	}
	budget := &Budget{DailyUSD: "2.50"}
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: id, Aliases: []string{"rerank", "embed"}, Budget: budget, ManagedBy: managedBy}))
	waitLines(1)
	first, err := f.gw.getGrant(id)
	require.NoError(t, err)

	// The stored grant is aged, so a rewrite would show in UpdatedAt.
	first.UpdatedAt = "2026-01-02T03:04:05Z"
	require.NoError(t, f.gw.putGrant(first))

	// The same grant, written in another order and form, writes nothing.
	require.NoError(t, f.gw.PutManagedGrant(Grant{Identity: id, Aliases: []string{" embed", "rerank", "rerank"}, Budget: &Budget{DailyUSD: "2.5"}, ManagedBy: managedBy}))
	g, err := f.gw.getGrant(id)
	require.NoError(t, err)
	assert.Equal(t, "2026-01-02T03:04:05Z", g.UpdatedAt)

	// Each difference writes and logs, once; the first change's line is
	// the second line, so the unchanged write logged none.
	n := 1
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
		n++
		waitLines(n)
	}
}
