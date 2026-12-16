package gateway

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The default override replaces the configured default for every caller
// without a budget of its own, at once, and removing it returns to the
// configuration's.
func TestDefaultBudgetOverride(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	now := time.Now().UTC()
	f.gw.budgetChargeAt(Caller{Identity: f.user.identity}, "", 250_000, now)
	over, _, _ := f.gw.budgetCheckAt(Caller{Identity: f.user.identity}, now)
	require.False(t, over)

	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/default", BudgetInput{DailyUSD: "0.20"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var o BudgetOverride
	r.decode(t, &o)
	assert.Equal(t, OverrideDefault, o.Scope)
	assert.Equal(t, Budget{DailyUSD: "0.2"}, o.Budget)
	assert.Equal(t, f.admin.identity, o.SetBy)
	assert.NotEmpty(t, o.SetAt)

	over, period, _ := f.gw.budgetCheckAt(Caller{Identity: f.user.identity}, now)
	assert.True(t, over, "the override applies to the next call")
	assert.Equal(t, "daily", period)

	var settings BudgetSettings
	r = f.do(t, f.admin, "GET", "/api/v1/gateway/budgets", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r.decode(t, &settings)
	assert.True(t, settings.OverridesEnabled)
	assert.Equal(t, Budget{DailyUSD: "1"}, settings.Configured)
	assert.Equal(t, Budget{DailyUSD: "0.2"}, settings.Effective)
	require.NotNil(t, settings.Default)

	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/budgets/default", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"deleted":true}`, r.body)
	over, _, _ = f.gw.budgetCheckAt(Caller{Identity: f.user.identity}, now)
	assert.False(t, over, "back to the configuration's 1")
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/budgets/default", nil, true)
	assert.JSONEq(t, `{"deleted":false}`, r.body)
}

// An identity's override wins over a managed agent's grant budget, and
// over the default; the spend listing names both the budget in effect
// and the configured one it replaced; an override with no limits exempts.
func TestIdentityBudgetOverride(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	now := time.Now().UTC()
	require.NoError(t, f.gw.PutManagedGrant(Grant{
		Identity: f.agent.identity, Aliases: []string{"embed"}, Budget: &Budget{DailyUSD: "5"}, ManagedBy: "agents.d/triage.yaml",
	}))
	f.gw.budgetChargeAt(Caller{Identity: f.agent.identity}, "", 6_000_000, now)
	over, _, _ := f.gw.budgetCheckAt(Caller{Identity: f.agent.identity}, now)
	require.True(t, over, "6 of the managed 5")

	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/identities/"+f.agent.identity, BudgetInput{DailyUSD: "10"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	over, _, _ = f.gw.budgetCheckAt(Caller{Identity: f.agent.identity}, now)
	assert.False(t, over, "the override's 10 applies at once")

	var all []SpendInfo
	r = f.do(t, f.admin, "GET", "/api/v1/gateway/spend", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r.decode(t, &all)
	var got SpendInfo
	for _, s := range all {
		if s.Identity == f.agent.identity {
			got = s
		}
	}
	assert.Equal(t, BudgetFromOverride, got.BudgetSource)
	assert.Equal(t, Budget{DailyUSD: "10"}, got.Budget)
	assert.Equal(t, BudgetFromGrant, got.ConfiguredSource)
	assert.Equal(t, Budget{DailyUSD: "5"}, got.Configured)
	assert.Equal(t, "agents.d/triage.yaml", got.ManagedBy)
	require.NotNil(t, got.Override)
	assert.Equal(t, f.admin.identity, got.Override.SetBy)

	// The reconcile rewriting the managed grant does not touch the override.
	require.NoError(t, f.gw.PutManagedGrant(Grant{
		Identity: f.agent.identity, Aliases: []string{"embed"}, Budget: &Budget{DailyUSD: "4"}, ManagedBy: "agents.d/triage.yaml",
	}))
	b, src, err := f.gw.budgetOf(f.agent.identity)
	require.NoError(t, err)
	assert.Equal(t, BudgetFromOverride, src)
	assert.Equal(t, Budget{DailyUSD: "10"}, b)

	// No limits exempts the identity, even under a default.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/identities/"+f.user.identity, BudgetInput{}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	f.gw.budgetChargeAt(Caller{Identity: f.user.identity}, "", 2_000_000, now)
	over, _, _ = f.gw.budgetCheckAt(Caller{Identity: f.user.identity}, now)
	assert.False(t, over)

	// An identity with an override and no spend is listed.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/identities/"+f.nobody.identity, BudgetInput{MonthlyUSD: "3"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	ids, err := f.gw.spendIdentities(now)
	require.NoError(t, err)
	assert.Contains(t, ids, f.nobody.identity)

	// Removing returns to the managed grant's budget.
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/budgets/identities/"+f.agent.identity, nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	_, src, err = f.gw.budgetOf(f.agent.identity)
	require.NoError(t, err)
	assert.Equal(t, BudgetFromGrant, src)
}

// Overrides are read again from the store, so they outlive a restart.
func TestBudgetOverridesAreStored(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/identities/"+f.user.identity, BudgetInput{DailyUSD: "7"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/default", BudgetInput{MonthlyUSD: "40"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)

	f.gw.overrides.mu.Lock()
	f.gw.overrides.all = nil
	f.gw.overrides.mu.Unlock()
	require.NoError(t, f.gw.loadOverrides())
	b, src, err := f.gw.budgetOf(f.user.identity)
	require.NoError(t, err)
	assert.Equal(t, BudgetFromOverride, src)
	assert.Equal(t, "7", b.DailyUSD)
	assert.Equal(t, Budget{MonthlyUSD: "40"}, Budget{DailyUSD: f.gw.defaultBudget().DailyUSD, MonthlyUSD: f.gw.defaultBudget().MonthlyUSD})
}

// Only an administrator of the gateway's account sets an override, and
// a budget that is not an amount is a 400 that stores nothing.
func TestBudgetOverrideWhoAndWhat(t *testing.T) {
	f := newFixture(t)
	for _, who := range []identity{f.user, f.agent, f.tenant} {
		r := f.do(t, who, "PUT", "/api/v1/gateway/budgets/default", BudgetInput{DailyUSD: "1"}, true)
		assert.Equal(t, http.StatusForbidden, r.status, who.identity)
		r = f.do(t, who, "GET", "/api/v1/gateway/budgets", nil, true)
		assert.Equal(t, http.StatusForbidden, r.status, who.identity)
	}
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/default", BudgetInput{DailyUSD: "lots"}, true)
	assert.Equal(t, http.StatusBadRequest, r.status, r.body)
	assert.Contains(t, r.body, "budget.daily_usd")
	_, ok := f.gw.overrideOf(defaultOverrideKey())
	assert.False(t, ok)
}

// With budget_overrides false a write is refused and a stored override
// is not applied; it is kept for when they are turned back on.
func TestBudgetOverridesOff(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	require.NoError(t, f.gw.putOverride(identityOverrideKey(f.user.identity), BudgetOverride{
		Scope: OverrideIdentity, Identity: f.user.identity, Budget: Budget{DailyUSD: "9"},
	}))
	off := false
	f.gw.cfg.BudgetOverrides = &off

	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/budgets/default", BudgetInput{DailyUSD: "2"}, true)
	assert.Equal(t, http.StatusConflict, r.status, r.body)
	assert.Contains(t, r.body, "budget_overrides")
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/budgets/identities/"+f.user.identity, nil, true)
	assert.Equal(t, http.StatusConflict, r.status, r.body)

	b, src, err := f.gw.budgetOf(f.user.identity)
	require.NoError(t, err)
	assert.Equal(t, BudgetFromDefault, src, "the stored override is not applied")
	assert.Equal(t, "1", b.DailyUSD)

	var settings BudgetSettings
	r = f.do(t, f.admin, "GET", "/api/v1/gateway/budgets", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r.decode(t, &settings)
	assert.False(t, settings.OverridesEnabled)
}
