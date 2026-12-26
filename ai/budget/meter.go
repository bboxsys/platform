package budget

import (
	"context"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/store"
)

var _ ai.RunMeter = (*Budgets)(nil)

// caller is who runs in flight are counted for.
type caller struct{ accountID, userID string }

// flights counts the runs in flight of each caller. An entry is there
// only while its count is above zero.
type flights struct {
	mu   sync.Mutex
	runs map[caller]int
}

// take counts one run more, unless the caller already has most.
func (f *flights) take(c caller, most int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs[c] >= most {
		return false
	}
	if f.runs == nil {
		f.runs = map[caller]int{}
	}
	f.runs[c]++
	return true
}

// release takes one run out of the count. Each take has one release.
func (f *flights) release(c caller) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs[c] <= 1 {
		delete(f.runs, c)
		return
	}
	f.runs[c]--
}

func (f *flights) count(c caller) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[c]
}

// Begin implements ai.RunMeter. A caller that no budget holds (neither
// its own nor its account's has an amount) is admitted without a count.
// One that a budget holds is refused with an *ai.UncostedError when the
// model reports no cost (costed false), naming whose budget it is, the
// user's before the account's; and with an *ai.InFlightError when it
// already has MaxInFlight runs in flight. The count is in memory, per
// account and user, and the function answered takes the run out of it;
// calling it twice is harmless. A caller without an account or a user id
// is admitted. A store that cannot be read, or Options.Groups failing, is
// an ordinary error, and nothing is counted.
//
// Whether a budget holds the caller is asked once, here: a run admitted
// before its caller got a budget stays out of the count.
func (b *Budgets) Begin(ctx context.Context, c ai.Caller, costed bool) (func(), error) {
	scope, err := b.Held(c.AccountID, c.UserID)
	if err != nil {
		return nil, err
	}
	if scope == "" {
		return func() {}, nil
	}
	if !costed {
		return nil, &ai.UncostedError{Scope: scope}
	}
	who, most := caller{c.AccountID, c.UserID}, b.MaxInFlight()
	if !b.inFlight.take(who, most) {
		return nil, &ai.InFlightError{Max: most}
	}
	return sync.OnceFunc(func() { b.inFlight.release(who) }), nil
}

// Charge implements ai.RunMeter: it adds micros to the ledger of the
// caller's account and of the caller, for the UTC day and month of
// started (now when it is zero), as RecordRun does for a run's whole
// cost. With micros zero (or less) nothing is charged, and a caller a
// budget holds gets an *ai.UncostedError: a call that reported no cost. A
// caller without an account or a user id is neither charged nor refused.
// A store that cannot be written is an ordinary error, and the charge is
// lost.
//
// The charge is made whatever became of ctx: a call whose caller went
// away has still cost what it cost.
func (b *Budgets) Charge(ctx context.Context, c ai.Caller, started time.Time, micros int64) error {
	if micros > 0 {
		return b.charge(c.AccountID, c.UserID, started, micros)
	}
	scope, err := b.Held(c.AccountID, c.UserID)
	if err != nil {
		return err
	}
	if scope != "" {
		return &ai.UncostedError{Scope: scope}
	}
	return nil
}

// Held reports whether a budget holds the caller now: whose it is
// (ai.LimitScopeUser before ai.LimitScopeAccount), or "" when neither the
// caller's own budget nor its account's has an amount. A caller held by
// the allowance of a group is held as a user. A caller without an account
// or a user id is held by none, as in Allow.
func (b *Budgets) Held(accountID, userID string) (string, error) {
	if accountID == "" || userID == "" {
		return "", nil
	}
	groups, err := b.GroupsOf(accountID, userID)
	if err != nil {
		return "", err
	}
	var held string
	err = b.opts.Store.View(func(tx *store.Tx) error {
		for _, who := range []struct{ scope, userID string }{
			{ai.LimitScopeUser, userID},
			{ai.LimitScopeAccount, ""},
		} {
			e, err := effectiveIn(tx, accountID, who.userID, groups)
			if err != nil {
				return err
			}
			daily, monthly, err := e.Budget.micros()
			if err != nil {
				return err
			}
			if daily > 0 || monthly > 0 {
				held = who.scope
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return held, nil
}

// InFlight is how many runs of a caller are counted in flight now, in
// this process.
func (b *Budgets) InFlight(accountID, userID string) int {
	return b.inFlight.count(caller{accountID, userID})
}

// MaxInFlight is the bound Begin holds a caller to.
func (b *Budgets) MaxInFlight() int {
	if b.opts.MaxInFlight > 0 {
		return b.opts.MaxInFlight
	}
	return DefaultMaxInFlight
}
