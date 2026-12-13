package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAssistantChatThroughTheGateway runs the assistant's OpenAI provider
// in gateway mode (openai.Options.GatewayToken) against this gateway's
// POST /v1/chat/completions on a chat alias: the tools reach the upstream
// as sent, the streamed tool call comes back whole, the answer streams
// (the upstream holds its second half until the provider has emitted the
// first), the tool result goes back in the history, and each call is
// recorded with its tokens under the caller's identity.
func TestAssistantChatThroughTheGateway(t *testing.T) {
	f, _, up := passFixture(t)
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"fast-cheap"}}))

	firstText := make(chan struct{})
	write := func(w http.ResponseWriter, lines ...string) {
		for _, l := range lines {
			_, _ = io.WriteString(w, "data: "+l+"\n\n")
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
	up.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if n == 1 {
			write(w,
				`{"choices":[{"index":0,"delta":{"role":"assistant","content":"Let me "},"finish_reason":null}]}`,
			)
			select {
			case <-firstText:
			case <-time.After(2 * time.Second):
				t.Error("the first delta did not reach the provider before the stream ended")
			}
			write(w,
				`{"choices":[{"index":0,"delta":{"content":"check."},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_thing","arguments":"{\"id\":"}}]},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"42\"}"}}]},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30}}`,
				`[DONE]`,
			)
			return
		}
		write(w,
			`{"choices":[{"index":0,"delta":{"role":"assistant","content":"Thing 42 is fine."},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":160,"completion_tokens":8}}`,
			`[DONE]`,
		)
	})

	p, err := openai.New(ai.Credential{Name: "fast-cheap", Provider: ai.ProviderGateway, Endpoint: f.http.URL + "/v1", Model: "fast-cheap"},
		openai.Options{GatewayToken: func(context.Context) (string, error) { return f.user.token, nil }})
	require.NoError(t, err)
	tool := ai.NewTool("get_thing", "Fetch a thing by id.", json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`), true, nil)

	var text strings.Builder
	closed := false
	turn, err := p.Turn(context.Background(), ai.TurnInput{
		System:   "be brief",
		Messages: []ai.Message{p.UserMessage("look at thing 42")},
		Tools:    []ai.Tool{tool},
	}, func(e ai.Event) {
		if e.Type == ai.EventText {
			text.WriteString(e.Text)
			if !closed {
				closed = true
				close(firstText)
			}
		}
	})
	require.NoError(t, err)
	assert.Equal(t, "Let me check.", text.String())
	require.Len(t, turn.ToolCalls, 1)
	assert.Equal(t, "get_thing", turn.ToolCalls[0].Name)
	assert.JSONEq(t, `{"id":"42"}`, string(turn.ToolCalls[0].Input))
	assert.Equal(t, ai.StopReasonToolUse, turn.StopReason)
	assert.Equal(t, int64(120), turn.Usage.InputTokens)

	results := p.ToolResultMessage([]ai.ToolResult{{ID: "call_1", Name: "get_thing", Result: ai.Result{Content: "fine"}}})
	final, err := p.Turn(context.Background(), ai.TurnInput{
		System:   "be brief",
		Messages: []ai.Message{p.UserMessage("look at thing 42"), turn.Message, results},
		Tools:    []ai.Tool{tool},
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "Thing 42 is fine.", final.Text)

	require.Equal(t, 2, up.count())
	for i := range 2 {
		var body map[string]any
		require.NoError(t, json.Unmarshal(up.call(i).body, &body))
		assert.Equal(t, "/api/v1/chat/completions", up.call(i).path)
		assert.Equal(t, "qwen/qwen3-32b", body["model"], "the alias's upstream model")
		assert.Equal(t, true, body["stream"])
		assert.Equal(t, map[string]any{"include_usage": true}, body["stream_options"])
		tools, _ := body["tools"].([]any)
		require.Len(t, tools, 1)
		assert.Equal(t, "get_thing", tools[0].(map[string]any)["function"].(map[string]any)["name"])
		assert.NotContains(t, up.call(i).header.Get("Authorization"), f.user.token, "the caller's token stays at the gateway")
	}
	var second map[string]any
	require.NoError(t, json.Unmarshal(up.call(1).body, &second))
	msgs := second["messages"].([]any)
	require.Len(t, msgs, 4)
	assert.Equal(t, "system", msgs[0].(map[string]any)["role"])
	calls := msgs[2].(map[string]any)["tool_calls"].([]any)
	require.Len(t, calls, 1)
	assert.Equal(t, "call_1", calls[0].(map[string]any)["id"])
	assert.Equal(t, "tool", msgs[3].(map[string]any)["role"])
	assert.Equal(t, "call_1", msgs[3].(map[string]any)["tool_call_id"])

	f.waitUsage(t, 2)
	rec := f.usage.last(t)
	assert.Equal(t, "fast-cheap", rec.Alias)
	assert.Equal(t, ai.OperationChat, rec.Operation)
	assert.Equal(t, int64(8), rec.Usage.OutputTokens)
}
