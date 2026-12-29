package agentkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/agentkit"
	"github.com/bboxsys/platform/ai/agentkit/agentkittest"
	"github.com/bboxsys/platform/logger"
	"github.com/rs/zerolog"
)

var schema = json.RawMessage(`{"type":"object","properties":{"cause":{"type":"string","minLength":1},"confidence":{"type":"string","enum":["low","medium","high"]}},"required":["cause","confidence"],"additionalProperties":false}`)

func files(t *testing.T) *agentkit.Files {
	f := agentkit.NewFiles(0, 0)
	if err := f.Add("alert.json", []byte(`{"alertname":"KubePodCrashLooping"}`)); err != nil {
		t.Fatal(err)
	}
	return f
}

func spec(t *testing.T) agentkit.Spec {
	return agentkit.Spec{
		Name: "test-agent", System: "You are a test.", Prompt: "Diagnose.",
		Tools:  files(t).Tools(),
		Submit: &agentkit.Submit{Schema: schema},
	}
}

func valid() map[string]any {
	return map[string]any{"cause": "the pod runs out of memory", "confidence": "high"}
}

// TestEachRunOffersExactlyItsTools: the file tools and submit, in that
// order, and nothing else.
func TestEachRunOffersExactlyItsTools(t *testing.T) {
	p := agentkittest.New(agentkittest.Calls(agentkittest.Call("submit", valid())))
	if _, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.ToolNames(0), ","); got != "list_files,read_file,grep,submit" {
		t.Errorf("tools = %s", got)
	}
	req := p.Requests()[0]
	if req.System != "You are a test." || req.Messages[0].Text != "Diagnose." {
		t.Errorf("request = %+v", req)
	}
}

// TestTheModelCallsNoToolItWasNotOffered: a call for a shell, a web fetch
// or any other name gets the loop's refusal and runs nothing.
func TestTheModelCallsNoToolItWasNotOffered(t *testing.T) {
	p := agentkittest.New(
		agentkittest.Calls(
			agentkittest.Call("bash", map[string]any{"command": "cat /run/agent/bearer"}),
			agentkittest.Call("web_fetch", map[string]any{"url": "https://example.com/"}),
		),
		agentkittest.Calls(agentkittest.Call("submit", valid())),
	)
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	seen := p.ResultsSeen(1)
	if len(seen) != 2 {
		t.Fatalf("results = %+v", seen)
	}
	for _, r := range seen {
		if !r.Result.IsError || !strings.Contains(r.Result.Content, "unknown tool") {
			t.Errorf("result for %s = %+v", r.Name, r.Result)
		}
	}
	if res.ToolCalls != 3 || res.RefusedCalls != 2 {
		t.Errorf("calls %d refused %d", res.ToolCalls, res.RefusedCalls)
	}
}

// TestAValidSubmitEndsTheRunWithoutAnotherTurn: the submit tool cancels the
// run, so the turn after it is never played.
func TestAValidSubmitEndsTheRunWithoutAnotherTurn(t *testing.T) {
	p := agentkittest.New(
		agentkittest.Turn{Calls: []ai.ToolCall{agentkittest.Call("read_file", map[string]any{"path": "alert.json"})}, Usage: ai.Usage{InputTokens: 100, OutputTokens: 10}},
		agentkittest.Turn{Text: "Done.", Calls: []ai.ToolCall{agentkittest.Call("submit", valid())}, Usage: ai.Usage{InputTokens: 150, OutputTokens: 20, CacheReadTokens: 90}},
		agentkittest.Text("this turn must not be played"),
	)
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Played() != 2 || res.Turns != 2 {
		t.Errorf("played %d turns %d", p.Played(), res.Turns)
	}
	if res.StopReason != agentkit.StopSubmitted || res.Text != "Done." {
		t.Errorf("stop %q text %q", res.StopReason, res.Text)
	}
	var got map[string]any
	if json.Unmarshal(res.Submitted, &got) != nil || got["cause"] != "the pod runs out of memory" {
		t.Errorf("submitted = %s", res.Submitted)
	}
	if res.Usage.InputTokens != 250 || res.Usage.OutputTokens != 30 || res.Usage.CacheReadTokens != 90 {
		t.Errorf("usage = %+v", res.Usage)
	}
	if seen := p.ResultsSeen(1); len(seen) != 1 || !strings.Contains(seen[0].Result.Content, "KubePodCrashLooping") {
		t.Errorf("read_file result = %+v", seen)
	}
}

