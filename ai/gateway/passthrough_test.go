package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const anthropicKey = "sk-ant-upstream-secret-0002"

// seen is one request an upstream stub received.
type seen struct {
	path   string
	query  string
	header http.Header
	body   []byte
}

// passStub is an upstream for chat and messages: each call is answered by
// the handler set for it, and recorded.
type passStub struct {
	*httptest.Server
	mu      sync.Mutex
	calls   []seen
	handler func(w http.ResponseWriter, r *http.Request, n int)
}

func newPassStub(t *testing.T) *passStub {
	t.Helper()
	p := &passStub{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.calls = append(p.calls, seen{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: raw})
		n := len(p.calls)
		h := p.handler
		p.mu.Unlock()
		h(w, r, n)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *passStub) set(h func(w http.ResponseWriter, r *http.Request, n int)) {
	p.mu.Lock()
	p.handler = h
	p.mu.Unlock()
}

func (p *passStub) call(i int) seen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[i]
}

func (p *passStub) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// passFixture is the gateway with an anthropic upstream and an OpenRouter
// one for chat, both on stubs.
func passFixture(t *testing.T, mutate ...func(*Options)) (*fixture, *passStub, *passStub) {
	t.Helper()
	ant := newPassStub(t)
	or := newPassStub(t)
	f := newFixture(t, append([]func(*Options){func(o *Options) {
		o.Config.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: ant.URL + "/v1", Credential: "anthropic", Timeout: 2 * time.Second}
		o.Config.Upstreams["anthropic-b"] = Upstream{Kind: KindAnthropic, BaseURL: ant.URL + "/b/v1", Credential: "anthropic", Timeout: 2 * time.Second}
		o.Config.Upstreams["chat"] = Upstream{Kind: KindOpenAICompatible, BaseURL: or.URL + "/api/v1", Credential: "openrouter", Timeout: 2 * time.Second}
		prices := Prices{Input: "4", Output: "20", CacheRead: "0.20", FastFactor: "2"}
		o.Config.Aliases["claude-opus-5-5"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-opus-5-5", Prices: prices, Fallback: "opus-b"}
		o.Config.Aliases["opus-b"] = Alias{Type: TypeMessages, Upstream: "anthropic-b", Model: "claude-opus-5-5", Prices: prices}
		o.Config.Aliases["smart"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-sonnet-5-5", Prices: Prices{Input: "2", Output: "10", CacheRead: "0.10"}}
		o.Config.Aliases["fast-cheap"] = Alias{Type: TypeChat, Upstream: "chat", Model: "qwen/qwen3-32b", ZDR: true, Providers: []string{"deepinfra"}}
	}}, mutate...)...)
	f.vault.set("anthropic", anthropicKey)
	return f, ant, or
}

// post sends a raw body with extra headers as id.
func (f *fixture) post(t *testing.T, id identity, path, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.http.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if id.token != "" {
		req.Header.Set("x-api-key", id.token)
	}
	for k, v := range hdr {
		req.Header.Add(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

// waitUsage waits for n usage records: the record is written after the
// answer has gone out.
func (f *fixture) waitUsage(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return f.usage.count() >= n }, 2*time.Second, 10*time.Millisecond)
}

const messagesBody = `{"stream":false,"system":[{"type":"text","text":"attribution"},{"type":"text","text":"` + secretText + `","cache_control":{"type":"ephemeral"}}],` +
	`"model":"claude-opus-5-5","max_tokens":64,"messages":[{"role":"user","content":"` + secretQuery + `"}]}`

func TestMessagesPassesTheBodyAndHeadersThrough(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Request-Id", "req_1")
		w.Header().Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","content":[{"type":"text","text":"`+upstreamEcho+`"}],`+
			`"usage":{"input_tokens":1000,"output_tokens":500,"cache_read_input_tokens":10000,"cache_creation_input_tokens":2000,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":2000}}}`)
	})
	resp, body := f.post(t, f.admin, "/v1/messages?beta=true", messagesBody, map[string]string{
		"anthropic-version":        "2023-06-01",
		"anthropic-beta":           "context-management-2025-06-27,some-future-beta",
		"x-claude-code-session-id": "sess-1",
		"x-claude-code-agent-id":   "agent-7",
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Contains(t, body, upstreamEcho, "the answer reaches the caller as it came")
	assert.Equal(t, "req_1", resp.Header.Get("Request-Id"))
	assert.Equal(t, "allowed", resp.Header.Get("Anthropic-Ratelimit-Unified-Status"))

	got := ant.call(0)
	assert.Equal(t, "/v1/messages", got.path)
	assert.Equal(t, "beta=true", got.query)
	assert.Equal(t, messagesBody, string(got.body), "the body goes upstream byte for byte")
	assert.Equal(t, anthropicKey, got.header.Get("X-Api-Key"))
	assert.Empty(t, got.header.Get("Authorization"), "the caller's credential never goes upstream")
	assert.NotContains(t, strings.Join(got.header.Values("X-Api-Key"), ","), f.admin.token)
	assert.Equal(t, "2023-06-01", got.header.Get("Anthropic-Version"))
	assert.Equal(t, "context-management-2025-06-27,some-future-beta", got.header.Get("Anthropic-Beta"))

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationMessages, rec.Operation)
	assert.Equal(t, "claude-opus-5-5", rec.Alias)
	assert.Equal(t, "sess-1", rec.SessionID)
	assert.Equal(t, "agent-7", rec.AgentID)
	assert.EqualValues(t, 1000, rec.Usage.InputTokens)
	assert.EqualValues(t, 500, rec.Usage.OutputTokens)
	assert.EqualValues(t, 10000, rec.Usage.CacheReadTokens)
	assert.EqualValues(t, 2000, rec.Usage.CacheWriteTokens)
	// 1000*4 + 500*20 + 10000*0.20 + 2000*8 (1h write, 2x input) = 32000
	// millionths of a dollar.
	assert.EqualValues(t, 32000, rec.Usage.CostMicros)
	f.noLeak(t)
}

