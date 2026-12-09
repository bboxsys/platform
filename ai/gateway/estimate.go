package gateway

import (
	"math"
	"sync"
)

// estimateBytesPerToken is the ratio an estimate counts tokens by: about
// four bytes of text a token.
const estimateBytesPerToken = 4

// total is every token of the counts.
func (t TokenCounts) total() int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h
}

// ceilDiv is n / d rounded up, for n >= 0.
func ceilDiv(n, d int64) int64 { return (n + d - 1) / d }

// estimate is what a chat or messages call that ended without its usage
// (canceled, broken, incomplete, malformed, or a drain that ran out) is
// charged: output tokens are the most the upstream reported or the
// content relayed at estimateBytesPerToken, input tokens the upstream's
// when it reported them, else the request body's at the same ratio. The
// alias's prices price it; an alias without prices is priced at the last
// rate its upstream reported for it (rates), and at 0 with none since the
// start.
func (s *Server) estimate(c *call, a Alias, t TokenCounts, contentBytes int64) (TokenCounts, int64) {
	t.Output = max(t.Output, ceilDiv(contentBytes, estimateBytesPerToken))
	if t.Input+t.CacheRead+t.CacheWrite5m+t.CacheWrite1h == 0 {
		t.Input = ceilDiv(c.bodyBytes, estimateBytesPerToken)
	}
	if rates := a.Prices.Rates(); rates.Known {
		return t, rates.Cost(t)
	}
	return t, s.rates.price(c.served, t.total())
}

// aliasRates holds, per alias, the last cost per token an upstream
// reported for a whole call, in millionths of a US dollar per token. It
// lives in memory only.
type aliasRates struct {
	mu sync.Mutex
	m  map[string]float64
}

// note records a call's reported cost and tokens.
func (r *aliasRates) note(alias string, costMicros, tokens int64) {
	if alias == "" || tokens <= 0 || costMicros < 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]float64{}
	}
	r.m[alias] = float64(costMicros) / float64(tokens)
}

// price is tokens at the alias's last rate, 0 without one.
func (r *aliasRates) price(alias string, tokens int64) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	rate, ok := r.m[alias]
	if !ok {
		return 0
	}
	return int64(math.Round(rate * float64(tokens)))
}
