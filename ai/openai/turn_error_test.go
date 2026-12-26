package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/ai"
)

// brokenServer streams body and then breaks the connection, or with hold
// keeps it open until the caller leaves.
func brokenServer(t *testing.T, body string, hold bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
		w.(http.Flusher).Flush()
		if hold {
			<-r.Context().Done()
			return
		}
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func event(data string) string { return "data: " + data + "\n\n" }

// signalBody calls read when the provider asks for more after it has read
// left bytes, all that the server sent, so a test can cancel right there.
type signalBody struct {
	io.ReadCloser
	left int
	read func()
}

func (b *signalBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// The provider has consumed what came and asks for more.
		b.read()
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= n
	return n, err
}

type signalTransport struct {
	size int
	read func()
}

func (s signalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		resp.Body = &signalBody{ReadCloser: resp.Body, left: s.size, read: s.read}
	}
	return resp, err
}

// A turn that fails after the usage chunk hands the usage back, with the
// cost only where the cost is read; one that fails once the answer had
// begun and before the usage is an ai.TurnError without usage; one that
// fails before anything of the answer arrived is the plain error.
func TestTurnErrorUsage(t *testing.T) {
	var (
		text  = event(delta(`{"content":"partial"}`))
		usage = event(usageOf(`,"cost_micros":1234`))
	)
	for _, tc := range []struct {
		name    string
		body    string
		ended   bool // the server ends the answer; otherwise it breaks
		cancel  bool // the caller leaves once the body is read
		counted bool
		began   bool // a delta was read and no usage: a TurnError without usage
		message string
	}{
		{name: "broken after the usage", body: text + usage, counted: true, message: "stream"},
		{name: "broken inside the line after the usage", body: text + usage + `data: {"cho`, counted: true, message: "stream"},
		{name: "malformed chunk after the usage", body: text + usage + event(`{nope`), ended: true, counted: true, message: "stream"},
		{name: "error chunk after the usage", body: text + usage + event(`{"error":{"message":"overloaded"}}`), ended: true, counted: true, message: "overloaded"},
		{name: "error chunk with the usage", body: text + event(`{"error":{"message":"overloaded"},"usage":{"prompt_tokens":285,"completion_tokens":149,"prompt_tokens_details":{"cached_tokens":12},"cost_micros":1234}}`), ended: true, counted: true, message: "overloaded"},
		{name: "cancelled after the usage", body: text + usage, cancel: true, counted: true, message: "canceled"},
		{name: "cancelled inside the line after the usage", body: text + usage + `data: {"cho`, cancel: true, counted: true, message: "canceled"},

		{name: "broken before the usage", body: text, began: true, message: "stream"},
		{name: "null usage is none", body: event(`{"choices":[],"usage":null}`), began: true, message: "stream"},
		{name: "malformed chunk before the usage", body: text + event(`{nope`) + usage, ended: true, began: true, message: "stream"},
		{name: "error chunk before the usage", body: text + event(`{"error":"busy"}`), ended: true, began: true, message: "busy"},
		{name: "error chunk before anything", body: event(`{"error":"busy"}`), ended: true, message: "busy"},
		{name: "no message", body: "data: [DONE]\n\n", ended: true, message: "ended without a message"},
		{name: "cancelled before the usage", body: text, cancel: true, began: true, message: "canceled"},
	} {
		for _, mode := range []struct {
			name  string
			build func(ai.Credential, Options) (*Provider, error)
			opts  Options
			cost  int64
		}{
			{"model server", New, Options{}, 0},
			{"ollama", NewOllama, Options{}, 0},
			{"gateway, cost off", New, Options{GatewayToken: gatewayToken}, 0},
			{"gateway, cost on", New, Options{GatewayToken: gatewayToken, GatewayCost: true}, 1234},
			{"own gateway, cost on", New, Options{GatewayToken: gatewayToken, GatewayCost: true, GatewayLocal: true}, 1234},
		} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				var srv *httptest.Server
				if tc.ended {
					srv, _ = newServer(t, stream(tc.body))
				} else {
					srv = brokenServer(t, tc.body, tc.cancel)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				opts := mode.opts
				if tc.cancel {
					opts.HTTPClient = &http.Client{Transport: signalTransport{size: len(tc.body), read: cancel}}
				}
				p, err := mode.build(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, opts)
				require.NoError(t, err)

				turn, err := p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("hi")}}, nil)
				require.ErrorContains(t, err, tc.message)
				assert.Nil(t, turn)
				if tc.cancel {
					assert.ErrorIs(t, err, context.Canceled)
				}
				var failed *ai.TurnError
				if tc.began {
					require.ErrorAs(t, err, &failed)
					assert.Equal(t, ai.Usage{}, failed.Usage)
					return
				}
				if !tc.counted {
					assert.NotErrorAs(t, err, &failed)
					return
				}
				require.ErrorAs(t, err, &failed)
				assert.Equal(t, ai.Usage{InputTokens: 285, OutputTokens: 149, CacheReadTokens: 12, CostMicros: mode.cost}, withoutReported(failed.Usage))
			})
		}
	}
}

