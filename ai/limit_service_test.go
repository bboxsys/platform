package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLimiter answers each question with answer and keeps what it was
// asked.
type fakeLimiter struct {
	mu      sync.Mutex
	answer  func(spentMicros int64) error
	callers []Caller
	spent   []int64
}

func (f *fakeLimiter) Allow(_ context.Context, c Caller, spentMicros int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callers = append(f.callers, c)
	f.spent = append(f.spent, spentMicros)
	return f.answer(spentMicros)
}

func (f *fakeLimiter) asked() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.spent...)
}

// overBudget is a refusal, wrapped as a limiter may return it.
func overBudget(wait time.Duration) (*LimitError, error) {
	e := &LimitError{Scope: LimitScopeUser, Period: LimitPeriodDay, LimitMicros: 5_000_000, SpentMicros: 5_000_000, RetryAt: time.Now().Add(wait)}
	return e, fmt.Errorf("limiter: %w", e)
}

func refuseAlways(err error) func(int64) error { return func(int64) error { return err } }

// refuseFrom allows a run to start and refuses once it has cost micros.
func refuseFrom(micros int64, err error) func(int64) error {
	return func(spent int64) error {
		if spent >= micros {
			return err
		}
		return nil
	}
}

func costTurn(t *Turn, micros int64) *Turn {
	t.Usage.CostMicros = micros
	return t
}

func (h *serviceHarness) limited(answer func(int64) error) (*fakeLimiter, *fakeUsage) {
	l, sink := &fakeLimiter{answer: answer}, &fakeUsage{}
	h.svc.opts.Limiter, h.svc.opts.Usage = l, sink
	return l, sink
}

func (h *serviceHarness) turnsAsked() int {
	h.provider.mu.Lock()
	defer h.provider.mu.Unlock()
	return len(h.provider.inputs)
}

func (h *serviceHarness) stored(id string) *Session {
	h.t.Helper()
	s, err := h.svc.opts.Sessions.Get(context.Background(), "ACCT", "alice", id)
	require.NoError(h.t, err)
	return s
}

// lineCounter counts the log lines with one message.
type lineCounter struct {
	mu   sync.Mutex
	want string
	n    int
}

func (c *lineCounter) Run(_ *zerolog.Event, _ zerolog.Level, msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.Contains(msg, c.want) {
		c.n++
	}
}

func (c *lineCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// dangle leaves the session as an interrupted run does: its last message
// has an unanswered call, which a run would repair.
func (h *serviceHarness) dangle(id string) *Session {
	h.t.Helper()
	s := h.stored(id)
	s.Messages = append(s.Messages,
		h.provider.UserMessage("earlier"),
		Message{Role: RoleAssistant, Content: json.RawMessage(`{"assistant":true}`), ToolCalls: []ToolCall{call("c0", "echo", `{}`)}})
	require.NoError(h.t, h.svc.opts.Sessions.Put(context.Background(), s))
	return h.stored(id)
}

func assertRefusalRecord(t *testing.T, sink *fakeUsage, sessionID string) {
	t.Helper()
	runs := sink.all()
	require.Len(t, runs, 1)
	r := runs[0]
	assert.Equal(t, StopReasonBudget, r.StopReason)
	assert.Equal(t, sessionID, r.SessionID)
	assert.Equal(t, "ACCT", r.AccountID)
	assert.Equal(t, "alice", r.UserID)
	assert.Equal(t, "claude", r.Credential)
	assert.Equal(t, "fake-1", r.Model)
	assert.Zero(t, r.Turns)
	assert.Zero(t, r.ToolCalls)
	assert.Equal(t, Usage{}, r.Usage)
	assert.Empty(t, r.Error)
	assert.False(t, r.Started.IsZero())
}

func TestLimiterRefusesAMessage(t *testing.T) {
	h := newServiceHarness(t)
	before := h.dangle(h.newSession().ID)
	refusal, err := overBudget(90 * time.Second)
	limiter, sink := h.limited(refuseAlways(err))

	rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+before.ID+"/messages", `{"content":"hi"}`)
	require.Equal(t, http.StatusTooManyRequests, rr.Code, rr.Body.String())
	assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	wait, convErr := strconv.Atoi(rr.Header().Get("Retry-After"))
	require.NoError(t, convErr)
	assert.InDelta(t, 90, wait, 2)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(t, map[string]string{"error": refusal.Error()}, body, "the sentence alone, without the limiter's wrapping")

	assertRefusalRecord(t, sink, before.ID)
	assert.Equal(t, before, h.stored(before.ID), "a refused run leaves the session as it was")
	assert.Zero(t, h.turnsAsked())
	assert.Equal(t, []int64{0}, limiter.asked())
	assert.Equal(t, []Caller{alice}, limiter.callers)

	// The session is unlocked and usable once the budget allows it.
	h.svc.opts.Limiter = nil
	h.runWorks(before.ID)
}

