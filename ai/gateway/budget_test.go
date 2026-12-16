package gateway

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withBudget(daily, monthly string) func(*Options) {
	return func(o *Options) { o.Config.Budget = Budget{DailyUSD: daily, MonthlyUSD: monthly} }
}

func TestBudgetDefaultAndGrant(t *testing.T) {
	f := newFixture(t, withBudget("1", "10"))
	b, src, err := f.gw.budgetOf(f.user.identity)
	require.NoError(t, err)
	assert.Equal(t, Budget{DailyUSD: "1", MonthlyUSD: "10"}, b)
	assert.Equal(t, BudgetFromDefault, src)
	// Administrators have the default too.
	_, src, err = f.gw.budgetOf(f.admin.identity)
	require.NoError(t, err)
	assert.Equal(t, BudgetFromDefault, src)

	// A grant's budget replaces it, written in FormatUSD's form.
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.user.identity,
		GrantInput{Aliases: []string{"embed"}, Budget: &Budget{DailyUSD: "2.50", MonthlyUSD: " 20.000 "}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var g GrantInfo
	r.decode(t, &g)
	require.NotNil(t, g.Budget)
	assert.Equal(t, Budget{DailyUSD: "2.5", MonthlyUSD: "20"}, *g.Budget)
	b, src, err = f.gw.budgetOf(f.user.identity)
	require.NoError(t, err)
	assert.Equal(t, Budget{DailyUSD: "2.5", MonthlyUSD: "20"}, b)
	assert.Equal(t, BudgetFromGrant, src)

	var grants []GrantInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).decode(t, &grants)
	for _, gi := range grants {
		if gi.Identity == f.user.identity {
			require.NotNil(t, gi.Budget)
			assert.Equal(t, "2.5", gi.Budget.DailyUSD)
		} else {
			assert.Nil(t, gi.Budget)
		}
	}

	// An empty budget exempts the identity from the default.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.user.identity, GrantInput{Aliases: []string{"embed"}, Budget: &Budget{}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	b, src, _ = f.gw.budgetOf(f.user.identity)
	assert.Equal(t, Budget{}, b)
	assert.Equal(t, BudgetFromGrant, src)
	f.gw.budgetChargeAt(Caller{Identity: f.user.identity}, "", 50_000_000, time.Now())
	over, _, _ := f.gw.budgetCheck(Caller{Identity: f.user.identity})
	assert.False(t, over)

	// Without one the default applies again.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.user.identity, GrantInput{Aliases: []string{"embed"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var cleared GrantInfo
	r.decode(t, &cleared)
	assert.Nil(t, cleared.Budget)
	_, src, _ = f.gw.budgetOf(f.user.identity)
	assert.Equal(t, BudgetFromDefault, src)
	over, period, _ := f.gw.budgetCheck(Caller{Identity: f.user.identity})
	assert.True(t, over)
	assert.Equal(t, "monthly", period)
}

func TestBudgetNoDefault(t *testing.T) {
	f := newFixture(t)
	b, src, err := f.gw.budgetOf(f.user.identity)
	require.NoError(t, err)
	assert.Equal(t, Budget{}, b)
	assert.Equal(t, "", src)
	f.gw.budgetCharge(Caller{Identity: f.user.identity}, "", 1_000_000_000)
	over, _, _ := f.gw.budgetCheck(Caller{Identity: f.user.identity})
	assert.False(t, over)
}

func TestPutGrantRefusesABadBudget(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		budget Budget
		field  string
	}{
		{Budget{DailyUSD: "hunter2"}, "budget.daily_usd"},
		{Budget{DailyUSD: "-1"}, "budget.daily_usd"},
		{Budget{DailyUSD: "1e3"}, "budget.daily_usd"},
		{Budget{MonthlyUSD: "0.0000001"}, "budget.monthly_usd"},
		{Budget{DailyUSD: "1", MonthlyUSD: "ten"}, "budget.monthly_usd"},
	} {
		r := f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.nobody.identity, GrantInput{Aliases: []string{"embed"}, Budget: &tc.budget}, true)
		assert.Equal(t, http.StatusBadRequest, r.status, r.body)
		assert.Contains(t, r.body, tc.field)
		for _, v := range []string{"hunter2", "1e3", "ten", "0.0000001"} {
			assert.NotContains(t, r.body, v)
		}
	}
	_, err := f.gw.getGrant(f.nobody.identity)
	assert.ErrorIs(t, err, errGrantNotFound)
}

