package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithCostMicros(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"after the last member", `{"id":"x","usage":{"input_tokens":3}}`, `{"id":"x","usage":{"input_tokens":3,"cost_micros":42}}`},
		{"an empty usage", `{"usage":{}}`, `{"usage":{"cost_micros":42}}`},
		{"usage first", `{"usage":{"a":1},"z":[1,2]}`, `{"usage":{"a":1,"cost_micros":42},"z":[1,2]}`},
		{"indented", "{\n  \"usage\": {\n    \"a\": 1\n  }\n}", "{\n  \"usage\": {\n    \"a\": 1,\"cost_micros\":42\n  }\n}"},
		{"one held is replaced", `{"usage":{"cost_micros":7,"a":1}}`, `{"usage":{"cost_micros":42,"a":1}}`},
		{"one held with blanks", `{"usage":{"a":1, "cost_micros" : 7 }}`, `{"usage":{"a":1, "cost_micros" : 42 }}`},
		{"OpenRouter's cost stays", `{"usage":{"prompt_tokens":1,"cost":0.000321}}`, `{"usage":{"prompt_tokens":1,"cost":0.000321,"cost_micros":42}}`},
		{"the top-level usage only", `{"choices":[{"usage":{"a":1}}],"message":{"usage":{}},"usage":{"b":2}}`,
			`{"choices":[{"usage":{"a":1}}],"message":{"usage":{}},"usage":{"b":2,"cost_micros":42}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := withCostMicros([]byte(tc.in), 42)
			require.True(t, ok)
			assert.Equal(t, tc.want, string(got))
			assert.True(t, json.Valid(got))
		})
	}
	for _, in := range []string{`{"message":{"usage":{"a":1}}}`, `{"usage":null}`, `{"usage":5}`, `[]`, `not json`, `{"usage":{"a":}}`, ``} {
		_, ok := withCostMicros([]byte(in), 42)
		assert.False(t, ok, in)
	}
}

// answerCost is the usage.cost_micros of a JSON answer.
func answerCost(t *testing.T, body string) (int64, bool) {
	t.Helper()
	var ans struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &ans), body)
	raw, ok := ans.Usage["cost_micros"]
	if !ok {
		return 0, false
	}
	var n int64
	require.NoError(t, json.Unmarshal(raw, &n))
	return n, true
}

// streamCost is the usage.cost_micros of a stream's data lines: the
// value, the type of the event (or "chunk") that carried it, and how many
// carried one.
func streamCost(t *testing.T, body string) (cost int64, carrier string, n int) {
	t.Helper()
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var ev struct {
			Type    string                     `json:"type"`
			Usage   map[string]json.RawMessage `json:"usage"`
			Message *struct {
				Usage map[string]json.RawMessage `json:"usage"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &ev), data)
		if ev.Message != nil {
			assert.NotContains(t, ev.Message.Usage, "cost_micros", "message_start carries no cost")
		}
		raw, ok := ev.Usage["cost_micros"]
		if !ok {
			continue
		}
		require.NoError(t, json.Unmarshal(raw, &cost))
		carrier, n = ev.Type, n+1
		if carrier == "" {
			carrier = "chunk"
		}
	}
	return cost, carrier, n
}

// withoutCost is a JSON answer without usage.cost_micros, decoded.
func withoutCost(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &m))
	if u, ok := m["usage"].(map[string]any); ok {
		delete(u, "cost_micros")
	}
	return m
}

const (
	anthropicAnswer = `{"id":"msg_1","type":"message","content":[{"type":"text","text":"` + upstreamEcho + `"}],` +
		`"usage":{"input_tokens":1000,"output_tokens":500,"cache_read_input_tokens":10000,"cache_creation_input_tokens":2000}}`
	anthropicStream = "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":1000,"output_tokens":1,"cache_read_input_tokens":10000,"cache_creation_input_tokens":2000}}}` + "\n\n" +
		"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + upstreamEcho + `"}}` + "\n\n" +
		"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":500}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
)

