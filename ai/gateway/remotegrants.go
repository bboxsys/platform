package gateway

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bboxsys/platform/installation"
)

const managedGrantPath = adminBase + "/managed-grants/{identity}"

// RemoteGrants writes managed grants over the gateway's own routes, as an
// identity with agents.manage: the methods of Server.
type RemoteGrants struct{ o RemoteOptions }

// NewRemoteGrants is a RemoteGrants over /api/v1/gateway/managed-grants.
func NewRemoteGrants(o RemoteOptions) *RemoteGrants { return &RemoteGrants{o: o} }

// PutManagedGrant writes a managed grant (Server.PutManagedGrant): of g it
// sends the aliases, the budget and ManagedBy. The error is ErrNotManaged
// for a grant an administrator set, a *installation.StatusError for one the
// gateway refuses, and otherwise wraps installation.ErrUnavailable.
func (g *RemoteGrants) PutManagedGrant(grant Grant) error {
	var set GrantInfo
	err := g.send(http.MethodPut, grant.Identity, ManagedGrantInput{Aliases: grant.Aliases, Budget: grant.Budget, ManagedBy: grant.ManagedBy}, &set)
	if err != nil {
		return err
	}
	return answered(http.MethodPut, set.Identity == grant.Identity)
}

// DeleteManagedGrant removes one (Server.DeleteManagedGrant), with the
// errors of PutManagedGrant. One that is not there is no error.
func (g *RemoteGrants) DeleteManagedGrant(identity string) error {
	var gone GrantDeleted
	if err := g.send(http.MethodDelete, identity, nil, &gone); err != nil {
		return err
	}
	return answered(http.MethodDelete, gone.Identity == identity)
}

func (g *RemoteGrants) send(method, identity string, body, out any) error {
	if !validIdentity(identity) {
		return fmt.Errorf("gateway: managed grant: the identity is not valid")
	}
	a, err := installation.Send(context.Background(), g.o, installation.Call{
		Method: method, Path: managedGrantPath, Vars: map[string]string{"identity": identity}, Body: body,
	})
	if err != nil {
		return err
	}
	switch a.Status {
	case http.StatusOK:
		return a.Decode(out)
	case http.StatusConflict:
		return ErrNotManaged
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return &installation.StatusError{Route: method + " " + managedGrantPath, Status: a.Status}
	}
	return fmt.Errorf("%s %s: %w: status %d", method, managedGrantPath, installation.ErrUnavailable, a.Status)
}

// answered refuses an answer that is about another identity.
func answered(method string, same bool) error {
	if same {
		return nil
	}
	return fmt.Errorf("%s %s: %w: the answer is of another identity", method, managedGrantPath, installation.ErrUnavailable)
}
