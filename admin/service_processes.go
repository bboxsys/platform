package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/bboxsys/platform/user"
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
	// usage subjects are added (user.ServiceFilePermissions). Nil gets
	// that function's defaults. Never the whole account.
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

// serviceProcesses is what the admin server keeps of the processes beside
// the set itself (capabilities.go): the verifier, the host's side of the
// reports, and each process's last report.
type serviceProcesses struct{}

// close ends what is in progress. Called before the store closes.
func (p *serviceProcesses) close() {}

// SetServiceProcesses replaces the set, and makes the identity of each
// service that has none, so that its public key is known before its
// process first starts. Called by the host once the admin server is
// ready, at every start. An error names the process and what is wrong
// with it; the set before stands.
func (adminServer *AdminServer) SetServiceProcesses(list []ServiceProcess) error { return errNotBuilt }

// SetServiceSignInVerifier sets who judges a service's sign-in. Without one
// every sign-in is refused.
func (adminServer *AdminServer) SetServiceSignInVerifier(v ServiceSignInVerifier) {}

// SetServiceReports sets the host's side of POST services/me/status: it
// is given a process's report and gives the answer. Called for one report
// of a process at a time. Nil answers {"product": null}.
func (adminServer *AdminServer) SetServiceReports(fn func(process string, product json.RawMessage) json.RawMessage) {
}

// ServiceProcessStates is what GET services/processes answers.
func (adminServer *AdminServer) ServiceProcessStates() []ServiceProcessState { return nil }

// GetServiceProcesses serves GET /api/v1/services/processes.
func (adminServer *AdminServer) GetServiceProcesses(w http.ResponseWriter, r *http.Request) {
	answerNotBuilt(w)
}

// PostMyServiceStatus serves POST /api/v1/services/me/status: the report of
// the process the caller's identity belongs to. Any other caller gets 403.
func (adminServer *AdminServer) PostMyServiceStatus(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if _, ok := adminServer.st.processIdentity(c.Account, c.PublicKey); !ok || c.Kind != IdentityKindService || c.KeyID != "" {
		writeErrorJSON(w, http.StatusForbidden, "a service process is required")
		return
	}
	answerNotBuilt(w)
}
