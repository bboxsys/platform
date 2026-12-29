package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
)

// The processes of a product beside the one that hosts the admin server
// (docs/INSTALLATION.md): the set the host names, and what each process
// reports. service_pairing.go has their credentials.

const (
	// MaxServiceStatusBytes is the largest body of POST
	// /api/v1/services/me/status.
	MaxServiceStatusBytes = 64 << 10
	// MaxServiceStatusAnswerBytes is the largest answer of the host to a
	// report.
	MaxServiceStatusAnswerBytes = 256 << 10
	// maxProcessVersion bounds the version a process says it runs.
	maxProcessVersion = 128

	serviceProcessPrefix = "serviceprocess"

	errProcessesNotNow      = "the service processes are not known yet"
	errServiceProcessNeeded = "a service process is required"
)

// ServiceProcess is one process of a product beside the one that hosts
// the admin server: the service identities it runs as.
type ServiceProcess struct {
	// Name is a DNS label, unique in the product.
	Name string
	// Kind is AgentKindHost (it pairs) or AgentKindKubernetes (it signs
	// in), or "" for identities of the hosting process itself, which
	// neither pair nor sign in.
	Kind     string
	Services []ProcessService
}

// ProcessService is one service identity of a ServiceProcess.
type ProcessService struct {
	AccountID    string
	Service      string // the service user's name in the account
	Capabilities []string
	// Permissions are the NATS lists of its JWT. Its own inbox, log and
	// usage subjects are added (user.ServiceProcessPermissions). Nil gets
	// the default lists of a service's credentials file; an empty publish
	// list in lists that are given stays empty but for those own subjects.
	// Never the whole account.
	Permissions *user.NATSPermissions
}

// ServiceSignInVerifier names the process a sign-in's credential belongs to.
// Its errors are SignInVerifier's: ErrSignInUnavailable is a 503, any other
// a 401.
type ServiceSignInVerifier interface {
	VerifyServiceSignIn(ctx context.Context, kind, credential string) (process string, err error)
}

// ServiceProcessState is one process as GET /api/v1/services/processes
// answers it. A time that is not known is left out.
type ServiceProcessState struct {
	Process    string                       `json:"process"`
	Kind       string                       `json:"kind"`
	Services   []ServiceProcessServiceState `json:"services"`
	JoinedAt   time.Time                    `json:"joined_at,omitzero"`
	Hostname   string                       `json:"hostname,omitempty"`
	Version    string                       `json:"version,omitempty"`
	ReportedAt time.Time                    `json:"reported_at,omitzero"`
}

