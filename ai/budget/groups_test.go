package budget

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inGroups makes b answer the groups of each user, by "account/user", and
// counts how often it is asked.
func inGroups(b *Budgets, members map[string][]string) *atomic.Int64 {
	var asked atomic.Int64
	b.opts.Groups = func(accountID, userID string) ([]string, error) {
		asked.Add(1)
		return members[accountID+"/"+userID], nil
	}
	return &asked
}

func setGroup(t *testing.T, b *Budgets, account, group, daily, monthly string) {
	t.Helper()
	require.NoError(t, b.SetLimit(Limit{Scope: ScopeGroup, AccountID: account, Group: group, Budget: Budget{DailyUSD: daily, MonthlyUSD: monthly}}))
}

func TestGroupLimitValidation(t *testing.T) {
	long := strings.Repeat("g", 129)
	for name, tc := range map[string]struct {
		limit Limit
		field string // "" is accepted
	}{
		"plain":                      {Limit{Scope: ScopeGroup, AccountID: "a", Group: "family"}, ""},
		"separator, percent, spaces": {Limit{Scope: ScopeGroup, AccountID: "a:b", Group: "cn=x: 50% off"}, ""},
		"not ASCII":                  {Limit{Scope: ScopeGroup, AccountID: "a", Group: "Größe"}, ""},
		"128 bytes":                  {Limit{Scope: ScopeGroup, AccountID: "a", Group: long[:128]}, ""},
		"129 bytes":                  {Limit{Scope: ScopeGroup, AccountID: "a", Group: long}, "group"},
		"no group":                   {Limit{Scope: ScopeGroup, AccountID: "a"}, "group"},
		"of spaces":                  {Limit{Scope: ScopeGroup, AccountID: "a", Group: "  "}, "group"},
		"leading space":              {Limit{Scope: ScopeGroup, AccountID: "a", Group: " g"}, "group"},
		"trailing space":             {Limit{Scope: ScopeGroup, AccountID: "a", Group: "g "}, "group"},
		"line break":                 {Limit{Scope: ScopeGroup, AccountID: "a", Group: "g\nh"}, "group"},
		"not UTF-8":                  {Limit{Scope: ScopeGroup, AccountID: "a", Group: "g\xff"}, "group"},
		"no account":                 {Limit{Scope: ScopeGroup, Group: "g"}, "account_id"},
		"with a user":                {Limit{Scope: ScopeGroup, AccountID: "a", UserID: "u", Group: "g"}, "user_id"},
		"on a user":                  {Limit{Scope: ScopeUser, AccountID: "a", UserID: "u", Group: "g"}, "group"},
		"on an account":              {Limit{Scope: ScopeAccount, AccountID: "a", Group: "g"}, "group"},
		"on the default user":        {Limit{Scope: ScopeDefaultUser, Group: "g"}, "group"},
		"on the default account":     {Limit{Scope: ScopeDefaultAccount, Group: "g"}, "group"},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := newBudgets(t)
			tc.limit.Budget = Budget{DailyUSD: "1.50"}
			err := b.SetLimit(tc.limit)
			list, lerr := b.Limits()
			require.NoError(t, lerr)
			if tc.field != "" {
				require.ErrorIs(t, err, ErrInvalid)
				assert.Contains(t, err.Error(), "invalid limit: "+tc.field+" ")
				assert.Empty(t, list)
				if tc.limit.Scope == ScopeGroup && tc.limit.UserID == "" {
					_, err = b.DeleteGroupLimit(tc.limit.AccountID, tc.limit.Group)
					require.ErrorIs(t, err, ErrInvalid)
					assert.Contains(t, err.Error(), tc.field)
				}
				return
			}
			require.NoError(t, err)
			tc.limit.Budget.DailyUSD, tc.limit.SetAt = "1.5", "2026-12-26T12:00:00Z"
			assert.Equal(t, []Limit{tc.limit}, list)

			// The name comes back to the same key.
			inGroups(b, map[string][]string{tc.limit.AccountID + "/u": {tc.limit.Group}})
			e, err := b.EffectiveUser(tc.limit.AccountID, "u")
			require.NoError(t, err)
			assert.Equal(t, Effective{Budget: tc.limit.Budget, Source: ScopeGroup, Group: tc.limit.Group}, e)
			found, err := b.DeleteGroupLimit(tc.limit.AccountID, tc.limit.Group)
			require.NoError(t, err)
			assert.True(t, found)
			assert.Empty(t, storeKeys(t, b.opts.Store))
		})
	}
}

