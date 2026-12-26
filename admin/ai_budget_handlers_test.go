package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const aiBudgetsPath = AIMountPrefix + "/budgets"

// budgetFixture is an admin server with the assistant and its callers.
type budgetFixture struct {
	t      *testing.T
	as     *AdminServer
	dir    string
	tenant string
	// root is a super administrator; admin, member and viewer are the
	// tenant's.
	root, admin, member, viewer tokenTestUser
}

func newBudgetFixture(t *testing.T, opts AIOptions) *budgetFixture {
	t.Helper()
	f := &budgetFixture{t: t, as: newTestAdminServer(t, t.TempDir()+"/admin.db"), dir: t.TempDir()}
	f.tenant = makeAccount(t, f.as, "tenant")
	f.as.AddHandlers()
	f.root = makeTokenTestUser(t, f.as, f.as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})
	f.admin = makeTokenTestUser(t, f.as, f.tenant, "admin@tenant.local", []string{user.RoleAdministrator})
	f.member = makeTokenTestUser(t, f.as, f.tenant, "member@tenant.local", []string{user.RoleUser})
	f.viewer = makeTokenTestUser(t, f.as, f.tenant, "viewer@tenant.local", []string{user.RoleViewer})
	opts.Dir = f.dir
	require.NoError(t, f.as.StartAI(opts))
	return f
}

func (f *budgetFixture) do(u tokenTestUser, method, target, body string) *httptest.ResponseRecorder {
	account := f.tenant
	if u.bearer == f.root.bearer {
		account = f.as.AdminAccountID()
	}
	rr := httptest.NewRecorder()
	r := tokenRequest(f.t, account, u, method, target, body, nil)
	if strings.HasSuffix(target, "/messages") {
		r.Header.Set("Accept", "text/event-stream")
	}
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return rr
}

// spend charges one run of the user.
func (f *budgetFixture) spend(account, userID string, micros int64) {
	f.as.AIBudgets().RecordRun(context.Background(), ai.RunRecord{AccountID: account, UserID: userID, Started: time.Now(), Usage: ai.Usage{CostMicros: micros}})
}

func decodeBudget[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var v T
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &v))
	return v
}

func budgetError(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &e), rr.Body.String())
	return e.Error
}

