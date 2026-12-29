package gateway

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHeaderBetas(t *testing.T) {
	h := http.Header{}
	h.Add("Anthropic-Beta", " a-1, b-2 ,,")
	h.Add("Anthropic-Beta", "b-2,c-3")
	h.Add("Anthropic-Beta", "")
	assert.Equal(t, []string{"a-1", "b-2", "c-3"}, headerBetas(h))
	assert.Nil(t, headerBetas(http.Header{}))
}

func TestCloudBodyBetas(t *testing.T) {
	sent := func(t *testing.T, body string, betas []string) map[string]json.RawMessage {
		t.Helper()
		out, err := cloudBody([]byte(body), []string{"model"}, "v", betas)
		require.NoError(t, err)
		var m map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &m))
		return m
	}
	// The headers' betas, after the body's, without repeats.
	m := sent(t, `{"model":"m","anthropic_beta":["x-1","a-1"],"messages":[]}`, []string{"a-1", "b-2"})
	assert.JSONEq(t, `["x-1","a-1","b-2"]`, string(m["anthropic_beta"]))
	m = sent(t, `{"messages":[]}`, []string{"a-1"})
	assert.JSONEq(t, `["a-1"]`, string(m["anthropic_beta"]))
	// None anywhere: no key.
	m = sent(t, `{"messages":[]}`, nil)
	assert.NotContains(t, m, "anthropic_beta")
	// The body's own empty list stays.
	m = sent(t, `{"anthropic_beta":[]}`, nil)
	assert.JSONEq(t, `[]`, string(m["anthropic_beta"]))

	// Anything but an array of strings is refused.
	for _, bad := range []string{`"x-1"`, `[1]`, `null`, `{"a":1}`, `["a",2]`} {
		_, err := cloudBody([]byte(`{"anthropic_beta":`+bad+`}`), nil, "v", nil)
		assert.ErrorIs(t, err, errBetaShape, bad)
	}
}