// withPlainAlias adds a messages alias without prices.
func withPlainAlias(o *Options) {
	o.Config.Aliases["plain"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-sonnet-5-5"}
}

func TestMessagesAnswerCarriesItsCost(t *testing.T) {
	f, ant, _ := passFixture(t, withPlainAlias)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, anthropicAnswer)
	})
	n := 0
	for _, path := range []string{"/v1/messages", "/api/v1/messages"} {
		resp, body := f.post(t, f.admin, path, messagesFor("smart", false), nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		n++
		f.waitUsage(t, n)
		rec := f.usage.last(t)
		cost, ok := answerCost(t, body)
		require.True(t, ok, "%s: a priced answer carries its cost", path)
		// 1000*2 + 500*10 + 10000*0.10 + 2000*2.5 millionths of a dollar.
		assert.EqualValues(t, 13000, rec.Usage.CostMicros)
		assert.Equal(t, rec.Usage.CostMicros, cost, "%s: the cost the usage record got", path)
		assert.Equal(t, withoutCost(t, anthropicAnswer), withoutCost(t, body), "nothing else changes")
	}

	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("plain", false), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, anthropicAnswer, body, "an unpriced answer passes as it came")
	f.waitUsage(t, n+1)
	assert.EqualValues(t, 0, f.usage.last(t).Usage.CostMicros)
	noLeak(t, f)
}

func TestMessagesStreamCarriesItsCostInItsLastUsage(t *testing.T) {
	f, ant, _ := passFixture(t, withPlainAlias)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, anthropicStream)
	})
	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("smart", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	cost, carrier, count := streamCost(t, body)
	assert.Equal(t, 1, count, "one event carries the cost")
	assert.Equal(t, "message_delta", carrier)
	assert.EqualValues(t, 13000, rec.Usage.CostMicros)
	assert.Equal(t, rec.Usage.CostMicros, cost, "the cost the usage record got")
	assert.Equal(t, strings.Replace(anthropicStream, `"usage":{"output_tokens":500}`, `"usage":{"output_tokens":500,"cost_micros":13000}`, 1), body,
		"every other byte as it came")

	resp, body = f.post(t, f.admin, "/v1/messages", messagesFor("plain", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, anthropicStream, body, "an unpriced stream passes as it came")
	f.waitUsage(t, 2)

	// A stream without a message_delta usage gets no cost.
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Replace(anthropicStream, `,"usage":{"output_tokens":500}`, ``, 1))
	})
	resp, body = f.post(t, f.admin, "/v1/messages", messagesFor("smart", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.NotContains(t, body, "cost_micros")
	noLeak(t, f)
}

func TestChatAnswerCarriesTheUpstreamsCost(t *testing.T) {
	f, _, or := passFixture(t)
	const chatAnswer = `{"id":"gen-1","choices":[{"message":{"role":"assistant","content":"` + upstreamEcho + `"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":120,"completion_tokens":30,"cost":0.000321}}`
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chatAnswer)
	})
	chat := `{"model":"fast-cheap","messages":[{"role":"user","content":"` + secretQuery + `"}]}`
	resp, body := f.post(t, f.admin, "/v1/chat/completions", chat, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	cost, ok := answerCost(t, body)
	require.True(t, ok, "an answer the upstream priced carries the cost")
	assert.EqualValues(t, 321, rec.Usage.CostMicros)
	assert.Equal(t, rec.Usage.CostMicros, cost)
	assert.Contains(t, body, `"cost":0.000321`, "OpenRouter's own cost stays")
	assert.Equal(t, withoutCost(t, chatAnswer), withoutCost(t, body))

	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\""+upstreamEcho+"\"}}],\"usage\":null}\n\n")
		_, _ = io.WriteString(w, ": OPENROUTER PROCESSING\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":null}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":30,\"cost\":0.000654}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	stream := strings.Replace(chat, `"model":"fast-cheap"`, `"model":"fast-cheap","stream":true`, 1)
	resp, body = f.post(t, f.admin, "/v1/chat/completions", stream, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 2)
	rec = f.usage.last(t)
	cost, carrier, count := streamCost(t, body)
	assert.Equal(t, 1, count, "the chunk with the usage carries the cost")
	assert.Equal(t, "chunk", carrier)
	assert.EqualValues(t, 654, rec.Usage.CostMicros)
	assert.Equal(t, rec.Usage.CostMicros, cost)
	assert.Contains(t, body, `"cost":0.000654,"cost_micros":654}`)
	assert.Contains(t, body, ": OPENROUTER PROCESSING\n\n")
	noLeak(t, f)
}

