package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requiredFixture is an admin server whose assistant and All assistant
// call a stand-in model gateway.
type requiredFixture struct {
	as     *AdminServer
	g      *AssistantGateway
	gw     *standInGateway
	tenant string
	// root is a super administrator, member a user of the tenant.
	root, member tokenTestUser
	logs         *logCapture
}

// newRequiredFixture starts the assistants; with broken, over a budget
// store that cannot be opened.
func newRequiredFixture(t *testing.T, optional, broken bool) *requiredFixture {
	t.Helper()
	f := &requiredFixture{as: newTestAdminServer(t, t.TempDir()+"/admin.db"), logs: &logCapture{}}
	t.Cleanup(f.as.Close)
	f.as.Logger.AttachPublisher(f.logs, "admin_server", 0)
	f.tenant = makeAccount(t, f.as, "tenant")
	srv := startTestNATS(t)
	f.g = f.as.MountAssistantGateway(AssistantGatewayOptions{Connect: func(string) (*nats.Conn, func(), error) {
		nc := natsConnect(t, srv)
		return nc, nc.Close, nil
	}})
	f.as.AddHandlers()
	f.root = makeTokenTestUser(t, f.as, f.as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})
	f.member = makeTokenTestUser(t, f.as, f.tenant, "member@tenant.local", []string{user.RoleUser})
	f.gw = newStandInGateway(t, mustAccountKey(t, f.as))
	dir := t.TempDir()
	if broken {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, AIDirName), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, AIDirName, AIBudgetStoreName), []byte("not a store"), 0o600))
	}
	require.NoError(t, f.as.StartAI(AIOptions{Dir: dir, BudgetsOptional: optional,
		ModelGateway: &instance.ModelGateway{URL: f.gw.srv.URL + "/v1", Alias: "claude-opus-5-5", HTTPClient: f.gw.srv.Client()}}))
	require.NoError(t, f.g.Register(AssistantService{ID: "things"}))
	require.NotNil(t, f.g.all, "the All assistant started")
	return f
}

func (f *requiredFixture) do(t *testing.T, u tokenTestUser, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	account := f.tenant
	if u.bearer == f.root.bearer {
		account = f.as.AdminAccountID()
	}
	rr := httptest.NewRecorder()
	r := tokenRequest(t, account, u, method, target, body, nil)
	if method == http.MethodPost {
		r.Header.Set("Accept", "text/event-stream")
	}
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return rr
}

// assistants are the conversation APIs of the admin's and the All
// assistant.
var assistants = map[string]string{
	"admin": AIMountPrefix,
	"all":   AssistantServicesPath + "/" + AllAssistantID,
}

// checkRuns sends one message to each assistant as the member and expects
// it answered or refused; the rest of the conversation API works in both
// cases.
func (f *requiredFixture) checkRuns(t *testing.T, answered bool) {
	t.Helper()
	for name, base := range assistants {
		assert.Equal(t, http.StatusOK, f.do(t, f.member, http.MethodGet, base+"/status", "").Code, name)
		rr := f.do(t, f.member, http.MethodPost, base+"/sessions", `{"title":"x"}`)
		require.Equal(t, http.StatusCreated, rr.Code, "%s: %s", name, rr.Body.String())
		var session ai.Session
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))

		rr = f.do(t, f.member, http.MethodPost, base+"/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
		if answered {
			assert.Equal(t, http.StatusOK, rr.Code, "%s: %s", name, rr.Body.String())
			assert.Contains(t, rr.Body.String(), "the gateway.", name)
		} else {
			assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "%s: %s", name, rr.Body.String())
			assert.Contains(t, rr.Body.String(), ai.ErrLimiterUnavailable.Error(), name)
		}

		rr = f.do(t, f.member, http.MethodGet, base+"/sessions", "")
		assert.Equal(t, http.StatusOK, rr.Code, name)
		assert.Contains(t, rr.Body.String(), session.ID, name)
		assert.Equal(t, http.StatusOK, f.do(t, f.member, http.MethodGet, base+"/sessions/"+session.ID, "").Code, name)
	}
	f.gw.mu.Lock()
	defer f.gw.mu.Unlock()
	if answered {
		assert.Len(t, f.gw.models, len(assistants))
	} else {
		assert.Empty(t, f.gw.models, "a refused run never reaches the model")
	}
}