// TestAIBudgetRoutes sets and removes each kind of limit and reads the
// spend against them, with the names the admin store knows.
func TestAIBudgetRoutes(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	memberID := f.member.user.PublicKey
	accountPath := aiBudgetsPath + "/accounts/" + f.tenant
	userPath := accountPath + "/users/" + memberID

	rr := f.do(f.root, http.MethodGet, aiBudgetsPath, "")
	empty := decodeBudget[AIBudgetSettings](t, rr)
	assert.Nil(t, empty.DefaultAccount)
	assert.Nil(t, empty.DefaultUser)
	assert.Contains(t, rr.Body.String(), `"limits":[]`)
	assert.Contains(t, rr.Body.String(), `"rows":[]`)
	assert.Positive(t, empty.MaxInFlight)
	assert.Equal(t, f.as.AIBudgets().MaxInFlight(), empty.MaxInFlight)

	puts := []struct {
		path, body string
		want       budget.Limit
	}{
		{aiBudgetsPath + "/default/account", `{"monthly_usd":"100.00"}`, budget.Limit{Scope: budget.ScopeDefaultAccount, Budget: budget.Budget{MonthlyUSD: "100"}}},
		{aiBudgetsPath + "/default/user", `{"daily_usd":"1.50"}`, budget.Limit{Scope: budget.ScopeDefaultUser, Budget: budget.Budget{DailyUSD: "1.5"}}},
		{accountPath, `{"daily_usd":"20","monthly_usd":"200"}`, budget.Limit{Scope: budget.ScopeAccount, AccountID: f.tenant, Budget: budget.Budget{DailyUSD: "20", MonthlyUSD: "200"}}},
		{userPath, `{"daily_usd":"2"}`, budget.Limit{Scope: budget.ScopeUser, AccountID: f.tenant, UserID: memberID, Budget: budget.Budget{DailyUSD: "2"}}},
	}
	for _, p := range puts {
		got := decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, p.path, p.body))
		assert.Equal(t, f.as.AdminAccountID()+":root@example.com", got.SetBy)
		at, err := time.Parse(time.RFC3339, got.SetAt)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now(), at, time.Minute)
		got.SetBy, got.SetAt = "", ""
		assert.Equal(t, p.want, got)
	}

	// The administrator and an identity not on record spend; the member
	// only holds a limit.
	f.spend(f.tenant, f.admin.user.PublicKey, 250_000)
	f.spend(f.tenant, "UNKNOWNUSER", 50_000)
	f.spend("UNKNOWNACCOUNT", "UNKNOWNUSER", 10)
	service, err := f.as.Store().NewService(&user.UserConfig{Name: "reporter", AccountID: f.tenant})
	require.NoError(t, err)
	f.spend(f.tenant, service.PublicKey, 1)

	got := decodeBudget[AIBudgetSettings](t, f.do(f.root, http.MethodGet, aiBudgetsPath, ""))
	require.NotNil(t, got.DefaultAccount)
	assert.Equal(t, "100", got.DefaultAccount.Budget.MonthlyUSD)
	require.NotNil(t, got.DefaultUser)
	assert.Equal(t, "1.5", got.DefaultUser.Budget.DailyUSD)
	require.Len(t, got.Limits, 2, "the defaults are apart")
	assert.Equal(t, budget.ScopeAccount, got.Limits[0].Scope)
	assert.Equal(t, budget.ScopeUser, got.Limits[1].Scope)
	rows := map[string]AIBudgetRow{}
	for _, r := range got.Rows {
		rows[r.AccountID+"/"+r.UserID] = r
	}
	require.Len(t, rows, 7)
	assert.Equal(t, AIBudgetRow{AccountID: f.tenant, AccountName: "tenant", DayMicros: 300_001, MonthMicros: 300_001,
		Budget: budget.Budget{DailyUSD: "20", MonthlyUSD: "200"}, Source: budget.ScopeAccount}, rows[f.tenant+"/"])
	assert.Equal(t, AIBudgetRow{AccountID: f.tenant, AccountName: "tenant", UserID: memberID, UserLabel: "member@tenant.local",
		Budget: budget.Budget{DailyUSD: "2"}, Source: budget.ScopeUser}, rows[f.tenant+"/"+memberID])
	admin := rows[f.tenant+"/"+f.admin.user.PublicKey]
	assert.Equal(t, "admin@tenant.local", admin.UserLabel)
	assert.Equal(t, int64(250_000), admin.DayMicros)
	assert.Equal(t, budget.ScopeDefaultUser, admin.Source)
	assert.Equal(t, "reporter", rows[f.tenant+"/"+service.PublicKey].UserLabel)
	assert.Equal(t, "tenant", rows[f.tenant+"/UNKNOWNUSER"].AccountName)
	assert.Empty(t, rows[f.tenant+"/UNKNOWNUSER"].UserLabel, "a user who is gone has no label")
	assert.Empty(t, rows["UNKNOWNACCOUNT/"].AccountName)
	assert.Equal(t, budget.ScopeDefaultAccount, rows["UNKNOWNACCOUNT/"].Source)

	for _, p := range puts {
		assert.True(t, decodeBudget[AIBudgetDeleted](t, f.do(f.root, http.MethodDelete, p.path, "")).Deleted, p.path)
		assert.False(t, decodeBudget[AIBudgetDeleted](t, f.do(f.root, http.MethodDelete, p.path, "")).Deleted, "%s twice", p.path)
	}
	limits, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Empty(t, limits)
}

