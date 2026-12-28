package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/bboxsys/platform/apicontract"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// Console upstreams and aliases: upstreams and aliases an administrator
// adds from the console, kept in the gateway's store beside the ones of
// the configuration. As with budget overrides (overrides.go), the
// configuration (a file, a Kubernetes resource) is never written from
// here, so a source a GitOps tool owns is not changed under it. A name is
// either the configuration's or the console's: a write of a configured
// name is refused, and a console entry whose name the configuration takes
// later is not applied (it is kept, and reported as shadowed).
//
// The gateway calls through one catalog, the configuration's entries and
// the console's merged and checked as one Config (Config.Validate). A
// console write builds the next catalog, checks it whole, stores the
// entry and then swaps the catalog in: a call already running keeps the
// one it started with, the next call sees the new one. Nothing restarts.
//
// An upstream's API key is never stored here: the console's form sends
// it once (api_key), and the gateway imports it into the vault under the
// upstream's credential (KeyVault.Import), as a credential_file is.
// Deleting an upstream leaves its credential in the vault.

// Sources of an upstream or an alias.
const (
	SourceConfig  = "config"
	SourceConsole = "console"
)

const (
	consoleUpstreamPrefix = "gateway_console_upstream:"
	consoleAliasPrefix    = "gateway_console_alias:"
)

// MaxConsoleTimeout bounds a console upstream's timeout_seconds.
const MaxConsoleTimeout = 3600

// UpstreamInput is a console upstream as PUT
// /api/v1/gateway/upstreams/{name} takes it: Upstream's fields as JSON,
// and the API key, which is imported into the vault and never stored or
// answered.
type UpstreamInput struct {
	Kind     string `json:"kind" jsonschema:"openai_compatible, anthropic, bedrock or vertex"`
	BaseURL  string `json:"base_url,omitempty" jsonschema:"the base the routes hang off, for example https://openrouter.ai/api/v1; optional for bedrock and vertex"`
	Region   string `json:"region,omitempty" jsonschema:"a bedrock upstream's AWS region"`
	Project  string `json:"project,omitempty" jsonschema:"a vertex upstream's Google Cloud project id"`
	Location string `json:"location,omitempty" jsonschema:"a vertex upstream's location, for example global"`
	// Credential names the vault credential (ai_upstream) holding the key;
	// empty with an api_key means the upstream's own name.
	Credential string `json:"credential,omitempty" jsonschema:"the vault credential (ai_upstream) that holds the key; the upstream's name when api_key is given without one; empty for a server that takes no key"`
	// APIKey, when set, is imported into the vault under Credential.
	APIKey          string `json:"api_key,omitempty" jsonschema:"the API key (or a bedrock or vertex credential), imported into the vault under credential; never stored by the gateway or answered"`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty" jsonschema:"bounds one call, 1 to 3600; 60 when unset"`
	ProviderPolicy  *bool  `json:"provider_policy,omitempty" jsonschema:"send each alias's data policy as OpenRouter's provider object; an openai_compatible upstream only, true when unset"`
	MonthlyLimitUSD string `json:"monthly_limit_usd,omitempty" jsonschema:"the spend limit set at the provider for a month, US dollars"`
	BalanceAPI      string `json:"balance_api,omitempty" jsonschema:"openrouter, none, or empty"`
}

// AliasInput is a console alias as PUT /api/v1/gateway/aliases/{name}
// takes it: Alias's fields as JSON.
type AliasInput struct {
	Type           string   `json:"type" jsonschema:"embedding, rerank, chat or messages"`
	Upstream       string   `json:"upstream" jsonschema:"the upstream it calls"`
	Model          string   `json:"model" jsonschema:"the upstream's model id"`
	Dimensions     int      `json:"dimensions,omitempty" jsonschema:"an embedding alias's fixed size"`
	InputType      string   `json:"input_type,omitempty" jsonschema:"an embedding alias's fixed input_type: query or document"`
	DataCollection string   `json:"data_collection,omitempty" jsonschema:"deny (the default) or allow"`
	ZDR            bool     `json:"zdr,omitempty" jsonschema:"ask for zero data retention endpoints only"`
	Providers      []string `json:"providers,omitempty" jsonschema:"the OpenRouter providers a call may go to, in order"`
	Prices         Prices   `json:"prices" jsonschema:"US dollars per million tokens, as decimal strings; empty when the upstream reports the cost"`
	Fallback       string   `json:"fallback,omitempty" jsonschema:"another alias of the same type, tried once when this one fails"`
	FallbackPolicy string   `json:"fallback_policy,omitempty" jsonschema:"account accepts a fallback with a looser data policy"`
}

