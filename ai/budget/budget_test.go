package budget

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type quiet struct{}

func (quiet) Debug(string) {}
func (quiet) Info(string)  {}
func (quiet) Warn(string)  {}
func (quiet) Error(string) {}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.NewStore(&store.Options{Location: dir, Logger: quiet{}})
	require.NoError(t, err)
	return st
}

// clock is a clock a test sets.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

var noon = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func newBudgets(t *testing.T) (*Budgets, *clock) {
	t.Helper()
	st := openStore(t, t.TempDir())
	t.Cleanup(func() { _ = st.Close() })
	c := &clock{t: noon}
	b, err := New(Options{Store: st, Now: c.now})
	require.NoError(t, err)
	return b, c
}

func charge(b *Budgets, account, user string, micros int64, started time.Time) {
	b.RecordRun(context.Background(), ai.RunRecord{AccountID: account, UserID: user, Started: started, Usage: ai.Usage{CostMicros: micros}})
}

func allow(b *Budgets, account, user string, spent int64) error {
	return b.Allow(context.Background(), ai.Caller{AccountID: account, UserID: user, Bearer: "secret-bearer"}, spent)
}

func setLimit(t *testing.T, b *Budgets, scope, account, user, daily, monthly string) {
	t.Helper()
	require.NoError(t, b.SetLimit(Limit{Scope: scope, AccountID: account, UserID: user, Budget: Budget{DailyUSD: daily, MonthlyUSD: monthly}}))
}

func spendOf(t *testing.T, b *Budgets, account, user string) (day, month int64) {
	t.Helper()
	s, err := b.SpendOf(account, user)
	require.NoError(t, err)
	assert.Equal(t, account, s.AccountID)
	assert.Equal(t, user, s.UserID)
	return s.DayMicros, s.MonthMicros
}

func storeKeys(t *testing.T, st *store.Store) []string {
	t.Helper()
	var keys []string
	require.NoError(t, st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{KeysOnly: true}, func(key string, _ []byte) error {
			keys = append(keys, key)
			return nil
		})
	}))
	return keys
}

func TestNewNeedsAStore(t *testing.T) {
	_, err := New(Options{})
	assert.Error(t, err)
}

func TestSetLimitValidation(t *testing.T) {
	long := strings.Repeat("9", 5000)
	ok := Budget{DailyUSD: "1"}
	for name, tc := range map[string]struct {
		limit Limit
		field string // "" is accepted
	}{
		"default account":              {Limit{Scope: ScopeDefaultAccount, Budget: ok}, ""},
		"default user":                 {Limit{Scope: ScopeDefaultUser, Budget: ok}, ""},
		"account":                      {Limit{Scope: ScopeAccount, AccountID: "a", Budget: ok}, ""},
		"user":                         {Limit{Scope: ScopeUser, AccountID: "a", UserID: "a:x@example.com", Budget: ok}, ""},
		"no amount":                    {Limit{Scope: ScopeAccount, AccountID: "a"}, ""},
		"no scope":                     {Limit{Budget: ok}, "scope"},
		"unknown scope":                {Limit{Scope: long, Budget: ok}, "scope"},
		"default account with account": {Limit{Scope: ScopeDefaultAccount, AccountID: "a"}, "account_id"},
		"default account with user":    {Limit{Scope: ScopeDefaultAccount, UserID: "u"}, "user_id"},
		"default user with account":    {Limit{Scope: ScopeDefaultUser, AccountID: "a"}, "account_id"},
		"default user with user":       {Limit{Scope: ScopeDefaultUser, UserID: "u"}, "user_id"},
		"account without account":      {Limit{Scope: ScopeAccount}, "account_id"},
		"account with user":            {Limit{Scope: ScopeAccount, AccountID: "a", UserID: "u"}, "user_id"},
		"user without user":            {Limit{Scope: ScopeUser, AccountID: "a"}, "user_id"},
		"user without account":         {Limit{Scope: ScopeUser, UserID: "u"}, "account_id"},
		"oversized account":            {Limit{Scope: ScopeAccount, AccountID: long}, "account_id"},
		"account of spaces":            {Limit{Scope: ScopeAccount, AccountID: "  "}, "account_id"},
		"user with a line break":       {Limit{Scope: ScopeUser, AccountID: "a", UserID: "u\nv"}, "user_id"},
		"user not UTF-8":               {Limit{Scope: ScopeUser, AccountID: "a", UserID: "u\xff"}, "user_id"},
		"negative day":                 {Limit{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: "-1"}}, "daily_usd"},
		"oversized day":                {Limit{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: long}}, "daily_usd"},
		"month of seven decimals":      {Limit{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: "1", MonthlyUSD: "0.0000001"}}, "monthly_usd"},
		"oversized set by":             {Limit{Scope: ScopeDefaultUser, SetBy: long}, "set_by"},
		"set by of 512 bytes":          {Limit{Scope: ScopeDefaultUser, SetBy: long[:512]}, ""},
		"set by of 513 bytes":          {Limit{Scope: ScopeDefaultUser, SetBy: long[:513]}, "set_by"},
		"account of 256 bytes":         {Limit{Scope: ScopeAccount, AccountID: long[:256]}, ""},
		"account of 257 bytes":         {Limit{Scope: ScopeAccount, AccountID: long[:257]}, "account_id"},
		"set at not a time":            {Limit{Scope: ScopeDefaultUser, SetAt: "yesterday"}, "set_at"},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := newBudgets(t)
			err := b.SetLimit(tc.limit)
			list, lerr := b.Limits()
			require.NoError(t, lerr)
			if tc.field == "" {
				require.NoError(t, err)
				assert.Len(t, list, 1)
				return
			}
			require.ErrorIs(t, err, ErrInvalid)
			assert.Contains(t, err.Error(), tc.field)
			assert.Less(t, len(err.Error()), 200, "the error echoes the value")
			assert.Empty(t, list)
		})
	}
}

