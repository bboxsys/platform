package gateway

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/apicontract"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// Spend counters: millionths of a US dollar per identity, per UTC day
// (gateway_spend:{identity}:d:{YYYY-MM-DD}) and per UTC month
// (gateway_spend:{identity}:m:{YYYY-MM}), each a decimal integer.
const (
	spendPrefix = "gateway_spend:"
	dayLayout   = "2006-01-02"
	monthLayout = "2006-01"
	// keepDays and keepMonths are how long counters are kept: older ones
	// are pruned when an identity's first charge of a day writes a new
	// daily counter.
	keepDays   = 40
	keepMonths = 13
)

// Sources of a caller's budget.
const (
	// BudgetFromGrant is a budget set on the identity's stored grant.
	BudgetFromGrant = "grant"
	// BudgetFromStatic is the budget the host gave the identity's static
	// grant (Options.GrantBudgets).
	BudgetFromStatic = "static"
	// BudgetFromDefault is the configuration's default budget.
	BudgetFromDefault = "default"
)

// SpendInfo is one identity as GET /api/v1/gateway/spend shows it.
type SpendInfo struct {
	Identity string `json:"identity"`
	// Day and Month are the current UTC periods, YYYY-MM-DD and YYYY-MM.
	Day   string `json:"day"`
	Month string `json:"month"`
	// DailyMicros and MonthlyMicros are the spend recorded in them, in
	// millionths of a US dollar.
	DailyMicros   int64 `json:"daily_micros"`
	MonthlyMicros int64 `json:"monthly_micros"`
	// Budget is the identity's budget; empty limits are none.
	Budget Budget `json:"budget"`
	// BudgetSource is BudgetFromOverride, BudgetFromGrant,
	// BudgetFromStatic, BudgetFromDefault, or empty when the identity has
	// no budget.
	BudgetSource string `json:"budget_source"`
	// Override is the identity's override, when one applies.
	Override *BudgetOverride `json:"override,omitempty"`
	// Configured and ConfiguredSource are the budget the identity has
	// without its override: what removing the override returns it to.
	Configured       Budget `json:"configured"`
	ConfiguredSource string `json:"configured_source"`
	// ManagedBy names the agent definition a managed grant comes from.
	ManagedBy string `json:"managed_by,omitempty"`
}

func dayKey(identity string, t time.Time) string {
	return spendPrefix + identity + ":d:" + t.Format(dayLayout)
}

func monthKey(identity string, t time.Time) string {
	return spendPrefix + identity + ":m:" + t.Format(monthLayout)
}

// cleanBudget checks a budget from a request and writes its amounts in
// FormatUSD's form. On an error, field names the key at fault.
func cleanBudget(b *Budget) (out *Budget, field string, err error) {
	if b == nil {
		return nil, "", nil
	}
	clean := func(v string) (string, error) {
		micros, err := ParseUSD(v)
		if err != nil || strings.TrimSpace(v) == "" {
			return "", err
		}
		return FormatUSD(micros), nil
	}
	var c Budget
	if c.DailyUSD, err = clean(b.DailyUSD); err != nil {
		return nil, "budget.daily_usd", err
	}
	if c.MonthlyUSD, err = clean(b.MonthlyUSD); err != nil {
		return nil, "budget.monthly_usd", err
	}
	return &c, "", nil
}

// budgetOf is an identity's budget and where it comes from: its override
// (overrides.go) when overrides apply and it has one, else the configured
// budget (configuredBudgetOf).
func (s *Server) budgetOf(identity string) (Budget, string, error) {
	if o, ok := s.overrideOf(identityOverrideKey(identity)); ok {
		return o.Budget, BudgetFromOverride, nil
	}
	return s.configuredBudgetOf(identity)
}