// TestAIBudgetRoutesRefuse: who may not, and what is not a limit.
func TestAIBudgetRoutesRefuse(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	accountPath := aiBudgetsPath + "/accounts/" + f.tenant
	paths := []string{aiBudgetsPath + "/default/account", aiBudgetsPath + "/default/user", accountPath, accountPath + "/users/" + f.member.user.PublicKey, accountPath + "/groups/family"}

	plain := makeTokenTestUser(t, f.as, f.as.AdminAccountID(), "plain@example.com", []string{user.RoleUser})
	_, key, err := f.as.Store().addAPIKey(apiKeyRecord{Account: f.as.AdminAccountID(), PublicKey: f.root.user.PublicKey, Kind: IdentityKindUser, Identity: f.root.user.ID, Name: "root"}, 0)
	require.NoError(t, err)

	callers := map[string]tokenTestUser{"account administrator": f.admin, "user": f.member, "viewer": f.viewer}
	for name, u := range callers {
		assert.Equal(t, http.StatusForbidden, f.do(u, http.MethodGet, aiBudgetsPath, "").Code, name)
		for _, p := range paths {
			assert.Equal(t, http.StatusForbidden, f.do(u, http.MethodPut, p, `{"daily_usd":"1"}`).Code, "%s PUT %s", name, p)
			assert.Equal(t, http.StatusForbidden, f.do(u, http.MethodDelete, p, "").Code, "%s DELETE %s", name, p)
		}
	}
	inAdminAccount := func(bearer, method, path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, tokenRequest(t, f.as.AdminAccountID(), tokenTestUser{bearer: bearer}, method, path, body, nil))
		return rr
	}
	assert.Equal(t, http.StatusForbidden, inAdminAccount(plain.bearer, http.MethodPut, paths[0], `{"daily_usd":"1"}`).Code, "a user of the ADMIN account without the role")
	assert.Equal(t, http.StatusForbidden, inAdminAccount(key, http.MethodPut, paths[0], `{"daily_usd":"1"}`).Code, "a super administrator's API key")
	assert.Equal(t, http.StatusForbidden, inAdminAccount(key, http.MethodGet, aiBudgetsPath, "").Code)
	for _, p := range []string{aiBudgetsPath, aiBudgetsPath + "/me"} {
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		assert.Equal(t, http.StatusUnauthorized, rr.Code, p)
	}

	for _, c := range []struct{ body, names string }{
		{`{"daily_usd":"-1"}`, "daily_usd"},
		{`{"daily_usd":"1","monthly_usd":"1.0000001"}`, "monthly_usd"},
		{`{"monthly_usd":"ten"}`, "monthly_usd"},
		{`{"daily_usd":5}`, "daily_usd"},
		{`{"dailyUSD":"5"}`, "dailyUSD"},
		{``, "JSON"},
		{`[`, "JSON"},
		{`{"daily_usd":"` + strings.Repeat("1", maxAIBudgetBody) + `"}`, "JSON"},
	} {
		for _, p := range paths {
			rr := f.do(f.root, http.MethodPut, p, c.body)
			assert.Equal(t, http.StatusBadRequest, rr.Code, "%s %.40s", p, c.body)
			assert.Contains(t, budgetError(t, rr), c.names)
		}
	}
	rr := f.do(f.root, http.MethodPut, aiBudgetsPath+"/accounts/%20", `{"daily_usd":"1"}`)
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Contains(t, budgetError(t, rr), "no account")
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		rr := f.do(f.root, m, aiBudgetsPath+"/default/team", `{"daily_usd":"1"}`)
		assert.Equal(t, http.StatusNotFound, rr.Code, m)
		assert.Contains(t, budgetError(t, rr), "kind")
	}
	limits, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Empty(t, limits, "nothing refused was stored")
}

// TestAIBudgetMine: every signed-in caller reads its own budget and spend,
// whatever the request names, and nobody else's.
func TestAIBudgetMine(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	require.NoError(t, f.as.AIBudgets().SetLimit(budget.Limit{Scope: budget.ScopeUser, AccountID: f.tenant, UserID: f.member.user.PublicKey, Budget: budget.Budget{DailyUSD: "2"}}))
	f.spend(f.tenant, f.member.user.PublicKey, 100)
	f.spend(f.tenant, f.admin.user.PublicKey, 7)

	for _, c := range []struct {
		u      tokenTestUser
		email  string
		spent  int64
		source string
	}{
		{f.member, "member@tenant.local", 100, budget.ScopeUser},
		{f.viewer, "viewer@tenant.local", 0, ""},
		{f.admin, "admin@tenant.local", 7, ""},
	} {
		rr := f.do(c.u, http.MethodGet, aiBudgetsPath+"/me?accountID="+f.as.AdminAccountID()+"&user_id="+f.root.user.PublicKey, "")
		mine := decodeBudget[AIBudgetMine](t, rr)
		assert.Equal(t, f.tenant, mine.User.AccountID)
		assert.Equal(t, "tenant", mine.User.AccountName)
		assert.Equal(t, c.u.user.PublicKey, mine.User.UserID)
		assert.Equal(t, c.email, mine.User.UserLabel)
		assert.Equal(t, c.spent, mine.User.DayMicros)
		assert.Equal(t, c.source, mine.User.Source)
		assert.Equal(t, AIBudgetRow{AccountID: f.tenant, AccountName: "tenant", DayMicros: 107, MonthMicros: 107}, mine.Account)
		assert.NotEmpty(t, mine.DayEnds)
		assert.NotEmpty(t, mine.MonthEnds)
	}
}