func TestGroupResolution(t *testing.T) {
	type limits map[string]Budget
	def := &Budget{DailyUSD: "3"}
	for _, tc := range []struct {
		name   string
		own    *Budget
		groups limits // the limits of account a
		in     []string
		def    *Budget
		source string
		group  string
		want   Budget
	}{
		{"own beats a larger group", &Budget{"1", ""}, limits{"g": {"9", ""}}, []string{"g"}, def, ScopeUser, "", Budget{"1", ""}},
		{"own beats an exempting group", &Budget{"1", ""}, limits{"g": {}}, []string{"g"}, def, ScopeUser, "", Budget{"1", ""}},
		{"own empty beats a group", &Budget{}, limits{"g": {"9", ""}}, []string{"g"}, def, ScopeUser, "", Budget{}},
		{"one group, below the default", nil, limits{"g": {"2", ""}}, []string{"g"}, def, ScopeGroup, "g", Budget{"2", ""}},
		{"one of two groups has a limit", nil, limits{"g": {"2", ""}}, []string{"x", "g"}, def, ScopeGroup, "g", Budget{"2", ""}},
		{"the larger day", nil, limits{"g": {"2", "100"}, "h": {"10", "20"}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"10", "20"}},
		{"an exempting group", nil, limits{"g": {"999999", "999999"}, "h": {}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{}},
		{"an exempting group of zeros", nil, limits{"g": {"", "999999"}, "h": {"0", "0"}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"0", "0"}},
		{"a month alone over a day alone", nil, limits{"g": {"100", ""}, "h": {"", "1"}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"", "1"}},
		{"the same day: the larger month", nil, limits{"g": {"2", "5"}, "h": {"2", "6"}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"2", "6"}},
		{"the same day: no month over a month", nil, limits{"g": {"2", "999"}, "h": {"2", ""}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"2", ""}},
		{"no day in both: the larger month", nil, limits{"g": {"", "5"}, "h": {"0", "6"}}, []string{"g", "h"}, def, ScopeGroup, "h", Budget{"0", "6"}},
		{"a tie: the name", nil, limits{"g": {"2", "5"}, "h": {"2", "5"}}, []string{"g", "h"}, def, ScopeGroup, "g", Budget{"2", "5"}},
		{"another account's group", nil, nil, []string{"elsewhere"}, def, ScopeDefaultUser, "", *def},
		{"no group has a limit", nil, limits{"g": {"9", ""}}, []string{"x"}, def, ScopeDefaultUser, "", *def},
		{"no group", nil, limits{"g": {"9", ""}}, nil, def, ScopeDefaultUser, "", *def},
		{"no group and no default", nil, limits{"g": {"9", ""}}, nil, nil, "", "", Budget{}},
		{"another case", nil, limits{"g": {"9", ""}}, []string{"G"}, def, ScopeDefaultUser, "", *def},
		{"a name to trim", nil, limits{"g": {"9", ""}}, []string{" g\n"}, def, ScopeGroup, "g", Budget{"9", ""}},
		{"names no limit can have", nil, limits{"g": {"9", ""}}, []string{"", " ", "g\x00", strings.Repeat("g", 70_000), "g", "g"}, def, ScopeGroup, "g", Budget{"9", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := newBudgets(t)
			setGroup(t, b, "z", "elsewhere", "50", "")
			for name, l := range tc.groups {
				setGroup(t, b, "a", name, l.DailyUSD, l.MonthlyUSD)
			}
			if tc.own != nil {
				setLimit(t, b, ScopeUser, "a", "u", tc.own.DailyUSD, tc.own.MonthlyUSD)
			}
			if tc.def != nil {
				setLimit(t, b, ScopeDefaultUser, "", "", tc.def.DailyUSD, tc.def.MonthlyUSD)
			}
			reversed := []string{}
			for _, g := range tc.in {
				reversed = append([]string{g}, reversed...)
			}
			charge(b, "a", "u", 2_000_000_000_000, noon)
			for _, in := range [][]string{tc.in, reversed} {
				inGroups(b, map[string][]string{"a/u": in})
				e, err := b.EffectiveUser("a", "u")
				require.NoError(t, err)
				assert.Equal(t, Effective{Budget: tc.want, Source: tc.source, Group: tc.group}, e)

				// Every decision agrees with it.
				daily, monthly, err := tc.want.micros()
				require.NoError(t, err)
				held, err := b.Held("a", "u")
				require.NoError(t, err)
				aerr := allow(b, "a", "u", 0)
				_, berr := begin(b, "a", "u", false)
				cerr := chargeCall(b, "a", "u", noon, 0)
				if daily == 0 && monthly == 0 {
					assert.Empty(t, held)
					assert.NoError(t, aerr)
					assert.NoError(t, berr)
					assert.NoError(t, cerr)
					continue
				}
				assert.Equal(t, ai.LimitScopeUser, held)
				var le *ai.LimitError
				require.ErrorAs(t, aerr, &le)
				assert.Equal(t, ai.LimitScopeUser, le.Scope)
				if daily > 0 {
					assert.Equal(t, daily, le.LimitMicros)
				} else {
					assert.Equal(t, monthly, le.LimitMicros)
				}
				requireUncosted(t, berr, ai.LimitScopeUser)
				requireUncosted(t, cerr, ai.LimitScopeUser)
			}
		})
	}
}

func TestNilGroups(t *testing.T) {
	b, _ := newBudgets(t)
	setGroup(t, b, "a", "g", "1", "")
	groups, err := b.GroupsOf("a", "u")
	require.NoError(t, err)
	assert.Empty(t, groups)
	charge(b, "a", "u", 5_000_000, noon)
	assert.NoError(t, allow(b, "a", "u", 0))
	held, err := b.Held("a", "u")
	require.NoError(t, err)
	assert.Empty(t, held)
}

// TestGroupsFailing: the limiter fails, which is neither a refusal nor
// "no groups"; the account's budget and a charge do not ask.
func TestGroupsFailing(t *testing.T) {
	b, _ := newBudgets(t)
	down := errors.New("the users cannot be read")
	b.opts.Groups = func(string, string) ([]string, error) { return []string{"g"}, down }
	setGroup(t, b, "a", "g", "1", "")

	_, eerr := b.EffectiveUser("a", "u")
	_, herr := b.Held("a", "u")
	_, berr := begin(b, "a", "u", true)
	_, gerr := b.GroupsOf("a", "u")
	for name, err := range map[string]error{"EffectiveUser": eerr, "Held": herr, "Begin": berr, "GroupsOf": gerr,
		"Allow": allow(b, "a", "u", 0), "Charge": chargeCall(b, "a", "u", noon, 0)} {
		require.ErrorIs(t, err, down, name)
		assert.NotErrorAs(t, err, new(*ai.LimitError), name)
		assert.NotErrorAs(t, err, new(*ai.UncostedError), name)
	}
	assert.Zero(t, entries(b))

	assert.NoError(t, chargeCall(b, "a", "u", noon, 5))
	_, err := b.EffectiveAccount("a")
	assert.NoError(t, err)
	_, err = b.SpendList("")
	assert.NoError(t, err)
}

func TestGroupLimitUnreadable(t *testing.T) {
	b, _ := newBudgets(t)
	inGroups(b, map[string][]string{"a/u": {"g"}})
	for _, raw := range []string{"{", `{"scope":"group","budget":{"daily_usd":"lots"}}`} {
		require.NoError(t, b.opts.Store.PutOneRaw(groupLimitKey("a", "g"), raw))
		err := allow(b, "a", "u", 0)
		require.Error(t, err)
		assert.NotErrorAs(t, err, new(*ai.LimitError))
	}
}

// TestGroupAllowanceIsEachMembers: the amount is held against each
// member's own spend, never their sum.
func TestGroupAllowanceIsEachMembers(t *testing.T) {
	b, _ := newBudgets(t)
	inGroups(b, map[string][]string{"a/u": {"family"}, "a/v": {"family"}})
	setGroup(t, b, "a", "family", "2", "")
	charge(b, "a", "u", 1_999_999, noon)
	charge(b, "a", "v", 1_500_000, noon)
	charge(b, "a", "stranger", 2_000_000, noon)

	require.NoError(t, allow(b, "a", "u", 0), "a millionth under")
	charge(b, "a", "u", 1, noon)
	var le *ai.LimitError
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.Equal(t, &ai.LimitError{Scope: ai.LimitScopeUser, Period: ai.LimitPeriodDay, LimitMicros: 2_000_000,
		SpentMicros: 2_000_000, RetryAt: dayEnd(noon)}, le)
	assert.NoError(t, allow(b, "a", "v", 0), "another member has their own amount")
	assert.NoError(t, allow(b, "a", "stranger", 0), "a user of no group is not held")
	require.ErrorAs(t, allow(b, "a", "v", 500_000), &le)

	// The account's budget holds a member beside the allowance, an
	// exempting one too.
	setGroup(t, b, "a", "family", "", "")
	require.NoError(t, allow(b, "a", "u", 0))
	setLimit(t, b, ScopeAccount, "a", "", "5", "")
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.Equal(t, ai.LimitScopeAccount, le.Scope)
	held, err := b.Held("a", "u")
	require.NoError(t, err)
	assert.Equal(t, ai.LimitScopeAccount, held)
}

func TestMeterForAMember(t *testing.T) {
	b, _ := newBudgets(t)
	b.opts.MaxInFlight = 1
	inGroups(b, map[string][]string{"a/u": {"g"}, "a/v": {"g"}})
	setGroup(t, b, "a", "g", "1", "")

	end, err := begin(b, "a", "u", true)
	require.NoError(t, err)
	assert.Equal(t, 1, b.InFlight("a", "u"))
	_, err = begin(b, "a", "u", true)
	assert.ErrorAs(t, err, new(*ai.InFlightError))
	other, err := begin(b, "a", "v", true)
	require.NoError(t, err, "the bound is each member's own")
	other()
	end()
	assert.Zero(t, entries(b))

	require.NoError(t, chargeCall(b, "a", "u", noon, 1_000_000))
	assert.ErrorAs(t, allow(b, "a", "u", 0), new(*ai.LimitError))
	for range 3 {
		_, err = begin(b, "a", "stranger", false)
		require.NoError(t, err)
	}
	assert.NoError(t, chargeCall(b, "a", "stranger", noon, 0))
}

func TestGroupLimitsListAndDelete(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeUser, "b", "a-user", "1", "")
	setGroup(t, b, "b", "zeta", "1", "")
	setGroup(t, b, "b", "alpha", "1", "")
	setGroup(t, b, "b", "alpha", "", "7") // replaces the whole budget
	setLimit(t, b, ScopeAccount, "b", "", "1", "")
	setGroup(t, b, "a", "zeta", "1", "")
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	setLimit(t, b, ScopeDefaultAccount, "", "", "1", "")
	listed := func() []string {
		list, err := b.Limits()
		require.NoError(t, err)
		var got []string
		for _, l := range list {
			got = append(got, l.Scope+"/"+l.AccountID+"/"+l.Group+l.UserID+"/"+l.Budget.MonthlyUSD)
		}
		return got
	}
	assert.Equal(t, []string{"default_account///", "default_user///", "group/a/zeta/",
		"account/b//", "group/b/alpha/7", "group/b/zeta/", "user/b/a-user/"}, listed())

	// A group is no spender: it makes no row, nor one of its account.
	rows, err := b.SpendList("")
	require.NoError(t, err)
	assert.Equal(t, []Spend{{AccountID: "b"}, {AccountID: "b", UserID: "a-user"}}, rows)

	_, err = b.DeleteLimit(ScopeGroup, "b", "zeta")
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "DeleteGroupLimit")
	for _, want := range []bool{true, false} {
		found, err := b.DeleteGroupLimit("b", "zeta")
		require.NoError(t, err)
		assert.Equal(t, want, found)
	}
	assert.Equal(t, []string{"default_account///", "default_user///", "group/a/zeta/",
		"account/b//", "group/b/alpha/7", "user/b/a-user/"}, listed())

	// Its members fall to the default.
	inGroups(b, map[string][]string{"b/u": {"zeta"}})
	e, err := b.EffectiveUser("b", "u")
	require.NoError(t, err)
	assert.Equal(t, ScopeDefaultUser, e.Source)
}