func TestCloudBodyMovesTheCacheBreakpoint(t *testing.T) {
	moved := func(t *testing.T, body string) (map[string]json.RawMessage, []map[string]any) {
		t.Helper()
		out, err := cloudBody([]byte(body), nil, "v", nil)
		require.NoError(t, err)
		var m map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &m))
		assert.NotContains(t, m, "cache_control", "no top-level breakpoint goes to a cloud")
		var msgs []map[string]any
		require.NoError(t, json.Unmarshal(m["messages"], &msgs))
		return m, msgs
	}

	// A string content becomes one text block carrying it.
	_, msgs := moved(t, `{"cache_control":{"type":"ephemeral","ttl":"1h"},"messages":[{"role":"user","content":"a <b> & c"}]}`)
	assert.Equal(t, []any{map[string]any{"type": "text", "text": "a <b> & c", "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}, msgs[0]["content"])

	// On blocks: the last block of the last message, and no other.
	_, msgs = moved(t, `{"messages":[{"role":"user","content":[{"type":"text","text":"one"}]},{"role":"assistant","content":[{"type":"text","text":"two"},{"type":"tool_use","id":"t","name":"n","input":{}}]}],"cache_control":{"type":"ephemeral"}}`)
	first := msgs[0]["content"].([]any)
	assert.NotContains(t, first[0], "cache_control")
	last := msgs[1]["content"].([]any)
	assert.NotContains(t, last[0], "cache_control")
	assert.Equal(t, map[string]any{"type": "ephemeral"}, last[1].(map[string]any)["cache_control"])

	// A block that has one keeps its own.
	_, msgs = moved(t, `{"cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]}`)
	assert.Equal(t, map[string]any{"type": "ephemeral", "ttl": "5m"}, msgs[0]["content"].([]any)[0].(map[string]any)["cache_control"])

	// Without a block to put it on, it is dropped.
	m, _ := moved(t, `{"cache_control":{"type":"ephemeral"},"messages":[]}`)
	assert.JSONEq(t, `[]`, string(m["messages"]))

	// Without a top-level breakpoint the messages keep their bytes.
	out, err := cloudBody([]byte(`{"messages":[{"role":"user","content":"x"}]}`), nil, "v", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"messages":[{"role":"user","content":"x"}],"anthropic_version":"v"}`, string(out))
}

// The betas reach Bedrock and Vertex in the body, and Vertex also as its
// anthropic-beta header (it enables compaction from the header alone);
// Bedrock gets no such header, streamed or not. A body anthropic_beta of
// another shape is a 400 that reaches no upstream.
func TestCloudMessagesCarryTheBetas(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke", answer(t, "bedrock/messages.response.json", nil))
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict", answer(t, "vertex/messages.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	for i, alias := range []string{"claude-bedrock", "claude-vertex"} {
		body := `{"model":"` + alias + `","max_tokens":8,"anthropic_beta":["body-beta"],"cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":"hi"}]}`
		resp, out := f.post(t, f.admin, "/v1/messages", body, map[string]string{"anthropic-beta": "one-beta, two-beta,body-beta"})
		require.Equal(t, http.StatusOK, resp.StatusCode, out)
		got := stub.call(stub.count() - 1)
		if alias == "claude-vertex" {
			assert.Equal(t, []string{"body-beta,one-beta,two-beta"}, got.header.Values("Anthropic-Beta"), alias)
		} else {
			assert.Empty(t, got.header.Values("Anthropic-Beta"), alias)
		}
		var sent map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(got.body, &sent))
		assert.JSONEq(t, `["body-beta","one-beta","two-beta"]`, string(sent["anthropic_beta"]), alias)
		assert.NotContains(t, sent, "cache_control", alias)
		assert.JSONEq(t, `[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]`, string(sent["messages"]), alias)
		f.waitUsage(t, i+1)
	}

	// A streamed call goes to another of Bedrock's URLs, with the same body.
	var frames [][]byte
	for _, e := range streamEvents(t) {
		frames = append(frames, chunkFrame(t, e))
	}
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke-with-response-stream", eventStreamAnswer(frames...))
	resp, out := f.post(t, f.admin, "/v1/messages",
		`{"model":"claude-bedrock","max_tokens":8,"stream":true,"anthropic_beta":["body-beta"],"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"anthropic-beta": "one-beta"})
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	streamed := stub.call(stub.count() - 1)
	assert.Contains(t, streamed.path, "invoke-with-response-stream")
	assert.Empty(t, streamed.header.Values("Anthropic-Beta"))
	var sent map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(streamed.body, &sent))
	assert.JSONEq(t, `["body-beta","one-beta"]`, string(sent["anthropic_beta"]))
	f.waitUsage(t, 3)

	calls := stub.count()
	for _, alias := range []string{"claude-bedrock", "claude-vertex"} {
		resp, out := f.post(t, f.admin, "/v1/messages", `{"model":"`+alias+`","max_tokens":8,"anthropic_beta":"one-beta","messages":[]}`, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, out)
		var e AnthropicErrorBody
		require.NoError(t, json.Unmarshal([]byte(out), &e), out)
		assert.Equal(t, "invalid_request_error", e.Error.Type)
		assert.Contains(t, e.Error.Message, "anthropic_beta")
	}
	assert.Equal(t, calls, stub.count(), "no upstream is called")
}

// Server-side fallback is offered by no cloud: its betas and the body's
// fallbacks never reach Bedrock or Vertex, in the body or in Vertex's
// header, and the other betas still do.
func TestCloudsGetNoServerSideFallback(t *testing.T) {
	body, betas, err := cloudBodyBetas(
		[]byte(`{"model":"m","fallbacks":"default","anthropic_beta":["server-side-fallback-2026-07-01","compact-2026-01-12"],"messages":[]}`),
		[]string{"model"}, "v", []string{"server-side-fallback-2026-07-01", "interleaved-x"})
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &m))
	assert.NotContains(t, m, "fallbacks")
	assert.JSONEq(t, `["compact-2026-01-12","interleaved-x"]`, string(m["anthropic_beta"]))
	assert.Equal(t, []string{"compact-2026-01-12", "interleaved-x"}, betas)

	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict", answer(t, "vertex/messages.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))
	resp, out := f.post(t, f.admin, "/v1/messages",
		`{"model":"claude-vertex","max_tokens":8,"fallbacks":"default","messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"anthropic-beta": "server-side-fallback-2026-07-01,compact-2026-01-12"})
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	got := stub.call(stub.count() - 1)
	assert.Equal(t, []string{"compact-2026-01-12"}, got.header.Values("Anthropic-Beta"))
	assert.NotContains(t, string(got.body), "fallback")
}
