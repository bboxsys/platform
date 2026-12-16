package gateway

import (
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/bboxsys/platform/apicontract"
	"github.com/gorilla/mux"
)

// Budget overrides: a budget an administrator sets from the console, kept
// in the gateway's store, which wins over the configured one until it is
// removed. The configuration (a file, a Kubernetes resource, an agent's
// definition) stays the default and is never written from here, so a
// source a GitOps tool owns is not changed under it. Two kinds:
//
//   - the default override replaces Config.Budget's daily and monthly
//     limits for every caller that has no budget of its own
//     (max_in_flight stays the configuration's);
//   - an identity's override replaces whatever budget the identity has:
//     its stored grant's, a managed agent's, its static grant's or the
//     default.
//
// An override with no limits exempts what it covers. Config.BudgetOverrides
// false turns them off: the routes refuse writes and the stored ones are
// not applied (they are kept, and apply again when turned back on).
// The overrides are read once at the start and kept in memory: a budget
// is checked on every call.

// BudgetFromOverride is a budget set on the identity's override.
const BudgetFromOverride = "override"

const overridePrefix = "gateway_budget_override:"

// Override scopes.
const (
	OverrideDefault  = "default"
	OverrideIdentity = "identity"
)

// BudgetOverride is one stored override.
type BudgetOverride struct {
	// Scope is OverrideDefault or OverrideIdentity.
	Scope string `json:"scope"`
	// Identity is set for an identity's override.
	Identity string `json:"identity,omitempty"`
	// Budget is the override's limits; none set exempts.
	Budget Budget `json:"budget"`
	// SetBy and SetAt are who set it and when (RFC 3339).
	SetBy string `json:"set_by"`
	SetAt string `json:"set_at"`
}

// BudgetInput is the body of the override routes: the daily and monthly
// limits in US dollars; empty or "0" is no limit.
type BudgetInput struct {
	DailyUSD   string `json:"daily_usd,omitempty"`
	MonthlyUSD string `json:"monthly_usd,omitempty"`
}

// BudgetSettings is what GET /api/v1/gateway/budgets answers.
type BudgetSettings struct {
	// OverridesEnabled is Config.BudgetOverrides: false refuses writes and
	// applies none.
	OverridesEnabled bool `json:"overrides_enabled"`
	// Configured is the configuration's default budget.
	Configured Budget `json:"configured"`
	// Default is the default override, absent when none is set.
	Default *BudgetOverride `json:"default,omitempty"`
	// Effective is the default budget a caller without one of its own has.
	Effective Budget `json:"effective"`
	// Identities are the identities' overrides, by identity.
	Identities []BudgetOverride `json:"identities"`
}

// OverrideDeleted answers a DELETE of an override.
type OverrideDeleted struct {
	Deleted bool `json:"deleted"`
}

// budgetOverrides holds the stored overrides by store key.
type budgetOverrides struct {
	mu  sync.RWMutex
	all map[string]BudgetOverride
}

func defaultOverrideKey() string { return overridePrefix + OverrideDefault }

func identityOverrideKey(identity string) string {
	return overridePrefix + OverrideIdentity + ":" + identity
}

// OverridesOn reports whether budget overrides apply (BudgetOverrides
// unset is true).
func (c Config) OverridesOn() bool {
	return c.BudgetOverrides == nil || *c.BudgetOverrides
}

// loadOverrides reads every stored override into memory.
func (s *Server) loadOverrides() error {
	var list []BudgetOverride
	if err := s.st.Get(overridePrefix, &list); err != nil {
		return err
	}
	all := make(map[string]BudgetOverride, len(list))
	for _, o := range list {
		switch o.Scope {
		case OverrideDefault:
			all[defaultOverrideKey()] = o
		case OverrideIdentity:
			all[identityOverrideKey(o.Identity)] = o
		}
	}
	s.overrides.mu.Lock()
	s.overrides.all = all
	s.overrides.mu.Unlock()
	return nil
}

// overrideOf is the override stored under key, when overrides apply.
func (s *Server) overrideOf(key string) (BudgetOverride, bool) {
	if !s.cfg.OverridesOn() {
		return BudgetOverride{}, false
	}
	s.overrides.mu.RLock()
	defer s.overrides.mu.RUnlock()
	o, ok := s.overrides.all[key]
	return o, ok
}

// overrideIdentities are the identities with an override.
func (s *Server) overrideIdentities() []string {
	s.overrides.mu.RLock()
	defer s.overrides.mu.RUnlock()
	var out []string
	for _, o := range s.overrides.all {
		if o.Scope == OverrideIdentity {
			out = append(out, o.Identity)
		}
	}
	return out
}

