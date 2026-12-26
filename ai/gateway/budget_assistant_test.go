package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests hold an assistant's budgets end to end: an instance of
// another deployment, on a RemoteGateway with nothing but a gateway key,
// against this gateway with priced aliases and stub upstreams. What the
// gateway charges is what the assistant records, what its ledger holds and
// what its limits are held against.

// The callers of the assistant's deployment. The gateway knows none of
// them: to it every call is the key's identity.
const (
	budgetAcctA = "ACCTA"
	budgetAcctB = "ACCTB"
	budgetUser1 = "UUSER1"
	budgetUser2 = "UUSER2"
	budgetUserB = "UUSERB"
)

// budgetDialects are the two priced aliases and what one answer of
// remoteUpstreams, or one turn of budgetToolUpstreams, costs on each.
var budgetDialects = []struct {
	alias, operation, text string
	cost                   int64
}{
	// 25 x $2 + 5 x $10 per million tokens.
	{"smart", ai.OperationMessages, "from messages", 100},
	// 40 x $1 + 6 x $3 per million tokens.
	{"fast-cheap", ai.OperationChat, "from chat", 58},
}

// gatewayCalls counts the model calls the assistant sends the gateway and
// keeps their headers; the alias listing is not one.
type gatewayCalls struct {
	mu      sync.Mutex
	headers []http.Header
}

func (g *gatewayCalls) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		g.mu.Lock()
		g.headers = append(g.headers, r.Header.Clone())
		g.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (g *gatewayCalls) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.headers)
}

func (g *gatewayCalls) last(t *testing.T) http.Header {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	require.NotEmpty(t, g.headers)
	return g.headers[len(g.headers)-1]
}

// budgetAssistant is the assistant of another deployment and the gateway
// it calls.
type budgetAssistant struct {
	gw        *fixture
	ant, chat *passStub
	sent      *gatewayCalls
	key       identity
	budgets   *budget.Budgets
	store     *store.Store
	runs      *usageCapture
	router    *mux.Router
}

type budgetAssistantOptions struct {
	attribution bool
	// modelGateway changes a copy of RemoteGateway.ModelGateway().
	modelGateway func(*instance.ModelGateway)
	// gateway changes the gateway's options, after the prices.
	gateway func(*Options)
	// instance changes the assistant's options; b is complete but for its
	// routes.
	instance func(b *budgetAssistant, o *instance.Options)
}

