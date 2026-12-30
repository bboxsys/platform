package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/apicontract"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/nats-io/nats.go"
)

const (
	// ServiceName is the gateway's component name, its NATS API service
	// (api.gateway_server.{METHOD}.{resource}) and the usage records'
	// service.
	ServiceName = "gateway_server"
	// EndpointKind is the service endpoint kind a host publishes the
	// gateway under; the admin console proxies to it.
	EndpointKind = "model_gateway"
	// UsageInstance is the usage instance name of every gateway.
	UsageInstance = "gateway"

	// MaxRequestBytes bounds a request body.
	MaxRequestBytes = 8 << 20
	// MaxInputs bounds the texts of one embeddings call.
	MaxInputs = 1000
	// MaxDocuments bounds the documents of one rerank call.
	MaxDocuments = 1000

	// storeBlockCacheSize is the block cache of the gateway's store
	// (Badger's default is 256 MiB).
	storeBlockCacheSize = 16 << 20
)

// AccountHeader is the header the platform's ID middleware reads the
// request's account from.
const AccountHeader = "X-Blackbox-AccountID"

// KeyVault holds the upstreams' API keys. The process that hosts the admin
// store implements it (admin.NewGatewayKeyVault): only it may unseal a
// vault credential.
type KeyVault interface {
	// Key returns the API key stored under name. It returns an error
	// wrapping ErrNoKey when there is none, and one wrapping ErrKeyType
	// when a credential of that name is not an upstream key. The error
	// never carries the key.
	Key(ctx context.Context, name string) (string, error)
	// Import stores value under name: it creates the credential when
	// absent and replaces its value when it differs. It refuses, with an
	// error wrapping ErrKeyType, a name taken by another kind of
	// credential. The error never carries the value.
	Import(ctx context.Context, name, value string) error
}

var (
	// ErrNoKey is wrapped by KeyVault errors for a credential that is not
	// there or holds no key.
	ErrNoKey = errors.New("gateway: no key stored under that credential")
	// ErrKeyType is wrapped by KeyVault errors for a credential of another
	// resource type.
	ErrKeyType = errors.New("gateway: the credential is not an ai_upstream credential")
	// ErrKeysUnavailable is wrapped by KeyVault errors when the vault does
	// not answer now: nothing is known of the key, and the call is a 503.
	ErrKeysUnavailable = errors.New("gateway: the upstreams' keys cannot be read now")
)

// IdentityStore tells users from agents and services and knows the
// accounts. *admin.Store (the root admin package) satisfies it.
type IdentityStore interface {
	// GetUserByPublicKey finds a user, an agent or a service by its NATS
	// public key; an agent or a service comes back without an email. One
	// not on record is an empty user or badger.ErrKeyNotFound, and below
	// badger.ErrKeyNotFound or admin.ErrNoAccount; any other error is a
	// store that did not answer.
	GetUserByPublicKey(accountID, publicKey string) (*user.User, error)
	// GetAccountByID returns an account; TrustAllAccounts uses it.
	GetAccountByID(id string) (user.Account, error)
}

