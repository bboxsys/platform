package gateway

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/mux"
)

// HandleCaller registers a route of the host's on the gateway's port, for
// a caller the gateway authenticates (a gateway key, an API key, a
// platform token) that has a grant; another is 403, and for a method that
// is no read so are a viewer and a read-only API key (Auth.Bearer, not
// BearerViewer). The handler gets the caller. Call it before Start. The
// host documents the route.
//
// A grant is what the model routes ask for: an account administrator has
// one without a stored grant, by token or gateway key. Which aliases the grant names does
// not matter here. A viewer is refused a write with a gateway key of its
// own too. The handler reads the request as it came: the gateway bounds
// neither its body nor its parameters, charges nothing and records no
// usage for it. Over NATS only paths under /api/ are reachable.
//
// It panics on a path the gateway serves itself, whatever the method, on
// one registered twice for a method, and once the gateway has started.
func (s *Server) HandleCaller(method, path string, h func(http.ResponseWriter, *http.Request, Caller)) {
	if h == nil || method == "" || !strings.HasPrefix(path, "/") {
		panic("gateway: HandleCaller needs a method, a path and a handler")
	}
	if s.Ready() {
		panic(fmt.Sprintf("gateway: HandleCaller %s %s after Start", method, path))
	}
	if s.hostRoutes[method+" "+path] {
		panic(fmt.Sprintf("gateway: HandleCaller %s %s twice", method, path))
	}
	if !s.hostPaths[path] && s.serves(path) {
		panic(fmt.Sprintf("gateway: HandleCaller %s: the gateway serves that path", path))
	}
	if s.hostRoutes == nil {
		s.hostRoutes, s.hostPaths = map[string]bool{}, map[string]bool{}
	}
	s.hostRoutes[method+" "+path], s.hostPaths[path] = true, true
	handler := func(w http.ResponseWriter, r *http.Request) {
		caller, ok := s.callerFromRequest(w, r)
		if !ok {
			return
		}
		// Bearer has refused a viewer's token already; a gateway key does
		// not pass through it.
		if caller.readOnly && !isRead(r.Method) {
			writeError(w, http.StatusForbidden, errPermission, "read only")
			return
		}
		acc, err := s.accessOf(caller)
		if err != nil {
			s.Logger.ErrorE().Err(err).Msg("gateway: reading grants")
			writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its grants")
			return
		}
		if !acc.granted {
			writeError(w, http.StatusForbidden, errPermission, "this identity has no grant on the gateway")
			return
		}
		h(w, r, caller)
	}
	s.Router.HandleFunc(path, s.withKeys(s.auth.Bearer(handler), handler)).Methods(method)
}

// isRead reports whether a method only reads, by the rule of Auth.Bearer.
func isRead(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// serves reports whether a route is registered for path, for any method.
func (s *Server) serves(path string) bool {
	var match mux.RouteMatch
	r := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: path}, Header: http.Header{}}
	return s.Router.Match(r, &match) || match.MatchErr == mux.ErrMethodMismatch
}