func TestSetLimitNormalises(t *testing.T) {
	b, _ := newBudgets(t)
	require.NoError(t, b.SetLimit(Limit{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: "5.00", MonthlyUSD: " 0.50 "}, SetBy: "admin"}))
	require.NoError(t, b.SetLimit(Limit{Scope: ScopeAccount, AccountID: "a", Budget: Budget{DailyUSD: "0.00", MonthlyUSD: " "}, SetAt: "2026-12-01T10:00:00+02:00"}))
	list, err := b.Limits()
	require.NoError(t, err)
	assert.Equal(t, []Limit{
		{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: "5", MonthlyUSD: "0.5"}, SetBy: "admin", SetAt: "2026-12-26T12:00:00Z"},
		{Scope: ScopeAccount, AccountID: "a", Budget: Budget{DailyUSD: "0"}, SetAt: "2026-12-01T08:00:00Z"},
	}, list)
}

func TestLimitsOrderReplaceAndDelete(t *testing.T) {
	b, _ := newBudgets(t)
	list, err := b.Limits()
	require.NoError(t, err)
	assert.NotNil(t, list, "an empty list is [] in JSON")
	assert.Empty(t, list)

	setLimit(t, b, ScopeUser, "b", "u2", "1", "")
	setLimit(t, b, ScopeUser, "b", "u1", "1", "")
	setLimit(t, b, ScopeAccount, "b", "", "1", "")
	setLimit(t, b, ScopeUser, "a", "u9", "1", "")
	setLimit(t, b, ScopeAccount, "c", "", "1", "")
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	setLimit(t, b, ScopeDefaultAccount, "", "", "1", "")
	setLimit(t, b, ScopeAccount, "c", "", "", "7") // replaces the whole budget

	list, err = b.Limits()
	require.NoError(t, err)
	var got []string
	for _, l := range list {
		got = append(got, l.Scope+"/"+l.AccountID+"/"+l.UserID)
	}
	assert.Equal(t, []string{"default_account//", "default_user//", "user/a/u9", "account/b/", "user/b/u1", "user/b/u2", "account/c/"}, got)
	assert.Equal(t, Budget{MonthlyUSD: "7"}, list[6].Budget)

	for _, want := range []bool{true, false} {
		found, err := b.DeleteLimit(ScopeUser, "b", "u1")
		require.NoError(t, err)
		assert.Equal(t, want, found)
	}
	list, err = b.Limits()
	require.NoError(t, err)
	assert.Len(t, list, 6, "nothing else was removed")
	_, err = b.DeleteLimit("nope", "", "")
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestEffective(t *testing.T) {
	own, def, empty := &Budget{DailyUSD: "1"}, &Budget{DailyUSD: "2", MonthlyUSD: "20"}, &Budget{}
	zero := &Budget{DailyUSD: "0", MonthlyUSD: "0"}
	cases := []struct {
		name     string
		own, def *Budget
		want     Budget
		source   string // "own", "default" or ""
	}{
		{"none", nil, nil, Budget{}, ""},
		{"default alone", nil, def, *def, "default"},
		{"own alone", own, nil, *own, "own"},
		{"own replaces the whole default", own, def, *own, "own"},
		{"own empty over a default", empty, def, Budget{}, "own"},
		{"own zero over a default", zero, def, *zero, "own"},
		{"own empty alone", empty, nil, Budget{}, "own"},
		{"default empty", nil, empty, Budget{}, ""},
		{"default zero", nil, zero, Budget{}, ""},
	}
	for _, kind := range []string{"user", "account"} {
		for _, tc := range cases {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				b, _ := newBudgets(t)
				scope, defScope, user := ScopeUser, ScopeDefaultUser, "u"
				get := func() (Effective, error) { return b.EffectiveUser("a", "u") }
				if kind == "account" {
					scope, defScope, user = ScopeAccount, ScopeDefaultAccount, ""
					get = func() (Effective, error) { return b.EffectiveAccount("a") }
				}
				if tc.own != nil {
					require.NoError(t, b.SetLimit(Limit{Scope: scope, AccountID: "a", UserID: user, Budget: *tc.own}))
				}
				if tc.def != nil {
					require.NoError(t, b.SetLimit(Limit{Scope: defScope, Budget: *tc.def}))
				}
				e, err := get()
				require.NoError(t, err)
				want := Effective{Budget: tc.want, Source: map[string]string{"own": scope, "default": defScope, "": ""}[tc.source]}
				assert.Equal(t, want, e)

				// What is effective is what holds the caller.
				charge(b, "a", "u", 5_000_000, noon)
				daily, monthly, err := tc.want.micros()
				require.NoError(t, err)
				if daily == 0 && monthly == 0 {
					assert.NoError(t, allow(b, "a", "u", 0))
				} else {
					var le *ai.LimitError
					require.ErrorAs(t, allow(b, "a", "u", 0), &le)
					assert.Equal(t, daily, le.LimitMicros)
				}
			})
		}
	}
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	setLimit(t, b, ScopeDefaultAccount, "", "", "1", "")
	for _, ids := range [][2]string{{"", ""}, {"", "u"}, {"a", ""}} {
		e, err := b.EffectiveUser(ids[0], ids[1])
		require.NoError(t, err)
		assert.Equal(t, Effective{}, e, "nobody is held by no id")
	}
}

