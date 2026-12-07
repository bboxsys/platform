package admin

import (
	"context"
	"errors"
	"time"
)

// Contract stubs: docs/AGENT_PAIRING_AND_SECRETS.md. The bodies are filled
// by the S1 work; the signatures are the contract.

// ErrNotImplemented is returned by the contract stubs until they are built.
var ErrNotImplemented = errors.New("admin: not implemented")

// Agent kinds.
const (
	AgentKindKubernetes = "kubernetes"
	AgentKindHost       = "host"
)

// Lifetimes of the agent JWTs that pairing, sign-in and renewal issue.
const (
	KubernetesJWTLifetime = 60 * time.Minute
	HostJWTLifetime       = 24 * time.Hour
)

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
}

// ManagedAgentState is a managed agent as the admin holds it.
type ManagedAgentState struct {
	ManagedAgent
	PublicKey      string    `json:"public_key"`
	Paired         bool      `json:"paired"`
	LastSeen       time.Time `json:"last_seen,omitzero"`
	MissingSecrets []string  `json:"missing_secrets,omitempty"`
}

// SignInVerifier checks a credential an agent presents to
// POST /api/v1/agents/signin and names the managed agent it belongs to.
type SignInVerifier interface {
	VerifySignIn(ctx context.Context, kind, credential string) (accountID, name string, err error)
}

// ApplyManagedAgent creates or updates a managed agent: its identity and
// its secret grants (managed; grants it no longer lists go).
func (adminServer *AdminServer) ApplyManagedAgent(m ManagedAgent) (ManagedAgentState, error) {
	return ManagedAgentState{}, ErrNotImplemented
}

// DeleteManagedAgent deletes a managed agent, its identity, its grants and
// its pairing tokens. Deleting one that does not exist is not an error.
func (adminServer *AdminServer) DeleteManagedAgent(accountID, name string) error {
	return ErrNotImplemented
}

// ManagedAgentStates lists every managed agent of every account.
func (adminServer *AdminServer) ManagedAgentStates() ([]ManagedAgentState, error) {
	return nil, ErrNotImplemented
}

// SetSignInVerifier sets the verifier of POST /api/v1/agents/signin.
// Without one every sign-in is refused.
func (adminServer *AdminServer) SetSignInVerifier(v SignInVerifier) {}
