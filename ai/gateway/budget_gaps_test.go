package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests hold, on the assistant and the gateway of
// budget_assistant_test.go, what a budget does about runs in flight at
// once, models that report no cost, calls cut short and a budget store
// that fails. An in-process gateway is TestBudgetAssistantNotRemote.

// gapStream is an answer of one dialect in the pieces an upstream can stop
// between. usage carries the usage, and through the gateway the cost.
type gapStream struct {
	head, text, tool, usage, toolUsage, end string
	// finish is a stop reason that comes apart from the usage, before it;
	// the Messages dialect has none.
	finish string
	// opening is an answer that has begun and is in the middle of its text.
	opening string
	// failure is the dialect's error event.
	failure string
}

func (s gapStream) textAnswer() string { return s.head + s.text + s.finish + s.usage + s.end }
func (s gapStream) toolAnswer() string { return s.head + s.tool + s.toolUsage + s.end }

// gapStreams are the answers per alias; each costs its budgetDialects cost.
var gapStreams = map[string]gapStream{
	"smart": {
		head: "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1}}}` + "\n\n",
		text: "event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from messages"}}` + "\n\n" +
			"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}` + "\n\n",
		tool: "event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}` + "\n\n" +
			"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"id\":\"7\"}"}}` + "\n\n" +
			"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}` + "\n\n",
		usage:     "event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n",
		toolUsage: "event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}` + "\n\n",
		end:       "event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n",
		opening: "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1}}}` + "\n\n" +
			"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from messages"}}` + "\n\n",
		failure: "event: error\ndata: " + `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n",
	},
	"fast-cheap": {
		text:      `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"from chat"}}]}` + "\n\n",
		finish:    `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		tool:      `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"id\":\"7\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n",
		usage:     `data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6}}` + "\n\n",
		toolUsage: `data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6}}` + "\n\n",
		end:       "data: [DONE]\n\n",
		opening:   `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"from chat"}}]}` + "\n\n",
		failure:   `data: {"error":{"message":"overloaded"}}` + "\n\n",
	},
}

// gapWait bounds every wait of these tests; reaching it is a failure.
const gapWait = 20 * time.Second

// stub is the upstream of an alias of budgetDialects.
func (b *budgetAssistant) stub(alias string) *passStub {
	if alias == "smart" {
		return b.ant
	}
	return b.chat
}

func gapAnswer(p *passStub, answer string) {
	p.set(func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer)
	})
}

// gapBreak makes the stub send sent and then break the connection.
func gapBreak(p *passStub, sent string) {
	p.set(func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sent)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
}

// heldCall is a model call the upstream has: its headers are out, its
// answer is what the test sends on answer, after what it sends on part.
type heldCall struct {
	part, answer chan string
	// left is closed when the gateway gave the call up.
	left chan struct{}
}

// holdCalls makes a stub hold every call open; each arrives on the channel.
func holdCalls(t *testing.T, p *passStub) <-chan *heldCall {
	t.Helper()
	arrived := make(chan *heldCall, 64)
	quit := make(chan struct{})
	t.Cleanup(func() { close(quit) })
	p.set(func(w http.ResponseWriter, r *http.Request, _ int) {
		h := &heldCall{part: make(chan string), answer: make(chan string, 1), left: make(chan struct{})}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		arrived <- h
		for {
			select {
			case part := <-h.part:
				_, _ = io.WriteString(w, part)
				w.(http.Flusher).Flush()
				continue
			case answer := <-h.answer:
				_, _ = io.WriteString(w, answer)
			case <-r.Context().Done():
				close(h.left)
			case <-quit:
			}
			return
		}
	})
	return arrived
}

func gapReceive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(gapWait):
		require.FailNow(t, "waited too long for "+what)
		panic("unreachable")
	}
}

// gapRun is a message being answered.
type gapRun struct {
	session string
	leave   context.CancelFunc
	// speaking is closed when the caller got the first text.
	speaking chan struct{}
	done     chan *httptest.ResponseRecorder
}

// gapWriter closes speaking once a text event was written.
type gapWriter struct {
	*httptest.ResponseRecorder
	speaking chan struct{}
	spoke    bool
}

