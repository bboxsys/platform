package admin

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServicesAndAgentsOfAnotherAccount: ?account_id= on the services and
// agents routes works for a super administrator alone. An account
// administrator reads its own account whatever it names, an administrator's
// API key reads neither, and the writes stay the super administrator's.
func TestServicesAndAgentsOfAnotherAccount(t *testing.T) {
	f := newKeyFixture(t)
	st := f.as.Store()
	home := f.as.AdminAccountID()
	other := makeAccount(t, f.as, "tenant-other")
	f.as.auth.AddTrustedAccount(other)
	for account, name := range map[string]string{home: "home", f.tenant: "tenant", other: "other"} {
		_, err := st.NewService(&user.UserConfig{AccountID: account, Name: name + "-service"})
		require.NoError(t, err)
		_, err = st.NewAgent(&user.UserConfig{AccountID: account, Name: name + "-agent", HostID: name + "-host", Hostname: name})
		require.NoError(t, err)
	}
	applied, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: other, Name: "managed-agent", ManagedBy: "Test managed", Kind: AgentKindHost})
	require.NoError(t, err)
	managed, err := st.GetAgentByPublicKey(other, applied.PublicKey)
	require.NoError(t, err)

	root, _, err := st.GetUserByEmail(testAdminEmail)
	require.NoError(t, err)
	kp, err := st.GetAccountKeyPair(home)
	require.NoError(t, err)
	rootToken, err := root.MintUserToken(kp, time.Hour)
	require.NoError(t, err)

	names := func(bearer, account, path string) []string {
		t.Helper()
		rr := f.do(bearer, account, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rr.Code, path+": "+rr.Body.String())
		var list []struct {
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list), rr.Body.String())
		out := []string{}
		for _, x := range list {
			out = append(out, x.Name)
		}
		return out
	}

	// A super administrator: its own account, then the one it names.
	assert.Contains(t, names(rootToken, home, "/api/v1/services"), "home-service")
	assert.NotContains(t, names(rootToken, home, "/api/v1/services"), "other-service")
	assert.Equal(t, []string{"other-service"}, names(rootToken, home, "/api/v1/services?account_id="+other))
	assert.Equal(t, []string{"home-agent"}, names(rootToken, home, "/api/v1/agents"))
	assert.Equal(t, []string{"managed-agent", "other-agent"}, names(rootToken, home, "/api/v1/agents?account_id="+other))
	assert.Empty(t, names(rootToken, home, "/api/v1/services?account_id=ANOSUCHACCOUNT"))
	assert.Empty(t, names(rootToken, home, "/api/v1/agents?account_id=ANOSUCHACCOUNT"))

	// An account administrator: ignored.
	for _, q := range []string{"", "?account_id=" + other, "?account_id=" + home} {
		assert.Equal(t, []string{"importer", "tenant-service"}, names(f.admin.bearer, f.tenant, "/api/v1/services"+q), q)
		assert.Equal(t, []string{"tenant-agent"}, names(f.admin.bearer, f.tenant, "/api/v1/agents"+q), q)
		assert.Empty(t, names(f.admin.bearer, f.tenant, "/api/v1/managed-agents"+q), q)
	}
	assert.Len(t, names(rootToken, home, "/api/v1/managed-agents"), 1)
	assert.Len(t, names(rootToken, home, "/api/v1/managed-agents?account_id="+other), 1)
	assert.Empty(t, names(rootToken, home, "/api/v1/managed-agents?account_id="+f.tenant))

	// A user, a viewer and the administrators' API keys: refused.
	adminKey := f.makeKey(t, f.admin, "/api/v1/apikeys", `{"name":"k"}`).Key
	for name, bearer := range map[string]string{
		"a user": f.member.bearer, "a viewer": f.viewer.bearer,
		"an administrator's key": adminKey, "a super administrator's key": f.makeSuperKey(t, root),
	} {
		account := f.tenant
		if name == "a super administrator's key" {
			account = ""
		}
		for _, path := range []string{"/api/v1/services", "/api/v1/agents"} {
			assert.Equal(t, http.StatusForbidden, f.do(bearer, account, http.MethodGet, path+"?account_id="+other, "").Code, name+" "+path)
		}
	}

	// The writes: a super administrator's, in the account it names.
	service := func(account, name string) string {
		all, err := st.GetServices(account)
		require.NoError(t, err)
		for _, s := range *all {
			if s.Name == name {
				return s.ID
			}
		}
		return ""
	}
	id := service(other, "other-service")
	require.NotEmpty(t, id)
	for _, path := range []string{"/api/v1/services/" + id, "/api/v1/agents/other-host"} {
		assert.Equal(t, http.StatusForbidden, f.do(f.admin.bearer, f.tenant, http.MethodDelete, path+"?account_id="+other, "").Code, path)
		// Without the parameter it is not of the caller's account.
		assert.Equal(t, http.StatusNotFound, f.do(rootToken, home, http.MethodDelete, path, "").Code, path)
	}
	require.NotEmpty(t, service(other, "other-service"))
	require.Contains(t, names(rootToken, home, "/api/v1/agents?account_id="+other), "other-agent")
	assert.Equal(t, http.StatusNoContent, f.do(rootToken, home, http.MethodDelete, "/api/v1/services/"+id+"?account_id="+other, "").Code)
	assert.Equal(t, http.StatusNoContent, f.do(rootToken, home, http.MethodDelete, "/api/v1/agents/other-host?account_id="+other, "").Code)
	assert.Equal(t, http.StatusConflict, f.do(rootToken, home, http.MethodDelete, "/api/v1/agents/"+managed.HostID+"?account_id="+other, "").Code)
	assert.Empty(t, service(other, "other-service"))
	assert.Equal(t, []string{"managed-agent"}, names(rootToken, home, "/api/v1/agents?account_id="+other))

	// A create: the body's account, else the parameter's, else the caller's.
	for _, c := range []struct{ query, body, want string }{
		{"?account_id=" + other, `{"name":"made-one"}`, other},
		{"?account_id=" + other, `{"name":"made-two","account_id":"` + f.tenant + `"}`, f.tenant},
		{"", `{"name":"made-three"}`, home},
	} {
		rr := f.do(rootToken, home, http.MethodPost, "/api/v1/services"+c.query, c.body)
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		var made struct{ Name string }
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &made))
		assert.NotEmpty(t, service(c.want, made.Name), c.body)
	}
	rr := f.do(rootToken, home, http.MethodPost, "/api/v1/agents?account_id="+other, `{"name":"made-agent","host_id":"made-host","hostname":"made"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	assert.Contains(t, names(rootToken, home, "/api/v1/agents?account_id="+other), "made-agent")
}

// TestDeleteAUserOfAnotherAccount: a super administrator deletes a user of
// the account ?account_id= names or, without it, the one in the user's id;
// anyone else deletes in its own account alone; and a user that is not
// there is a 404 that deletes nothing.
func TestDeleteAUserOfAnotherAccount(t *testing.T) {
	f := newKeyFixture(t)
	st := f.as.Store()
	home := f.as.AdminAccountID()
	other := makeAccount(t, f.as, "tenant-other")
	f.as.auth.AddTrustedAccount(other)
	root := makeTokenTestUser(t, f.as, home, "root@example.com", []string{user.RoleAdministrator})
	otherAdmin := makeTokenTestUser(t, f.as, other, "admin@tenant-other.example.com", []string{user.RoleAdministrator})
	one := makeTokenTestUser(t, f.as, other, "one@tenant-other.example.com", []string{user.RoleUser})
	two := makeTokenTestUser(t, f.as, other, "two@tenant-other.example.com", []string{user.RoleUser})

	del := func(bearer, account, id, query string) int {
		t.Helper()
		return f.do(bearer, account, http.MethodDelete, "/api/v1/users/"+id+query, "").Code
	}
	there := func(account string, u tokenTestUser) bool {
		_, err := st.GetUserByID(account, u.user.ID)
		return err == nil
	}

	// Another account's administrator never reaches it, whatever it names.
	for _, q := range []string{"", "?account_id=" + other} {
		assert.Equal(t, http.StatusNotFound, del(f.admin.bearer, f.tenant, one.user.ID, q), q)
	}
	assert.Equal(t, http.StatusForbidden, del(f.member.bearer, f.tenant, one.user.ID, "?account_id="+other))
	// The parameter wins over the id's account, and an unknown user or
	// account is no 204.
	assert.Equal(t, http.StatusNotFound, del(root.bearer, home, one.user.ID, "?account_id="+f.tenant))
	assert.Equal(t, http.StatusNotFound, del(root.bearer, home, one.user.ID, "?account_id=ANOSUCHACCOUNT"))
	assert.Equal(t, http.StatusNotFound, del(root.bearer, home, other+":nobody@example.com", ""))
	assert.Equal(t, http.StatusNotFound, del(root.bearer, home, "nobody", ""))
	require.True(t, there(other, one))

	// A super administrator, by the parameter and by the id alone.
	assert.Equal(t, http.StatusNoContent, del(root.bearer, home, one.user.ID, "?account_id="+other))
	assert.False(t, there(other, one))
	assert.Equal(t, http.StatusNotFound, del(root.bearer, home, one.user.ID, "?account_id="+other), "gone")
	assert.Equal(t, http.StatusNoContent, del(root.bearer, home, two.user.ID, ""))
	assert.False(t, there(other, two))
	// The deleted user's token stops, in the account it was of.
	assert.Equal(t, http.StatusUnauthorized, f.do(two.bearer, other, http.MethodGet, "/api/v1/users/me", "").Code)
	assert.Equal(t, http.StatusOK, f.do(otherAdmin.bearer, other, http.MethodGet, "/api/v1/users/me", "").Code)
	// An administrator, in its own.
	assert.Equal(t, http.StatusNoContent, del(f.admin.bearer, f.tenant, f.member.user.ID, "?account_id="+other))
	assert.False(t, there(f.tenant, f.member))
}

// TestNothingFoundIsNoSuccess: a route that names what is not there answers
// 404, never a success that did nothing.
func TestNothingFoundIsNoSuccess(t *testing.T) {
	f := newKeyFixture(t)
	st := f.as.Store()
	home := f.as.AdminAccountID()
	root := makeTokenTestUser(t, f.as, home, "root@example.com", []string{user.RoleAdministrator})
	for _, c := range []struct{ method, path, body string }{
		{http.MethodDelete, "/api/v1/services/nobody", ""},
		{http.MethodDelete, "/api/v1/agents/nobody", ""},
		{http.MethodDelete, "/api/v1/accounts/ANOSUCHACCOUNT", ""},
		{http.MethodDelete, "/api/v1/oidc/connection", ""},
		{http.MethodDelete, "/api/v1/oidc/connection?account_id=" + f.tenant, ""},
		{http.MethodDelete, "/api/v1/serviceendpoints/no_such_kind", ""},
		{http.MethodDelete, "/api/v1/invitations/nobody", ""},
		{http.MethodGet, "/api/v1/accounts/name/no-such-account", ""},
		{http.MethodPost, "/api/v1/invitations", `{"email":"new@example.com","account_id":"ANOSUCHACCOUNT"}`},
	} {
		rr := f.do(root.bearer, home, c.method, c.path, c.body)
		assert.Equal(t, http.StatusNotFound, rr.Code, c.method+" "+c.path+" "+rr.Body.String())
	}
	left, err := st.GetInvitationsByAccount("ANOSUCHACCOUNT")
	require.NoError(t, err)
	assert.Empty(t, left)

	// A connection that is there goes, once.
	require.NoError(t, st.PutOIDCConnection(f.tenant, &user.OIDCConnection{Slug: "made-up", IssuerURL: "https://idp.example.com"}))
	path := "/api/v1/oidc/connection?account_id=" + f.tenant
	assert.Equal(t, http.StatusOK, f.do(root.bearer, home, http.MethodDelete, path, "").Code)
	assert.Equal(t, http.StatusNotFound, f.do(root.bearer, home, http.MethodDelete, path, "").Code)
}

// TestDeleteServiceEndpoint: by its kind, or by a URL the router can carry.
// The handler used to delete an empty key and answer 204.
func TestDeleteServiceEndpoint(t *testing.T) {
	f := newKeyFixture(t)
	st := f.as.Store()
	home := f.as.AdminAccountID()
	root := makeTokenTestUser(t, f.as, home, "root@example.com", []string{user.RoleAdministrator})
	require.NoError(t, st.PutServiceEndpoint(ServiceEndpoint{Kind: "made_one", URL: "https://one.example.com"}))
	require.NoError(t, st.PutServiceEndpoint(ServiceEndpoint{Kind: "made_two", URL: "two.example.com:4222"}))
	for name, kind := range map[string]string{"made_one": "made_one", "two.example.com:4222": "made_two"} {
		assert.Equal(t, http.StatusNoContent, f.do(root.bearer, home, http.MethodDelete, "/api/v1/serviceendpoints/"+name, "").Code, name)
		left, err := st.GetServiceEndpoints()
		require.NoError(t, err)
		assert.NotContains(t, left, kind)
		assert.Equal(t, http.StatusNotFound, f.do(root.bearer, home, http.MethodDelete, "/api/v1/serviceendpoints/"+name, "").Code, name)
	}
}