func newBudgetAssistant(t *testing.T, o budgetAssistantOptions) *budgetAssistant {
	t.Helper()
	f, ant, chat := passFixture(t, func(o *Options) {
		a := o.Config.Aliases["fast-cheap"]
		a.Prices = Prices{Input: "1", Output: "3"}
		o.Config.Aliases["fast-cheap"] = a
	}, func(opts *Options) {
		if o.gateway != nil {
			o.gateway(opts)
		}
	})
	remoteUpstreams(ant, chat)
	b := &budgetAssistant{gw: f, ant: ant, chat: chat, sent: &gatewayCalls{}, runs: &usageCapture{}, router: mux.NewRouter()}
	b.key = remoteIdentity(t, f, "smart", "fast-cheap")
	k := f.createKey(t, b.key, "budgeted product", 0)

	rg, err := instance.NewRemoteGateway(instance.RemoteGatewayOptions{
		URL:         f.http.URL + "/v1",
		Key:         func(context.Context) (string, error) { return k.Key, nil },
		Alias:       "smart",
		Attribution: o.attribution,
		HTTPClient:  &http.Client{Transport: b.sent},
	})
	require.NoError(t, err)
	t.Cleanup(rg.Close)
	mg := *rg.ModelGateway()
	require.True(t, mg.Remote, "a RemoteGateway is another deployment's")
	require.Equal(t, o.attribution, mg.Attribution)
	if o.modelGateway != nil {
		o.modelGateway(&mg)
	}

	st, err := store.NewStore(&store.Options{Location: t.TempDir(), Application: "test", Component: "budget"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	b.store = st
	b.budgets, err = budget.New(budget.Options{Store: st})
	require.NoError(t, err)

	lookup := ai.NewTool("lookup", "Look a thing up.", json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`), true,
		func(_ context.Context, _ json.RawMessage) (ai.Result, error) { return ai.Result{Content: "found"}, nil })
	opts := instance.Options{
		Name:         "budgeted_service",
		Dir:          t.TempDir(),
		ModelGateway: &mg,
		Budgets:      b.budgets,
		Tools:        func(context.Context, ai.Caller) ([]ai.Tool, error) { return []ai.Tool{lookup}, nil },
		Local:        b.runs,
		Logger:       logger.NewLogger("unit_testing", "ai"),
	}
	if o.instance != nil {
		o.instance(b, &opts)
	}
	inst, err := instance.New(opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inst.Close() })

	id := admin.NewID(admin.IDConfig{Logger: logger.NewLogger("unit_testing", "id")})
	wrap := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { id.Middleware(next).ServeHTTP(w, r) }
	}
	inst.Mount(b.router, "/api/v1/ai", wrap, wrap)
	return b
}

func (b *budgetAssistant) do(account, user, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/ai"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer tok-"+user)
	r.Header.Set("X-Blackbox-AccountID", account)
	r.Header.Set("X-Blackbox-UserID", user)
	rr := httptest.NewRecorder()
	b.router.ServeHTTP(rr, r)
	return rr
}

func (b *budgetAssistant) session(t *testing.T, account, user, alias string) string {
	t.Helper()
	rr := b.do(account, user, "/sessions", `{"credential":"`+alias+`"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var s ai.Session
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &s))
	require.NotEmpty(t, s.ID)
	return s.ID
}

func (b *budgetAssistant) send(account, user, session string) *httptest.ResponseRecorder {
	return b.do(account, user, "/sessions/"+session+"/messages", `{"content":"hello"}`)
}

// answered sends a message that is answered, and returns its text, its
// stop reason and the assistant's record of the run.
func (b *budgetAssistant) answered(t *testing.T, account, user, session string) (text, stop string, run usage.Record) {
	t.Helper()
	n := b.runs.count()
	rr := b.send(account, user, session)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	for _, line := range strings.Split(rr.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var e ai.Event
		require.NoError(t, json.Unmarshal([]byte(data), &e), data)
		require.Empty(t, e.Error)
		switch e.Type {
		case ai.EventText:
			text += e.Text
		case ai.EventDone:
			stop = e.StopReason
		}
	}
	require.Equal(t, n+1, b.runs.count(), "one record per run")
	run = b.runs.last(t)
	assert.True(t, run.Metered, "the run was charged call by call")
	return text, stop, run
}

// refused sends a message that a budget refuses with the sentence of want
// (its RetryAt filled here), and checks that no model call left the
// assistant and that the refusal charged nothing.
func (b *budgetAssistant) refused(t *testing.T, account, user, session string, want ai.LimitError) {
	t.Helper()
	sent, upstream, runs := b.sent.count(), b.upstreamCalls(), b.runs.count()
	before := b.spend(t, account, user)
	y, m, d := time.Now().UTC().Date()
	want.RetryAt = time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
	if want.Period == ai.LimitPeriodMonth {
		want.RetryAt = time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
	}

	rr := b.send(account, user, session)
	require.Equal(t, http.StatusTooManyRequests, rr.Code, rr.Body.String())
	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body), rr.Body.String())
	assert.Equal(t, want.Error(), body.Error)
	assert.NotEmpty(t, rr.Header().Get("Retry-After"))

	assert.Equal(t, sent, b.sent.count(), "a refused run calls no gateway")
	assert.Equal(t, upstream, b.upstreamCalls(), "and no upstream")
	require.Equal(t, runs+1, b.runs.count(), "the refusal is recorded")
	run := b.runs.last(t)
	assert.Equal(t, ai.StopReasonBudget, run.StopReason)
	assert.Zero(t, run.Turns)
	assert.Zero(t, run.Usage.CostMicros)
	assert.Equal(t, before, b.spend(t, account, user))
}

func (b *budgetAssistant) upstreamCalls() int { return b.ant.count() + b.chat.count() }

func (b *budgetAssistant) spend(t *testing.T, account, user string) budget.Spend {
	t.Helper()
	s, err := b.budgets.SpendOf(account, user)
	require.NoError(t, err)
	return s
}