func (w *gapWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if !w.spoke && strings.Contains(w.Body.String(), "event: "+string(ai.EventText)+"\n") {
		w.spoke = true
		close(w.speaking)
	}
	return n, err
}

func (w *gapWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (b *budgetAssistant) start(account, user, session string) *gapRun {
	ctx, cancel := context.WithCancel(context.Background())
	run := &gapRun{session: session, leave: cancel, speaking: make(chan struct{}), done: make(chan *httptest.ResponseRecorder, 1)}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/ai/sessions/"+session+"/messages", strings.NewReader(`{"content":"hello"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer tok-"+user)
	r.Header.Set("X-Blackbox-AccountID", account)
	r.Header.Set("X-Blackbox-UserID", user)
	go func() {
		defer cancel()
		rr := httptest.NewRecorder()
		b.router.ServeHTTP(&gapWriter{ResponseRecorder: rr, speaking: run.speaking}, r)
		run.done <- rr
	}()
	return run
}

// gapOutcome is how a run that was let start ended.
type gapOutcome struct {
	text, stop, failure string
	run                 usage.Record
}

func (b *budgetAssistant) outcome(t *testing.T, run *gapRun) gapOutcome {
	t.Helper()
	rr := gapReceive(t, run.done, "a run to end")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var out gapOutcome
	for _, line := range strings.Split(rr.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var e ai.Event
		require.NoError(t, json.Unmarshal([]byte(data), &e), data)
		switch e.Type {
		case ai.EventText:
			out.text += e.Text
		case ai.EventDone:
			out.stop = e.StopReason
		case ai.EventError:
			out.failure = e.Error
		}
	}
	out.run = b.runOf(t, run.session)
	return out
}

// runOf is the assistant's last record of a session.
func (b *budgetAssistant) runOf(t *testing.T, session string) usage.Record {
	t.Helper()
	all := b.runs.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].SessionID == session {
			return all[i]
		}
	}
	require.FailNow(t, "no record of the session's run")
	return usage.Record{}
}

// turnedAway sends a message that is refused before any model call, and
// checks its answer, its record and that it charged nothing.
func (b *budgetAssistant) turnedAway(t *testing.T, account, user, session string, status int, sentence, stop string) *httptest.ResponseRecorder {
	t.Helper()
	sent, upstream := b.sent.count(), b.upstreamCalls()
	rr := gapReceive(t, b.start(account, user, session).done, "a refusal")
	require.Equal(t, status, rr.Code, rr.Body.String())
	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body), rr.Body.String())
	assert.Equal(t, sentence, body.Error)
	assert.Equal(t, sent, b.sent.count(), "a refused run calls no gateway")
	assert.Equal(t, upstream, b.upstreamCalls(), "and no upstream")
	run := b.runOf(t, session)
	assert.Equal(t, stop, run.StopReason)
	assert.Zero(t, run.Turns)
	assert.Zero(t, run.Usage)
	return rr
}

// gatewayTotal is what the gateway's records of its n calls sum to.
func (b *budgetAssistant) gatewayTotal(t *testing.T, n int) int64 {
	t.Helper()
	b.gw.waitUsage(t, n)
	all := b.gw.usage.all()
	require.Len(t, all, n)
	var sum int64
	for _, r := range all {
		sum += r.Usage.CostMicros
	}
	return sum
}

func (b *budgetAssistant) userLimit(t *testing.T, micros int64) {
	t.Helper()
	b.limit(t, budget.ScopeUser, budgetAcctA, budgetUser1, budget.Budget{DailyUSD: budget.FormatUSD(micros)})
}

