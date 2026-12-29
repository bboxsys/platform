package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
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
// one without a stored grant, by token or gateway key. Which aliases the
// grant names does not matter here. A viewer is refused a write with a
// gateway key of its own too. The handler reads the request as it came:
// the gateway bounds neither its body nor its parameters, which are the
// host's to bound (http.MaxBytesReader), charges nothing and records no
// usage for it. Over NATS only paths under /api/ are reachable.
//
// A caller whose key, account, identity or grant could not be read is told
// so with 503 and Retry-After, and not refused: an exporter sends such a
// batch again, and drops one answered 401, 403 or 500. That takes a store
// that does not answer: nothing a caller sends brings it about. An API
// key's own record is told apart when the identity store is an
// admin.KeyReader, as *admin.Store is.
//
// It panics on a path the gateway serves itself, whatever the method, on
// one registered twice for a method, on one that is no route, and once the
// gateway has started: never while a request is served.
func (s *Server) HandleCaller(method, path string, h func(http.ResponseWriter, *http.Request, Caller)) {
	method = strings.ToUpper(method)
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
	route := s.Router.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := s.hostCaller(w, r); ok {
			h(w, r, caller)
		}
	}).Methods(method)
	if err := route.GetError(); err != nil {
		// The router would pass over it, and every request be a 404.
		panic(fmt.Sprintf("gateway: HandleCaller %s %s: %v", method, path, err))
	}
}

// hostCaller authenticates a request of a host's route, or answers it: 401
// or 403 for a caller refused, 503 for one that could not be judged.
func (s *Server) hostCaller(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	var ids IdentityStore
	noted := &notedIdentities{IdentityStore: s.opts.IdentityStore}
	if s.opts.IdentityStore != nil {
		ids = noted
	}
	var caller Caller
	var ok bool
	token := admin.BearerCredential(r.Header.Get("Authorization"))
	if IsGatewayKey(token) {
		var err error
		if caller, ok, err = s.readKeyCaller(r.Context(), token, ids); err != nil || noted.err != nil {
			s.answerUnread(w, errors.Join(err, noted.err))
			return Caller{}, false
		}
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return Caller{}, false
		}
		// Bearer refuses a viewer's write below; a key does not pass it.
		if caller.readOnly && !isRead(r.Method) {
			writeError(w, http.StatusForbidden, errPermission, "read only")
			return Caller{}, false
		}
	} else {
		// Bearer answers 401 for an identity it could not read as for one
		// not on record, so its answer is held until noted has been asked.
		held := &heldAnswer{header: http.Header{}, status: http.StatusUnauthorized}
		auth, unread := s.hostAuth(r, token, ids)
		auth.Bearer(func(w http.ResponseWriter, r *http.Request) {
			var err error
			if caller, err = resolveCaller(r.Context(), ids); err != nil {
				writeError(w, http.StatusUnauthorized, errAuthentication, "authentication is required")
				return
			}
			ok = true
		})(held, r)
		if err := errors.Join(unread, noted.err); err != nil {
			s.answerUnread(w, err)
			return Caller{}, false
		}
		if !ok {
			held.send(w)
			return Caller{}, false
		}
	}
	acc, err := s.accessOf(caller)
	if err != nil {
		s.answerUnread(w, err)
		return Caller{}, false
	}
	if !acc.granted {
		writeError(w, http.StatusForbidden, errPermission, "this identity has no grant on the gateway")
		return Caller{}, false
	}
	return caller, true
}

// hostAuth is the gateway's bearer check with the identities of ids, for
// one request. unread is set when the token's account or the API key could
// not be read; without a token there is nothing to read.
func (s *Server) hostAuth(r *http.Request, token string, ids IdentityStore) (auth *admin.Auth, unread error) {
	cfg := admin.AuthConfig{Logger: s.Logger}
	trust := func(account string) {
		if token != "" {
			unread = errors.Join(unread, s.trustAccount(account))
		}
		if s.auth.IsPublicKeyTrusted(account) {
			cfg.TrustedAccounts = append(cfg.TrustedAccounts, account)
		}
	}
	trust(admin.AccountPublicKeyFromContext(r.Context()))
	if ids != nil {
		cfg.Identities = ids
	}
	if admin.IsAPIKey(token) {
		var k admin.APIKey
		var found bool
		switch keys := s.opts.IdentityStore.(type) {
		case admin.KeyReader:
			var err error
			k, found, err = keys.ReadAPIKey(token)
			unread = errors.Join(unread, err)
			cfg.Keys = foundKey{k, found}
		case admin.KeyLookup:
			k, found = keys.LookupAPIKey(token)
			cfg.Keys = foundKey{k, found}
		}
		trust(k.AccountID)
	}
	return admin.NewAuth(cfg), unread
}

// foundKey is the answer of a KeyLookup already asked.
type foundKey struct {
	key admin.APIKey
	ok  bool
}

func (k foundKey) LookupAPIKey(string) (admin.APIKey, bool) { return k.key, k.ok }

// notedIdentities is the identity store of one request, and keeps that a
// lookup failed: who asks it takes a failure for an identity not on
// record.
type notedIdentities struct {
	IdentityStore
	err error
}

func (n *notedIdentities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	u, err := n.IdentityStore.GetUserByPublicKey(accountID, publicKey)
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
		n.err = err
	}
	return u, err
}

// heldAnswer keeps an answer until it is sent.
type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) Header() http.Header         { return h.header }
func (h *heldAnswer) WriteHeader(status int)      { h.status = status }
func (h *heldAnswer) Write(p []byte) (int, error) { return h.body.Write(p) }

func (h *heldAnswer) send(w http.ResponseWriter) {
	maps.Copy(w.Header(), h.header)
	w.WriteHeader(h.status)
	_, _ = w.Write(h.body.Bytes())
}

// unreadRetryAfter is the Retry-After, in seconds, of a caller that could
// not be judged.
const unreadRetryAfter = "5"

// answerUnread answers a request whose caller could not be judged, for err.
func (s *Server) answerUnread(w http.ResponseWriter, err error) {
	s.Logger.ErrorE().Err(err).Msg("gateway: reading the caller of a host's route")
	w.Header().Set("Retry-After", unreadRetryAfter)
	w.Header().Set("X-Should-Retry", "true")
	writeError(w, http.StatusServiceUnavailable, errInternal, "the gateway could not read who calls; try again")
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