func (b *budgetAssistant) limit(t *testing.T, scope, account, user string, amount budget.Budget) {
	t.Helper()
	require.NoError(t, b.budgets.SetLimit(budget.Limit{Scope: scope, AccountID: account, UserID: user, Budget: amount}))
}

func budgetSpend(account, user string, micros int64) budget.Spend {
	return budget.Spend{AccountID: account, UserID: user, DayMicros: micros, MonthMicros: micros}
}

// gatewayRecord is the gateway's own record of its nth model call.
func (b *budgetAssistant) gatewayRecord(t *testing.T, n int) usage.Record {
	t.Helper()
	b.gw.waitUsage(t, n)
	require.Equal(t, n, b.gw.usage.count())
	return b.gw.usage.last(t)
}

// Claim 1: the assistant's record of a run carries the cost the gateway's
// record of the call says it charged, on both kinds of alias.
func TestBudgetAssistantRecordsTheGatewaysCost(t *testing.T) {
	b := newBudgetAssistant(t, budgetAssistantOptions{})
	for i, tc := range budgetDialects {
		t.Run(tc.alias, func(t *testing.T) {
			session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
			text, _, run := b.answered(t, budgetAcctA, budgetUser1, session)
			assert.Equal(t, tc.text, text)

			charged := b.gatewayRecord(t, i+1)
			assert.Equal(t, tc.alias, charged.Alias)
			assert.Equal(t, tc.operation, charged.Operation)
			assert.Equal(t, b.key.identity, charged.UserID, "to the gateway the caller is the key's identity")
			require.Equal(t, tc.cost, charged.Usage.CostMicros)

			assert.Equal(t, budgetAcctA, run.AccountID)
			assert.Equal(t, budgetUser1, run.UserID)
			assert.Equal(t, session, run.SessionID)
			assert.Equal(t, ai.ProviderGateway, run.Provider)
			assert.Equal(t, tc.alias, run.Alias)
			assert.Equal(t, 1, run.Turns)
			assert.Equal(t, charged.Usage.CostMicros, run.Usage.CostMicros)
		})
	}
}

// Claim 2: the ledger holds the cost for the caller and for the account,
// for the day and the month, and the account's row is all its users'.
func TestBudgetAssistantLedger(t *testing.T) {
	b := newBudgetAssistant(t, budgetAssistantOptions{})
	assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, 0), b.spend(t, budgetAcctA, budgetUser1))

	b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, "smart"))
	first := b.gatewayRecord(t, 1).Usage.CostMicros
	require.Positive(t, first)
	assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, first), b.spend(t, budgetAcctA, budgetUser1))
	assert.Equal(t, budgetSpend(budgetAcctA, "", first), b.spend(t, budgetAcctA, ""))

	b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "fast-cheap"))
	second := b.gatewayRecord(t, 2).Usage.CostMicros
	require.Positive(t, second)
	assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, first), b.spend(t, budgetAcctA, budgetUser1))
	assert.Equal(t, budgetSpend(budgetAcctA, budgetUser2, second), b.spend(t, budgetAcctA, budgetUser2))
	assert.Equal(t, budgetSpend(budgetAcctA, "", first+second), b.spend(t, budgetAcctA, ""))
	assert.Equal(t, budgetSpend(budgetAcctB, "", 0), b.spend(t, budgetAcctB, ""))
}

// Claim 3: a user at their limit is refused before any call, and another
// user of the account is answered.
func TestBudgetAssistantUserLimit(t *testing.T) {
	b := newBudgetAssistant(t, budgetAssistantOptions{})
	s1 := b.session(t, budgetAcctA, budgetUser1, "smart")
	_, _, run := b.answered(t, budgetAcctA, budgetUser1, s1)
	spent := run.Usage.CostMicros
	require.Positive(t, spent)

	// One millionth above the spend holds nothing yet; at it, it does.
	b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(spent + 1)})
	_, _, run = b.answered(t, budgetAcctA, budgetUser1, s1)
	spent += run.Usage.CostMicros
	b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(spent)})
	b.refused(t, budgetAcctA, budgetUser1, s1, ai.LimitError{Scope: ai.LimitScopeUser, Period: ai.LimitPeriodDay, LimitMicros: spent})

	text, _, _ := b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "smart"))
	assert.Equal(t, "from messages", text)
}

