package queue

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/store"
	"github.com/gorilla/mux"
)

// QueueServer is the queue relay as an HTTPS service. Build it with
// NewQueueServer from the usual server.ServerOptions (Messenger must be
// true) plus Metadata["storeLocation"], then Start it in a routine. Give
// it the identity store with WithIdentities so that its bearer check
// follows revocations and deletions.
//
// Routes (all bearer-authenticated):
//
//	GET  /api/v1/noop        session check
//	GET  /api/v1/queue       the account's jobs with their latest status
//	POST /api/v1/queue       submit a job {service, name, payload}; returns its id
//	GET  /api/v1/queue/{id}  one job of the account with its latest status
//
// An account is a tenant: a caller sees the jobs of its own account, those
// submitted here with that account's bearer and those a NATS producer
// dispatched with it as Job.AccountID. A super administrator sees every
// job, and with ?account_id= those of one account; the server knows one
// only with WithAdminAccount and an identity store. A job with no recorded
// account (stored before v0.54.0, or dispatched over NATS without one) is
// shown to super administrators alone.
type QueueServer struct {
	*server.Server
	st    *Store
	queue *Queue
	auth  *admin.Auth
	// mayRun and accountRequests are WithSubmitRule and WithAccountRequests.
	mayRun          func(j *job.Job) bool
	accountRequests bool
	// adminAccountID is the ADMIN account, whose administrators see every
	// account's jobs; "" when the host did not name it: then nobody does.
	adminAccountID string
	mu             sync.Mutex
	ready          bool
}

// Option configures a QueueServer at NewQueueServer.
type Option func(*options)

type options struct {
	identities     admin.IdentityLookup
	adminAccountID string

	mayRun          func(j *job.Job) bool
	accountRequests bool
}

// WithSubmitRule gives the queue the host's rule over who may ask for which
// job: rule is asked with the job's AccountID, Service and Name, for a job
// submitted over HTTP (403 when it answers false) and by the relay for one a
// producer dispatched over NATS (refused and logged; its Identity is then
// what the producer wrote, and its AccountID is "" when it wrote none).
// Without the rule anyone who may submit reaches any worker. The rule runs
// on every submission and must not block.
func WithSubmitRule(rule func(j *job.Job) bool) Option {
	return func(o *options) { o.mayRun = rule }
}

// WithAccountRequests has the relay take requests bound to an account as
// well: job.request.{accountID}.{service}.{name} (Job.DispatchForAccount).
// The account is then the subject's, so a producer whose NATS publish allow
// list has job.AccountRequestSubject(accountID, "*", "*") and no other
// job.request subject can ask for that account's jobs alone. The plain
// subject stays served. A relay on a credentials file needs
// job.AccountRequestWildcard in its subscribe allow list.
func WithAccountRequests() Option {
	return func(o *options) { o.accountRequests = true }
}

// WithAdminAccount names the ADMIN account (AdminServer.AdminAccountID),
// whose administrators, the super administrators, read the jobs of every
// account. It needs WithIdentities with the admin's store
// (admin.IdentityStore), which holds their roles. Without either, every
// caller sees the jobs of its own account alone, and the jobs with no
// recorded account are shown to nobody.
func WithAdminAccount(accountID string) Option {
	return func(o *options) { o.adminAccountID = accountID }
}

// WithIdentities gives the server's bearer check the identity store
// (*admin.Store satisfies it): a token is then refused when it has no
// expiry, when its identity is not on record, and when it was issued
// before the identity's sessions were revoked. Without it the check is
// signature, issuer, lifetime and trusted account alone.
func WithIdentities(ids admin.IdentityLookup) Option {
	return func(o *options) { o.identities = ids }
}

// NewQueueServer builds the server, its Auth and its store. The routes
// AddHandlers mounts use that Auth: what is done to it before Start (Auth)
// holds.
func NewQueueServer(o *server.ServerOptions, opts ...Option) (*QueueServer, error) {
	var cfg options
	for _, opt := range opts {
		opt(&cfg)
	}
	s, err := server.NewServer(o)
	if err != nil {
		return nil, err
	}
	location, _ := o.GetMetadata("storeLocation").(string)
	if location == "" {
		return nil, errors.New("queue: Metadata[\"storeLocation\"] is required")
	}
	st, err := NewStore(&StoreOptions{
		Location:    location,
		Application: o.Application,
		Component:   "queue_store",
	})
	if err != nil {
		return nil, err
	}
	// The store behind the identities is what IsSuperAdmin reads roles
	// from; a lookup that is no store names no super administrator.
	identityStore, _ := cfg.identities.(admin.IdentityStore)
	auth := admin.NewAuth(admin.AuthConfig{
		Logger:          s.Logger,
		BasicAuth:       false,
		Store:           identityStore,
		Identities:      cfg.identities,
		TrustedAccounts: append([]string(nil), s.TrustedAccounts...),
	})
	if cfg.adminAccountID == "" || identityStore == nil {
		s.Logger.Info("queue: no admin account and identity store: every caller sees its own account's jobs alone")
	}
	return &QueueServer{Server: s, st: st, auth: auth, adminAccountID: cfg.adminAccountID,
		mayRun: cfg.mayRun, accountRequests: cfg.accountRequests}, nil
}

