package installation

import "github.com/bboxsys/platform/admin/client"

// Agents applies managed agents over the admin server's routes, as an
// identity with agents.manage: the methods of admin.AdminServer.
type Agents struct{ o ClientOptions }

// NewAgents is an Agents over /api/v1/managed-agents.
func NewAgents(o ClientOptions) *Agents { return &Agents{o: o} }

// ApplyManagedAgent creates or changes a managed agent.
func (a *Agents) ApplyManagedAgent(m client.ManagedAgent) (client.ManagedAgentState, error) {
	return client.ManagedAgentState{}, errNotBuilt
}

// DeleteManagedAgent deletes one; one that does not exist is no error.
func (a *Agents) DeleteManagedAgent(accountID, name string) error { return errNotBuilt }

// ManagedAgentStates lists every managed agent of every account.
func (a *Agents) ManagedAgentStates() ([]client.ManagedAgentState, error) { return nil, errNotBuilt }

// AccountExists reports whether the account is there: true when it could
// not be asked, since the apply that follows says why.
func (a *Agents) AccountExists(accountID string) bool { return true }
