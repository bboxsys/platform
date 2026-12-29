package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
)

// Defaults of a Spec.
const (
	DefaultMaxTurns = 20
	DefaultTimeout  = 10 * time.Minute
	// MaxRunResultBytes bounds what the tools of one run answer in all,
	// however many calls a turn asks for: a call that could pass it, with
	// those that run beside it, is answered with an error and does not
	// run. The submit tool is not counted.
	MaxRunResultBytes = 8 * 1024 * 1024
)

// Stop reasons of a Result besides the model's own (end_turn, max_tokens,
// refusal) and ai.StopReasonMaxTurns.
const (
	StopSubmitted     = "submitted"
	StopSubmitInvalid = "submit_invalid"
	StopTimeout       = "timeout"
	StopError         = "error"
)

// reservedToolName is the provider's native memory tool: a tool of this
// name would be sent as that tool to a Claude model.
const reservedToolName = "memory"

// submitNudge is the one prompt a run with Submit gets when the model ends
// its turn without calling it.
const submitNudge = "You ended without calling %s. Call %s now with your result; do not answer in text."

// Spec is one agent run: everything it has, and nothing else exists for it.
type Spec struct {
	// Name is the agent's name, for logs.
	Name string
	// System is the system prompt; Prompt the first user message.
	System string
	Prompt string
	// Tools are offered to the model, in this order, and are the only tools
	// it can call: a call to any other name gets the loop's refusal. Every
	// tool offered may run.
	Tools []ai.Tool
	// Submit, when set, adds the structured-output tool (after Tools) and
	// makes a run without a valid submit a failure.
	Submit *Submit
	// MaxTurns bounds the model turns (zero means DefaultMaxTurns).
	MaxTurns int
	// Timeout bounds the run's wall-clock time (zero means DefaultTimeout).
	Timeout time.Duration
	// MaxToolResultBytes bounds one tool result as the model sees it; zero
	// means ai.DefaultMaxToolResultBytes. MaxRunResultBytes bounds those of
	// the run together.
	MaxToolResultBytes int
}

// Result is the outcome of one run. It is filled whether or not Run
// returns an error.
type Result struct {
	// Text is the last visible text the model wrote.
	Text string
	// Submitted is the valid submit input, compact JSON; nil without one.
	Submitted json.RawMessage
	// Usage is the tokens of every turn; CostMicros only when the provider
	// reports a cost.
	Usage ai.Usage
	// Turns is the number of model turns.
	Turns int
	// ToolCalls counts every call the model asked for; RefusedCalls those
	// for a tool it was not offered.
	ToolCalls    int
	RefusedCalls int
	// StopReason says why the run ended: StopSubmitted, the model's stop
	// reason, ai.StopReasonMaxTurns, StopSubmitInvalid, StopTimeout or
	// StopError.
	StopReason string
	TimedOut   bool
	Duration   time.Duration
}

// Runner runs agents against one provider.
type Runner struct {
	// Provider runs the model turns: a gateway's (GatewayProvider), or a
	// scripted one in tests (agentkittest).
	Provider ai.Provider
	// Logger receives the run's metadata lines; nil writes none.
	Logger *logger.Logger
}

