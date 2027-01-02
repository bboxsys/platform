package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/budget"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/ai/memory"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/apicontract"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

const (
	// AIMountPrefix is where the assistant's routes live.
	AIMountPrefix = "/api/v1/ai"
	// AIToolPrefix prefixes every tool generated from the admin API.
	AIToolPrefix = "admin_"
	// AIDocumentsPurpose is the rag collection purpose documents are
	// ingested into.
	AIDocumentsPurpose = instance.DocumentsPurpose
	// MCPPath is the MCP endpoint. Clients send the account as the
	// accountID query parameter (the ID middleware reads it there) and the
	// user's bearer in the Authorization header.
	MCPPath = instance.MCPPath
	// AIDirName is the assistant's directory under AIOptions.Dir: its own
	// store at {Dir}/ai/ai.db and its index at {Dir}/ai/index.
	AIDirName = "ai"
	// AIBudgetStoreName is the store of the assistants' budgets (their
	// limits and the ledger of what was spent), under {Dir}/{AIDirName}.
	AIBudgetStoreName = "budget.db"
	// AIBudgetsOptionalKey is the configuration key a host reads
	// AIOptions.BudgetsOptional from. Default false.
	AIBudgetsOptionalKey = "ai.budgets_optional"
)

// aiDeniedRoutes are the routes never offered to the model, as path
// segment prefixes ("*" matches any one segment, a template segment
// included). They cover the assistant itself with its budgets (a model
// that could set one would raise its own caller's limit), credential
// minting (a GET that creates a NATS user and returns its seed), sign-in
// and sign-out, OAuth and OIDC redirects, an agent's configuration (its
// answer carries the new agent's seed and private key), invitations (the
// list and the create answer their tokens, and every route below holds
// one), the account JWT routes, and the unauthenticated bootstrap. Every
// operation tagged aiDeniedTag in the OpenAPI document is denied as
// well.
var aiDeniedRoutes = []string{
	AIMountPrefix,
	MCPPath,
	"/api/v1/servicecredentials",
	"/api/v1/agents/configuration",
	// An agent's own report: no user may send one.
	"/api/v1/agents/me/status",
	// A service process's own report, the same.
	"/api/v1/services/me/status",
	"/api/v1/login",
	"/api/v1/logout",
	"/api/v1/register",
	"/api/v1/users/*/token",
	"/api/v1/users/*/revoke-sessions",
	"/api/v1/oauth",
	"/api/v1/oidc/*/authorize",
	"/api/v1/oidc/*/callback",
	"/api/v1/invitations",
	"/jwt",
	"/serviceendpoints",
	// Telegram link codes and TOTP (docs/TELEGRAM.md).
	"/api/v1/telegram",
	"/api/v1/users/*/totp",
	// API keys: a create answers a secret.
	"/api/v1/apikeys",
	"/api/v1/accounts/me/apikeys",
	"/api/v1/services/*/apikeys",
}

// aiDeniedTag is the OpenAPI tag whose operations are never tools.
const aiDeniedTag = "Auth"

