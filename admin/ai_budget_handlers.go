package admin

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
)

const (
	aiBudgetsUnavailable = "the assistant's budgets are not available: their store could not be opened"
	// maxAIBudgetBody bounds the body of the PUT routes: two amounts.
	maxAIBudgetBody = 4 << 10
)

// aiBudgetHandler is a handler of the budget routes, given the budgets.
type aiBudgetHandler func(w http.ResponseWriter, r *http.Request, b *budget.Budgets)

// mountAIBudgets registers the routes of ai_budget.go. bearer admits any
// signed-in caller, a viewer included; superAdmin a super administrator.
func (adminServer *AdminServer) mountAIBudgets(bearer, superAdmin func(http.HandlerFunc) http.HandlerFunc) {
	handle := func(method, path string, wrap func(http.HandlerFunc) http.HandlerFunc, h aiBudgetHandler) {
		adminServer.Router.HandleFunc(AIMountPrefix+"/budgets"+path, wrap(func(w http.ResponseWriter, r *http.Request) {
			b := adminServer.AIBudgets()
			if b == nil {
				writeErrorJSON(w, http.StatusServiceUnavailable, aiBudgetsUnavailable)
				return
			}
			h(w, r, b)
		})).Methods(method)
	}
	handle(http.MethodGet, "", superAdmin, adminServer.getAIBudgets)
	handle(http.MethodGet, "/me", bearer, adminServer.getMyAIBudget)
	for _, path := range []string{"/default/{kind}", "/accounts/{accountID}", "/accounts/{accountID}/users/{userID}", "/accounts/{accountID}/groups/{group}"} {
		handle(http.MethodPut, path, superAdmin, adminServer.putAIBudget)
		handle(http.MethodDelete, path, superAdmin, adminServer.deleteAIBudget)
	}
}

// aiBudgetTarget is the limit a write route names, without its budget; ok
// is false for an unknown kind of default.
func aiBudgetTarget(r *http.Request) (l budget.Limit, ok bool) {
	vars := mux.Vars(r)
	if kind, isDefault := vars["kind"]; isDefault {
		switch kind {
		case "account":
			return budget.Limit{Scope: budget.ScopeDefaultAccount}, true
		case "user":
			return budget.Limit{Scope: budget.ScopeDefaultUser}, true
		}
		return budget.Limit{}, false
	}
	l = budget.Limit{Scope: budget.ScopeAccount, AccountID: vars["accountID"]}
	if userID, isUser := vars["userID"]; isUser {
		l.Scope, l.UserID = budget.ScopeUser, userID
	}
	// The router matched the decoded path, so the name is not decoded
	// again: "100%" is sent as "100%25" and arrives as it is.
	if group, isGroup := vars["group"]; isGroup {
		l.Scope, l.Group = budget.ScopeGroup, group
	}
	return l, true
}

// decodeAIBudgetInput reads the body of a PUT; msg says what is wrong with
// it, naming the field where there is one. A field it does not know is
// refused: a misspelled one would store no limit, which exempts.
func decodeAIBudgetInput(r *http.Request) (in AIBudgetInput, msg string) {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxAIBudgetBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	var wrongType *json.UnmarshalTypeError
	switch {
	case err == nil:
		return in, ""
	case errors.As(err, &wrongType) && wrongType.Field != "":
		return in, wrongType.Field + " must be a decimal string"
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return in, strings.TrimPrefix(err.Error(), "json: ")
	}
	return in, "the request body is not the expected JSON"
}

// aiBudgetFailed answers an error of the budgets: 400 with the engine's
// words for a limit it refuses, else 500.
func (adminServer *AdminServer) aiBudgetFailed(w http.ResponseWriter, err error, doing string) {
	if errors.Is(err, budget.ErrInvalid) {
		writeErrorJSON(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), budget.ErrInvalid.Error()+": "))
		return
	}
	adminServer.Logger.ErrorE().Err(err).Msg("ai budgets: " + doing)
	http.Error(w, server.InternalServerError, http.StatusInternalServerError)
}

