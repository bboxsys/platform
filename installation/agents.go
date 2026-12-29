package installation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/bboxsys/platform/admin/client"
)

const (
	managedAgentsPath = "/api/v1/managed-agents"
	managedAgentPath  = managedAgentsPath + "/{account}/{name}"
)

// StatusError is an answer that refuses what was sent: the same request
// again ends the same. It does not wrap ErrUnavailable. Why is in the log of
// the service that answered.
type StatusError struct {
	// Route is the method and the path as Call wrote it.
	Route  string
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s: refused (%d)", e.Route, e.Status) }

// Agents applies managed agents over the admin server's routes, as an
// identity with agents.manage: the methods of admin.AdminServer. An error is
// client.ErrAgentNameTaken, client.ErrAgentNotManaged, a *StatusError for
// what the admin server refuses, or wraps ErrUnavailable.
type Agents struct{ o ClientOptions }

// NewAgents is an Agents over /api/v1/managed-agents.
func NewAgents(o ClientOptions) *Agents { return &Agents{o: o} }

// ApplyManagedAgent creates or changes a managed agent.
func (a *Agents) ApplyManagedAgent(m client.ManagedAgent) (client.ManagedAgentState, error) {
	const route = http.MethodPut + " " + managedAgentPath
	ans, err := Send(context.Background(), a.o, Call{
		Method: http.MethodPut, Path: managedAgentPath, Vars: map[string]string{"account": m.AccountID, "name": m.Name}, Body: m,
	})
	if err != nil {
		return client.ManagedAgentState{}, err
	}
	switch ans.Status {
	case http.StatusOK:
	case http.StatusConflict:
		return client.ManagedAgentState{}, client.ErrAgentNameTaken
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return client.ManagedAgentState{}, &StatusError{Route: route, Status: ans.Status}
	default:
		return client.ManagedAgentState{}, unexpected(route, ans.Status)
	}
	var state client.ManagedAgentState
	if err := ans.Decode(&state); err != nil {
		return client.ManagedAgentState{}, err
	}
	if state.AccountID != m.AccountID || state.Name != m.Name || state.PublicKey == "" {
		return client.ManagedAgentState{}, fmt.Errorf("%s: %w: the answer is of another agent", route, ErrUnavailable)
	}
	return state, nil
}

// DeleteManagedAgent deletes one; one that does not exist is no error.
func (a *Agents) DeleteManagedAgent(accountID, name string) error {
	const route = http.MethodDelete + " " + managedAgentPath
	ans, err := Send(context.Background(), a.o, Call{
		Method: http.MethodDelete, Path: managedAgentPath, Vars: map[string]string{"account": accountID, "name": name},
	})
	if err != nil {
		return err
	}
	switch ans.Status {
	case http.StatusOK:
	case http.StatusConflict:
		return client.ErrAgentNotManaged
	case http.StatusBadRequest:
		return &StatusError{Route: route, Status: ans.Status}
	default:
		return unexpected(route, ans.Status)
	}
	var gone struct {
		Name    string `json:"name"`
		Deleted *bool  `json:"deleted"`
	}
	if err := ans.Decode(&gone); err != nil {
		return err
	}
	if gone.Name != name || gone.Deleted == nil {
		return fmt.Errorf("%s: %w: the answer is of another agent", route, ErrUnavailable)
	}
	return nil
}

// ManagedAgentStates lists every managed agent of every account: the whole
// list or an error, never a part of it.
func (a *Agents) ManagedAgentStates() ([]client.ManagedAgentState, error) { return a.states(true) }

// ManagedAgentStatesWithoutSections is ManagedAgentStates without each
// agent's Config: its version and generation are there.
func (a *Agents) ManagedAgentStatesWithoutSections() ([]client.ManagedAgentState, error) {
	return a.states(false)
}

func (a *Agents) states(sections bool) ([]client.ManagedAgentState, error) {
	const route = http.MethodGet + " " + managedAgentsPath
	c := Call{Method: http.MethodGet, Path: managedAgentsPath}
	if !sections {
		c.Query = url.Values{"sections": {"false"}}
	}
	ans, err := Send(context.Background(), a.o, c)
	if err != nil {
		return nil, err
	}
	if ans.Status != http.StatusOK {
		return nil, unexpected(route, ans.Status)
	}
	var states []client.ManagedAgentState
	if err := ans.Decode(&states); err != nil {
		return nil, err
	}
	if states == nil { // null is no list
		return nil, fmt.Errorf("%s: %w: the answer is no list", route, ErrUnavailable)
	}
	for _, s := range states {
		if s.AccountID == "" || s.Name == "" || s.ManagedBy == "" || s.PublicKey == "" {
			return nil, fmt.Errorf("%s: %w: the answer lists something that is no managed agent", route, ErrUnavailable)
		}
	}
	return states, nil
}

// AccountExists reports whether the account is there: true when it could
// not be asked, since the apply that follows says why. It asks POST
// /api/v1/identities/resolve, so the identity needs identities.resolve too.
func (a *Agents) AccountExists(accountID string) bool {
	ans, err := Send(context.Background(), a.o, Call{
		Method: http.MethodPost, Path: "/api/v1/identities/resolve",
		// The question needs a name; what is asked is the account.
		Body: client.ResolveRequest{AccountID: accountID, Services: []string{"account"}},
	})
	if err != nil || ans.Status != http.StatusOK {
		return true
	}
	// Only the answer to the question says no: a null account beside the
	// identities found.
	var got struct {
		Account    json.RawMessage   `json:"account"`
		Identities []json.RawMessage `json:"identities"`
	}
	if ans.Decode(&got) != nil || got.Identities == nil {
		return true
	}
	return string(got.Account) != "null"
}

// unexpected is an answer the route does not give: nothing is known.
func unexpected(route string, status int) error {
	return fmt.Errorf("%s: %w: status %d", route, ErrUnavailable, status)
}