// Claim 4: an account at its limit has every user of it refused, one who
// has spent nothing included, and another account's user is answered.
func TestBudgetAssistantAccountLimit(t *testing.T) {
	b := newBudgetAssistant(t, budgetAssistantOptions{})
	s1 := b.session(t, budgetAcctA, budgetUser1, "smart")
	_, _, run := b.answered(t, budgetAcctA, budgetUser1, s1)
	spent := run.Usage.CostMicros
	require.Positive(t, spent)

	b.limit(t, budget.ScopeAccount, budgetAcctA, "", budget.Budget{MonthlyUSD: budget.FormatUSD(spent)})
	want := ai.LimitError{Scope: ai.LimitScopeAccount, Period: ai.LimitPeriodMonth, LimitMicros: spent}
	b.refused(t, budgetAcctA, budgetUser1, s1, want)
	b.refused(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "fast-cheap"), want)

	text, _, _ := b.answered(t, budgetAcctB, budgetUserB, b.session(t, budgetAcctB, budgetUserB, "smart"))
	assert.Equal(t, "from messages", text)
}

// budgetToolUpstreams answers each upstream's first call with a call of
// the lookup tool, at the cost of a text answer, and every later one with
// the text of remoteUpstreams.
func budgetToolUpstreams(ant, chat *passStub) {
	remoteUpstreams(ant, chat)
	toolFirst := func(p *passStub, stream string) {
		p.mu.Lock()
		text := p.handler
		p.mu.Unlock()
		p.set(func(w http.ResponseWriter, r *http.Request, n int) {
			if n > 1 {
				text(w, r, n)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
		})
	}
	toolFirst(ant, strings.Join([]string{
		"event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1}}}`,
		"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
		"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"id\":\"7\"}"}}`,
		"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}`,
		"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		"event: message_stop\ndata: " + `{"type":"message_stop"}`,
	}, "\n\n")+"\n\n")
	toolFirst(chat, strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"id\":\"7\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6}}`,
		`data: [DONE]`,
	}, "\n\n")+"\n\n")
}

// Claim 5: a run whose first turn's cost crosses the limit ends before its
// second model call, with the sentence as its text, and so does one whose
// limit is just above that cost: a second turn like the first would reach
// it. The same script without a limit, or with one that two turns do not
// reach, makes two calls.
func TestBudgetAssistantMidRun(t *testing.T) {
	for _, tc := range budgetDialects {
		t.Run(tc.alias, func(t *testing.T) {
			// Limits in millionths; zero is none.
			for name, limit := range map[string]int64{"no limit": 0, "room for two": 2*tc.cost + 1} {
				t.Run(name, func(t *testing.T) {
					b := newBudgetAssistant(t, budgetAssistantOptions{})
					budgetToolUpstreams(b.ant, b.chat)
					if limit > 0 {
						b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(limit)})
					}
					text, _, run := b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, tc.alias))
					assert.Equal(t, tc.text, text)
					assert.Equal(t, 2, run.Turns)
					assert.Equal(t, 1, run.ToolCalls)
					assert.Equal(t, 2, b.upstreamCalls())
					assert.Equal(t, 2*tc.cost, run.Usage.CostMicros, "a run costs what its turns cost together")
					assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, 2*tc.cost), b.spend(t, budgetAcctA, budgetUser1))
				})
			}
			for name, limit := range map[string]int64{"limit reached": tc.cost, "limit just above": tc.cost + 1} {
				t.Run(name, func(t *testing.T) {
					b := newBudgetAssistant(t, budgetAssistantOptions{})
					budgetToolUpstreams(b.ant, b.chat)
					b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(limit)})
					session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
					text, stop, run := b.answered(t, budgetAcctA, budgetUser1, session)
					assert.Equal(t, ai.StopReasonBudget, stop)
					assert.Contains(t, text, "your daily assistant budget of $"+budget.FormatUSD(limit)+" is spent")
					assert.Equal(t, 1, b.upstreamCalls(), "one model call")
					assert.Equal(t, 1, b.sent.count())

					assert.Equal(t, ai.StopReasonBudget, run.StopReason)
					assert.Equal(t, 1, run.Turns)
					assert.Equal(t, 1, run.ToolCalls)
					assert.Equal(t, tc.cost, run.Usage.CostMicros)
					assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, tc.cost), b.spend(t, budgetAcctA, budgetUser1), "charged once")

					// With the limit gone the session goes on. The stubs check
					// no history, so this holds the assistant's side alone.
					_, err := b.budgets.DeleteLimit(budget.ScopeUser, budgetAcctA, budgetUser1)
					require.NoError(t, err)
					text, _, _ = b.answered(t, budgetAcctA, budgetUser1, session)
					assert.Equal(t, tc.text, text)
				})
			}
		})
	}
}

