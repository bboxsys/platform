package gateway

import (
	"net/http"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/apicontract"
)

// ManagedGrantInput is the body of PUT
// /api/v1/gateway/managed-grants/{identity}.
type ManagedGrantInput struct {
	Aliases []string `json:"aliases"`
	Budget  *Budget  `json:"budget"`
	// ManagedBy names what defines the grant.
	ManagedBy string `json:"managed_by"`
}

// addManagedRoutes registers the routes of the managed grants, for the
// holders of agents.manage alone.
func (s *Server) addManagedRoutes(handle routeHandle) {
	const path = adminBase + "/managed-grants/{identity}"
	handle(http.MethodPut, path, s.requireCapability(admin.CapabilityAgentsManage, s.handlePutManagedGrant))
	handle(http.MethodDelete, path, s.requireCapability(admin.CapabilityAgentsManage, s.handleDeleteManagedGrant))
}

// handlePutManagedGrant serves PUT
// /api/v1/gateway/managed-grants/{identity}: PutManagedGrant.
func (s *Server) handlePutManagedGrant(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, errInternal, "not built yet")
}

// handleDeleteManagedGrant serves DELETE
// /api/v1/gateway/managed-grants/{identity}: DeleteManagedGrant.
func (s *Server) handleDeleteManagedGrant(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, errInternal, "not built yet")
}

// managedOperations describes the routes of the managed grants.
func managedOperations() []apicontract.Operation {
	const (
		path   = adminBase + "/managed-grants/{identity}"
		holder = "For a service that holds the capability agents.manage, and nobody else: an administrator changes the other grants. "
	)
	return []apicontract.Operation{
		{
			Method: http.MethodPut, Path: path, ID: "putGatewayManagedGrant",
			RequestSchema:  apicontract.Schema[ManagedGrantInput](),
			Summary:        "Set a managed grant",
			Description:    holder + "Body {aliases, budget, managed_by}; \"*\" allows every alias. A grant an administrator set answers 409.",
			ResponseSchema: apicontract.Schema[GrantInfo](),
		},
		{
			Method: http.MethodDelete, Path: path, ID: "deleteGatewayManagedGrant",
			Summary:        "Remove a managed grant",
			Description:    holder + "deleted is false when there was none. A grant an administrator set answers 409.",
			ResponseSchema: apicontract.Schema[GrantDeleted](),
		},
	}
}