func TestAllowOrder(t *testing.T) {
	dayEnds := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	monthEnds := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	// The user spent 2 today and 5 this month, the account 3 and 7.
	for _, tc := range []struct {
		name          string
		user, account Budget
		inFlight      int64
		want          *ai.LimitError
	}{
		{"no limits", Budget{}, Budget{}, math.MaxInt64, nil},
		{"all spent: the user's day", Budget{"1", "1"}, Budget{"1", "1"}, 0,
			&ai.LimitError{Scope: "user", Period: "day", LimitMicros: 1_000_000, SpentMicros: 2_000_000, RetryAt: dayEnds}},
		{"the user's month before the account's day", Budget{"10", "4"}, Budget{"1", "1"}, 0,
			&ai.LimitError{Scope: "user", Period: "month", LimitMicros: 4_000_000, SpentMicros: 5_000_000, RetryAt: monthEnds}},
		{"the account's day before its month", Budget{"10", "10"}, Budget{"1", "1"}, 0,
			&ai.LimitError{Scope: "account", Period: "day", LimitMicros: 1_000_000, SpentMicros: 3_000_000, RetryAt: dayEnds}},
		{"the account's month", Budget{}, Budget{"", "6"}, 0,
			&ai.LimitError{Scope: "account", Period: "month", LimitMicros: 6_000_000, SpentMicros: 7_000_000, RetryAt: monthEnds}},
		{"exactly at the limit", Budget{"2", ""}, Budget{}, 0,
			&ai.LimitError{Scope: "user", Period: "day", LimitMicros: 2_000_000, SpentMicros: 2_000_000, RetryAt: dayEnds}},
		{"a millionth under every limit", Budget{"2.000001", "5.000001"}, Budget{"3.000001", "7.000001"}, 0, nil},
		{"the run in flight reaches the user's day", Budget{"2.000001", ""}, Budget{}, 1,
			&ai.LimitError{Scope: "user", Period: "day", LimitMicros: 2_000_001, SpentMicros: 2_000_000, RetryAt: dayEnds}},
		{"the run in flight stays under", Budget{"2.000002", ""}, Budget{}, 1, nil},
		{"the run in flight reaches the account's month", Budget{"9", "9"}, Budget{"9", "7.5"}, 500_000,
			&ai.LimitError{Scope: "account", Period: "month", LimitMicros: 7_500_000, SpentMicros: 7_000_000, RetryAt: monthEnds}},
		{"a sum past an int64", Budget{"9", ""}, Budget{}, math.MaxInt64,
			&ai.LimitError{Scope: "user", Period: "day", LimitMicros: 9_000_000, SpentMicros: 2_000_000, RetryAt: dayEnds}},
		{"a negative run in flight is none", Budget{"2", ""}, Budget{}, -5,
			&ai.LimitError{Scope: "user", Period: "day", LimitMicros: 2_000_000, SpentMicros: 2_000_000, RetryAt: dayEnds}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := newBudgets(t)
			charge(b, "a", "u", 2_000_000, noon)
			charge(b, "a", "u", 3_000_000, noon.AddDate(0, 0, -3))
			charge(b, "a", "other", 1_000_000, noon)
			charge(b, "a", "other", 1_000_000, noon.AddDate(0, 0, -3))
			setLimit(t, b, ScopeUser, "a", "u", tc.user.DailyUSD, tc.user.MonthlyUSD)
			setLimit(t, b, ScopeAccount, "a", "", tc.account.DailyUSD, tc.account.MonthlyUSD)
			err := allow(b, "a", "u", tc.inFlight)
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			var le *ai.LimitError
			require.ErrorAs(t, err, &le)
			assert.Equal(t, tc.want, le)
		})
	}
}