// missingAIBudgetTarget says what the admin store does not hold of the
// account and the user a limit names, or "" when it holds both. A user is
// any identity of the account that can call the assistant: a user, an
// agent or a service, by public key. A default names neither. A group need
// not have a member yet, so only its account is looked up.
func (adminServer *AdminServer) missingAIBudgetTarget(l budget.Limit) (string, error) {
	if l.Scope == budget.ScopeDefaultAccount || l.Scope == budget.ScopeDefaultUser {
		return "", nil
	}
	exists, err := adminServer.st.AccountExists(l.AccountID)
	if err != nil {
		return "", err
	}
	if !exists {
		return "no account has this id", nil
	}
	if l.Scope != budget.ScopeUser {
		return "", nil
	}
	found, err := adminServer.st.IdentitiesByPublicKey(l.AccountID, []string{l.UserID})
	if err != nil {
		return "", err
	}
	if _, ok := found[l.UserID]; !ok {
		return "no user, agent or service of this account has this public key", nil
	}
	return "", nil
}

// putAIBudget serves the PUT routes. The account and the user must be on
// record, and need not have spent anything yet.
func (adminServer *AdminServer) putAIBudget(w http.ResponseWriter, r *http.Request, b *budget.Budgets) {
	l, ok := aiBudgetTarget(r)
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "unknown kind of default budget: account or user")
		return
	}
	in, msg := decodeAIBudgetInput(r)
	if msg != "" {
		writeErrorJSON(w, http.StatusBadRequest, msg)
		return
	}
	missing, err := adminServer.missingAIBudgetTarget(l)
	if err != nil {
		adminServer.aiBudgetFailed(w, err, "looking up whom a limit is for")
		return
	}
	if missing != "" {
		writeErrorJSON(w, http.StatusNotFound, missing)
		return
	}
	l.Budget = budget.Budget{DailyUSD: in.DailyUSD, MonthlyUSD: in.MonthlyUSD}
	l.SetBy = adminServer.callerOf(r).ID
	l.SetAt = time.Now().UTC().Format(time.RFC3339)
	if err := b.SetLimit(l); err != nil {
		adminServer.aiBudgetFailed(w, err, "storing a limit")
		return
	}
	// The answer is the limit as stored: the engine writes the amounts in
	// one form.
	if limits, err := b.Limits(); err == nil {
		for _, stored := range limits {
			if stored.Scope == l.Scope && stored.AccountID == l.AccountID && stored.UserID == l.UserID && stored.Group == l.Group {
				l = stored
			}
		}
	}
	adminServer.Logger.InfoE().Str("scope", l.Scope).Str("accountID", l.AccountID).Str("userID", l.UserID).Str("group", logger.RedactKeys(l.Group)).
		Str("dailyUSD", l.Budget.DailyUSD).Str("monthlyUSD", l.Budget.MonthlyUSD).Str("by", l.SetBy).Msg("ai budgets: limit set")
	writeJSONBody(w, http.StatusOK, l)
}

// deleteAIBudget serves the DELETE routes. It takes any id: the limit of
// an account or user that is gone must be removable.
func (adminServer *AdminServer) deleteAIBudget(w http.ResponseWriter, r *http.Request, b *budget.Budgets) {
	l, ok := aiBudgetTarget(r)
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "unknown kind of default budget: account or user")
		return
	}
	var deleted bool
	var err error
	if l.Scope == budget.ScopeGroup {
		deleted, err = b.DeleteGroupLimit(l.AccountID, l.Group)
	} else {
		deleted, err = b.DeleteLimit(l.Scope, l.AccountID, l.UserID)
	}
	if err != nil {
		adminServer.aiBudgetFailed(w, err, "removing a limit")
		return
	}
	if deleted {
		adminServer.Logger.InfoE().Str("scope", l.Scope).Str("accountID", l.AccountID).Str("userID", l.UserID).Str("group", logger.RedactKeys(l.Group)).
			Str("by", adminServer.callerOf(r).ID).Msg("ai budgets: limit removed")
	}
	writeJSONBody(w, http.StatusOK, AIBudgetDeleted{Deleted: deleted})
}

// aiBudgetPeriodEnds are the ends of the UTC day and month of now.
func aiBudgetPeriodEnds(now time.Time) (day, month string) {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
		time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
}

// aiBudgetRow joins one spend with the budget that holds it, unnamed.
func aiBudgetRow(b *budget.Budgets, s budget.Spend) (AIBudgetRow, error) {
	var e budget.Effective
	var groups []string
	var err error
	if s.UserID == "" {
		e, err = b.EffectiveAccount(s.AccountID)
	} else if groups, err = b.GroupsOf(s.AccountID, s.UserID); err == nil {
		e, err = b.EffectiveUser(s.AccountID, s.UserID)
	}
	return AIBudgetRow{
		AccountID: s.AccountID, UserID: s.UserID, DayMicros: s.DayMicros, MonthMicros: s.MonthMicros,
		Budget: e.Budget, Source: e.Source, Groups: groups, Group: e.Group,
	}, err
}

