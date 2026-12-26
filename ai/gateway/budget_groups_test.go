package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests hold, on the assistant and the gateway of
// budget_assistant_test.go, the allowance of a group's members
// (budget.ScopeGroup) and the accounts a gateway is offered to
// (instance.ModelGateway.Accounts).

// groupsCost is what one answer of the alias "smart" costs, in millionths;
// the limits of these tests are multiples of it.
const groupsCost = 100

// userGroups is a host's record of its users' groups.
type userGroups struct {
	mu sync.Mutex
	of map[[2]string][]string
}

func (g *userGroups) set(account, user string, groups ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.of == nil {
		g.of = map[[2]string][]string{}
	}
	g.of[[2]string{account, user}] = groups
}

func (g *userGroups) get(account, user string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.of[[2]string{account, user}]), nil
}

// newGroupsAssistant is a budgetAssistant whose budgets read the users'
// groups from the userGroups it answers.
func newGroupsAssistant(t *testing.T, o budgetAssistantOptions) (*budgetAssistant, *userGroups) {
	t.Helper()
	groups := &userGroups{}
	more := o.instance
	o.instance = func(b *budgetAssistant, opts *instance.Options) {
		var err error
		b.budgets, err = budget.New(budget.Options{Store: b.store, Groups: groups.get})
		require.NoError(t, err)
		opts.Budgets = b.budgets
		if more != nil {
			more(b, opts)
		}
	}
	return newBudgetAssistant(t, o), groups
}

// groupsBudget is a budget of whole answers of "smart"; zero is no amount.
func groupsBudget(daily, monthly int64) budget.Budget {
	var out budget.Budget
	if daily > 0 {
		out.DailyUSD = budget.FormatUSD(daily * groupsCost)
	}
	if monthly > 0 {
		out.MonthlyUSD = budget.FormatUSD(monthly * groupsCost)
	}
	return out
}

func (b *budgetAssistant) groupLimit(t *testing.T, account, group string, amount budget.Budget) {
	t.Helper()
	require.NoError(t, b.budgets.SetLimit(budget.Limit{Scope: budget.ScopeGroup, AccountID: account, Group: group, Budget: amount}))
}

// groupsRefusal is the refusal of a user's own budget of whole answers.
func groupsRefusal(period string, answers int64) ai.LimitError {
	return ai.LimitError{Scope: ai.LimitScopeUser, Period: period, LimitMicros: answers * groupsCost}
}

// spendAnswers has a user of account A answered n times on "smart".
func (b *budgetAssistant) spendAnswers(t *testing.T, user, session string, n int64) {
	t.Helper()
	before := b.spend(t, budgetAcctA, user).DayMicros
	for range n {
		text, stop, _ := b.answered(t, budgetAcctA, user, session)
		require.Equal(t, "from messages", text)
		require.Equal(t, "end_turn", stop)
	}
	require.Equal(t, budgetSpend(budgetAcctA, user, before+n*groupsCost), b.spend(t, budgetAcctA, user))
}

// Claim 1: a member is refused once their own spend has reached the
// group's allowance; a user in no group, with the same spend, is answered.
func TestBudgetGroupsMemberIsHeld(t *testing.T) {
	b, groups := newGroupsAssistant(t, budgetAssistantOptions{})
	groups.set(budgetAcctA, budgetUser1, "family")
	b.groupLimit(t, budgetAcctA, "family", groupsBudget(2, 0))
	s1, s2 := b.session(t, budgetAcctA, budgetUser1, "smart"), b.session(t, budgetAcctA, budgetUser2, "smart")

	b.spendAnswers(t, budgetUser1, s1, 2)
	b.spendAnswers(t, budgetUser2, s2, 2)
	b.refused(t, budgetAcctA, budgetUser1, s1, groupsRefusal(ai.LimitPeriodDay, 2))
	b.spendAnswers(t, budgetUser2, s2, 1)
}