// Gap 1: two runs of one user in flight at once see each other's spend.
func TestBudgetGapsConcurrentRuns(t *testing.T) {
	for _, tc := range budgetDialects {
		tool := gapStreams[tc.alias].toolAnswer()
		// begin starts two runs and returns them with the call each is in.
		begin := func(t *testing.T, limit int64) (b *budgetAssistant, calls <-chan *heldCall, one, two *gapRun, c1, c2 *heldCall) {
			b = newBudgetAssistant(t, budgetAssistantOptions{})
			b.userLimit(t, limit)
			s1, s2 := b.session(t, budgetAcctA, budgetUser1, tc.alias), b.session(t, budgetAcctA, budgetUser1, tc.alias)
			calls = holdCalls(t, b.stub(tc.alias))
			one = b.start(budgetAcctA, budgetUser1, s1)
			c1 = gapReceive(t, calls, "the first run's call")
			two = b.start(budgetAcctA, budgetUser1, s2)
			c2 = gapReceive(t, calls, "the second run's call")
			return b, calls, one, two, c1, c2
		}

		t.Run(tc.alias+"/one call reaches the limit", func(t *testing.T) {
			b, _, one, two, c1, c2 := begin(t, tc.cost)
			c1.answer <- tool
			got := b.outcome(t, one)
			assert.Equal(t, ai.StopReasonBudget, got.stop)
			assert.Equal(t, 1, got.run.Turns)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, tc.cost), b.spend(t, budgetAcctA, budgetUser1), "charged while the other run is in flight")

			c2.answer <- tool
			got = b.outcome(t, two)
			assert.Equal(t, ai.StopReasonBudget, got.stop)
			assert.Equal(t, 1, got.run.Turns)

			assert.Equal(t, 2, b.upstreamCalls())
			total := b.gatewayTotal(t, 2)
			assert.Equal(t, 2*tc.cost, total)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, total), b.spend(t, budgetAcctA, budgetUser1))
			assert.Equal(t, budgetSpend(budgetAcctA, "", total), b.spend(t, budgetAcctA, ""))
		})

		// Three calls reach the limit, so a run alone makes two. The second
		// run stops after one only because the first one's, in a run that
		// has not ended, is in the ledger.
		t.Run(tc.alias+"/the other run's call counts", func(t *testing.T) {
			b, calls, one, two, c1, c2 := begin(t, 3*tc.cost)
			c1.answer <- tool
			c3 := gapReceive(t, calls, "the first run's second call")
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, tc.cost), b.spend(t, budgetAcctA, budgetUser1))

			c2.answer <- tool
			got := b.outcome(t, two)
			assert.Equal(t, ai.StopReasonBudget, got.stop)
			assert.Equal(t, 1, got.run.Turns, "no further turn")

			c3.answer <- tool
			got = b.outcome(t, one)
			assert.Equal(t, ai.StopReasonBudget, got.stop)
			assert.Equal(t, 2, got.run.Turns)

			assert.Equal(t, 3, b.upstreamCalls())
			total := b.gatewayTotal(t, 3)
			assert.Equal(t, 3*tc.cost, total)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, total), b.spend(t, budgetAcctA, budgetUser1))
		})
	}
}

// Gap 1: a held user has at most DefaultMaxInFlight runs in flight, and a
// user no budget holds has no such bound.
func TestBudgetGapsInFlight(t *testing.T) {
	const alias = "smart"
	answer := gapStreams[alias].textAnswer()
	fly := func(t *testing.T, b *budgetAssistant, calls <-chan *heldCall, user string, n int) (runs []*gapRun, held []*heldCall) {
		for range n {
			runs = append(runs, b.start(budgetAcctA, user, b.session(t, budgetAcctA, user, alias)))
			held = append(held, gapReceive(t, calls, "a run's call"))
		}
		return runs, held
	}
	land := func(t *testing.T, b *budgetAssistant, runs []*gapRun, held []*heldCall) {
		for i := range runs {
			held[i].answer <- answer
			assert.Equal(t, "end_turn", b.outcome(t, runs[i]).stop)
		}
	}

	t.Run("held", func(t *testing.T) {
		b := newBudgetAssistant(t, budgetAssistantOptions{})
		b.userLimit(t, 1_000_000)
		calls := holdCalls(t, b.stub(alias))
		runs, held := fly(t, b, calls, budgetUser1, budget.DefaultMaxInFlight)
		assert.Equal(t, budget.DefaultMaxInFlight, b.budgets.InFlight(budgetAcctA, budgetUser1))

		session := b.session(t, budgetAcctA, budgetUser1, alias)
		rr := b.turnedAway(t, budgetAcctA, budgetUser1, session, http.StatusTooManyRequests,
			(&ai.InFlightError{Max: budget.DefaultMaxInFlight}).Error(), ai.StopReasonInFlight)
		assert.Equal(t, "1", rr.Header().Get("Retry-After"))

		// One ends, and the refused session is answered.
		land(t, b, runs[:1], held[:1])
		again := b.start(budgetAcctA, budgetUser1, session)
		land(t, b, append(runs[1:], again), append(held[1:], gapReceive(t, calls, "the admitted run's call")))
		assert.Zero(t, b.budgets.InFlight(budgetAcctA, budgetUser1), "every slot is given back")
	})

	t.Run("unheld", func(t *testing.T) {
		b := newBudgetAssistant(t, budgetAssistantOptions{})
		b.userLimit(t, 1_000_000) // another user's
		calls := holdCalls(t, b.stub(alias))
		runs, held := fly(t, b, calls, budgetUser2, budget.DefaultMaxInFlight+1)
		land(t, b, runs, held)
	})
}

