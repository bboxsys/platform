package instance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/anthropic"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/openai"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newBudgets(t *testing.T) *budget.Budgets {
	t.Helper()
	st, err := store.NewStore(&store.Options{Location: filepath.Join(t.TempDir(), "budget.db"), Application: "test", Component: "budget"})
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })
	b, err := budget.New(budget.Options{Store: st, Logger: logger.NewLogger("test", "budget")})
	require.NoError(t, err)
	return b
}

// pricedProvider is fakeProvider with a cost on every turn.
type pricedProvider struct {
	fakeProvider
	micros int64
}

func (p *pricedProvider) ReportsCost() bool { return true }

func (p *pricedProvider) Turn(ctx context.Context, in ai.TurnInput, emit func(ai.Event)) (*ai.Turn, error) {
	t, err := p.fakeProvider.Turn(ctx, in, emit)
	if err == nil {
		t.Usage.CostMicros = p.micros
	}
	return t, err
}

func TestBudgetsAreTheLimiterAndTheFirstSink(t *testing.T) {
	b := newBudgets(t)
	h := newHarness(t, func(o *Options) { o.Budgets = b })
	assert.Same(t, b, h.inst.Budgets())
	opts := h.inst.Service().Options()
	assert.Same(t, b, opts.Limiter)
	sinks, ok := opts.Usage.(usageSinks)
	require.True(t, ok)
	require.Len(t, sinks.sinks, 2)
	assert.Same(t, b, sinks.sinks[0])
	assert.Same(t, h.inst.Usage(), sinks.sinks[1])
}

func TestNoBudgetsNoLimiter(t *testing.T) {
	h := newHarness(t, nil)
	assert.Nil(t, h.inst.Budgets())
	opts := h.inst.Service().Options()
	assert.True(t, opts.Limiter == nil, "never an interface holding a nil *Budgets")
	assert.Same(t, h.inst.Usage(), opts.Usage)
}