// Auth is the bearer check of the server's routes.
func (qs *QueueServer) Auth() *admin.Auth {
	return qs.auth
}

// AccountDeleted takes an account out that was deleted: its tokens and its
// jobs are refused from now on, and the jobs it has are removed with what
// became of them. A host gives it to AdminServer.OnAccountDeleted. The status
// of a job that is being worked on then is stored when it arrives, under the
// job's ID alone: nobody is shown it.
func (qs *QueueServer) AccountDeleted(accountID string) {
	if accountID == "" {
		return
	}
	qs.auth.RemoveTrustedAccount(accountID)
	n, err := qs.st.RemoveAccount(accountID)
	if err != nil {
		qs.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("queue: the jobs of a deleted account could not be removed")
		return
	}
	qs.Logger.InfoE().Str("accountID", accountID).Int("jobs", n).Msg("queue: the jobs of a deleted account are removed")
}

// Ready reports whether handlers are installed and the relay is running.
func (qs *QueueServer) Ready() bool {
	qs.mu.Lock()
	defer qs.mu.Unlock()
	return qs.ready
}

// Close stops the HTTP server, the relay, and the store.
func (qs *QueueServer) Close() {
	if err := qs.Srv.Close(); err != nil {
		qs.Logger.ErrorE().Err(err).Msg("queue: error closing server")
	}
	if qs.queue != nil {
		qs.queue.Stop()
	}
	if err := qs.st.Close(); err != nil {
		qs.Logger.ErrorE().Err(err).Msg("queue: error closing store")
	}
}

// Start installs handlers, starts the relay, and serves until closed.
func (qs *QueueServer) Start() {
	qs.AddHandlers()
	qs.SetReady()
	qs.Serve()
}

// SetReady marks the server ready.
func (qs *QueueServer) SetReady() {
	qs.mu.Lock()
	qs.ready = true
	qs.mu.Unlock()
}

// AddHandlers installs middleware and routes and starts the relay.
func (qs *QueueServer) AddHandlers() {
	id := admin.NewID(admin.IDConfig{
		Logger:    qs.Logger,
		BasicAuth: false,
	})
	qs.Router.Use(id.Middleware)
	if qs.auth == nil {
		qs.auth = admin.NewAuth(admin.AuthConfig{Logger: qs.Logger})
	}
	// The server's own Auth, kept: accounts added to TrustedAccounts after
	// NewQueueServer are trusted too.
	for _, account := range qs.TrustedAccounts {
		if !qs.auth.IsPublicKeyTrusted(account) {
			qs.auth.AddTrustedAccount(account)
		}
	}

	qs.Router.HandleFunc("/", qs.auth.Bearer(server.EndpointNotImplemented)).Methods("GET")
	qs.Router.HandleFunc("/api/v1/noop", qs.auth.Bearer(qs.Noop)).Methods("GET")
	qs.Router.HandleFunc("/api/v1/queue", qs.auth.Bearer(qs.ListJobs)).Methods("GET")
	qs.Router.HandleFunc("/api/v1/queue", qs.auth.Bearer(qs.Queue)).Methods("POST")
	qs.Router.HandleFunc("/api/v1/queue/{id}", qs.auth.Bearer(qs.GetJob)).Methods("GET")

	// A job is taken for an account whose bearers the routes take, and for
	// no other: the relay's list is the bearer check's, read at each job.
	qs.queue = &Queue{
		Store: qs.st, MessengerClient: qs.MessengerClient, Logger: qs.Logger,
		ServesAccount: qs.auth.IsPublicKeyTrusted, MayRun: qs.mayRun, AccountRequests: qs.accountRequests,
	}
	if err := qs.queue.Start(); err != nil {
		qs.Logger.ErrorE().Err(err).Msg("queue: relay did not start; jobs will not be stored or forwarded")
	} else {
		qs.Logger.Info("queue: relay started")
	}
	qs.Logger.Info("queue: server started")
}