// A refused request is the plain error and keeps its status, whatever the
// body claims.
func TestTurnErrorNotForRefusedRequest(t *testing.T) {
	srv, _ := newServer(t, reply{status: 429, ctype: "application/json", body: `{"error":{"message":"slow down"},"usage":{"prompt_tokens":5,"cost_micros":9}}`})
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
	require.NoError(t, err)
	_, err = p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("hi")}}, nil)
	var failed *ai.TurnError
	assert.NotErrorAs(t, err, &failed)
	var refused *httpError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, 429, refused.HTTPStatus())
}

// These end without an error, as they always have: the stream closing in
// good order after the usage without [DONE], and one of a usage alone.
func TestTurnWithUsageThatIsNoFailure(t *testing.T) {
	srv, _ := newServer(t,
		stream(event(delta(`{"content":"ok"}`))+event(usageOf(""))),
		stream(sse(usageOf(""))),
	)
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{})
	require.NoError(t, err)
	for _, want := range []string{"ok", ""} {
		turn := ask(t, context.Background(), p)
		assert.Equal(t, want, turn.Text)
		assert.Equal(t, int64(285), turn.Usage.InputTokens)
	}
}

const refusal = `The budget "daily" is used up.`

// The loop's own sentence is stored as a completed turn of plain text is,
// and goes back to the server as an assistant message without tool_calls.
func TestAssistantMessage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(ai.Credential, Options) (*Provider, error)
		opts  Options
	}{
		{"model server", New, Options{}},
		{"ollama", NewOllama, Options{}},
		{"gateway", New, Options{GatewayToken: gatewayToken, GatewayCost: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, cap := newServer(t, stream(sse(delta(`{"content":"ok"}`), finish("stop"))), answer())
			p, err := tc.build(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, tc.opts)
			require.NoError(t, err)

			m := p.AssistantMessage(refusal)
			assert.Equal(t, `[{"role":"assistant","content":"The budget \"daily\" is used up."}]`, string(m.Content))
			assert.False(t, m.CreatedAt.IsZero())

			// Field for field what a turn that answered the same text stores.
			completed := ask(t, context.Background(), p).Message
			same := p.AssistantMessage("ok")
			same.CreatedAt = completed.CreatedAt
			assert.Equal(t, completed, same)

			_, err = p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("a"), m, p.UserMessage("b")}}, nil)
			require.NoError(t, err)
			assert.Equal(t, []any{
				map[string]any{"role": "user", "content": "a"},
				map[string]any{"role": "assistant", "content": refusal},
				map[string]any{"role": "user", "content": "b"},
			}, cap.bodies[1]["messages"])
		})
	}
}