func TestAllowWithoutSpendOrIDs(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	setLimit(t, b, ScopeDefaultAccount, "", "", "1", "")
	assert.NoError(t, allow(b, "a", "u", 0))
	assert.Error(t, allow(b, "a", "u", 1_000_000))
	assert.NoError(t, allow(b, "", "u", math.MaxInt64))
	assert.NoError(t, allow(b, "a", "", math.MaxInt64))
	assert.NoError(t, allow(b, "", "", math.MaxInt64))

	// A user at the limit holds neither another user of the account nor
	// the same id in another account.
	setLimit(t, b, ScopeAccount, "a", "", "", "")
	charge(b, "a", "u", 1_000_000, noon)
	assert.Error(t, allow(b, "a", "u", 0))
	assert.NoError(t, allow(b, "a", "v", 0))
	assert.NoError(t, allow(b, "z", "u", 0))
}

func TestRecordRun(t *testing.T) {
	b, _ := newBudgets(t)
	charge(b, "a", "u", 0, noon)
	charge(b, "a", "u", -7, noon)
	charge(b, "", "u", 7, noon)
	charge(b, "a", "", 7, noon)
	assert.Empty(t, storeKeys(t, b.opts.Store))

	charge(b, "a", "u", 7, noon)
	charge(b, "a", "u", 5, time.Time{}) // no start: now
	charge(b, "a", "v", 100, noon)
	// 23:30 on the 25th in New York is the 26th in UTC.
	charge(b, "a", "u", 1000, time.Date(2026, 12, 25, 23, 30, 0, 0, time.FixedZone("EST", -5*3600)))
	// A run that started yesterday is yesterday's, though it ended today.
	charge(b, "a", "u", 10_000, noon.AddDate(0, 0, -1))
	// One that started last month is last month's.
	charge(b, "a", "u", 50_000, noon.AddDate(0, -1, 0))

	day, month := spendOf(t, b, "a", "u")
	assert.EqualValues(t, 1012, day)
	assert.EqualValues(t, 11_012, month)
	day, month = spendOf(t, b, "a", "")
	assert.EqualValues(t, 1112, day)
	assert.EqualValues(t, 11_112, month)
	day, month = spendOf(t, b, "", "")
	assert.Zero(t, day+month)

	// The caller's context may have ended: the run is charged all the same.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.RecordRun(ctx, ai.RunRecord{AccountID: "c", UserID: "u", Started: noon, Usage: ai.Usage{CostMicros: 3}})
	day, _ = spendOf(t, b, "c", "u")
	assert.EqualValues(t, 3, day)

	// A counter stays at the largest number rather than wrap.
	charge(b, "m", "u", math.MaxInt64, noon)
	charge(b, "m", "u", math.MaxInt64, noon)
	day, _ = spendOf(t, b, "m", "u")
	assert.EqualValues(t, int64(math.MaxInt64), day)
}