// consoleUpstream is a stored console upstream: never its key.
type consoleUpstream struct {
	Name  string        `json:"name"`
	Input UpstreamInput `json:"input"`
	SetBy string        `json:"set_by"`
	SetAt string        `json:"set_at"`
}

// consoleAlias is a stored console alias.
type consoleAlias struct {
	Name  string     `json:"name"`
	Input AliasInput `json:"input"`
	SetBy string     `json:"set_by"`
	SetAt string     `json:"set_at"`
}

func (in UpstreamInput) upstream() Upstream {
	return Upstream{
		Kind: strings.TrimSpace(in.Kind), BaseURL: strings.TrimSpace(in.BaseURL), Region: strings.TrimSpace(in.Region),
		Project: strings.TrimSpace(in.Project), Location: strings.TrimSpace(in.Location), Credential: strings.TrimSpace(in.Credential),
		Timeout: time.Duration(in.TimeoutSeconds) * time.Second, ProviderPolicy: in.ProviderPolicy,
		MonthlyLimitUSD: strings.TrimSpace(in.MonthlyLimitUSD), BalanceAPI: strings.TrimSpace(in.BalanceAPI),
	}
}

func (in AliasInput) alias() Alias {
	return Alias{
		Type: strings.TrimSpace(in.Type), Upstream: strings.TrimSpace(in.Upstream), Model: strings.TrimSpace(in.Model),
		Dimensions: in.Dimensions, InputType: strings.TrimSpace(in.InputType), DataCollection: strings.TrimSpace(in.DataCollection),
		ZDR: in.ZDR, Providers: in.Providers, Prices: in.Prices, Fallback: strings.TrimSpace(in.Fallback),
		FallbackPolicy: strings.TrimSpace(in.FallbackPolicy),
	}
}

// catalog is what the gateway calls through: the configuration's
// upstreams and aliases with the console's, merged and checked.
type catalog struct {
	cfg       Config
	upstreams map[string]*upstream
	// consoleUpstreams and consoleAliases are the console's entries that
	// apply; shadowed are the console's names the configuration takes.
	consoleUpstreams map[string]consoleUpstream
	consoleAliases   map[string]consoleAlias
	shadowed         []string
	// problem says why the console's entries do not apply, when the
	// merged configuration does not pass Validate (the configuration
	// changed under them); empty when they do.
	problem string
}

// catalog is the current catalog; a call takes it once and keeps it.
func (s *Server) catalog() *catalog { return s.cat.Load() }

// source is where an upstream or alias comes from.
func (c *catalog) upstreamSource(name string) string {
	if _, ok := c.consoleUpstreams[name]; ok {
		return SourceConsole
	}
	return SourceConfig
}

func (c *catalog) aliasSource(name string) string {
	if _, ok := c.consoleAliases[name]; ok {
		return SourceConsole
	}
	return SourceConfig
}

// merge builds the Config of the configuration's entries and the
// console's, leaving out (and naming) the console's names the
// configuration takes.
func merge(base Config, ups map[string]consoleUpstream, als map[string]consoleAlias) (Config, map[string]consoleUpstream, map[string]consoleAlias, []string) {
	cfg := base
	cfg.Upstreams = make(map[string]Upstream, len(base.Upstreams)+len(ups))
	cfg.Aliases = make(map[string]Alias, len(base.Aliases)+len(als))
	for k, v := range base.Upstreams {
		cfg.Upstreams[k] = v
	}
	for k, v := range base.Aliases {
		cfg.Aliases[k] = v
	}
	var shadowed []string
	keptU := map[string]consoleUpstream{}
	for _, name := range sortedKeys(ups) {
		if _, taken := base.Upstreams[name]; taken {
			shadowed = append(shadowed, "upstream "+name)
			continue
		}
		cfg.Upstreams[name] = ups[name].Input.upstream()
		keptU[name] = ups[name]
	}
	keptA := map[string]consoleAlias{}
	for _, name := range sortedKeys(als) {
		if _, taken := base.Aliases[name]; taken {
			shadowed = append(shadowed, "alias "+name)
			continue
		}
		cfg.Aliases[name] = als[name].Input.alias()
		keptA[name] = als[name]
	}
	return cfg, keptU, keptA, shadowed
}