// Claim 2: the allowance is each member's, not a pool.
func TestBudgetGroupsAllowanceIsNoPool(t *testing.T) {
	b, groups := newGroupsAssistant(t, budgetAssistantOptions{})
	groups.set(budgetAcctA, budgetUser1, "family")
	groups.set(budgetAcctA, budgetUser2, "family")
	b.groupLimit(t, budgetAcctA, "family", groupsBudget(2, 0))
	s1, s2 := b.session(t, budgetAcctA, budgetUser1, "smart"), b.session(t, budgetAcctA, budgetUser2, "smart")

	b.spendAnswers(t, budgetUser1, s1, 2)
	b.refused(t, budgetAcctA, budgetUser1, s1, groupsRefusal(ai.LimitPeriodDay, 2))

	// Together they are at the amount before the first of these and above
	// it before the second.
	b.spendAnswers(t, budgetUser2, s2, 2)
	b.refused(t, budgetAcctA, budgetUser2, s2, groupsRefusal(ai.LimitPeriodDay, 2))
}

// groupsHeld is a budget case of user 1: the answers they get, and the
// refusal after them (its Scope empty: none, one answer more is given).
type groupsHeld struct {
	name    string
	limits  map[string]budget.Budget
	own     *budget.Budget
	answers int64
	want    ai.LimitError
}

// run drives the case with the user's groups in both orders, beside a
// default for users that would refuse after one answer.
func (c groupsHeld) run(t *testing.T) {
	names := make([]string, 0, len(c.limits))
	for name := range c.limits {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, order := range []string{"sorted", "reversed"} {
		if order == "reversed" {
			if len(names) < 2 {
				return
			}
			slices.Reverse(names)
		}
		t.Run(c.name+"/"+order, func(t *testing.T) {
			b, groups := newGroupsAssistant(t, budgetAssistantOptions{})
			groups.set(budgetAcctA, budgetUser1, names...)
			b.limit(t, budget.ScopeDefaultUser, "", "", groupsBudget(1, 0))
			for name, amount := range c.limits {
				b.groupLimit(t, budgetAcctA, name, amount)
			}
			if c.own != nil {
				b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, *c.own)
			}
			session := b.session(t, budgetAcctA, budgetUser1, "smart")
			b.spendAnswers(t, budgetUser1, session, c.answers)
			if c.want.Scope == "" {
				b.spendAnswers(t, budgetUser1, session, 1)
				return
			}
			b.refused(t, budgetAcctA, budgetUser1, session, c.want)
		})
	}
}

// Claim 3: a user in two groups gets the more generous allowance, whole.
func TestBudgetGroupsMostGenerous(t *testing.T) {
	day, month := ai.LimitPeriodDay, ai.LimitPeriodMonth
	type limits = map[string]budget.Budget
	for _, c := range []groupsHeld{
		{name: "larger daily amount, first name", limits: limits{"a": groupsBudget(3, 0), "b": groupsBudget(2, 0)}, answers: 3, want: groupsRefusal(day, 3)},
		{name: "larger daily amount, last name", limits: limits{"a": groupsBudget(2, 0), "b": groupsBudget(3, 0)}, answers: 3, want: groupsRefusal(day, 3)},
		{name: "no amount exempts, first name", limits: limits{"a": groupsBudget(0, 0), "b": groupsBudget(2, 0)}, answers: 3},
		{name: "no amount exempts, last name", limits: limits{"a": groupsBudget(2, 2), "b": groupsBudget(0, 0)}, answers: 3},
		{name: "no daily amount is the largest", limits: limits{"a": groupsBudget(2, 0), "b": groupsBudget(0, 3)}, answers: 3, want: groupsRefusal(month, 3)},
		{name: "the same daily amount, larger monthly", limits: limits{"a": groupsBudget(4, 2), "b": groupsBudget(4, 3)}, answers: 3, want: groupsRefusal(month, 3)},
		// The daily amount decides, and its limit's monthly amount comes
		// with it, though the other group has none.
		{name: "taken whole", limits: limits{"a": groupsBudget(4, 2), "b": groupsBudget(3, 0)}, answers: 2, want: groupsRefusal(month, 2)},
	} {
		c.run(t)
	}
}