// Gap 4, known before: a held user is refused on a model that reports no
// cost, here a vault credential called without the gateway, and keeps the
// gateway's aliases; an unheld user is answered on it.
func TestBudgetGapsUncostedModel(t *testing.T) {
	b := newBudgetAssistant(t, budgetAssistantOptions{
		modelGateway: func(mg *instance.ModelGateway) { mg.OfferCredentials = true },
		instance: func(b *budgetAssistant, o *instance.Options) {
			o.Credentials = ai.StaticCredentials{ModelCredential: &ai.Credential{
				Name: "vault", Provider: ai.ProviderOpenAICompat, Endpoint: b.chat.URL + "/v1", Model: "plain", Bearer: "k",
			}}
		},
	})
	b.userLimit(t, 1_000_000)
	b.turnedAway(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, "vault"), http.StatusConflict,
		(&ai.UncostedError{Scope: ai.LimitScopeUser}).Error(), ai.StopReasonUncosted)
	text, _, _ := b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, "smart"))
	assert.Equal(t, "from messages", text)

	sent := b.sent.count()
	text, stop, run := b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "vault"))
	assert.Equal(t, "from chat", text)
	assert.Equal(t, "end_turn", stop)
	assert.Equal(t, ai.ProviderOpenAICompat, run.Provider)
	assert.Equal(t, 1, b.chat.count())
	assert.Equal(t, sent, b.sent.count(), "the vault's model is called without the gateway")

	// The account's budget holds its every user.
	b.limit(t, budget.ScopeAccount, budgetAcctA, "", budget.Budget{MonthlyUSD: "1"})
	b.turnedAway(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, "vault"), http.StatusConflict,
		(&ai.UncostedError{Scope: ai.LimitScopeAccount}).Error(), ai.StopReasonUncosted)
}

// repriced is a budgetAssistant whose alias has the prices p.
func repriced(t *testing.T, alias string, p Prices) *budgetAssistant {
	return newBudgetAssistant(t, budgetAssistantOptions{gateway: func(o *Options) {
		a := o.Config.Aliases[alias]
		a.Prices = p
		o.Config.Aliases[alias] = a
	}})
}