func TestMessagesRewritesOnlyTheModel(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	in := strings.Replace(messagesBody, `"model":"claude-opus-5-5"`, `"model" : "smart"`, 1)
	resp, body := f.post(t, f.admin, "/v1/messages", in, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	want := strings.Replace(in, `"smart"`, `"claude-sonnet-5-5"`, 1)
	assert.Equal(t, want, string(ant.call(0).body))
	assert.Equal(t, "2023-06-01", ant.call(0).header.Get("Anthropic-Version"), "a default version when the caller sends none")
}

func TestMessagesStreamsEventByEvent(t *testing.T) {
	f, ant, _ := passFixture(t)
	release := make(chan struct{})
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":1,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0},\"speed\":\"fast\"}}\n\n")
		_, _ = io.WriteString(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		fl.Flush()
		<-release
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\""+upstreamEcho+" message_\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50,\"speed\":\"fast\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/v1/messages", strings.NewReader(strings.Replace(messagesBody, `"stream":false`, `"stream":true`, 1)))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.admin.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	// The first events arrive before the upstream has finished.
	br := bufio.NewReader(resp.Body)
	var first []string
	for len(first) < 6 {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		first = append(first, line)
	}
	assert.Contains(t, strings.Join(first, ""), "message_start")
	assert.Contains(t, strings.Join(first, ""), "ping", "pings pass through")
	close(release)
	rest, _ := io.ReadAll(br)
	assert.Contains(t, string(rest), "message_stop")

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Empty(t, rec.Error)
	assert.EqualValues(t, 100, rec.Usage.InputTokens)
	assert.EqualValues(t, 50, rec.Usage.OutputTokens)
	// 100*4 + 50*20 = 1400 millionths of a dollar, twice for fast mode.
	assert.EqualValues(t, 2800, rec.Usage.CostMicros)
	f.noLeak(t)
}

