package gateway

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/apicontract"
	"github.com/gorilla/mux"
)

// UpstreamStatus is one upstream as GET /api/v1/gateway/upstreams shows
// it. It never carries the key.
type UpstreamStatus struct {
	Name string `json:"name"`
	// Source is config (the host's configuration, read-only here) or
	// console (added from the console, catalog.go).
	Source string `json:"source"`
	// Settings are a console upstream's settings as they were saved,
	// for its edit form; never its key. Absent for a configured one.
	Settings *UpstreamInput `json:"settings,omitempty"`
	Kind     string         `json:"kind"`
	// BaseURL is the base calls go to; for bedrock and vertex the
	// runtime host derived from the region or location, or base_url.
	BaseURL string `json:"base_url"`
	// Region is a bedrock upstream's; Project and Location a vertex
	// upstream's.
	Region   string `json:"region,omitempty"`
	Project  string `json:"project,omitempty"`
	Location string `json:"location,omitempty"`
	// Credential is the vault credential's name; empty for a server that
	// takes no key.
	Credential string `json:"credential,omitempty"`
	// CredentialFile is true when a file is imported into the credential.
	CredentialFile bool `json:"credential_file"`
	// KeyPresent is true when the vault holds a key under Credential.
	KeyPresent bool `json:"key_present"`
	// KeyProblem says why there is no usable key: no_key, key_type,
	// no_vault, vault_error, credential_file_unreadable or
	// credential_import_failed; or credential when a bedrock or vertex
	// upstream's value is there but does not parse. Empty when there is a
	// usable one or none is needed.
	KeyProblem     string `json:"key_problem,omitempty"`
	ProviderPolicy bool   `json:"provider_policy"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	// LastError is the kind of the last failed call, LastErrorAt its
	// time; LastOKAt is the time of the last call that succeeded.
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	// Aliases are the aliases that call this upstream.
	Aliases []string `json:"aliases"`
	// UnpricedAliases are the aliases of this upstream that set no price
	// while the upstream reports no cost (Config.UnpricedAliases): their
	// calls are recorded at 0 and count nothing against a budget.
	UnpricedAliases []string `json:"unpriced_aliases,omitempty"`
	// Balance is what is left of the upstream's budget: OpenRouter's
	// from its API, others from monthly_limit_usd as an estimate. Absent
	// when there is no way to know.
	Balance *Balance `json:"balance,omitempty"`
}

// AliasInfo is one alias as GET /api/v1/gateway/aliases shows it.
type AliasInfo struct {
	Name string `json:"name"`
	// Source is config or console, as an upstream's.
	Source         string   `json:"source"`
	Type           string   `json:"type"`
	Upstream       string   `json:"upstream"`
	Model          string   `json:"model"`
	Dimensions     int      `json:"dimensions,omitempty"`
	InputType      string   `json:"input_type,omitempty"`
	DataCollection string   `json:"data_collection"`
	ZDR            bool     `json:"zdr"`
	Providers      []string `json:"providers"`
	// Prices are the alias's prices in US dollars per million tokens;
	// absent when it has none.
	Prices *Prices `json:"prices,omitempty"`
	// Unpriced is true when the alias sets no price and its upstream
	// reports no cost: its calls are recorded at 0 and count nothing
	// against a budget (Config.UnpricedAliases). False for an alias whose
	// upstream reports the cost.
	Unpriced bool `json:"unpriced"`
	// Fallback is the alias tried when this one fails.
	Fallback string `json:"fallback,omitempty"`
	// FallbackPolicy is "account" when the alias accepts a fallback whose
	// data policy is looser than its own.
	FallbackPolicy string `json:"fallback_policy,omitempty"`
}

// GrantInfo is one grant as GET /api/v1/gateway/grants shows it. A static
// grant comes from the host's configuration and is read-only; an identity
// with both is listed twice.
type GrantInfo struct {
	Identity string   `json:"identity"`
	Aliases  []string `json:"aliases"`
	Static   bool     `json:"static"`
	// Budget is the grant's budget: a stored grant's own, or the one the
	// host gave a static grant (Options.GrantBudgets). Absent when the
	// grant sets none.
	Budget    *Budget `json:"budget,omitempty"`
	UpdatedBy string  `json:"updated_by,omitempty"`
	UpdatedAt string  `json:"updated_at,omitempty"`
	// ManagedBy names what defines a managed grant; the grant routes
	// refuse to change one.
	ManagedBy string `json:"managed_by,omitempty"`
}

// GrantInput is the body of PUT /api/v1/gateway/grants/{identity}.
type GrantInput struct {
	Aliases []string `json:"aliases"`
	// Budget replaces the configuration's default budget for the
	// identity; absent keeps the default. {} or "0" limits exempt it.
	Budget *Budget `json:"budget,omitempty"`
}

// GrantDeleted is the answer of DELETE /api/v1/gateway/grants/{identity}.
type GrantDeleted struct {
	Identity string `json:"identity"`
	Deleted  bool   `json:"deleted"`
}

// requireAdmin lets through account administrators of the gateway's own
// account (any account's when AdminAccountID is empty). Grants name
// identities of every account, so a tenant's administrators do not manage
// them.
func (s *Server) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.callerFromRequest(w, r)
		if !ok {
			return
		}
		if !s.gatewayAdmin(c) {
			writeError(w, http.StatusForbidden, errPermission, "only an administrator of the gateway's account may do this")
			return
		}
		// A gateway key calls models; it never changes what the gateway
		// allows, even an administrator's.
		if c.KeyID != "" {
			writeError(w, http.StatusForbidden, errPermission, "a key cannot use the administrators' routes; sign in")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), adminCallerKey{}, c)))
	}
}

// requireCapability lets through the service identities that hold the
// capability (docs/INSTALLATION.md) and nobody else, an administrator
// included.
func (s *Server) requireCapability(capability string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held, ok := s.holds(w, r, capability)
		if !ok {
			return
		}
		if !held {
			writeError(w, http.StatusForbidden, errPermission, "forbidden")
			return
		}
		h(w, r)
	}
}

// requireAdminOr is requireAdmin that also lets through the holders of the
// capability. Everybody else gets requireAdmin's answer.
func (s *Server) requireAdminOr(capability string, h http.HandlerFunc) http.HandlerFunc {
	administrators := s.requireAdmin(h)
	return func(w http.ResponseWriter, r *http.Request) {
		held, ok := s.holds(w, r, capability)
		switch {
		case !ok:
		case held:
			h(w, r)
		default:
			administrators(w, r)
		}
	}
}

// holds reports whether the caller holds a capability. ok is false when it
// cannot be told now and the request has been answered with 503.
func (s *Server) holds(w http.ResponseWriter, r *http.Request, capability string) (held, ok bool) {
	held, err := s.auth.HasCapability(r, capability)
	if err != nil {
		s.Logger.ErrorE().Err(err).Str("capability", capability).Msg("gateway: the capabilities cannot be read now")
		writeCallerUnavailable(w)
		return false, false
	}
	return held, true
}

// writeCallerUnavailable answers a request whose caller cannot be told now:
// 503 with Retry-After, never a 401 or a 403, which say something of the
// caller.
func writeCallerUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", admin.UnavailableRetryAfter)
	writeError(w, http.StatusServiceUnavailable, errInternal, "sign-in cannot be checked now")
}

// gatewayAdmin reports whether c is an account administrator of the
// gateway's own account (any account's when AdminAccountID is empty).
func (s *Server) gatewayAdmin(c Caller) bool {
	return c.Admin && (s.opts.AdminAccountID == "" || c.Account == s.opts.AdminAccountID)
}

type adminCallerKey struct{}

func adminCaller(r *http.Request) Caller {
	c, _ := r.Context().Value(adminCallerKey{}).(Caller)
	return c
}

// handleUpstreams serves GET /api/v1/gateway/upstreams.
func (s *Server) handleUpstreams(w http.ResponseWriter, r *http.Request) {
	cat := s.catalog()
	byUpstream := map[string][]string{}
	for _, name := range sortedKeys(cat.cfg.Aliases) {
		a := cat.cfg.Aliases[name]
		byUpstream[a.Upstream] = append(byUpstream[a.Upstream], name)
	}
	out := make([]UpstreamStatus, 0, len(cat.upstreams))
	for _, name := range sortedKeys(cat.upstreams) {
		up := cat.upstreams[name]
		key, problem := s.resolveKey(r.Context(), up)
		if key != "" && cloudKind(up.cfg.Kind) {
			problem = credentialProblem(up, key)
		}
		st := UpstreamStatus{
			Name:           name,
			Source:         cat.upstreamSource(name),
			Kind:           up.cfg.Kind,
			BaseURL:        up.base,
			Region:         up.cfg.Region,
			Project:        up.cfg.Project,
			Location:       up.cfg.Location,
			Credential:     up.cfg.Credential,
			CredentialFile: up.file != nil,
			KeyPresent:     key != "",
			KeyProblem:     problem,
			ProviderPolicy: up.cfg.SendsProviderPolicy(),
			TimeoutSeconds: int(up.timeout / time.Second),
			Aliases:        byUpstream[name],
		}
		if st.Aliases == nil {
			st.Aliases = []string{}
		}
		if cu, ok := cat.consoleUpstreams[name]; ok {
			settings := cu.Input
			st.Settings = &settings
		}
		for _, a := range st.Aliases {
			if cat.cfg.unpriced(cat.cfg.Aliases[a]) {
				st.UnpricedAliases = append(st.UnpricedAliases, a)
			}
		}
		st.Balance = s.balance(r.Context(), up)
		up.mu.Lock()
		st.LastError = up.lastError
		if !up.lastErrAt.IsZero() {
			t := up.lastErrAt
			st.LastErrorAt = &t
		}
		if !up.lastOKAt.IsZero() {
			t := up.lastOKAt
			st.LastOKAt = &t
		}
		up.mu.Unlock()
		out = append(out, st)
	}
	writeList(w, r, out)
}

// handleAliases serves GET /api/v1/gateway/aliases.
func (s *Server) handleAliases(w http.ResponseWriter, r *http.Request) {
	cat := s.catalog()
	out := make([]AliasInfo, 0, len(cat.cfg.Aliases))
	for _, name := range sortedKeys(cat.cfg.Aliases) {
		a := cat.cfg.Aliases[name]
		info := AliasInfo{
			Name: name, Source: cat.aliasSource(name), Type: a.Type, Upstream: a.Upstream, Model: a.Model, Dimensions: a.Dimensions,
			InputType: a.InputType, DataCollection: a.DataPolicy(), ZDR: a.ZDR,
			Providers: append([]string{}, a.Providers...), Fallback: a.Fallback,
			FallbackPolicy: a.FallbackPolicy, Unpriced: cat.cfg.unpriced(a),
		}
		if a.Prices.set() {
			p := a.Prices
			info.Prices = &p
		}
		out = append(out, info)
	}
	writeList(w, r, out)
}

// handleGrants serves GET /api/v1/gateway/grants: the static grants and
// the stored ones, by identity, static first.
func (s *Server) handleGrants(w http.ResponseWriter, r *http.Request) {
	stored, err := s.storedGrants()
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: listing grants")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its grants")
		return
	}
	out := make([]GrantInfo, 0, len(stored)+len(s.static))
	for identity, aliases := range s.static {
		info := GrantInfo{Identity: identity, Aliases: aliases, Static: true}
		if b, ok := s.staticBudgets[identity]; ok {
			info.Budget = &b
		}
		out = append(out, info)
	}
	for _, g := range stored {
		aliases := g.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		out = append(out, GrantInfo{Identity: g.Identity, Aliases: aliases, Budget: g.Budget, UpdatedBy: g.UpdatedBy, UpdatedAt: g.UpdatedAt, ManagedBy: g.ManagedBy})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Identity != out[j].Identity {
			return out[i].Identity < out[j].Identity
		}
		return out[i].Static && !out[j].Static
	})
	writeList(w, r, out)
}

// validIdentity accepts what a grant can be keyed by: a store id or a
// public key, at most 256 printable characters.
func validIdentity(id string) bool {
	if id == "" || len(id) > 256 || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if !unicode.IsPrint(r) || r == '/' {
			return false
		}
	}
	return true
}

// handlePutGrant serves PUT /api/v1/gateway/grants/{identity}: the
// identity's stored grant becomes the aliases in the body ("*" for all).
// Every alias must exist. A static grant cannot be changed here.
func (s *Server) handlePutGrant(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	admin := adminCaller(r)
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	if _, ok := s.static[identity]; ok {
		writeError(w, http.StatusConflict, errInvalid, "this identity has a static grant from the host's configuration; change it there")
		return
	}
	if s.refuseManaged(w, identity) {
		return
	}
	var in GrantInput
	if st := decodeBody(w, r, &in); st != 0 {
		return
	}
	aliases := cleanAliases(in.Aliases)
	for _, a := range aliases {
		if _, ok := s.catalog().cfg.Aliases[a]; !ok && a != AllAliases {
			writeError(w, http.StatusBadRequest, errInvalid, "aliases names an alias the gateway does not have: "+a)
			return
		}
	}
	budget, field, err := cleanBudget(in.Budget)
	if err != nil {
		writeError(w, http.StatusBadRequest, errInvalid, field+" "+err.Error())
		return
	}
	g := Grant{Identity: identity, Aliases: aliases, Budget: budget, UpdatedBy: admin.Identity, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := s.putGrant(g); err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: storing a grant")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not store the grant")
		return
	}
	s.Logger.InfoE().Str("identity", identity).Strs("aliases", aliases).Bool("budget", budget != nil).Str("by", admin.Identity).Msg("gateway: grant set")
	writeJSON(w, http.StatusOK, GrantInfo{Identity: g.Identity, Aliases: g.Aliases, Budget: g.Budget, UpdatedBy: g.UpdatedBy, UpdatedAt: g.UpdatedAt})
}

// handleDeleteGrant serves DELETE /api/v1/gateway/grants/{identity}.
func (s *Server) handleDeleteGrant(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	admin := adminCaller(r)
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	if _, ok := s.static[identity]; ok {
		if _, err := s.getGrant(identity); err != nil {
			writeError(w, http.StatusConflict, errInvalid, "this identity has a static grant from the host's configuration; change it there")
			return
		}
	}
	if s.refuseManaged(w, identity) {
		return
	}
	deleted, err := s.deleteGrant(identity)
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: deleting a grant")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not delete the grant")
		return
	}
	if deleted {
		s.Logger.InfoE().Str("identity", identity).Str("by", admin.Identity).Msg("gateway: grant deleted")
	}
	writeJSON(w, http.StatusOK, GrantDeleted{Identity: identity, Deleted: deleted})
}

// ListPage is the paged form of a list route, as the admin server's list
// routes answer it: the page position and the rows in it.
type ListPage[T any] struct {
	apicontract.Page
	Items []T `json:"items"`
}

// writeList answers the complete array unless the request names limit or
// offset, which turns the body into a ListPage (the admin's convention;
// the contract has already checked the values).
func writeList[T any](w http.ResponseWriter, r *http.Request, items []T) {
	q := r.URL.Query()
	if !q.Has("limit") && !q.Has("offset") {
		writeJSON(w, http.StatusOK, items)
		return
	}
	page := apicontract.Pagination(r, len(items))
	start, end := page.Bounds()
	writeJSON(w, http.StatusOK, ListPage[T]{Page: page, Items: items[start:end]})
}

// refuseManaged answers 409 for an identity whose stored grant is managed
// (PutManagedGrant) and reports whether it did.
func (s *Server) refuseManaged(w http.ResponseWriter, identity string) bool {
	g, err := s.getGrant(identity)
	if err != nil || g.ManagedBy == "" {
		return false
	}
	writeError(w, http.StatusConflict, errInvalid, "managed by "+g.ManagedBy)
	return true
}