func TestBudgetCheck(t *testing.T) {
	f := newFixture(t, withBudget("1", "5"))
	c := Caller{Identity: f.user.identity}
	at := func(s string) time.Time {
		t.Helper()
		tm, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return tm
	}

	now := at("2026-12-06T10:00:00Z")
	over, _, _ := f.gw.budgetCheckAt(c, now)
	assert.False(t, over)
	f.gw.budgetChargeAt(c, "", 999_999, now)
	over, _, _ = f.gw.budgetCheckAt(c, now)
	assert.False(t, over, "under the daily limit by a millionth")
	f.gw.budgetChargeAt(c, "", 1, now)
	over, period, retry := f.gw.budgetCheckAt(c, now)
	assert.True(t, over, "at the daily limit")
	assert.Equal(t, "daily", period)
	assert.Equal(t, 14*time.Hour, retry)

	// The last second of the day, and the next day.
	over, period, retry = f.gw.budgetCheckAt(c, at("2026-12-06T23:59:59Z"))
	assert.True(t, over)
	assert.Equal(t, "daily", period)
	assert.Equal(t, time.Second, retry)
	over, _, _ = f.gw.budgetCheckAt(c, at("2026-12-07T00:00:00Z"))
	assert.False(t, over)

	// Another caller is not affected; the time zone of now does not
	// matter.
	over, _, _ = f.gw.budgetCheckAt(Caller{Identity: f.admin.identity}, now)
	assert.False(t, over)
	over, _, _ = f.gw.budgetCheckAt(c, now.In(time.FixedZone("x", -8*3600)))
	assert.True(t, over)

	// The month: 5 dollars over several days. A spent month wins over a
	// spent day and lasts to the first of the next month, UTC.
	for _, day := range []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"} {
		f.gw.budgetChargeAt(c, "", 1_000_000, at(day+"T12:00:00Z"))
	}
	over, period, retry = f.gw.budgetCheckAt(c, at("2026-12-10T12:00:00Z"))
	assert.True(t, over)
	assert.Equal(t, "monthly", period)
	assert.Equal(t, at("2027-01-01T00:00:00Z").Sub(at("2026-12-10T12:00:00Z")), retry)
	over, period, retry = f.gw.budgetCheckAt(c, at("2026-12-31T23:59:59Z"))
	assert.True(t, over)
	assert.Equal(t, "monthly", period)
	assert.Equal(t, time.Second, retry)
	over, _, _ = f.gw.budgetCheckAt(c, at("2027-01-01T00:00:00Z"))
	assert.False(t, over)

	day, month, err := f.gw.spendOf(c.Identity, at("2026-12-10T00:00:00Z"))
	require.NoError(t, err)
	assert.Equal(t, int64(1_000_000), day)
	assert.Equal(t, int64(5_000_000), month)

	// Only a daily or only a monthly limit.
	f2 := newFixture(t, withBudget("", "1"))
	f2.gw.budgetChargeAt(c, "", 1_000_000, now)
	over, period, _ = f2.gw.budgetCheckAt(c, now)
	assert.True(t, over)
	assert.Equal(t, "monthly", period)
}

func TestBudgetCharge(t *testing.T) {
	f := newFixture(t)
	c := Caller{Identity: f.user.identity}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	// Nothing for a cost of 0 or less.
	f.gw.budgetChargeAt(c, "", 0, now)
	f.gw.budgetChargeAt(c, "", -5, now)
	day, month, err := f.gw.spendOf(c.Identity, now)
	require.NoError(t, err)
	assert.Zero(t, day)
	assert.Zero(t, month)

	// Concurrent charges all count.
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				f.gw.budgetChargeAt(c, "", 3, now)
			}
		}()
	}
	wg.Wait()
	day, month, err = f.gw.spendOf(c.Identity, now)
	require.NoError(t, err)
	assert.Equal(t, int64(1500), day)
	assert.Equal(t, int64(1500), month)
}

