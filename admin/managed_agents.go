package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bboxsys/platform/user"
)

// Managed agents: docs/AGENT_PAIRING_AND_SECRETS.md.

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
// its secret grants (managed; grants it no longer lists go). A name an
// unmanaged agent of the account has is ErrAgentNameTaken.
func (adminServer *AdminServer) ApplyManagedAgent(m ManagedAgent) (ManagedAgentState, error) {
	if err := validManagedAgent(m); err != nil {
		return ManagedAgentState{}, err
	}
	if a, err := adminServer.st.GetAccountByID(m.AccountID); err != nil || a.ID == "" {
		return ManagedAgentState{}, fmt.Errorf("managed agent %s: no such account", m.Name)
	}
	secrets := slices.Clone(m.Secrets)
	slices.Sort(secrets)
	secrets = slices.Compact(secrets)

	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(m.AccountID, m.Name)
	switch {
	case err == nil && agent.ManagedBy == "":
		return ManagedAgentState{}, ErrAgentNameTaken
	case err == nil:
		rolesChanged := !slices.Equal(agent.Roles, m.Roles)
		agent.ManagedBy, agent.Kind, agent.ManagedSecrets = m.ManagedBy, m.Kind, secrets
		if rolesChanged {
			agent.Roles = slices.Clone(m.Roles)
			kp, err := adminServer.st.GetAccountKeyPair(m.AccountID)
			if err != nil {
				return ManagedAgentState{}, err
			}
			if err := agent.Reissue(kp); err != nil {
				return ManagedAgentState{}, err
			}
		}
	case errors.Is(err, errAgentNotFound):
		kp, err := adminServer.st.GetAccountKeyPair(m.AccountID)
		if err != nil {
			return ManagedAgentState{}, err
		}
		agent, err = user.NewAgent(&user.UserConfig{
			AccountID: m.AccountID,
			HostID:    adminServer.st.freeAgentKey(m.AccountID, m.Name),
			Roles:     slices.Clone(m.Roles),
		}, kp)
		if err != nil {
			return ManagedAgentState{}, err
		}
		agent.Name, agent.ManagedBy, agent.Kind, agent.ManagedSecrets = m.Name, m.ManagedBy, m.Kind, secrets
	default:
		return ManagedAgentState{}, err
	}
	if err := adminServer.st.PutAgent(m.AccountID, agent); err != nil {
		return ManagedAgentState{}, err
	}
	if err := adminServer.syncManagedGrants(m.AccountID, agent); err != nil {
		return ManagedAgentState{}, err
	}
	adminServer.Logger.InfoE().Str("accountID", m.AccountID).Str("agent", m.Name).Str("kind", m.Kind).Str("managedBy", m.ManagedBy).Int("secrets", len(secrets)).Msg("managed agent applied")
	return adminServer.managedAgentState(m.AccountID, agent), nil
}

func validManagedAgent(m ManagedAgent) error {
	switch {
	case m.AccountID == "":
		return errors.New("managed agent: account_id is required")
	case !ValidName(m.Name):
		return ErrAgentNameInvalid
	case m.ManagedBy == "":
		return errors.New("managed agent: managed_by is required")
	case m.Kind != AgentKindKubernetes && m.Kind != AgentKindHost:
		return errors.New("managed agent: kind is kubernetes or host")
	}
	if err := validateRoles(m.Roles); err != nil {
		return err
	}
	for _, s := range m.Secrets {
		if !ValidName(s) {
			return fmt.Errorf("managed agent: secret %q is not a DNS label", s)
		}
	}
	return nil
}