func TestLimiterRefusesATurn(t *testing.T) {
	refusal, err := overBudget(time.Hour)

	t.Run("a session of the caller", func(t *testing.T) {
		h := newTurnHarness(t)
		before := h.dangle(h.newSession().ID)
		_, sink := h.limited(refuseAlways(err))
		out, got := h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: before.ID, Prompt: "hi"})
		var limit *LimitError
		require.ErrorAs(t, got, &limit)
		assert.Same(t, refusal, limit)
		assert.Equal(t, refusal.Error(), got.Error())
		assert.Equal(t, TurnResult{SessionID: before.ID, StopReason: StopReasonBudget}, out)
		assertRefusalRecord(t, sink, before.ID)
		assert.Equal(t, before, h.stored(before.ID))
		assert.Zero(t, h.turnsAsked())
		assert.True(t, h.svc.lock(runKey(alice, before.ID)), "the session is unlocked")
	})

	t.Run("a new session is not created", func(t *testing.T) {
		h := newTurnHarness(t)
		_, sink := h.limited(refuseAlways(err))
		out, got := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi"})
		var limit *LimitError
		require.ErrorAs(t, got, &limit)
		assert.Equal(t, TurnResult{StopReason: StopReasonBudget}, out)
		assertRefusalRecord(t, sink, "")
		list, listErr := h.svc.opts.Sessions.List(context.Background(), "ACCT", "alice")
		require.NoError(t, listErr)
		assert.Empty(t, list)
		assert.Zero(t, h.turnsAsked())
	})
}

func TestLimiterFailureLetsTheRunGoOn(t *testing.T) {
	answers := map[string]func(int64) error{
		"error":               refuseAlways(errors.New("the store is closed")),
		"panic":               func(int64) error { panic("limiter exploded") },
		"a nil LimitError":    refuseAlways((*LimitError)(nil)),
		"a context that ends": refuseAlways(context.DeadlineExceeded),
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			h := newTurnHarness(t)
			lines := &lineCounter{want: "run limiter failed"}
			h.svc.opts.Logger = logger.NewLoggerWithHook("test", "ai", lines)
			limiter, sink := h.limited(answer)
			steps := []scriptStep{
				{turn: toolUseTurn(call("c1", "echo", `{}`))},
				{turn: toolUseTurn(call("c2", "echo", `{}`))},
				{turn: endTurn("done")},
			}
			h.script(steps...)
			out, err := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi"})
			require.NoError(t, err)
			assert.Equal(t, "done", out.Text)
			assert.Equal(t, "end_turn", out.StopReason)
			assert.Len(t, limiter.asked(), 3)
			assert.Equal(t, 1, lines.count(), "logged once per run")

			h.script(steps...)
			rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+out.SessionID+"/messages", `{"content":"again"}`)
			assert.Equal(t, http.StatusOK, rr.Code)
			assert.Equal(t, 2, lines.count(), "and once for the next run")
			runs := sink.all()
			require.Len(t, runs, 2)
			assert.Equal(t, "end_turn", runs[1].StopReason)
			assert.Equal(t, 3, runs[1].Turns)
		})
	}
}

// assertAnswered fails when a message asks for a call the next message
// does not answer, a history the model APIs reject.
func assertAnswered(t *testing.T, messages []Message) {
	t.Helper()
	for i, m := range messages {
		if m.Role != RoleAssistant || len(m.ToolCalls) == 0 {
			continue
		}
		if !assert.Less(t, i+1, len(messages), "message %d has unanswered calls", i) {
			return
		}
		next := messages[i+1]
		assert.Equal(t, RoleUser, next.Role)
		require.Len(t, next.ToolResults, len(m.ToolCalls))
		for j, c := range m.ToolCalls {
			assert.Equal(t, c.ID, next.ToolResults[j].ID)
		}
	}
}