// Options configure NewServer.
type Options struct {
	// Server are the HTTPS server's options: port, TLS, messenger and
	// NATSAPI. Component should be ServiceName, which is also the NATS
	// API service name. Required.
	Server *server.ServerOptions
	// Config is the gateway section, from ParseConfig. NewServer
	// validates it.
	Config Config
	// AdminAccountID is the gateway's own account, normally the admin
	// account: its tokens are trusted, its administrators manage grants.
	AdminAccountID string
	// IdentityStore tells users, agents and services apart. Nil keys every
	// caller by its public key, and then no caller is an administrator.
	IdentityStore IdentityStore
	// TrustedKeys are the account public keys whose tokens are accepted,
	// besides AdminAccountID and Server.TrustedAccounts.
	TrustedKeys []string
	// TrustAllAccounts accepts tokens from every account IdentityStore
	// knows, including accounts created after the start.
	TrustAllAccounts bool
	// RequireBoundTokens refuses a user's sign-in token that is good at
	// every service (admin.AuthConfig.RequireBound): a host whose gateway is
	// a process apart sets it once every client sends one made for the
	// gateway. A token made for the gateway names EndpointKind as its
	// audience and is taken with or without it; gateway keys, API keys and
	// the tokens of agents and services are too. UnboundToken, when set, is
	// told of each user's token that was not made for the gateway.
	RequireBoundTokens bool
	UnboundToken       func()
	// StorePath is the gateway's Badger store: stored grants, keys,
	// spend, each upstream's last call and usage records. Required.
	StorePath string
	// Keys resolves and imports the upstreams' API keys. Nil means no
	// upstream that needs a key can be called.
	Keys KeyVault
	// Grants are static grants from the host's configuration: identity
	// to aliases ("*" for all). They are shown read-only and never stored.
	Grants map[string][]string
	// GrantBudgets are the budgets of static grants, by identity. An
	// identity's stored grant's budget comes first, then this one, then
	// the configuration's default; one here replaces the default as a
	// whole (budget_source "static"). Its amounts are checked as Budget's;
	// MaxInFlight is not read.
	GrantBudgets map[string]Budget
	// UsagePublisher sends usage records and heartbeats over NATS,
	// normally the host's messenger client. Optional; a typed nil is
	// ignored.
	UsagePublisher usage.Publisher
	// UsageLocal receives usage records in process, the admin's
	// AIUsageStore when the admin shares the process. Optional.
	UsageLocal usage.Local
	// HTTPClient sends the upstream calls; nil means a client per upstream
	// with the system roots. Each call is bounded by its upstream's
	// timeout either way. An upstream over NATS never uses it: its calls
	// go through natsapi on the server's messenger connection.
	HTTPClient *http.Client
	// ReconnectForever keeps the gateway's own NATS connection trying for as
	// long as the gateway is open
	// (server.ServerOptions.MessengerReconnectForever, which it sets), for a
	// controller in another process. Without it the connection closes for
	// good after ten minutes without the controller, and with it the NATS
	// API and every upstream over NATS. Close ends the tries.
	ReconnectForever bool
	// NATSTransport, when set, wraps the transport of every upstream
	// reached over NATS: it is given the gateway's natsapi transport and
	// answers the one the upstream's calls go through. A host signs its
	// requests there, for a service that takes its own callers alone.
	// The request's URL is nats://{service}/api/v1/..., its host the
	// service. It must hand every request on to next or answer it
	// itself, and close the body of one it does not hand on.
	NATSTransport func(next http.RoundTripper) http.RoundTripper
}

// Server is the model gateway: a platform HTTPS service, optionally served
// over NATS as ServiceName, in front of the configured upstreams.
type Server struct {
	*server.Server

	opts     Options
	cfg      Config
	st       *store.Store
	rec      *usage.Recorder
	auth     *admin.Auth
	contract *apicontract.Contract
	// cat is the upstreams and aliases calls go through: the
	// configuration's and the console's (catalog.go), swapped whole by a
	// console write under catMu. cfg stays the configuration as given.
	cat    atomic.Pointer[catalog]
	catMu  sync.Mutex
	static map[string][]string
	// staticBudgets are Options.GrantBudgets, cleaned.
	staticBudgets map[string]Budget
	// overrides are the budget overrides set from the console
	// (overrides.go), read at the start.
	overrides budgetOverrides
	// inflight bounds each identity's calls in flight (order.go).
	inflight *inflight
	// spend holds the spend counters a charge changed until the
	// recorder's writer commits them (spend.go).
	spend spendCounters
	// rates are the highest reported costs per token, by alias
	// (estimate.go).
	rates aliasRates

	mu      sync.Mutex
	ready   bool
	closed  bool
	trustMu sync.Mutex

	// putLastState writes an upstream's last-call record
	// (writeLastState; tests count or fail the writes here). stateClosed
	// stops the writes once Close has flushed them.
	putLastState func(name string, rec lastState) error
	stateMu      sync.RWMutex
	stateClosed  bool

	// now is the clock SigV4 signs with; tests fix it.
	now func() time.Time

	// hostRoutes and hostPaths are what HandleCaller registered, by method
	// and path and by path (hostroutes.go).
	hostRoutes, hostPaths map[string]bool
}

