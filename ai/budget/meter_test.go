package budget

import (
	"context"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func begin(b *Budgets, account, user string, costed bool) (func(), error) {
	return b.Begin(context.Background(), ai.Caller{AccountID: account, UserID: user, Bearer: "secret-bearer"}, costed)
}

func chargeCall(b *Budgets, account, user string, started time.Time, micros int64) error {
	return b.Charge(context.Background(), ai.Caller{AccountID: account, UserID: user, Bearer: "secret-bearer"}, started, micros)
}

// entries is how many callers the count holds an entry for.
func entries(b *Budgets) int {
	b.inFlight.mu.Lock()
	defer b.inFlight.mu.Unlock()
	return len(b.inFlight.runs)
}

func requireUncosted(t *testing.T, err error, scope string) {
	t.Helper()
	var ue *ai.UncostedError
	require.ErrorAs(t, err, &ue)
	assert.Equal(t, scope, ue.Scope)
}

// TestHeld goes through every combination of a user's and an account's
// own limit and default, and asks Begin and Charge the same question.
func TestHeld(t *testing.T) {
	type budgets struct {
		name     string
		own, def *Budget
		holds    bool
	}
	day, month := &Budget{DailyUSD: "1"}, &Budget{MonthlyUSD: "1"}
	empty, zero := &Budget{}, &Budget{DailyUSD: "0", MonthlyUSD: "0"}
	combinations := []budgets{
		{"none", nil, nil, false},
		{"own day", day, nil, true},
		{"own month", month, nil, true},
		{"default day", nil, day, true},
		{"default month", nil, month, true},
		{"own and default", day, month, true},
		{"own over an empty default", day, empty, true},
		{"empty own exempts from the default", empty, day, false},
		{"zero own exempts from the default", zero, month, false},
		{"empty own alone", empty, nil, false},
		{"empty default", nil, empty, false},
		{"zero default", nil, zero, false},
	}
	b, _ := newBudgets(t)
	for _, user := range combinations {
		for _, account := range combinations {
			t.Run("user "+user.name+"/account "+account.name, func(t *testing.T) {
				for _, l := range []struct {
					limit  Limit
					budget *Budget
				}{
					{Limit{Scope: ScopeUser, AccountID: "a", UserID: "u"}, user.own},
					{Limit{Scope: ScopeDefaultUser}, user.def},
					{Limit{Scope: ScopeAccount, AccountID: "a"}, account.own},
					{Limit{Scope: ScopeDefaultAccount}, account.def},
				} {
					if l.budget == nil {
						_, err := b.DeleteLimit(l.limit.Scope, l.limit.AccountID, l.limit.UserID)
						require.NoError(t, err)
						continue
					}
					l.limit.Budget = *l.budget
					require.NoError(t, b.SetLimit(l.limit))
				}
				want := ""
				switch {
				case user.holds:
					want = ai.LimitScopeUser
				case account.holds:
					want = ai.LimitScopeAccount
				}
				got, err := b.Held("a", "u")
				require.NoError(t, err)
				assert.Equal(t, want, got)

				_, berr := begin(b, "a", "u", false)
				cerr := chargeCall(b, "a", "u", noon, 0)
				if want == "" {
					assert.NoError(t, berr)
					assert.NoError(t, cerr)
					return
				}
				requireUncosted(t, berr, want)
				requireUncosted(t, cerr, want)
				assert.Zero(t, entries(b), "a refusal takes no slot")
			})
		}
	}
}

func TestMeterWithoutIDs(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	setLimit(t, b, ScopeDefaultAccount, "", "", "1", "")
	before := storeKeys(t, b.opts.Store)
	for _, ids := range [][2]string{{"", ""}, {"", "u"}, {"a", ""}} {
		held, err := b.Held(ids[0], ids[1])
		require.NoError(t, err)
		assert.Empty(t, held)
		for range DefaultMaxInFlight + 1 {
			_, err = begin(b, ids[0], ids[1], false)
			require.NoError(t, err)
		}
		assert.NoError(t, chargeCall(b, ids[0], ids[1], noon, 0))
		assert.NoError(t, chargeCall(b, ids[0], ids[1], noon, 5))
	}
	assert.Zero(t, entries(b))
	assert.Equal(t, before, storeKeys(t, b.opts.Store))
}

func TestBeginUnheld(t *testing.T) {
	b, _ := newBudgets(t)
	var ends []func()
	for i := range DefaultMaxInFlight * 3 {
		end, err := begin(b, "a", "u", i%2 == 0)
		require.NoError(t, err)
		ends = append(ends, end)
	}
	assert.Zero(t, b.InFlight("a", "u"))
	assert.Zero(t, entries(b))

	// The runs of before the budget are not counted, and their ends take
	// nothing from those counted after it.
	setLimit(t, b, ScopeUser, "a", "u", "1", "")
	_, err := begin(b, "a", "u", true)
	require.NoError(t, err)
	for _, end := range ends {
		end()
	}
	assert.Equal(t, 1, b.InFlight("a", "u"))
}

func TestBeginBound(t *testing.T) {
	for _, tc := range []struct{ option, want int }{{0, 4}, {-1, 4}, {1, 1}, {7, 7}} {
		t.Run(fmt.Sprint(tc.option), func(t *testing.T) {
			b, _ := newBudgets(t)
			b.opts.MaxInFlight = tc.option
			assert.Equal(t, tc.want, b.MaxInFlight())
			setLimit(t, b, ScopeDefaultAccount, "", "", "", "1")

			var ends []func()
			for i := range tc.want {
				assert.Equal(t, i, b.InFlight("a", "u"))
				end, err := begin(b, "a", "u", true)
				require.NoError(t, err)
				ends = append(ends, end)
			}
			end, err := begin(b, "a", "u", true)
			var fe *ai.InFlightError
			require.ErrorAs(t, err, &fe)
			assert.Equal(t, tc.want, fe.Max)
			assert.Nil(t, end)
			assert.Equal(t, tc.want, b.InFlight("a", "u"), "a refusal is not counted")
			_, err = begin(b, "a", "u", false)
			requireUncosted(t, err, ai.LimitScopeAccount)

			// The bound is each caller's own.
			for _, ids := range [][2]string{{"a", "v"}, {"b", "u"}} {
				other, err := begin(b, ids[0], ids[1], true)
				require.NoError(t, err)
				other()
			}

			// One end frees one slot, however often it is called.
			ends[0]()
			ends[0]()
			assert.Equal(t, tc.want-1, b.InFlight("a", "u"))
			ends[0], err = begin(b, "a", "u", true)
			require.NoError(t, err)
			_, err = begin(b, "a", "u", true)
			require.ErrorAs(t, err, &fe)

			// A budget taken away meanwhile leaves no slot behind.
			_, err = b.DeleteLimit(ScopeDefaultAccount, "", "")
			require.NoError(t, err)
			for range 2 {
				for _, end := range ends {
					end()
				}
			}
			assert.Zero(t, b.InFlight("a", "u"))
			assert.Zero(t, entries(b))
		})
	}
}

// TestBeginRace: of many Begins at once exactly the bound pass, round
// after round, and every end called from two goroutines counts once.
func TestBeginRace(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	for range 20 {
		const callers = 50
		var wg sync.WaitGroup
		start := make(chan struct{})
		ends := make(chan func(), callers)
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				end, err := begin(b, "a", "u", true)
				if err != nil {
					assert.ErrorAs(t, err, new(*ai.InFlightError))
					return
				}
				ends <- end
			}()
		}
		close(start)
		wg.Wait()
		close(ends)
		require.Len(t, ends, DefaultMaxInFlight)
		require.Equal(t, DefaultMaxInFlight, b.InFlight("a", "u"))
		for end := range ends {
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					end()
				}()
			}
		}
		wg.Wait()
		require.Zero(t, entries(b))
	}
}