// sendFirst creates a session of user and sends its first message.
func (h *harness) sendFirst(t *testing.T, user string) *httptest.ResponseRecorder {
	t.Helper()
	rr := h.do(user, http.MethodPost, "/api/v1/ai/sessions", `{}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var s ai.Session
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &s))
	return h.do(user, http.MethodPost, "/api/v1/ai/sessions/"+s.ID+"/messages", `{"content":"hi"}`)
}

func TestBudgetsRequired(t *testing.T) {
	assertUnavailable := func(t *testing.T, rr *httptest.ResponseRecorder) {
		t.Helper()
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, ai.ErrLimiterUnavailable.Error()), rr.Body.String())
	}

	t.Run("without budgets every run is refused", func(t *testing.T) {
		h := newHarness(t, func(o *Options) { o.BudgetsRequired = true })
		opts := h.inst.Service().Options()
		assert.True(t, opts.LimiterRequired)
		assert.Same(t, h.inst.Usage(), opts.Usage, "no budget sink")
		assert.Nil(t, h.inst.Budgets())
		assertUnavailable(t, h.sendFirst(t, "alice"))
		_, err := h.inst.Service().Turn(context.Background(), ai.Caller{AccountID: "ACCT", UserID: "alice"}, ai.TurnRequest{Prompt: "hi"})
		assert.ErrorIs(t, err, ai.ErrLimiterUnavailable)
	})

	for _, required := range []bool{true, false} {
		t.Run(fmt.Sprintf("a store that fails, required=%v", required), func(t *testing.T) {
			st, err := store.NewStore(&store.Options{Location: filepath.Join(t.TempDir(), "budget.db"), Application: "test", Component: "budget"})
			require.NoError(t, err)
			b, err := budget.New(budget.Options{Store: st, Logger: logger.NewLogger("test", "budget")})
			require.NoError(t, err)
			h := newHarness(t, func(o *Options) { o.Budgets, o.BudgetsRequired = b, required })
			assert.Same(t, b, h.inst.Service().Options().Limiter)
			assert.Equal(t, required, h.inst.Service().Options().LimiterRequired)
			assert.Equal(t, http.StatusOK, h.sendFirst(t, "alice").Code, "a store that works")
			st.Close()
			rr := h.sendFirst(t, "alice")
			if required {
				assertUnavailable(t, rr)
			} else {
				assert.Equal(t, http.StatusOK, rr.Code)
			}
		})
	}
}

// TestBudgetsRefuseAModelWithoutCost: the real engine holds alice on a
// provider that reports no cost, and lets bob, whom no budget holds, use
// it.
func TestBudgetsRefuseAModelWithoutCost(t *testing.T) {
	b := newBudgets(t)
	require.NoError(t, b.SetLimit(budget.Limit{Scope: budget.ScopeUser, AccountID: "ACCT", UserID: "alice", Budget: budget.Budget{DailyUSD: "5"}}))
	h := newHarness(t, func(o *Options) { o.Budgets, o.BudgetsRequired = b, true })
	refused := h.sendFirst(t, "alice")
	assert.Equal(t, http.StatusConflict, refused.Code)
	assert.Contains(t, refused.Body.String(), "reports no cost")
	assert.Zero(t, b.InFlight("ACCT", "alice"))
	assert.Equal(t, http.StatusOK, h.sendFirst(t, "bob").Code)
}

type sinkFunc func(ai.RunRecord)

func (f sinkFunc) RecordRun(_ context.Context, r ai.RunRecord) { f(r) }

func TestUsageSinksKeepOrderPastAPanic(t *testing.T) {
	var got []string
	s := usageSinks{log: logger.NewLogger("test", "ai"), sinks: []ai.UsageSink{
		sinkFunc(func(r ai.RunRecord) { got = append(got, "first "+r.SessionID); panic("sink exploded") }),
		sinkFunc(func(r ai.RunRecord) { got = append(got, "second "+r.SessionID); panic("sink exploded") }),
	}}
	assert.NotPanics(t, func() { s.RecordRun(context.Background(), ai.RunRecord{SessionID: "s1"}) })
	assert.Equal(t, []string{"first s1", "second s1"}, got)
}

// TestBudgetsHoldTheCallers drives the real engine through an instance
// that reports usage nowhere: the first run is charged, the next refused.
func TestBudgetsHoldTheCallers(t *testing.T) {
	b := newBudgets(t)
	require.NoError(t, b.SetLimit(budget.Limit{Scope: budget.ScopeUser, AccountID: "ACCT", UserID: "alice", Budget: budget.Budget{DailyUSD: "0.0005"}}))
	h := newHarness(t, func(o *Options) {
		o.Budgets = b
		o.Publisher, o.Local = nil, nil
		o.Providers = map[string]ai.ProviderFactory{ai.ProviderAnthropic: func(c ai.Credential) (ai.Provider, error) {
			return &pricedProvider{fakeProvider: fakeProvider{cred: c}, micros: 500}, nil
		}}
	})
	send := func(user string) *httptest.ResponseRecorder { return h.sendFirst(t, user) }

	require.Equal(t, http.StatusOK, send("alice").Code)
	spend, err := b.SpendOf("ACCT", "alice")
	require.NoError(t, err)
	assert.EqualValues(t, 500, spend.DayMicros, "charged by its call and not by its record again")
	assert.Zero(t, b.InFlight("ACCT", "alice"), "the run gave up its place")

	refused := send("alice")
	assert.Equal(t, http.StatusTooManyRequests, refused.Code)
	assert.Contains(t, refused.Body.String(), "your daily assistant budget of $0.0005 is spent")
	assert.NotEmpty(t, refused.Header().Get("Retry-After"))
	assert.Equal(t, http.StatusOK, send("bob").Code, "another user of the account is not held")

	account, err := b.SpendOf("ACCT", "")
	require.NoError(t, err)
	assert.EqualValues(t, 1000, account.DayMicros, "the refused run costs nothing")
	records, err := h.inst.Usage().Records(context.Background(), time.Time{}, 10)
	require.NoError(t, err)
	stops := map[string]int{}
	for _, r := range records {
		stops[r.StopReason]++
	}
	assert.Equal(t, map[string]int{"end_turn": 2, ai.StopReasonBudget: 1}, stops)
}

const openAIToolCall = `data: {"id":"1","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"look","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`

const openAIText = `data: {"id":"2","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`

const anthropicStart = `event: message_start
data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}

`

const anthropicToolCall = anthropicStart + `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"look","input":{}}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`

const anthropicText = anthropicStart + `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`

// TestBudgetStopLeavesAHistoryTheProvidersSend stops a run of each real
// provider between its turns and looks at what the next run sends: the
// sentence is the assistant's in the provider's own wire format.
func TestBudgetStopLeavesAHistoryTheProvidersSend(t *testing.T) {
	refusal := &ai.LimitError{Scope: ai.LimitScopeUser, Period: ai.LimitPeriodDay, LimitMicros: 1_000_000, RetryAt: time.Now()}
	tests := []struct {
		name           string
		factory        ai.ProviderFactory
		path           string
		toolCall, text string
		roles          []string
		at             int
		content        string
	}{
		{"openai", openai.Factory(openai.Options{}), "/v1", openAIToolCall, openAIText,
			[]string{"user", "assistant", "tool", "assistant", "user"}, 3, fmt.Sprintf("%q", refusal.Error())},
		{"anthropic", anthropic.Factory(anthropic.Options{CacheConversation: true}), "", anthropicToolCall, anthropicText,
			[]string{"user", "assistant", "user", "assistant", "user"}, 3, fmt.Sprintf(`"text":%q`, refusal.Error())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var bodies [][]byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, b)
				w.Header().Set("Content-Type", "text/event-stream")
				if len(bodies) == 1 {
					io.WriteString(w, tt.toolCall) //nolint:errcheck
					return
				}
				io.WriteString(w, tt.text) //nolint:errcheck
			}))
			defer srv.Close()
			p, err := tt.factory(ai.Credential{Name: "c", Endpoint: srv.URL + tt.path, Model: "m", Bearer: "k"})
			require.NoError(t, err)
			look := ai.NewTool("look", "look", nil, true, func(context.Context, json.RawMessage) (ai.Result, error) {
				return ai.Result{Content: "seen"}, nil
			})
			run := func(s *ai.Session, prompt string, limit func(context.Context, int64) *ai.LimitError) {
				agent, err := ai.New(ai.Options{Provider: p, Tools: []ai.Tool{look}, Limit: limit})
				require.NoError(t, err)
				require.NoError(t, agent.Run(context.Background(), s, prompt, nil))
			}
			session := &ai.Session{}
			run(session, "one", func(context.Context, int64) *ai.LimitError { return refusal })
			require.Len(t, bodies, 1, "the model is not called after the refusal")
			run(session, "two", nil)
			require.Len(t, bodies, 2)

			var sent struct {
				Messages []json.RawMessage `json:"messages"`
			}
			require.NoError(t, json.Unmarshal(bodies[1], &sent))
			var roles []string
			for _, m := range sent.Messages {
				var v struct {
					Role string `json:"role"`
				}
				require.NoError(t, json.Unmarshal(m, &v))
				roles = append(roles, v.Role)
			}
			require.Equal(t, tt.roles, roles)
			assert.True(t, strings.Contains(string(sent.Messages[tt.at]), tt.content), string(sent.Messages[tt.at]))
		})
	}
}
