package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resolveOver serves POST /api/v1/identities/resolve from ids, as the admin
// server does, and counts nothing: away makes it a server that is closing.
func resolveOver(t *testing.T, ids *identities, away *atomic.Bool) *installation.Identities {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var in admin.ResolveRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := admin.ResolveAnswer{Identities: []admin.ResolvedIdentity{}}
		if ids.accounts[in.AccountID] {
			out.Account = &admin.ResolvedAccount{ID: in.AccountID}
			for _, k := range in.PublicKeys {
				if u := ids.users[k]; u != nil && u.AccountID == in.AccountID {
					kind := admin.IdentityKindUser
					if u.Email == "" {
						kind = admin.IdentityKindAgent
					}
					out.Identities = append(out.Identities, admin.ResolvedIdentity{AccountID: u.AccountID, PublicKey: k, Kind: kind, ID: u.ID, Email: u.Email, Roles: u.Roles})
				}
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	remote, err := installation.NewIdentities(installation.IdentitiesOptions{AdminURL: srv.URL, Client: srv.Client(),
		Token: func() (string, error) { return "token", nil }})
	require.NoError(t, err)
	return remote
}

// TestAGatewayApartRefusesWhomNobodyKnows: with the identities of another
// process a caller of an account nobody has is refused, as with the store,
// on the gateway's routes and on a host's: only silence is a 503.
func TestAGatewayApartRefusesWhomNobodyKnows(t *testing.T) {
	var away atomic.Bool
	f := newFixture(t, func(o *Options) {
		o.TrustAllAccounts = true
		o.IdentityStore = resolveOver(t, o.IdentityStore.(*identities), &away)
	})
	_, err := f.gw.opts.IdentityStore.GetAccountByID(f.stranger.account)
	require.ErrorIs(t, err, admin.ErrNoAccount)
	assert.False(t, errors.Is(err, admin.ErrIdentitiesUnavailable))
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.tenant.identity, Aliases: []string{"embed"}}))
	f.gw.HandleCaller(http.MethodPost, "/export", func(w http.ResponseWriter, _ *http.Request, _ Caller) { w.WriteHeader(http.StatusNoContent) })
	ask := func(method, path string, who identity) int {
		r := httptest.NewRequest(method, path, http.NoBody)
		r.Header.Set("Authorization", "Bearer "+who.token)
		rr := httptest.NewRecorder()
		f.gw.Router.ServeHTTP(rr, r)
		if rr.Code == http.StatusServiceUnavailable {
			assert.Equal(t, "5", rr.Header().Get("Retry-After"))
		}
		return rr.Code
	}
	later := newAccount(t)
	latecomer := mint(t, f.ids, later, "later@example.com", false, user.RoleUser)

	assert.Equal(t, http.StatusNoContent, ask(http.MethodPost, "/export", f.user))
	assert.Equal(t, http.StatusNoContent, ask(http.MethodPost, "/export", f.tenant), "an account of the installation")
	assert.Equal(t, http.StatusOK, ask(http.MethodGet, "/v1/models", f.user))
	assert.Equal(t, http.StatusUnauthorized, ask(http.MethodPost, "/export", f.stranger))
	assert.Equal(t, http.StatusUnauthorized, ask(http.MethodGet, "/v1/models", f.stranger))
	away.Store(true)
	assert.Equal(t, http.StatusServiceUnavailable, ask(http.MethodPost, "/export", latecomer), "an account it cannot ask about")
	assert.Equal(t, http.StatusServiceUnavailable, ask(http.MethodGet, "/v1/models", latecomer))
}
