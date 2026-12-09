package gateway

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// BudgetSource is BudgetFromGrant, BudgetFromStatic, BudgetFromDefault,
	// or empty when the identity has no budget.
	BudgetSource string `json:"budget_source"`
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

// budgetOf is an identity's budget and where it comes from: its stored
// grant's budget when it sets one, else its static grant's
// (Options.GrantBudgets), else the configuration's default.
func (s *Server) budgetOf(identity string) (Budget, string, error) {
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
	if d, m := s.cfg.Budget.Limits(); d > 0 || m > 0 {
		return s.cfg.Budget, BudgetFromDefault, nil
	}
	return Budget{}, "", nil
}

// spendOf reads an identity's spend in the day and the month of now.
func (s *Server) spendOf(identity string, now time.Time) (day, month int64, err error) {
	err = s.st.View(func(tx *store.Tx) error {
		var err error
		if day, err = readCounter(tx, dayKey(identity, now)); err != nil {
			return err
		}
		month, err = readCounter(tx, monthKey(identity, now))
		return err
	})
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

// spendMu serializes the counters' read-add-write; one process writes a
// gateway's store.
var spendMu sync.Mutex

// budgetCharge adds a call's cost to the caller's spend in the current
// day and month, and to the upstream's spend in the current month
// (balance.go). A cost of 0 or less changes nothing.
func (s *Server) budgetCharge(c Caller, upstream string, costMicros int64) {
	s.budgetChargeAt(c, upstream, costMicros, time.Now())
}

// budgetChargeAt writes the counters in one transaction: the caller's when
// it has an identity, the upstream's when one is named.
func (s *Server) budgetChargeAt(c Caller, upstream string, costMicros int64, now time.Time) {
	if costMicros <= 0 || (c.Identity == "" && upstream == "") {
		return
	}
	now = now.UTC()
	spendMu.Lock()
	defer spendMu.Unlock()
	err := s.st.Update(func(tx *store.Tx) error {
		if upstream != "" {
			if err := addUpstreamSpend(tx, upstream, costMicros, now); err != nil {
				return err
			}
		}
		if c.Identity == "" {
			return nil
		}
		dk, mk := dayKey(c.Identity, now), monthKey(c.Identity, now)
		day, err := tx.Get(dk)
		newDay := errors.Is(err, badger.ErrKeyNotFound)
		if err != nil && !newDay {
			return err
		}
		var d int64
		if !newDay {
			if d, err = strconv.ParseInt(string(day), 10, 64); err != nil {
				return err
			}
		}
		m, err := readCounter(tx, mk)
		if err != nil {
			return err
		}
		if err := tx.Put(dk, []byte(strconv.FormatInt(d+costMicros, 10))); err != nil {
			return err
		}
		if err := tx.Put(mk, []byte(strconv.FormatInt(m+costMicros, 10))); err != nil {
			return err
		}
		if newDay {
			return pruneSpend(tx, c.Identity, now)
		}
		return nil
	})
	if err != nil {
		s.Logger.ErrorE().Err(err).Str("identity", c.Identity).Str("upstream", upstream).Msg("gateway: recording spend")
	}
}

// pruneSpend deletes an identity's daily counters older than keepDays and
// monthly ones older than keepMonths. The dates in the keys sort as
// strings.
func pruneSpend(tx *store.Tx, identity string, now time.Time) error {
	var old []string
	collect := func(prefix, cutoff string) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix, End: prefix + cutoff, KeysOnly: true}, func(key string, _ []byte) error {
			old = append(old, key)
			return nil
		})
	}
	if err := collect(spendPrefix+identity+":d:", now.AddDate(0, 0, -keepDays).Format(dayLayout)); err != nil {
		return err
	}
	y, m, _ := now.Date()
	if err := collect(spendPrefix+identity+":m:", time.Date(y, m-keepMonths, 1, 0, 0, 0, 0, time.UTC).Format(monthLayout)); err != nil {
		return err
	}
	for _, key := range old {
		if err := tx.Delete(key); err != nil {
			return err
		}
	}
	return nil
}

// spendIdentities are the identities with spend in the month of now, a
// budget on their stored grant, or a budget on their static grant.
func (s *Server) spendIdentities(now time.Time) ([]string, error) {
	seen := map[string]bool{}
	suffix := ":m:" + now.Format(monthLayout)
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
	return sortedKeys(seen), nil
}

func (s *Server) spendInfo(identity string, now time.Time) (SpendInfo, error) {
	info := SpendInfo{Identity: identity, Day: now.Format(dayLayout), Month: now.Format(monthLayout)}
	var err error
	if info.Budget, info.BudgetSource, err = s.budgetOf(identity); err != nil {
		return info, err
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
// the gateway's account every identity with spend this month or a budget
// on its grant (Spend), for anyone else their own.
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
	if s.gatewayAdmin(c) {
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
			Description: "Administrators of the gateway's account see every identity with spend this month or a budget on its " +
				"grant, stored or static; anyone else sees their own. Spend is in millionths of a US dollar for the current UTC " +
				"day and month; budget is the identity's stored grant budget (budget_source grant), else the budget the host " +
				"gave its static grant (static), else the configuration's default (default), else none (empty).",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]SpendInfo](),
		},
	}
}