// Claim 4: a user's own limit beats the group's, tighter or looser.
func TestBudgetGroupsOwnLimitWins(t *testing.T) {
	own := func(daily, monthly int64) *budget.Budget {
		amount := groupsBudget(daily, monthly)
		return &amount
	}
	family := func(daily int64) map[string]budget.Budget {
		return map[string]budget.Budget{"family": groupsBudget(daily, 0)}
	}
	for _, c := range []groupsHeld{
		{name: "tighter", limits: family(3), own: own(2, 0), answers: 2, want: groupsRefusal(ai.LimitPeriodDay, 2)},
		{name: "looser", limits: family(2), own: own(3, 0), answers: 3, want: groupsRefusal(ai.LimitPeriodDay, 3)},
		{name: "none at all", limits: family(2), own: own(0, 0), answers: 2},
	} {
		c.run(t)
	}
}

// Claim 5: the account's budget holds a member below their allowance.
func TestBudgetGroupsAccountStillHolds(t *testing.T) {
	b, groups := newGroupsAssistant(t, budgetAssistantOptions{})
	groups.set(budgetAcctA, budgetUser1, "family")
	b.groupLimit(t, budgetAcctA, "family", groupsBudget(10, 0))
	b.limit(t, budget.ScopeAccount, budgetAcctA, "", groupsBudget(0, 2))
	s1 := b.session(t, budgetAcctA, budgetUser1, "smart")
	b.spendAnswers(t, budgetUser1, s1, 1)
	b.spendAnswers(t, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "smart"), 1)

	b.refused(t, budgetAcctA, budgetUser1, s1,
		ai.LimitError{Scope: ai.LimitScopeAccount, Period: ai.LimitPeriodMonth, LimitMicros: 2 * groupsCost})
}

// Claim 6: a change of a user's groups holds from the next question on, in
// the same session.
func TestBudgetGroupsChange(t *testing.T) {
	b, groups := newGroupsAssistant(t, budgetAssistantOptions{})
	b.limit(t, budget.ScopeDefaultUser, "", "", groupsBudget(2, 0))
	b.groupLimit(t, budgetAcctA, "family", groupsBudget(4, 0))
	b.groupLimit(t, budgetAcctA, "guests", groupsBudget(1, 0))
	session := b.session(t, budgetAcctA, budgetUser1, "smart")

	groups.set(budgetAcctA, budgetUser1, "family")
	b.spendAnswers(t, budgetUser1, session, 3)
	groups.set(budgetAcctA, budgetUser1)
	b.refused(t, budgetAcctA, budgetUser1, session, groupsRefusal(ai.LimitPeriodDay, 2))
	groups.set(budgetAcctA, budgetUser1, "guests")
	b.refused(t, budgetAcctA, budgetUser1, session, groupsRefusal(ai.LimitPeriodDay, 1))
	groups.set(budgetAcctA, budgetUser1, "family")
	b.spendAnswers(t, budgetUser1, session, 1)
	b.refused(t, budgetAcctA, budgetUser1, session, groupsRefusal(ai.LimitPeriodDay, 4))
}

// groupsVault gives the assistant a model credential of its host's, an
// OpenAI-compatible one on the chat stub that no gateway is asked for.
func groupsVault(b *budgetAssistant, o *instance.Options) {
	o.Credentials = ai.StaticCredentials{ModelCredential: &ai.Credential{
		Name: "vault", Provider: ai.ProviderOpenAICompat, Endpoint: b.chat.URL + "/v1", Model: "plain", Bearer: "k",
	}}
}

// request is do with a method.
func (b *budgetAssistant) request(method, account, user, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/v1/ai"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer tok-"+user)
	r.Header.Set("X-Blackbox-AccountID", account)
	r.Header.Set("X-Blackbox-UserID", user)
	rr := httptest.NewRecorder()
	b.router.ServeHTTP(rr, r)
	return rr
}