func TestMessagesStreamWithoutStopIsIncomplete(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
	})
	resp, _ := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	f.waitUsage(t, 1)
	assert.Equal(t, OutcomeStreamIncomplete, f.usage.last(t).Error)
}

func TestMessagesUpstreamErrorsReachTheCaller(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Should-Retry", "true")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"context_management: Extra inputs are not permitted `+upstreamEcho+`"}}`)
	})
	resp, body := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, body, "Extra inputs are not permitted", "the wording a client recovers by")
	assert.Equal(t, "7", resp.Header.Get("Retry-After"))
	assert.Equal(t, "true", resp.Header.Get("X-Should-Retry"))
	assert.Equal(t, 1, ant.count(), "a 400 is not tried on the fallback")
	f.waitUsage(t, 1)
	assert.Equal(t, "status_400", f.usage.last(t).Error)
	f.noLeak(t) // logs and records only
}

func TestMessagesUpstreamAuthIsABadGateway(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	})
	resp, body := f.post(t, f.admin, "/v1/messages", strings.Replace(messagesBody, "claude-opus-5-5", "smart", 1), nil)
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	var e AnthropicErrorBody
	require.NoError(t, json.Unmarshal([]byte(body), &e), body)
	assert.Equal(t, "error", e.Type)
	assert.Equal(t, "api_error", e.Error.Type)
	assert.NotContains(t, body, "invalid x-api-key")
}

func TestMessagesFallBackOnOverload(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			w.WriteHeader(529)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_2","usage":{"input_tokens":10,"output_tokens":10}}`)
	})
	resp, body := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, 2, ant.count())
	assert.Equal(t, "/b/v1/messages", ant.call(1).path)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, "opus-b", rec.Alias, "the alias that served the call")
	assert.Empty(t, rec.Error)
	assert.Contains(t, f.logs.all(), `"fallbackAfter":"status_529"`)

	// Both fail: the last answer reaches the caller.
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(529)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	})
	resp, body = f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	assert.Equal(t, 529, resp.StatusCode)
	assert.Contains(t, body, "overloaded_error")
}

