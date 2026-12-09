package gateway

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/oklog/ulid/v2"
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

// putOldRecord writes a usage record as the recorder of v0.38.0 did: under
// its ULID, taken when it was recorded.
func putOldRecord(t *testing.T, st *store.Store, at, started time.Time, provider string, costMicros int64) {
	t.Helper()
	id := ulid.MustNew(ulid.Timestamp(at), rand.Reader).String()
	rec := usage.Record{ID: id, Instance: UsageInstance, Service: ServiceName, At: at,
		RunRecord: ai.RunRecord{Provider: provider, Started: started, Usage: ai.Usage{CostMicros: costMicros}}}
	require.NoError(t, st.PutOne(usage.RecordPrefix+id, rec))
}

func TestUpstreamBalanceCounter(t *testing.T) {
	ant := newPassStub(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg","usage":{"input_tokens":1000000,"output_tokens":0}}`)
	})
	path := filepath.Join(t.TempDir(), "gateway.db")
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	// The records an older gateway left: this month's count, last month's
	// do not, nor does a call started last month and recorded in this one.
	st, err := store.NewStore(&store.Options{Location: path})
	require.NoError(t, err)
	putOldRecord(t, st, month.Add(time.Millisecond), month.Add(time.Millisecond), "anthropic", 1_500_000)
	putOldRecord(t, st, month.Add(2*time.Millisecond), month.Add(2*time.Millisecond), "anthropic", 500_000)
	putOldRecord(t, st, month.Add(3*time.Millisecond), month.Add(3*time.Millisecond), "other", 250_000)
	putOldRecord(t, st, month.Add(-time.Hour), month.Add(-time.Hour), "anthropic", 7_000_000)
	putOldRecord(t, st, month.Add(4*time.Millisecond), month.Add(-time.Second), "anthropic", 9_000_000)
	require.NoError(t, st.Close())

	open := func() *fixture {
		f := newFixture(t, func(o *Options) {
			o.StorePath = path
			o.Config.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: ant.URL + "/v1", Credential: "anthropic", MonthlyLimitUSD: "10"}
			o.Config.Aliases["claude"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude", Prices: Prices{Input: "4", Output: "20", CacheRead: "0.2"}}
		})
		f.vault.set("anthropic", "sk-ant-x")
		return f
	}
	f := open()
	counter := func(name string) int64 {
		// The recorder's writer commits the counters.
		f.gw.rec.Flush()
		var n int64
		require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
			var err error
			n, err = readCounter(tx, upstreamMonthKey(name, time.Now()))
			return err
		}))
		return n
	}
	assert.EqualValues(t, 2_000_000, counter("anthropic"), "seeded from this month's records")
	assert.EqualValues(t, 250_000, counter("other"))
	e := upstreamsOf(t, f)["anthropic"].Balance
	require.NotNil(t, e)
	assert.Equal(t, 2.0, e.UsedUSD)
	assert.Equal(t, 8.0, *e.RemainingUSD)

	// A call adds its cost in the same write as the caller's.
	resp, body := f.post(t, f.admin, "/v1/messages", `{"model":"claude","max_tokens":1,"messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 1)
	require.Eventually(t, func() bool { return counter("anthropic") == 6_000_000 }, 2*time.Second, 10*time.Millisecond)
	e = upstreamsOf(t, f)["anthropic"].Balance
	require.NotNil(t, e.RemainingUSD)
	assert.Equal(t, 4.0, *e.RemainingUSD)

	// Without an identity, the upstream's counter alone is written.
	f.gw.budgetChargeAt(Caller{}, "anthropic", 1, time.Now())
	assert.EqualValues(t, 6_000_001, counter("anthropic"))

	// The seed runs once: a record written behind its back is not read at
	// the next start.
	f.http.Close()
	f.gw.Close()
	st, err = store.NewStore(&store.Options{Location: path})
	require.NoError(t, err)
	putOldRecord(t, st, time.Now().UTC(), time.Now().UTC(), "anthropic", 3_000_000)
	require.NoError(t, st.Close())
	f = open()
	assert.EqualValues(t, 6_000_001, counter("anthropic"))
}

func TestUpstreamCountersArePruned(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	f.gw.budgetChargeAt(Caller{}, "openrouter", 1, time.Date(2025, 10, 15, 0, 0, 0, 0, time.UTC)) // 14 months back
	f.gw.budgetChargeAt(Caller{}, "openrouter", 1, time.Date(2025, 11, 15, 0, 0, 0, 0, time.UTC)) // 13 months back
	f.gw.budgetChargeAt(Caller{}, "openrouter", 1, now)
	f.gw.rec.Flush()
	var keys []string
	require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: upstreamSpendPrefix, KeysOnly: true}, func(k string, _ []byte) error {
			keys = append(keys, k)
			return nil
		})
	}))
	assert.Equal(t, []string{upstreamSpendPrefix + "openrouter:m:2025-11", upstreamSpendPrefix + "openrouter:m:2026-12"}, keys)
}