func TestGroupLimitReopen(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	b, err := New(Options{Store: st})
	require.NoError(t, err)
	setGroup(t, b, "a", "the: family", "1", "")
	assert.Equal(t, []string{"ai_budget:limit:group:a:the%3A family"}, storeKeys(t, st))
	require.NoError(t, st.Close())
	_, err = b.DeleteGroupLimit("a", "the: family")
	assert.Error(t, err)

	st = openStore(t, dir)
	defer func() { _ = st.Close() }()
	b, err = New(Options{Store: st})
	require.NoError(t, err)
	inGroups(b, map[string][]string{"a/u": {"the: family"}})
	assert.Error(t, allow(b, "a", "u", 1_000_000))
	assert.NoError(t, allow(b, "a", "u", 999_999))
}

// TestGroupsAskedOncePerDecision, and outside a transaction: the callback
// here writes the same store.
func TestGroupsAskedOncePerDecision(t *testing.T) {
	b, _ := newBudgets(t)
	setGroup(t, b, "a", "g", "5", "50")
	setGroup(t, b, "a", "h", "6", "60")
	setLimit(t, b, ScopeAccount, "a", "", "7", "70")
	var asked int
	b.opts.Groups = func(accountID, userID string) ([]string, error) {
		asked++
		assert.Equal(t, "a/u", accountID+"/"+userID)
		return []string{"g", "h"}, b.opts.Store.PutOneRaw("host:seen", "x")
	}
	for _, tc := range []struct {
		name string
		want int
		call func() error
	}{
		{"Allow", 1, func() error { return allow(b, "a", "u", 0) }},
		{"Begin", 1, func() error { _, err := begin(b, "a", "u", true); return err }},
		{"Held", 1, func() error { _, err := b.Held("a", "u"); return err }},
		{"EffectiveUser", 1, func() error { _, err := b.EffectiveUser("a", "u"); return err }},
		{"Charge", 0, func() error { return chargeCall(b, "a", "u", noon, 5) }},
		{"EffectiveAccount", 0, func() error { _, err := b.EffectiveAccount("a"); return err }},
		{"Allow without a user", 0, func() error { return allow(b, "a", "", 0) }},
		{"Held without an account", 0, func() error { _, err := b.Held("", "u"); return err }},
		{"EffectiveUser without an account", 0, func() error { _, err := b.EffectiveUser("", "u"); return err }},
	} {
		asked = 0
		require.NoError(t, tc.call(), tc.name)
		assert.Equal(t, tc.want, asked, tc.name)
	}
	asked = 0
	requireUncosted(t, chargeCall(b, "a", "u", noon, 0), ai.LimitScopeUser)
	assert.Equal(t, 1, asked, "a call without cost is a decision")
}

