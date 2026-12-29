package budget

import (
	"context"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/store"
)

// pruneBatch is how many old counters one step of a prune removes.
const pruneBatch = 1000

// Allow implements ai.RunLimiter: it refuses with an *ai.LimitError when
// the caller's spend of the day or month, plus spentMicros of the run in
// flight that is not in the ledger, has reached the caller's own budget or the account's. The
// caller's own is resolved as groups.go says; a group's allowance is held
// against the caller's own spend, and its refusal names the user. The
// user's budget is checked before the account's, the day before the
// month. A caller without an account or a user id is never refused. A
// store that cannot be read, or Options.Groups failing, is an ordinary
// error.
func (b *Budgets) Allow(ctx context.Context, c ai.Caller, spentMicros int64) error {
	if c.AccountID == "" || c.UserID == "" {
		return nil
	}
	now := b.now()
	spentMicros = max(spentMicros, 0)
	groups, err := b.GroupsOf(c.AccountID, c.UserID)
	if err != nil {
		return err
	}
	var refusal *ai.LimitError
	err = b.opts.Store.View(func(tx *store.Tx) error {
		for _, who := range []struct{ scope, userID string }{
			{ai.LimitScopeUser, c.UserID},
			{ai.LimitScopeAccount, ""},
		} {
			e, err := effectiveIn(tx, c.AccountID, who.userID, groups)
			if err != nil {
				return err
			}
			daily, monthly, err := e.Budget.micros()
			if err != nil {
				return err
			}
			for _, p := range []struct {
				period string
				limit  int64
				key    string
				ends   time.Time
			}{
				{ai.LimitPeriodDay, daily, dayKey(now, c.AccountID, who.userID), dayEnd(now)},
				{ai.LimitPeriodMonth, monthly, monthKey(now, c.AccountID, who.userID), monthEnd(now)},
			} {
				if p.limit <= 0 {
					continue
				}
				recorded, err := readCounter(tx, p.key)
				if err != nil {
					return err
				}
				if addMicros(recorded, spentMicros) >= p.limit {
					refusal = &ai.LimitError{Scope: who.scope, Period: p.period,
						LimitMicros: p.limit, SpentMicros: recorded, RetryAt: p.ends}
					return nil
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if refusal != nil {
		return refusal
	}
	return nil
}

// addMicros adds two amounts of zero or more, held at the largest int64.
func addMicros(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// RecordRun implements ai.UsageSink: it adds the run's cost to the ledger
// of its account and of its user, for the UTC day and month the run
// started in. A run without cost, account or user changes nothing, nor
// does a Metered one, whose calls Charge has charged, nor a Notional one,
// whose cost nobody paid. It never fails the caller: a store error is
// logged.
//
// The charge is made whatever became of ctx: a run whose caller went away
// has still cost what it cost.
func (b *Budgets) RecordRun(ctx context.Context, r ai.RunRecord) {
	if r.Metered || r.Notional {
		return
	}
	err := b.charge(r.AccountID, r.UserID, r.Started, r.Usage.CostMicros)
	if l := b.opts.Logger; err != nil && l != nil {
		l.ErrorE().Err(err).Str("accountID", r.AccountID).Str("userID", r.UserID).
			Int64("costMicros", r.Usage.CostMicros).Msg("budget: recording spend")
	}
}

// charge adds micros to the four counters of an account and its user, for
// the UTC day and month of started, or of now when it is zero: all of them
// or, on an error, none. Without an amount, an account or a user it
// changes nothing.
func (b *Budgets) charge(accountID, userID string, started time.Time, micros int64) error {
	if micros <= 0 || accountID == "" || userID == "" {
		return nil
	}
	now := b.now()
	at := started.UTC()
	if started.IsZero() {
		at = now
	}
	keys := []string{
		dayKey(at, accountID, ""), dayKey(at, accountID, userID),
		monthKey(at, accountID, ""), monthKey(at, accountID, userID),
	}
	err := b.update(func(tx *store.Tx) error {
		for _, key := range keys {
			n, err := readCounter(tx, key)
			if err != nil {
				return err
			}
			if err := tx.Put(key, strconv.AppendInt(nil, addMicros(n, micros), 10)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	b.prune(now)
	return nil
}

// prune removes the counters older than the month before now's. It runs
// once per process and UTC month, on the first charge, and reads the old
// keys alone; one that failed runs again on the next charge. A charge
// made while another one prunes does not wait for it.
func (b *Budgets) prune(now time.Time) {
	if !b.pruning.TryLock() {
		return
	}
	defer b.pruning.Unlock()
	month := now.Format(monthLayout)
	if b.pruned == month {
		return
	}
	y, m, _ := now.Date()
	oldest := time.Date(y, m-1, 1, 0, 0, 0, 0, time.UTC).Format(monthLayout)
	// A day of the oldest month kept sorts after the month alone, so one
	// cutoff serves both.
	for _, prefix := range []string{dayPrefix, monthPrefix} {
		if err := b.deleteBefore(prefix, prefix+oldest); err != nil {
			if l := b.opts.Logger; l != nil {
				l.ErrorE().Err(err).Msg("budget: removing old spend")
			}
			return
		}
	}
	b.pruned = month
}

func (b *Budgets) deleteBefore(prefix, end string) error {
	for {
		var old [][]byte
		err := b.opts.Store.View(func(tx *store.Tx) error {
			return tx.Scan(store.ScanOptions{Prefix: prefix, End: end, KeysOnly: true, Limit: pruneBatch}, func(key string, _ []byte) error {
				old = append(old, []byte(key))
				return nil
			})
		})
		if err != nil || len(old) == 0 {
			return err
		}
		if err := b.opts.Store.DeleteKeys(old); err != nil {
			return err
		}
		if len(old) < pruneBatch {
			return nil
		}
	}
}

// SpendOf is what an account (userID empty) or one of its users has spent
// in the current UTC day and month.
func (b *Budgets) SpendOf(accountID, userID string) (Spend, error) {
	s := Spend{AccountID: accountID, UserID: userID}
	if accountID == "" {
		return s, nil
	}
	now := b.now()
	err := b.opts.Store.View(func(tx *store.Tx) error {
		var err error
		if s.DayMicros, err = readCounter(tx, dayKey(now, accountID, userID)); err != nil {
			return err
		}
		s.MonthMicros, err = readCounter(tx, monthKey(now, accountID, userID))
		return err
	})
	if err != nil {
		return Spend{AccountID: accountID, UserID: userID}, err
	}
	return s, nil
}

// SpendList is the spend of the current UTC day and month of every
// account and user that has spent in the month or holds a limit of its
// own: accounts by id, each account's own row first and then its users by
// id. A group has no spend and no row; EffectiveUser says which allowance
// holds a user's. accountID, when set, keeps that account's rows alone.
//
// It reads the counters of the current day and month and the stored
// limits, never those of another period.
func (b *Budgets) SpendList(accountID string) ([]Spend, error) {
	now := b.now()
	type who struct{ accountID, userID string }
	rows := map[who]*Spend{}
	row := func(w who) *Spend {
		s := rows[w]
		if s == nil {
			s = &Spend{AccountID: w.accountID, UserID: w.userID}
			rows[w] = s
		}
		return s
	}
	err := b.opts.Store.View(func(tx *store.Tx) error {
		counters := func(period string, set func(s *Spend, n int64)) error {
			prefix := period
			if accountID != "" {
				prefix += store.EscapeKeySegment(accountID) + ":"
			}
			return tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, value []byte) error {
				n, err := parseCounter(key, value)
				if err != nil {
					return err
				}
				account, user, _ := strings.Cut(strings.TrimPrefix(key, period), ":")
				if account, err = store.UnescapeKeySegment(account); err != nil {
					return err
				}
				if user, err = store.UnescapeKeySegment(user); err != nil {
					return err
				}
				set(row(who{account, user}), n)
				return nil
			})
		}
		if err := counters(monthPrefix+now.Format(monthLayout)+":", func(s *Spend, n int64) { s.MonthMicros = n }); err != nil {
			return err
		}
		if err := counters(dayPrefix+now.Format(dayLayout)+":", func(s *Spend, n int64) { s.DayMicros = n }); err != nil {
			return err
		}
		limits, err := scanLimits(tx)
		if err != nil {
			return err
		}
		for _, l := range limits {
			if l.Scope != ScopeGroup && l.AccountID != "" && (accountID == "" || l.AccountID == accountID) {
				row(who{l.AccountID, l.UserID})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]Spend, 0, len(rows))
	for _, s := range rows {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AccountID != out[j].AccountID {
			return out[i].AccountID < out[j].AccountID
		}
		return out[i].UserID < out[j].UserID
	})
	return out, nil
}