// offeredModels are the model credentials the status route offers a
// caller, the default first.
func (b *budgetAssistant) offeredModels(t *testing.T, account, user string) []string {
	t.Helper()
	rr := b.request(http.MethodGet, account, user, "/status", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var st ai.Status
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
	names := []string{}
	for _, m := range st.Models {
		names = append(names, m.Name)
	}
	assert.Equal(t, len(names) > 0, st.Enabled)
	if st.Enabled {
		require.NotNil(t, st.Model)
		assert.Equal(t, names[0], st.Model.Name)
	} else {
		assert.Nil(t, st.Model)
	}
	return names
}

// noModel checks that an answer is the 412 of a caller without a model.
func noModel(t *testing.T, rr *httptest.ResponseRecorder, what string) {
	t.Helper()
	require.Equal(t, http.StatusPreconditionFailed, rr.Code, "%s: %s", what, rr.Body.String())
	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(t, ai.ErrNoModel, body.Error, what)
}

// Claim 7: a gateway offered to account A alone is no gateway to a caller
// of account B, who is offered no alias, can name none, and goes on with
// the host's model credential when there is one.
func TestBudgetGroupsGatewayAccounts(t *testing.T) {
	onlyA := func(account string) bool { return account == budgetAcctA }
	aliases := []string{"smart", "fast-cheap"}

	// answersA has account A's caller answered on both aliases.
	answersA := func(t *testing.T, b *budgetAssistant) {
		t.Helper()
		sent := b.sent.count()
		for _, tc := range budgetDialects {
			text, _, run := b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, tc.alias))
			assert.Equal(t, tc.text, text)
			assert.Equal(t, ai.ProviderGateway, run.Provider)
			assert.Equal(t, tc.cost, run.Usage.CostMicros)
		}
		assert.Equal(t, sent+len(budgetDialects), b.sent.count())
	}
	// cannotName has account B's caller name the gateway's credentials in a
	// new session.
	cannotName := func(t *testing.T, b *budgetAssistant) {
		t.Helper()
		for _, name := range append(slices.Clone(aliases), instance.GatewayCredentialName) {
			noModel(t, b.do(budgetAcctB, budgetUserB, "/sessions", `{"credential":"`+name+`"}`), name)
		}
	}

	for _, offer := range []bool{false, true} {
		mode := "/aliases alone"
		if offer {
			mode = "/credentials beside"
		}

		t.Run("no host credential"+mode, func(t *testing.T) {
			b, _ := newGroupsAssistant(t, budgetAssistantOptions{modelGateway: func(mg *instance.ModelGateway) {
				mg.Accounts, mg.OfferCredentials = onlyA, offer
			}})
			assert.Empty(t, b.offeredModels(t, budgetAcctB, budgetUserB))
			cannotName(t, b)
			noModel(t, b.do(budgetAcctB, budgetUserB, "/sessions", `{}`), "no name")
			assert.Zero(t, b.sent.count(), "no call reaches the gateway")
			assert.Zero(t, b.upstreamCalls())

			assert.Equal(t, aliases, b.offeredModels(t, budgetAcctA, budgetUser1))
			answersA(t, b)
		})

		t.Run("host credential"+mode, func(t *testing.T) {
			b, _ := newGroupsAssistant(t, budgetAssistantOptions{
				modelGateway: func(mg *instance.ModelGateway) { mg.Accounts, mg.OfferCredentials = onlyA, offer },
				instance:     groupsVault,
			})
			assert.Equal(t, []string{"vault"}, b.offeredModels(t, budgetAcctB, budgetUserB))
			cannotName(t, b)

			// By default and by name, B runs on the host's credential.
			for i, name := range []string{"", "vault"} {
				session := b.session(t, budgetAcctB, budgetUserB, name)
				for _, alias := range aliases {
					rr := b.request(http.MethodPatch, budgetAcctB, budgetUserB, "/sessions/"+session, `{"credential":"`+alias+`"}`)
					assert.Equal(t, http.StatusNotFound, rr.Code, "switching to %s: %s", alias, rr.Body.String())
				}
				text, stop, run := b.answered(t, budgetAcctB, budgetUserB, session)
				assert.Equal(t, "from chat", text)
				assert.Equal(t, "end_turn", stop)
				assert.Equal(t, ai.ProviderOpenAICompat, run.Provider)
				require.Equal(t, i+1, b.chat.count())
				assert.Equal(t, "Bearer k", b.chat.call(i).header.Get("Authorization"), "the host's own key")
			}
			assert.Zero(t, b.sent.count(), "no call reaches the gateway")
			assert.Zero(t, b.ant.count())

			want := aliases
			if offer {
				want = append(slices.Clone(aliases), "vault")
			}
			assert.Equal(t, want, b.offeredModels(t, budgetAcctA, budgetUser1))
			answersA(t, b)
		})

		// A conversation begun on an alias does not outlast the account's
		// being taken off.
		t.Run("account taken off"+mode, func(t *testing.T) {
			var withB atomic.Bool
			withB.Store(true)
			b, _ := newGroupsAssistant(t, budgetAssistantOptions{
				modelGateway: func(mg *instance.ModelGateway) {
					mg.OfferCredentials = offer
					mg.Accounts = func(account string) bool { return account == budgetAcctA || withB.Load() }
				},
				instance: groupsVault,
			})
			var sessions []string
			for _, tc := range budgetDialects {
				session := b.session(t, budgetAcctB, budgetUserB, tc.alias)
				text, _, _ := b.answered(t, budgetAcctB, budgetUserB, session)
				assert.Equal(t, tc.text, text)
				sessions = append(sessions, session)
			}
			sent, upstream := b.sent.count(), b.upstreamCalls()
			require.Equal(t, len(sessions), sent)

			withB.Store(false)
			for i, session := range sessions {
				noModel(t, b.send(budgetAcctB, budgetUserB, session), budgetDialects[i].alias)
			}
			assert.Equal(t, sent, b.sent.count(), "no call reaches the gateway")
			assert.Equal(t, upstream, b.upstreamCalls())
			answersA(t, b)
		})
	}

	t.Run("nil is every account", func(t *testing.T) {
		b, _ := newGroupsAssistant(t, budgetAssistantOptions{modelGateway: func(mg *instance.ModelGateway) { mg.Accounts = nil }})
		assert.Equal(t, aliases, b.offeredModels(t, budgetAcctA, budgetUser1))
		assert.Equal(t, aliases, b.offeredModels(t, budgetAcctB, budgetUserB))
		answersA(t, b)
		for _, tc := range budgetDialects {
			text, _, run := b.answered(t, budgetAcctB, budgetUserB, b.session(t, budgetAcctB, budgetUserB, tc.alias))
			assert.Equal(t, tc.text, text)
			assert.Equal(t, ai.ProviderGateway, run.Provider)
		}
	})
}