// AIOptions configures StartAI.
type AIOptions struct {
	// Dir is the admin's root directory; the assistant keeps its own store
	// and index under {Dir}/ai (see AIDirName). Required.
	Dir string
	// Providers maps ai.Credential.Provider values to factories. Empty
	// means the instance defaults: anthropic (with Effort and server-side
	// fallbacks), ollama, and openai_compat (with Effort).
	Providers map[string]ai.ProviderFactory
	// Effort is the reasoning effort passed to the default factories when
	// Providers is empty; "" lets each credential's ai_effort tag apply.
	// Ignored when Providers is set (the factory carries it).
	Effort string
	// System overrides the default system prompt when set.
	System string
	// Product names the control plane in the default system prompt and
	// in the All assistant's ("this {Product} control plane"). "" means
	// the console's branding name when the host set one (branding_name),
	// else ai.DefaultProduct.
	Product string
	// Charts tells the model the client draws echarts fenced blocks as
	// charts (the admin SPA's Assistant page does). Ignored when System is
	// set.
	Charts bool
	// MaxTurns bounds the model turns of one run; zero means the loop's
	// default.
	MaxTurns int
	// AllowWrites lets the model run tools that are not read-only (every
	// non-GET API operation). Off by default. The memory tools, which
	// write only to the caller's own notes and facts, are allowed either way.
	// It also governs /mcp: without it the endpoint serves only read-only
	// tools and the memory tools.
	AllowWrites bool
	// AllowWriteTools names write tools, usually of Tools, that the admin
	// assistant may run in a conversation though AllowWrites is off, for a
	// user who may write. A viewer is not offered them, and they are not on
	// /mcp nor given to the All assistant. For the few writes a host's
	// assistant is meant to make.
	AllowWriteTools []string
	// Version is reported in usage heartbeats; empty means the platform
	// module's build version.
	Version string
	// ModelGateway, when set, offers the model gateway's messages and chat
	// aliases to the assistant (and the All assistant), called through
	// the platform's model gateway: alone, and no model credential is read
	// from the vault, or beside the caller's vault model credentials with
	// ModelGateway.OfferCredentials (see instance.ModelGateway).
	// Embedding, rerank and MCP server credentials are the vault's either
	// way. A nil Token means the admin's own: a bearer minted for the
	// AIServiceName service identity of the admin account
	// (AIGatewayIdentity) and renewed before it expires. The host grants
	// that identity every alias offered. Nil calls the model with the
	// caller's vault credential, as before.
	ModelGateway *instance.ModelGateway
	// RemoteGateway, when set, is the model gateway of another deployment
	// (instance.RemoteGateway, from AIRemoteGateway): its ModelGateway()
	// stands for ModelGateway, which must then be nil. The bearer is the
	// gateway key the RemoteGateway holds, never the admin's own identity
	// token. StartAI owns it from then on: it is closed when StartAI
	// fails and when the admin server closes.
	//
	// Its aliases are offered to the callers of the accounts
	// RemoteGateway.Accounts names (AIGatewayAccountsKey): account ids or
	// names, looked up again while it runs; "*" for every account; none
	// for the admin account alone. The All assistant offers the same.
	RemoteGateway *instance.RemoteGateway
	// BudgetsOptional lets the assistant answer without its budgets: when
	// the budget store cannot be opened or read, the failure is logged
	// and no limit is held. Off, the default, the budgets are a condition
	// of answering: a store that cannot be opened leaves the assistant
	// started and every run refused with 503 (ai.ErrLimiterUnavailable),
	// and one that fails later refuses the run it fails for. A host reads
	// it from AIBudgetsOptionalKey.
	BudgetsOptional bool
	// Tools adds tools of the host's own to every run, after the admin
	// API's (a name already taken is skipped and logged): for example a
	// product service's read operations, built with apitool from its
	// OpenAPI document and dispatched with the caller's bearer, so the
	// service applies the caller's own grants. Read-only tools run
	// without approval; others follow AllowWrites and AllowWriteTools. They
	// are offered on /mcp too, the writes only with AllowWrites. Optional.
	Tools func(ctx context.Context, c ai.Caller) ([]ai.Tool, error)
	// Instructions are appended to the system prompt: the host's standing
	// guidance, for example what its tools cover. Optional.
	Instructions []string
	// CacheConversation caches the conversation of each assistant turn
	// beside the system prompt and tools (instance.Options.CacheConversation),
	// with the default factories or the model gateway. Off by default.
	CacheConversation bool

	// budgets and budgetStore are what StartAI opened: one value that the
	// assistant and the All assistant share, and the store it is kept in.
	// Nil when the store could not be opened: BudgetsOptional then says
	// whether the two answer.
	budgets     *budget.Budgets
	budgetStore *store.Store
	// groups answers budgets the groups of a user.
	groups *aiUserGroups
}

// defaultBrandingName is the console's name when the host sets none.
const defaultBrandingName = "Black Box"

// aiProduct is the product the assistants' default prompts name:
// AIOptions.Product, else the host's branding name, else
// ai.DefaultProduct.
func (adminServer *AdminServer) aiProduct(opts AIOptions) string {
	if p := strings.TrimSpace(opts.Product); p != "" {
		return p
	}
	if n := strings.TrimSpace(adminServer.branding.Name); n != "" && n != defaultBrandingName {
		return n
	}
	return ai.DefaultProduct
}

