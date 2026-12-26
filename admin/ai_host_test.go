package admin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAIHostOptions: what a product's own instance gets of the admin's
// assistant in each state.
func TestAIHostOptions(t *testing.T) {
	newServer := func(t *testing.T) *AdminServer {
		as := newTestAdminServer(t, t.TempDir()+"/admin.db")
		t.Cleanup(as.Close)
		as.AddHandlers()
		return as
	}
	own := &instance.ModelGateway{URL: "https://own.example.com/v1", Alias: "own"}

	t.Run("before the start and after one that failed", func(t *testing.T) {
		as := newServer(t)
		for range 2 {
			got := as.AIHostOptions(instance.Options{Name: "things", ModelGateway: own})
			assert.Equal(t, "things", got.Name)
			assert.Same(t, own, got.ModelGateway)
			assert.Nil(t, got.Budgets)
			assert.False(t, got.BudgetsRequired)
			require.Error(t, as.StartAI(AIOptions{}))
		}
	})

	t.Run("no gateway", func(t *testing.T) {
		as := newServer(t)
		require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir()}))
		got := as.AIHostOptions(instance.Options{ModelGateway: own})
		assert.Same(t, own, got.ModelGateway, "the admin has none to give")
		assert.Same(t, as.AIBudgets(), got.Budgets)
		assert.True(t, got.BudgetsRequired)
	})

	t.Run("a model gateway, budgets optional", func(t *testing.T) {
		as := newServer(t)
		only := func(accountID string) bool { return accountID == "A" }
		given := &instance.ModelGateway{URL: "https://gateway.example.com/v1", Alias: "claude", Accounts: only}
		require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir(), ModelGateway: given, BudgetsOptional: true}))
		got := as.AIHostOptions(instance.Options{ModelGateway: own, BudgetsRequired: true})
		require.NotNil(t, got.ModelGateway)
		assert.NotSame(t, given, got.ModelGateway)
		assert.Equal(t, given.URL, got.ModelGateway.URL)
		assert.True(t, got.ModelGateway.Accounts("A"), "as the host set it")
		assert.False(t, got.ModelGateway.Accounts("B"))
		assert.Nil(t, given.Token)
		require.NotNil(t, got.ModelGateway.Token, "the admin's identity")
		token, err := got.ModelGateway.Token(t.Context())
		require.NoError(t, err)
		assert.NotEmpty(t, token)
		assert.Same(t, as.AIBudgets(), got.Budgets)
		assert.False(t, got.BudgetsRequired)
	})

	t.Run("a budget store that did not open", func(t *testing.T) {
		for _, optional := range []bool{false, true} {
			as := newServer(t)
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, AIDirName), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, AIDirName, AIBudgetStoreName), []byte("not a store"), 0o600))
			require.NoError(t, as.StartAI(AIOptions{Dir: dir, BudgetsOptional: optional}))
			got := as.AIHostOptions(instance.Options{})
			assert.Nil(t, got.Budgets)
			assert.Equal(t, !optional, got.BudgetsRequired)
		}
	})
}

// TestAIHostOptionsRunASecondInstance: a service assistant beside the
// admin's calls the same remote gateway for the same accounts, and the two
// hold one user to one budget.
func TestAIHostOptionsRunASecondInstance(t *testing.T) {
	const alias = "claude-opus-5-5"
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	house, other := makeAccount(t, as, "the house"), makeAccount(t, as, "other")
	as.AddHandlers()
	member := makeTokenTestUser(t, as, house, "member@tenant.local", []string{user.RoleUser})
	setAIGroups(t, as, house, member, "family")
	gw := newKeyedStandInGateway(t, remoteTestKey, instance.GatewayAlias{Name: alias, Type: instance.GatewayMessages})
	rg, err := AIRemoteGateway(remoteConfig(t, gw, mapConfig{AIGatewayAccountsKey: "the house"}), nil)
	require.NoError(t, err)
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg}))

	o := as.AIHostOptions(instance.Options{Name: "things_service", Dir: t.TempDir(), Credentials: ai.StaticCredentials{}, Logger: as.Logger})
	require.NotNil(t, o.ModelGateway)
	assert.NotSame(t, as.AIHostOptions(instance.Options{}).ModelGateway, o.ModelGateway, "a value of its own")
	assert.True(t, o.ModelGateway.Remote)
	assert.True(t, o.ModelGateway.Accounts(house))
	assert.False(t, o.ModelGateway.Accounts(other))
	inst, err := instance.New(o)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inst.Close() })
	assert.Same(t, as.AIBudgets(), inst.Budgets())

	require.NoError(t, as.AIBudgets().SetLimit(budget.Limit{Scope: budget.ScopeGroup, AccountID: house, Group: "family", Budget: budget.Budget{DailyUSD: "0.05"}}))
	ask := func(accountID, userID string) error {
		_, err := inst.Service().Turn(t.Context(), ai.Caller{AccountID: accountID, UserID: userID}, ai.TurnRequest{Prompt: "hello"})
		return err
	}
	key := member.user.PublicKey
	require.NoError(t, ask(house, key))
	require.Error(t, ask(other, "SOMEONE"), "the gateway is not offered to that account")
	gw.mu.Lock()
	assert.Equal(t, []string{remoteTestKey}, gw.bearers)
	gw.mu.Unlock()

	// Spent at the admin's assistant, refused at the service's.
	as.AIBudgets().RecordRun(context.Background(), ai.RunRecord{AccountID: house, UserID: key, Started: time.Now(), Usage: ai.Usage{CostMicros: 50_000}})
	var limit *ai.LimitError
	require.ErrorAs(t, ask(house, key), &limit)
	assert.Equal(t, ai.LimitScopeUser, limit.Scope)
}
