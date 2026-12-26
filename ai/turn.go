package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrSessionBusy is returned by Turn when a run is already in progress on
// the session; SendMessage answers 409 for the same.
var ErrSessionBusy = errors.New("ai: a run is already in progress on this session")

// TurnRequest is one turn a host asks of the assistant for a caller (Turn).
// docs/TELEGRAM.md calls it TurnInput; that name is the provider's model
// request in this package.
type TurnRequest struct {
	// SessionID continues this session of the caller; "" creates one.
	SessionID string
	// Title is a new session's title.
	Title string
	// Model is a new session's model credential, one the service offers
	// the caller (as Status lists them); "" is the default.
	Model string
	// Prompt is the user's message. Required.
	Prompt string
	// Instructions are appended to the system prompt, one block each. Keep
	// them the same for a session so the provider can cache the prompt.
	Instructions []string
	// Plain says the client shows plain text: the system prompt is built as
	// if ServiceOptions.Charts were false (PlainText).
	Plain bool
	// Tools rewrites this run's tools (drop some, wrap others); nil keeps
	// them. The service closes the tools it built, not the ones Tools
	// adds.
	Tools func([]Tool) []Tool
	// Approve decides each call of a tool that is not read-only and not in
	// ServiceOptions.AllowTools; AllowWrites is not consulted. Read-only
	// and allowed tools never reach it. It may block (a button press)
	// until ctx ends, and is given the run's context, which ends with
	// Turn's; a call approved after that context ended is refused all the
	// same. nil keeps the service's policy.
	Approve func(ctx context.Context, call ToolCall, t Tool) bool
	// Emit receives every event of the run, in order and one at a time, on
	// the goroutine that called Turn. A panic in it is logged and the run
	// goes on. Optional.
	Emit func(Event)
}

// TurnResult is what one turn did.
type TurnResult struct {
	SessionID string
	// Text is the run's final answer: the text of its last assistant
	// message.
	Text       string
	StopReason string
	// Usage is summed over the run's model turns.
	Usage     Usage
	ToolCalls int
	// Error is the run's error event, if any, with the caller's and the
	// credential's bearers removed.
	Error string
}