// Run runs spec to its end. It never panics on a failed run: a provider
// error, a timeout, the turn cap and a missing or invalid submit come back
// as an error whose text is a fixed description (it quotes neither the
// model nor the API), with Result filled as far as the run got, so the
// caller can fall back. The error is nil when the run succeeded: with
// Submit, a valid submit; without, the model ending its turn.
func (r *Runner) Run(ctx context.Context, spec Spec) (Result, error) {
	maxTurns, timeout := spec.MaxTurns, spec.Timeout
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	start := time.Now()

	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()
	runCtx, cancel := context.WithCancelCause(runCtx)
	defer cancel(nil)

	perCall := spec.MaxToolResultBytes
	if perCall <= 0 {
		perCall = ai.DefaultMaxToolResultBytes
	}
	left := &resultRoom{perCall: min(perCall, MaxRunResultBytes)}
	left.bytes.Store(MaxRunResultBytes)
	tools := make([]ai.Tool, 0, len(spec.Tools)+1)
	for _, t := range spec.Tools {
		tools = append(tools, boundedTool{t, left})
	}
	var submit *submitTool
	if spec.Submit != nil {
		var err error
		if submit, err = newSubmitTool(spec.Submit, cancel); err != nil {
			return Result{StopReason: StopError}, err
		}
		tools = append(tools, submit)
	}
	offered := map[string]bool{}
	for _, t := range tools {
		if t.Name() == reservedToolName {
			return Result{StopReason: StopError}, fmt.Errorf("agentkit: tool name %q is reserved", reservedToolName)
		}
		offered[t.Name()] = true
	}
	if r.Provider == nil {
		return Result{StopReason: StopError}, ai.ErrNoProvider
	}

	var res Result
	emit := func(e ai.Event) {
		switch e.Type {
		case ai.EventUsage:
			res.Turns++
		case ai.EventToolUse:
			res.ToolCalls++
			if !offered[e.Call.Name] {
				res.RefusedCalls++
			}
		case ai.EventToolResult:
			if r.Logger == nil {
				return
			}
			ev := r.Logger.DebugE().Str("agent", spec.Name)
			if !offered[e.Result.Name] {
				ev.Msg("agent tool call refused: not offered")
				return
			}
			ev.Str("tool", e.Result.Name).Bool("is_error", e.Result.Result.IsError).
				Int("result_bytes", len(e.Result.Result.Content)).Msg("agent tool call")
		}
	}

	if r.Logger != nil {
		r.Logger.InfoE().Str("agent", spec.Name).Str("model", r.Provider.Model()).Int("tools", len(tools)).
			Bool("structured", submit != nil).Int("max_turns", maxTurns).Int("timeout_s", int(timeout/time.Second)).
			Msg("agent run starting")
	}

	session := &ai.Session{}
	stop, runErr := r.loop(runCtx, spec, tools, maxTurns, session, spec.Prompt, emit)
	if submit != nil && runErr == nil && res.Turns < maxTurns && submit.result() == nil && stop == "end_turn" {
		if r.Logger != nil {
			r.Logger.InfoE().Str("agent", spec.Name).Int("turns", res.Turns).Msg("agent run nudged to submit")
		}
		stop, runErr = r.loop(runCtx, spec, tools, maxTurns-res.Turns, session, fmt.Sprintf(submitNudge, submit.Name(), submit.Name()), emit)
	}

	res.Usage = session.Usage
	res.Text = lastText(session)
	res.Duration = time.Since(start)
	if submit != nil {
		res.Submitted = submit.result()
	}
	err := outcome(runCtx, ctx, &res, stop, runErr, submit, maxTurns, timeout)

	r.logEnd(spec.Name, res, err)
	return res, err
}

// logEnd writes the line of a run that has ended.
func (r *Runner) logEnd(name string, res Result, err error) {
	if r.Logger == nil {
		return
	}
	ev := r.Logger.InfoE()
	if err != nil {
		ev = r.Logger.ErrorE().Err(err)
	}
	ev.Str("agent", name).Bool("ok", err == nil).Str("stop_reason", res.StopReason).Int("turns", res.Turns).
		Int("tool_calls", res.ToolCalls).Int("refused_tool_calls", res.RefusedCalls).
		Int64("input_tokens", res.Usage.InputTokens).Int64("output_tokens", res.Usage.OutputTokens).
		Int64("cache_read_tokens", res.Usage.CacheReadTokens).Int64("cache_write_tokens", res.Usage.CacheWriteTokens).
		Int64("cost_micros", res.Usage.CostMicros).Int64("duration_ms", res.Duration.Milliseconds()).
		Msg("agent run finished")
}

// specError is a Spec the loop refuses, a tool named twice for one: the
// program's mistake, in words that quote no model and no API.
type specError struct{ err error }

func (e *specError) Error() string { return "agentkit: " + e.err.Error() }
func (e *specError) Unwrap() error { return e.err }

// resultRoom is what the tools of a run may still answer.
type resultRoom struct {
	perCall int
	bytes   atomic.Int64
}

// boundedTool is a tool that answers within the run's room.
type boundedTool struct {
	ai.Tool
	room *resultRoom
}

