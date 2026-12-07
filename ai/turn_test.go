package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// turnHarness is the service harness with a model credential, for Turn.
func newTurnHarness(t *testing.T) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.resolver.setModel(&Credential{Name: "claude", Provider: ProviderAnthropic, Bearer: "sk-model"})
	return h
}

func (h *serviceHarness) script(steps ...scriptStep) {
	h.provider.mu.Lock()
	h.provider.steps = steps
	h.provider.inputs = nil
	h.provider.mu.Unlock()
}

func (h *serviceHarness) lastInput() TurnInput {
	h.provider.mu.Lock()
	defer h.provider.mu.Unlock()
	if len(h.provider.inputs) == 0 {
		h.t.Fatal("the provider was not called")
	}
	return h.provider.inputs[len(h.provider.inputs)-1]
}

var alice = Caller{AccountID: "ACCT", UserID: "alice", Bearer: "tok-alice"}

func TestTurnNewAndContinuedSession(t *testing.T) {
	h := newTurnHarness(t)
	ctx := context.Background()

	h.script(scriptStep{turn: endTurn("hello")})
	first, err := h.svc.Turn(ctx, alice, TurnRequest{Title: " Telegram ", Prompt: "  hi  "})
	if err != nil {
		t.Fatal(err)
	}
	if first.SessionID == "" || first.Text != "hello" || first.StopReason != "end_turn" || first.Error != "" {
		t.Fatalf("first turn = %+v", first)
	}
	stored, err := h.svc.opts.Sessions.Get(ctx, "ACCT", "alice", first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title != "Telegram" || stored.Credential != "claude" || stored.Provider != "fake" || len(stored.Messages) != 2 || stored.Messages[0].Text != "hi" {
		t.Errorf("stored session = %+v", stored)
	}

	// The second turn continues it: same session, the whole history sent.
	h.script(scriptStep{turn: endTurn("again")})
	second, err := h.svc.Turn(ctx, alice, TurnRequest{SessionID: first.SessionID, Title: "ignored", Prompt: "more"})
	if err != nil {
		t.Fatal(err)
	}
	if second.SessionID != first.SessionID || second.Text != "again" {
		t.Errorf("second turn = %+v", second)
	}
	if n := len(h.lastInput().Messages); n != 3 {
		t.Errorf("the second turn sent %d messages, want 3", n)
	}
	stored, _ = h.svc.opts.Sessions.Get(ctx, "ACCT", "alice", first.SessionID)
	if len(stored.Messages) != 4 || stored.Title != "Telegram" {
		t.Errorf("after the second turn: %d messages, title %q", len(stored.Messages), stored.Title)
	}
	// It is an ordinary session of the caller: listed like any other.
	list, _ := h.svc.opts.Sessions.List(ctx, "ACCT", "alice")
	if len(list) != 1 || list[0].ID != first.SessionID {
		t.Errorf("sessions = %+v", list)
	}
}

func TestTurnErrorsBeforeARun(t *testing.T) {
	h := newTurnHarness(t)
	ctx := context.Background()
	h.script(scriptStep{turn: endTurn("x")})
	own, err := h.svc.Turn(ctx, alice, TurnRequest{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	sink := &fakeUsage{}
	h.svc.opts.Usage = sink

	cases := []struct {
		name   string
		caller Caller
		in     TurnRequest
		setup  func() func()
		want   error
	}{
		{name: "another caller's session", caller: Caller{AccountID: "ACCT", UserID: "bob", Bearer: "tok-bob"},
			in: TurnRequest{SessionID: own.SessionID, Prompt: "hi"}, want: ErrSessionNotFound},
		{name: "another account", caller: Caller{AccountID: "OTHER", UserID: "alice"},
			in: TurnRequest{SessionID: own.SessionID, Prompt: "hi"}, want: ErrSessionNotFound},
		{name: "unknown session", caller: alice, in: TurnRequest{SessionID: "nope", Prompt: "hi"}, want: ErrSessionNotFound},
		{name: "busy", caller: alice, in: TurnRequest{SessionID: own.SessionID, Prompt: "hi"}, want: ErrSessionBusy,
			setup: func() func() {
				key := runKey(alice, own.SessionID)
				h.svc.lock(key)
				return func() { h.svc.unlock(key) }
			}},
		{name: "no model", caller: alice, in: TurnRequest{Prompt: "hi"}, want: ErrNoModelCredential,
			setup: func() func() {
				h.resolver.setModel(nil)
				return func() {
					h.resolver.setModel(&Credential{Name: "claude", Provider: ProviderAnthropic, Bearer: "sk-model"})
				}
			}},
		{name: "model not offered", caller: alice, in: TurnRequest{Model: "other", Prompt: "hi"}, want: ErrNoModelCredential},
		{name: "empty prompt", caller: alice, in: TurnRequest{Prompt: "  "}},
		{name: "no caller", caller: Caller{AccountID: "ACCT"}, in: TurnRequest{Prompt: "hi"}},
		{name: "long title", caller: alice, in: TurnRequest{Title: strings.Repeat("x", MaxTitleRunes+1), Prompt: "hi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				defer tc.setup()()
			}
			_, err := h.svc.Turn(ctx, tc.caller, tc.in)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), "tok-") || strings.Contains(err.Error(), "sk-model") {
				t.Errorf("error carries a token: %v", err)
			}
		})
	}
	if n := len(sink.all()); n != 0 {
		t.Errorf("rejected turns recorded %d runs", n)
	}
	// The busy case released nothing it did not take: the session runs.
	h.script(scriptStep{turn: endTurn("fine")})
	if res, err := h.svc.Turn(ctx, alice, TurnRequest{SessionID: own.SessionID, Prompt: "ok"}); err != nil || res.Text != "fine" {
		t.Errorf("turn after the errors = %+v %v", res, err)
	}
}

