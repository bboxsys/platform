package admin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setAIGroups writes the groups on the stored user, as a federated sign-in
// does.
func setAIGroups(t *testing.T, as *AdminServer, accountID string, u tokenTestUser, groups ...string) {
	t.Helper()
	_, err := as.Store().UpdateUser(accountID, u.user.ID, func(cur *user.User) error {
		cur.Groups = groups
		return nil
	})
	require.NoError(t, err)
}

func groupPath(accountID, group string) string {
	return aiBudgetsPath + "/accounts/" + accountID + "/groups/" + url.PathEscape(group)
}

// TestAIUserGroups: the groups are read from the user's record, kept for
// aiGroupsLife, and nobody else has any.
func TestAIUserGroups(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant, other := makeAccount(t, as, "tenant"), makeAccount(t, as, "other")
	member := makeTokenTestUser(t, as, tenant, "member@tenant.local", []string{user.RoleUser})
	setAIGroups(t, as, tenant, member, "family")
	service, err := as.Store().NewService(&user.UserConfig{Name: "reporter", AccountID: tenant})
	require.NoError(t, err)
	agent, err := as.Store().NewAgent(&user.UserConfig{Name: "host", AccountID: tenant})
	require.NoError(t, err)
	require.NoError(t, as.Store().PutAgent(tenant, agent))

	g := newAIUserGroups(as.Store())
	now := time.Now()
	g.now = func() time.Time { return now }
	of := func(accountID, userID string) []string {
		got, err := g.of(accountID, userID)
		require.NoError(t, err)
		return got
	}
	key := member.user.PublicKey
	assert.Equal(t, []string{"family"}, of(tenant, key))
	for name, id := range map[string][2]string{
		"another account": {other, key}, "a service": {tenant, service.PublicKey}, "an agent": {tenant, agent.PublicKey},
		"nobody": {tenant, "NOUSER"}, "no account": {"NOACCOUNT", key}, "an impossible account": {"a:b", key}, "no id": {tenant, ""},
	} {
		assert.Empty(t, of(id[0], id[1]), name)
	}

	setAIGroups(t, as, tenant, member, "friends")
	now = now.Add(aiGroupsLife - time.Millisecond)
	assert.Equal(t, []string{"family"}, of(tenant, key), "kept for its life")
	now = now.Add(time.Millisecond)
	assert.Equal(t, []string{"friends"}, of(tenant, key), "read again after it")

	g.keep(tenant, key, []string{"older"}, now.Add(-time.Second))
	assert.Equal(t, []string{"friends"}, of(tenant, key), "an earlier reading does not replace a later one")
	for i := range 2*maxAIGroupsCached + 1 {
		g.keep(tenant, "U"+strconv.Itoa(i), nil, now)
		require.LessOrEqual(t, len(g.known), maxAIGroupsCached)
	}
}

// TestAIUserGroupsStoreFails: a store that cannot be read is an error, not
// a user in no group.
func TestAIUserGroupsStoreFails(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	g := newAIUserGroups(as.Store())
	accountID := as.AdminAccountID()
	as.Close()
	_, err := g.of(accountID, "U")
	require.Error(t, err)
	assert.Empty(t, g.known)
}