// TestBeginChurn: runs of several callers begin and end all the time; no
// caller ever has more than the bound, and nothing is left at the end.
func TestBeginChurn(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeDefaultUser, "", "", "1", "")
	const users, workers, each = 3, 36, 100
	var running [users]atomic.Int64
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u := w % users
			user := fmt.Sprintf("u%d", u)
			for range each {
				end, err := begin(b, "a", user, true)
				if err != nil {
					assert.ErrorAs(t, err, new(*ai.InFlightError))
					continue
				}
				admitted.Add(1)
				assert.LessOrEqual(t, running[u].Add(1), int64(DefaultMaxInFlight))
				n := b.InFlight("a", user)
				assert.True(t, n >= 1 && n <= DefaultMaxInFlight, "%d in flight", n)
				running[u].Add(-1)
				end()
				end()
			}
		}()
	}
	wg.Wait()
	assert.Positive(t, admitted.Load())
	assert.Zero(t, entries(b))
}

func TestCharge(t *testing.T) {
	yesterday := noon.AddDate(0, 0, -1)
	for _, tc := range []struct {
		name       string
		started    time.Time
		micros     int64
		day, month int64 // of now, the 26th
	}{
		{"today", noon, 7, 7, 7},
		{"no start is now", time.Time{}, 7, 7, 7},
		{"the previous day", yesterday, 7, 0, 7},
		{"the previous month", noon.AddDate(0, -1, 0), 7, 0, 0},
		{"another zone's previous day", time.Date(2026, 12, 25, 23, 30, 0, 0, time.FixedZone("EST", -5*3600)), 7, 7, 7},
		{"nothing", noon, 0, 0, 0},
		{"less than nothing", noon, -7, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := newBudgets(t)
			require.NoError(t, chargeCall(b, "a", "u", tc.started, tc.micros))
			require.NoError(t, chargeCall(b, "a", "v", tc.started, tc.micros))
			for user, times := range map[string]int64{"u": 1, "v": 1, "": 2} {
				day, month := spendOf(t, b, "a", user)
				assert.Equal(t, tc.day*times, day)
				assert.Equal(t, tc.month*times, month)
			}
			if tc.micros <= 0 {
				assert.Empty(t, storeKeys(t, b.opts.Store))
				setLimit(t, b, ScopeUser, "a", "u", "1", "")
				requireUncosted(t, chargeCall(b, "a", "u", tc.started, tc.micros), ai.LimitScopeUser)
				assert.Len(t, storeKeys(t, b.opts.Store), 1, "the limit alone")
				return
			}
			// The ledger is the one RecordRun writes.
			other, _ := newBudgets(t)
			charge(other, "a", "u", tc.micros, tc.started)
			charge(other, "a", "v", tc.micros, tc.started)
			assert.Equal(t, storeKeys(t, other.opts.Store), storeKeys(t, b.opts.Store))
		})
	}

	// The caller's context may have ended: the call is charged all the same.
	b, _ := newBudgets(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, b.Charge(ctx, ai.Caller{AccountID: "a", UserID: "u"}, noon, 3))
	day, _ := spendOf(t, b, "a", "u")
	assert.EqualValues(t, 3, day)
}