// The request of the run after a budget stop, whole: the turn before the
// stop with its reasoning and calls, an answer to every call, the loop's
// sentence without reasoning_content or tool_calls, and the new prompt.
func TestRequestAfterBudgetStop(t *testing.T) {
	srv, cap := newServer(t, stream(sse(
		delta(`{"role":"assistant","content":null}`),
		delta(`{"reasoning_content":"Two things."}`),
		delta(`{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_thing","arguments":"{\"id\":\"1\"}"}}]}`),
		delta(`{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"get_thing","arguments":"{\"id\":\"2\"}"}}]}`),
		finish("tool_calls"),
		usageChunk,
	)), stream(endTurnStream))
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
	require.NoError(t, err)

	history := []ai.Message{p.UserMessage("Compare 1 and 2.")}
	turn, err := p.Turn(context.Background(), ai.TurnInput{System: "Be brief.", Messages: history, Tools: testTools()[:1]}, nil)
	require.NoError(t, err)
	require.Len(t, turn.ToolCalls, 2)
	history = append(history, turn.Message, p.ToolResultMessage([]ai.ToolResult{
		{ID: "c1", Name: "get_thing", Result: ai.Result{Content: "one"}},
		{ID: "c2", Name: "get_thing", Result: ai.Result{Content: "two"}},
	}), p.AssistantMessage(refusal))

	// The next run reads the session back from its store.
	raw, err := json.Marshal(append(history, p.UserMessage("Go on.")))
	require.NoError(t, err)
	var stored []ai.Message
	require.NoError(t, json.Unmarshal(raw, &stored))
	_, err = p.Turn(context.Background(), ai.TurnInput{System: "Be brief.", Messages: stored, Tools: testTools()[:1]}, nil)
	require.NoError(t, err)

	got, err := json.Marshal(cap.bodies[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"model": "a",
		"stream": true,
		"stream_options": {"include_usage": true},
		"max_tokens": 8192,
		"messages": [
			{"role": "system", "content": "Be brief."},
			{"role": "user", "content": "Compare 1 and 2."},
			{"role": "assistant", "content": "", "reasoning_content": "Two things.", "tool_calls": [
				{"id": "c1", "type": "function", "function": {"name": "get_thing", "arguments": "{\"id\":\"1\"}"}},
				{"id": "c2", "type": "function", "function": {"name": "get_thing", "arguments": "{\"id\":\"2\"}"}}
			]},
			{"role": "tool", "tool_call_id": "c1", "content": "one"},
			{"role": "tool", "tool_call_id": "c2", "content": "two"},
			{"role": "assistant", "content": "The budget \"daily\" is used up."},
			{"role": "user", "content": "Go on."}
		],
		"tools": [{"type": "function", "function": {
			"name": "get_thing",
			"description": "Fetch a thing by id.",
			"parameters": {"type": "object", "properties": {"id": {"type": "string", "description": "the id"}}, "required": ["id"]}
		}}]
	}`, string(got))
}

// A stream of the model gateway that closes in good order with neither a
// finish reason nor [DONE] was cut short on its way (the gateway's
// upstream broke mid-answer): a failed call, where a model server called
// directly is still taken at its word.
func TestGatewayStreamCutShortIsAFailure(t *testing.T) {
	cut := stream(event(delta(`{"content":"Half an ans"}`)))
	srv, _ := newServer(t, cut, cut)

	gw, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
	require.NoError(t, err)
	_, err = gw.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{gw.UserMessage("x")}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "before the message was complete")

	direct, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{})
	require.NoError(t, err)
	assert.Equal(t, "Half an ans", ask(t, context.Background(), direct).Text)
}

// A stream of the gateway that breaks between the finish reason and the
// usage reads as a whole answer and is not one: without [DONE] and
// without its usage it is a failed call. With [DONE] it stands, usage or
// not, as does one that has both the finish reason and the usage.
func TestGatewayStreamCutBeforeItsUsageIsAFailure(t *testing.T) {
	text := event(delta(`{"content":"All of it"}`)) + event(finish("stop"))
	srv, _ := newServer(t,
		stream(text),
		stream(text+"data: [DONE]\n\n"),
		stream(text+event(usageOf(`,"cost_micros":7`))),
	)
	gw, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
	require.NoError(t, err)

	_, err = gw.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{gw.UserMessage("x")}}, nil)
	require.Error(t, err)
	var failed *ai.TurnError
	require.ErrorAs(t, err, &failed)
	assert.Contains(t, err.Error(), "before the message was complete")

	assert.Equal(t, "All of it", ask(t, context.Background(), gw).Text, "[DONE] ends an answer")
	whole := ask(t, context.Background(), gw)
	assert.Equal(t, "All of it", whole.Text)
	assert.EqualValues(t, 7, whole.Usage.CostMicros)
}