// defaultBudget is the budget of a caller without one of its own: the
// default override's limits, else the configuration's.
func (s *Server) defaultBudget() Budget {
	if o, ok := s.overrideOf(defaultOverrideKey()); ok {
		return Budget{DailyUSD: o.Budget.DailyUSD, MonthlyUSD: o.Budget.MonthlyUSD, MaxInFlight: s.cfg.Budget.MaxInFlight}
	}
	return s.cfg.Budget
}

// putOverride stores o under key and keeps it in memory.
func (s *Server) putOverride(key string, o BudgetOverride) error {
	s.overrides.mu.Lock()
	defer s.overrides.mu.Unlock()
	if err := s.st.PutOne(key, o); err != nil {
		return err
	}
	if s.overrides.all == nil {
		s.overrides.all = map[string]BudgetOverride{}
	}
	s.overrides.all[key] = o
	return nil
}

// deleteOverride removes the override under key; deleted is false when
// there was none.
func (s *Server) deleteOverride(key string) (deleted bool, err error) {
	s.overrides.mu.Lock()
	defer s.overrides.mu.Unlock()
	if _, ok := s.overrides.all[key]; !ok {
		return false, nil
	}
	if err := s.st.DeleteOneByKey(key); err != nil {
		return false, err
	}
	delete(s.overrides.all, key)
	return true, nil
}

// errOverridesOff refuses a write while Config.BudgetOverrides is false.
var errOverridesOff = errors.New("budget overrides are off in the gateway's configuration (budget_overrides)")

func (s *Server) addOverrideRoutes(handle routeHandle) {
	handle(http.MethodGet, adminBase+"/budgets", s.requireAdmin(s.handleBudgets))
	handle(http.MethodPut, adminBase+"/budgets/default", s.requireAdmin(s.handlePutDefaultOverride))
	handle(http.MethodDelete, adminBase+"/budgets/default", s.requireAdmin(s.handleDeleteDefaultOverride))
	handle(http.MethodPut, adminBase+"/budgets/identities/{identity}", s.requireAdmin(s.handlePutIdentityOverride))
	handle(http.MethodDelete, adminBase+"/budgets/identities/{identity}", s.requireAdmin(s.handleDeleteIdentityOverride))
}

// handleBudgets serves GET /api/v1/gateway/budgets.
func (s *Server) handleBudgets(w http.ResponseWriter, r *http.Request) {
	out := BudgetSettings{
		OverridesEnabled: s.cfg.OverridesOn(),
		Configured:       Budget{DailyUSD: s.cfg.Budget.DailyUSD, MonthlyUSD: s.cfg.Budget.MonthlyUSD},
		Identities:       []BudgetOverride{},
	}
	eff := s.defaultBudget()
	out.Effective = Budget{DailyUSD: eff.DailyUSD, MonthlyUSD: eff.MonthlyUSD}
	s.overrides.mu.RLock()
	for _, o := range s.overrides.all {
		switch o.Scope {
		case OverrideDefault:
			d := o
			out.Default = &d
		case OverrideIdentity:
			out.Identities = append(out.Identities, o)
		}
	}
	s.overrides.mu.RUnlock()
	sort.Slice(out.Identities, func(i, j int) bool { return out.Identities[i].Identity < out.Identities[j].Identity })
	writeJSON(w, http.StatusOK, out)
}

// overrideBudget reads and checks a BudgetInput; ok is false once it has
// answered the request.
func (s *Server) overrideBudget(w http.ResponseWriter, r *http.Request) (Budget, bool) {
	if !s.cfg.OverridesOn() {
		writeError(w, http.StatusConflict, errInvalid, errOverridesOff.Error())
		return Budget{}, false
	}
	var in BudgetInput
	if st := decodeBody(w, r, &in); st != 0 {
		return Budget{}, false
	}
	b, field, err := cleanBudget(&Budget{DailyUSD: in.DailyUSD, MonthlyUSD: in.MonthlyUSD})
	if err != nil {
		writeError(w, http.StatusBadRequest, errInvalid, field+" "+err.Error())
		return Budget{}, false
	}
	return *b, true
}

