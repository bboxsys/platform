package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/require"
)

// TestRevokeSurvivesAConcurrentUserWrite: a revoke of a user's sessions is
// not undone by a write of the same user that runs beside it, here the
// holder of the revoked token writing its own theme in a loop.
func TestRevokeSurvivesAConcurrentUserWrite(t *testing.T) {
	f := newVaultFixture(t)
	target := makeTokenTestUser(t, f.as, f.tenant, "racer@tenant.example.com", []string{user.RoleUser})
	stolen := bearerIssuedAt(t, f.as, f.tenant, &target.user.UserBase, time.Now().Add(-time.Hour))
	path := "/api/v1/users/" + target.user.ID + "/revoke-sessions"

	send := func(bearer, method, p, body string) int {
		r := httptest.NewRequest(method, p, strings.NewReader(body))
		r.Header.Set("X-Blackbox-AccountID", f.tenant)
		r.Header.Set("Authorization", "Bearer "+bearer)
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		return rr.Code
	}

	for i := 0; i < 300; i++ {
		// PutUser never lowers TokensValidAfter: the reset writes the
		// record directly.
		u, err := f.as.Store().GetUserByID(f.tenant, target.user.ID)
		require.NoError(t, err)
		u.TokensValidAfter = 0
		require.NoError(t, f.as.Store().putScopedSealed(f.tenant, "user", u.ID, u))

		var stop atomic.Bool
		var wg sync.WaitGroup
		for g := 0; g < 2; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !stop.Load() {
					send(stolen, "PUT", "/api/v1/users/me/theme", `{"theme_preference":"dark"}`)
				}
			}()
		}
		time.Sleep(time.Millisecond)
		code := send(f.tenantAdmin.bearer, "POST", path, "")
		time.Sleep(time.Millisecond)
		stop.Store(true)
		wg.Wait()
		require.Equal(t, http.StatusOK, code)

		stored, err := f.as.Store().GetUserByID(f.tenant, target.user.ID)
		require.NoError(t, err)
		if stored.TokensValidAfter == 0 {
			status := send(stolen, "GET", "/api/v1/roles", "")
			t.Fatalf("attempt %d: the revoke answered 200, the stored tokens_valid_after is 0, and a token issued an hour before it answers %d", i+1, status)
		}
	}
}

// TestUserWritesKeepTokensValidAfter: PutUser never moves the stored
// TokensValidAfter back, UpdateUser keeps it whatever its change does, and
// UpdateUser does not write back a user deleted in between.
func TestUserWritesKeepTokensValidAfter(t *testing.T) {
	f := newVaultFixture(t)
	target := makeTokenTestUser(t, f.as, f.tenant, "keeper@tenant.example.com", []string{user.RoleUser})
	st := f.as.Store()

	stale, err := st.GetUserByID(f.tenant, target.user.ID)
	require.NoError(t, err)
	_, err = st.UpdateUser(f.tenant, target.user.ID, func(u *user.User) error {
		u.TokensValidAfter = 1000
		return nil
	})
	require.NoError(t, err)

	stale.ThemePreference = "dark"
	require.NoError(t, st.PutUser(f.tenant, stale))
	got, err := st.GetUserByID(f.tenant, target.user.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1000), got.TokensValidAfter, "a stale PutUser keeps the later value")
	require.Equal(t, "dark", got.ThemePreference)

	got, err = st.UpdateUser(f.tenant, target.user.ID, func(u *user.User) error {
		u.TokensValidAfter = 0
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, int64(1000), got.TokensValidAfter, "a change never lowers it")

	require.NoError(t, st.DeleteUser(f.tenant, target.user.ID))
	_, err = st.UpdateUser(f.tenant, target.user.ID, func(u *user.User) error {
		u.ThemePreference = "light"
		return nil
	})
	require.ErrorIs(t, err, ErrUserNotFound)
	_, err = st.GetUserByID(f.tenant, target.user.ID)
	require.Error(t, err, "a deleted user is not written back")
}