// TestAIBudgetGroupRoutes sets and removes a group's allowance.
func TestAIBudgetGroupRoutes(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	names := []string{"family", "lake house", "100%", "a+b", "%41", "käse"}
	for _, name := range names {
		got := decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, groupPath(f.tenant, name), `{"daily_usd":"2.50"}`))
		assert.Equal(t, budget.ScopeGroup, got.Scope)
		assert.Equal(t, f.tenant, got.AccountID)
		assert.Equal(t, name, got.Group, "the name arrives as it was, decoded once")
		assert.Empty(t, got.UserID)
		assert.Equal(t, budget.Budget{DailyUSD: "2.5"}, got.Budget)
		assert.Equal(t, f.as.AdminAccountID()+":root@example.com", got.SetBy)
		assert.NotEmpty(t, got.SetAt)
	}
	limits, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Len(t, limits, len(names))

	rr := f.do(f.root, http.MethodPut, groupPath("NOACCOUNT", "family"), `{"daily_usd":"1"}`)
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Contains(t, budgetError(t, rr), "no account")
	for _, name := range []string{" ", " family", "family ", "a\tb", strings.Repeat("x", 129)} {
		for _, m := range []string{http.MethodPut, http.MethodDelete} {
			rr := f.do(f.root, m, groupPath(f.tenant, name), `{"daily_usd":"1"}`)
			assert.Equal(t, http.StatusBadRequest, rr.Code, "%s %q", m, name)
			assert.Contains(t, budgetError(t, rr), "group")
		}
	}
	assert.Equal(t, http.StatusNotFound, f.do(f.root, http.MethodPut, groupPath(f.tenant, "a/b"), `{"daily_usd":"1"}`).Code, "a slash is no part of a segment")
	after, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Equal(t, limits, after, "nothing refused was stored")

	for _, name := range names {
		assert.True(t, decodeBudget[AIBudgetDeleted](t, f.do(f.root, http.MethodDelete, groupPath(f.tenant, name), "")).Deleted, name)
		assert.False(t, decodeBudget[AIBudgetDeleted](t, f.do(f.root, http.MethodDelete, groupPath(f.tenant, name), "")).Deleted, name)
	}
}

// TestAIBudgetGroupSettings: the settings name each group with its
// members, what they spent together and its allowance, and the users' rows
// and /me name the user's groups and the one that holds them.
func TestAIBudgetGroupSettings(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	rr := f.do(f.root, http.MethodGet, aiBudgetsPath, "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), `"groups":[]`)

	setAIGroups(t, f.as, f.tenant, f.member, "family", "friends", "family")
	setAIGroups(t, f.as, f.tenant, f.viewer, "family")
	setAIGroups(t, f.as, f.as.AdminAccountID(), f.root, "family")
	f.spend(f.tenant, f.member.user.PublicKey, 300)
	f.spend(f.tenant, f.viewer.user.PublicKey, 40)
	f.spend(f.tenant, f.admin.user.PublicKey, 5)
	gone := makeAccount(t, f.as, "gone")
	for path, body := range map[string]string{
		groupPath(f.tenant, "family"):     `{"daily_usd":"5"}`,
		groupPath(f.tenant, "lake house"): `{"monthly_usd":"9"}`,
		groupPath(gone, "family"):         `{"daily_usd":"1"}`,
	} {
		decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, path, body))
	}
	require.NoError(t, f.as.Store().DeleteAccount(gone))

	got := decodeBudget[AIBudgetSettings](t, f.do(f.root, http.MethodGet, aiBudgetsPath, ""))
	assert.Empty(t, got.Limits, "an allowance is listed with its group")
	assert.IsIncreasing(t, func() (keys []string) {
		for _, g := range got.Groups {
			keys = append(keys, g.AccountID+"/"+g.Group)
		}
		return keys
	}())
	groups := map[string]AIBudgetGroup{}
	for _, g := range got.Groups {
		if g.Budget != nil {
			assert.Equal(t, f.as.AdminAccountID()+":root@example.com", g.SetBy)
			assert.NotEmpty(t, g.SetAt)
		} else {
			assert.Empty(t, g.SetBy+g.SetAt)
		}
		g.SetBy, g.SetAt = "", ""
		groups[g.AccountID+"/"+g.Group] = g
	}
	assert.Equal(t, map[string]AIBudgetGroup{
		f.tenant + "/family": {AccountID: f.tenant, AccountName: "tenant", Group: "family", Members: 2,
			DayMicros: 340, MonthMicros: 340, Budget: &budget.Budget{DailyUSD: "5"}},
		f.tenant + "/friends": {AccountID: f.tenant, AccountName: "tenant", Group: "friends", Members: 1,
			DayMicros: 300, MonthMicros: 300},
		f.tenant + "/lake house": {AccountID: f.tenant, AccountName: "tenant", Group: "lake house",
			Budget: &budget.Budget{MonthlyUSD: "9"}},
		f.as.AdminAccountID() + "/family": {AccountID: f.as.AdminAccountID(), AccountName: "ADMIN", Group: "family", Members: 1},
		gone + "/family":                  {AccountID: gone, Group: "family", Budget: &budget.Budget{DailyUSD: "1"}},
	}, groups)

	rows := map[string]AIBudgetRow{}
	for _, r := range got.Rows {
		rows[r.AccountID+"/"+r.UserID] = r
	}
	member := rows[f.tenant+"/"+f.member.user.PublicKey]
	assert.Equal(t, []string{"family", "friends"}, member.Groups)
	assert.Equal(t, budget.ScopeGroup, member.Source)
	assert.Equal(t, "family", member.Group)
	assert.Equal(t, budget.Budget{DailyUSD: "5"}, member.Budget)
	assert.Empty(t, rows[f.tenant+"/"+f.admin.user.PublicKey].Groups)
	assert.Empty(t, rows[f.tenant+"/"].Groups, "an account is in no group")
	assert.Empty(t, rows[f.tenant+"/"].Group)

	mine := decodeBudget[AIBudgetMine](t, f.do(f.viewer, http.MethodGet, aiBudgetsPath+"/me", ""))
	assert.Equal(t, []string{"family"}, mine.User.Groups)
	assert.Equal(t, budget.ScopeGroup, mine.User.Source)
	assert.Equal(t, "family", mine.User.Group)
	assert.Empty(t, mine.Account.Groups)

	// A limit of the member's own is the one that holds them.
	require.NoError(t, f.as.AIBudgets().SetLimit(budget.Limit{Scope: budget.ScopeUser, AccountID: f.tenant, UserID: f.member.user.PublicKey, Budget: budget.Budget{DailyUSD: "1"}}))
	mine = decodeBudget[AIBudgetMine](t, f.do(f.member, http.MethodGet, aiBudgetsPath+"/me", ""))
	assert.Equal(t, budget.ScopeUser, mine.User.Source)
	assert.Empty(t, mine.User.Group)
	assert.Equal(t, []string{"family", "friends"}, mine.User.Groups)
}