// configuredBudgetOf is an identity's budget without its own override:
// its stored grant's budget when it sets one (a managed agent's
// included), else its static grant's (Options.GrantBudgets), else the
// default (the default override's, else the configuration's).
func (s *Server) configuredBudgetOf(identity string) (Budget, string, error) {
	g, err := s.getGrant(identity)
	switch {
	case err == nil && g.Budget != nil:
		return *g.Budget, BudgetFromGrant, nil
	case err != nil && !errors.Is(err, errGrantNotFound):
		return Budget{}, "", err
	}
	if b, ok := s.staticBudgets[identity]; ok {
		return b, BudgetFromStatic, nil
	}
	def := s.defaultBudget()
	if d, m := def.Limits(); d > 0 || m > 0 {
		return def, BudgetFromDefault, nil
	}
	return Budget{}, "", nil
}

// spendOf reads an identity's spend in the day and the month of now,
// the charges the store has yet to commit included.
func (s *Server) spendOf(identity string, now time.Time) (day, month int64, err error) {
	s.spend.mu.Lock()
	defer s.spend.mu.Unlock()
	if day, _, err = s.counterLocked(dayKey(identity, now)); err != nil {
		return 0, 0, err
	}
	month, _, err = s.counterLocked(monthKey(identity, now))
	return day, month, err
}

func readCounter(tx *store.Tx, key string) (int64, error) {
	raw, err := tx.Get(key)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(raw), 10, 64)
}

// budgetCheck reports whether the caller has spent its budget for the
// day or the month: over is true, period is "daily" or "monthly", and
// retryAfter is the time until that period ends. A spent month wins over
// a spent day: no call goes through before the month ends. A budget that
// cannot be read lets the call through, with a log line.
func (s *Server) budgetCheck(c Caller) (over bool, period string, retryAfter time.Duration) {
	return s.budgetCheckAt(c, time.Now())
}

func (s *Server) budgetCheckAt(c Caller, now time.Time) (over bool, period string, retryAfter time.Duration) {
	now = now.UTC()
	b, _, err := s.budgetOf(c.Identity)
	if err != nil {
		s.Logger.ErrorE().Err(err).Str("identity", c.Identity).Msg("gateway: reading a budget")
		return false, "", 0
	}
	daily, monthly := b.Limits()
	if daily <= 0 && monthly <= 0 {
		return false, "", 0
	}
	day, month, err := s.spendOf(c.Identity, now)
	if err != nil {
		s.Logger.ErrorE().Err(err).Str("identity", c.Identity).Msg("gateway: reading spend")
		return false, "", 0
	}
	if monthly > 0 && month >= monthly {
		y, m, _ := now.Date()
		return true, "monthly", time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Sub(now)
	}
	if daily > 0 && day >= daily {
		y, m, d := now.Date()
		return true, "daily", time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).Sub(now)
	}
	return false, "", 0
}

// spendIdentities are the identities with spend in the month of now, a
// budget on their stored grant, or a budget on their static grant.
func (s *Server) spendIdentities(now time.Time) ([]string, error) {
	seen := map[string]bool{}
	suffix := ":m:" + now.Format(monthLayout)
	// The pending values of the month are taken before the scan, which
	// runs without s.spend.mu so that the calls' budget checks and charges
	// do not wait on it: a value committed after the copy is in the scan,
	// and one still pending at it is in the copy.
	pending := map[string]pendingSpend{}
	s.spend.mu.Lock()
	for key, p := range s.spend.pending {
		if strings.HasPrefix(key, spendPrefix) && strings.HasSuffix(key, suffix) {
			pending[key] = p
		}
	}
	s.spend.mu.Unlock()
	err := s.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: spendPrefix}, func(key string, value []byte) error {
			rest := strings.TrimPrefix(key, spendPrefix)
			identity, ok := strings.CutSuffix(rest, suffix)
			if !ok {
				return nil
			}
			if n, err := strconv.ParseInt(string(value), 10, 64); err == nil && n > 0 {
				seen[identity] = true
			}
			return nil
		})
	})
	for key, p := range pending {
		identity := strings.TrimSuffix(strings.TrimPrefix(key, spendPrefix), suffix)
		if !p.deleted && p.value > 0 {
			seen[identity] = true
		} else {
			delete(seen, identity)
		}
	}
	if err != nil {
		return nil, err
	}
	grants, err := s.storedGrants()
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		if g.Budget != nil {
			seen[g.Identity] = true
		}
	}
	for identity := range s.staticBudgets {
		seen[identity] = true
	}
	for _, identity := range s.overrideIdentities() {
		seen[identity] = true
	}
	return sortedKeys(seen), nil
}