// NewServer validates the configuration, opens the store, builds the
// server and its routes, and imports the credential files into the vault.
// A missing key or an unreadable credential file does not fail it: the
// upstream answers 503 until a key is there.
func NewServer(o Options) (_ *Server, failed error) {
	if o.Server == nil {
		return nil, errors.New("gateway: server options are required")
	}
	if o.StorePath == "" {
		return nil, errors.New("gateway: StorePath is required")
	}
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	staticBudgets, err := cleanStaticBudgets(o.GrantBudgets)
	if err != nil {
		return nil, err
	}
	if o.Server.Component == "" {
		o.Server.Component = ServiceName
	}
	if isNil(o.UsagePublisher) {
		o.UsagePublisher = nil
	}
	if isNil(o.UsageLocal) {
		o.UsageLocal = nil
	}
	if isNil(o.IdentityStore) {
		o.IdentityStore = nil
	}
	if isNil(o.Keys) {
		o.Keys = nil
	}
	if o.ReconnectForever {
		o.Server.MessengerReconnectForever = true
	}
	base, err := server.NewServer(o.Server)
	if err != nil {
		return nil, err
	}
	// A gateway that is not made leaves no connection behind.
	defer func() {
		if mc := base.MessengerClient; failed != nil && mc != nil && mc.Client != nil {
			mc.Close()
		}
	}()
	st, err := store.NewStore(&store.Options{
		Location:    o.StorePath,
		Application: o.Server.Application,
		Component:   "gateway_store",
		// Grants, keys and spend are the truth: a commit returns once it is
		// on disk.
		SyncWrites: true,
		// The store is read by key but for the usage records, which a
		// count or a page walks once: a small block cache keeps such a
		// walk from filling the heap with them.
		BlockCacheSize: storeBlockCacheSize,
	})
	if err != nil {
		return nil, err
	}
	rec, err := usage.NewRecorder(usage.RecorderOptions{
		Instance: UsageInstance,
		Service:  ServiceName,
		Store:    st,
		// The month counters (balance.go) are seeded once from the month's
		// records; the records are kept 35 days.
		Retention: 35 * 24 * time.Hour,
		Publisher: o.UsagePublisher,
		Local:     o.UsageLocal,
		Logger:    base.Logger,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	s := &Server{
		Server:        base,
		opts:          o,
		cfg:           o.Config,
		st:            st,
		rec:           rec,
		static:        normalizeStatic(o.Grants),
		staticBudgets: staticBudgets,
		inflight:      newInflight(o.Config.Budget.InFlight()),
	}
	s.putLastState = s.writeLastState
	s.now = time.Now
	if err := s.loadOverrides(); err != nil {
		_ = rec.Close()
		_ = st.Close()
		return nil, fmt.Errorf("gateway: reading the budget overrides: %w", err)
	}
	if err := s.seedUpstreamSpend(time.Now()); err != nil {
		// The estimates read the counters written from now on; the seed is
		// tried again at the next start.
		s.Logger.ErrorE().Err(err).Msg("gateway: seeding the upstream month counters")
	}
	if err := s.loadCatalog(); err != nil {
		_ = rec.Close()
		_ = st.Close()
		return nil, fmt.Errorf("gateway: reading the console's upstreams and aliases: %w", err)
	}
	s.warnUnpriced()
	s.attachLastState()
	s.addRoutes()
	cat := s.catalog()
	for _, name := range sortedKeys(cat.upstreams) {
		up := cat.upstreams[name]
		if up.file != nil {
			s.syncKeyFile(context.Background(), up, true)
		}
	}
	return s, nil
}

// warnUnpriced logs one warning naming the aliases whose calls count
// nothing against a budget (Config.UnpricedAliases), if any.
func (s *Server) warnUnpriced() {
	if unpriced := s.catalog().cfg.UnpricedAliases(); len(unpriced) > 0 {
		s.Logger.WarnE().Strs("aliases", unpriced).Msg("gateway: aliases without prices whose upstream reports no cost: their calls count nothing against a budget")
	}
}

// natsConn is the gateway's own NATS connection, the messenger's, which
// the upstreams over NATS use; nil without one.
func (s *Server) natsConn() *nats.Conn {
	mc := s.MessengerClient
	if mc == nil || mc.Client == nil {
		return nil
	}
	return mc.Client.Conn
}

// Start starts the usage heartbeat, marks the server ready and serves
// HTTPS (and the NATS API when the options ask for it) until Close.
func (s *Server) Start() {
	s.rec.Start()
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	cat := s.catalog()
	s.Logger.InfoE().Int("upstreams", len(cat.cfg.Upstreams)).Int("aliases", len(cat.cfg.Aliases)).Int("console", len(cat.consoleUpstreams)+len(cat.consoleAliases)).Msg("gateway: started")
	s.Serve()
}

// Ready reports whether Start has run.
func (s *Server) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// Close stops serving, sends the last usage heartbeat, writes what is
// pending of each upstream's last call, closes the messenger connection
// and closes the store. It is idempotent.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.ready = false
	s.mu.Unlock()
	s.Stop()
	if err := s.Srv.Close(); err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: closing the server")
	}
	_ = s.rec.Close()
	s.flushLastState()
	// The messenger connection is the gateway's own: closed here, after the
	// last heartbeat, so a restart of the services leaves none behind.
	if s.MessengerClient != nil && s.MessengerClient.Client != nil {
		s.MessengerClient.Close()
	}
	if err := s.st.Close(); err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: closing the store")
	}
}

