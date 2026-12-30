package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/bboxsys/platform/user"
)

// The types a process beside the admin server shares with it. The root admin
// package keeps their old names as aliases (admin/compat.go).

// Identity kinds: what an identity on record is.
const (
	IdentityKindUser    = "user"
	IdentityKindAgent   = "agent"
	IdentityKindService = "service"
	IdentityKindUnknown = "unknown"
)

// IdentityName is the kind of an identity and the name a person reads
// for it: a user's display name, an agent's hostname, a service's name.
type IdentityName struct {
	Kind string
	Name string
}

var (
	// ErrAgentNameTaken is returned when another agent of the account has
	// the name.
	ErrAgentNameTaken = errors.New("admin: the agent name is taken in the account")
	// ErrAgentNotManaged is returned by DeleteManagedAgent for an agent the
	// console or a pairing created.
	ErrAgentNotManaged = errors.New("admin: the agent is not managed")
	// ErrSignInUnavailable is what a SignInVerifier returns, wrapped or not,
	// when it cannot tell yet whose the credential is: it is not ready, or
	// what it asks does not answer. The sign-in is a 503 then and not a
	// refusal, which an agent takes for the loss of its identity.
	ErrSignInUnavailable = errors.New("admin: the sign-in cannot be judged now")
	// ErrIdentitiesUnavailable is wrapped by the answer of an identity, key
	// or capability lookup that could not be made. It says nothing about the
	// credential: the answer to the caller is a 503, never a 401.
	ErrIdentitiesUnavailable = errors.New("the identities cannot be read now")
	// ErrNoAccount is wrapped by a lookup of an account that does not exist,
	// where the lookup is not the store itself (whose answer is badger's
	// ErrKeyNotFound). It is an answer, and never ErrIdentitiesUnavailable.
	ErrNoAccount = errors.New("no such account")
)

// UnavailableBody is the body of the 503 a bearer gets while whose it is
// cannot be told, sent with Retry-After: UnavailableRetryAfter.
const UnavailableBody = `{"result":"error", "message": "sign-in cannot be checked now"}`

// UnavailableRetryAfter is the Retry-After, in seconds, of that 503.
const UnavailableRetryAfter = "5"

// KeyResolver is KeyLookup that can say it does not know: an error wraps
// ErrIdentitiesUnavailable. The bearer check prefers it.
type KeyResolver interface {
	ResolveAPIKey(secret string) (APIKey, bool, error)
}

// RequestKeyResolver is a KeyResolver that is told the request a key came
// with, for one that asks somebody else and tells the callers apart by their
// addresses. The bearer check prefers it.
type RequestKeyResolver interface {
	KeyResolver
	ResolveRequestAPIKey(r *http.Request, secret string) (APIKey, bool, error)
}

// ManagedAgent is an agent defined outside the console, such as a
// BrianAgent resource. The console shows it read-only.
type ManagedAgent struct {
	AccountID string   `json:"account_id"`
	Name      string   `json:"name"`
	ManagedBy string   `json:"managed_by"`
	Kind      string   `json:"kind"`
	Roles     []string `json:"roles,omitempty"`
	// Secrets are the names of the secrets of its account it may read.
	Secrets []string `json:"secrets,omitempty"`
	// Config is the product section: a JSON object of at most
	// MaxManagedConfigBytes, opaque to the platform, stored with the agent
	// and replaced by every apply. Empty or null is no section. The agent
	// reads it at GET /api/v1/agents/me/config.
	Config json.RawMessage `json:"config,omitempty"`
	// Permissions restricts the NATS subjects the agent may use; nil gets
	// the default allow lists. Every JWT issued to the agent carries them
	// with the session's subjects added (user.AgentSessionPermissionsFor).
	// A change takes effect at the agent's next renewal, which an agent
	// connected over NATS makes at once, on the config notice, and any other
	// at its next read of the section (AgentConfigResponse.AccessVersion).
	Permissions *user.NATSPermissions `json:"permissions,omitempty"`
	// SignIn is the subject this agent signs in as, for an agent of kind
	// kubernetes: the text the host's verifier gives one, such as
	// "namespace/serviceaccount". Opaque here. Two managed agents never have
	// the same.
	SignIn string `json:"sign_in,omitempty"`
}