// nameAIBudgetRows fills in the accounts' names and the users' labels. It
// reads each account once and lists the identities of an account at most
// twice, however many rows it has. What is not found stays empty.
func (adminServer *AdminServer) nameAIBudgetRows(rows []AIBudgetRow) {
	keys := map[string][]string{}
	for _, row := range rows {
		if row.AccountID == "" {
			continue
		}
		if _, ok := keys[row.AccountID]; !ok {
			keys[row.AccountID] = nil
		}
		if row.UserID != "" {
			keys[row.AccountID] = append(keys[row.AccountID], row.UserID)
		}
	}
	names := map[string]string{}
	labels := map[string]map[string]string{}
	for accountID, userIDs := range keys {
		if a, err := adminServer.st.GetAccountByID(accountID); err == nil {
			names[accountID] = a.Name
		}
		if len(userIDs) > 0 {
			labels[accountID] = adminServer.aiBudgetUserLabels(accountID, userIDs)
		}
	}
	for i := range rows {
		rows[i].AccountName = names[rows[i].AccountID]
		rows[i].UserLabel = labels[rows[i].AccountID][rows[i].UserID]
	}
}

// aiBudgetUserLabel is a user's email, else their name.
func aiBudgetUserLabel(u *user.User) string {
	if u.Email != "" {
		return u.Email
	}
	return UserDisplayName(u)
}

// aiBudgetUserLabels are the emails of an account's users by public key,
// and the names of the agents and services among the keys.
func (adminServer *AdminServer) aiBudgetUserLabels(accountID string, publicKeys []string) map[string]string {
	labels := map[string]string{}
	if users, err := adminServer.st.GetUsers(accountID); err == nil {
		for i := range *users {
			labels[(*users)[i].PublicKey] = aiBudgetUserLabel(&(*users)[i])
		}
	}
	var rest []string
	for _, k := range publicKeys {
		if labels[k] == "" {
			rest = append(rest, k)
		}
	}
	if len(rest) > 0 {
		if found, err := adminServer.st.IdentitiesByPublicKey(accountID, rest); err == nil {
			for k, id := range found {
				labels[k] = id.Name
			}
		}
	}
	return labels
}

// aiGroupMembers are the groups of the users who spent, as read once.
type aiGroupMembers struct {
	of   map[aiGroupsKey][]string
	read time.Time
}

// aiBudgetGroups are the groups of AIBudgetSettings.Groups: those of the
// users on record and those with an allowance. It passes once over the
// users of the accounts on record and of those the allowances and the
// spend name, and adds up spends, the current spend of every user who has
// any (budget.SpendList), so it reads the ledger for no member again. It
// answers the groups of the users in spends too.
func (adminServer *AdminServer) aiBudgetGroups(allowances []budget.Limit, spends []budget.Spend) ([]AIBudgetGroup, aiGroupMembers, error) {
	members := aiGroupMembers{of: map[aiGroupsKey][]string{}, read: time.Now()}
	accounts, err := adminServer.st.accountRefs()
	if err != nil {
		return nil, members, err
	}
	names := map[string]string{}
	for _, a := range accounts {
		names[a.ID] = a.Name
	}
	// An account that is gone can have left users behind, whom the
	// budgets still know.
	ids := map[string]bool{}
	for id := range names {
		ids[id] = true
	}
	for _, l := range allowances {
		ids[l.AccountID] = true
	}
	spent := map[aiGroupsKey]budget.Spend{}
	for _, s := range spends {
		ids[s.AccountID] = true
		if s.UserID != "" {
			spent[aiGroupsKey{s.AccountID, s.UserID}] = s
		}
	}

	type named struct{ accountID, group string }
	found := map[named]*AIBudgetGroup{}
	group := func(accountID, name string) *AIBudgetGroup {
		g := found[named{accountID, name}]
		if g == nil {
			g = &AIBudgetGroup{AccountID: accountID, AccountName: names[accountID], Group: name}
			found[named{accountID, name}] = g
		}
		return g
	}
	for _, l := range allowances {
		g := group(l.AccountID, l.Group)
		g.Budget, g.SetBy, g.SetAt = &l.Budget, l.SetBy, l.SetAt
	}
	err = adminServer.st.eachUserGroups(slices.Collect(maps.Keys(ids)), func(accountID, publicKey string, groups []string) {
		key := aiGroupsKey{accountID, publicKey}
		s, hasSpent := spent[key]
		if hasSpent {
			members.of[key] = groups
		}
		for _, name := range groups {
			g := group(accountID, name)
			g.Members++
			g.DayMicros += s.DayMicros
			g.MonthMicros += s.MonthMicros
		}
	})
	if err != nil {
		return nil, members, err
	}
	out := make([]AIBudgetGroup, 0, len(found))
	for _, g := range found {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(x, y AIBudgetGroup) int {
		return cmp.Or(cmp.Compare(x.AccountID, y.AccountID), cmp.Compare(x.Group, y.Group))
	})
	return out, members, nil
}