// Store is the gateway's store (grants, keys, spend, last calls and usage
// records), for the host's
// backup and store metrics.
func (s *Server) Store() *store.Store { return s.st }

// Recorder is the gateway's usage recorder.
func (s *Server) Recorder() *usage.Recorder { return s.rec }

// addRoutes installs the middleware and the routes. The credentials
// middleware and the ID middleware run before any Bearer wrapper.
func (s *Server) addRoutes() {
	trusted := []string{}
	seen := map[string]bool{}
	for _, k := range append(append(append([]string{}, s.opts.TrustedKeys...), s.opts.Server.TrustedAccounts...), s.opts.AdminAccountID) {
		if k != "" && !seen[k] {
			seen[k] = true
			trusted = append(trusted, k)
		}
	}
	ac := admin.AuthConfig{Logger: s.Logger, TrustedAccounts: trusted,
		Audience: EndpointKind, RequireBound: s.opts.RequireBoundTokens, Unbound: s.opts.UnboundToken}
	if s.opts.IdentityStore != nil {
		// The bearer check asks the identity store: a token of an identity
		// that is not on record, or issued before its not-before, is refused.
		ac.Identities = s.opts.IdentityStore
	}
	s.auth = admin.NewAuth(ac)
	s.contract = newContract()

	s.Router.Use(s.credentialsMiddleware)
	id := admin.NewID(admin.IDConfig{Logger: s.Logger})
	s.Router.Use(id.Middleware)

	var handle routeHandle = func(method, path string, h http.HandlerFunc) {
		s.Router.HandleFunc(path, s.authenticate(s.contract.Wrap(method, path, h))).Methods(method)
	}
	for _, prefix := range modelPrefixes {
		handle(http.MethodPost, prefix+"/embeddings", s.handleEmbeddings)
		handle(http.MethodPost, prefix+"/rerank", s.handleRerank)
		handle(http.MethodGet, prefix+"/models", s.handleModels)
		handle(http.MethodPost, prefix+"/chat/completions", s.handleChat)
		handle(http.MethodPost, prefix+"/messages", s.handleMessages)
		handle(http.MethodPost, prefix+"/messages/count_tokens", s.handleCountTokens)
	}
	handle(http.MethodGet, adminBase+"/upstreams", s.requireAdminOr(admin.CapabilityGatewayRead, s.handleUpstreams))
	handle(http.MethodGet, adminBase+"/aliases", s.requireAdminOr(admin.CapabilityGatewayRead, s.handleAliases))
	handle(http.MethodGet, adminBase+"/grants", s.requireAdmin(s.handleGrants))
	handle(http.MethodPut, adminBase+"/grants/{identity}", s.requireAdmin(s.handlePutGrant))
	handle(http.MethodDelete, adminBase+"/grants/{identity}", s.requireAdmin(s.handleDeleteGrant))
	s.addManagedRoutes(handle)
	s.addKeyRoutes(handle)
	s.addBudgetRoutes(handle)
	s.addOverrideRoutes(handle)
	s.addCatalogRoutes(handle)
	s.ServeOpenAPI(s.contract.Document())
}

// routeHandle registers one route behind authentication and the contract.
type routeHandle func(method, path string, h http.HandlerFunc)

// authenticate lets a request through with a gateway key (keys.go) or a
// platform token (Auth.BearerViewer). A gateway key is recognised by its
// prefix; one that is unknown, revoked or expired answers 401, and one whose
// holder cannot be told now 503.
func (s *Server) authenticate(h http.HandlerFunc) http.HandlerFunc {
	// BearerViewer: a model call is a POST that writes nothing of the
	// account's, and the grant decides who may make it, a viewer included.
	bearer := s.auth.BearerViewer(h)
	return func(w http.ResponseWriter, r *http.Request) {
		token := admin.BearerCredential(r.Header.Get("Authorization"))
		if !IsGatewayKey(token) {
			bearer(w, r)
			return
		}
		c, ok, away := s.keyCaller(r.Context(), token)
		if away {
			writeCallerUnavailable(w)
			return
		}
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r.WithContext(withCaller(r.Context(), c)))
	}
}

// modelPrefixes are where the model routes are served: /v1 for
// OpenAI-style clients, /api/v1 for callers over NATS (natsapi bridges
// /api/ paths only).
var modelPrefixes = []string{"/v1", "/api/v1"}