// StartAI hosts the assistant as an ai/instance named AdminNATSService:
// its own store and index under {Dir}/ai, one tool per admin API
// operation dispatched through this server's own handler chain with the
// caller's bearer, credentials from the vault (the model through the
// model gateway instead with AIOptions.ModelGateway), routes under /api/v1/ai,
// and the MCP endpoint at /mcp. Usage goes straight into the AI usage
// store when InitAIUsageStore ran first (the admin is its own collector,
// so it publishes nothing over NATS). It is idempotent.
//
// Sessions and memory notes that an earlier version kept in admin.db are
// moved into the instance store the first time it starts.
//
// Routes are wrapped with the auth the server builds in AddHandlers,
// resolved per request, so StartAI may be called before or after
// AddHandlers (that is, before or after Start). cmd/admin calls it before
// Start so the router is not changed while it serves. The SPA fallback
// (ServeUI) is the router's NotFoundHandler, never a route, so it cannot
// shadow routes registered at any time.
//
// The callers' budgets (ai/budget) are kept in a store of their own,
// {Dir}/ai/budget.db, opened here and closed with the assistant; its
// routes are in ai_budget.go. When it cannot be opened the assistant
// starts all the same, with its status, sessions and history readable, and
// refuses every run with 503 until a start that opens the store; with
// AIOptions.BudgetsOptional it answers and no limit is held. The budget
// routes answer 503 either way.
//
// StartAI owns AIOptions.RemoteGateway from the call on, whatever it
// answers: it is closed when StartAI fails, when the assistant already
// runs (the first call's options stay), and else when the admin server
// closes.
func (adminServer *AdminServer) StartAI(opts AIOptions) error {
	remoteTaken := false
	defer func() {
		if opts.RemoteGateway != nil && !remoteTaken {
			opts.RemoteGateway.Close()
		}
	}()
	if adminServer.Srv == nil || adminServer.Srv.Handler == nil {
		return errors.New("ai: admin server has no handler")
	}
	if opts.Dir == "" {
		return errors.New("ai: Dir is required")
	}
	adminServer.aiMu.Lock()
	defer adminServer.aiMu.Unlock()
	if adminServer.ai != nil {
		// The running assistant keeps its own gateway, also when the host
		// passes that same one again.
		remoteTaken = opts.RemoteGateway == adminServer.aiOpts.RemoteGateway
		return nil
	}
	if opts.RemoteGateway != nil {
		if opts.ModelGateway != nil {
			return errors.New("ai: AIOptions.RemoteGateway and AIOptions.ModelGateway are both set; set one")
		}
		// Its Token is the gateway key: the admin's own identity token means
		// nothing to another deployment's gateway and is never sent there.
		opts.ModelGateway = opts.RemoteGateway.ModelGateway()
		opts.ModelGateway.Accounts = adminServer.aiGatewayAccountsPredicate(opts.RemoteGateway.Accounts())
	} else if opts.ModelGateway != nil {
		mg := *opts.ModelGateway
		if mg.Token == nil {
			mg.Token = adminServer.aiGatewayToken
		}
		opts.ModelGateway = &mg
	}

	include, err := aiToolFilter(openapiSpec)
	if err != nil {
		return fmt.Errorf("ai: api tools: %w", err)
	}
	opts.groups = newAIUserGroups(adminServer.st)
	opts.budgets, opts.budgetStore = adminServer.openAIBudgets(opts.Dir, opts.BudgetsOptional, opts.groups)
	started := false
	defer func() {
		if !started {
			adminServer.closeAIBudgetStore(opts.budgetStore)
		}
	}()
	var local usage.Local
	if us := adminServer.aiUsageStore; us != nil {
		local = us
	}
	inst, err := instance.New(instance.Options{
		Name:        AdminNATSService,
		Dir:         filepath.Join(opts.Dir, AIDirName),
		Credentials: NewAICredentialResolver(adminServer.st),
		Providers:   opts.Providers,
		Effort:      opts.Effort,
		System:      opts.System,
		Product:     adminServer.aiProduct(opts),
		// The assistant's provider caches the conversation when asked.
		CacheConversation: opts.CacheConversation,
		Charts:            opts.Charts,
		MaxTurns:          opts.MaxTurns,
		AllowWrites:       opts.AllowWrites,
		AllowWriteTools:   opts.AllowWriteTools,
		OpenAPI:           openapiSpec,
		Handler:           adminServer.Srv.Handler,
		ToolPrefix:        AIToolPrefix,
		// Credential minting, sign-in flows, the assistant's own routes,
		// and the MCP endpoint are never offered to the model, as tools or
		// through api_request.
		ToolFilter: include,
		// Oversized or repeatedly failing reads are answered with the
		// admin API's own paging and filters (apitool.Bounded).
		ToolGuidance: aiToolGuidance,
		Local:        local,
		Version:      opts.Version,
		ModelGateway: opts.ModelGateway,
		Budgets:      opts.budgets,
		// With no budgets, because their store could not be opened, this
		// refuses every run.
		BudgetsRequired: !opts.BudgetsOptional,
		Tools:           opts.Tools,
		Instructions:    opts.Instructions,
		Logger:          adminServer.Logger,
	})
	if err != nil {
		return fmt.Errorf("ai: %w", err)
	}
	if n, err := migrateAIRecords(adminServer.st.Store, inst.Store()); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("ai: moving sessions and notes out of admin.db failed")
	} else if n > 0 {
		adminServer.Logger.InfoE().Int("records", n).Msg("ai: moved sessions and notes from admin.db to the assistant store")
	}
	adminServer.ai = inst
	adminServer.aiOpts = opts
	remoteTaken, started = true, true

	adminAccountID := adminServer.AdminAccountID()
	// A conversation is open to a viewer: BearerViewer. Each tool call
	// that reaches the API goes through its route with the caller's bearer,
	// where a viewer's write is refused.
	bearer := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { adminServer.auth.BearerViewer(h)(w, r) }
	}
	requireAdmin := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { adminServer.auth.RequireAdmin(adminAccountID, h)(w, r) }
	}
	inst.Mount(adminServer.Router, AIMountPrefix, bearer, requireAdmin)
	// requireAdmin lets an administrator of any account through; the
	// limits are a super administrator's alone.
	adminServer.mountAIBudgets(bearer, func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			adminServer.auth.RequireSuperAdmin(adminAccountID, h)(w, r)
		}
	})

	adminServer.Logger.InfoE().Int("apiTools", len(inst.APITools())).Str("effort", opts.Effort).Bool("allowWrites", opts.AllowWrites).Bool("usageLocal", local != nil).Bool("modelGateway", opts.ModelGateway != nil).Bool("budgets", opts.budgets != nil).Bool("budgetsOptional", opts.BudgetsOptional).Msg("ai: assistant started")
	if opts.RemoteGateway != nil {
		host := ""
		if u, err := url.Parse(opts.ModelGateway.URL); err == nil {
			host = u.Host
		}
		adminServer.Logger.InfoE().Str("gateway", host).Msg("ai: the assistant uses a remote model gateway")
	}
	// A gateway mounted first, with services already registered, gets its
	// All assistant now; one mounted later starts it on registration.
	if g := adminServer.AssistantGateway(); g != nil {
		if err := g.ensureAll(inst, opts); err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("ai: starting the All assistant")
		}
	}
	return nil
}