func TestAnInvalidSubmitIsAnsweredOnceThenEndsTheRun(t *testing.T) {
	p := agentkittest.New(
		agentkittest.Calls(agentkittest.Call("submit", map[string]any{"cause": "x", "confidence": "certain"})),
		agentkittest.Calls(agentkittest.Call("submit", valid())),
	)
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err != nil || res.StopReason != agentkit.StopSubmitted {
		t.Fatalf("retry: %v %q", err, res.StopReason)
	}
	if seen := p.ResultsSeen(1); !seen[0].Result.IsError || !strings.Contains(seen[0].Result.Content, "invalid") {
		t.Errorf("the model was not told: %+v", seen)
	}

	p = agentkittest.New(
		agentkittest.Calls(agentkittest.Call("submit", map[string]any{"cause": ""})),
		agentkittest.Calls(agentkittest.Call("submit", "not json at all")),
		agentkittest.Text("must not be played"),
	)
	res, err = (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err == nil || res.StopReason != agentkit.StopSubmitInvalid || res.Submitted != nil || p.Played() != 2 {
		t.Errorf("twice invalid: err %v stop %q played %d", err, res.StopReason, p.Played())
	}
}

func TestSubmitsCheckRunsAfterTheSchema(t *testing.T) {
	s := spec(t)
	s.Submit.Check = func(raw json.RawMessage) error {
		if strings.Contains(string(raw), "memory") {
			return errors.New("evidence must quote a file")
		}
		return nil
	}
	p := agentkittest.New(
		agentkittest.Calls(agentkittest.Call("submit", valid())),
		agentkittest.Calls(agentkittest.Call("submit", map[string]any{"cause": "disk", "confidence": "low"})),
	)
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), s)
	if err != nil || !strings.Contains(string(res.Submitted), "disk") {
		t.Fatalf("err %v submitted %s", err, res.Submitted)
	}
	if seen := p.ResultsSeen(1); !strings.Contains(seen[0].Result.Content, "evidence must quote a file") {
		t.Errorf("check message = %+v", seen)
	}
}

func TestAnswerInTextIsNudgedOnceToSubmit(t *testing.T) {
	p := agentkittest.New(agentkittest.Text("I think it is memory."), agentkittest.Calls(agentkittest.Call("submit", valid())))
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err != nil || res.StopReason != agentkit.StopSubmitted {
		t.Fatalf("nudged: %v %q", err, res.StopReason)
	}
	msgs := p.Requests()[1].Messages
	if last := msgs[len(msgs)-1].Text; !strings.Contains(last, "Call submit now") {
		t.Errorf("nudge = %q", last)
	}

	p = agentkittest.New(agentkittest.Text("one"), agentkittest.Text("two"), agentkittest.Text("three"))
	res, err = (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err == nil || err.Error() != "the model returned no structured output" || p.Played() != 2 {
		t.Errorf("no submit: err %v played %d", err, p.Played())
	}
	if res.Text != "two" {
		t.Errorf("text = %q", res.Text)
	}
}

func TestARunWithoutSubmitEndsWithTheModelsText(t *testing.T) {
	p := agentkittest.New(agentkittest.Calls(agentkittest.Call("list_files", nil)), agentkittest.Text("All quiet."))
	s := spec(t)
	s.Submit = nil
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), s)
	if err != nil || res.Text != "All quiet." || res.StopReason != "end_turn" || res.Submitted != nil {
		t.Errorf("res %+v err %v", res, err)
	}
	if strings.Join(p.ToolNames(0), ",") != "list_files,read_file,grep" {
		t.Errorf("tools = %v", p.ToolNames(0))
	}
}