// getAIBudgets serves GET /api/v1/ai/budgets.
func (adminServer *AdminServer) getAIBudgets(w http.ResponseWriter, _ *http.Request, b *budget.Budgets) {
	out := AIBudgetSettings{MaxInFlight: b.MaxInFlight(), Limits: []budget.Limit{}, Groups: []AIBudgetGroup{}, Rows: []AIBudgetRow{}}
	out.DayEnds, out.MonthEnds = aiBudgetPeriodEnds(time.Now())
	limits, err := b.Limits()
	if err != nil {
		adminServer.aiBudgetFailed(w, err, "listing the limits")
		return
	}
	var allowances []budget.Limit
	for _, l := range limits {
		switch l.Scope {
		case budget.ScopeDefaultAccount:
			out.DefaultAccount = &l
		case budget.ScopeDefaultUser:
			out.DefaultUser = &l
		case budget.ScopeGroup:
			allowances = append(allowances, l)
		default:
			out.Limits = append(out.Limits, l)
		}
	}
	spends, err := b.SpendList("")
	if err != nil {
		adminServer.aiBudgetFailed(w, err, "listing the spend")
		return
	}
	groups, members, err := adminServer.aiBudgetGroups(allowances, spends)
	if err != nil {
		adminServer.aiBudgetFailed(w, err, "reading the users' groups")
		return
	}
	out.Groups = groups
	_, opts := adminServer.aiStarted()
	for _, s := range spends {
		// The users were just read: hand the budgets what they ask for,
		// rather than have them look each user up.
		if s.UserID != "" && opts.groups != nil {
			opts.groups.keep(s.AccountID, s.UserID, members.of[aiGroupsKey{s.AccountID, s.UserID}], members.read)
		}
		row, err := aiBudgetRow(b, s)
		if err != nil {
			adminServer.aiBudgetFailed(w, err, "reading a budget")
			return
		}
		out.Rows = append(out.Rows, row)
	}
	adminServer.nameAIBudgetRows(out.Rows)
	writeJSONBody(w, http.StatusOK, out)
}

// getMyAIBudget serves GET /api/v1/ai/budgets/me. It reads nothing of the
// request but who sent it.
func (adminServer *AdminServer) getMyAIBudget(w http.ResponseWriter, r *http.Request, b *budget.Budgets) {
	c := ai.CallerFromRequest(r)
	if c.AccountID == "" || c.UserID == "" {
		writeErrorJSON(w, http.StatusUnauthorized, "no caller identity")
		return
	}
	rows := make([]AIBudgetRow, 0, 2)
	for _, userID := range []string{c.UserID, ""} {
		s, err := b.SpendOf(c.AccountID, userID)
		if err != nil {
			adminServer.aiBudgetFailed(w, err, "reading the caller's spend")
			return
		}
		row, err := aiBudgetRow(b, s)
		if err != nil {
			adminServer.aiBudgetFailed(w, err, "reading the caller's budget")
			return
		}
		rows = append(rows, row)
	}
	if a, err := adminServer.st.GetAccountByID(c.AccountID); err == nil {
		rows[0].AccountName, rows[1].AccountName = a.Name, a.Name
	}
	// One lookup, not nameAIBudgetRows' list of the account's users.
	if u, err := adminServer.st.GetUserByPublicKey(c.AccountID, c.UserID); err == nil && u != nil && u.PublicKey == c.UserID {
		rows[0].UserLabel = aiBudgetUserLabel(u)
	}
	out := AIBudgetMine{User: rows[0], Account: rows[1]}
	out.DayEnds, out.MonthEnds = aiBudgetPeriodEnds(time.Now())
	writeJSONBody(w, http.StatusOK, out)
}
