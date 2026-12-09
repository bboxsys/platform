package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

// Balance sources.
const (
	// BalanceOpenRouter is read from OpenRouter's GET /key with the
	// upstream's own key: the key's credit limit and what is left of it.
	BalanceOpenRouter = "openrouter"
	// BalanceEstimate is the upstream's monthly_limit_usd less the cost
	// the gateway recorded for it this UTC month (its month counter). Only
	// calls through this gateway count, so it is an estimate.
	BalanceEstimate = "estimate"
)

// balanceTTL is how long a balance read from a provider is kept.
const balanceTTL = 5 * time.Minute

// Balance is what is left of an upstream's budget, in US dollars.
type Balance struct {
	// Source is BalanceOpenRouter or BalanceEstimate.
	Source string `json:"source"`
	// LimitUSD is the budget; nil when the provider sets none.
	LimitUSD *float64 `json:"limit_usd,omitempty"`
	// RemainingUSD is what is left of it; nil without a limit.
	RemainingUSD *float64 `json:"remaining_usd,omitempty"`
	// UsedUSD is what was spent in Period.
	UsedUSD float64 `json:"used_usd"`
	// Period is what UsedUSD and the limit cover: "month" for an
	// estimate; for OpenRouter the key's limit_reset ("daily", "weekly",
	// "monthly") or "total" for a limit that never resets.
	Period    string    `json:"period"`
	CheckedAt time.Time `json:"checked_at"`
	// Error is the kind of failure of the last check; the other fields
	// are then the last good ones, if any.
	Error string `json:"error,omitempty"`
}

// balanceCache keeps one upstream's last balance.
type balanceCache struct {
	mu   sync.Mutex
	last *Balance
}

// isOpenRouter reports whether an upstream's balance comes from
// OpenRouter's API: balance_api says so, or names nothing and the base URL
// is OpenRouter's.
func isOpenRouter(u *upstream) bool {
	if u.nats {
		return false
	}
	switch u.cfg.BalanceAPI {
	case BalanceOpenRouter:
		return true
	case "none":
		return false
	}
	p, err := url.Parse(u.base)
	return err == nil && (p.Hostname() == "openrouter.ai" || strings.HasSuffix(p.Hostname(), ".openrouter.ai"))
}

// balance answers an upstream's balance, or nil when there is no way to
// know one: OpenRouter's from its API (cached for balanceTTL), anything
// else with monthly_limit_usd as an estimate from its month counter.
func (s *Server) balance(ctx context.Context, up *upstream) *Balance {
	switch {
	case up.nats:
		// Nothing about its balance can be read over NATS.
		return nil
	case isOpenRouter(up) && up.cfg.Credential != "":
		return s.openRouterBalance(ctx, up)
	case up.cfg.MonthlyLimitUSD != "" && up.cfg.BalanceAPI != "none":
		return s.estimateBalance(up)
	}
	return nil
}