func TestEveryRunIsBounded(t *testing.T) {
	loop := make([]agentkittest.Turn, 10)
	for i := range loop {
		loop[i] = agentkittest.Calls(agentkittest.Call("list_files", nil))
	}
	s := spec(t)
	s.MaxTurns = 5
	p := agentkittest.New(loop...)
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), s)
	if err == nil || err.Error() != "turn limit reached (5)" || res.Turns != 5 || res.StopReason != ai.StopReasonMaxTurns {
		t.Errorf("spec cap: err %v turns %d stop %q", err, res.Turns, res.StopReason)
	}
	for range 20 {
		loop = append(loop, loop[0])
	}
	s.MaxTurns = 0
	res, _ = (&agentkit.Runner{Provider: agentkittest.New(loop...)}).Run(context.Background(), s)
	if res.Turns != agentkit.DefaultMaxTurns {
		t.Errorf("no cap named: turns %d", res.Turns)
	}

	p = agentkittest.New(agentkittest.Turn{Wait: 5 * time.Second})
	s.Timeout = 50 * time.Millisecond
	start := time.Now()
	res, err = (&agentkit.Runner{Provider: p}).Run(context.Background(), s)
	if err == nil || !res.TimedOut || res.StopReason != agentkit.StopTimeout || time.Since(start) > 2*time.Second {
		t.Errorf("timeout: err %v res %+v", err, res)
	}
}

// However many calls the turns ask for, the tools of a run answer no more
// than MaxRunResultBytes in all, and a small answer takes little of it.
func TestTheToolsAnswerNoMoreThanTheRunsBound(t *testing.T) {
	f := agentkit.NewFiles(0, 0)
	if err := f.Add("big.txt", []byte(strings.Repeat(strings.Repeat("x", 99)+"\n", 1200))); err != nil {
		t.Fatal(err)
	}
	big := make([]ai.ToolCall, 500)
	for i := range big {
		big[i] = agentkittest.Call("read_file", map[string]any{"path": "big.txt"})
	}
	small := make([]agentkittest.Turn, 0, 402)
	for range 400 {
		small = append(small, agentkittest.Calls(agentkittest.Call("list_files", nil)))
	}
	p := agentkittest.New(append(small, agentkittest.Calls(big...), agentkittest.Text("done"))...)
	s := agentkit.Spec{Name: "t", Prompt: "p", Tools: f.Tools(), MaxTurns: 500}
	if _, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	for _, r := range p.ResultsSeen(400) {
		if r.Result.IsError {
			t.Fatalf("a small answer was refused: %+v", r.Result)
		}
	}
	bytes, refused := 0, 0
	for _, r := range p.ResultsSeen(401) {
		if r.Result.IsError {
			refused++
			continue
		}
		bytes += len(r.Result.Content)
	}
	// The mark of a cut answer comes on top of its bytes.
	if bytes > agentkit.MaxRunResultBytes+500*100 || bytes < agentkit.MaxRunResultBytes*9/10 || refused == 0 {
		t.Errorf("%d bytes answered, %d calls refused", bytes, refused)
	}
}

func TestASpecTheLoopRefusesIsSaidSo(t *testing.T) {
	s := spec(t)
	s.Tools = append(s.Tools, s.Tools[0])
	_, err := (&agentkit.Runner{Provider: agentkittest.New()}).Run(context.Background(), s)
	if err == nil || !strings.Contains(err.Error(), "list_files") {
		t.Errorf("a tool offered twice: %v", err)
	}
}

func TestAProviderFailureIsDescribedWithoutItsText(t *testing.T) {
	p := agentkittest.New(agentkittest.Turn{Err: ai.WithStatus(errors.New("upstream said PRIVATE things about the prompt"), 529)})
	res, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t))
	if err == nil || err.Error() != "model API error (HTTP 529)" || res.StopReason != agentkit.StopError {
		t.Errorf("err %v stop %q", err, res.StopReason)
	}
	p = agentkittest.New(agentkittest.Turn{Err: errors.New("dial tcp PRIVATE")})
	if _, err := (&agentkit.Runner{Provider: p}).Run(context.Background(), spec(t)); err == nil || err.Error() != "model call failed" {
		t.Errorf("err %v", err)
	}
}

