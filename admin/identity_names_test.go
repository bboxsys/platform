package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPublicUserKey(t *testing.T) string {
	t.Helper()
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	pub, err := kp.PublicKey()
	require.NoError(t, err)
	return pub
}

func TestIdentitiesByPublicKey(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	st := adminServer.Store()
	tenant := makeAccount(t, adminServer, "tenant")
	other := makeAccount(t, adminServer, "other")

	ada, err := st.NewUser(&user.UserConfig{Email: "ada@tenant.local", FirstName: "Ada", LastName: "Lovelace", Password: "pw", AccountID: tenant})
	require.NoError(t, err)
	bare, err := st.NewUser(&user.UserConfig{Email: "bare@tenant.local", Password: "pw", AccountID: tenant})
	require.NoError(t, err)
	agent, err := st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: "h1", Hostname: "build-01"})
	require.NoError(t, err)
	svc, err := st.NewService(&user.UserConfig{AccountID: tenant, Name: "knowledge"})
	require.NoError(t, err)
	stranger := newPublicUserKey(t)

	found, err := st.IdentitiesByPublicKey(tenant, []string{ada.PublicKey, bare.PublicKey, agent.PublicKey, svc.PublicKey, stranger, ""})
	require.NoError(t, err)
	assert.Equal(t, map[string]IdentityName{
		ada.PublicKey:   {Kind: IdentityKindUser, Name: "Ada Lovelace"},
		bare.PublicKey:  {Kind: IdentityKindUser, Name: "bare@tenant.local"},
		agent.PublicKey: {Kind: IdentityKindAgent, Name: "build-01"},
		svc.PublicKey:   {Kind: IdentityKindService, Name: "knowledge"},
	}, found)

	// Another account holds none of them.
	found, err = st.IdentitiesByPublicKey(other, []string{ada.PublicKey, agent.PublicKey, svc.PublicKey})
	require.NoError(t, err)
	assert.Empty(t, found)

	found, err = st.IdentitiesByPublicKey(tenant, nil)
	require.NoError(t, err)
	assert.Empty(t, found)

	// Only a first name, or only a last name, is still a name.
	assert.Equal(t, "Ada", UserDisplayName(&user.User{Email: "a@x", FirstName: " Ada "}))
	assert.Equal(t, "Lovelace", UserDisplayName(&user.User{Email: "a@x", LastName: "Lovelace"}))
	assert.Equal(t, "a@x", UserDisplayName(&user.User{Email: "a@x"}))
}

func TestGetIdentityNames(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	logs := &logCapture{}
	adminServer.Logger.AttachPublisher(logs, "admin_server", 0)
	adminAccountID := adminServer.AdminAccountID()
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	st := adminServer.Store()
	superAdmin := makeTokenTestUser(t, adminServer, adminAccountID, "root@admin.local", []string{user.RoleAdministrator})
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})

	ada, err := st.NewUser(&user.UserConfig{Email: "ada@tenant.local", FirstName: "Ada", LastName: "Lovelace", Password: "pw", AccountID: tenant})
	require.NoError(t, err)
	bare, err := st.NewUser(&user.UserConfig{Email: "bare@tenant.local", Password: "pw", AccountID: tenant})
	require.NoError(t, err)
	agent, err := st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: "h1", Hostname: "build-01"})
	require.NoError(t, err)
	assistant, err := adminServer.AIGatewayIdentity()
	require.NoError(t, err)
	adminAccount, err := st.GetAccountByID(adminAccountID)
	require.NoError(t, err)
	unknownKey := newPublicUserKey(t)

	get := func(u tokenTestUser, accountID string, ids ...string) *httptest.ResponseRecorder {
		q := url.Values{"id": ids}
		target := "/api/v1/identity-names"
		if len(ids) > 0 {
			target += "?" + q.Encode()
		}
		rr := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, accountID, u, http.MethodGet, target, "", nil))
		return rr
	}

	rr := get(superAdmin, adminAccountID,
		ada.ID, bare.ID, agent.PublicKey, assistant, unknownKey, ada.ID, "not-a-key", tenant+":nobody@tenant.local",
		"ANOACCOUNT:ada@tenant.local", tenant+":", ada.PublicKey, agent.PublicKey)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	var got []IdentityNameView
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	assert.Equal(t, []IdentityNameView{
		{Identity: ada.ID, Kind: IdentityKindUser, Name: "Ada Lovelace", AccountID: tenant, AccountName: "tenant"},
		{Identity: bare.ID, Kind: IdentityKindUser, Name: "bare@tenant.local", AccountID: tenant, AccountName: "tenant"},
		{Identity: agent.PublicKey, Kind: IdentityKindAgent, Name: "build-01", AccountID: tenant, AccountName: "tenant"},
		{Identity: assistant, Kind: IdentityKindService, Name: AIServiceName, AccountID: adminAccountID, AccountName: adminAccount.Name},
		{Identity: unknownKey, Kind: IdentityKindUnknown},
		{Identity: "not-a-key", Kind: IdentityKindUnknown},
		{Identity: tenant + ":nobody@tenant.local", Kind: IdentityKindUnknown},
		{Identity: "ANOACCOUNT:ada@tenant.local", Kind: IdentityKindUnknown},
		{Identity: tenant + ":", Kind: IdentityKindUnknown},
		{Identity: ada.PublicKey, Kind: IdentityKindUser, Name: "Ada Lovelace", AccountID: tenant, AccountName: "tenant"},
	}, got, "one answer per distinct id, in the order of first appearance")
	// Unknown fields are omitted, not empty.
	assert.Contains(t, rr.Body.String(), `{"identity":"not-a-key","kind":"unknown"}`)

	// 0 and 501 ids are a 400; 500 are answered.
	assert.Equal(t, http.StatusBadRequest, get(superAdmin, adminAccountID).Code)
	many := make([]string, MaxIdentityNames+1)
	for i := range many {
		many[i] = fmt.Sprintf("%s:u%d@tenant.local", tenant, i)
	}
	assert.Equal(t, http.StatusBadRequest, get(superAdmin, adminAccountID, many...).Code)
	rr = get(superAdmin, adminAccountID, many[:MaxIdentityNames]...)
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	assert.Len(t, got, MaxIdentityNames)

	// Super admins only.
	assert.Equal(t, http.StatusForbidden, get(tenantAdmin, tenant, ada.ID).Code)

	// Neither the ids nor the names reach the log; the access log names
	// the path alone.
	require.Eventually(t, func() bool { return len(logs.all()) > 0 }, 5*time.Second, 20*time.Millisecond)
	all := logs.all()
	assert.Contains(t, all, `/api/v1/identity-names"`)
	for _, s := range []string{"ada@tenant.local", "Lovelace", "build-01", agent.PublicKey, unknownKey, "not-a-key"} {
		assert.NotContains(t, all, s)
	}
}