func TestVertexAnswersCarryTheirCost(t *testing.T) {
	stub := newCloudStub(t)
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict", answer(t, "vertex/messages.response.json", nil))
	sse := readTestdata(t, "vertex/messages-stream.sse")
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:streamRawPredict", func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = w.Write(sse)
	})
	chatStream := "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"" + upstreamEcho + "\"}}]}\n\n" +
		"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10,\"total_tokens\":30}}\n\n" +
		"data: [DONE]\n\n"
	stub.on(vertexBase+"/endpoints/openapi/chat/completions", func(w http.ResponseWriter, req cloudReq) {
		var head struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(req.body, &head)
		if !head.Stream {
			answer(t, "vertex/chat.response.json", nil)(w, req)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatStream)
	})
	f := cloudFixture(t, stub, func(o *Options) {
		o.Config.Aliases["gemini-priced"] = Alias{Type: TypeChat, Upstream: "vertex", Model: "gemini-2.5-flash", Prices: Prices{Input: "1", Output: "2"}}
	})
	f.vault.set("vertex", stub.serviceAccountJSON(t))
	chat := func(alias string, stream bool) string {
		return `{"model":"` + alias + `","stream":` + map[bool]string{true: "true", false: "false"}[stream] +
			`,"messages":[{"role":"user","content":"` + secretQuery + `"}],"max_tokens":32}`
	}

	n := 0
	for _, tc := range []struct {
		name, path, body string
		stream           bool
		want             int64
		priced           bool
	}{
		// 1000*4 + 500*20 + 2000*5 millionths of a dollar.
		{"messages", "/v1/messages", messagesFor("claude-vertex", false), false, 24000, true},
		// 100*4 + 50*20.
		{"messages stream", "/v1/messages", messagesFor("claude-vertex", true), true, 1400, true},
		// 20*1 + 10*2.
		{"chat", "/v1/chat/completions", chat("gemini-priced", false), false, 40, true},
		{"chat stream", "/v1/chat/completions", chat("gemini-priced", true), true, 40, true},
		{"unpriced chat", "/v1/chat/completions", chat("gemini-chat", false), false, 0, false},
		{"unpriced chat stream", "/v1/chat/completions", chat("gemini-chat", true), true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := f.post(t, f.admin, tc.path, tc.body, nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			n++
			f.waitUsage(t, n)
			rec := f.usage.last(t)
			assert.Equal(t, tc.want, rec.Usage.CostMicros)
			if !tc.priced {
				assert.NotContains(t, body, "cost_micros", "an unpriced answer gets no cost")
				return
			}
			var cost int64
			if tc.stream {
				var count int
				cost, _, count = streamCost(t, body)
				assert.Equal(t, 1, count)
			} else {
				var ok bool
				cost, ok = answerCost(t, body)
				require.True(t, ok)
			}
			assert.Equal(t, rec.Usage.CostMicros, cost, "the cost the usage record got")
		})
	}
	cloudNoLeak(t, f)
}

// noLeak fails when a text, a key or an upstream answer appears in the
// logs or the usage records.
func noLeak(t *testing.T, f *fixture) {
	t.Helper()
	f.usage.mu.Lock()
	recs := mustJSON(f.usage.records)
	f.usage.mu.Unlock()
	everything := f.logs.all() + "\n" + recs
	for _, s := range []string{anthropicKey, upstreamKey, secretText, secretQuery, upstreamEcho} {
		assert.NotContains(t, everything, s)
	}
}
