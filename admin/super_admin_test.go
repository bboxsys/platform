package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestASuperAdministratorHasTheRole: the ADMIN account alone gives a user no
// right over the installation. The session says so, another account cannot be
// named, and a change of the role on record counts from the next request.
func TestASuperAdministratorHasTheRole(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	admin := as.AdminAccountID()
	tenant := makeAccount(t, as, "tenant-super")
	secret := makeTokenTestUser(t, as, tenant, "person@tenant-super.example.com", []string{user.RoleUser})
	member := makeTokenTestUser(t, as, admin, "member@admin-super.example.com", []string{user.RoleUser})
	first, _, err := as.Store().GetUserByEmail(testAdminEmail)
	require.NoError(t, err)

	get := func(u tokenTestUser, path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, tokenRequest(t, admin, u, http.MethodGet, path, "", nil))
		return rr
	}
	session := func(u *user.User) *SessionResponse {
		s, err := as.issueSession(u, httptest.NewRequest(http.MethodGet, "/", nil), false, "")
		require.NoError(t, err)
		return s
	}

	assert.True(t, session(first).IsSuperAdmin)
	assert.False(t, session(member.user).IsSuperAdmin)
	assert.False(t, session(secret.user).IsSuperAdmin)

	other := []string{"/api/v1/users?account_id=" + tenant, "/api/v1/users/" + secret.user.ID, "/api/v1/accounts", "/api/v1/activities?account_id=" + tenant, "/api/v1/invitations?account_id=" + tenant, "/api/v1/oidc/connection?account_id=" + tenant, "/api/v1/pairing-tokens?account_id=" + tenant, "/api/v1/secrets?account_id=" + tenant, "/api/v1/managed-agents"}
	for _, path := range other {
		assert.Equal(t, http.StatusForbidden, get(member, path).Code, path)
	}
	// Its own things stay its own.
	assert.Equal(t, http.StatusOK, get(member, "/api/v1/users/me/preferences").Code)

	setRoles := func(roles ...string) {
		_, err := as.Store().UpdateUser(admin, member.user.ID, func(u *user.User) error { u.SetRoles(roles); return nil })
		require.NoError(t, err)
	}
	setRoles(user.RoleAdministrator)
	rr := get(member, "/api/v1/users?account_id="+tenant)
	require.Equal(t, http.StatusOK, rr.Code, "the role on record counts, not the token's")
	var users []UserView
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &users))
	require.Len(t, users, 1)
	assert.Equal(t, secret.user.Email, users[0].Email)
	setRoles(user.RoleViewer)
	assert.Equal(t, http.StatusForbidden, get(member, "/api/v1/users?account_id="+tenant).Code, "and its loss")
}

// TestTelegramLinksAreForSuperAdministrators: without MayLink, only they may
// link the bot.
func TestTelegramLinksAreForSuperAdministrators(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	admin := as.AdminAccountID()
	st := &telegramState{}
	member := makeTokenTestUser(t, as, admin, "member@admin-tg.example.com", []string{user.RoleUser})
	super := makeTokenTestUser(t, as, admin, "super@admin-tg.example.com", []string{user.RoleAdministrator})
	tenant := makeAccount(t, as, "tenant-tg")
	tenantAdmin := makeTokenTestUser(t, as, tenant, "admin@tenant-tg.example.com", []string{user.RoleAdministrator})
	assert.True(t, as.mayLinkUser(st, admin, super.user))
	assert.False(t, as.mayLinkUser(st, admin, member.user))
	assert.False(t, as.mayLinkUser(st, tenant, tenantAdmin.user))
}