// Gap 4, found out: on an alias without prices whose upstream reports no
// cost, a held user gets one call. One that asks for a tool ends the run
// there; one that is the answer stands, and the next question is refused.
func TestBudgetGapsUnpricedAlias(t *testing.T) {
	sentence := (&ai.UncostedError{Scope: ai.LimitScopeUser}).Error()
	for _, tc := range budgetDialects {
		t.Run(tc.alias+"/held, a tool call", func(t *testing.T) {
			b := repriced(t, tc.alias, Prices{})
			budgetToolUpstreams(b.ant, b.chat)
			b.userLimit(t, 1_000_000)
			text, stop, run := b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, tc.alias))
			assert.Equal(t, ai.StopReasonUncosted, stop)
			assert.Equal(t, sentence, text)
			assert.Equal(t, 1, b.sent.count(), "one call")
			assert.Equal(t, 1, b.upstreamCalls())
			assert.Equal(t, 1, run.Turns)
			assert.Zero(t, run.ToolCalls, "the call it asked for is not run")
			assert.Zero(t, b.gatewayTotal(t, 1))
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, 0), b.spend(t, budgetAcctA, budgetUser1))
		})
		t.Run(tc.alias+"/held, an answer", func(t *testing.T) {
			b := repriced(t, tc.alias, Prices{})
			b.userLimit(t, 1_000_000)
			session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
			text, stop, _ := b.answered(t, budgetAcctA, budgetUser1, session)
			assert.Equal(t, tc.text, text, "nothing is appended")
			assert.Equal(t, "end_turn", stop)
			assert.Equal(t, 1, b.sent.count())
			b.turnedAway(t, budgetAcctA, budgetUser1, session, http.StatusConflict, sentence, ai.StopReasonUncosted)

			text, _, _ = b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, tc.alias))
			assert.Equal(t, tc.text, text, "a user no budget holds is answered on it still")
		})
		t.Run(tc.alias+"/unheld", func(t *testing.T) {
			b := repriced(t, tc.alias, Prices{})
			budgetToolUpstreams(b.ant, b.chat)
			session := b.session(t, budgetAcctA, budgetUser2, tc.alias)
			for _, turns := range []int{2, 1} {
				text, stop, run := b.answered(t, budgetAcctA, budgetUser2, session)
				assert.Equal(t, tc.text, text)
				assert.Equal(t, "end_turn", stop)
				assert.Equal(t, turns, run.Turns)
				assert.Zero(t, run.Usage.CostMicros)
			}
		})
	}
}

// An alias priced at zero reports its cost, so a held user is answered on
// it again and again, tool calls included, and spends nothing.
func TestBudgetGapsZeroPriced(t *testing.T) {
	for _, tc := range budgetDialects {
		t.Run(tc.alias, func(t *testing.T) {
			b := repriced(t, tc.alias, Prices{Request: "0"})
			budgetToolUpstreams(b.ant, b.chat)
			b.userLimit(t, 1)
			session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
			for _, turns := range []int{2, 1, 1} {
				text, stop, run := b.answered(t, budgetAcctA, budgetUser1, session)
				assert.Equal(t, tc.text, text)
				assert.Equal(t, "end_turn", stop)
				assert.Equal(t, turns, run.Turns)
			}
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, 0), b.spend(t, budgetAcctA, budgetUser1))
		})
	}
}

// Gap 3: the upstream fails after it sent the usage. The ledger holds what
// the gateway charged for the call. The run fails, unless the answer had
// its stop reason and only the stream's end is missing.
func TestBudgetGapsFailedAfterUsage(t *testing.T) {
	for _, tc := range budgetDialects {
		s := gapStreams[tc.alias]
		// An answer with its usage and no stop reason.
		unfinished := s.head + s.text + strings.Replace(s.usage, `"stop_reason":"end_turn"`, `"stop_reason":null`, 1)
		for _, c := range []struct {
			name     string
			set      func(p *passStub)
			finished bool
		}{
			{"error event", func(p *passStub) { gapAnswer(p, s.head+s.text+s.finish+s.usage+s.failure) }, false},
			{"broken without a stop reason", func(p *passStub) { gapBreak(p, unfinished) }, false},
			{"broken after the stop reason", func(p *passStub) { gapBreak(p, s.head+s.text+s.finish+s.usage) }, true},
		} {
			t.Run(tc.alias+"/"+c.name, func(t *testing.T) {
				b := newBudgetAssistant(t, budgetAssistantOptions{})
				b.userLimit(t, 1_000_000)
				c.set(b.stub(tc.alias))
				got := b.outcome(t, b.start(budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, tc.alias)))
				if c.finished {
					assert.Empty(t, got.failure)
					assert.Equal(t, "end_turn", got.stop)
				} else {
					assert.NotEmpty(t, got.failure)
					assert.NotEmpty(t, got.run.Error)
					assert.Empty(t, got.stop)
				}
				assert.Equal(t, tc.cost, b.gatewayTotal(t, 1))
				assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, tc.cost), b.spend(t, budgetAcctA, budgetUser1))
				assert.Equal(t, tc.cost, got.run.Usage.CostMicros)
				assert.False(t, got.run.Estimated, "the cost was read")
			})
		}
	}
}