func TestChargeThenAllow(t *testing.T) {
	b, _ := newBudgets(t)
	setLimit(t, b, ScopeUser, "a", "u", "1", "")
	setLimit(t, b, ScopeAccount, "a", "", "", "1.5")
	require.NoError(t, chargeCall(b, "a", "u", noon, 999_999))
	require.NoError(t, allow(b, "a", "u", 0))
	require.NoError(t, chargeCall(b, "a", "u", noon, 1), "a charge that reaches the limit is no error")
	var le *ai.LimitError
	require.ErrorAs(t, allow(b, "a", "u", 0), &le)
	assert.Equal(t, ai.LimitScopeUser, le.Scope)
	assert.EqualValues(t, 1_000_000, le.SpentMicros)

	// Another user's spend counts in the account's budget at once.
	require.NoError(t, allow(b, "a", "v", 0))
	require.NoError(t, chargeCall(b, "a", "v", noon, 500_000))
	require.ErrorAs(t, allow(b, "a", "v", 0), &le)
	assert.Equal(t, ai.LimitScopeAccount, le.Scope)
}

// TestMeteredRecords: a run is charged by its calls or by its record,
// never by both and never by neither.
func TestMeteredRecords(t *testing.T) {
	b, _ := newBudgets(t)
	record := func(metered bool, micros int64) {
		b.RecordRun(context.Background(), ai.RunRecord{AccountID: "a", UserID: "u", Started: noon,
			Metered: metered, Usage: ai.Usage{CostMicros: micros}})
	}
	record(true, 100)
	assert.Empty(t, storeKeys(t, b.opts.Store))

	var want int64
	for _, run := range []struct {
		metered bool
		calls   []int64
	}{
		{true, []int64{1, 20, 300}},
		{false, []int64{4000}},
		{true, []int64{50_000}},
		{false, []int64{600_000, 7_000_000}},
	} {
		var cost int64
		for _, micros := range run.calls {
			cost += micros
			if run.metered {
				require.NoError(t, chargeCall(b, "a", "u", noon, micros))
			}
		}
		record(run.metered, cost)
		want += cost
		for _, user := range []string{"u", ""} {
			day, month := spendOf(t, b, "a", user)
			assert.Equal(t, want, day)
			assert.Equal(t, want, month)
		}
	}
}

