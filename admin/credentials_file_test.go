package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identityBearer signs a bearer for a stored identity of the account.
func identityBearer(t *testing.T, as *AdminServer, account string, base user.UserBase) string {
	t.Helper()
	kp, err := as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	tok, err := base.MintToken(kp, time.Hour)
	require.NoError(t, err)
	return tok
}

// TestCredentialsFile: the two credentials routes (contract 2.2).
func TestCredentialsFile(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-creds")
	other := makeAccount(t, as, "other-creds")
	as.AddHandlers()
	st := as.Store()

	member := makeTokenTestUser(t, as, tenant, "member@tenant-creds.example.com", []string{user.RoleUser})
	tenantAdmin := makeTokenTestUser(t, as, tenant, "admin@tenant-creds.example.com", []string{user.RoleAdministrator})
	super := makeTokenTestUser(t, as, as.AdminAccountID(), "super@example.com", []string{user.RoleAdministrator})
	svc, err := st.NewService(&user.UserConfig{AccountID: tenant, Name: "indexer", Roles: []string{user.RoleUser}})
	require.NoError(t, err)
	otherSvc, err := st.NewService(&user.UserConfig{AccountID: other, Name: "indexer", Roles: []string{user.RoleUser}})
	require.NoError(t, err)
	agent, err := st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: "creds-host", Hostname: "creds.example.com", Roles: []string{user.RoleAdministrator}})
	require.NoError(t, err)

	send := func(path, account, bearer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("X-Blackbox-AccountID", account)
		r.Header.Set("Authorization", "Bearer "+bearer)
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, r)
		return rr
	}
	// parse checks the file's form and answers its JWT's claims and the
	// public key of its seed.
	parse := func(t *testing.T, rr *httptest.ResponseRecorder, filename string) (*jwt.UserClaims, string) {
		t.Helper()
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))
		assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
		assert.Equal(t, `attachment; filename="`+filename+`"`, rr.Header().Get("Content-Disposition"))
		body := rr.Body.Bytes()
		tok, err := jwt.ParseDecoratedJWT(body)
		require.NoError(t, err)
		claims, err := jwt.DecodeUserClaims(tok)
		require.NoError(t, err)
		kp, err := jwt.ParseDecoratedUserNKey(body)
		require.NoError(t, err)
		pk, err := kp.PublicKey()
		require.NoError(t, err)
		return claims, pk
	}
	inLifetime := func(t *testing.T, claims *jwt.UserClaims) {
		t.Helper()
		require.NotZero(t, claims.Expires, "the JWT expires")
		exp := time.Unix(claims.Expires, 0)
		assert.False(t, exp.After(time.Now().Add(60*time.Minute)), "within tokenValidMinutes")
		assert.True(t, exp.After(time.Now().Add(58*time.Minute)), "for the session lifetime")
	}

	t.Run("a user's own file", func(t *testing.T) {
		before, err := st.GetUserByPublicKey(tenant, member.user.PublicKey)
		require.NoError(t, err)
		claims, pk := parse(t, send("/api/v1/users/me/credentials", tenant, member.bearer), "member@tenant-creds.example.com.creds")
		assert.Equal(t, member.user.PublicKey, claims.Subject)
		assert.Equal(t, member.user.PublicKey, pk, "the seed is the caller's")
		inLifetime(t, claims)
		after, err := st.GetUserByPublicKey(tenant, member.user.PublicKey)
		require.NoError(t, err)
		assert.Equal(t, before.Token, after.Token, "the stored token is unchanged")
	})

	t.Run("agents and services get no user file", func(t *testing.T) {
		for name, bearer := range map[string]string{
			"agent":   identityBearer(t, as, tenant, agent.UserBase),
			"service": identityBearer(t, as, tenant, svc.UserBase),
		} {
			assert.Equal(t, http.StatusForbidden, send("/api/v1/users/me/credentials", tenant, bearer).Code, name)
		}
	})

	t.Run("a service's file for its account's administrator", func(t *testing.T) {
		claims, pk := parse(t, send("/api/v1/services/"+svc.ID+"/credentials", tenant, tenantAdmin.bearer), "indexer.creds")
		assert.Equal(t, svc.PublicKey, claims.Subject)
		assert.Equal(t, svc.PublicKey, pk)
		inLifetime(t, claims)
		stored, err := st.GetServiceByID(tenant, svc.ID)
		require.NoError(t, err)
		assert.Equal(t, svc.Token, stored.Token, "the stored token is unchanged")

		claims, _ = parse(t, send("/api/v1/services/"+svc.ID+"/credentials?account_id="+tenant, as.AdminAccountID(), super.bearer), "indexer.creds")
		assert.Equal(t, svc.PublicKey, claims.Subject, "a super administrator names the account")
	})

	t.Run("refusals", func(t *testing.T) {
		assert.Equal(t, http.StatusForbidden, send("/api/v1/services/"+svc.ID+"/credentials", tenant, member.bearer).Code, "a member")
		assert.Equal(t, http.StatusNotFound, send("/api/v1/services/"+otherSvc.ID+"/credentials", tenant, tenantAdmin.bearer).Code, "another account's service")
		assert.Equal(t, http.StatusNotFound, send("/api/v1/services/"+tenant+":nothing/credentials", tenant, tenantAdmin.bearer).Code, "an unknown service")
		assert.Equal(t, http.StatusNotFound, send("/api/v1/services/"+svc.ID+"/credentials", as.AdminAccountID(), super.bearer).Code, "a super administrator without account_id looks in the admin account")
		assert.Equal(t, http.StatusUnauthorized, send("/api/v1/users/me/credentials", tenant, "").Code)
	})
}

func TestCredentialsFileName(t *testing.T) {
	assert.Equal(t, "a.b@example.com", credentialsFileName("a.b@example.com"))
	assert.Equal(t, "a_b_c", credentialsFileName(`a"b/c`))
	assert.Equal(t, "credentials", credentialsFileName(".."))
}