// buildCatalog merges the console's entries over the configuration,
// checks the result, and builds its upstreams, keeping each one of prev
// whose settings did not change (its last call, balance and key state
// go on). A merged configuration that fails Validate is an error.
func (s *Server) buildCatalog(ups map[string]consoleUpstream, als map[string]consoleAlias, prev *catalog) (*catalog, error) {
	cfg, keptU, keptA, shadowed := merge(s.cfg, ups, als)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c := &catalog{cfg: cfg, upstreams: make(map[string]*upstream, len(cfg.Upstreams)),
		consoleUpstreams: keptU, consoleAliases: keptA, shadowed: shadowed}
	for name, u := range cfg.Upstreams {
		if prev != nil {
			if old, ok := prev.upstreams[name]; ok && reflect.DeepEqual(old.cfg, u) {
				c.upstreams[name] = old
				continue
			}
		}
		up := newUpstream(name, u, s.opts.HTTPClient, s.natsConn, s.opts.NATSTransport)
		if prev != nil {
			s.attachUpstreamState(name, up)
		}
		c.upstreams[name] = up
	}
	return c, nil
}

// loadCatalog reads the console's entries and builds the first catalog.
// When the merged configuration does not pass Validate, the catalog is
// the configuration's alone and says why.
func (s *Server) loadCatalog() error {
	ups, als, err := s.readConsoleEntries()
	if err != nil {
		return err
	}
	c, err := s.buildCatalog(ups, als, nil)
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: the console's upstreams and aliases do not fit the configuration and are not applied")
		base, berr := s.buildCatalog(nil, nil, nil)
		if berr != nil {
			return berr
		}
		base.problem = trimKeyPrefix(err.Error())
		c = base
	}
	if len(c.shadowed) > 0 {
		s.Logger.WarnE().Strs("entries", c.shadowed).Msg("gateway: console entries whose names the configuration takes are not applied")
	}
	s.cat.Store(c)
	return nil
}

func (s *Server) readConsoleEntries() (map[string]consoleUpstream, map[string]consoleAlias, error) {
	var ul []consoleUpstream
	if err := s.st.Get(consoleUpstreamPrefix, &ul); err != nil {
		return nil, nil, err
	}
	var al []consoleAlias
	if err := s.st.Get(consoleAliasPrefix, &al); err != nil {
		return nil, nil, err
	}
	ups := make(map[string]consoleUpstream, len(ul))
	for _, u := range ul {
		ups[u.Name] = u
	}
	als := make(map[string]consoleAlias, len(al))
	for _, a := range al {
		als[a.Name] = a
	}
	return ups, als, nil
}

// trimKeyPrefix shortens Validate's key names for the console:
// gateway_server.upstreams.x.kind is upstreams.x.kind.
func trimKeyPrefix(msg string) string {
	return strings.ReplaceAll(msg, "gateway_server.", "")
}

// ConsoleCatalog is what GET /api/v1/gateway/upstreams and aliases say of
// the console's entries besides each entry's source.
type ConsoleCatalog struct {
	// Shadowed are console entries the configuration's names hide
	// ("upstream x", "alias y"): kept, not applied.
	Shadowed []string `json:"shadowed,omitempty"`
	// Problem says why no console entry applies: the configuration
	// changed so that the merged one fails its check.
	Problem string `json:"problem,omitempty"`
}

