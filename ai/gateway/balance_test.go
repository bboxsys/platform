package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func upstreamsOf(t *testing.T, f *fixture) map[string]UpstreamStatus {
	t.Helper()
	r := f.do(t, f.admin, http.MethodGet, "/api/v1/gateway/upstreams", nil, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var list []UpstreamStatus
	r.decode(t, &list)
	out := map[string]UpstreamStatus{}
	for _, u := range list {
		out[u.Name] = u
	}
	return out
}

// OpenRouter's balance is read from GET /key with the upstream's key, and
// kept for a while; an estimate is the monthly limit less the recorded
// cost of the month.
func TestUpstreamBalances(t *testing.T) {
	or := newPassStub(t)
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Path != "/api/v1/key" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.25}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"label":"k","limit":50,"limit_remaining":42.5,"limit_reset":"monthly","usage":120,"usage_monthly":7.5}}`)
	})
	ant := newPassStub(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg","usage":{"input_tokens":1000000,"output_tokens":0}}`)
	})
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["orx"] = Upstream{Kind: KindOpenAICompatible, BaseURL: or.URL + "/api/v1", Credential: "openrouter", BalanceAPI: BalanceOpenRouter}
		o.Config.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: ant.URL + "/v1", Credential: "anthropic", MonthlyLimitUSD: "10"}
		o.Config.Aliases["claude"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude", Prices: Prices{Input: "4", Output: "20", CacheRead: "0.2"}}
	})
	f.vault.set("anthropic", "sk-ant-x")

	ups := upstreamsOf(t, f)
	b := ups["orx"].Balance
	require.NotNil(t, b)
	assert.Equal(t, BalanceOpenRouter, b.Source)
	assert.Equal(t, 50.0, *b.LimitUSD)
	assert.Equal(t, 42.5, *b.RemainingUSD)
	assert.Equal(t, 7.5, b.UsedUSD)
	assert.Equal(t, "monthly", b.Period)
	assert.Equal(t, "Bearer "+upstreamKey, or.call(0).header.Get("Authorization"))
	upstreamsOf(t, f)
	assert.Equal(t, 1, or.count(), "the balance is kept for a while")
	assert.Nil(t, ups["local"].Balance, "no way to know: no balance")

	// $4 for a million input tokens of the month, against a $10 limit.
	resp, body := f.post(t, f.admin, "/v1/messages", `{"model":"claude","max_tokens":1,"messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 1)
	require.Eventually(t, func() bool {
		e := upstreamsOf(t, f)["anthropic"].Balance
		return e != nil && e.RemainingUSD != nil && *e.RemainingUSD == 6
	}, 2*time.Second, 20*time.Millisecond)
	e := upstreamsOf(t, f)["anthropic"].Balance
	assert.Equal(t, BalanceEstimate, e.Source)
	assert.Equal(t, 10.0, *e.LimitUSD)
	assert.Equal(t, 4.0, e.UsedUSD)
	raw, _ := json.Marshal(e)
	assert.NotContains(t, string(raw), "sk-ant")
	f.noLeak(t)
}