// TestGroupsConcurrent: decisions beside changes of the limits see one
// whole allowance or the other, never the default between them.
func TestGroupsConcurrent(t *testing.T) {
	b, _ := newBudgets(t)
	asked := inGroups(b, map[string][]string{"a/u": {"g", "h"}, "a/v": {"g"}})
	setGroup(t, b, "a", "g", "1", "10")
	const workers, each = 16, 25
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := []string{"u", "v"}[w%2]
			for range each {
				if w < 2 {
					assert.NoError(t, b.SetLimit(Limit{Scope: ScopeGroup, AccountID: "a", Group: "h", Budget: Budget{DailyUSD: "2", MonthlyUSD: "20"}}))
					_, err := b.DeleteGroupLimit("a", "h")
					assert.NoError(t, err)
					continue
				}
				assert.NoError(t, chargeCall(b, "a", user, noon, 1))
				assert.NoError(t, allow(b, "a", user, 0))
				e, err := b.EffectiveUser("a", user)
				assert.NoError(t, err)
				want := Effective{Budget: Budget{DailyUSD: "1", MonthlyUSD: "10"}, Source: ScopeGroup, Group: "g"}
				if e.Group == "h" && user == "u" {
					want = Effective{Budget: Budget{DailyUSD: "2", MonthlyUSD: "20"}, Source: ScopeGroup, Group: "h"}
				}
				assert.Equal(t, want, e)
			}
		}()
	}
	wg.Wait()
	assert.EqualValues(t, (workers-2)*each*2, asked.Load())
	day, _ := spendOf(t, b, "a", "")
	assert.EqualValues(t, (workers-2)*each, day)
}