// Unwrap is the tool itself, as package ai looks through wrappers.
func (t boundedTool) Unwrap() ai.Tool { return t.Tool }

func (t boundedTool) Execute(ctx context.Context, input json.RawMessage) (ai.Result, error) {
	// The room of a whole answer is taken first, so that calls that run
	// together do not pass the bound between them.
	if t.room.bytes.Add(-int64(t.room.perCall)) < 0 {
		t.room.bytes.Add(int64(t.room.perCall))
		return ai.ErrorResult("not run: the tools may answer no more in this turn or in this run; answer with what you have"), nil
	}
	res, err := t.Tool.Execute(ctx, input)
	t.room.bytes.Add(int64(t.room.perCall - min(len(res.Content), t.room.perCall)))
	return res, err
}

// loop runs one ai.Agent.Run over the session and returns its stop reason.
func (r *Runner) loop(ctx context.Context, spec Spec, tools []ai.Tool, maxTurns int, session *ai.Session, prompt string, emit func(ai.Event)) (string, error) {
	agent, err := ai.New(ai.Options{
		Provider:           r.Provider,
		Tools:              tools,
		System:             spec.System,
		MaxTurns:           maxTurns,
		MaxToolResultBytes: spec.MaxToolResultBytes,
		// Every tool offered may run; a name not offered never reaches
		// here (the loop answers it as unknown).
		Approve: func(context.Context, ai.ToolCall, ai.Tool) bool { return true },
	})
	if err != nil {
		return "", &specError{err}
	}
	var stop string
	err = agent.Run(ctx, session, prompt, func(e ai.Event) {
		if e.Type == ai.EventDone {
			stop = e.StopReason
		}
		emit(e)
	})
	return stop, err
}

// outcome sets the result's stop reason and returns the run's error.
func outcome(runCtx, parent context.Context, res *Result, stop string, runErr error, submit *submitTool, maxTurns int, timeout time.Duration) error {
	cause := context.Cause(runCtx)
	switch {
	case submit != nil && res.Submitted != nil:
		// The submit tool ended the run: ai.Agent.Run reports the cancel,
		// which is the success it stands for.
		res.StopReason = StopSubmitted
		return nil
	case errors.Is(cause, errSubmitInvalid):
		res.StopReason = StopSubmitInvalid
		return errors.New("the model's submit input was invalid")
	case runErr != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) && parent.Err() == nil:
		res.StopReason, res.TimedOut = StopTimeout, true
		return fmt.Errorf("timed out after %ds", int(timeout/time.Second))
	case runErr != nil && parent.Err() != nil:
		res.StopReason = StopError
		return errors.New("run canceled")
	case runErr != nil:
		res.StopReason = StopError
		return describe(runErr)
	}
	res.StopReason = stopWord(stop)
	switch {
	case res.StopReason == ai.StopReasonMaxTurns:
		return fmt.Errorf("turn limit reached (%d)", maxTurns)
	case submit != nil:
		return errors.New("the model returned no structured output")
	case res.StopReason != "end_turn":
		return fmt.Errorf("run ended with stop reason %s", res.StopReason)
	}
	return nil
}

// describe words a provider failure without quoting it: the provider's
// error text quotes the API's answer, which may quote the request.
func describe(err error) error {
	var spec *specError
	if errors.As(err, &spec) {
		return spec
	}
	if errors.Is(err, errKeyUnreadable) {
		return errors.New("the gateway key cannot be read")
	}
	if status := ai.ErrorStatus(err); status != 0 {
		return fmt.Errorf("model API error (HTTP %d)", status)
	}
	if errors.Is(err, ai.ErrNoProvider) {
		return err
	}
	return errors.New("model call failed")
}

// lastText is the visible text of the last assistant message.
func lastText(s *ai.Session) string {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if m := s.Messages[i]; m.Role == ai.RoleAssistant && m.Text != "" {
			return m.Text
		}
	}
	return ""
}

// stopWord is a provider's stop reason where it is a word like end_turn;
// anything else an API answered there is "other".
func stopWord(s string) string {
	if len(s) == 0 || len(s) > 40 || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz_") != "" {
		return "other"
	}
	return s
}