// approvals records the calls an Approve hook was asked about.
type approvals struct {
	mu     sync.Mutex
	asked  []string
	answer bool
}

func (a *approvals) approve(_ context.Context, call ToolCall, t Tool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, call.Name+"/"+t.Name())
	return a.answer
}

func (a *approvals) names() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.asked...)
}

func TestTurnApproval(t *testing.T) {
	cases := []struct {
		name        string
		allowWrites bool
		allowTools  []string
		answer      bool
		wantAsked   []string
		wantDenied  bool
	}{
		{name: "write approved", answer: true, wantAsked: []string{"write/write"}},
		{name: "write refused", answer: false, wantAsked: []string{"write/write"}, wantDenied: true},
		{name: "AllowWrites is not consulted", allowWrites: true, answer: false, wantAsked: []string{"write/write"}, wantDenied: true},
		{name: "AllowTools never asks", allowTools: []string{"write"}, answer: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTurnHarness(t)
			h.svc.opts.AllowWrites = tc.allowWrites
			h.svc.opts.AllowTools = tc.allowTools
			a := &approvals{answer: tc.answer}
			// One turn reads (twice, concurrently), the next writes.
			h.script(
				scriptStep{turn: toolUseTurn(call("r1", "echo", `{"text":"a"}`), call("r2", "echo", `{"text":"b"}`))},
				scriptStep{turn: toolUseTurn(call("w1", "write", `{}`))},
				scriptStep{turn: endTurn("done")},
			)
			var results []ToolResult
			res, err := h.svc.Turn(context.Background(), alice, TurnRequest{
				Prompt:  "go",
				Approve: a.approve,
				Emit: func(e Event) {
					if e.Type == EventToolResult {
						results = append(results, *e.Result)
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := a.names(); strings.Join(got, ",") != strings.Join(tc.wantAsked, ",") {
				t.Errorf("asked = %v, want %v (read-only tools never reach Approve)", got, tc.wantAsked)
			}
			if res.ToolCalls != 3 || len(results) != 3 {
				t.Fatalf("tool calls = %d, results %d", res.ToolCalls, len(results))
			}
			for _, r := range results {
				switch r.Name {
				case "echo":
					if r.Denied || !strings.Contains(r.Result.Content, "alice:tok-alice") {
						t.Errorf("read = %+v", r)
					}
				case "write":
					if r.Denied != tc.wantDenied || (!tc.wantDenied && r.Result.Content != "wrote") {
						t.Errorf("write = %+v, want denied %v", r, tc.wantDenied)
					}
				}
			}
			if res.Text != "done" || res.Error != "" {
				t.Errorf("result = %+v", res)
			}
		})
	}
}

func TestTurnBlockingApproveReleasedByContext(t *testing.T) {
	h := newTurnHarness(t)
	sink := &fakeUsage{}
	h.svc.opts.Usage = sink
	h.script(scriptStep{turn: toolUseTurn(call("w1", "write", `{}`))}, scriptStep{turn: endTurn("never")})
	ctx, cancel := context.WithCancel(context.Background())
	asked := make(chan struct{})
	type outcome struct {
		res TurnResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := h.svc.Turn(ctx, alice, TurnRequest{
			Prompt: "write it",
			Approve: func(ctx context.Context, _ ToolCall, _ Tool) bool {
				close(asked)
				<-ctx.Done() // a button nobody presses
				return true
			},
		})
		done <- outcome{res, err}
	}()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("Approve was never called")
	}
	cancel()
	var o outcome
	select {
	case o = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Turn did not return after its context ended")
	}
	if o.err != nil || o.res.Error == "" || o.res.SessionID == "" {
		t.Fatalf("cancelled turn = %+v %v", o.res, o.err)
	}
	// What the run produced is persisted: the prompt, the call, and its
	// result, which says it was not approved.
	stored, err := h.svc.opts.Sessions.Get(context.Background(), "ACCT", "alice", o.res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Messages) != 3 || len(stored.Messages[2].ToolResults) != 1 || !stored.Messages[2].ToolResults[0].Denied {
		t.Errorf("persisted = %+v", stored.Messages)
	}
	if runs := sink.all(); len(runs) != 1 || runs[0].Error == "" {
		t.Errorf("usage = %+v", runs)
	}
	// The lock was released.
	h.script(scriptStep{turn: endTurn("fine")})
	if res, err := h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: o.res.SessionID, Prompt: "ok"}); err != nil || res.Text != "fine" {
		t.Errorf("turn after cancel = %+v %v", res, err)
	}
}