func TestBudgetPrunesOldCounters(t *testing.T) {
	f := newFixture(t)
	c := Caller{Identity: f.user.identity}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for _, back := range []int{50, 41, 39, 1} {
		f.gw.budgetChargeAt(c, "", 1, now.AddDate(0, 0, -back))
	}
	f.gw.budgetChargeAt(c, "", 1, time.Date(2025, 9, 15, 0, 0, 0, 0, time.UTC))  // 15 months back
	f.gw.budgetChargeAt(c, "", 1, time.Date(2025, 11, 15, 0, 0, 0, 0, time.UTC)) // 13 months back
	f.gw.budgetChargeAt(c, "", 1, now)
	f.gw.rec.Flush()

	var keys []string
	require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: spendPrefix + c.Identity + ":", KeysOnly: true}, func(key string, _ []byte) error {
			keys = append(keys, strings.TrimPrefix(key, spendPrefix+c.Identity))
			return nil
		})
	}))
	// Days older than 40 and months older than 13 are gone.
	assert.Equal(t, []string{
		":d:2026-10-28", ":d:2026-12-05", ":d:2026-12-06",
		":m:2025-11", ":m:2026-10", ":m:2026-12",
	}, keys)
}

func TestSpendListing(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	now := time.Now().UTC()
	f.gw.budgetChargeAt(Caller{Identity: f.user.identity}, "", 250_000, now)
	f.gw.budgetChargeAt(Caller{Identity: f.agent.identity}, "", 1_000, now)
	// A budget on a grant lists the identity without spend.
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.nobody.identity, GrantInput{Aliases: []string{"embed"}, Budget: &Budget{MonthlyUSD: "3"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)

	var all []SpendInfo
	r = f.do(t, f.admin, "GET", "/api/v1/gateway/spend", nil, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r.decode(t, &all)
	byID := map[string]SpendInfo{}
	for _, s := range all {
		byID[s.Identity] = s
	}
	require.Len(t, all, 3, r.body)
	u := byID[f.user.identity]
	assert.Equal(t, SpendInfo{
		Identity: f.user.identity, Day: now.Format("2006-01-02"), Month: now.Format("2006-01"),
		DailyMicros: 250_000, MonthlyMicros: 250_000, Budget: Budget{DailyUSD: "1"}, BudgetSource: BudgetFromDefault,
		Configured: Budget{DailyUSD: "1"}, ConfiguredSource: BudgetFromDefault,
	}, u)
	assert.Equal(t, int64(1_000), byID[f.agent.identity].MonthlyMicros)
	n := byID[f.nobody.identity]
	assert.Equal(t, BudgetFromGrant, n.BudgetSource)
	assert.Equal(t, Budget{MonthlyUSD: "3"}, n.Budget)
	assert.Zero(t, n.MonthlyMicros)
	assert.Contains(t, r.body, `"budget_source":"default"`)
	assert.Contains(t, r.body, `"daily_micros":250000`)

	// Anyone else sees only themselves, with or without spend.
	var mine []SpendInfo
	f.do(t, f.user, "GET", "/api/v1/gateway/spend", nil, true).decode(t, &mine)
	require.Len(t, mine, 1)
	assert.Equal(t, u, mine[0])
	f.do(t, f.tenant, "GET", "/api/v1/gateway/spend", nil, true).decode(t, &mine)
	require.Len(t, mine, 1)
	assert.Equal(t, f.tenant.identity, mine[0].Identity)
	assert.Zero(t, mine[0].MonthlyMicros)

	// A gateway key reads its identity's spend.
	k := f.createKey(t, f.user, "laptop", 0)
	f.do(t, asKey(k.Key), "GET", "/api/v1/gateway/spend", nil, false).decode(t, &mine)
	require.Len(t, mine, 1)
	assert.Equal(t, f.user.identity, mine[0].Identity)

	// Spend is what the route answers an administrator, sorted, for the
	// month of the time it is given.
	direct, err := f.gw.Spend(now.In(time.FixedZone("x", -11*3600)))
	require.NoError(t, err)
	assert.Equal(t, all, direct)
	for i := 1; i < len(direct); i++ {
		assert.Less(t, direct[i-1].Identity, direct[i].Identity)
	}
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	later, err := f.gw.Spend(nextMonth)
	require.NoError(t, err)
	require.Len(t, later, 1, "a month later only the grant budget is listed")
	assert.Equal(t, f.nobody.identity, later[0].Identity)
	assert.Equal(t, nextMonth.Format("2006-01"), later[0].Month)

	// Paging.
	var page ListPage[SpendInfo]
	f.do(t, f.admin, "GET", "/api/v1/gateway/spend?limit=2&offset=2", nil, true).decode(t, &page)
	assert.Equal(t, 3, page.Total)
	assert.Len(t, page.Items, 1)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, identity{}, "GET", "/api/v1/gateway/spend", nil, false).status)
}