// Claim 8: an allowance makes a member held, so a model that reports no
// cost is refused them; a user in no group, and a member of a group whose
// limit has no amount, are answered on it.
func TestBudgetGroupsUncostedModel(t *testing.T) {
	b, groups := newGroupsAssistant(t, budgetAssistantOptions{
		modelGateway: func(mg *instance.ModelGateway) { mg.OfferCredentials = true },
		instance:     groupsVault,
	})
	b.groupLimit(t, budgetAcctA, "family", groupsBudget(10, 0))
	b.groupLimit(t, budgetAcctA, "exempt", groupsBudget(0, 0))
	groups.set(budgetAcctA, budgetUser1, "family")

	s1 := b.session(t, budgetAcctA, budgetUser1, "vault")
	b.turnedAway(t, budgetAcctA, budgetUser1, s1, http.StatusConflict,
		(&ai.UncostedError{Scope: ai.LimitScopeUser}).Error(), ai.StopReasonUncosted)
	b.spendAnswers(t, budgetUser1, b.session(t, budgetAcctA, budgetUser1, "smart"), 1)

	text, _, _ := b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "vault"))
	assert.Equal(t, "from chat", text)
	groups.set(budgetAcctA, budgetUser1, "family", "exempt")
	text, _, _ = b.answered(t, budgetAcctA, budgetUser1, s1)
	assert.Equal(t, "from chat", text)
}
