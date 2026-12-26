package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/ai"
)

const startEvent = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":50,"output_tokens":1,"cache_read_input_tokens":30,"cache_creation_input_tokens":20}}}`

func deltaEvent(usage string) string {
	return ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+usage+`}`)
}

// textEvents is the start of an answer: message_start and one text delta.
func textEvents() []string {
	return []string{
		ev("message_start", startEvent),
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Fi"}}`),
	}
}

// brokenServer writes body and then drops the connection. It counts the
// requests it got.
func brokenServer(t *testing.T, body string) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

func gatewayProvider(t *testing.T, endpoint string, opts Options) *Provider {
	t.Helper()
	p, err := New(ai.Credential{Bearer: "key-1", Endpoint: endpoint + "/v1", Model: "claude-opus-5-5"}, opts)
	require.NoError(t, err)
	return p
}

var costed = Options{GatewayToken: testToken, GatewayCost: true}

// failTurn runs one turn that must fail.
func failTurn(t *testing.T, endpoint string, opts Options) error {
	t.Helper()
	p := gatewayProvider(t, endpoint, opts)
	turn, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("hello")}}, nil)
	require.Error(t, err)
	assert.Nil(t, turn)
	return err
}

func TestFailedTurnCarriesItsUsage(t *testing.T) {
	started := ai.Usage{InputTokens: 50, OutputTokens: 1, CacheReadTokens: 30, CacheWriteTokens: 20}
	ended := func(cost int64) ai.Usage {
		u := started
		u.OutputTokens, u.CostMicros = 9, cost
		return u
	}
	withDelta := sse(append(textEvents(), deltaEvent(`{"output_tokens":4,"cost_micros":500}`), deltaEvent(`{"output_tokens":9,"cost_micros":1234}`))...)
	local := costed
	local.GatewayLocal = true
	for _, tc := range []struct {
		name string
		body string
		opts Options
		want ai.Usage
	}{
		{"broken after message_start", sse(ev("message_start", startEvent)), costed, started},
		{"broken in the text", sse(textEvents()...), costed, started},
		{"broken after message_delta", withDelta, costed, ended(1234)},
		{"this deployment's gateway", withDelta, local, ended(1234)},
		{"gateway without cost reading", withDelta, Options{GatewayToken: testToken}, ended(0)},
		{"no gateway", withDelta, Options{GatewayCost: true}, ended(0)},
		{"malformed event", sse(append(textEvents(), ev("content_block_delta", `{"type":`))...), costed, started},
		{"event out of order", sse(ev("message_start", startEvent), ev("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`)), costed, started},
		{"error event", sse(append(textEvents(), ev("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))...), costed, started},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, requests := brokenServer(t, tc.body)
			err := failTurn(t, url, tc.opts)
			var failed *ai.TurnError
			require.ErrorAs(t, err, &failed)
			assert.Equal(t, tc.want, withoutReported(failed.Usage))
			assert.ErrorContains(t, err, "anthropic: ")
			assert.Equal(t, int32(1), requests.Load(), "an answer that began is never asked for again")
		})
	}
}

func TestFailedTurnBeforeUsageIsPlain(t *testing.T) {
	plain := func(t *testing.T, err error) {
		t.Helper()
		var failed *ai.TurnError
		assert.False(t, errors.As(err, &failed), "%v", err)
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After-Ms", "1")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"no"},"usage":{"input_tokens":7,"cost_micros":999}}`)
			}))
			t.Cleanup(srv.Close)
			err := failTurn(t, srv.URL, costed)
			plain(t, err)
			assert.Equal(t, status, ai.ErrorStatus(err))
		})
	}
	for name, body := range map[string]string{
		"broken before any event": "",
		"broken after a ping":     sse(ev("ping", `{"type":"ping"}`)),
		"start without usage":     sse(ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := brokenServer(t, body)
			plain(t, failTurn(t, url, costed))
		})
	}
}

func TestCancelledTurnCarriesItsUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse(textEvents()...))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	p := gatewayProvider(t, srv.URL, costed)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The caller leaves once it has seen the first text.
	turn, err := p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("hello")}}, func(e ai.Event) {
		if e.Type == ai.EventText {
			cancel()
		}
	})
	assert.Nil(t, turn)
	require.ErrorIs(t, err, context.Canceled)
	var failed *ai.TurnError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, ai.Usage{InputTokens: 50, OutputTokens: 1, CacheReadTokens: 30, CacheWriteTokens: 20}, failed.Usage)
}

// TestRetriedAttemptReportsNoUsage: a first attempt that carries a usage
// of its own but is retried (its status, or the server asking for it),
// then one that breaks. Only the attempt whose stream was read counts.
func TestRetriedAttemptReportsNoUsage(t *testing.T) {
	const other = `{"type":"message_start","message":{"id":"msg_0","type":"message","role":"assistant","content":[],"usage":{"input_tokens":7000,"output_tokens":7000}}}`
	for name, first := range map[string]int{"refused": http.StatusServiceUnavailable, "asked to retry": http.StatusOK} {
		t.Run(name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				if n.Add(1) == 1 {
					w.Header().Set("Retry-After-Ms", "1")
					w.Header().Set("X-Should-Retry", "true")
					w.WriteHeader(first)
					_, _ = io.WriteString(w, sse(ev("message_start", other), deltaEvent(`{"output_tokens":7000,"cost_micros":999999}`)))
					return
				}
				_, _ = io.WriteString(w, sse(ev("message_start", startEvent)))
				_ = http.NewResponseController(w).Flush()
				panic(http.ErrAbortHandler)
			}))
			t.Cleanup(srv.Close)
			err := failTurn(t, srv.URL, costed)
			var failed *ai.TurnError
			require.ErrorAs(t, err, &failed)
			assert.Equal(t, ai.Usage{InputTokens: 50, OutputTokens: 1, CacheReadTokens: 30, CacheWriteTokens: 20}, failed.Usage)
			assert.Equal(t, int32(2), n.Load())
		})
	}
}