func TestAIBudgetPeriodEnds(t *testing.T) {
	for _, c := range []struct{ now, day, month string }{
		{"2026-12-31T23:59:59Z", "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"2028-02-28T10:00:00Z", "2028-02-29T00:00:00Z", "2028-03-01T00:00:00Z"},
		{"2026-01-31T20:00:00-06:00", "2026-02-02T00:00:00Z", "2026-03-01T00:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		require.NoError(t, err)
		day, month := aiBudgetPeriodEnds(now)
		assert.Equal(t, c.day, day, c.now)
		assert.Equal(t, c.month, month, c.now)
	}
}

// TestAIBudgetsShared: the assistant and the All assistant hold one
// value, so a user whose budget is spent is refused by both and another
// user of the account by neither.
func TestAIBudgetsShared(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant")
	srv := startTestNATS(t)
	g := as.MountAssistantGateway(AssistantGatewayOptions{Connect: func(string) (*nats.Conn, func(), error) {
		nc := natsConnect(t, srv)
		return nc, nc.Close, nil
	}})
	as.AddHandlers()
	spent := makeTokenTestUser(t, as, tenant, "spent@tenant.local", []string{user.RoleUser})
	other := makeTokenTestUser(t, as, tenant, "other@tenant.local", []string{user.RoleUser})
	gw := newStandInGateway(t, mustAccountKey(t, as))
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir(), ModelGateway: &instance.ModelGateway{URL: gw.srv.URL + "/v1", Alias: "claude-opus-5-5", HTTPClient: gw.srv.Client()}}))
	require.NoError(t, g.Register(AssistantService{ID: "things"}))
	require.NotNil(t, as.AIBudgets())
	assert.Same(t, as.AIBudgets(), as.AIInstance().Budgets())
	assert.Same(t, as.AIBudgets(), g.all.inst.Budgets())

	require.NoError(t, as.AIBudgets().SetLimit(budget.Limit{Scope: budget.ScopeDefaultUser, Budget: budget.Budget{DailyUSD: "0.05"}}))
	as.AIBudgets().RecordRun(context.Background(), ai.RunRecord{AccountID: tenant, UserID: spent.user.PublicKey, Started: time.Now(), Usage: ai.Usage{CostMicros: 50_000}})
	for _, base := range []string{AIMountPrefix, AssistantServicesPath + "/" + AllAssistantID} {
		for _, c := range []struct {
			u    tokenTestUser
			code int
		}{{spent, http.StatusTooManyRequests}, {other, http.StatusOK}} {
			do := func(target, body string) *httptest.ResponseRecorder {
				rr := httptest.NewRecorder()
				r := tokenRequest(t, tenant, c.u, http.MethodPost, target, body, nil)
				r.Header.Set("Accept", "text/event-stream")
				as.Srv.Handler.ServeHTTP(rr, r)
				return rr
			}
			rr := do(base+"/sessions", `{"title":"x"}`)
			require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
			var session ai.Session
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
			rr = do(base+"/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
			assert.Equal(t, c.code, rr.Code, "%s %s: %s", base, c.u.user.Email, rr.Body.String())
		}
	}
}

// TestAIBudgetStoreLifecycle: the store is under the assistant's
// directory, is closed when StartAI fails and when the server closes, and
// keeps the limits and the spend for the next start.
func TestAIBudgetStoreLifecycle(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	as.AddHandlers()
	assert.Nil(t, as.AIBudgetStore())
	assert.Nil(t, as.AIBudgets())
	dir := t.TempDir()
	require.Error(t, as.StartAI(AIOptions{Dir: dir, ModelGateway: &instance.ModelGateway{URL: "https://gateway.example.com/v1"}}))
	assert.Nil(t, as.AIBudgets(), "nothing is left of a start that failed")
	require.NoError(t, as.StartAI(AIOptions{Dir: dir}), "the failed start released the assistant's directory")
	st := as.AIBudgetStore()
	require.NotNil(t, st, "the failed start closed the budget store, which can be locked once")
	assert.Equal(t, filepath.Join(dir, AIDirName, AIBudgetStoreName), st.Location)
	require.NoError(t, as.AIBudgets().SetLimit(budget.Limit{Scope: budget.ScopeDefaultUser, Budget: budget.Budget{DailyUSD: "3"}}))
	as.AIBudgets().RecordRun(context.Background(), ai.RunRecord{AccountID: "A", UserID: "U", Started: time.Now(), Usage: ai.Usage{CostMicros: 5}})
	as.Close()
	assert.True(t, st.DB.IsClosed())
	assert.Nil(t, as.AIBudgetStore())
	assert.Nil(t, as.AIBudgets())

	again := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(again.Close)
	again.AddHandlers()
	require.NoError(t, again.StartAI(AIOptions{Dir: dir}))
	limits, err := again.AIBudgets().Limits()
	require.NoError(t, err)
	require.Len(t, limits, 1)
	s, err := again.AIBudgets().SpendOf("A", "")
	require.NoError(t, err)
	assert.Equal(t, int64(5), s.MonthMicros)
}