func TestTurnToolsRewrite(t *testing.T) {
	h := newTurnHarness(t)
	h.script(scriptStep{turn: endTurn("ok")})
	var seen []string
	_, err := h.svc.Turn(context.Background(), alice, TurnRequest{
		Prompt: "hi",
		Tools: func(tools []Tool) []Tool {
			var kept []Tool
			for _, t := range tools {
				seen = append(seen, t.Name())
				if t.Name() != "write" {
					kept = append(kept, t)
				}
			}
			return kept
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "echo,write" {
		t.Errorf("Tools saw %v", seen)
	}
	var offered []string
	for _, t := range h.lastInput().Tools {
		offered = append(offered, t.Name())
	}
	if strings.Join(offered, ",") != "echo" {
		t.Errorf("offered %v, want echo alone", offered)
	}
	// The dropped tool is still closed: the service closes what it built.
	select {
	case <-h.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the dropped tool was not closed")
	}
}

func TestTurnSystemPrompt(t *testing.T) {
	cases := []struct {
		name         string
		charts       bool
		plain        bool
		instructions []string
		want, absent []string
	}{
		{name: "charts", charts: true, want: []string{"You are the assistant", ChartGuidance}},
		{name: "plain removes chart guidance", charts: true, plain: true, want: []string{"You are the assistant"}, absent: []string{"echarts"}},
		{name: "instructions appended", instructions: []string{"  Answer in plain text.  ", "", "Keep it short."},
			want: []string{"Rules:", "\nAnswer in plain text.\n", "\nKeep it short.\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTurnHarness(t)
			h.svc.opts.Charts = tc.charts
			h.script(scriptStep{turn: endTurn("ok")})
			if _, err := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi", Plain: tc.plain, Instructions: tc.instructions}); err != nil {
				t.Fatal(err)
			}
			system := h.lastInput().System
			for _, w := range tc.want {
				if !strings.Contains(system, w) {
					t.Errorf("system prompt lacks %q:\n%s", w, system)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(system, a) {
					t.Errorf("system prompt has %q:\n%s", a, system)
				}
			}
			if strings.HasSuffix(system, "Keep it short.\n") && strings.Index(system, "Rules:") > strings.Index(system, "Answer in plain text.") {
				t.Error("instructions must follow the service's prompt")
			}
		})
	}
	// A System of the host's sees PlainText.
	h := newTurnHarness(t)
	var plain []bool
	h.svc.opts.System = func(ctx context.Context, _ Caller) string {
		plain = append(plain, PlainText(ctx))
		return "host"
	}
	for _, p := range []bool{true, false} {
		h.script(scriptStep{turn: endTurn("ok")})
		if _, err := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi", Plain: p}); err != nil {
			t.Fatal(err)
		}
	}
	if len(plain) != 2 || !plain[0] || plain[1] {
		t.Errorf("PlainText in System = %v, want [true false]", plain)
	}
}

func TestTurnUsageEmitAndResult(t *testing.T) {
	h := newTurnHarness(t)
	sink := &fakeUsage{}
	h.svc.opts.Usage = sink
	type runKeyT struct{}
	var sawRunContext bool
	h.svc.opts.RunContext = func(ctx context.Context) context.Context { return context.WithValue(ctx, runKeyT{}, true) }
	h.svc.opts.Tools = func(context.Context, Caller) ([]Tool, error) {
		return []Tool{NewTool("probe", "", nil, true, func(ctx context.Context, _ json.RawMessage) (Result, error) {
			sawRunContext, _ = ctx.Value(runKeyT{}).(bool)
			return Result{Content: "ok"}, nil
		})}, nil
	}
	h.script(scriptStep{turn: &Turn{Text: "looking", ToolCalls: []ToolCall{call("p1", "probe", `{}`)}, StopReason: StopReasonToolUse, Usage: Usage{InputTokens: 10, OutputTokens: 5}}},
		scriptStep{turn: endTurn("final answer")})
	var types []string
	res, err := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi", Emit: func(e Event) { types = append(types, string(e.Type)) }})
	if err != nil {
		t.Fatal(err)
	}
	want := TurnResult{SessionID: res.SessionID, Text: "final answer", StopReason: "end_turn", Usage: Usage{InputTokens: 30, OutputTokens: 7, CacheReadTokens: 1}, ToolCalls: 1}
	if res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}
	if strings.Join(types, ",") != "text,usage,tool_use,tool_result,text,usage,done" {
		t.Errorf("emitted %v", types)
	}
	if !sawRunContext {
		t.Error("the tool did not run under ServiceOptions.RunContext")
	}
	runs := sink.all()
	if len(runs) != 1 {
		t.Fatalf("records = %d", len(runs))
	}
	r := runs[0]
	if r.AccountID != "ACCT" || r.UserID != "alice" || r.SessionID != res.SessionID || r.Credential != "claude" || r.Turns != 2 || r.ToolCalls != 1 || r.Usage != want.Usage || r.StopReason != "end_turn" {
		t.Errorf("record = %+v", r)
	}

	// A failing run: the error in the result and the record, without the
	// bearers; a panicking Emit does not stop it.
	h.script(scriptStep{err: errors.New("rejected sk-model for tok-alice")})
	res, err = h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: res.SessionID, Prompt: "again", Emit: func(Event) { panic("host bug") }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Error == "" || strings.Contains(res.Error, "sk-model") || strings.Contains(res.Error, "tok-alice") || res.Text != "" {
		t.Errorf("failed run = %+v", res)
	}
	if runs := sink.all(); len(runs) != 2 || runs[1].Error == "" || strings.Contains(runs[1].Error, "sk-model") {
		t.Errorf("records = %+v", runs)
	}
}

func TestTurnRepairsAndSetupTimeout(t *testing.T) {
	h := newTurnHarness(t)
	h.script(scriptStep{turn: endTurn("x")})
	res, err := h.svc.Turn(context.Background(), alice, TurnRequest{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	// An interrupted run's dangling call is answered before the prompt.
	stored, _ := h.svc.opts.Sessions.Get(context.Background(), "ACCT", "alice", res.SessionID)
	stored.Messages = append(stored.Messages, Message{Role: RoleAssistant, Content: json.RawMessage(`{}`), ToolCalls: []ToolCall{call("d1", "write", `{}`)}})
	if err := h.svc.opts.Sessions.Put(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	h.script(scriptStep{turn: endTurn("repaired")})
	if res, err := h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: res.SessionID, Prompt: "go on"}); err != nil || res.Text != "repaired" {
		t.Fatalf("turn = %+v %v", res, err)
	}
	stored, _ = h.svc.opts.Sessions.Get(context.Background(), "ACCT", "alice", res.SessionID)
	if len(stored.Messages) != 6 || stored.Messages[3].Role != RoleUser || len(stored.Messages[3].ToolResults) != 1 {
		t.Errorf("repaired history = %+v", stored.Messages)
	}

	// A stuck setup is bounded and recorded; the lock is released.
	sink := &fakeUsage{}
	h.svc.opts.Usage = sink
	release := make(chan struct{})
	tools := h.svc.opts.Tools
	// Stuck until released, then the usual tools: the options are not
	// written again while the abandoned setup may still read them.
	h.svc.opts.Tools = func(ctx context.Context, c Caller) ([]Tool, error) { <-release; return tools(ctx, c) }
	h.svc.opts.SetupTimeout = 30 * time.Millisecond
	_, err = h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: res.SessionID, Prompt: "hi"})
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stuck setup = %v", err)
	}
	if runs := sink.all(); len(runs) != 1 || runs[0].Error != "preparing the run timed out" {
		t.Errorf("records = %+v", runs)
	}
	h.script(scriptStep{turn: endTurn("fine")})
	if res, err := h.svc.Turn(context.Background(), alice, TurnRequest{SessionID: res.SessionID, Prompt: "ok"}); err != nil || res.Text != "fine" {
		t.Errorf("turn after the timeout = %+v %v", res, err)
	}
}