// ManagedAgentState is a managed agent as the admin holds it.
type ManagedAgentState struct {
	ManagedAgent
	PublicKey string `json:"public_key"`
	// ConfigVersion is the lowercase hex SHA-256 of the stored section,
	// "" when there is none.
	ConfigVersion string `json:"config_version,omitempty"`
	// ConfigGeneration counts the changes of the stored section
	// (user.Agent.ManagedConfigGeneration).
	ConfigGeneration int64     `json:"config_generation,omitempty"`
	Paired           bool      `json:"paired"`
	LastSeen         time.Time `json:"last_seen,omitzero"`
	MissingSecrets   []string  `json:"missing_secrets,omitempty"`
	// Report is the agent's last report (POST /api/v1/agents/me/status),
	// nil when none arrived since the admin started.
	Report *AgentReport `json:"report,omitempty"`
	// FirstReportAt is when the agent reported for the first time ever,
	// zero when it never did. Unlike Report it is stored with the agent.
	FirstReportAt time.Time `json:"first_report_at,omitzero"`
}

// ManagedAgentRemoval is that a managed agent was removed, and at which
// generation of its definition: what the host that removed it said
// (AdminServer.DeleteManagedAgentAt). It outlives the agent, and an agent
// made again under the name.
type ManagedAgentRemoval struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
	// Generation is the highest one the name was removed at.
	Generation int64     `json:"generation"`
	RemovedAt  time.Time `json:"removed_at"`
}

// AgentReport is an agent's last report as the admin keeps it, in memory
// alone: after a start of the admin there is none until the agent reports
// again.
type AgentReport struct {
	Version      string          `json:"version"`
	Generation   int64           `json:"generation"`
	Source       string          `json:"source"`
	AgentVersion string          `json:"agent_version"`
	Transport    string          `json:"transport"`
	Product      json.RawMessage `json:"product"`
	// ReportedAt is when the report arrived, by the admin's clock.
	ReportedAt time.Time `json:"reported_at"`
}

// RenewProof is the body of a renewal: the nkey signature of
// "renew:{public_key}:{at}" (RenewProofMessage), base64url.
type RenewProof struct {
	PublicKey string `json:"public_key"`
	At        string `json:"at"`
	Signature string `json:"signature"`
}

// RenewProofMessage is what the holder of a seed signs with it to renew.
func RenewProofMessage(publicKey, at string) []byte {
	return []byte("renew:" + publicKey + ":" + at)
}

// ServiceConfiguration is what a service process is handed when it pairs or
// signs in: its identities and a client certificate. It holds seeds and a
// private key: it is in no log, no error and no list.
type ServiceConfiguration struct {
	Process       string               `json:"process"`
	AdminURL      string               `json:"admin_url"`
	ControllerURL string               `json:"controller_url,omitempty"`
	AdminAccount  string               `json:"admin_account"`
	Services      []ServiceCredentials `json:"services"`
	// A client certificate of the admin server's intermediate authority
	// (clientAuth alone, common name svc-{process}), and the chain that
	// signs it. Empty when the admin server has no such authority.
	Certificate          string    `json:"certificate,omitempty"` // PEM
	PrivateKey           string    `json:"private_key,omitempty"` // PEM
	CA                   string    `json:"ca,omitempty"`          // PEM
	CertificateExpiresAt time.Time `json:"certificate_expires_at,omitzero"`
}

// ServiceCredentials are the credentials of one identity of a process. The
// seed is in the answer of a pairing and of a sign-in and in no other.
// Capabilities are what the identity holds, told for the process's own use:
// the admin server never reads them back.
type ServiceCredentials struct {
	Service      string    `json:"service"`
	AccountID    string    `json:"account_id"`
	PublicKey    string    `json:"public_key"`
	Seed         string    `json:"seed"`
	JWT          string    `json:"jwt"`
	JWTExpiresAt time.Time `json:"jwt_expires_at"`
	Capabilities []string  `json:"capabilities,omitempty"`
}

// ServicePairRequest is the body of POST /api/v1/services/pair.
type ServicePairRequest struct {
	Token    string `json:"token"`
	Hostname string `json:"hostname"`
}

// ServiceSignInRequest is the body of POST /api/v1/services/signin.
type ServiceSignInRequest struct {
	Kind       string `json:"kind"`
	Credential string `json:"credential"`
}