// Gap 3: the upstream's connection breaks before the usage. The run fails,
// and is charged as the last completed call of the alias.
func TestBudgetGapsBrokenBeforeUsage(t *testing.T) {
	for _, tc := range budgetDialects {
		s := gapStreams[tc.alias]
		check := func(t *testing.T, sent string) {
			b := newBudgetAssistant(t, budgetAssistantOptions{})
			b.userLimit(t, 1_000_000)
			b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, tc.alias))
			gapBreak(b.stub(tc.alias), sent)
			session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
			got := b.outcome(t, b.start(budgetAcctA, budgetUser1, session))
			assert.NotEmpty(t, got.failure, "stop reason %q, text %q", got.stop, got.text)
			assert.True(t, got.run.Estimated)
			assert.Equal(t, tc.cost, got.run.Usage.CostMicros)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, tc.cost), b.spend(t, budgetAcctA, budgetUser1))

			// The alias has a price: the caller's next question is answered.
			gapAnswer(b.stub(tc.alias), s.textAnswer())
			b.answered(t, budgetAcctA, budgetUser1, session)
		}
		t.Run(tc.alias+"/in the answer", func(t *testing.T) { check(t, s.head+s.text) })
		if s.finish != "" {
			t.Run(tc.alias+"/after the finish reason", func(t *testing.T) {
				check(t, s.head+s.text+s.finish)
			})
		}
	}
}

// Gap 3: the caller leaves in the middle of an answer, before the call's
// cost is known. The call is charged at the cost of the last completed call
// of its alias in this process, whoever made it, or nothing without one.
// One the caller leaves before anything of the answer arrived is not
// charged (ai.TurnError).
func TestBudgetGapsCallerLeaves(t *testing.T) {
	for _, tc := range budgetDialects {
		for _, c := range []struct {
			name           string
			begun, earlier bool
			want           int64
		}{
			{"mid answer, earlier call", true, true, tc.cost},
			{"mid answer, no earlier call", true, false, 0},
			{"before the answer, earlier call", false, true, 0},
		} {
			t.Run(tc.alias+"/"+c.name, func(t *testing.T) {
				b := newBudgetAssistant(t, budgetAssistantOptions{})
				b.userLimit(t, 1_000_000)
				if c.earlier {
					_, _, run := b.answered(t, budgetAcctA, budgetUser2, b.session(t, budgetAcctA, budgetUser2, tc.alias))
					assert.False(t, run.Estimated)
				}
				session := b.session(t, budgetAcctA, budgetUser1, tc.alias)
				calls := holdCalls(t, b.stub(tc.alias))
				run := b.start(budgetAcctA, budgetUser1, session)
				call := gapReceive(t, calls, "the run's call")
				if c.begun {
					call.part <- gapStreams[tc.alias].opening
					gapReceive(t, run.speaking, "the first text")
				}
				run.leave()
				gapReceive(t, call.left, "the gateway to give the call up")
				got := b.outcome(t, run)
				b.gw.waitUsage(t, b.sent.count())
				t.Logf("the gateway charged %d, estimated %v", b.gw.usage.last(t).Usage.CostMicros, b.gw.usage.last(t).Estimated)

				assert.NotEmpty(t, got.run.Error)
				assert.Equal(t, c.want > 0, got.run.Estimated)
				assert.Equal(t, c.want, got.run.Usage.CostMicros)
				assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, c.want), b.spend(t, budgetAcctA, budgetUser1))
				assert.Zero(t, b.budgets.InFlight(budgetAcctA, budgetUser1), "the slot is given back")
			})
		}
	}
}