// aiStarted returns the hosted assistant and the options it was started
// with, or nil before StartAI.
func (adminServer *AdminServer) aiStarted() (*instance.Instance, AIOptions) {
	adminServer.aiMu.Lock()
	defer adminServer.aiMu.Unlock()
	return adminServer.ai, adminServer.aiOpts
}

// AIAllStore returns the All assistant's own store (for store metrics), or
// nil while it does not exist: before StartAI, without a mounted gateway,
// or until the first service assistant is registered.
func (adminServer *AdminServer) AIAllStore() *store.Store {
	if g := adminServer.AssistantGateway(); g != nil {
		return g.AllStore()
	}
	return nil
}

// AI returns the hosted assistant's service, or nil before StartAI.
func (adminServer *AdminServer) AI() *ai.Service {
	if inst := adminServer.AIInstance(); inst != nil {
		return inst.Service()
	}
	return nil
}

// AIInstance returns the hosted assistant, or nil before StartAI.
func (adminServer *AdminServer) AIInstance() *instance.Instance {
	adminServer.aiMu.Lock()
	defer adminServer.aiMu.Unlock()
	return adminServer.ai
}

// AIStore returns the assistant's own store (for store metrics), or nil
// before StartAI.
func (adminServer *AdminServer) AIStore() *store.Store {
	if inst := adminServer.AIInstance(); inst != nil {
		return inst.Store()
	}
	return nil
}

