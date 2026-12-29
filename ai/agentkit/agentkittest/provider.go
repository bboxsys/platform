// Package agentkittest is a scripted ai.Provider for tests: it plays canned
// model turns, tool calls included, and records what each turn was given,
// so an agent's tests run its whole loop without a model or a network.
//
//	p := agentkittest.New(
//		agentkittest.Calls(agentkittest.Call("read_file", map[string]any{"path": "alert.json"})),
//		agentkittest.Calls(agentkittest.Call("submit", map[string]any{"cause": "..."})),
//	)
//	runner := &agentkit.Runner{Provider: p}
//
// After the run, p.Requests() holds each turn's input: the tools offered
// and the messages; ToolNames and ResultsSeen read them.
package agentkittest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai"
)

// Turn is one canned model turn.
type Turn struct {
	// Text is the visible text of the turn.
	Text string
	// Calls are the tool calls the model asks for.
	Calls []ai.ToolCall
	// StopReason defaults to tool_use with calls and end_turn without.
	StopReason string
	Usage      ai.Usage
	// Err fails the turn, as a provider error.
	Err error
	// Wait delays the turn (or until the context ends), for timeouts.
	Wait time.Duration
}

// Text is a turn that answers in text and ends.
func Text(s string) Turn { return Turn{Text: s} }

// Calls is a turn that asks for tool calls.
func Calls(calls ...ai.ToolCall) Turn { return Turn{Calls: calls} }

// Call is one tool call; input is marshalled to JSON (a string or
// json.RawMessage is taken as JSON already).
func Call(name string, input any) ai.ToolCall {
	var raw json.RawMessage
	switch v := input.(type) {
	case json.RawMessage:
		raw = v
	case string:
		raw = json.RawMessage(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			panic(fmt.Sprintf("agentkittest: input of %s: %v", name, err))
		}
		raw = b
	}
	return ai.ToolCall{Name: name, Input: raw}
}

// ErrScriptExhausted is the error of a turn past the end of the script.
var ErrScriptExhausted = errors.New("agentkittest: no more scripted turns")

// Provider plays its turns in order.
type Provider struct {
	mu       sync.Mutex
	turns    []Turn
	next     int
	requests []ai.TurnInput
	model    string
}

// New returns a provider that plays turns in order.
func New(turns ...Turn) *Provider {
	return &Provider{turns: turns, model: "scripted-model"}
}

// Name returns "scripted".
func (p *Provider) Name() string { return "scripted" }

// Model returns the model name.
func (p *Provider) Model() string { return p.model }

// UserMessage builds a user message of one text block.
func (p *Provider) UserMessage(text string) ai.Message {
	content, _ := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	return ai.Message{Role: ai.RoleUser, Content: content, Text: text}
}

// ToolResultMessage builds the user message carrying the results; its
// Content is the results whole, as JSON (ResultsSeen reads them back).
func (p *Provider) ToolResultMessage(results []ai.ToolResult) ai.Message {
	content, _ := json.Marshal(results)
	return ai.Message{Role: ai.RoleUser, Content: content, ToolResults: ai.DisplayToolResults(results)}
}

// Turn plays the next scripted turn.
func (p *Provider) Turn(ctx context.Context, in ai.TurnInput, emit func(ai.Event)) (*ai.Turn, error) {
	p.mu.Lock()
	in.Messages = append([]ai.Message(nil), in.Messages...)
	in.Tools = append([]ai.Tool(nil), in.Tools...)
	p.requests = append(p.requests, in)
	if p.next >= len(p.turns) {
		p.mu.Unlock()
		return nil, ErrScriptExhausted
	}
	t := p.turns[p.next]
	n := p.next
	p.next++
	p.mu.Unlock()

	if t.Wait > 0 {
		timer := time.NewTimer(t.Wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if t.Err != nil {
		return nil, t.Err
	}
	if emit != nil && t.Text != "" {
		emit(ai.Event{Type: ai.EventText, Text: t.Text})
	}
	calls := make([]ai.ToolCall, len(t.Calls))
	for i, c := range t.Calls {
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d_%d", n+1, i+1)
		}
		if len(c.Input) == 0 {
			c.Input = json.RawMessage("{}")
		}
		calls[i] = c
	}
	stop := t.StopReason
	if stop == "" {
		stop = "end_turn"
		if len(calls) > 0 {
			stop = ai.StopReasonToolUse
		}
	}
	content, _ := json.Marshal(map[string]any{"text": t.Text, "calls": calls})
	return &ai.Turn{
		Message:    ai.Message{Role: ai.RoleAssistant, Content: content, Text: t.Text, ToolCalls: calls},
		Text:       t.Text,
		ToolCalls:  calls,
		StopReason: stop,
		Usage:      t.Usage,
	}, nil
}

// Requests returns each turn's input, in order.
func (p *Provider) Requests() []ai.TurnInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ai.TurnInput(nil), p.requests...)
}

// Played is the number of scripted turns played.
func (p *Provider) Played() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next
}

// ToolNames returns the names of the tools offered in turn i.
func (p *Provider) ToolNames(i int) []string {
	reqs := p.Requests()
	if i >= len(reqs) {
		return nil
	}
	names := make([]string, len(reqs[i].Tools))
	for j, t := range reqs[i].Tools {
		names[j] = t.Name()
	}
	return names
}

// ResultsSeen returns the tool results, whole, the model was given at the
// start of turn i (those of turn i-1's calls), nil when there were none.
func (p *Provider) ResultsSeen(i int) []ai.ToolResult {
	reqs := p.Requests()
	if i >= len(reqs) || len(reqs[i].Messages) == 0 {
		return nil
	}
	last := reqs[i].Messages[len(reqs[i].Messages)-1]
	if last.ToolResults == nil {
		return nil
	}
	var results []ai.ToolResult
	if json.Unmarshal(last.Content, &results) != nil {
		return nil
	}
	return results
}