// Turn runs one prompt for caller, as SendMessage does for a request,
// and returns when the run ends: the same session store, per-caller lock,
// setup timeout, dangling tool call repair, persistence and usage record,
// so the conversation is an ordinary session of the caller. It is for a
// host that has authenticated the caller another way (a chat bot, for a
// linked user); caller.Bearer is what the API tools send.
//
// Errors before a run: ErrSessionBusy, ErrSessionNotFound (no session of
// the caller has that id), ErrNoModelCredential, an invalid request, or a
// setup failure (wrapping context.DeadlineExceeded when SetupTimeout
// fired, ctx's error when ctx ended). A caller ServiceOptions.Limiter
// refuses gets the *LimitError, *InFlightError or *UncostedError
// (errors.As), or ErrLimiterUnavailable when the limiter failed and
// ServiceOptions.LimiterRequired is set; its text is the sentence to show
// and TurnResult.StopReason the matching stop reason. The session is left
// as it was, and none is created. A refusal during the run is no error:
// TurnResult.StopReason says which and Text is the sentence. A run that fails reports it in
// TurnResult.Error with a nil error. When ctx ends during the run the run
// is cancelled, what it produced is persisted, and Turn returns.
func (s *Service) Turn(ctx context.Context, caller Caller, in TurnRequest) (TurnResult, error) {
	if caller.AccountID == "" || caller.UserID == "" {
		return TurnResult{}, errors.New("ai: no caller identity")
	}
	prompt := strings.TrimSpace(in.Prompt)
	switch {
	case prompt == "":
		return TurnResult{}, errors.New("ai: a prompt is required")
	case len(prompt) > MaxPromptBytes:
		return TurnResult{}, fmt.Errorf("ai: the prompt is longer than %d bytes", MaxPromptBytes)
	}
	if err := ctx.Err(); err != nil {
		return TurnResult{}, err
	}

	var (
		session  *Session
		cred     Credential
		provider Provider
		key      string
		err      error
		limit    = s.newRunLimit(caller)
	)
	defer limit.done()
	// refused asks the limiter before the run and records a refusal.
	refused := func() *runStop {
		stop := limit.admit(ctx, provider)
		if stop != nil {
			s.recordRefusal(ctx, caller, session, provider, cred, limit, stop)
		}
		return stop
	}
	if in.SessionID == "" {
		title := strings.TrimSpace(in.Title)
		if utf8.RuneCountInString(title) > MaxTitleRunes {
			return TurnResult{}, fmt.Errorf("ai: the title is longer than %d characters", MaxTitleRunes)
		}
		if in.Model != "" && !s.offersModel(ctx, caller, in.Model) {
			return TurnResult{}, fmt.Errorf("%w: the model is not offered to the caller", ErrNoModelCredential)
		}
		if cred, provider, err = s.resolveModel(ctx, caller, in.Model); err != nil {
			return TurnResult{}, err
		}
		session = &Session{
			AccountID:  caller.AccountID,
			UserID:     caller.UserID,
			Title:      title,
			Provider:   provider.Name(),
			Model:      provider.Model(),
			Credential: cred.Name,
			Messages:   []Message{},
		}
		// Before the session is stored, so a refused caller does not
		// gather empty ones; the record then names no session.
		if stop := refused(); stop != nil {
			return TurnResult{StopReason: stop.reason}, stop.err
		}
		if err := s.opts.Sessions.Put(ctx, session); err != nil {
			s.logErr(err, "ai: create session")
			return TurnResult{}, errors.New("ai: creating the session failed")
		}
		key = runKey(caller, session.ID)
	} else {
		key = runKey(caller, in.SessionID)
	}
	// As in SendMessage: lock before loading, under a key scoped to the
	// caller.
	if !s.lock(key) {
		return TurnResult{}, ErrSessionBusy
	}
	defer s.unlock(key)
	if session == nil {
		session, err = s.opts.Sessions.Get(ctx, caller.AccountID, caller.UserID, in.SessionID)
		switch {
		case errors.Is(err, ErrSessionNotFound):
			return TurnResult{}, ErrSessionNotFound
		case err != nil:
			s.logErr(err, "ai: get session")
			return TurnResult{}, errors.New("ai: reading the session failed")
		}
		if cred, provider, err = s.resolveModel(ctx, caller, session.Credential); err != nil {
			return TurnResult{}, err
		}
		if err := sameProvider(session, provider); err != nil {
			return TurnResult{}, fmt.Errorf("ai: %w", err)
		}
		if stop := refused(); stop != nil {
			return TurnResult{SessionID: session.ID, StopReason: stop.reason}, stop.err
		}
	}

	stats := &runStats{started: limit.started, limit: limit}
	defer s.recordRun(ctx, caller, session, provider, cred, stats)
	s.repair(session, provider)

	setup, err := s.prepare(ctx, caller, prompt, runSetup{plain: in.Plain, instructions: in.Instructions, rewrite: in.Tools, first: len(session.Messages) == 0})
	if err != nil {
		switch {
		case ctx.Err() != nil:
			stats.err = "the turn was cancelled while the run was prepared"
			return TurnResult{SessionID: session.ID}, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			s.logErr(err, "ai: run setup")
			stats.err = "preparing the run timed out"
			return TurnResult{SessionID: session.ID}, fmt.Errorf("ai: %s: %w", stats.err, context.DeadlineExceeded)
		default:
			s.logErr(err, "ai: run setup")
			stats.err = "building the tool set failed"
			return TurnResult{SessionID: session.ID}, errors.New("ai: " + stats.err)
		}
	}
	defer closeTools(setup.tools)

	approve := func(_ context.Context, _ ToolCall, t Tool) bool {
		return caller.MayRun(t, s.opts.AllowWrites, s.allowed(t.Name()))
	}
	if in.Approve != nil {
		approve = func(ctx context.Context, call ToolCall, t Tool) bool {
			if t.ReadOnly() || s.allowed(t.Name()) {
				return true
			}
			// A caller that reads only runs no write, whoever approves.
			if caller.ReadOnly {
				return false
			}
			// A press that comes after the turn ended runs nothing.
			return in.Approve(ctx, call, t) && ctx.Err() == nil
		}
	}
	agent, err := s.newAgent(provider, setup, limit, approve)
	if err != nil {
		s.logErr(err, "ai: new agent")
		stats.err = "starting the run failed"
		return TurnResult{SessionID: session.ID}, errors.New("ai: " + stats.err)
	}

	run := s.startRun(ctx, caller, agent, session, prompt, setup.prompt)
	defer run.stop()
	gone := ctx.Done()
	for open := true; open; {
		select {
		case e, ok := <-run.events:
			if !ok {
				open = false
				break
			}
			stats.observe(e)
			s.emitTo(in.Emit, e)
		case <-gone:
			// Stop the run and drain what it still emits so its goroutine
			// ends, then persist.
			run.cancel()
			gone = nil
		}
	}
	run.persist()

	out := TurnResult{
		SessionID:  session.ID,
		StopReason: stats.stopReason,
		Usage:      stats.usage,
		ToolCalls:  stats.toolCalls,
		Error:      redact(stats.err, cred.Bearer, caller.Bearer),
	}
	for i := len(session.Messages) - 1; i >= run.userIndex; i-- {
		if session.Messages[i].Role == RoleAssistant {
			out.Text = session.Messages[i].Text
			break
		}
	}
	return out, nil
}

// emitTo hands e to a host's Emit; a panic there is logged, never
// propagated, so the run is still drained and persisted.
func (s *Service) emitTo(emit func(Event), e Event) {
	if emit == nil {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			s.logErr(fmt.Errorf("%v", v), "ai: turn: Emit panicked")
		}
	}()
	emit(e)
}
