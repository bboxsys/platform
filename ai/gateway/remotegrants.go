package gateway

// RemoteGrants writes managed grants over the gateway's own routes, as an
// identity with agents.manage: the methods of Server.
type RemoteGrants struct{ o RemoteOptions }

// NewRemoteGrants is a RemoteGrants over /api/v1/gateway/managed-grants.
func NewRemoteGrants(o RemoteOptions) *RemoteGrants { return &RemoteGrants{o: o} }

// PutManagedGrant writes a managed grant (Server.PutManagedGrant).
func (g *RemoteGrants) PutManagedGrant(grant Grant) error { return errNotBuilt }

// DeleteManagedGrant removes one (Server.DeleteManagedGrant).
func (g *RemoteGrants) DeleteManagedGrant(identity string) error { return errNotBuilt }