// DeleteManagedAgent deletes a managed agent, its identity, its grants and
// its pairing tokens. Deleting one that does not exist is not an error;
// an agent the console or a pairing created is ErrAgentNotManaged. Its
// gateway grant is the host's to remove (gateway.Server.DeleteManagedGrant).
func (adminServer *AdminServer) DeleteManagedAgent(accountID, name string) error {
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(accountID, name)
	if errors.Is(err, errAgentNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if agent.ManagedBy == "" {
		return ErrAgentNotManaged
	}
	if err := adminServer.deleteAgentData(accountID, agent); err != nil {
		return err
	}
	adminServer.Logger.InfoE().Str("accountID", accountID).Str("agent", name).Str("managedBy", agent.ManagedBy).Msg("managed agent deleted")
	return nil
}

// deleteAgentData deletes an agent's identity, its secret grants, its
// pairing tokens and its last-seen record.
func (adminServer *AdminServer) deleteAgentData(accountID string, agent *user.Agent) error {
	if err := adminServer.st.DeleteAgent(accountID, agent.HostID); err != nil {
		return err
	}
	if err := adminServer.deleteGrantsOf(accountID, agent.PublicKey); err != nil {
		return err
	}
	if agent.Name != "" {
		if err := adminServer.deletePairingTokensFor(accountID, agent.Name); err != nil {
			return err
		}
	}
	_ = adminServer.st.DeleteScoped(accountID, lastSeenPrefix, agent.PublicKey)
	return nil
}

// ManagedAgentStates lists every managed agent of every account.
func (adminServer *AdminServer) ManagedAgentStates() ([]ManagedAgentState, error) {
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		return nil, err
	}
	out := []ManagedAgentState{}
	for _, a := range *accounts {
		states, err := adminServer.managedAgentStatesOf(a.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, states...)
	}
	return out, nil
}

func (adminServer *AdminServer) managedAgentStatesOf(accountID string) ([]ManagedAgentState, error) {
	agents, err := adminServer.st.GetAgents(accountID)
	if err != nil {
		return nil, err
	}
	out := []ManagedAgentState{}
	for i := range *agents {
		if a := &(*agents)[i]; a.ManagedBy != "" {
			out = append(out, adminServer.managedAgentState(accountID, a))
		}
	}
	return out, nil
}

func (adminServer *AdminServer) managedAgentState(accountID string, a *user.Agent) ManagedAgentState {
	st := ManagedAgentState{
		ManagedAgent: ManagedAgent{
			AccountID: accountID,
			Name:      a.Name,
			ManagedBy: a.ManagedBy,
			Kind:      a.Kind,
			Roles:     a.Roles,
			Secrets:   a.ManagedSecrets,
		},
		PublicKey: a.PublicKey,
		Paired:    !a.PairedAt.IsZero(),
		LastSeen:  adminServer.st.agentLastSeen(accountID, a.PublicKey),
	}
	for _, name := range a.ManagedSecrets {
		if _, err := adminServer.getSecret(accountID, name); err != nil {
			st.MissingSecrets = append(st.MissingSecrets, name)
		}
	}
	return st
}

// SetSignInVerifier sets the verifier of POST /api/v1/agents/signin.
// Without one every sign-in is refused.
func (adminServer *AdminServer) SetSignInVerifier(v SignInVerifier) {
	adminServer.signInMu.Lock()
	defer adminServer.signInMu.Unlock()
	adminServer.signIn = v
}

func (adminServer *AdminServer) signInVerifier() SignInVerifier {
	adminServer.signInMu.RLock()
	defer adminServer.signInMu.RUnlock()
	return adminServer.signIn
}

// GetManagedAgents serves GET /api/v1/managed-agents: the managed agents
// of the caller's account, of every account for a super administrator.
func (adminServer *AdminServer) GetManagedAgents(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if !c.manages(c.Account) {
		writeErrorJSON(w, http.StatusForbidden, "an account administrator is required")
		return
	}
	var states []ManagedAgentState
	var err error
	if c.Super {
		states, err = adminServer.ManagedAgentStates()
	} else {
		states, err = adminServer.managedAgentStatesOf(c.Account)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("managed agents: list failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the managed agents could not be read")
		return
	}
	writeList(w, r, states, func(a, b ManagedAgentState) bool {
		if a.AccountID != b.AccountID {
			return a.AccountID < b.AccountID
		}
		return a.Name < b.Name
	})
}

// refuseManagedAgent answers 409 for a managed agent and reports whether
// it did.
func refuseManagedAgent(w http.ResponseWriter, a *user.Agent) bool {
	if a == nil || a.ManagedBy == "" {
		return false
	}
	writeErrorJSON(w, http.StatusConflict, "managed by "+a.ManagedBy)
	return true
}