// ServiceProcessServiceState is one identity of a ServiceProcessState.
type ServiceProcessServiceState struct {
	Service      string   `json:"service"`
	AccountID    string   `json:"account_id"`
	PublicKey    string   `json:"public_key"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// namedProcess is one process of the set, its identities by key in the
// order the host named them. The identities themselves, with what each may
// do, are the store's (capabilities.go).
type namedProcess struct {
	name, kind string
	keys       []identityKey
}

// processReport is what is kept of a process's last report.
type processReport struct {
	version string
	at      time.Time
}

// serviceProcesses is what the admin server keeps of the processes beside
// the set itself (capabilities.go): their names and kinds, the verifier, the
// host's side of the reports, and each process's last report.
type serviceProcesses struct {
	// setting serializes SetServiceProcesses.
	setting sync.Mutex

	mu sync.Mutex
	// known is whether the host has named a set since the start: until then
	// nobody can be told that it is in none.
	known    bool
	closed   bool
	list     []namedProcess
	verifier ServiceSignInVerifier
	reports  func(process string, product json.RawMessage) json.RawMessage
	last     map[string]processReport
	turns    map[string]*sync.Mutex
}

// close ends what is in progress. Called before the store closes: from then
// on every route answers that it cannot tell now.
func (p *serviceProcesses) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.verifier, p.reports = nil, nil
}

// ready reports whether a set is known and the admin server is open.
func (p *serviceProcesses) ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.known && !p.closed
}

func (p *serviceProcesses) find(name string) (namedProcess, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, n := range p.list {
		if n.name == name {
			return n, true
		}
	}
	return namedProcess{}, false
}

func (p *serviceProcesses) named() []namedProcess {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.list)
}

// signsIn reports whether a process of the set gets its credentials by
// signing in.
func (p *serviceProcesses) signsIn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.list, func(n namedProcess) bool { return n.kind == AgentKindKubernetes })
}

func (p *serviceProcesses) signInVerifier() ServiceSignInVerifier {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.verifier
}

// replace is the one write of the set's names; what a process that is gone
// reported goes with it.
func (p *serviceProcesses) replace(list []namedProcess) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known, p.list = true, list
	for name := range p.last {
		if !slices.ContainsFunc(list, func(n namedProcess) bool { return n.name == name }) {
			delete(p.last, name)
		}
	}
}

func (p *serviceProcesses) reported(name, version string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[string]processReport{}
	}
	p.last[name] = processReport{version: version, at: at}
}

func (p *serviceProcesses) lastReport(name string) processReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last[name]
}

// ask gives a report to the host, one of a process at a time.
func (p *serviceProcesses) ask(name string, product json.RawMessage) json.RawMessage {
	p.mu.Lock()
	if p.turns == nil {
		p.turns = map[string]*sync.Mutex{}
	}
	turn := p.turns[name]
	if turn == nil {
		turn = &sync.Mutex{}
		p.turns[name] = turn
	}
	p.mu.Unlock()
	turn.Lock()
	defer turn.Unlock()
	p.mu.Lock()
	fn := p.reports
	p.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(name, product)
}

// SetServiceProcesses replaces the set, and makes the identity of each
// service that has none, so that its public key is known before its
// process first starts. Called by the host once the admin server is
// ready, at every start. An error names the process and what is wrong
// with it; the set before stands.
//
// Until the first call after a start the routes of the processes answer 503
// and refuse nobody, and so does a route that asks for a capability to an
// identity named at an earlier start: a process that asks while the host
// starts is not told that it is none of the product's. A host that names
// processes no more says so with an empty list.
func (adminServer *AdminServer) SetServiceProcesses(list []ServiceProcess) error {
	p := &adminServer.processes
	p.setting.Lock()
	defer p.setting.Unlock()
	if err := adminServer.checkServiceProcesses(list); err != nil {
		return err
	}
	names := make([]namedProcess, 0, len(list))
	var identities []processIdentity
	for _, process := range list {
		named := namedProcess{name: process.Name, kind: process.Kind}
		for _, s := range process.Services {
			svc, err := adminServer.processService(s.AccountID, s.Service)
			if err != nil {
				return fmt.Errorf("service process %q: service %q could not be made: %w", process.Name, s.Service, err)
			}
			identities = append(identities, processIdentity{
				Process: process.Name, Kind: process.Kind,
				AccountID: s.AccountID, Service: s.Service, PublicKey: svc.PublicKey,
				Capabilities: s.Capabilities, Permissions: namedPermissions(s.Permissions, svc.PublicKey),
			})
			named.keys = append(named.keys, identityKey{s.AccountID, svc.PublicKey})
		}
		names = append(names, named)
	}
	// Before they are given anything: from here on their credentials files
	// are super administrators' alone, at the next start too.
	if err := adminServer.recordNamed(names); err != nil {
		return err
	}
	if err := adminServer.st.setProcessIdentities(identities); err != nil {
		return err
	}
	p.replace(names)
	return nil
}

// recordNamed keeps the public keys of each process's identities beside when
// it joined. It writes only what changed.
func (adminServer *AdminServer) recordNamed(names []namedProcess) error {
	account := adminServer.AdminAccountID()
	for _, n := range names {
		var rec joinedProcess
		if err := adminServer.st.GetScoped(account, serviceProcessPrefix, n.name, &rec); err != nil && !notOnRecord(err) {
			return fmt.Errorf("service process %q: what is stored of it could not be read", n.name)
		}
		known := len(rec.PublicKeys)
		for _, key := range n.keys {
			if !slices.Contains(rec.PublicKeys, key.publicKey) {
				rec.PublicKeys = append(rec.PublicKeys, key.publicKey)
			}
		}
		if len(rec.PublicKeys) == known {
			continue
		}
		if err := adminServer.st.PutScoped(account, serviceProcessPrefix, n.name, rec); err != nil {
			return fmt.Errorf("service process %q: its identities could not be stored", n.name)
		}
	}
	return nil
}

// namedPermissions are the lists the host named for an identity as the set
// keeps them. Lists with an empty publish list become lists that publish the
// identity's own log and usage subjects: kept empty they would read as none
// named, which gets the default ones.
func namedPermissions(p *user.NATSPermissions, publicKey string) *user.NATSPermissions {
	if p == nil || len(p.PublishAllow) > 0 {
		return p
	}
	named := *p
	named.PublishAllow = user.OwnPublishSubjects(publicKey)
	return &named
}

// checkServiceProcesses says what is wrong with a set, before anything of it
// is made.
func (adminServer *AdminServer) checkServiceProcesses(list []ServiceProcess) error {
	sys, err := adminServer.GetSysAccountID()
	if err != nil {
		return errors.New("service processes: the system account could not be read")
	}
	names := map[string]bool{}
	in := map[[2]string]string{}
	for _, process := range list {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("service process %q: "+format, append([]any{process.Name}, args...)...)
		}
		if !ValidName(process.Name) {
			return fail("the name must be a DNS label")
		}
		if names[process.Name] {
			return fail("the name is there twice")
		}
		names[process.Name] = true
		switch process.Kind {
		case "", AgentKindHost, AgentKindKubernetes:
		default:
			return fail("%q is no kind", process.Kind)
		}
		if len(process.Services) == 0 {
			return fail("it has no service")
		}
		for _, s := range process.Services {
			if !validServiceName(s.Service) {
				return fail("%q is no service name", s.Service)
			}
			account, err := adminServer.st.GetAccountByID(s.AccountID)
			if s.AccountID == "" || err != nil || account.ID != s.AccountID {
				return fail("service %q: no such account", s.Service)
			}
			if s.AccountID == sys {
				return fail("service %q: no process gets a credential of the system account", s.Service)
			}
			if other, ok := in[[2]string{s.AccountID, s.Service}]; ok {
				return fail("service %q is in process %q already", s.Service, other)
			}
			in[[2]string{s.AccountID, s.Service}] = process.Name
			for _, c := range s.Capabilities {
				if !client.ValidCapability(c) {
					return fail("service %q: %q names no capability", s.Service, c)
				}
			}
			if s.Permissions == nil {
				continue
			}
			for _, subject := range slices.Concat(s.Permissions.PublishAllow, s.Permissions.SubscribeAllow, s.Permissions.PublishDeny, s.Permissions.SubscribeDeny) {
				if strings.TrimSpace(subject) == "" {
					return fail("service %q: a subject is empty", s.Service)
				}
			}
			for _, subject := range slices.Concat(s.Permissions.PublishAllow, s.Permissions.SubscribeAllow) {
				if first, _, _ := strings.Cut(strings.TrimSpace(subject), "."); strings.HasPrefix(first, ">") || strings.HasPrefix(first, "*") {
					return fail("service %q: %q takes in the whole account", s.Service, subject)
				}
			}
		}
	}
	return nil
}

// validServiceName accepts what a service user of a process may be called:
// one token of a subject, printable, at most 64 characters.
func validServiceName(s string) bool {
	if s == "" || len(s) > 64 || strings.ContainsAny(s, ".*>:/") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) })
}

// processService finds the service user of the name in the account, and
// makes it when there is none, as serviceCredentialsForAccount does.
func (adminServer *AdminServer) processService(accountID, name string) (*user.Service, error) {
	// Serialized with ServiceCredentials, so two first calls cannot make two
	// identities of the same name.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	svc, err := adminServer.st.GetServiceByID(accountID, accountID+":"+name)
	if err != nil && !notOnRecord(err) {
		return nil, errors.New("the store could not be read")
	}
	if err == nil && svc.PublicKey != "" && svc.Name == name && svc.Claims.Issuer == accountID {
		return svc, nil
	}
	svc, err = adminServer.st.NewService(&user.UserConfig{Name: name, AccountID: accountID})
	if err != nil {
		return nil, errors.New("the store could not be written")
	}
	return svc, nil
}

// SetServiceSignInVerifier sets who judges a service's sign-in. Its errors
// are SignInVerifier's: ErrSignInUnavailable is a 503, any other a 401.
func (adminServer *AdminServer) SetServiceSignInVerifier(v ServiceSignInVerifier) {
	p := &adminServer.processes
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.verifier = v
	}
}

// SetServiceReports sets the host's side of POST services/me/status: it
// is given a process's report and gives the answer. Called for one report
// of a process at a time. Nil answers {"product": null}.
func (adminServer *AdminServer) SetServiceReports(fn func(process string, product json.RawMessage) json.RawMessage) {
	p := &adminServer.processes
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.reports = fn
	}
}

// joinedProcess is what the store keeps of a process: the public keys of the
// identities the host has named in it, at any start, and when it last paired
// or signed in and from where. Never a credential, and nothing of what an
// identity may do.
type joinedProcess struct {
	JoinedAt   time.Time `json:"joined_at"`
	Hostname   string    `json:"hostname,omitempty"`
	PublicKeys []string  `json:"public_keys,omitempty"`
}

// processJoined records a pairing or a sign-in. One that could not be
// written changes nothing for the process.
func (adminServer *AdminServer) processJoined(c *client.ServiceConfiguration, hostname string) {
	// Not beside a set that is being named, which adds to the same record.
	adminServer.processes.setting.Lock()
	defer adminServer.processes.setting.Unlock()
	var rec joinedProcess
	err := adminServer.st.GetScoped(adminServer.AdminAccountID(), serviceProcessPrefix, c.Process, &rec)
	if err != nil && !notOnRecord(err) {
		adminServer.Logger.ErrorE().Err(err).Str("process", c.Process).Msg("service process: the time it joined was not stored")
		return
	}
	rec.JoinedAt, rec.Hostname = time.Now().UTC(), hostname
	for _, s := range c.Services {
		if !slices.Contains(rec.PublicKeys, s.PublicKey) {
			rec.PublicKeys = append(rec.PublicKeys, s.PublicKey)
		}
	}
	if err := adminServer.st.PutScoped(adminServer.AdminAccountID(), serviceProcessPrefix, c.Process, rec); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("process", c.Process).Msg("service process: the time it joined was not stored")
	}
}

// namedBefore reports whether the host named the identity in a process, at
// this start or an earlier one: what is known of whose it is before the host
// has named its processes. Without an admin account no process was ever
// named.
func (adminServer *AdminServer) namedBefore(publicKey string) bool {
	if adminServer.AdminAccountID() == "" {
		return false
	}
	var recs []joinedProcess
	if err := adminServer.st.ListScoped(adminServer.AdminAccountID(), serviceProcessPrefix, &recs); err != nil {
		return true // it cannot be told: no refusal
	}
	return slices.ContainsFunc(recs, func(j joinedProcess) bool { return slices.Contains(j.PublicKeys, publicKey) })
}

// namedAny reports whether the host named any process, at this start or an
// earlier one.
func (adminServer *AdminServer) namedAny() bool {
	if adminServer.AdminAccountID() == "" {
		return false
	}
	var recs []joinedProcess
	err := adminServer.st.ListScoped(adminServer.AdminAccountID(), serviceProcessPrefix, &recs)
	return err != nil || slices.ContainsFunc(recs, func(j joinedProcess) bool { return len(j.PublicKeys) > 0 })
}

// everNamed reports whether the host names the identity in a process, or has
// at any start. It waits for a set that is being named: an identity made for
// it is on record a moment before it is known whose it is.
func (adminServer *AdminServer) everNamed(accountID, publicKey string) bool {
	adminServer.processes.setting.Lock()
	defer adminServer.processes.setting.Unlock()
	_, now := adminServer.st.processIdentity(accountID, publicKey)
	return now || adminServer.namedBefore(publicKey)
}

// ServiceProcessStates is what GET services/processes answers, in the order
// the host named the processes.
func (adminServer *AdminServer) ServiceProcessStates() []ServiceProcessState {
	out := []ServiceProcessState{}
	for _, n := range adminServer.processes.named() {
		state := ServiceProcessState{Process: n.name, Kind: n.kind, Services: []ServiceProcessServiceState{}}
		for _, key := range n.keys {
			id, ok := adminServer.st.processIdentity(key.accountID, key.publicKey)
			if !ok {
				continue
			}
			state.Services = append(state.Services, ServiceProcessServiceState{
				Service: id.Service, AccountID: id.AccountID, PublicKey: id.PublicKey, Capabilities: id.Capabilities,
			})
		}
		var joined joinedProcess
		if err := adminServer.st.GetScoped(adminServer.AdminAccountID(), serviceProcessPrefix, n.name, &joined); err == nil {
			state.JoinedAt, state.Hostname = joined.JoinedAt, joined.Hostname
		}
		last := adminServer.processes.lastReport(n.name)
		state.Version, state.ReportedAt = last.version, last.at
		out = append(out, state)
	}
	return out
}

// GetServiceProcesses serves GET /api/v1/services/processes.
func (adminServer *AdminServer) GetServiceProcesses(w http.ResponseWriter, r *http.Request) {
	writeJSONBody(w, http.StatusOK, adminServer.ServiceProcessStates())
}

// answerNotNow answers that the set is not known yet, or no more, which is
// no refusal.
func answerNotNow(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", signInRetryAfter)
	writeErrorJSON(w, http.StatusServiceUnavailable, message)
}

// PostMyServiceStatus serves POST /api/v1/services/me/status: the report of
// the process the caller's identity belongs to, and the host's answer. The
// process is the one the bearer's identity is of; nothing of the body names
// one. Any other caller gets 403. Neither the report nor the answer is
// stored, and nothing of them reaches a log line.
func (adminServer *AdminServer) PostMyServiceStatus(w http.ResponseWriter, r *http.Request) {
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxServiceStatusBytes))
	c := adminServer.callerOf(r)
	id, ok := adminServer.st.processIdentity(c.Account, c.PublicKey)
	if c.Kind != IdentityKindService || c.KeyID != "" {
		writeErrorJSON(w, http.StatusForbidden, errServiceProcessNeeded)
		return
	}
	if !adminServer.processes.ready() && adminServer.namedBefore(c.PublicKey) {
		answerNotNow(w, errProcessesNotNow)
		return
	}
	if !ok || id.Kind == "" {
		writeErrorJSON(w, http.StatusForbidden, errServiceProcessNeeded)
		return
	}
	if readErr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(readErr, &tooLarge) {
			writeErrorJSON(w, http.StatusRequestEntityTooLarge, "the request body is larger than 64 KiB")
			return
		}
		writeErrorJSON(w, http.StatusBadRequest, "the request body could not be read")
		return
	}
	var in client.ServiceReport
	if err := json.Unmarshal(body, &in); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "the request body is not the expected JSON")
		return
	}
	if len(in.Version) > maxProcessVersion || strings.ContainsFunc(in.Version, func(r rune) bool { return !unicode.IsPrint(r) }) {
		writeErrorJSON(w, http.StatusBadRequest, "version is printable, at most 128 characters")
		return
	}
	product := in.Product
	if len(product) > 0 && product[0] != '{' && string(product) != "null" {
		writeErrorJSON(w, http.StatusBadRequest, "product is a JSON object or null")
		return
	}
	adminServer.processes.reported(id.Process, in.Version, time.Now().UTC())
	answer := adminServer.processes.ask(id.Process, product)
	if len(answer) > MaxServiceStatusAnswerBytes || (len(answer) > 0 && !json.Valid(answer)) {
		adminServer.Logger.ErrorE().Str("process", id.Process).Int("bytes", len(answer)).Msg("service report: the host's answer cannot be sent")
		writeErrorJSON(w, http.StatusInternalServerError, "the report could not be answered")
		return
	}
	if len(answer) == 0 {
		answer = json.RawMessage("null")
	}
	writeJSONBody(w, http.StatusOK, client.ServiceReportAnswer{Product: answer})
}