// TestANotionalRecordIsNotCharged: a cost nobody paid takes nothing from
// an allowance.
func TestANotionalRecordIsNotCharged(t *testing.T) {
	b, _ := newBudgets(t)
	b.RecordRun(context.Background(), ai.RunRecord{AccountID: "a", UserID: "u", Started: noon,
		Notional: true, Usage: ai.Usage{CostMicros: 9_000_000}})
	assert.Empty(t, storeKeys(t, b.opts.Store))
}

func TestConcurrentMeterAndRecords(t *testing.T) {
	b, _ := newBudgets(t)
	const workers, each = 20, 20
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				if w%2 == 0 {
					assert.NoError(t, chargeCall(b, "a", "u", noon, 3))
				} else {
					charge(b, "a", "u", 3, noon)
				}
			}
		}()
	}
	wg.Wait()
	day, month := spendOf(t, b, "a", "u")
	assert.EqualValues(t, workers*each*3, day)
	assert.EqualValues(t, workers*each*3, month)
}

// TestMeterStoreErrors: a store that fails is an ordinary error, takes no
// slot and gives none back that was not taken.
func TestMeterStoreErrors(t *testing.T) {
	st := openStore(t, t.TempDir())
	b, err := New(Options{Store: st, Now: func() time.Time { return noon }})
	require.NoError(t, err)
	setLimit(t, b, ScopeUser, "a", "u", "1", "")
	end, err := begin(b, "a", "u", true)
	require.NoError(t, err)

	ordinary := func(err error) {
		t.Helper()
		require.Error(t, err)
		assert.NotErrorAs(t, err, new(*ai.UncostedError))
		assert.NotErrorAs(t, err, new(*ai.InFlightError))
		assert.NotErrorAs(t, err, new(*ai.LimitError))
		assert.NotContains(t, err.Error(), "secret-bearer")
	}
	// A counter that cannot be read fails the whole charge.
	require.NoError(t, st.PutOneRaw(monthKey(noon, "x", "u"), "many"))
	ordinary(chargeCall(b, "x", "u", noon, 5))
	day, _ := spendOf(t, b, "x", "")
	assert.Zero(t, day, "half a charge was written")
	// A limit that cannot be read is not "no limit".
	require.NoError(t, st.PutOneRaw(limitKey(ScopeUser, "bad", "u"), "{"))
	_, err = b.Held("bad", "u")
	ordinary(err)

	require.NoError(t, st.Close())
	for _, costed := range []bool{true, false} {
		_, err = begin(b, "a", "u", costed)
		ordinary(err)
	}
	ordinary(chargeCall(b, "a", "u", noon, 5))
	ordinary(chargeCall(b, "a", "u", noon, 0))
	ordinary(chargeCall(b, "a", "u", noon, math.MaxInt64))
	assert.Equal(t, 1, b.InFlight("a", "u"))
	end()
	assert.Zero(t, entries(b), "a run ends whatever became of the store")
}