func TestStaticGrantBudget(t *testing.T) {
	var agent string
	f := newFixture(t, withBudget("10", "100"), func(o *Options) {
		for id := range o.Grants {
			agent = id
		}
		o.GrantBudgets = map[string]Budget{agent: {DailyUSD: "1.50", MonthlyUSD: " 30 "}}
	})
	require.Equal(t, f.agent.identity, agent)

	// The static grant's budget replaces the default as a whole.
	b, src, err := f.gw.budgetOf(agent)
	require.NoError(t, err)
	assert.Equal(t, Budget{DailyUSD: "1.5", MonthlyUSD: "30"}, b)
	assert.Equal(t, BudgetFromStatic, src)
	_, src, _ = f.gw.budgetOf(f.user.identity)
	assert.Equal(t, BudgetFromDefault, src, "other identities keep the default")

	// The grants list shows it on the static grant.
	var grants []GrantInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).decode(t, &grants)
	var found bool
	for _, g := range grants {
		if g.Identity == agent && g.Static {
			found = true
			require.NotNil(t, g.Budget)
			assert.Equal(t, Budget{DailyUSD: "1.5", MonthlyUSD: "30"}, *g.Budget)
		}
	}
	assert.True(t, found)

	// The spend list names it before any spend, with its source.
	var spend []SpendInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/spend", nil, true).decode(t, &spend)
	require.Len(t, spend, 1)
	assert.Equal(t, agent, spend[0].Identity)
	assert.Equal(t, BudgetFromStatic, spend[0].BudgetSource)

	// Spent, its calls are refused with the spent budget's answer.
	f.gw.budgetChargeAt(Caller{Identity: agent}, "", 1_500_000, time.Now())
	r := f.do(t, f.agent, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}, true)
	assert.Equal(t, http.StatusTooManyRequests, r.status, r.body)

	// A stored grant's budget still comes first.
	require.NoError(t, f.gw.putGrant(Grant{Identity: agent, Aliases: []string{"rerank"}, Budget: &Budget{DailyUSD: "5"}}))
	_, src, _ = f.gw.budgetOf(agent)
	assert.Equal(t, BudgetFromGrant, src)

	// Amounts are checked when the server is built, and the error names
	// the key, not the amount.
	_, err = NewServer(Options{Server: f.gw.opts.Server, StorePath: t.TempDir(), GrantBudgets: map[string]Budget{agent: {DailyUSD: "1e3"}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "budget.daily_usd")
	assert.NotContains(t, err.Error(), "1e3")
}

func TestTheStoreSyncsEachCommit(t *testing.T) {
	f := newFixture(t)
	assert.True(t, f.gw.st.DB.Opts().SyncWrites)
}
