package admin

import "github.com/bboxsys/platform/ai/budget"

// The assistant's budgets (ai/budget) are always on once StartAI ran: no
// limit set holds nothing. When their store could not be opened every
// route here answers 503, and the assistant refuses its runs unless
// AIOptions.BudgetsOptional is set. The routes, all under AIMountPrefix:
//
//	GET    /api/v1/ai/budgets                                       AIBudgetSettings; a super administrator
//	PUT    /api/v1/ai/budgets/default/{kind}                        kind account or user; body AIBudgetInput; answers the budget.Limit
//	DELETE /api/v1/ai/budgets/default/{kind}                        answers AIBudgetDeleted
//	PUT    /api/v1/ai/budgets/accounts/{accountID}                  body AIBudgetInput; answers the budget.Limit
//	DELETE /api/v1/ai/budgets/accounts/{accountID}                  answers AIBudgetDeleted
//	PUT    /api/v1/ai/budgets/accounts/{accountID}/users/{userID}   body AIBudgetInput; answers the budget.Limit
//	DELETE /api/v1/ai/budgets/accounts/{accountID}/users/{userID}   answers AIBudgetDeleted
//	GET    /api/v1/ai/budgets/me                                    AIBudgetMine; any signed-in caller, about itself
//
// Writes and the full listing are a super administrator's (an
// administrator of the admin account). An amount that is not a decimal of
// at most six decimals, zero or more, is a 400 that names the field. A PUT
// for an account the admin store does not hold, or for a user id that is
// not the public key of a user, agent or service of that account, is a
// 404; a DELETE takes any id, so the limit of one that is gone can be
// removed, and the listing keeps showing it.

// AIBudgetInput is the body of the PUT routes: the daily and monthly
// limits in US dollars, decimal strings; empty or "0" is no limit for that
// period.
type AIBudgetInput struct {
	DailyUSD   string `json:"daily_usd,omitempty"`
	MonthlyUSD string `json:"monthly_usd,omitempty"`
}

// AIBudgetDeleted answers a DELETE.
type AIBudgetDeleted struct {
	// Deleted is false when there was no limit to remove.
	Deleted bool `json:"deleted"`
}

// AIBudgetSettings is what GET /api/v1/ai/budgets answers.
type AIBudgetSettings struct {
	// MaxInFlight is how many runs one caller that a budget holds may
	// have in flight at once (budget.Budgets.MaxInFlight).
	MaxInFlight int `json:"max_in_flight"`
	// DefaultAccount and DefaultUser are the default limits, absent when
	// none is set.
	DefaultAccount *budget.Limit `json:"default_account,omitempty"`
	DefaultUser    *budget.Limit `json:"default_user,omitempty"`
	// Limits are the accounts' and users' own limits, accounts by id,
	// each followed by its users.
	Limits []budget.Limit `json:"limits"`
	// Rows are the spend of the current UTC day and month of every
	// account and user that spent in the month or holds a limit of its
	// own, each with the budget that holds it now.
	Rows []AIBudgetRow `json:"rows"`
	// DayEnds and MonthEnds are when the current periods end (RFC 3339,
	// UTC).
	DayEnds   string `json:"day_ends"`
	MonthEnds string `json:"month_ends"`
}

// AIBudgetRow is one account's, or one user's, spend against its budget.
type AIBudgetRow struct {
	AccountID string `json:"account_id"`
	// AccountName is the account's name, "" when it is not known.
	AccountName string `json:"account_name,omitempty"`
	// UserID is empty for the account's own row.
	UserID string `json:"user_id,omitempty"`
	// UserLabel is the user's email or name, "" when it is not known.
	UserLabel   string `json:"user_label,omitempty"`
	DayMicros   int64  `json:"day_micros"`
	MonthMicros int64  `json:"month_micros"`
	// Budget is the budget that holds the row now and Source where it
	// comes from (budget.Effective).
	Budget budget.Budget `json:"budget"`
	Source string        `json:"source,omitempty"`
}

// AIBudgetMine is what GET /api/v1/ai/budgets/me answers: the caller's own
// spend and budget, and its account's.
type AIBudgetMine struct {
	User      AIBudgetRow `json:"user"`
	Account   AIBudgetRow `json:"account"`
	DayEnds   string      `json:"day_ends"`
	MonthEnds string      `json:"month_ends"`
}