// adminBase is the prefix of the administrators' views.
const adminBase = "/api/v1/gateway"

// credentialsMiddleware lets OpenAI- and Anthropic-style clients
// authenticate as they do elsewhere. A key in x-api-key stands for the
// bearer when there is no Authorization header. Without an
// X-Blackbox-AccountID header (or ?accountID=), the account is the
// token's issuer: Bearer then still checks that the account is trusted
// and validates the token against it. With TrustAllAccounts, an account
// the identity store knows is trusted on its first request.
func (s *Server) credentialsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloned := false
		clone := func() {
			if !cloned {
				r = r.Clone(r.Context())
				cloned = true
			}
		}
		if r.Header.Get("Authorization") == "" {
			if key := strings.TrimSpace(r.Header.Get("X-Api-Key")); key != "" {
				clone()
				r.Header.Set("Authorization", "Bearer "+key)
			}
		}
		account := r.Header.Get(AccountHeader)
		if account == "" {
			account = r.URL.Query().Get("accountID")
		}
		if account == "" {
			token := admin.BearerCredential(r.Header.Get("Authorization"))
			if admin.IsAPIKey(token) {
				// The key names its account; the bearer check resolves it
				// again and takes it only in a trusted account.
				if s.opts.TrustAllAccounts {
					k, ok, err := s.lookupAPIKey(r, token)
					if errors.Is(err, admin.ErrIdentitiesUnavailable) {
						writeCallerUnavailable(w)
						return
					}
					if ok {
						account = k.AccountID
					}
				}
			} else if token != "" {
				if claims, err := user.DecodeUserClaims(token); err == nil && claims.Issuer != "" {
					account = claims.Issuer
					clone()
					r.Header.Set(AccountHeader, account)
				}
			}
		}
		if err := s.trustAccount(account); errors.Is(err, admin.ErrIdentitiesUnavailable) {
			writeCallerUnavailable(w)
			return
		} // an account not trusted is refused by the bearer check
		next.ServeHTTP(w, r)
	})
}

// lookupAPIKey resolves the API key of a request with the identity store. An error says
// nothing of the key; without a store that knows keys there is none.
func (s *Server) lookupAPIKey(r *http.Request, token string) (admin.APIKey, bool, error) {
	switch keys := s.opts.IdentityStore.(type) {
	case admin.KeyResolver:
		return admin.ResolveRequestAPIKey(keys, r, token)
	case admin.KeyReader:
		return keys.ReadAPIKey(token)
	case admin.KeyLookup:
		k, ok := keys.LookupAPIKey(token)
		return k, ok, nil
	}
	return admin.APIKey{}, false, nil
}

// trustAccount adds an account the identity store knows to the trusted
// accounts, when TrustAllAccounts is on. It answers an error when the
// store could not be asked, which says nothing about the account.
func (s *Server) trustAccount(account string) error {
	if account == "" || !s.opts.TrustAllAccounts || s.opts.IdentityStore == nil || s.auth.IsPublicKeyTrusted(account) {
		return nil
	}
	s.trustMu.Lock()
	defer s.trustMu.Unlock()
	if s.auth.IsPublicKeyTrusted(account) {
		return nil
	}
	a, err := s.opts.IdentityStore.GetAccountByID(account)
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) && !errors.Is(err, admin.ErrNoAccount) {
		return err
	}
	if err == nil && a.ID == account {
		s.auth.AddTrustedAccount(account)
	}
	return nil
}

// normalizeStatic copies the static grants with each alias list sorted and
// without repeats.
func normalizeStatic(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for identity, aliases := range in {
		if identity == "" {
			continue
		}
		out[identity] = cleanAliases(aliases)
	}
	return out
}

// cleanStaticBudgets checks Options.GrantBudgets and writes their amounts
// in FormatUSD's form. Its errors name the key, never an identity or an
// amount.
func cleanStaticBudgets(in map[string]Budget) (map[string]Budget, error) {
	out := make(map[string]Budget, len(in))
	for identity, b := range in {
		if !validIdentity(identity) {
			return nil, errors.New("gateway: GrantBudgets names an identity that is not valid")
		}
		c, field, err := cleanBudget(&b)
		if err != nil {
			return nil, fmt.Errorf("gateway: GrantBudgets: %s %w", field, err)
		}
		out[identity] = *c
	}
	return out, nil
}

func cleanAliases(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, a := range in {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// isNil reports whether v is nil or an interface holding a nil pointer.
func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Interface, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