// AIBudgets returns the budgets the assistant and the All assistant share,
// or nil when there are none: before StartAI, after Close, or when their
// store could not be opened.
func (adminServer *AdminServer) AIBudgets() *budget.Budgets {
	adminServer.aiMu.Lock()
	defer adminServer.aiMu.Unlock()
	return adminServer.aiOpts.budgets
}

// AIBudgetStore returns the store of the budgets (for store metrics), or
// nil when there is none (see AIBudgets).
func (adminServer *AdminServer) AIBudgetStore() *store.Store {
	adminServer.aiMu.Lock()
	defer adminServer.aiMu.Unlock()
	return adminServer.aiOpts.budgetStore
}

// openAIBudgets opens the budgets kept under dir. A failure is logged and
// answers nil for both: the assistant then refuses every run, or, with
// optional (AIOptions.BudgetsOptional), answers with no limit held. groups
// answers the budgets a user's groups.
func (adminServer *AdminServer) openAIBudgets(dir string, optional bool, groups *aiUserGroups) (*budget.Budgets, *store.Store) {
	location := filepath.Join(dir, AIDirName, AIBudgetStoreName)
	failed := func(err error) (*budget.Budgets, *store.Store) {
		msg := "ai: the budget store cannot be opened; the assistant refuses every run until a restart opens it (" + AIBudgetsOptionalKey + " = true runs it without budgets)"
		if optional {
			msg = "ai: the budget store cannot be opened; the assistant runs without budgets and no spending limit is held (" + AIBudgetsOptionalKey + " is set)"
		}
		adminServer.Logger.ErrorE().Err(err).Str("location", location).Msg(msg)
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(location), 0o700); err != nil {
		return failed(err)
	}
	st, err := store.NewStore(&store.Options{
		Location:    location,
		Application: "ai",
		Component:   "ai_budget_store",
		SyncWrites:  true, // what was spent survives the machine stopping
	})
	if err != nil {
		return failed(err)
	}
	b, err := budget.New(budget.Options{Store: st, Logger: adminServer.Logger, Groups: groups.of})
	if err != nil {
		adminServer.closeAIBudgetStore(st)
		return failed(err)
	}
	return b, st
}

func (adminServer *AdminServer) closeAIBudgetStore(st *store.Store) {
	if st == nil {
		return
	}
	if err := st.Close(); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("error closing ai budget store")
	}
}

// aiDropTimeout is how long a deletion waits for the account's runs to end.
const aiDropTimeout = 20 * time.Second

// removeAIAccount deletes what the assistant of this process keeps of an
// account. Without one there is nothing to delete.
func (adminServer *AdminServer) removeAIAccount(ctx context.Context, accountID string) error {
	adminServer.aiMu.Lock()
	inst := adminServer.ai
	adminServer.aiMu.Unlock()
	if inst == nil {
		return nil
	}
	// It ends whether or not who asked still waits.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), aiDropTimeout)
	defer cancel()
	return inst.RemoveAccount(ctx, accountID)
}

func (adminServer *AdminServer) closeAI() {
	adminServer.aiMu.Lock()
	inst, remote := adminServer.ai, adminServer.aiOpts.RemoteGateway
	budgetStore := adminServer.aiOpts.budgetStore
	adminServer.aiOpts.budgets, adminServer.aiOpts.budgetStore = nil, nil
	adminServer.aiMu.Unlock()
	if remote != nil {
		remote.Close()
	}
	if inst != nil {
		if err := inst.Close(); err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("error closing ai instance")
		}
	}
	// After the assistant, and after the All assistant, which
	// closeAssistantGateway closed: both charge their runs to it.
	adminServer.closeAIBudgetStore(budgetStore)
	adminServer.closeAISession()
}