// CatalogChange answers a console write: the entry's name and what was
// done.
type CatalogChange struct {
	Name    string `json:"name"`
	Created bool   `json:"created,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

func (s *Server) addCatalogRoutes(handle routeHandle) {
	handle(http.MethodGet, adminBase+"/console", s.requireAdmin(s.handleConsole))
	handle(http.MethodPut, adminBase+"/upstreams/{name}", s.requireAdmin(s.handlePutUpstream))
	handle(http.MethodDelete, adminBase+"/upstreams/{name}", s.requireAdmin(s.handleDeleteUpstream))
	handle(http.MethodPut, adminBase+"/aliases/{name}", s.requireAdmin(s.handlePutAlias))
	handle(http.MethodDelete, adminBase+"/aliases/{name}", s.requireAdmin(s.handleDeleteAlias))
}

// handleConsole serves GET /api/v1/gateway/console: the console's
// entries that do not apply, and why.
func (s *Server) handleConsole(w http.ResponseWriter, _ *http.Request) {
	c := s.catalog()
	writeJSON(w, http.StatusOK, ConsoleCatalog{Shadowed: c.shadowed, Problem: c.problem})
}

// entryName reads and checks the {name} of a console route.
func entryName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := mux.Vars(r)["name"]
	if !namePattern.MatchString(name) {
		writeError(w, http.StatusBadRequest, errInvalid, "a name is 1 to 64 lower-case letters, digits, '-', '_' or '.'")
		return "", false
	}
	return name, true
}

// change applies one console write: next edits copies of the current
// entries (answering an HTTP status and message to refuse), the result is
// checked whole, written with write, and swapped in. Writes are one at a
// time.
func (s *Server) change(w http.ResponseWriter, edit func(c *catalog, ups map[string]consoleUpstream, als map[string]consoleAlias) (int, string),
	write func(tx *store.Tx) error) bool {
	s.catMu.Lock()
	defer s.catMu.Unlock()
	cur := s.catalog()
	ups, als, err := s.readConsoleEntries()
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: reading the console's entries")
		writeError(w, http.StatusInternalServerError, errInternal, "the console's entries could not be read")
		return false
	}
	if status, msg := edit(cur, ups, als); status != 0 {
		writeError(w, status, errInvalid, msg)
		return false
	}
	next, err := s.buildCatalog(ups, als, cur)
	if err != nil {
		writeError(w, http.StatusBadRequest, errInvalid, trimKeyPrefix(err.Error()))
		return false
	}
	if err := s.st.Update(write); err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: writing a console entry")
		writeError(w, http.StatusInternalServerError, errInternal, "the change could not be stored")
		return false
	}
	s.cat.Store(next)
	return true
}

func (s *Server) handlePutUpstream(w http.ResponseWriter, r *http.Request) {
	name, ok := entryName(w, r)
	if !ok {
		return
	}
	var in UpstreamInput
	if decodeBody(w, r, &in) != 0 {
		return
	}
	in.Credential = strings.TrimSpace(in.Credential)
	key := in.APIKey
	in.APIKey = ""
	if key != "" && in.Credential == "" {
		in.Credential = name
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > MaxConsoleTimeout {
		writeError(w, http.StatusBadRequest, errInvalid, fmt.Sprintf("timeout_seconds is 1 to %d", MaxConsoleTimeout))
		return
	}
	if key != "" {
		if s.opts.Keys == nil {
			writeError(w, http.StatusServiceUnavailable, errInternal, "the gateway has no vault to keep the key in")
			return
		}
		if _, taken := s.cfg.Upstreams[name]; taken {
			writeError(w, http.StatusConflict, errInvalid, "upstream "+name+" is the configuration's; change it there")
			return
		}
	}
	c := adminCaller(r).Identity
	created := false
	rec := consoleUpstream{Name: name, Input: in, SetBy: c, SetAt: time.Now().UTC().Format(time.RFC3339)}
	ok = s.change(w, func(cur *catalog, ups map[string]consoleUpstream, _ map[string]consoleAlias) (int, string) {
		if _, taken := s.cfg.Upstreams[name]; taken {
			return http.StatusConflict, "upstream " + name + " is the configuration's; change it there"
		}
		_, had := ups[name]
		created = !had
		ups[name] = rec
		return 0, ""
	}, func(tx *store.Tx) error {
		return tx.PutJSON(consoleUpstreamPrefix+name, rec)
	})
	if !ok {
		return
	}
	if key != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if err := s.opts.Keys.Import(ctx, in.Credential, key); err != nil {
			s.Logger.WarnE().Str("upstream", name).Str("reason", keyImportReason(err)).Msg("gateway: a console upstream's key was not imported")
			status, msg := http.StatusBadGateway, "the upstream was saved, but its key could not be stored in the vault"
			if errors.Is(err, ErrKeyType) {
				status, msg = http.StatusConflict, "the upstream was saved, but the credential "+in.Credential+" is not an ai_upstream credential; name another"
			}
			writeError(w, status, errInternal, msg)
			return
		}
	}
	s.Logger.InfoE().Str("upstream", name).Str("by", c).Bool("created", created).Bool("key", key != "").Msg("gateway: console upstream saved")
	writeJSON(w, http.StatusOK, CatalogChange{Name: name, Created: created})
}

func (s *Server) handleDeleteUpstream(w http.ResponseWriter, r *http.Request) {
	name, ok := entryName(w, r)
	if !ok {
		return
	}
	deleted := false
	ok = s.change(w, func(cur *catalog, ups map[string]consoleUpstream, als map[string]consoleAlias) (int, string) {
		if _, taken := s.cfg.Upstreams[name]; taken {
			return http.StatusConflict, "upstream " + name + " is the configuration's; remove it there"
		}
		if _, had := ups[name]; !had {
			return 0, ""
		}
		for _, a := range sortedKeys(cur.cfg.Aliases) {
			if cur.cfg.Aliases[a].Upstream == name {
				return http.StatusConflict, "alias " + a + " calls upstream " + name + "; delete or move it first"
			}
		}
		delete(ups, name)
		deleted = true
		return 0, ""
	}, func(tx *store.Tx) error {
		err := tx.Delete(consoleUpstreamPrefix + name)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		return err
	})
	if !ok {
		return
	}
	if deleted {
		s.Logger.InfoE().Str("upstream", name).Str("by", adminCaller(r).Identity).Msg("gateway: console upstream deleted")
	}
	writeJSON(w, http.StatusOK, CatalogChange{Name: name, Deleted: deleted})
}

func (s *Server) handlePutAlias(w http.ResponseWriter, r *http.Request) {
	name, ok := entryName(w, r)
	if !ok {
		return
	}
	var in AliasInput
	if decodeBody(w, r, &in) != 0 {
		return
	}
	c := adminCaller(r).Identity
	created := false
	rec := consoleAlias{Name: name, Input: in, SetBy: c, SetAt: time.Now().UTC().Format(time.RFC3339)}
	ok = s.change(w, func(_ *catalog, _ map[string]consoleUpstream, als map[string]consoleAlias) (int, string) {
		if _, taken := s.cfg.Aliases[name]; taken {
			return http.StatusConflict, "alias " + name + " is the configuration's; change it there"
		}
		_, had := als[name]
		created = !had
		als[name] = rec
		return 0, ""
	}, func(tx *store.Tx) error {
		return tx.PutJSON(consoleAliasPrefix+name, rec)
	})
	if !ok {
		return
	}
	s.Logger.InfoE().Str("alias", name).Str("by", c).Bool("created", created).Msg("gateway: console alias saved")
	writeJSON(w, http.StatusOK, CatalogChange{Name: name, Created: created})
}

func (s *Server) handleDeleteAlias(w http.ResponseWriter, r *http.Request) {
	name, ok := entryName(w, r)
	if !ok {
		return
	}
	deleted := false
	ok = s.change(w, func(_ *catalog, _ map[string]consoleUpstream, als map[string]consoleAlias) (int, string) {
		if _, taken := s.cfg.Aliases[name]; taken {
			return http.StatusConflict, "alias " + name + " is the configuration's; remove it there"
		}
		if _, had := als[name]; !had {
			return 0, ""
		}
		delete(als, name)
		deleted = true
		return 0, ""
	}, func(tx *store.Tx) error {
		err := tx.Delete(consoleAliasPrefix + name)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		return err
	})
	if !ok {
		return
	}
	if deleted {
		s.Logger.InfoE().Str("alias", name).Str("by", adminCaller(r).Identity).Msg("gateway: console alias deleted")
	}
	writeJSON(w, http.StatusOK, CatalogChange{Name: name, Deleted: deleted})
}

// keyImportReason is a failed import's reason for the log: never the
// error, which may name what it was given.
func keyImportReason(err error) string {
	if errors.Is(err, ErrKeyType) {
		return OutcomeKeyType
	}
	return OutcomeVault
}

// LiveConfig is what the gateway calls through now: the configuration's
// upstreams and aliases with the console's, merged (an entry the
// configuration takes hides the console's of its name). For the host's own
// readers in the process: it names credentials and never holds a key. The
// maps and each alias's providers are the caller's own.
func (s *Server) LiveConfig() Config {
	cfg := s.catalog().cfg
	cfg.Upstreams = maps.Clone(cfg.Upstreams)
	cfg.Aliases = maps.Clone(cfg.Aliases)
	for name, a := range cfg.Aliases {
		a.Providers = slices.Clone(a.Providers)
		cfg.Aliases[name] = a
	}
	return cfg
}

// AliasTypes are the aliases the gateway serves now, configured and
// console, with their types: for a host that offers them (the
// assistant's model choice) without a restart.
func (s *Server) AliasTypes() map[string]string {
	c := s.catalog()
	out := make(map[string]string, len(c.cfg.Aliases))
	for name, a := range c.cfg.Aliases {
		out[name] = a.Type
	}
	return out
}

func catalogOperations() []apicontract.Operation {
	name := apicontract.Parameter{Name: "name", In: "path", Required: true, Description: "1 to 64 lower-case letters, digits, '-', '_' or '.'.", Schema: map[string]any{"type": "string"}}
	who := "Administrators of the gateway's account; not with a gateway key. "
	return []apicontract.Operation{
		{
			Method: http.MethodGet, Path: adminBase + "/console", ID: "getGatewayConsole",
			Summary: "Read what of the console's upstreams and aliases does not apply",
			Description: who + "shadowed names the console entries whose names the configuration took after they were added (kept, not applied); " +
				"problem says why no console entry applies, when the configuration changed so that the two together fail the check. Both absent when every console entry applies.",
			ResponseSchema: apicontract.Schema[ConsoleCatalog](),
		},
		{
			Method: http.MethodPut, Path: adminBase + "/upstreams/{name}", ID: "putGatewayUpstream",
			RequestSchema: apicontract.Schema[UpstreamInput](),
			Summary:       "Add or change a console upstream",
			Description: who + "An upstream kept in the gateway's store beside the configuration's, applied at once without a restart. " +
				"A name the configuration has is a 409. The configuration with every console entry is checked whole (400 naming the key). " +
				"api_key, when given, is imported into the vault under credential (the upstream's name when unset) and never stored by the gateway or answered.",
			Parameters:     []apicontract.Parameter{name},
			ResponseSchema: apicontract.Schema[CatalogChange](),
		},
		{
			Method: http.MethodDelete, Path: adminBase + "/upstreams/{name}", ID: "deleteGatewayUpstream",
			Summary: "Delete a console upstream",
			Description: who + "A configured upstream is a 409, and so is one an alias still calls. The vault credential stays. " +
				"deleted is false when there was none.",
			Parameters:     []apicontract.Parameter{name},
			ResponseSchema: apicontract.Schema[CatalogChange](),
		},
		{
			Method: http.MethodPut, Path: adminBase + "/aliases/{name}", ID: "putGatewayAlias",
			RequestSchema: apicontract.Schema[AliasInput](),
			Summary:       "Add or change a console alias",
			Description: who + "An alias kept in the gateway's store beside the configuration's, callable at once. A name the configuration has is a 409. " +
				"The configuration with every console entry is checked whole: its upstream must exist, a fallback be of the same type and data policy (400 naming the key).",
			Parameters:     []apicontract.Parameter{name},
			ResponseSchema: apicontract.Schema[CatalogChange](),
		},
		{
			Method: http.MethodDelete, Path: adminBase + "/aliases/{name}", ID: "deleteGatewayAlias",
			Summary: "Delete a console alias",
			Description: who + "A configured alias is a 409, and so is one another alias names as its fallback (400). Grants that name it keep the name and allow nothing through it. " +
				"deleted is false when there was none.",
			Parameters:     []apicontract.Parameter{name},
			ResponseSchema: apicontract.Schema[CatalogChange](),
		},
	}
}
