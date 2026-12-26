package ai

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RunLimiter decides whether a caller may go on spending on models.
// Service asks it before a run starts (spentMicros zero) and before each
// further model turn of the run, with what of the run's cost the limiter
// has not been told yet plus the cost of the run's last turn, so a turn
// like the last is not started when it would reach the limit; nil
// lets the run go on, a *LimitError refuses it, and any other error is
// the limiter failing: logged, and the run goes on, unless
// ServiceOptions.LimiterRequired makes it a refusal. ai/budget implements
// it.
type RunLimiter interface {
	Allow(ctx context.Context, c Caller, spentMicros int64) error
}

// The scopes and periods of a LimitError.
const (
	LimitScopeUser    = "user"
	LimitScopeAccount = "account"
	LimitPeriodDay    = "day"
	LimitPeriodMonth  = "month"
)

// StopReasonBudget is the stop reason of a run a RunLimiter ended, and
// the RunRecord.StopReason of one it refused before its first turn.
const StopReasonBudget = "budget_exceeded"

// More stop reasons of a run its budgets ended or refused.
const (
	// StopReasonUncosted: a budget holds the caller and the run's model
	// reports no cost (UncostedError).
	StopReasonUncosted = "budget_uncosted"
	// StopReasonInFlight: the caller has too many runs in flight
	// (InFlightError). Only a run refused before its first turn has it.
	StopReasonInFlight = "budget_in_flight"
	// StopReasonBudgetUnavailable: the limiter failed and
	// ServiceOptions.LimiterRequired is set (ErrLimiterUnavailable).
	StopReasonBudgetUnavailable = "budget_unavailable"
)

// RunMeter is implemented by a RunLimiter that keeps the callers' spend
// itself, call by call, instead of learning it from the run's record when
// the run has ended. With one, Service charges every model call as soon
// as its cost is known, so runs in flight at once see each other's spend
// and a run that is cut short has paid for the calls it made; the run's
// record is then marked RunRecord.Metered, and Allow is asked with what
// is not in the ledger yet (see ServiceOptions.Limiter). ai/budget
// implements it.
type RunMeter interface {
	// Begin admits a run that Allow let start, and answers the function
	// Service calls once when the run has ended, however it ends. costed
	// says whether the run's model reports what its calls cost
	// (CostReporter). A refusal is an *InFlightError (the caller has too
	// many runs in flight) or an *UncostedError (a budget holds the
	// caller and the model reports no cost); then there is no function to
	// call. Any other error is the limiter failing.
	Begin(ctx context.Context, c Caller, costed bool) (end func(), err error)
	// Charge adds what one model call of the run cost, in millionths of a
	// US dollar, to the caller's spend of the UTC day and month the run
	// started in. It answers an *UncostedError when micros is zero and a
	// budget holds the caller: a call that reported no cost on a model
	// that should. Service does not ask it of a call that reported a cost
	// of zero (Usage.CostReported), and after the refusal makes no
	// further model call in the run. Any other error is the limiter
	// failing.
	Charge(ctx context.Context, c Caller, started time.Time, micros int64) error
}

// InFlightError is a RunMeter's refusal of one run more: the caller
// already has Max runs in flight. It is answered 429 with Retry-After 1.
type InFlightError struct {
	// Max is the bound on the caller's runs in flight.
	Max int
}

func (e *InFlightError) Error() string {
	return fmt.Sprintf("you have %d assistant runs in progress, the most at once; wait for one to finish", e.Max)
}

// UncostedError is a RunMeter's refusal of a run, or of its next model
// call, on a model whose calls report no cost, for a caller a budget
// holds: spend that cannot be counted cannot be held.
type UncostedError struct {
	// Scope is whose budget holds the caller: LimitScopeUser or
	// LimitScopeAccount.
	Scope string
}

func (e *UncostedError) Error() string {
	whose := "you have"
	if e.Scope == LimitScopeAccount {
		whose = "this account has"
	}
	return "the model of this conversation reports no cost, and " + whose + " an assistant budget; choose a model whose cost is counted"
}

// ErrLimiterUnavailable is what a caller reads when the limiter failed
// and ServiceOptions.LimiterRequired is set.
var ErrLimiterUnavailable = errors.New("the assistant's budgets cannot be read right now; try again later")

// LimitError is a RunLimiter's refusal: the caller's own budget (Scope
// user) or the budget of the caller's account (Scope account) is spent
// for the UTC day or month.
type LimitError struct {
	// Scope is LimitScopeUser or LimitScopeAccount.
	Scope string
	// Period is LimitPeriodDay or LimitPeriodMonth.
	Period string
	// LimitMicros is the budget of the period and SpentMicros what is
	// recorded as spent in it, in millionths of a US dollar: the runs
	// that ended, the cost of a run in flight apart.
	LimitMicros int64
	SpentMicros int64
	// RetryAt is when the period ends, in UTC.
	RetryAt time.Time
}

// Error is the sentence the caller reads. It names no other user's or
// account's amounts, only the caller's own.
func (e *LimitError) Error() string {
	whose := "your"
	if e.Scope == LimitScopeAccount {
		whose = "this account's"
	}
	period := "daily"
	if e.Period == LimitPeriodMonth {
		period = "monthly"
	}
	return fmt.Sprintf("%s %s assistant budget of $%s is spent; it is available again at %s",
		whose, period, formatMicros(e.LimitMicros), e.RetryAt.UTC().Format("2006-01-02 15:04 UTC"))
}

// formatMicros writes millionths of a dollar as dollars, with two
// decimals, or up to six when it has more.
func formatMicros(micros int64) string {
	s := fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000)
	for len(s) > 0 && s[len(s)-1] == '0' && s[len(s)-3] != '.' {
		s = s[:len(s)-1]
	}
	return s
}