func (s *Server) setOverride(w http.ResponseWriter, r *http.Request, key string, o BudgetOverride) {
	admin := adminCaller(r)
	o.SetBy = admin.Identity
	o.SetAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.putOverride(key, o); err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: storing a budget override")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not store the override")
		return
	}
	s.Logger.InfoE().Str("scope", o.Scope).Str("identity", o.Identity).Str("dailyUSD", o.Budget.DailyUSD).
		Str("monthlyUSD", o.Budget.MonthlyUSD).Str("by", admin.Identity).Msg("gateway: budget override set")
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) removeOverride(w http.ResponseWriter, r *http.Request, key, scope, identity string) {
	if !s.cfg.OverridesOn() {
		writeError(w, http.StatusConflict, errInvalid, errOverridesOff.Error())
		return
	}
	deleted, err := s.deleteOverride(key)
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: deleting a budget override")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not delete the override")
		return
	}
	if deleted {
		s.Logger.InfoE().Str("scope", scope).Str("identity", identity).Str("by", adminCaller(r).Identity).Msg("gateway: budget override removed")
	}
	writeJSON(w, http.StatusOK, OverrideDeleted{Deleted: deleted})
}

// handlePutDefaultOverride serves PUT /api/v1/gateway/budgets/default.
func (s *Server) handlePutDefaultOverride(w http.ResponseWriter, r *http.Request) {
	b, ok := s.overrideBudget(w, r)
	if !ok {
		return
	}
	s.setOverride(w, r, defaultOverrideKey(), BudgetOverride{Scope: OverrideDefault, Budget: b})
}

// handleDeleteDefaultOverride serves DELETE /api/v1/gateway/budgets/default.
func (s *Server) handleDeleteDefaultOverride(w http.ResponseWriter, r *http.Request) {
	s.removeOverride(w, r, defaultOverrideKey(), OverrideDefault, "")
}

// handlePutIdentityOverride serves PUT
// /api/v1/gateway/budgets/identities/{identity}. The identity need not
// have a grant or any spend yet.
func (s *Server) handlePutIdentityOverride(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	b, ok := s.overrideBudget(w, r)
	if !ok {
		return
	}
	s.setOverride(w, r, identityOverrideKey(identity), BudgetOverride{Scope: OverrideIdentity, Identity: identity, Budget: b})
}

// handleDeleteIdentityOverride serves DELETE
// /api/v1/gateway/budgets/identities/{identity}.
func (s *Server) handleDeleteIdentityOverride(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	s.removeOverride(w, r, identityOverrideKey(identity), OverrideIdentity, identity)
}

// overrideOperations describes the override routes.
func overrideOperations() []apicontract.Operation {
	adminOnly := "Administrators of the gateway's account only. "
	off := " While the configuration's budget_overrides is false, a write answers 409."
	return []apicontract.Operation{
		{
			Method: http.MethodGet, Path: adminBase + "/budgets", ID: "getGatewayBudgets",
			Summary: "Read the budget overrides",
			Description: adminOnly + "The configuration's default budget, the default override, the default in effect, and " +
				"every identity's override, each with who set it and when. An override wins over the configured budget " +
				"until it is removed.",
			ResponseSchema: apicontract.Schema[BudgetSettings](),
		},
		{
			Method: http.MethodPut, Path: adminBase + "/budgets/default", ID: "putGatewayDefaultBudget",
			RequestSchema: apicontract.Schema[BudgetInput](),
			Summary:       "Override the default budget",
			Description: adminOnly + "Body {daily_usd, monthly_usd} in US dollars; empty or \"0\" is no limit. Applies at " +
				"once to every caller without a budget of its own. max_in_flight stays the configuration's." + off,
			ResponseSchema: apicontract.Schema[BudgetOverride](),
		},
		{
			Method: http.MethodDelete, Path: adminBase + "/budgets/default", ID: "deleteGatewayDefaultBudget",
			Summary:        "Return the default budget to the configuration's",
			Description:    adminOnly + "Answers deleted: false when no override was set." + off,
			ResponseSchema: apicontract.Schema[OverrideDeleted](),
		},
		{
			Method: http.MethodPut, Path: adminBase + "/budgets/identities/{identity}", ID: "putGatewayIdentityBudget",
			RequestSchema: apicontract.Schema[BudgetInput](),
			Summary:       "Override an identity's budget",
			Description: adminOnly + "Body {daily_usd, monthly_usd} in US dollars; empty or \"0\" is no limit, and an override " +
				"with no limit exempts the identity. Wins at once over the identity's stored, managed or static grant budget " +
				"and over the default. The identity need not have a grant or any spend yet." + off,
			ResponseSchema: apicontract.Schema[BudgetOverride](),
		},
		{
			Method: http.MethodDelete, Path: adminBase + "/budgets/identities/{identity}", ID: "deleteGatewayIdentityBudget",
			Summary:        "Return an identity's budget to the configured one",
			Description:    adminOnly + "Answers deleted: false when no override was set." + off,
			ResponseSchema: apicontract.Schema[OverrideDeleted](),
		},
	}
}