// Gap 5: with the budgets required, a store that fails and budgets that
// were never opened refuse a message; without, it is answered.
func TestBudgetGapsUnavailable(t *testing.T) {
	const alias = "smart"
	for _, tc := range []struct {
		name string
		none bool // Options.Budgets nil, in place of a closed store
	}{{"store closed", false}, {"no budgets", true}} {
		for _, required := range []bool{true, false} {
			name := tc.name + "/optional"
			if required {
				name = tc.name + "/required"
			}
			t.Run(name, func(t *testing.T) {
				b := newBudgetAssistant(t, budgetAssistantOptions{instance: func(_ *budgetAssistant, o *instance.Options) {
					o.BudgetsRequired = required
					if tc.none {
						o.Budgets = nil
					}
				}})
				session := b.session(t, budgetAcctA, budgetUser1, alias)
				if !tc.none {
					require.NoError(t, b.store.Close())
				}
				if required {
					b.turnedAway(t, budgetAcctA, budgetUser1, session, http.StatusServiceUnavailable,
						ai.ErrLimiterUnavailable.Error(), ai.StopReasonBudgetUnavailable)
					return
				}
				got := b.outcome(t, b.start(budgetAcctA, budgetUser1, session))
				assert.Equal(t, "from messages", got.text)
				assert.Equal(t, "end_turn", got.stop)
				assert.Equal(t, 1, b.sent.count())
			})
		}
	}
}

// Gap 5: a store that fails while a run is in its first call ends the run
// there when the budgets are required, and not when they are optional.
func TestBudgetGapsUnavailableMidRun(t *testing.T) {
	const alias = "smart"
	s := gapStreams[alias]
	for _, required := range []bool{true, false} {
		name := "optional"
		if required {
			name = "required"
		}
		t.Run(name, func(t *testing.T) {
			b := newBudgetAssistant(t, budgetAssistantOptions{instance: func(_ *budgetAssistant, o *instance.Options) { o.BudgetsRequired = required }})
			calls := holdCalls(t, b.stub(alias))
			run := b.start(budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, alias))
			call := gapReceive(t, calls, "the run's call")
			require.NoError(t, b.store.Close())
			call.answer <- s.toolAnswer()
			if !required {
				gapReceive(t, calls, "the run's second call").answer <- s.textAnswer()
				got := b.outcome(t, run)
				assert.Equal(t, "end_turn", got.stop)
				assert.Equal(t, 2, got.run.Turns)
				return
			}
			got := b.outcome(t, run)
			assert.Equal(t, ai.StopReasonBudgetUnavailable, got.stop)
			assert.Equal(t, ai.ErrLimiterUnavailable.Error(), got.text)
			assert.Equal(t, 1, got.run.Turns)
			assert.Equal(t, 1, b.sent.count())
		})
	}
}

// Gap 2: a run stops before the turn that, at the cost of its last one,
// would reach the limit, so it ends below it.
func TestBudgetGapsProjection(t *testing.T) {
	for _, tc := range budgetDialects {
		t.Run(tc.alias, func(t *testing.T) {
			b := newBudgetAssistant(t, budgetAssistantOptions{})
			gapAnswer(b.stub(tc.alias), gapStreams[tc.alias].toolAnswer())
			limit := tc.cost * 5 / 2
			b.userLimit(t, limit)
			text, stop, run := b.answered(t, budgetAcctA, budgetUser1, b.session(t, budgetAcctA, budgetUser1, tc.alias))
			assert.Equal(t, ai.StopReasonBudget, stop)
			assert.Contains(t, text, "your daily assistant budget of $"+budget.FormatUSD(limit)+" is spent")
			assert.Equal(t, 2, b.upstreamCalls())
			assert.Equal(t, 2, run.Turns)
			assert.Equal(t, 2*tc.cost, run.Usage.CostMicros)
			spent := b.spend(t, budgetAcctA, budgetUser1)
			assert.Equal(t, budgetSpend(budgetAcctA, budgetUser1, b.gatewayTotal(t, 2)), spent)
			assert.Equal(t, 2*tc.cost, spent.DayMicros)
			assert.Less(t, spent.DayMicros, limit)
		})
	}
}