func (s *Server) spendInfo(identity string, now time.Time) (SpendInfo, error) {
	info := SpendInfo{Identity: identity, Day: now.Format(dayLayout), Month: now.Format(monthLayout)}
	var err error
	if info.Budget, info.BudgetSource, err = s.budgetOf(identity); err != nil {
		return info, err
	}
	if info.Configured, info.ConfiguredSource, err = s.configuredBudgetOf(identity); err != nil {
		return info, err
	}
	if o, ok := s.overrideOf(identityOverrideKey(identity)); ok {
		info.Override = &o
	}
	if g, err := s.getGrant(identity); err == nil {
		info.ManagedBy = g.ManagedBy
	}
	info.DailyMicros, info.MonthlyMicros, err = s.spendOf(identity, now)
	return info, err
}

// addBudgetRoutes registers the budget routes.
func (s *Server) addBudgetRoutes(handle routeHandle) {
	handle(http.MethodGet, adminBase+"/spend", s.handleSpend)
}

// Spend is what GET /api/v1/gateway/spend answers an administrator of the
// gateway's account: every identity with spend in the UTC month of now or
// a budget on its stored or static grant, with its spend in the UTC day and month of
// now, its effective budget and the budget's source, sorted by identity.
// For a host that reports spend itself (a chat bot's /spend).
func (s *Server) Spend(now time.Time) ([]SpendInfo, error) {
	now = now.UTC()
	identities, err := s.spendIdentities(now)
	if err != nil {
		return nil, err
	}
	return s.spendInfos(identities, now)
}

// spendInfos reads the spend of each identity, sorted by identity.
func (s *Server) spendInfos(identities []string, now time.Time) ([]SpendInfo, error) {
	out := make([]SpendInfo, 0, len(identities))
	for _, identity := range identities {
		info, err := s.spendInfo(identity, now)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Identity < out[j].Identity })
	return out, nil
}

// handleSpend serves GET /api/v1/gateway/spend: for an administrator of
// the gateway's account and a holder of gateway.read every identity with
// spend this month or a budget on its grant (Spend), for anyone else their
// own.
func (s *Server) handleSpend(w http.ResponseWriter, r *http.Request) {
	c, ok := s.callerFromRequest(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	var (
		out []SpendInfo
		err error
	)
	whole := s.gatewayAdmin(c)
	if !whole {
		if whole, ok = s.holds(w, r, admin.CapabilityGatewayRead); !ok {
			return
		}
	}
	if whole {
		out, err = s.Spend(now)
	} else {
		out, err = s.spendInfos([]string{c.Identity}, now)
	}
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: reading spend")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its spend")
		return
	}
	writeList(w, r, out)
}

// budgetOperations describes the budget routes.
func budgetOperations() []apicontract.Operation {
	return []apicontract.Operation{
		{
			Path: adminBase + "/spend", ID: "listGatewaySpend",
			Summary: "List spend against budgets",
			Description: "Administrators of the gateway's account, and a service that holds gateway.read, see every identity with spend this month or a budget on its " +
				"grant, stored or static; anyone else sees their own. Spend is in millionths of a US dollar for the current UTC " +
				"day and month; budget is the identity's override (budget_source override), else its stored grant budget, a " +
				"managed agent's included (grant), else the budget the host gave its static grant (static), else the default, " +
				"the default override's or the configuration's (default), else none (empty). configured and configured_source " +
				"are the budget without the identity's override; override is who set it and when.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]SpendInfo](),
		},
	}
}