// TestAIBudgetGroupHoldsItsMembers: at the same spend the assistant
// refuses a member of a group at its allowance and answers a user of no
// group.
func TestAIBudgetGroupHoldsItsMembers(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	gw := newStandInGateway(t, mustAccountKey(t, as))
	f := &budgetFixture{t: t, as: as, tenant: makeAccount(t, as, "tenant")}
	t.Cleanup(as.Close)
	as.AddHandlers()
	f.root = makeTokenTestUser(t, as, as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})
	f.member = makeTokenTestUser(t, as, f.tenant, "member@tenant.local", []string{user.RoleUser})
	f.admin = makeTokenTestUser(t, as, f.tenant, "other@tenant.local", []string{user.RoleUser})
	setAIGroups(t, as, f.tenant, f.member, "lake house")
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir(), ModelGateway: &instance.ModelGateway{URL: gw.srv.URL + "/v1", Alias: "claude-opus-5-5", HTTPClient: gw.srv.Client()}}))
	decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, groupPath(f.tenant, "lake house"), `{"daily_usd":"0.05"}`))

	ask := func(u tokenTestUser) (int, string) {
		rr := f.do(u, http.MethodPost, AIMountPrefix+"/sessions", `{"title":"x"}`)
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		var session ai.Session
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
		rr = f.do(u, http.MethodPost, AIMountPrefix+"/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
		return rr.Code, rr.Body.String()
	}
	for _, u := range []tokenTestUser{f.member, f.admin} {
		f.spend(f.tenant, u.user.PublicKey, 49_999)
	}
	require.NoError(t, as.AIBudgets().Allow(t.Context(), ai.Caller{AccountID: f.tenant, UserID: f.member.user.PublicKey}, 0), "below the allowance")
	for _, u := range []tokenTestUser{f.member, f.admin} {
		f.spend(f.tenant, u.user.PublicKey, 1)
	}
	code, body := ask(f.member)
	assert.Equal(t, http.StatusTooManyRequests, code, body)
	code, body = ask(f.admin)
	assert.Equal(t, http.StatusOK, code, body)
}
