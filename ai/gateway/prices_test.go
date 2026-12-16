package gateway

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebSearchAndUSFactorRates(t *testing.T) {
	p := Prices{Input: "0.10", Output: "0.50", CacheRead: "0.01", WebSearch: "0.01", USFactor: "1.1"}
	require.Empty(t, p.validate("k", true))
	r := p.Rates()
	tokens := TokenCounts{Input: 1000, Output: 1000}
	// 1000 x $0.10 + 1000 x $0.50 per million is $0.0006.
	assert.EqualValues(t, 600, r.Cost(tokens))
	tokens.USGeo = true
	assert.EqualValues(t, 660, r.Cost(tokens), "times 1.1 for US-only inference")
	tokens.WebSearches = 3
	assert.EqualValues(t, 30_660, r.Cost(tokens), "plus 3 x $0.01")

	// The factors multiply one another; the searches and the price per call
	// are added after them.
	all := Prices{Input: "1", Output: "1", FastFactor: "2", USFactor: "1.5", WebSearch: "0.01", Request: "0.001"}.Rates()
	assert.EqualValues(t, 1_000_000*2*1.5+2*10_000+1_000, all.Cost(TokenCounts{Input: 1_000_000, Fast: true, USGeo: true, WebSearches: 2}))
	// Thinking is part of output, priced once.
	assert.EqualValues(t, 1_000_000, Prices{Input: "1", Output: "1"}.Rates().Cost(TokenCounts{Output: 1_000_000, Thinking: 400_000}))

	// A price per search may be set alone, like request.
	alone := Prices{WebSearch: "0.01"}
	assert.Empty(t, alone.validate("k", true))
	assert.EqualValues(t, 20_000, alone.Rates().Cost(TokenCounts{Input: 5000, WebSearches: 2}))
	// us_factor needs input and output, and both keys take amounts.
	errs := Prices{USFactor: "1.1"}.validate("k", false)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "k.us_factor needs k.input and k.output")
	errs = Prices{Input: "1", Output: "1", USFactor: "-1", WebSearch: "x"}.validate("k", false)
	assert.Len(t, errs, 2)
}

// A web search and US-only inference are priced on the messages route,
// whole and streamed, and the budget is charged what the record says.
func TestSearchAndGeographyArePriced(t *testing.T) {
	f, ant, _ := passFixture(t)
	f.gw.catalog().cfg.Aliases["claude-haiku-5-5"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-haiku-5-5",
		Prices: Prices{Input: "0.10", Output: "0.50", CacheRead: "0.01", WebSearch: "0.01", USFactor: "1.1"}}
	body := `{"model":"claude-haiku-5-5","max_tokens":64,"inference_geo":"us","tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"q"}]}`

	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1000,"output_tokens":1000,"server_tool_use":{"web_search_requests":3}}}`)
	})
	resp, out := f.post(t, f.admin, "/v1/messages", body, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Equal(t, body, string(ant.call(0).body), "the body goes upstream byte for byte")
	f.waitUsage(t, 1)
	assert.EqualValues(t, 30_660, f.usage.last(t).Usage.CostMicros, "$0.03066")
	_, month, err := f.gw.spendOf(f.admin.identity, time.Now().UTC())
	require.NoError(t, err)
	assert.EqualValues(t, 30_660, month)
	f.waitLog(t, `"webSearches":3`)

	// Streamed: the searches come with message_delta.
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":1000,\"server_tool_use\":{\"web_search_requests\":3}}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	resp, out = f.post(t, f.admin, "/v1/messages", `{"model":"claude-haiku-5-5","stream":true,"inference_geo":"us","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	f.waitUsage(t, 2)
	assert.EqualValues(t, 30_660, f.usage.last(t).Usage.CostMicros)

	// Without inference_geo "us" the factor does not apply.
	resp, out = f.post(t, f.admin, "/v1/messages", `{"model":"claude-haiku-5-5","stream":true,"inference_geo":"global","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	f.waitUsage(t, 3)
	assert.EqualValues(t, 30_600, f.usage.last(t).Usage.CostMicros)
}

// The thinking tokens of an answer go into the record, as part of the
// output, on messages and on chat.
func TestThinkingTokensAreRecorded(t *testing.T) {
	f, ant, or := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":2400,"output_tokens_details":{"thinking_tokens":1800}}}`)
	})
	resp, out := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.EqualValues(t, 1800, rec.Usage.ThinkingTokens)
	assert.EqualValues(t, 2400, rec.Usage.OutputTokens)
	// 10 x $4 + 2400 x $20 per million: thinking is not priced twice.
	assert.EqualValues(t, 48_040, rec.Usage.CostMicros)
	f.waitLog(t, `"thinkingTokens":1800`)

	// Streamed, from message_delta.
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":2400,\"output_tokens_details\":{\"thinking_tokens\":1800}}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	resp, out = f.post(t, f.admin, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	f.waitUsage(t, 2)
	assert.EqualValues(t, 1800, f.usage.last(t).Usage.ThinkingTokens)

	// Chat: completion_tokens_details.reasoning_tokens.
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","usage":{"prompt_tokens":10,"completion_tokens":500,"completion_tokens_details":{"reasoning_tokens":300},"cost":0.001}}`)
	})
	resp, out = f.post(t, f.admin, "/v1/chat/completions", `{"model":"fast-cheap","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	f.waitUsage(t, 3)
	rec = f.usage.last(t)
	assert.EqualValues(t, 300, rec.Usage.ThinkingTokens)
	assert.EqualValues(t, 500, rec.Usage.OutputTokens)
}

func TestUnpricedAliases(t *testing.T) {
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: "https://api.example.com/v1", Credential: "anthropic"}
		// "local" sends no provider policy, so it reports no cost.
		o.Config.Aliases["claude"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-x"}
		o.Config.Aliases["claude-priced"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-x", Prices: Prices{Input: "1", Output: "2", CacheRead: "0.1"}}
		o.Config.Aliases["local-chat"] = Alias{Type: TypeChat, Upstream: "local", Model: "qwen"}
		o.Config.Aliases["local-free"] = Alias{Type: TypeChat, Upstream: "local", Model: "qwen", Prices: Prices{Request: "0"}}
		o.Config.Aliases["or-chat"] = Alias{Type: TypeChat, Upstream: "openrouter", Model: "qwen"}
	})
	// embed-local is an embedding alias on "local": unpriced too.
	want := []string{"claude", "embed-local", "local-chat"}
	assert.Equal(t, want, f.gw.cfg.UnpricedAliases())

	var ups []UpstreamStatus
	f.do(t, f.admin, "GET", "/api/v1/gateway/upstreams", nil, true).decode(t, &ups)
	byName := map[string][]string{}
	for _, u := range ups {
		byName[u.Name] = u.UnpricedAliases
	}
	assert.Equal(t, []string{"claude"}, byName["anthropic"])
	assert.Equal(t, []string{"embed-local", "local-chat"}, byName["local"], "an openai_compatible upstream that reports no cost")
	assert.Empty(t, byName["openrouter"], "OpenRouter reports the cost")

	var aliases []AliasInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/aliases", nil, true).decode(t, &aliases)
	for _, a := range aliases {
		assert.Equal(t, a.Name == "claude" || a.Name == "embed-local" || a.Name == "local-chat", a.Unpriced, a.Name)
	}

	// One warning names them all.
	f.gw.warnUnpriced()
	f.waitLog(t, `"aliases":["claude","embed-local","local-chat"]`)
	assert.Contains(t, f.logs.all(), "count nothing against a budget")
}