// gatewayHeaderNames are the X-Gateway-* names in h.
func gatewayHeaderNames(h http.Header) []string {
	var out []string
	for name := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(name), "X-Gateway-") {
			out = append(out, name)
		}
	}
	return out
}

// Claim 6: with attribution on the gateway's record names the account, the
// user and the session the call was made for, and the upstream is told
// none of it; off, the assistant sends nothing and the record has none.
func TestBudgetAssistantAttribution(t *testing.T) {
	for _, on := range []bool{true, false} {
		name := "off"
		if on {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			b := newBudgetAssistant(t, budgetAssistantOptions{attribution: on})
			for i, tc := range budgetDialects {
				t.Run(tc.alias, func(t *testing.T) {
					session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
					b.answered(t, budgetAcctA, budgetUser1, session)
					rec := b.gatewayRecord(t, i+1)
					assert.Equal(t, b.key.identity, rec.UserID, "the key's identity is the caller either way")
					assert.Equal(t, b.gw.home.id, rec.AccountID)
					if on {
						assert.Equal(t, budgetAcctA, rec.OnBehalfAccount)
						assert.Equal(t, budgetUser1, rec.OnBehalfUser)
						assert.Equal(t, session, rec.SessionID)
						assert.Len(t, gatewayHeaderNames(b.sent.last(t)), 3)
					} else {
						assert.Empty(t, rec.OnBehalfAccount)
						assert.Empty(t, rec.OnBehalfUser)
						assert.Empty(t, rec.SessionID)
						assert.Empty(t, gatewayHeaderNames(b.sent.last(t)))
					}
					up := b.ant
					if tc.operation == ai.OperationChat {
						up = b.chat
					}
					require.Equal(t, 1, up.count())
					assert.Empty(t, gatewayHeaderNames(up.call(0).header), "the upstream is told nothing")
				})
			}
		})
	}
}

// Claim 7: a gateway that is not Remote, one this deployment hosts, keeps
// the cost on its own records and off the run's, so the usage store counts
// it once; the ledger holds what the gateway charged all the same, and a
// limit refuses the next run.
func TestBudgetAssistantNotRemote(t *testing.T) {
	for _, tc := range budgetDialects {
		t.Run(tc.alias, func(t *testing.T) {
			b := newBudgetAssistant(t, budgetAssistantOptions{modelGateway: func(mg *instance.ModelGateway) { mg.Remote = false }})
			b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(tc.cost)})
			session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
			text, _, run := b.answered(t, budgetAcctA, budgetUser1, session)
			assert.Equal(t, tc.text, text)
			assert.Equal(t, ai.ProviderGateway, run.Provider)
			assert.Positive(t, run.Usage.InputTokens)
			assert.Zero(t, run.Usage.CostMicros, "the gateway's record has the cost")

			charged := b.gatewayRecord(t, 1).Usage.CostMicros
			require.Equal(t, tc.cost, charged)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, charged), b.spend(t, budgetAcctA, budgetUser1))
			assert.Equal(t, budgetSpend(budgetAcctA, "", charged), b.spend(t, budgetAcctA, ""))

			b.refused(t, budgetAcctA, budgetUser1, session, ai.LimitError{Scope: ai.LimitScopeUser, Period: ai.LimitPeriodDay, LimitMicros: charged})
		})
	}
}