func TestAssistantMessage(t *testing.T) {
	p := gatewayProvider(t, "https://gateway.example.com", Options{})
	m := p.AssistantMessage("The budget is spent.")
	assert.Equal(t, ai.RoleAssistant, m.Role)
	assert.Equal(t, `[{"text":"The budget is spent.","type":"text"}]`, string(m.Content))
	assert.Equal(t, "The budget is spent.", m.Text)
	assert.False(t, m.CreatedAt.IsZero())
	assert.Empty(t, m.ToolCalls)
	assert.Empty(t, m.ToolResults)

	// The API takes no empty text block, and the history is sent again.
	for _, text := range []string{"", " \n"} {
		m := p.AssistantMessage(text)
		assert.Equal(t, `[{"text":"(no text)","type":"text"}]`, string(m.Content))
		assert.Equal(t, text, m.Text)
	}

	// The same form as a completed turn of text alone.
	srv, _ := flakyServer(t, 0, deltasStream(`{"output_tokens":9}`))
	turn := runTurn(t, srv.URL, Options{})
	said := p.AssistantMessage(turn.Text)
	said.CreatedAt = turn.Message.CreatedAt
	assert.Equal(t, turn.Message, said)
}

// TestRequestAfterABudgetStop pins the messages of the first request after
// a run a budget ended between its turns: the tool call's turn with its
// thinking, the results, the loop's sentence, the next prompt. An earlier
// assistant message may be written by the client and may lack a thinking
// block; the thinking blocks before it go back unchanged.
func TestRequestAfterABudgetStop(t *testing.T) {
	srv, requests := flakyServer(t, 0, toolUseStream)
	p := gatewayProvider(t, srv.URL, Options{GatewayToken: testToken, GatewayCost: true, CacheConversation: true})
	history := []ai.Message{p.UserMessage("look at thing 42")}
	turn, err := p.Turn(context.Background(), ai.TurnInput{Messages: history, Tools: testTools()}, nil)
	require.NoError(t, err)
	history = append(history, turn.Message,
		p.ToolResultMessage([]ai.ToolResult{{ID: "toolu_1", Name: "get_thing", Result: ai.Result{Content: "fine"}}}),
		p.AssistantMessage("The budget is spent."),
		p.UserMessage("and now?"))

	// As a session store does: the messages go through JSON.
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	var stored []ai.Message
	require.NoError(t, json.Unmarshal(raw, &stored))
	_, err = p.Turn(context.Background(), ai.TurnInput{Messages: stored, Tools: testTools()}, nil)
	require.NoError(t, err)

	got := requests()
	require.Len(t, got, 2)
	var body struct {
		Messages     json.RawMessage `json:"messages"`
		Thinking     json.RawMessage `json:"thinking"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	require.NoError(t, json.Unmarshal([]byte(got[1].body), &body))
	assert.JSONEq(t, `[
		{"role":"user","content":[{"type":"text","text":"look at thing 42"}]},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"Considering.","signature":"sig123"},
			{"type":"text","text":"Let me check."},
			{"type":"tool_use","id":"toolu_1","name":"get_thing","input":{"id":"42"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":false,"content":[{"type":"text","text":"fine"}]}]},
		{"role":"assistant","content":[{"type":"text","text":"The budget is spent."}]},
		{"role":"user","content":[{"type":"text","text":"and now?"}]}
	]`, string(body.Messages))
	assert.JSONEq(t, `{"type":"adaptive","display":"summarized"}`, string(body.Thinking))
	assert.JSONEq(t, `{"type":"ephemeral"}`, string(body.CacheControl))
}

// TestTurnFailsWhenTheStreamIsCutShort: a stream that ends cleanly with
// neither a stop reason nor message_stop, as a gateway's does when its
// upstream broke mid-answer, is a failed call that carries the usage read
// so far, not a finished answer.
func TestTurnFailsWhenTheStreamIsCutShort(t *testing.T) {
	stream := sse(
		ev("message_start", `{"type":"message_start","message":{"id":"msg_cut","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":21,"output_tokens":1}}}`),
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Half an ans"}}`),
	)
	srv, _ := newServer(t, stream)
	p, err := New(ai.Credential{Bearer: "k", Endpoint: srv.URL}, Options{})
	require.NoError(t, err)
	turn, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("x")}}, nil)
	require.Error(t, err)
	assert.Nil(t, turn)
	var te *ai.TurnError
	require.ErrorAs(t, err, &te)
	assert.Equal(t, int64(21), te.Usage.InputTokens)
	assert.Contains(t, err.Error(), "before the message was complete")
}