// aiRecordPrefixes are the scoped prefixes ({accountID}:{prefix}:...) of
// the assistant records an earlier version kept in admin.db.
var aiRecordPrefixes = map[string]bool{ai.SessionPrefix: true, memory.NotesPrefix: true}

// migrateAIRecords moves every session and memory note from the admin
// store into the instance store, keeping keys, values, and expiry. It is a
// no-op once admin.db holds none.
func migrateAIRecords(from, to *store.Store) (int, error) {
	type kv struct {
		key, val  []byte
		expiresAt uint64
	}
	var found []kv
	err := from.DB.View(func(txn *badger.Txn) error {
		it := txn.NewIterator(badger.DefaultIteratorOptions)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			parts := strings.SplitN(string(item.Key()), ":", 3)
			if len(parts) < 3 || !aiRecordPrefixes[parts[1]] {
				continue
			}
			val, err := item.ValueCopy(nil)
			if err != nil {
				return err
			}
			found = append(found, kv{key: item.KeyCopy(nil), val: val, expiresAt: item.ExpiresAt()})
		}
		return nil
	})
	if err != nil || len(found) == 0 {
		return 0, err
	}
	wb := to.DB.NewWriteBatch()
	for _, r := range found {
		e := badger.NewEntry(r.key, r.val)
		e.ExpiresAt = r.expiresAt
		if err := wb.SetEntry(e); err != nil {
			wb.Cancel()
			return 0, err
		}
	}
	if err := wb.Flush(); err != nil {
		return 0, err
	}
	keys := make([][]byte, 0, len(found))
	for _, r := range found {
		keys = append(keys, r.key)
	}
	if err := from.DeleteKeys(keys); err != nil {
		return len(found), fmt.Errorf("copied but not deleted: %w", err)
	}
	return len(found), nil
}

// aiToolGuidance names, for a request path, the way to narrow an admin
// read that overflowed the tool budget or keeps failing: the list routes
// page with limit and offset (writeList), and the rolling stores filter.
func aiToolGuidance(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/v1/logs"):
		return "Narrow the query with level, service, host, search, since or until, and page with limit and offset. GET /api/v1/logs/count and /api/v1/logs/summary answer counts without entries."
	case strings.HasPrefix(path, "/api/v1/metrics/stores/history"):
		return "Narrow with store_name or service and page with limit and offset. GET /api/v1/metrics/stores answers the current values without history."
	case strings.HasPrefix(path, "/api/v1/ai/usage/runs"):
		return "Filter by instance, host, account_id or model, and page with limit and offset. GET /api/v1/ai/usage/summary answers totals without runs."
	}
	return "Page the list with limit (at most " + strconv.Itoa(apicontract.MaxPageLimit) + ") and offset; the page object carries total, and next_offset while has_more is true. GET /api/v1/accounts/stats answers per-account counts without rows."
}

// aiToolFilter returns the Include filter for the admin API tools: it
// rejects every route in aiDeniedRoutes and every operation the document
// tags aiDeniedTag. It accepts a path template or a concrete path, since
// the request tool calls it with the latter.
func aiToolFilter(spec []byte) (func(method, path string) bool, error) {
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, fmt.Errorf("parse OpenAPI document: %w", err)
	}
	type tagged struct{ method, path string }
	var byTag []tagged
	for p, item := range doc.Paths {
		for m, raw := range item {
			var op struct {
				Tags []string `json:"tags"`
			}
			if json.Unmarshal(raw, &op) != nil {
				continue
			}
			for _, tag := range op.Tags {
				if tag == aiDeniedTag {
					byTag = append(byTag, tagged{strings.ToUpper(m), p})
				}
			}
		}
	}
	return func(method, path string) bool {
		for _, prefix := range aiDeniedRoutes {
			if instance.PathHasPrefix(path, prefix) {
				return false
			}
		}
		for _, t := range byTag {
			if t.method == method && instance.PathMatches(path, t.path) {
				return false
			}
		}
		return true
	}, nil
}
