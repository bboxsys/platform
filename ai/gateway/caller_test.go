package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// awayIdentities is an identity store that stops answering after reads
// lookups of an identity.
type awayIdentities struct {
	IdentityStore
	err   error
	reads int
}

func (a *awayIdentities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if a.reads--; a.reads < 0 && a.err != nil {
		return nil, a.err
	}
	return a.IdentityStore.GetUserByPublicKey(accountID, publicKey)
}

var errIdentitiesAway = fmt.Errorf("asking: %w", admin.ErrIdentitiesUnavailable)

// A caller whose identity cannot be told now gets a 503 in the gateway's
// error shape from every route that asks who calls, whether the bearer
// check or the handler finds out.
func TestACallerWhoseIdentityIsAwayIsNoRefusal(t *testing.T) {
	ids := &awayIdentities{}
	f := newFixture(t, func(o *Options) { ids.IdentityStore, o.IdentityStore = o.IdentityStore, ids })
	get := func(path string, id identity) *http.Response {
		req, err := http.NewRequest(http.MethodGet, f.http.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+id.token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	for _, path := range []string{"/v1/models", "/api/v1/gateway/keys", "/api/v1/gateway/spend", "/api/v1/gateway/grants", "/api/v1/gateway/aliases"} {
		ids.err = nil
		assert.Equal(t, http.StatusOK, get(path, f.admin).StatusCode, path)
		for reads := range 2 {
			ids.err, ids.reads = errIdentitiesAway, reads
			resp := get(path, f.admin)
			assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s after %d reads", path, reads)
			assert.Equal(t, "5", resp.Header.Get("Retry-After"), "%s after %d reads", path, reads)
			if reads == 1 {
				var body struct {
					Error struct {
						Type string `json:"type"`
					} `json:"error"`
				}
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
				assert.Equal(t, errInternal, body.Error.Type, path)
			}
		}
	}
}

func TestResolveCallerSaysWhenItCannotTell(t *testing.T) {
	f := newFixture(t)
	ids := &awayIdentities{IdentityStore: f.ids, err: errIdentitiesAway}
	id := admin.NewID(admin.IDConfig{Logger: f.gw.Logger})
	auth := admin.NewAuth(admin.AuthConfig{Logger: f.gw.Logger, TrustedAccounts: []string{f.home.id}})
	var ctx context.Context
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+f.admin.token)
	r.Header.Set(AccountHeader, f.home.id)
	id.Middleware(auth.Bearer(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), r)
	require.NotNil(t, ctx)

	c, err := resolveCaller(ctx, ids)
	assert.ErrorIs(t, err, admin.ErrIdentitiesUnavailable)
	assert.False(t, c.Admin)
	// Any other failure is an identity not on record, as before.
	ids.err = errors.New("the store is broken")
	c, err = resolveCaller(ctx, ids)
	require.NoError(t, err)
	assert.Equal(t, CallerUnknown, c.Kind)
	ids.err = nil
	c, err = resolveCaller(ctx, ids)
	require.NoError(t, err)
	assert.True(t, c.Admin)
}

// The model routes say so too when the second lookup, the call's own, finds
// the store away, before a byte of the body is read.
func TestAModelCallWhoseCallerIsAwayIsNoRefusal(t *testing.T) {
	ids := &awayIdentities{}
	f := newFixture(t, func(o *Options) { ids.IdentityStore, o.IdentityStore = o.IdentityStore, ids })
	for _, path := range []string{"/v1/embeddings", "/api/v1/rerank", "/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens"} {
		for reads := range 2 {
			ids.err, ids.reads = errIdentitiesAway, reads
			r := httptest.NewRequest(http.MethodPost, path, http.NoBody)
			r.Header.Set("Authorization", "Bearer "+f.user.token)
			rr := httptest.NewRecorder()
			f.gw.Router.ServeHTTP(rr, r)
			assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "%s after %d reads", path, reads)
			assert.Equal(t, "5", rr.Header().Get("Retry-After"), "%s after %d reads", path, reads)
		}
	}
}