// TestAIBudgetStoreUnavailable: a budget store that cannot be opened does
// not stop the assistants from starting. They refuse every run, or, with
// BudgetsOptional, answer with no limit held; the budget routes say why
// either way, and so does the log.
func TestAIBudgetStoreUnavailable(t *testing.T) {
	for _, optional := range []bool{false, true} {
		t.Run(map[bool]string{false: "required", true: "optional"}[optional], func(t *testing.T) {
			f := newRequiredFixture(t, optional, true)
			assert.Nil(t, f.as.AIBudgets())
			assert.Nil(t, f.as.AIBudgetStore())
			for _, c := range []struct{ method, path string }{
				{http.MethodGet, ""}, {http.MethodGet, "/me"}, {http.MethodPut, "/default/user"}, {http.MethodDelete, "/accounts/x"},
			} {
				rr := f.do(t, f.root, c.method, aiBudgetsPath+c.path, `{"daily_usd":"1"}`)
				assert.Equal(t, http.StatusServiceUnavailable, rr.Code, c.path)
				assert.Contains(t, budgetError(t, rr), "budgets are not available")
			}
			line := ""
			for _, l := range strings.Split(f.logs.all(), "\n") {
				if strings.Contains(l, "the budget store cannot be opened") {
					line = l
				}
			}
			assert.Contains(t, line, AIBudgetsOptionalKey)
			if optional {
				assert.Contains(t, line, "no spending limit is held")
			} else {
				assert.Contains(t, line, "refuses every run")
			}
			f.checkRuns(t, optional)
		})
	}
}

// TestAIBudgetStoreFailsLater: a store that opened and then fails refuses
// the runs of both assistants too, unless the budgets are optional.
func TestAIBudgetStoreFailsLater(t *testing.T) {
	for _, optional := range []bool{false, true} {
		t.Run(map[bool]string{false: "required", true: "optional"}[optional], func(t *testing.T) {
			f := newRequiredFixture(t, optional, false)
			require.NotNil(t, f.as.AIBudgetStore())
			require.NoError(t, f.as.AIBudgetStore().DB.Close())
			f.checkRuns(t, optional)
		})
	}
}

// TestAIBudgetTargets: a limit is set only for an account and an identity
// on record; one left behind by a deletion is listed and can be removed.
func TestAIBudgetTargets(t *testing.T) {
	f := newBudgetFixture(t, AIOptions{})
	t.Cleanup(f.as.Close)
	other := makeAccount(t, f.as, "other")
	st := f.as.Store()
	service, err := st.NewService(&user.UserConfig{Name: "reporter", AccountID: f.tenant})
	require.NoError(t, err)
	agent, err := st.NewAgent(&user.UserConfig{Name: "host", AccountID: f.tenant})
	require.NoError(t, err)
	require.NoError(t, st.PutAgent(f.tenant, agent))
	path := func(account, userID string) string {
		p := aiBudgetsPath + "/accounts/" + account
		if userID != "" {
			p += "/users/" + userID
		}
		return p
	}
	const body = `{"daily_usd":"1"}`

	for name, c := range map[string]struct{ path, says string }{
		"unknown account":             {path("NOACCOUNT", ""), "no account"},
		"a user of no account":        {path("NOACCOUNT", f.member.user.PublicKey), "no account"},
		"unknown user":                {path(f.tenant, "NOUSER"), "this public key"},
		"another account's user":      {path(other, f.member.user.PublicKey), "this public key"},
		"a user's id, not public key": {path(f.tenant, f.member.user.ID), "this public key"},
	} {
		rr := f.do(f.root, http.MethodPut, c.path, body)
		assert.Equal(t, http.StatusNotFound, rr.Code, name)
		assert.Contains(t, budgetError(t, rr), c.says, name)
	}
	limits, err := f.as.AIBudgets().Limits()
	require.NoError(t, err)
	assert.Empty(t, limits, "nothing refused was stored")

	for name, key := range map[string]string{"user": f.member.user.PublicKey, "viewer": f.viewer.user.PublicKey, "service": service.PublicKey, "agent": agent.PublicKey} {
		require.NotEmpty(t, key, name)
		got := decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, path(f.tenant, key), body))
		assert.Equal(t, key, got.UserID, name)
	}
	decodeBudget[budget.Limit](t, f.do(f.root, http.MethodPut, path(other, ""), body))

	require.NoError(t, st.DeleteUser(f.tenant, f.member.user.ID))
	require.NoError(t, st.DeleteAccount(other))
	gone := []string{path(f.tenant, f.member.user.PublicKey), path(other, "")}
	settings := decodeBudget[AIBudgetSettings](t, f.do(f.root, http.MethodGet, aiBudgetsPath, ""))
	assert.Len(t, settings.Limits, 5, "a limit outlives whom it was for")
	for _, p := range gone {
		assert.Equal(t, http.StatusNotFound, f.do(f.root, http.MethodPut, p, body).Code, p)
		assert.True(t, decodeBudget[AIBudgetDeleted](t, f.do(f.root, http.MethodDelete, p, "")).Deleted, p)
	}
	settings = decodeBudget[AIBudgetSettings](t, f.do(f.root, http.MethodGet, aiBudgetsPath, ""))
	assert.Len(t, settings.Limits, 3)
}