// Queue accepts a job {service, name, payload}, dispatches it, and answers
// 201 with {"status": "created", "id": ...}. The job is the caller's
// account's and identity's, whatever the body says: a body that names
// another account is refused (403), and so is an id already in use by
// another account's job (409). WithSubmitRule adds the host's rule (403).
// A body over what one NATS message carries answers 413.
func (qs *QueueServer) Queue(w http.ResponseWriter, r *http.Request) {
	accountID := admin.AccountIDFromContext(r.Context())
	if accountID == "" {
		http.Error(w, "an account is required", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, qs.maxBody()))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, "the job is too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		qs.Logger.ErrorE().Err(err).Msg("queue: error reading body")
		return
	}
	j := job.Job{}
	if err := json.Unmarshal(body, &j); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		qs.Logger.ErrorE().Err(err).Msg("queue: error unmarshaling job from body")
		return
	}
	if j.Service == "" || j.Name == "" {
		http.Error(w, "service and name are required", http.StatusBadRequest)
		return
	}
	if j.AccountID != "" && j.AccountID != accountID {
		http.Error(w, "a job is submitted for the caller's own account", http.StatusForbidden)
		return
	}
	j.AccountID = accountID
	j.Identity = admin.UserIDFromContext(r.Context())
	if j.ID == "" {
		j.ID = job.NewID()
	}
	// Each is one token of a NATS subject.
	if !subjectToken(j.Service) || !subjectToken(j.Name) || !subjectToken(j.ID) {
		http.Error(w, "service, name and id may not hold a dot, a wildcard or a space", http.StatusBadRequest)
		return
	}
	if qs.mayRun != nil && !qs.mayRun(&j) {
		qs.Logger.WarnE().Str("accountID", accountID).Str("service", j.Service).Str("job", j.Name).Msg("queue: job refused by the host's rule")
		http.Error(w, "this account may not submit this job", http.StatusForbidden)
		return
	}
	if inUse, err := qs.idInUse(j.ID, accountID); err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		qs.Logger.ErrorE().Str("id", j.ID).Err(err).Msg("queue: error reading job")
		return
	} else if inUse {
		http.Error(w, "the job id is in use", http.StatusConflict)
		return
	}
	if err := j.Dispatch(qs.MessengerClient); err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		qs.Logger.ErrorE().Str("id", j.ID).Err(err).Msg("queue: error dispatching job")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": "created", "id": j.ID})
}

// maxBody is the largest job the server reads: what the NATS connection
// carries in one message, or its server's default before it is connected.
func (qs *QueueServer) maxBody() int64 {
	if mc := qs.MessengerClient; mc != nil && mc.Client != nil && mc.Client.Conn != nil {
		if max := mc.Client.Conn.MaxPayload(); max > 0 {
			return max
		}
	}
	return 1 << 20
}

// subjectToken reports whether s is one literal token of a NATS subject.
func subjectToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(c rune) bool {
		return c == '.' || c == '*' || c == '>' || unicode.IsSpace(c) || unicode.IsControl(c)
	})
}

// idInUse reports whether the ID is that of a job the account does not own.
// A status without a job is one too: it belongs to a job that went to the
// workers without the relay, and would become readable with a job recorded
// under its ID. The relay checks the owner again when it records the job.
func (qs *QueueServer) idInUse(id, accountID string) (bool, error) {
	j, err := qs.st.GetJob(id)
	if err == nil {
		return !ownedBy(j, accountID), nil
	}
	if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	st, err := qs.st.GetJobStatus(id)
	return st != nil, err
}

// superAdmin reports whether the request is a super administrator's, who
// reads the jobs of every account. An API key's never is.
func (qs *QueueServer) superAdmin(r *http.Request) bool {
	return qs.auth != nil && qs.auth.IsSuperAdmin(r, qs.adminAccountID)
}

// ListJobs answers the jobs of the caller's account with their latest
// status; to a super administrator every job, or those of the account
// ?account_id= names. The parameter is ignored for anyone else, as in the
// admin's routes.
func (qs *QueueServer) ListJobs(w http.ResponseWriter, r *http.Request) {
	accountID, all := admin.AccountIDFromContext(r.Context()), false
	if qs.superAdmin(r) {
		if accountID = r.URL.Query().Get("account_id"); accountID == "" {
			all = true
		}
	}
	var records []*Record
	var err error
	if all {
		records, err = qs.st.ListRecords()
	} else {
		records, err = qs.st.ListAccountRecords(accountID)
	}
	if err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		qs.Logger.ErrorE().Err(err).Msg("queue: error listing jobs")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

// GetJob answers one job of the caller's account, or any job to a super
// administrator, with its latest status. Another account's job, and one
// with no recorded account, answer as an unknown one does.
func (qs *QueueServer) GetJob(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	record, err := qs.st.GetRecord(id)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		qs.Logger.ErrorE().Str("id", id).Err(err).Msg("queue: error reading job")
		return
	}
	if !ownedBy(record.Job, admin.AccountIDFromContext(r.Context())) && !qs.superAdmin(r) {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

// Noop answers 200 for authentication checks and session extension.
func (qs *QueueServer) Noop(w http.ResponseWriter, r *http.Request) {}

// GetBaseStore returns the underlying store for metrics collection.
func (qs *QueueServer) GetBaseStore() *store.Store {
	return qs.st.Store
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