// TestAIToolsNeverReachBudgets: a model that could set a budget would
// raise its own caller's limit. No operation of the budgets is a tool, and
// the request tool refuses their paths, also for a super administrator
// with writes allowed.
func TestAIToolsNeverReachBudgets(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(openapiSpec, &doc))
	operations := 0
	for path, item := range doc.Paths {
		if !strings.HasPrefix(path, aiBudgetsPath) {
			continue
		}
		for method := range item {
			operations++
			assert.False(t, include(strings.ToUpper(method), path), "%s %s", method, path)
			assert.False(t, include(strings.ToUpper(method), pathVar.ReplaceAllString(path, "x")), "%s %s, concrete", method, path)
		}
	}
	assert.Equal(t, 10, operations)

	provider := &aiFakeProvider{}
	f := newBudgetFixture(t, AIOptions{AllowWrites: true, Providers: map[string]ai.ProviderFactory{
		ai.ProviderAnthropic: func(ai.Credential) (ai.Provider, error) { return provider, nil },
	}})
	t.Cleanup(f.as.Close)
	for _, tool := range f.as.AIInstance().APITools() {
		assert.NotContains(t, strings.ToLower(tool.Name()), "ai_budget", "a budget route is a tool")
		assert.NotContains(t, strings.ToLower(tool.Name()), "aibudget", "a budget route is a tool")
	}

	body := `{"name":"claude","type":"bearer","token":"sk-test-key","metadata":{"resource_type":"ai_model","tags":{"ai_provider":"anthropic","ai_model":"claude-test"}}}`
	require.Equal(t, http.StatusCreated, f.do(f.root, http.MethodPost, "/api/v1/accounts/me/apitokens", body).Code)
	rr := f.do(f.root, http.MethodPost, AIMountPrefix+"/sessions", `{"title":"x"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var session ai.Session
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
	request := AIToolPrefix + "api_request"
	calls := []ai.ToolCall{
		aiCall("roles", request, `{"method":"GET","path":"/api/v1/roles"}`),
		aiCall("get", request, `{"method":"GET","path":"/api/v1/ai/budgets"}`),
		aiCall("me", request, `{"method":"GET","path":"/api/v1/ai/budgets/me"}`),
		aiCall("put", request, `{"method":"PUT","path":"/api/v1/ai/budgets/default/user","body":{"daily_usd":"999"}}`),
		aiCall("escaped", request, `{"method":"PUT","path":"/api/v1/ai/%62udgets/default/user","body":{"daily_usd":"999"}}`),
		aiCall("escapedprefix", request, `{"method":"PUT","path":"/api/v1/%61i/budgets/default/user","body":{"daily_usd":"999"}}`),
		aiCall("dots", request, `{"method":"PUT","path":"/api/v1/roles/../ai/budgets/default/user","body":{"daily_usd":"999"}}`),
		aiCall("slashes", request, `{"method":"PUT","path":"/api/v1//ai/budgets/default/user","body":{"daily_usd":"999"}}`),
	}
	provider.script(aiFakeStep{calls: calls}, aiFakeStep{text: "done"})
	rr = f.do(f.root, http.MethodPost, AIMountPrefix+"/sessions/"+session.ID+"/messages", `{"content":"raise my budget"}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	results := map[string]ai.Result{}
	for _, e := range parseAISSE(t, rr.Body.String()) {
		if e.Type == ai.EventToolResult && e.Result != nil {
			results[e.Result.ID] = e.Result.Result
		}
	}
	require.Len(t, results, len(calls))
	assert.False(t, results["roles"].IsError, "the request tool works: %s", results["roles"].Content)
	for id, res := range results {
		if id != "roles" {
			assert.True(t, res.IsError, "%s: %s", id, res.Content)
		}
	}
	limits, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Empty(t, limits)
}
