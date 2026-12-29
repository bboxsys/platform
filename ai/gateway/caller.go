package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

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
	// readOnly is set for a user whose record is a viewer's
	// (user.ReadOnly), a gateway key of one included.
	readOnly bool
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
//
// An error that wraps admin.ErrIdentitiesUnavailable says that who calls
// cannot be told now: the answer is writeCallerUnavailable's 503, never a
// 401, and the caller is never taken for one without rights.
func resolveCaller(ctx context.Context, ids IdentityStore) (Caller, error) {
	if c, ok := callerFromContext(ctx); ok {
		return c, nil
	}
	account, key := admin.AccountIDFromContext(ctx), admin.UserIDFromContext(ctx)
	if account == "" || key == "" {
		return Caller{Account: account, Identity: key, Kind: CallerUnknown}, errNoCaller
	}
	c, _, err := readIdentity(ids, account, key)
	if err != nil {
		return c, err
	}
	// A platform API key acts as its identity with its grants, and like a
	// gateway key never administers or manages keys.
	if id := admin.APIKeyFromContext(ctx); id != "" {
		c.Admin = false
		c.KeyID = id
	}
	return c, nil
}

// identityCaller is the caller an account's public key stands for, by the
// rule resolveCaller describes. onRecord is false when the identity store
// does not know the key, or when there is no identity store; the caller is
// then CallerUnknown, keyed by its public key and never an administrator.
func identityCaller(ids IdentityStore, account, publicKey string) (c Caller, onRecord bool) {
	c, onRecord, _ = readIdentity(ids, account, publicKey)
	return c, onRecord
}

// readIdentity is identityCaller that says when the identity store cannot
// tell now (admin.ErrIdentitiesUnavailable). Every other failure of the
// store is an identity not on record, as before.
func readIdentity(ids IdentityStore, account, publicKey string) (c Caller, onRecord bool, err error) {
	c = Caller{Account: account, Identity: publicKey, Kind: CallerUnknown}
	if ids == nil {
		return c, false, nil
	}
	u, err := ids.GetUserByPublicKey(account, publicKey)
	if errors.Is(err, admin.ErrIdentitiesUnavailable) {
		return c, false, err
	}
	if err != nil || u == nil || u.PublicKey != publicKey {
		return c, false, nil
	}
	if u.Email == "" {
		c.Kind = CallerMachine
		return c, true, nil
	}
	c.Kind = CallerUser
	c.Identity = u.ID
	if c.Identity == "" {
		c.Identity = account + ":" + u.Email
	}
	c.Admin = user.HasRole(u.Roles, user.RoleAdministrator)
	c.readOnly = user.ReadOnly(u.Roles)
	return c, true, nil
}

// callerFromRequest resolves the caller and answers 401 itself when the
// request carries none, and 503 when it cannot be told now.
func (s *Server) callerFromRequest(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	c, err := resolveCaller(r.Context(), s.opts.IdentityStore)
	if errors.Is(err, admin.ErrIdentitiesUnavailable) {
		writeCallerUnavailable(w)
		return c, false
	}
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

// ErrNotManaged is returned by DeleteManagedGrant and PutManagedGrant for
// an identity whose stored grant an administrator set: a host never
// overwrites or removes it.
var ErrNotManaged = errors.New("gateway: the identity's grant is not managed")

// PutManagedGrant writes a managed grant: g.ManagedBy names what defines
// it (a BrianAgent), and the grant routes refuse to change it. Every alias
// must exist ("*" allows all). A grant an administrator set for the same
// identity is not replaced (ErrNotManaged). A grant equal to the stored one
// (aliases, budget and ManagedBy) is not written again: its UpdatedAt stays
// the time of its last change.
func (s *Server) PutManagedGrant(g Grant) error { return s.putManagedGrant(g, "") }

// putManagedGrant is PutManagedGrant for the service with the public key by,
// "" for the host's own call.
func (s *Server) putManagedGrant(g Grant, by string) error {
	if !validIdentity(g.Identity) {
		return errors.New("gateway: managed grant: the identity is not valid")
	}
	if strings.TrimSpace(g.ManagedBy) == "" {
		return errors.New("gateway: managed grant: managed_by is required")
	}
	aliases := cleanAliases(g.Aliases)
	for _, a := range aliases {
		if _, ok := s.catalog().cfg.Aliases[a]; !ok && a != AllAliases {
			return fmt.Errorf("gateway: managed grant: no alias %q", a)
		}
	}
	budget, field, err := cleanBudget(g.Budget)
	if err != nil {
		return fmt.Errorf("gateway: managed grant: %s %w", field, err)
	}
	old, err := s.getGrant(g.Identity)
	switch {
	case err == nil && old.ManagedBy == "":
		return ErrNotManaged
	case err == nil && old.ManagedBy == g.ManagedBy && slices.Equal(cleanAliases(old.Aliases), aliases) && sameBudget(old.Budget, budget):
		// Unchanged: no write, and UpdatedAt stays the last real change.
		return nil
	case err != nil && !errors.Is(err, errGrantNotFound):
		return err
	}
	g.Aliases, g.Budget = aliases, budget
	g.UpdatedBy = g.ManagedBy
	g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.putGrant(g); err != nil {
		return err
	}
	line := s.Logger.InfoE().Str("identity", g.Identity).Strs("aliases", aliases).Bool("budget", budget != nil).Str("managedBy", g.ManagedBy)
	if by != "" {
		line = line.Str("by", by)
	}
	line.Msg("gateway: managed grant set")
	return nil
}

// sameBudget reports whether two cleaned budgets set the same limits.
func sameBudget(a, b *Budget) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.DailyUSD == b.DailyUSD && a.MonthlyUSD == b.MonthlyUSD
}

// DeleteManagedGrant removes a managed grant. An identity without a stored
// grant is not an error; one whose grant an administrator set is
// ErrNotManaged and keeps it.
func (s *Server) DeleteManagedGrant(identity string) error {
	return s.deleteManagedGrant(identity, "")
}

// deleteManagedGrant is DeleteManagedGrant for the service with the public
// key by, "" for the host's own call.
func (s *Server) deleteManagedGrant(identity, by string) error {
	g, err := s.getGrant(identity)
	if errors.Is(err, errGrantNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if g.ManagedBy == "" {
		return ErrNotManaged
	}
	if _, err := s.deleteGrant(identity); err != nil {
		return err
	}
	line := s.Logger.InfoE().Str("identity", identity).Str("managedBy", g.ManagedBy)
	if by != "" {
		line = line.Str("by", by)
	}
	line.Msg("gateway: managed grant deleted")
	return nil
}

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