func TestLimiterEndsAMessageBetweenTurns(t *testing.T) {
	h := newServiceHarness(t)
	session := h.newSession()
	refusal, err := overBudget(time.Hour)
	limiter, sink := h.limited(refuseFrom(700, err))
	h.script(
		scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{"text":"x"}`)), 700)},
		scriptStep{turn: endTurn("never reached")})

	rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+session.ID+"/messages", `{"content":"hi"}`)
	require.Equal(t, http.StatusOK, rr.Code)
	events, _ := parseSSE(t, rr.Body.String())
	assert.Equal(t, []string{"usage", "tool_use", "tool_result", "text", "done"}, eventTypes(events))
	assert.Equal(t, refusal.Error(), events[3].Text)
	assert.Equal(t, StopReasonBudget, events[4].StopReason)
	assert.Equal(t, 1, h.turnsAsked(), "the model is not called again")
	assert.Equal(t, []int64{0, 1400}, limiter.asked(), "the run's cost and one turn more like the last")

	runs := sink.all()
	require.Len(t, runs, 1)
	assert.Equal(t, StopReasonBudget, runs[0].StopReason)
	assert.Empty(t, runs[0].Error)
	assert.Equal(t, 1, runs[0].Turns)
	assert.Equal(t, 1, runs[0].ToolCalls)
	assert.Equal(t, Usage{InputTokens: 10, OutputTokens: 5, CostMicros: 700}, runs[0].Usage)

	stored := h.stored(session.ID)
	require.Len(t, stored.Messages, 4)
	assertAnswered(t, stored.Messages)
	last := stored.Messages[3]
	assert.Equal(t, RoleAssistant, last.Role)
	assert.Equal(t, refusal.Error(), last.Text)
	assert.False(t, last.CreatedAt.IsZero())
	assert.Equal(t, int64(700), stored.Usage.CostMicros)

	// The conversation goes on once the budget allows it.
	h.svc.opts.Limiter = nil
	h.script(scriptStep{turn: endTurn("welcome back")})
	out, turnErr := h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: session.ID, Prompt: "and now?"})
	require.NoError(t, turnErr)
	assert.Equal(t, "welcome back", out.Text)
	assertAnswered(t, h.lastInput().Messages)
}

func TestLimiterEndsATurnBetweenTurns(t *testing.T) {
	h := newTurnHarness(t)
	refusal, err := overBudget(time.Hour)
	limiter, sink := h.limited(refuseFrom(900, err))
	h.script(
		scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)},
		scriptStep{turn: costTurn(toolUseTurn(call("c2", "echo", `{}`), call("c3", "echo", `{}`)), 500)},
		scriptStep{turn: endTurn("never reached")})
	out, turnErr := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi"})
	require.NoError(t, turnErr, "a run that started is no error")
	assert.Equal(t, refusal.Error(), out.Text)
	assert.Equal(t, StopReasonBudget, out.StopReason)
	assert.Empty(t, out.Error)
	assert.Equal(t, int64(900), out.Usage.CostMicros)
	assert.Equal(t, []int64{0, 800, 1400}, limiter.asked(), "the run's cost so far and one turn more like the last")
	assert.Equal(t, 2, h.turnsAsked())
	require.Len(t, sink.all(), 1)
	assert.Equal(t, 2, sink.all()[0].Turns)
	assertAnswered(t, h.stored(out.SessionID).Messages)

	// Each run starts from zero, whatever the session has cost.
	h.script(scriptStep{turn: endTurn("ok")})
	_, turnErr = h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: out.SessionID, Prompt: "more"})
	require.NoError(t, turnErr)
	assert.Equal(t, []int64{0, 800, 1400, 0}, limiter.asked())
}

func TestRetryAfter(t *testing.T) {
	assert.EqualValues(t, 0, retryAfter(&LimitError{}), "no end named")
	assert.EqualValues(t, 1, retryAfter(&LimitError{RetryAt: time.Now().Add(-time.Minute)}), "a period just over")
	assert.EqualValues(t, 1, retryAfter(&LimitError{RetryAt: time.Now().Add(300 * time.Millisecond)}), "rounded up")
}

// fakeMeter is a fakeLimiter that is a RunMeter too. A nil begin or
// charge admits, or charges, everything.
type fakeMeter struct {
	fakeLimiter
	begin   func() error
	charge  func(micros int64) error
	begun   []bool
	ended   int
	charged []int64
	started []time.Time
	ctxErrs []error
}

func (f *fakeMeter) Begin(_ context.Context, _ Caller, costed bool) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begun = append(f.begun, costed)
	if f.begin != nil {
		if err := f.begin(); err != nil {
			return nil, err
		}
	}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ended++
	}, nil
}

func (f *fakeMeter) Charge(ctx context.Context, _ Caller, started time.Time, micros int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.charged = append(f.charged, micros)
	f.started = append(f.started, started)
	f.ctxErrs = append(f.ctxErrs, ctx.Err())
	if f.charge != nil {
		return f.charge(micros)
	}
	return nil
}

// counts is how many runs were begun and ended.
func (f *fakeMeter) counts() (begun, ended int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.begun), f.ended
}

func (f *fakeMeter) charges() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.charged...)
}

// costedScripted is a scripted provider whose calls report their cost.
// With partial set, a call that fails had reported that usage.
type costedScripted struct {
	*scriptedProvider
	partial *Usage
}

func (p *costedScripted) ReportsCost() bool { return true }

func (p *costedScripted) Turn(ctx context.Context, in TurnInput, emit func(Event)) (*Turn, error) {
	t, err := p.scriptedProvider.Turn(ctx, in, emit)
	if err != nil && p.partial != nil {
		err = fmt.Errorf("stream: %w", &TurnError{Usage: *p.partial, Err: err})
	}
	return t, err
}

// newMeteredHarness is the turn harness on a cost-reporting provider with
// a meter that allows everything.
func newMeteredHarness(t *testing.T) (*serviceHarness, *fakeMeter, *fakeUsage, *costedScripted) {
	t.Helper()
	h := newTurnHarness(t)
	p := &costedScripted{scriptedProvider: h.provider}
	h.svc.opts.Providers[ProviderAnthropic] = func(Credential) (Provider, error) { return p, nil }
	m, sink := &fakeMeter{fakeLimiter: fakeLimiter{answer: refuseAlways(nil)}}, &fakeUsage{}
	h.svc.opts.Limiter, h.svc.opts.Usage = m, sink
	return h, m, sink, p
}

func (h *serviceHarness) send(id string) *httptest.ResponseRecorder {
	return h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+id+"/messages", `{"content":"hi"}`)
}

func (h *serviceHarness) turn(ctx context.Context, id string) (TurnResult, error) {
	return h.svc.Turn(ctx, alice, TurnRequest{SessionID: id, Prompt: "hi"})
}

// entries are the two ways a run starts; each runs one prompt to its end.
var entries = map[string]func(h *serviceHarness, ctx context.Context, id string){
	"SendMessage": func(h *serviceHarness, ctx context.Context, id string) {
		h.router.ServeHTTP(httptest.NewRecorder(), h.request(ctx, "alice", http.MethodPost, "/api/v1/ai/sessions/"+id+"/messages", `{"content":"hi"}`))
	},
	"Turn": func(h *serviceHarness, ctx context.Context, id string) { h.turn(ctx, id) }, //nolint:errcheck
}

func TestMeterChargesEachCall(t *testing.T) {
	for name, run := range entries {
		t.Run(name, func(t *testing.T) {
			h, m, sink, _ := newMeteredHarness(t)
			id := h.newSession().ID
			h.script(
				scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)},
				scriptStep{turn: costTurn(toolUseTurn(call("c2", "echo", `{}`)), 500)},
				scriptStep{turn: costTurn(endTurn("done"), 60)})
			run(h, context.Background(), id)
			assert.Equal(t, []int64{400, 500, 60}, m.charges())
			assert.Equal(t, []int64{0, 400, 500}, m.asked(), "the last call alone: the rest is in the ledger")
			assert.Equal(t, []bool{true}, m.begun)
			assert.Equal(t, 1, m.ended)
			runs := sink.all()
			require.Len(t, runs, 1)
			assert.True(t, runs[0].Metered)
			assert.False(t, runs[0].Estimated)
			assert.EqualValues(t, 960, runs[0].Usage.CostMicros)
			for _, at := range m.started {
				assert.Equal(t, runs[0].Started, at, "every call is charged to the run's start")
			}
		})
	}
}

func TestMeterProjectionStopsBeforeTheCall(t *testing.T) {
	h, m, _, _ := newMeteredHarness(t)
	refusal, err := overBudget(time.Hour)
	m.answer = refuseFrom(500, err)
	h.script(
		scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)},
		scriptStep{turn: costTurn(toolUseTurn(call("c2", "echo", `{}`)), 500)},
		scriptStep{turn: endTurn("never reached")})
	out, turnErr := h.turn(context.Background(), "")
	require.NoError(t, turnErr)
	assert.Equal(t, StopReasonBudget, out.StopReason)
	assert.Equal(t, refusal.Error(), out.Text)
	assert.Equal(t, 2, h.turnsAsked())
}

func TestLimiterThatIsNoMeter(t *testing.T) {
	h, _, sink, _ := newMeteredHarness(t)
	limiter := &fakeLimiter{answer: refuseAlways(nil)}
	h.svc.opts.Limiter = limiter
	h.script(scriptStep{turn: costTurn(endTurn("done"), 60)})
	_, err := h.turn(context.Background(), "")
	require.NoError(t, err)
	require.Len(t, sink.all(), 1)
	assert.False(t, sink.all()[0].Metered, "the sink charges the record")
	assert.Equal(t, []int64{0}, limiter.asked())
}

func TestMeterCostedFollowsTheProvider(t *testing.T) {
	h := newTurnHarness(t)
	m := &fakeMeter{fakeLimiter: fakeLimiter{answer: refuseAlways(nil)}}
	h.svc.opts.Limiter = m
	h.script(scriptStep{turn: endTurn("done")})
	_, err := h.turn(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, []bool{false}, m.begun)
	assert.Equal(t, []int64{0}, m.charges())
}

// TestMeterEndsEveryRun: one end for one Begin, however the run ends.
func TestMeterEndsEveryRun(t *testing.T) {
	_, over := overBudget(time.Hour)
	tests := []struct {
		name  string
		setup func(h *serviceHarness, m *fakeMeter)
		steps []scriptStep
		// leave cancels the caller's context once the model was called.
		leave bool
	}{
		{name: "done", steps: []scriptStep{{turn: endTurn("done")}}},
		{name: "a provider error", steps: []scriptStep{{err: errors.New("boom")}}},
		{name: "a panic in the run", steps: []scriptStep{{panic: true}}},
		{name: "the caller leaves mid-call", steps: []scriptStep{{blockUntilClose: true}}, leave: true},
		{name: "a refusal between turns", setup: func(_ *serviceHarness, m *fakeMeter) { m.answer = refuseFrom(1, over) },
			steps: []scriptStep{{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 5)}}},
		{name: "a refusal from Charge", setup: func(_ *serviceHarness, m *fakeMeter) {
			m.charge = func(int64) error { return &UncostedError{Scope: LimitScopeUser} }
		}, steps: []scriptStep{{turn: endTurn("done")}}},
		{name: "the setup fails", setup: func(h *serviceHarness, _ *fakeMeter) {
			h.svc.opts.Tools = func(context.Context, Caller) ([]Tool, error) { return nil, errors.New("no tools") }
		}},
		{name: "the agent is refused", setup: func(h *serviceHarness, _ *fakeMeter) {
			h.svc.opts.Tools = func(context.Context, Caller) ([]Tool, error) {
				return []Tool{echoTool("x", true), echoTool("x", true)}, nil
			}
		}},
	}
	for _, tt := range tests {
		for entry, run := range entries {
			t.Run(tt.name+"/"+entry, func(t *testing.T) {
				h, m, sink, _ := newMeteredHarness(t)
				id := h.newSession().ID
				if tt.setup != nil {
					tt.setup(h, m)
				}
				h.script(tt.steps...)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tt.leave {
					go func() {
						for h.turnsAsked() == 0 {
							time.Sleep(time.Millisecond)
						}
						cancel()
					}()
				}
				run(h, ctx, id)
				begun, ended := m.counts()
				assert.Equal(t, 1, begun)
				assert.Equal(t, 1, ended)
				require.Len(t, sink.all(), 1)
				assert.True(t, sink.all()[0].Metered)
				assert.True(t, h.svc.lock(runKey(alice, id)), "the session is unlocked")
			})
		}
	}

	t.Run("the session cannot be stored", func(t *testing.T) {
		h, m, _, _ := newMeteredHarness(t)
		h.svc.opts.Sessions = failingPut{h.svc.opts.Sessions}
		_, err := h.turn(context.Background(), "")
		require.Error(t, err)
		begun, ended := m.counts()
		assert.Equal(t, []int{1, 1}, []int{begun, ended})
	})
	for name, setup := range map[string]func(*fakeMeter){
		"Begin refused": func(m *fakeMeter) { m.begin = func() error { return &InFlightError{Max: 4} } },
		"Allow refused": func(m *fakeMeter) { m.answer = refuseAlways(over) },
	} {
		t.Run(name, func(t *testing.T) {
			h, m, _, _ := newMeteredHarness(t)
			setup(m)
			_, err := h.turn(context.Background(), "")
			require.Error(t, err)
			_, ended := m.counts()
			assert.Zero(t, ended)
		})
	}
}

type failingPut struct{ SessionStore }

func (failingPut) Put(context.Context, *Session) error { return errors.New("disk full") }

// panickyWriter panics on the first event written to it.
type panickyWriter struct{ *httptest.ResponseRecorder }

func (panickyWriter) Write([]byte) (int, error) { panic(http.ErrAbortHandler) }

// TestMeterEndsAfterTheHandlerPanicked: the run is over before its place
// is given up, though the request's own goroutine broke.
func TestMeterEndsAfterTheHandlerPanicked(t *testing.T) {
	h, m, _, _ := newMeteredHarness(t)
	id := h.newSession().ID
	h.script(
		scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 7)},
		scriptStep{blockUntilClose: true})
	r := h.request(context.Background(), "alice", http.MethodPost, "/api/v1/ai/sessions/"+id+"/messages", `{"content":"hi"}`)
	assert.Panics(t, func() { h.router.ServeHTTP(panickyWriter{httptest.NewRecorder()}, r) })
	begun, ended := m.counts()
	assert.Equal(t, []int{1, 1}, []int{begun, ended})
	assert.Equal(t, int64(7), m.charges()[0])
	assert.True(t, h.svc.lock(runKey(alice, id)))
}

func TestFailedCallWithUsageIsCounted(t *testing.T) {
	partial := Usage{InputTokens: 9, OutputTokens: 1, CostMicros: 33}
	for entry, run := range entries {
		for _, leave := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/leave=%v", entry, leave), func(t *testing.T) {
				h, m, sink, p := newMeteredHarness(t)
				p.partial = &partial
				id := h.newSession().ID
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				step := scriptStep{err: errors.New("stream broke")}
				if leave {
					step = scriptStep{blockUntilClose: true}
					go func() {
						for h.turnsAsked() == 0 {
							time.Sleep(time.Millisecond)
						}
						cancel()
					}()
				}
				h.script(step)
				run(h, ctx, id)
				assert.Equal(t, []int64{33}, m.charges())
				assert.Equal(t, []error{nil}, m.ctxErrs, "the caller leaving does not cancel the charge")
				require.Len(t, sink.all(), 1)
				rec := sink.all()[0]
				assert.Equal(t, partial, rec.Usage)
				assert.NotEmpty(t, rec.Error)
				assert.False(t, rec.Estimated, "a reported cost is no estimate")
				assert.EqualValues(t, 33, h.stored(id).Usage.CostMicros)
			})
		}
	}
}

func TestFailedCallWithoutCostIsEstimated(t *testing.T) {
	for _, metered := range []bool{true, false} {
		t.Run(fmt.Sprintf("metered=%v", metered), func(t *testing.T) {
			h, m, sink, p := newMeteredHarness(t)
			if !metered {
				h.svc.opts.Limiter = nil
			}
			last := func() RunRecord { runs := sink.all(); return runs[len(runs)-1] }

			h.script(scriptStep{err: errors.New("boom")})
			_, err := h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.Empty(t, m.charges(), "no completed call to go by")
			assert.False(t, last().Estimated)
			assert.Zero(t, last().Turns)

			h.script(
				scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)},
				scriptStep{turn: costTurn(endTurn("ok"), 250)})
			_, err = h.turn(context.Background(), "")
			require.NoError(t, err)

			// A call that was refused or never reached the model cost
			// nothing: a plain error is not estimated.
			h.script(scriptStep{err: errors.New("boom")})
			out, err := h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.Zero(t, out.Usage.CostMicros)
			assert.False(t, last().Estimated)

			// One whose answer had begun, with no usage yet, is.
			p.partial = &Usage{}
			h.script(scriptStep{err: errors.New("boom")})
			out, err = h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.EqualValues(t, 250, out.Usage.CostMicros)
			assert.EqualValues(t, 250, last().Usage.CostMicros)
			assert.True(t, last().Estimated)

			// A failed call that reported a cost of nothing is not estimated.
			p.partial = &Usage{InputTokens: 4, CostReported: true}
			h.script(scriptStep{err: errors.New("boom")})
			_, err = h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.Equal(t, Usage{InputTokens: 4, CostReported: true}, last().Usage)
			assert.False(t, last().Estimated)

			// Tokens that came without their cost keep the tokens.
			p.partial = &Usage{InputTokens: 9}
			h.script(scriptStep{err: errors.New("boom")})
			_, err = h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.Equal(t, Usage{InputTokens: 9, CostMicros: 250}, last().Usage)

			// The caller leaves mid-call, once the answer had begun.
			p.partial = &Usage{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.script(scriptStep{blockUntilClose: true})
			go func() {
				for h.turnsAsked() == 0 {
					time.Sleep(time.Millisecond)
				}
				cancel()
			}()
			_, err = h.turn(ctx, "")
			require.NoError(t, err)
			assert.EqualValues(t, 250, last().Usage.CostMicros)
			assert.True(t, last().Estimated)
			if metered {
				assert.Equal(t, []int64{400, 250, 250, 250, 250}, m.charges())
			}
		})
	}
}

// TestCallNotSentCostsNothing: the caller leaves while the limiter is
// asked between two calls.
func TestCallNotSentCostsNothing(t *testing.T) {
	h, m, sink, _ := newMeteredHarness(t)
	h.svc.opts.LimiterRequired = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.answer = func(spent int64) error {
		if spent == 0 {
			return nil
		}
		cancel()
		time.Sleep(50 * time.Millisecond) // until the run is cancelled too
		return context.Canceled
	}
	h.script(scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)}, scriptStep{turn: endTurn("never reached")})
	out, err := h.turn(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, 1, h.turnsAsked())
	assert.Equal(t, []int64{400}, m.charges())
	assert.Equal(t, context.Canceled.Error(), out.Error, "cancelled, not a failing limiter")
	assert.False(t, sink.all()[0].Estimated)
}

func TestCallCostsAreBounded(t *testing.T) {
	h := newTurnHarness(t)
	for i := range maxCallCosts + 1 {
		h.svc.rememberCallCost(callCostKey("p", strconv.Itoa(i)), 5)
	}
	h.svc.rememberCallCost(callCostKey("p", "1"), 6)
	assert.Len(t, h.svc.callCosts, maxCallCosts)
	assert.Len(t, h.svc.callCostKeys, maxCallCosts)
	assert.Zero(t, h.svc.lastCallCost(callCostKey("p", "0")))
	assert.EqualValues(t, 6, h.svc.lastCallCost(callCostKey("p", "1")))
}

func TestRefusalsBeforeARun(t *testing.T) {
	broken := errors.New("the store is closed")
	tests := []struct {
		name     string
		setup    func(m *fakeMeter)
		required bool
		want     error
		status   int
		retry    string
		reason   string
	}{
		{name: "in flight", setup: func(m *fakeMeter) { m.begin = func() error { return &InFlightError{Max: 4} } },
			want: &InFlightError{Max: 4}, status: http.StatusTooManyRequests, retry: "1", reason: StopReasonInFlight},
		{name: "uncosted", setup: func(m *fakeMeter) { m.begin = func() error { return &UncostedError{Scope: LimitScopeAccount} } },
			want: &UncostedError{Scope: LimitScopeAccount}, status: http.StatusConflict, reason: StopReasonUncosted},
		{name: "Allow fails", setup: func(m *fakeMeter) { m.answer = refuseAlways(broken) }, required: true,
			want: ErrLimiterUnavailable, status: http.StatusServiceUnavailable, reason: StopReasonBudgetUnavailable},
		{name: "Allow panics", setup: func(m *fakeMeter) { m.answer = func(int64) error { panic("limiter exploded") } }, required: true,
			want: ErrLimiterUnavailable, status: http.StatusServiceUnavailable, reason: StopReasonBudgetUnavailable},
		{name: "Begin fails", setup: func(m *fakeMeter) { m.begin = func() error { return broken } }, required: true,
			want: ErrLimiterUnavailable, status: http.StatusServiceUnavailable, reason: StopReasonBudgetUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, m, sink, _ := newMeteredHarness(t)
			lines := &lineCounter{want: "run limiter failed"}
			h.svc.opts.Logger = logger.NewLoggerWithHook("test", "ai", lines)
			before := h.dangle(h.newSession().ID)
			tt.setup(m)
			h.svc.opts.LimiterRequired = tt.required

			rr := h.send(before.ID)
			assert.Equal(t, tt.status, rr.Code)
			assert.Equal(t, tt.retry, rr.Header().Get("Retry-After"))
			assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, tt.want.Error()), rr.Body.String())

			out, err := h.turn(context.Background(), before.ID)
			assert.Equal(t, tt.want, err)
			assert.Equal(t, TurnResult{SessionID: before.ID, StopReason: tt.reason}, out)
			out, err = h.turn(context.Background(), "")
			assert.Equal(t, tt.want, err)
			assert.Equal(t, TurnResult{StopReason: tt.reason}, out)

			runs := sink.all()
			require.Len(t, runs, 3)
			for _, r := range runs {
				assert.Equal(t, tt.reason, r.StopReason)
				assert.Zero(t, r.Turns)
				assert.Empty(t, r.Error)
			}
			assert.Equal(t, before, h.stored(before.ID), "the session is left as it was")
			assert.Zero(t, h.turnsAsked())
			assert.Zero(t, m.ended)
			if tt.required {
				assert.Equal(t, 3, lines.count(), "once per run")
			} else {
				assert.Zero(t, lines.count(), "a refusal is no failure")
			}
		})
	}
}

func TestStopsDuringARun(t *testing.T) {
	broken := errors.New("the store is closed")
	uncosted := &UncostedError{Scope: LimitScopeUser}
	refuseCharge := func(err error) func(*fakeMeter) {
		return func(m *fakeMeter) { m.charge = func(int64) error { return err } }
	}
	tools := []scriptStep{{turn: toolUseTurn(call("c1", "echo", `{}`), call("c2", "write", `{}`))}, {turn: endTurn("never reached")}}
	tests := []struct {
		name     string
		setup    func(m *fakeMeter)
		steps    []scriptStep
		required bool
		want     error
		reason   string
		events   []string
	}{
		{name: "uncosted with pending calls", setup: refuseCharge(uncosted), steps: tools, want: uncosted, reason: StopReasonUncosted,
			events: []string{"usage", "text", "done"}},
		{name: "Charge fails", setup: refuseCharge(broken), steps: tools, required: true, want: ErrLimiterUnavailable, reason: StopReasonBudgetUnavailable,
			events: []string{"usage", "text", "done"}},
		{name: "Allow fails", setup: func(m *fakeMeter) { m.answer = refuseFrom(1, broken) }, required: true,
			steps: []scriptStep{{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 5)}, {turn: endTurn("never reached")}},
			want:  ErrLimiterUnavailable, reason: StopReasonBudgetUnavailable,
			events: []string{"usage", "tool_use", "tool_result", "text", "done"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, m, sink, _ := newMeteredHarness(t)
			id := h.newSession().ID
			tt.setup(m)
			h.svc.opts.LimiterRequired = tt.required
			h.script(tt.steps...)
			rr := h.send(id)
			require.Equal(t, http.StatusOK, rr.Code)
			events, _ := parseSSE(t, rr.Body.String())
			require.Equal(t, tt.events, eventTypes(events))
			assert.Equal(t, tt.want.Error(), events[len(events)-2].Text)
			assert.Equal(t, tt.reason, events[len(events)-1].StopReason)
			assert.NotContains(t, rr.Body.String(), broken.Error())
			assert.Equal(t, 1, h.turnsAsked(), "the model is not called again")

			stored := h.stored(id)
			assertAnswered(t, stored.Messages)
			last := stored.Messages[len(stored.Messages)-1]
			assert.Equal(t, RoleAssistant, last.Role)
			assert.Equal(t, tt.want.Error(), last.Text)

			h.script(tt.steps...)
			out, err := h.turn(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, tt.reason, out.StopReason)
			assert.Equal(t, tt.want.Error(), out.Text)
			for _, r := range sink.all() {
				assert.Equal(t, tt.reason, r.StopReason)
				assert.Equal(t, 1, r.Turns)
				assert.Empty(t, r.Error)
			}
		})
	}
}

// TestAFinalAnswerStandsWhenItsChargeIsRefused: a stop keeps the run from
// calling the model again, and an answer that asked for no tool was its
// last call anyway. It stays the run's answer, with nothing appended, for
// an uncosted call as for a meter that failed.
func TestAFinalAnswerStandsWhenItsChargeIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		required bool
	}{
		"uncosted":         {err: &UncostedError{Scope: LimitScopeUser}},
		"the meter failed": {err: errors.New("the store is closed"), required: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, m, sink, _ := newMeteredHarness(t)
			id := h.newSession().ID
			m.charge = func(int64) error { return tc.err }
			h.svc.opts.LimiterRequired = tc.required
			h.script(scriptStep{turn: endTurn("answer")})
			rr := h.send(id)
			require.Equal(t, http.StatusOK, rr.Code)
			events, _ := parseSSE(t, rr.Body.String())
			require.Equal(t, []string{"text", "usage", "done"}, eventTypes(events))
			assert.Equal(t, "end_turn", events[len(events)-1].StopReason)
			stored := h.stored(id)
			last := stored.Messages[len(stored.Messages)-1]
			assert.Equal(t, "answer", last.Text)
			require.Len(t, sink.all(), 1)
			assert.Equal(t, "end_turn", sink.all()[0].StopReason)
		})
	}
}

// TestMeterFailureLetsTheRunGoOn: without LimiterRequired, a cost that
// could not be charged is asked about instead.
func TestMeterFailureLetsTheRunGoOn(t *testing.T) {
	broken := errors.New("the store is closed")
	for name, setup := range map[string]func(m *fakeMeter){
		"error": func(m *fakeMeter) {
			m.begin = func() error { return broken }
			m.charge = func(int64) error { return broken }
		},
		"panic": func(m *fakeMeter) {
			m.begin = func() error { panic("limiter exploded") }
			m.charge = func(int64) error { panic("limiter exploded") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, m, _, _ := newMeteredHarness(t)
			lines := &lineCounter{want: "run limiter failed"}
			h.svc.opts.Logger = logger.NewLoggerWithHook("test", "ai", lines)
			setup(m)
			h.script(
				scriptStep{turn: costTurn(toolUseTurn(call("c1", "echo", `{}`)), 400)},
				scriptStep{turn: costTurn(endTurn("done"), 50)})
			out, err := h.turn(context.Background(), "")
			require.NoError(t, err)
			assert.Equal(t, "done", out.Text)
			assert.Equal(t, []int64{400, 50}, m.charges())
			assert.Equal(t, []int64{0, 800}, m.asked())
			assert.Equal(t, 1, lines.count(), "logged once per run")
			assert.Zero(t, m.ended, "nothing was begun")
		})
	}
}

// textingProvider builds its own assistant text.
type textingProvider struct{ *scriptedProvider }

func (textingProvider) AssistantMessage(text string) Message {
	return Message{Role: RoleAssistant, Content: json.RawMessage(`{"native":true}`), Text: text}
}

func TestStopSentenceInTheProvidersOwnFormat(t *testing.T) {
	refusal, _ := overBudget(time.Hour)
	for name, tt := range map[string]struct {
		provider func(*scriptedProvider) Provider
		content  string
	}{
		"AssistantTexter": {func(p *scriptedProvider) Provider { return textingProvider{p} }, `{"native":true}`},
		"fallback":        {func(p *scriptedProvider) Provider { return p }, fmt.Sprintf(`{"text":%q}`, refusal.Error())},
	} {
		t.Run(name, func(t *testing.T) {
			p := &scriptedProvider{steps: []scriptStep{{turn: toolUseTurn(call("c1", "echo", `{}`))}}}
			agent, err := New(Options{Provider: tt.provider(p), Tools: []Tool{echoTool("echo", true)},
				Limit: func(context.Context, int64) *LimitError { return refusal }})
			require.NoError(t, err)
			session := &Session{}
			require.NoError(t, agent.Run(context.Background(), session, "hi", nil))
			last := session.Messages[len(session.Messages)-1]
			assert.JSONEq(t, tt.content, string(last.Content))
			assert.Equal(t, RoleAssistant, last.Role)
			assert.Equal(t, refusal.Error(), last.Text)
		})
	}
}

// TestACallPricedAtNothingIsNotUncosted: a call that reports a cost of
// zero (an alias priced at nothing on purpose) is not charged and is not
// a call whose cost nothing says: the meter is not asked, so it cannot
// refuse it.
func TestACallPricedAtNothingIsNotUncosted(t *testing.T) {
	h, m, _, _ := newMeteredHarness(t)
	m.charge = func(micros int64) error {
		if micros == 0 {
			return &UncostedError{Scope: LimitScopeUser}
		}
		return nil
	}
	free := toolUseTurn(call("c1", "echo", `{}`))
	free.Usage.CostReported = true
	h.script(scriptStep{turn: free}, scriptStep{turn: costTurn(endTurn("ok"), 7)})
	out, err := h.turn(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, "ok", out.Text)
	assert.Equal(t, []int64{7}, m.charges(), "the free call is not put to the meter")
	assert.Equal(t, 2, h.turnsAsked())
}

// TestAModelThatReportedNoCostIsBegunAsUncosted: after a call of a model
// that should report cost came back without one, the next run on that
// model is begun as one that reports none, so a caller a budget holds is
// refused before a call is made; a call that reports a cost again clears
// it.
func TestAModelThatReportedNoCostIsBegunAsUncosted(t *testing.T) {
	h, m, _, _ := newMeteredHarness(t)
	ask := func(turn *Turn) {
		t.Helper()
		h.script(scriptStep{turn: turn})
		_, err := h.turn(context.Background(), "")
		require.NoError(t, err)
	}
	ask(endTurn("no cost said"))
	ask(costTurn(endTurn("priced now"), 5))
	ask(endTurn("after a priced call"))
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, []bool{true, false, true}, m.begun,
		"costed at first; uncosted after the call without a cost; costed again after one with a cost")
}