// TestConcurrentCharges: two values on one store, many goroutines, reads
// beside the charges; every counter ends exact.
func TestConcurrentCharges(t *testing.T) {
	b, c := newBudgets(t)
	other, err := New(Options{Store: b.opts.Store, Now: c.now})
	require.NoError(t, err)
	setLimit(t, b, ScopeDefaultUser, "", "", "1000", "")
	const workers, each = 40, 25
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			on := []*Budgets{b, other}[w%2]
			user := fmt.Sprintf("u%d", w%4)
			var last int64
			for range each {
				charge(on, "a", user, 3, noon)
				assert.NoError(t, allow(on, "a", user, 0))
				s, err := on.SpendOf("a", "")
				assert.NoError(t, err)
				assert.GreaterOrEqual(t, s.DayMicros, last+3, "a charge is not seen")
				assert.Equal(t, s.DayMicros, s.MonthMicros, "half a charge is seen")
				last = s.DayMicros
				_, err = on.SpendList("")
				assert.NoError(t, err)
			}
		}()
	}
	wg.Wait()
	day, month := spendOf(t, b, "a", "")
	assert.EqualValues(t, workers*each*3, day)
	assert.EqualValues(t, workers*each*3, month)
	for u := range 4 {
		day, _ = spendOf(t, b, "a", fmt.Sprintf("u%d", u))
		assert.EqualValues(t, workers/4*each*3, day)
	}
}

func TestPeriodRollover(t *testing.T) {
	b, c := newBudgets(t)
	setLimit(t, b, ScopeUser, "a", "u", "1", "2")

	c.set(time.Date(2026, 12, 30, 23, 59, 59, 0, time.UTC))
	charge(b, "a", "u", 1_000_000, c.now())
	var le *ai.LimitError
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.Equal(t, ai.LimitPeriodDay, le.Period)
	assert.Equal(t, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), le.RetryAt)

	c.set(le.RetryAt)
	day, month := spendOf(t, b, "a", "u")
	assert.Zero(t, day)
	assert.EqualValues(t, 1_000_000, month)
	require.NoError(t, allow(b, "a", "u", 0))

	charge(b, "a", "u", 1_000_000, c.now())
	setLimit(t, b, ScopeUser, "a", "u", "", "2")
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.Equal(t, ai.LimitPeriodMonth, le.Period)
	assert.Equal(t, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), le.RetryAt)

	c.set(le.RetryAt)
	day, month = spendOf(t, b, "a", "u")
	assert.Zero(t, day)
	assert.Zero(t, month)
	assert.NoError(t, allow(b, "a", "u", 0))
}

func TestPrune(t *testing.T) {
	b, c := newBudgets(t)
	other := "ai_budgeting:kept"
	require.NoError(t, b.opts.Store.PutOneRaw(other, "x"))
	setLimit(t, b, ScopeAccount, "a", "", "1", "")

	// More old counters than one batch.
	c.set(time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC))
	require.NoError(t, b.opts.Store.Update(func(tx *store.Tx) error {
		for i := range pruneBatch + 50 {
			if err := tx.Put(dayKey(c.now(), "a", fmt.Sprint(i)), []byte("1")); err != nil {
				return err
			}
		}
		return nil
	}))
	charge(b, "a", "u", 1, c.now())
	c.set(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	charge(b, "a", "u", 1, c.now())
	assert.Contains(t, storeKeys(t, b.opts.Store), "ai_budget:spend:d:2026-10-31:a:u", "the previous month is kept")

	c.set(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	charge(b, "a", "u", 1, c.now())
	assert.Equal(t, []string{
		"ai_budget:limit:account:a",
		"ai_budget:spend:d:2026-11-01:a:", "ai_budget:spend:d:2026-11-01:a:u",
		"ai_budget:spend:d:2026-12-01:a:", "ai_budget:spend:d:2026-12-01:a:u",
		"ai_budget:spend:m:2026-11:a:", "ai_budget:spend:m:2026-11:a:u",
		"ai_budget:spend:m:2026-12:a:", "ai_budget:spend:m:2026-12:a:u",
		other,
	}, storeKeys(t, b.opts.Store))

	// Across a year's end.
	c.set(time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC))
	charge(b, "a", "u", 1, c.now())
	keys := strings.Join(storeKeys(t, b.opts.Store), "\n")
	assert.NotContains(t, keys, "2026-11")
	assert.Contains(t, keys, "2026-12-01")
}

