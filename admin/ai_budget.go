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
//	PUT    /api/v1/ai/budgets/accounts/{accountID}/groups/{group}   body AIBudgetInput; answers the budget.Limit
//	DELETE /api/v1/ai/budgets/accounts/{accountID}/groups/{group}   answers AIBudgetDeleted
//	GET    /api/v1/ai/budgets/me                                    AIBudgetMine; any signed-in caller, about itself
//
// Writes and the full listing are a super administrator's (an
// administrator of the admin account). An amount that is not a decimal of
// at most six decimals, zero or more, is a 400 that names the field. A PUT
// for an account the admin store does not hold, or for a user id that is
// not the public key of a user, agent or service of that account, is a
// 404; a DELETE takes any id, so the limit of one that is gone can be
// removed, and the listing keeps showing it.
//
// A group is a name the account's identity provider gave its users at
// sign-in (user.User.Groups); its limit is the allowance of each member
// (budget.ScopeGroup). The PUT answers 404 for an account the admin store
// does not hold; a group no user of the account has yet is accepted, so
// that an allowance can be set before the first member signs in. A name
// the engine does not take (budget.ScopeGroup) is a 400. The name is one
// path segment, percent-encoded: one that holds a slash has no route.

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
	// each followed by its users. A group's is in Groups.
	Limits []budget.Limit `json:"limits"`
	// Groups are the groups of every account: those a user of the account
	// is in and those with an allowance, accounts by id, groups by name.
	Groups []AIBudgetGroup `json:"groups"`
	// Rows are the spend of the current UTC day and month of every
	// account and user that spent in the month or holds a limit of its
	// own, each with the budget that holds it now.
	Rows []AIBudgetRow `json:"rows"`
	// DayEnds and MonthEnds are when the current periods end (RFC 3339,
	// UTC).
	DayEnds   string `json:"day_ends"`
	MonthEnds string `json:"month_ends"`
}

// AIBudgetGroup is one group of an account in AIBudgetSettings: its
// allowance and what its members spent.
type AIBudgetGroup struct {
	AccountID   string `json:"account_id"`
	AccountName string `json:"account_name,omitempty"`
	// Group is the group's name.
	Group string `json:"group"`
	// Members is how many users of the account are in the group now.
	Members int `json:"members"`
	// DayMicros and MonthMicros are what the group's members spent
	// together in the current UTC day and month: a sum for accounting,
	// which no limit holds.
	DayMicros   int64 `json:"day_micros"`
	MonthMicros int64 `json:"month_micros"`
	// Budget is the group's allowance for each member, absent when none
	// is set; SetBy and SetAt are who set it and when.
	Budget *budget.Budget `json:"budget,omitempty"`
	SetBy  string         `json:"set_by,omitempty"`
	SetAt  string         `json:"set_at,omitempty"`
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
	// Groups are a user's groups (user.User.Groups), absent for an
	// account's own row; Group is the one whose allowance holds the user
	// when Source is budget.ScopeGroup.
	Groups []string `json:"groups,omitempty"`
	Group  string   `json:"group,omitempty"`
}

// AIBudgetMine is what GET /api/v1/ai/budgets/me answers: the caller's own
// spend and budget, and its account's.
type AIBudgetMine struct {
	User      AIBudgetRow `json:"user"`
	Account   AIBudgetRow `json:"account"`
	DayEnds   string      `json:"day_ends"`
	MonthEnds string      `json:"month_ends"`
}