// A stop reason is the API's text: a word passes, anything else does not.
func TestAnOddStopReasonIsNotQuoted(t *testing.T) {
	for reason, want := range map[string]string{
		"max_tokens":                 "run ended with stop reason max_tokens",
		"refusal":                    "run ended with stop reason refusal",
		"PRIVATE words of the model": "run ended with stop reason other",
	} {
		s := spec(t)
		s.Submit = nil
		res, err := (&agentkit.Runner{Provider: agentkittest.New(agentkittest.Turn{Text: "x", StopReason: reason})}).Run(context.Background(), s)
		if err == nil || err.Error() != want || strings.Contains(res.StopReason, "PRIVATE") {
			t.Errorf("%q: err %v, stop %q", reason, err, res.StopReason)
		}
	}
}

func TestTheMemoryToolNameIsRefused(t *testing.T) {
	s := spec(t)
	s.Tools = append(s.Tools, ai.NewTool("memory", "notes", nil, true, nil))
	if _, err := (&agentkit.Runner{Provider: agentkittest.New()}).Run(context.Background(), s); err == nil {
		t.Error("a tool named memory was offered")
	}
}

func TestABadSubmitSchemaIsAProgrammingError(t *testing.T) {
	s := spec(t)
	s.Submit = &agentkit.Submit{Schema: json.RawMessage(`{"type":"string"}`)}
	if _, err := (&agentkit.Runner{Provider: agentkittest.New()}).Run(context.Background(), s); err == nil {
		t.Error("a string schema was accepted")
	}
}

// TestLogsCarryNoMessageText runs an agent whose prompt, system prompt,
// file content, tool input, model text and submit input all carry a
// marker, and checks that no log line holds it, at debug level.
func TestLogsCarryNoMessageText(t *testing.T) {
	const marker = "PRIVATE-7f3a"
	f := agentkit.NewFiles(0, 0)
	f.Add("data.txt", []byte("a line with "+marker+" in it\n"))
	var out lines
	l := logger.NewLogger("unit_testing", "agentkit")
	l.SetLevel(zerolog.DebugLevel)
	l.AttachPublisher(&out, "agentkit", 1_000_000)
	runner := &agentkit.Runner{
		Provider: agentkittest.New(
			agentkittest.Turn{Text: "thinking about " + marker, Calls: []ai.ToolCall{
				agentkittest.Call("grep", map[string]any{"pattern": marker}),
				agentkittest.Call("tool_"+marker, map[string]any{"x": marker}),
			}},
			agentkittest.Text("answer "+marker),
			agentkittest.Calls(agentkittest.Call("submit", map[string]any{"cause": marker, "confidence": "low"})),
		),
		Logger: l,
	}
	res, err := runner.Run(context.Background(), agentkit.Spec{
		Name: "log-test", System: "system " + marker, Prompt: "prompt " + marker,
		Tools: f.Tools(), Submit: &agentkit.Submit{Schema: schema},
	})
	if err != nil || !strings.Contains(string(res.Submitted), marker) {
		t.Fatalf("run: %v %s", err, res.Submitted)
	}
	out.wait(t, 6) // the start, three calls, the nudge and the end
	if strings.Contains(out.String(), marker) {
		t.Errorf("a log line carries message text:\n%s", out.String())
	}
	for _, want := range []string{"agent run starting", "agent run finished", "agent tool call", "agent tool call refused: not offered", "agent run nudged to submit",
		`"agent":"log-test"`, `"stop_reason":"submitted"`, `"refused_tool_calls"`, `"cost_micros"`, `"duration_ms"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %s in the lines:\n%s", want, out.String())
		}
	}

	// Without a logger a run writes nothing, a failed one included.
	if _, err := (&agentkit.Runner{Provider: agentkittest.New()}).Run(context.Background(), spec(t)); err == nil {
		t.Error("a run without a turn succeeded")
	}
}

// lines keeps what a logger publishes, which it does a moment later.
type lines struct {
	mu  sync.Mutex
	all []string
}

func (l *lines) IsConnected() bool { return true }
func (l *lines) PublicKey() string { return "UAGENTKITTESTKEY" }

func (l *lines) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, string(data))
	return nil
}

// wait waits until n lines have come.
func (l *lines) wait(t *testing.T, n int) {
	t.Helper()
	for range 500 {
		l.mu.Lock()
		got := len(l.all)
		l.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d lines:\n%s", n, l)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.all, "\n")
}
