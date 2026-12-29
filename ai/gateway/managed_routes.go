package gateway

import (
	"errors"
	"net/http"
	"strings"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/apicontract"
	"github.com/gorilla/mux"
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
// /api/v1/gateway/managed-grants/{identity}: PutManagedGrant. What that
// refuses is told apart here, so that a 400 is always about what was sent.
func (s *Server) handlePutManagedGrant(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	var in ManagedGrantInput
	if st := decodeBody(w, r, &in); st != 0 {
		return
	}
	if why := s.refusedManagedGrant(in); why != "" {
		s.Logger.WarnE().Str("identity", identity).Str("by", admin.UserIDFromContext(r.Context())).Str("reason", why).Msg("gateway: managed grant refused")
		writeError(w, http.StatusBadRequest, errInvalid, why)
		return
	}
	err := s.putManagedGrant(Grant{Identity: identity, Aliases: in.Aliases, Budget: in.Budget, ManagedBy: in.ManagedBy}, admin.UserIDFromContext(r.Context()))
	if s.managedGrantFailed(w, err, "gateway: storing a managed grant") {
		return
	}
	g, err := s.getGrant(identity)
	if s.managedGrantFailed(w, err, "gateway: reading a managed grant") {
		return
	}
	writeJSON(w, http.StatusOK, GrantInfo{Identity: g.Identity, Aliases: append([]string{}, g.Aliases...), Budget: g.Budget, UpdatedBy: g.UpdatedBy, UpdatedAt: g.UpdatedAt, ManagedBy: g.ManagedBy})
}

// refusedManagedGrant is why PutManagedGrant would refuse what was sent, ""
// when it would not.
func (s *Server) refusedManagedGrant(in ManagedGrantInput) string {
	if strings.TrimSpace(in.ManagedBy) == "" {
		return "managed_by is required"
	}
	aliases := s.catalog().cfg.Aliases
	for _, a := range cleanAliases(in.Aliases) {
		if _, ok := aliases[a]; !ok && a != AllAliases {
			return "aliases names an alias the gateway does not have: " + a
		}
	}
	if _, field, err := cleanBudget(in.Budget); err != nil {
		return field + " " + err.Error()
	}
	return ""
}

// managedGrantFailed answers an error of the managed grants: 409 for a
// grant an administrator set, else 500. It reports whether there was one.
func (s *Server) managedGrantFailed(w http.ResponseWriter, err error, what string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotManaged):
		writeError(w, http.StatusConflict, errInvalid, "an administrator set this identity's grant")
	default:
		s.Logger.ErrorE().Err(err).Msg(what)
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not change the grant")
	}
	return true
}

// handleDeleteManagedGrant serves DELETE
// /api/v1/gateway/managed-grants/{identity}: DeleteManagedGrant.
func (s *Server) handleDeleteManagedGrant(w http.ResponseWriter, r *http.Request) {
	identity := mux.Vars(r)["identity"]
	if !validIdentity(identity) {
		writeError(w, http.StatusBadRequest, errInvalid, "the identity is not valid")
		return
	}
	_, err := s.getGrant(identity)
	there := err == nil
	if errors.Is(err, errGrantNotFound) {
		err = nil
	}
	if err == nil {
		err = s.deleteManagedGrant(identity, admin.UserIDFromContext(r.Context()))
	}
	if s.managedGrantFailed(w, err, "gateway: deleting a managed grant") {
		return
	}
	writeJSON(w, http.StatusOK, GrantDeleted{Identity: identity, Deleted: there})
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
