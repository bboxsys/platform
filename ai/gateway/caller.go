package gateway

import (
	"context"
	"errors"
	"net/http"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
)

// Kinds of caller.
const (
	// CallerUser is a person who signed in: a user record of the account.
	CallerUser = "user"
	// CallerMachine is an agent or a service identity of the account.
	CallerMachine = "machine"
	// CallerUnknown is a valid token whose identity is not on record, or
	// any caller when the gateway has no identity store.
	CallerUnknown = "unknown"
)

// Caller is who made a request.
type Caller struct {
	// Account is the request's account.
	Account string
	// Identity is the key of the caller's grant and the usage records'
	// user_id: a user's store id ({accountID}:{email}), or the public key
	// of an agent, a service or an identity not on record.
	Identity string
	// Kind is CallerUser, CallerMachine or CallerUnknown.
	Kind string
	// Admin is true for an account administrator: a user of the request's
	// account with the administrator role. Agents and services never are,
	// whatever their roles.
	Admin bool
	// KeyID is the gateway key the request authenticated with; empty for
	// a platform token. A key may call models but never manage keys.
	KeyID string
}

var errNoCaller = errors.New("the request carries no account or identity")

type callerKey struct{}

// withCaller records a caller the gateway authenticated itself (a gateway
// key, keys.go), which resolveCaller then returns as it is.
func withCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// callerFromContext returns the caller withCaller recorded.
func callerFromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// resolveCaller tells who a bearer-authenticated request comes from. The
// Bearer middleware leaves the token's subject, the identity's NATS public
// key, as the context's user id. The identity store tells a user (it has
// an email and is keyed by its store id) from an agent or a service (no
// email, keyed by its public key). This is the rule Brian's knowledge
// service follows; keep the two alike.
func resolveCaller(ctx context.Context, ids IdentityStore) (Caller, error) {
	if c, ok := callerFromContext(ctx); ok {
		return c, nil
	}
	account, key := admin.AccountIDFromContext(ctx), admin.UserIDFromContext(ctx)
	if account == "" || key == "" {
		return Caller{Account: account, Identity: key, Kind: CallerUnknown}, errNoCaller
	}
	c, _ := identityCaller(ids, account, key)
	return c, nil
}

// identityCaller is the caller an account's public key stands for, by the
// rule resolveCaller describes. onRecord is false when the identity store
// does not know the key, or when there is no identity store; the caller is
// then CallerUnknown, keyed by its public key and never an administrator.
func identityCaller(ids IdentityStore, account, publicKey string) (c Caller, onRecord bool) {
	c = Caller{Account: account, Identity: publicKey, Kind: CallerUnknown}
	if ids == nil {
		return c, false
	}
	u, err := ids.GetUserByPublicKey(account, publicKey)
	if err != nil || u == nil || u.PublicKey != publicKey {
		return c, false
	}
	if u.Email == "" {
		c.Kind = CallerMachine
		return c, true
	}
	c.Kind = CallerUser
	c.Identity = u.ID
	if c.Identity == "" {
		c.Identity = account + ":" + u.Email
	}
	c.Admin = user.HasRole(u.Roles, user.RoleAdministrator)
	return c, true
}

// callerFromRequest resolves the caller and answers 401 itself when the
// request carries none.
func (s *Server) callerFromRequest(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	c, err := resolveCaller(r.Context(), s.opts.IdentityStore)
	if err != nil {
		writeError(w, http.StatusUnauthorized, errAuthentication, "authentication is required")
		return c, false
	}
	return c, true
}

// access is what a caller may call.
type access struct {
	// granted is false for a caller with neither administrator rights nor
	// a grant: every model route answers 403.
	granted bool
	// all is true for an administrator and for a grant that lists "*".
	all     bool
	aliases map[string]bool
}

func (a access) allows(alias string) bool {
	return a.all || a.aliases[alias]
}

// accessOf merges the caller's static and stored grants. An account
// administrator may call every alias.
func (s *Server) accessOf(c Caller) (access, error) {
	if c.Admin {
		return access{granted: true, all: true}, nil
	}
	a := access{aliases: map[string]bool{}}
	add := func(aliases []string) {
		a.granted = true
		for _, alias := range aliases {
			if alias == AllAliases {
				a.all = true
			}
			a.aliases[alias] = true
		}
	}
	if static, ok := s.static[c.Identity]; ok {
		add(static)
	}
	g, err := s.getGrant(c.Identity)
	switch {
	case err == nil:
		add(g.Aliases)
	case !errors.Is(err, errGrantNotFound):
		return access{}, err
	}
	return a, nil
}

// AllAliases in a grant allows every alias.
const AllAliases = "*"

// Grant is a stored grant: the aliases one identity may call, its
// budget, and who set them.
type Grant struct {
	Identity string   `json:"identity"`
	Aliases  []string `json:"aliases"`
	// Budget, when set, replaces the configuration's default budget for
	// this identity; a budget with no limits exempts it from the default.
	Budget    *Budget `json:"budget,omitempty"`
	UpdatedBy string  `json:"updated_by,omitempty"`
	UpdatedAt string  `json:"updated_at,omitempty"`
	// ManagedBy names what defines a managed grant (a BrianAgent); the
	// grant routes refuse to change one.
	ManagedBy string `json:"managed_by,omitempty"`
}

// PutManagedGrant writes a managed grant. Contract stub.
func (s *Server) PutManagedGrant(g Grant) error { return errNotImplemented }

// DeleteManagedGrant removes a managed grant. Contract stub.
func (s *Server) DeleteManagedGrant(identity string) error { return errNotImplemented }

var errNotImplemented = errors.New("gateway: not implemented")

const grantPrefix = "gateway_grant:"

var errGrantNotFound = errors.New("gateway: no grant")

func (s *Server) getGrant(identity string) (Grant, error) {
	var g Grant
	err := s.st.GetOne(grantPrefix+identity, &g)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return g, errGrantNotFound
	}
	return g, err
}

func (s *Server) putGrant(g Grant) error {
	return s.st.PutOne(grantPrefix+g.Identity, g)
}

func (s *Server) deleteGrant(identity string) (bool, error) {
	if _, err := s.getGrant(identity); errors.Is(err, errGrantNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, s.st.DeleteOneByKey(grantPrefix + identity)
}

func (s *Server) storedGrants() ([]Grant, error) {
	var gs []Grant
	if err := s.st.Get(grantPrefix, &gs); err != nil {
		return nil, err
	}
	return gs, nil
}