func TestSpendList(t *testing.T) {
	b, _ := newBudgets(t)
	rows, err := b.SpendList("")
	require.NoError(t, err)
	assert.NotNil(t, rows)
	assert.Empty(t, rows)

	charge(b, "b", "u2", 5, noon)
	charge(b, "b", "u1", 7, noon.AddDate(0, 0, -2)) // this month, not today
	charge(b, "old", "u", 9, noon.AddDate(0, -1, 0))
	charge(b, "a:x", "a:x:mail@example.com", 11, noon) // ids with the key's separator
	charge(b, "a", "z", 13, noon)
	setLimit(t, b, ScopeAccount, "c", "", "1", "")
	setLimit(t, b, ScopeUser, "b", "idle", "", "")
	setLimit(t, b, ScopeUser, "d", "idle", "1", "")
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")

	rows, err = b.SpendList("")
	require.NoError(t, err)
	inB := []Spend{{"b", "", 5, 12}, {"b", "idle", 0, 0}, {"b", "u1", 0, 7}, {"b", "u2", 5, 5}}
	want := []Spend{{"a", "", 13, 13}, {"a", "z", 13, 13}, {"a:x", "", 11, 11}, {"a:x", "a:x:mail@example.com", 11, 11}}
	want = append(want, inB...)
	want = append(want, Spend{AccountID: "c"}, Spend{AccountID: "d", UserID: "idle"})
	assert.Equal(t, want, rows)

	rows, err = b.SpendList("b")
	require.NoError(t, err)
	assert.Equal(t, inB, rows)
	rows, err = b.SpendList("a")
	require.NoError(t, err)
	assert.Equal(t, want[:2], rows, "an account whose id starts alike is another account")
	rows, err = b.SpendList("nobody")
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestReopen(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: noon}
	st := openStore(t, dir)
	b, err := New(Options{Store: st, Now: c.now})
	require.NoError(t, err)
	setLimit(t, b, ScopeUser, "a", "u", "1", "")
	charge(b, "a", "u", 600_000, noon)
	require.NoError(t, st.Close())

	st = openStore(t, dir)
	defer func() { _ = st.Close() }()
	b, err = New(Options{Store: st, Now: c.now})
	require.NoError(t, err)
	require.NoError(t, allow(b, "a", "u", 0))
	charge(b, "a", "u", 400_000, noon)
	var le *ai.LimitError
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.EqualValues(t, 1_000_000, le.SpentMicros)
}

// TestStoreErrors: a store that cannot be read is no refusal, and a
// charge that fails is a log line of ids and amounts.
func TestStoreErrors(t *testing.T) {
	st := openStore(t, t.TempDir())
	var out bytes.Buffer
	log := logger.NewLoggerWithHook("test", "budget", zerolog.HookFunc(func(_ *zerolog.Event, _ zerolog.Level, msg string) { out.WriteString(msg) }))
	b, err := New(Options{Store: st, Logger: log})
	require.NoError(t, err)
	silent, err := New(Options{Store: st})
	require.NoError(t, err)

	// A record that cannot be read is an error too, not "no limit".
	require.NoError(t, st.PutOneRaw(limitKey(ScopeUser, "a", "u"), "{"))
	require.NoError(t, st.PutOneRaw(dayKey(b.now(), "x", ""), "many"))
	err = allow(b, "a", "u", 0)
	require.Error(t, err)
	assert.NotErrorAs(t, err, new(*ai.LimitError))
	assert.NotContains(t, err.Error(), "secret-bearer")
	_, err = b.SpendOf("x", "")
	assert.Error(t, err)

	require.NoError(t, st.Close())
	err = allow(b, "a", "u", 0)
	require.Error(t, err)
	assert.NotErrorAs(t, err, new(*ai.LimitError))
	charge(b, "a", "u", 5, noon)
	charge(silent, "a", "u", 5, noon)
	assert.Contains(t, out.String(), "budget: recording spend")
	assert.Error(t, b.SetLimit(Limit{Scope: ScopeDefaultUser}))
	_, err = b.Limits()
	assert.Error(t, err)
	_, err = b.SpendList("")
	assert.Error(t, err)
	_, err = b.DeleteLimit(ScopeDefaultUser, "", "")
	assert.Error(t, err)
}

func TestLimitJSON(t *testing.T) {
	raw, err := json.Marshal(Limit{Scope: ScopeDefaultUser, Budget: Budget{DailyUSD: "5"}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"scope":"default_user","budget":{"daily_usd":"5"}}`, string(raw))
}
