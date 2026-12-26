// Package budget holds what the callers of an assistant may spend on
// models: a limit per account, per user and for each member of a group,
// for the UTC day and month, and a ledger of what each account and user
// has spent. It is an ai.RunLimiter, an ai.RunMeter charged with each model call of a run (Charge), and an ai.UsageSink that
// charges the whole cost of a run no meter charged (RecordRun). It is
// product-free, and keeps everything in a store its host hands it, but for
// the count of runs in flight, which is this process's own.
//
// A caller is held by two budgets at once, its own and its account's. Its
// own is the user's limit when one is set, else the most generous
// allowance among the user's groups (groups.go has the rule), else the
// default for users; its account's is the account's limit when one is
// set, else the default for accounts. A budget with no amount set holds nothing. A run is
// refused once the spend recorded in a period has reached that period's
// limit. A caller that a budget holds may not use a model whose calls
// report no cost, and has a bounded number of runs in flight (Begin).
package budget

import (
	"errors"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// The scopes of a Limit.
const (
	// ScopeDefaultAccount is the budget of every account without one of
	// its own.
	ScopeDefaultAccount = "default_account"
	// ScopeDefaultUser is the budget of every user without one of their
	// own.
	ScopeDefaultUser = "default_user"
	// ScopeAccount is one account's budget: all its users together.
	ScopeAccount = "account"
	// ScopeUser is one user's budget, within their account.
	ScopeUser = "user"
	// ScopeGroup is the allowance of a group's members within an account:
	// what each member of the group may spend, never a sum they share. A
	// group is a name the account's identity provider gave its users at
	// sign-in (Options.Groups).
	ScopeGroup = "group"
)

// Budget is a limit in US dollars per UTC day and per UTC month: decimal
// strings with at most six decimals ("5", "0.50"), never a number, so
// nothing is a float. Empty or "0" is no limit for that period.
type Budget struct {
	DailyUSD   string `json:"daily_usd,omitempty"`
	MonthlyUSD string `json:"monthly_usd,omitempty"`
}

// Limit is one stored budget.
type Limit struct {
	// Scope is one of the Scope constants.
	Scope string `json:"scope"`
	// AccountID is set for ScopeAccount, ScopeUser and ScopeGroup.
	AccountID string `json:"account_id,omitempty"`
	// UserID is set for ScopeUser: the caller's id (ai.Caller.UserID).
	UserID string `json:"user_id,omitempty"`
	// Group is set for ScopeGroup: the group's name, as the identity
	// provider writes it. AccountID is set with it.
	Group  string `json:"group,omitempty"`
	Budget Budget `json:"budget"`
	// SetBy and SetAt are who set it and when (RFC 3339, UTC).
	SetBy string `json:"set_by,omitempty"`
	SetAt string `json:"set_at,omitempty"`
}

// Spend is what one account, or one user of it, has spent in the current
// UTC day and month, in millionths of a US dollar.
type Spend struct {
	AccountID string `json:"account_id"`
	// UserID is empty for the account's own row: all its users together.
	UserID      string `json:"user_id,omitempty"`
	DayMicros   int64  `json:"day_micros"`
	MonthMicros int64  `json:"month_micros"`
}

// Effective is the budget that holds an account or a user now, and where
// it comes from.
type Effective struct {
	Budget Budget `json:"budget"`
	// Source is the scope of the limit that applies (ScopeUser,
	// ScopeGroup or ScopeDefaultUser for a user, ScopeAccount or
	// ScopeDefaultAccount for an account), "" when none does.
	Source string `json:"source,omitempty"`
	// Group is the group whose allowance applies when Source is
	// ScopeGroup.
	Group string `json:"group,omitempty"`
}

// Options configures New.
type Options struct {
	// Store keeps the limits and the ledger, under keys of this
	// package's own. Required.
	Store *store.Store
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Logger receives operational lines; nil is silent.
	Logger *logger.Logger
	// Groups answers the groups of a user of an account, for the group
	// allowances (ScopeGroup): the host reads them from where it keeps its
	// users. It is asked once at each decision about a user, before the
	// store is read and whether or not a group has a limit, so it must be
	// quick, and safe for concurrent use; an error is the limiter failing.
	// A user it does not know has no groups, which is not an error. Nil:
	// nobody has a group, and group limits hold nobody.
	Groups func(accountID, userID string) ([]string, error)
	// MaxInFlight is how many runs one caller that a budget holds may
	// have in flight at once (Begin); zero or less means
	// DefaultMaxInFlight. A caller no budget holds is not bounded. The
	// count is in memory: each process on one store allows this many.
	MaxInFlight int
}

// DefaultMaxInFlight is Options.MaxInFlight when it is zero.
const DefaultMaxInFlight = 4

// Budgets is the limits and the ledger of one deployment's assistants.
// It is safe for concurrent use, and one value may serve several
// assistants (ai.ServiceOptions.Limiter and a usage sink of each), which
// then share the budgets.
type Budgets struct {
	opts Options

	// inFlight counts the runs Begin admitted that have not ended.
	inFlight flights

	// writing is held by a write of the store.
	writing sync.Mutex
	// pruning is held by a prune and guards pruned, the UTC month the
	// last one ran in.
	pruning sync.Mutex
	pruned  string
}

var (
	_ ai.RunLimiter = (*Budgets)(nil)
	_ ai.UsageSink  = (*Budgets)(nil)
)

// ErrInvalid is wrapped by the error of a Limit that cannot be stored:
// an unknown scope, an id or a group missing or one too many for the
// scope, or an amount that is not a decimal of at most six decimals and
// zero or more.
// The message names the field at fault.
var ErrInvalid = errors.New("budget: invalid limit")

// New opens the budgets kept in o.Store.
func New(o Options) (*Budgets, error) {
	if o.Store == nil {
		return nil, errors.New("budget: Options.Store is required")
	}
	return &Budgets{opts: o}, nil
}

// now is the clock, in UTC.
func (b *Budgets) now() time.Time {
	if b.opts.Now != nil {
		return b.opts.Now().UTC()
	}
	return time.Now().UTC()
}

// maxConflicts bounds the attempts of one write.
const maxConflicts = 50

// update runs fn in a transaction of the store, one at a time, so that
// this value's writes never conflict with each other. Another Budgets on
// the same store can still win a conflict; fn then runs again.
func (b *Budgets) update(fn func(tx *store.Tx) error) error {
	b.writing.Lock()
	defer b.writing.Unlock()
	var err error
	for range maxConflicts {
		if err = b.opts.Store.Update(fn); !errors.Is(err, badger.ErrConflict) {
			return err
		}
	}
	return err
}