func TestCountTokensLeavesNoRecord(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1234}`)
	})
	resp, body := f.post(t, f.admin, "/v1/messages/count_tokens?beta=true", messagesBody, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.JSONEq(t, `{"input_tokens":1234}`, body)
	assert.Equal(t, "/v1/messages/count_tokens", ant.call(0).path)
	assert.Contains(t, f.logs.all(), `"operation":"count_tokens"`)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 0, f.usage.count())
}

func TestMessagesErrorsInAnthropicShape(t *testing.T) {
	f, _, _ := passFixture(t)
	for _, tc := range []struct {
		id     identity
		body   string
		status int
		typ    string
	}{
		{f.admin, strings.Replace(messagesBody, "claude-opus-5-5", "no-such-model", 1), http.StatusNotFound, "not_found_error"},
		{f.admin, strings.Replace(messagesBody, "claude-opus-5-5", "embed", 1), http.StatusBadRequest, "invalid_request_error"},
		{f.nobody, messagesBody, http.StatusForbidden, "permission_error"},
		{f.user, messagesBody, http.StatusNotFound, "not_found_error"},
		{f.admin, `not json`, http.StatusBadRequest, "invalid_request_error"},
	} {
		resp, body := f.post(t, tc.id, "/v1/messages", tc.body, nil)
		assert.Equal(t, tc.status, resp.StatusCode, body)
		var e AnthropicErrorBody
		require.NoError(t, json.Unmarshal([]byte(body), &e), body)
		assert.Equal(t, "error", e.Type)
		assert.Equal(t, tc.typ, e.Error.Type)
	}
}

func TestMessagesCanceledByTheCaller(t *testing.T) {
	f, ant, _ := passFixture(t)
	upstreamGone := make(chan struct{})
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(upstreamGone)
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.http.URL+"/v1/messages", strings.NewReader(messagesBody))
	req.Header.Set("x-api-key", f.admin.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = bufio.NewReader(resp.Body).ReadString('\n')
	cancel()
	resp.Body.Close()
	select {
	case <-upstreamGone:
	case <-time.After(2 * time.Second):
		t.Fatal("the upstream call was not canceled with the caller")
	}
	f.waitUsage(t, 1)
	assert.Equal(t, OutcomeCanceled, f.usage.last(t).Error)
}

func TestChatCompletionsStreamWithPolicyAndUsage(t *testing.T) {
	f, _, or := passFixture(t)
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\""+upstreamEcho+"\"}}],\"usage\":null}\n\n")
		_, _ = io.WriteString(w, ": OPENROUTER PROCESSING\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":30,\"prompt_tokens_details\":{\"cached_tokens\":20},\"cost\":0.000321}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"fast-cheap"}}))
	body := `{"model":"fast-cheap","stream":true,"stream_options":{"include_usage":false},"messages":[{"role":"user","content":"` + secretQuery + `"}]}`
	resp, out := f.post(t, f.user, "/v1/chat/completions", body, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Contains(t, out, "[DONE]")

	var sent map[string]any
	require.NoError(t, json.Unmarshal(firstCall(or).body, &sent))
	assert.Equal(t, "qwen/qwen3-32b", sent["model"])
	assert.Equal(t, true, sent["stream_options"].(map[string]any)["include_usage"])
	prov := sent["provider"].(map[string]any)
	assert.Equal(t, "deny", prov["data_collection"])
	assert.Equal(t, true, prov["zdr"])
	assert.Equal(t, "Bearer "+upstreamKey, or.call(0).header.Get("Authorization"))
	assert.Equal(t, "/api/v1/chat/completions", or.call(0).path)

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationChat, rec.Operation)
	assert.EqualValues(t, 100, rec.Usage.InputTokens)
	assert.EqualValues(t, 20, rec.Usage.CacheReadTokens)
	assert.EqualValues(t, 30, rec.Usage.OutputTokens)
	assert.EqualValues(t, 321, rec.Usage.CostMicros)
	assert.Empty(t, rec.Error)
	f.noLeak(t)

	// The data policy is the alias's.
	resp, out = f.post(t, f.user, "/v1/chat/completions", `{"model":"fast-cheap","provider":{"data_collection":"allow"},"messages":[]}`, nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, out)
	assert.Contains(t, out, `"error":{"message"`, "the OpenAI error shape")
}

// firstCall returns the first call a stub received.
func firstCall(p *passStub) seen { return p.call(0) }

func TestModelsAcceptsLimitForDiscovery(t *testing.T) {
	f, _, _ := passFixture(t)
	r := f.do(t, f.admin, http.MethodGet, "/v1/models?limit=1000", nil, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Contains(t, r.body, `"id":"claude-opus-5-5"`)
}

func TestRatesAndUSD(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, "4": 4_000_000, "0.20": 200_000, "0.000001": 1, "12.5": 12_500_000} {
		got, err := ParseUSD(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"-1", "1e3", "0.0000001", "abc", "1.", ".5"} {
		_, err := ParseUSD(bad)
		assert.Error(t, err, bad)
	}
	assert.Equal(t, "4", FormatUSD(4_000_000))
	assert.Equal(t, "0.000125", FormatUSD(125))
	assert.Equal(t, "0.1", FormatUSD(100_000))

	haiku := Prices{Input: "0.10", Output: "0.50", CacheRead: "0.01", LongPromptTokens: 100_000, LongPromptFactor: "5"}.Rates()
	// Within the tier: 100000*0.10 + 1000*0.50 = 10500 per million = 0.0105 dollars.
	assert.EqualValues(t, 10_500, haiku.Cost(TokenCounts{Input: 100_000, Output: 1000}))
	// Over it, counting cache reads toward the prompt: five times everything.
	assert.EqualValues(t, 5*(90_000*0.10+20_000*0.01+1000*0.50), haiku.Cost(TokenCounts{Input: 90_000, CacheRead: 20_000, Output: 1000}))
	// Cache writes default to 1.25 and 2 times input.
	assert.EqualValues(t, 1_000_000*0.125+1_000_000*0.20, haiku.Cost(TokenCounts{CacheWrite5m: 1_000_000, CacheWrite1h: 1_000_000})/5)
	assert.EqualValues(t, 0, Prices{}.Rates().Cost(TokenCounts{Input: 1000}), "no prices: unknown, recorded as 0")
}

func TestValidateG2Keys(t *testing.T) {
	cfg := baseConfig("https://example.com")
	cfg.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: "https://api.anthropic.com/v1", ProviderPolicy: new(true)}
	cfg.Aliases["m"] = Alias{Type: TypeMessages, Upstream: "openrouter", Model: "claude-x", Prices: Prices{Input: "1"}, ZDR: true}
	cfg.Aliases["c"] = Alias{Type: TypeChat, Upstream: "anthropic", Model: "x", Fallback: "c"}
	cfg.Aliases["e2"] = Alias{Type: TypeEmbedding, Upstream: "openrouter", Model: "other", Fallback: "embed"}
	cfg.Aliases["p"] = Alias{Type: TypeChat, Upstream: "openrouter", Model: "x", Prices: Prices{Input: "1", Output: "2", LongPromptTokens: 10, FastFactor: "x"}, Fallback: "rerank"}
	cfg.Budget = Budget{DailyUSD: "-3"}
	err := cfg.Validate()
	require.Error(t, err)
	for _, want := range []string{
		"gateway_server.upstreams.anthropic.provider_policy",
		"gateway_server.aliases.m.upstream must be an anthropic, bedrock or vertex upstream",
		"gateway_server.aliases.m: data_collection, zdr and providers",
		"gateway_server.aliases.m.prices needs input and output",
		"gateway_server.aliases.m.prices.cache_read is required",
		"gateway_server.aliases.c.upstream must be an openai_compatible, bedrock or vertex upstream",
		"gateway_server.aliases.c.fallback must name another alias",
		"gateway_server.aliases.e2.fallback of an embedding alias must serve the same model",
		"gateway_server.aliases.p.prices.fast_factor",
		"gateway_server.aliases.p.prices.long_prompt_tokens and",
		"gateway_server.aliases.p.fallback must name an alias of the same type",
		"gateway_server.budget.daily_usd",
	} {
		assert.Contains(t, err.Error(), want)
	}
	assert.NotContains(t, err.Error(), "-3")
}

// A spent budget is a 429 Claude Code does not retry, in Anthropic's shape,
// and no call reaches the upstream.
func TestMessagesRefusedOverBudget(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1000000,"output_tokens":0}}`)
	})
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"claude-opus-5-5"}, Budget: &Budget{DailyUSD: "1"}}))
	resp, body := f.post(t, f.user, "/v1/messages", messagesBody, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body) // $4 charged: over the $1 day
	f.waitUsage(t, 1)

	resp, body = f.post(t, f.user, "/v1/messages", messagesBody, nil)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, body)
	assert.Equal(t, "false", resp.Header.Get("X-Should-Retry"))
	assert.NotEmpty(t, resp.Header.Get("Retry-After"))
	var e AnthropicErrorBody
	require.NoError(t, json.Unmarshal([]byte(body), &e), body)
	assert.Equal(t, "rate_limit_error", e.Error.Type)
	assert.Equal(t, 1, ant.count(), "the refused call never reaches the upstream")

	// count_tokens costs nothing and is not held to the budget.
	resp, _ = f.post(t, f.user, "/v1/messages/count_tokens", messagesBody, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}