func (s *Server) openRouterBalance(ctx context.Context, up *upstream) *Balance {
	up.balance.mu.Lock()
	defer up.balance.mu.Unlock()
	if b := up.balance.last; b != nil && b.Error == "" && time.Since(b.CheckedAt) < balanceTTL {
		c := *b
		return &c
	}
	fail := func(kind string) *Balance {
		b := &Balance{Source: BalanceOpenRouter, CheckedAt: time.Now().UTC(), Error: kind}
		if last := up.balance.last; last != nil {
			c := *last
			c.Error, c.CheckedAt = kind, b.CheckedAt
			b = &c
		}
		up.balance.last = b
		c := *b
		return &c
	}
	key, reason := s.resolveKey(ctx, up)
	if reason != "" {
		return fail(reason)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, up.base+"/key", nil)
	if err != nil {
		return fail(OutcomeUnreachable)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := up.http.Do(req)
	if err != nil {
		if cctx.Err() != nil {
			return fail(OutcomeTimeout)
		}
		return fail(OutcomeUnreachable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fail(OutcomeUpstreamAuth)
		}
		return fail(fmt.Sprintf("%s%d", outcomeStatusPrefix, resp.StatusCode))
	}
	var ans struct {
		Data struct {
			Limit          *float64 `json:"limit"`
			LimitRemaining *float64 `json:"limit_remaining"`
			LimitReset     *string  `json:"limit_reset"`
			Usage          float64  `json:"usage"`
			UsageDaily     float64  `json:"usage_daily"`
			UsageWeekly    float64  `json:"usage_weekly"`
			UsageMonthly   float64  `json:"usage_monthly"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return fail(OutcomeMalformed)
	}
	d := ans.Data
	b := &Balance{Source: BalanceOpenRouter, LimitUSD: finite(d.Limit), RemainingUSD: finite(d.LimitRemaining), CheckedAt: time.Now().UTC(), Period: "total", UsedUSD: d.Usage}
	if d.LimitReset != nil {
		switch *d.LimitReset {
		case "daily":
			b.Period, b.UsedUSD = "daily", d.UsageDaily
		case "weekly":
			b.Period, b.UsedUSD = "weekly", d.UsageWeekly
		case "monthly":
			b.Period, b.UsedUSD = "monthly", d.UsageMonthly
		}
	}
	up.balance.last = b
	c := *b
	return &c
}

func finite(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

// estimateBalance is monthly_limit_usd less the cost recorded for the
// upstream in the current UTC month: its month counter, read alone.
func (s *Server) estimateBalance(up *upstream) *Balance {
	limit, _ := ParseUSD(up.cfg.MonthlyLimitUSD)
	now := time.Now().UTC()
	b := &Balance{Source: BalanceEstimate, Period: "month", CheckedAt: now}
	var used int64
	err := s.st.View(func(tx *store.Tx) error {
		var err error
		used, err = readCounter(tx, upstreamMonthKey(up.name, now))
		return err
	})
	if err != nil {
		b.Error = "usage_read"
		return b
	}
	l := float64(limit) / 1e6
	u := float64(used) / 1e6
	r := l - u
	b.LimitUSD, b.UsedUSD, b.RemainingUSD = &l, u, &r
	return b
}

// Upstream spend counters: millionths of a US dollar per upstream and UTC
// month (gateway_upstream_spend:{upstream}:m:{YYYY-MM}), a decimal
// integer, written with the caller's counters (budgetChargeAt) and read by
// estimateBalance. They are kept keepMonths months.
const (
	upstreamSpendPrefix = "gateway_upstream_spend:"
	// upstreamSpendSeeded marks a store whose counters were seeded from the
	// usage records (seedUpstreamSpend); its value is the time.
	upstreamSpendSeeded = "gateway_upstream_spend_seeded"
)

func upstreamMonthKey(upstream string, t time.Time) string {
	return upstreamSpendPrefix + upstream + ":m:" + t.Format(monthLayout)
}

// addUpstreamSpend adds a cost to the upstream's counter of the month of
// now. The first charge of a month prunes the upstream's counters older
// than keepMonths.
func addUpstreamSpend(tx *store.Tx, upstream string, costMicros int64, now time.Time) error {
	key := upstreamMonthKey(upstream, now)
	raw, err := tx.Get(key)
	newMonth := errors.Is(err, badger.ErrKeyNotFound)
	if err != nil && !newMonth {
		return err
	}
	var m int64
	if !newMonth {
		if m, err = strconv.ParseInt(string(raw), 10, 64); err != nil {
			return err
		}
	}
	if err := tx.Put(key, []byte(strconv.FormatInt(m+costMicros, 10))); err != nil {
		return err
	}
	if !newMonth {
		return nil
	}
	prefix := upstreamSpendPrefix + upstream + ":m:"
	y, mo, _ := now.Date()
	var old []string
	err = tx.Scan(store.ScanOptions{Prefix: prefix, End: prefix + time.Date(y, mo-keepMonths, 1, 0, 0, 0, 0, time.UTC).Format(monthLayout), KeysOnly: true}, func(key string, _ []byte) error {
		old = append(old, key)
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range old {
		if err := tx.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// seedUpstreamSpend writes, once per store, each upstream's counter of the
// current UTC month from the usage records of that month: the counters
// start with the version that writes them, and the month's earlier calls
// are in the records alone. The scan seeks to the month's first record id
// (ULIDs sort by time). The marker is written last, so a seed that fails
// is tried again at the next start.
func (s *Server) seedUpstreamSpend(now time.Time) error {
	now = now.UTC()
	var seeded bool
	if err := s.st.View(func(tx *store.Tx) error {
		_, err := tx.Get(upstreamSpendSeeded)
		switch {
		case err == nil:
			seeded = true
		case !errors.Is(err, badger.ErrKeyNotFound):
			return err
		}
		return nil
	}); err != nil || seeded {
		return err
	}
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var first ulid.ULID
	if err := first.SetTime(ulid.Timestamp(start)); err != nil {
		return err
	}
	sums := map[string]int64{}
	records := 0
	err := s.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: usage.RecordPrefix, Start: usage.RecordPrefix + first.String()}, func(_ string, v []byte) error {
			// The three fields of a usage.Record the counter needs.
			var rec struct {
				Provider string    `json:"provider"`
				Started  time.Time `json:"started"`
				Usage    struct {
					CostMicros int64 `json:"cost_micros"`
				} `json:"usage"`
			}
			if json.Unmarshal(v, &rec) != nil {
				return nil
			}
			records++
			if rec.Usage.CostMicros > 0 && !rec.Started.Before(start) && namePattern.MatchString(rec.Provider) {
				sums[rec.Provider] += rec.Usage.CostMicros
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	spendMu.Lock()
	defer spendMu.Unlock()
	err = s.st.Update(func(tx *store.Tx) error {
		for name, micros := range sums {
			if err := tx.Put(upstreamMonthKey(name, now), []byte(strconv.FormatInt(micros, 10))); err != nil {
				return err
			}
		}
		return tx.Put(upstreamSpendSeeded, []byte(now.Format(time.RFC3339)))
	})
	if err != nil {
		return err
	}
	s.Logger.InfoE().Int("records", records).Int("upstreams", len(sums)).Msg("gateway: upstream month counters seeded from the usage records")
	return nil
}