// ServiceRenewRequest is the body of POST /api/v1/services/renew: the proof,
// and whether a new client certificate is asked for. It names no service and
// asks for no permission: the identity whose key signed is renewed.
type ServiceRenewRequest struct {
	RenewProof
	Certificate bool `json:"certificate"`
}

// ServiceRenewResponse is its answer. The certificate's three are there when
// one was asked for and the admin server has the authority.
type ServiceRenewResponse struct {
	JWT                  string    `json:"jwt"`
	JWTExpiresAt         time.Time `json:"jwt_expires_at"`
	Capabilities         []string  `json:"capabilities,omitempty"`
	Certificate          string    `json:"certificate,omitempty"` // PEM
	PrivateKey           string    `json:"private_key,omitempty"` // PEM
	CertificateExpiresAt time.Time `json:"certificate_expires_at,omitzero"`
}

// ServiceReport is the body of POST /api/v1/services/me/status.
type ServiceReport struct {
	Version string          `json:"version"`
	Product json.RawMessage `json:"product"`
}

// ServiceReportAnswer is its answer: what the host says of the whole.
type ServiceReportAnswer struct {
	Product json.RawMessage `json:"product"`
}

// ResolveRequest is the body of POST /api/v1/identities/resolve: one of
// three questions. AccountID with PublicKeys, APIKey alone, or AccountID
// with Services.
type ResolveRequest struct {
	AccountID  string   `json:"account_id,omitempty"`
	PublicKeys []string `json:"public_keys,omitempty"`
	APIKey     string   `json:"api_key,omitempty"`
	Services   []string `json:"services,omitempty"`
}

// ResolveAnswer is its answer: what is on record of what was asked. What is
// left out of Identities is nobody; Account is null for an account that does
// not exist.
type ResolveAnswer struct {
	Account    *ResolvedAccount   `json:"account"`
	Identities []ResolvedIdentity `json:"identities"`
}

// ResolvedAccount is the account of a ResolveAnswer.
type ResolvedAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ResolvedIdentity is one identity on record: never a seed, a token, claims,
// a password or a preference. KeyID, ReadOnly and KeyServices are an API
// key's, set for that question alone.
type ResolvedIdentity struct {
	AccountID        string   `json:"account_id"`
	PublicKey        string   `json:"public_key"`
	Kind             string   `json:"kind"`
	ID               string   `json:"id"`
	Email            string   `json:"email"`
	Name             string   `json:"name"`
	FirstName        string   `json:"first_name"`
	LastName         string   `json:"last_name"`
	Roles            []string `json:"roles"`
	TokensValidAfter int64    `json:"tokens_valid_after"`
	Capabilities     []string `json:"capabilities"`
	KeyID            string   `json:"key_id"`
	ReadOnly         bool     `json:"read_only"`
	// KeyServices are the services the API key is good at, left out for one
	// that is good at every service.
	KeyServices []string `json:"key_services,omitempty"`
}

// UpstreamKey is the answer of GET /api/v1/ai/upstream-keys/{name}. It holds
// a provider's key: it is in no log and no error. ExpiresAt is there for a
// key that was minted.
type UpstreamKey struct {
	Name      string    `json:"name"`
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// UpstreamKeyInput is the body of PUT /api/v1/ai/upstream-keys/{name}.
type UpstreamKeyInput struct {
	Key string `json:"key"`
}

// UsageRecordInput is the body of POST /api/v1/ai/usage/records: what a
// recorder publishes on NATS, with its subject.
type UsageRecordInput struct {
	Subject string          `json:"subject"`
	Data    json.RawMessage `json:"data"`
}

// StepUpState says whether a user's second factor is open. Until is there
// while it is.
type StepUpState struct {
	Required bool      `json:"required"`
	Enrolled bool      `json:"enrolled"`
	Until    time.Time `json:"until,omitzero"`
}

// Reasons of a StepUpRefusal.
const (
	StepUpNotEnrolled = "not_enrolled"
	StepUpInvalid     = "invalid"
	StepUpRateLimited = "rate_limited"
)

// StepUpRefusal is the error of a code that opens nothing. It never carries
// the code.
type StepUpRefusal struct {
	Reason string
}

func (e *StepUpRefusal) Error() string { return "step-up refused: " + e.Reason }
