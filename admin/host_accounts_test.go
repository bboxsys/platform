package admin

import (
	"net/http"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An account of the host's holds the host's services and nobody else: no
// user, no agent, by no route and no method, and it is not deleted. That
// holds from the start of the admin server on, before the host asks again.
func TestAHostAccountIsTheHostsServicesAlone(t *testing.T) {
	storeLocation := t.TempDir() + "/admin.db"
	as := newTestAdminServer(t, storeLocation)
	id, err := as.EnsureHostAccount("records", "the records of the host")
	require.NoError(t, err)
	again, err := as.EnsureHostAccount("records", "the records of the host")
	require.NoError(t, err)
	require.Equal(t, id, again)
	claims, _ := accountClaims(t, as, id)
	assert.True(t, claims.Limits.IsJSEnabled(), "it has JetStream")
	for _, name := range []string{"", systemAccountName, NodesAccountName, FleetAccountName} {
		_, err := as.EnsureHostAccount(name, "")
		assert.Error(t, err, name)
	}
	as.Close()
	as = newTestAdminServer(t, storeLocation)
	_, err = as.Store().NewAgent(&user.UserConfig{AccountID: id, HostID: "h", Name: "listener"})
	assert.ErrorIs(t, err, ErrHostAccount, "after a restart, before the host asks again")
	as.Close()

	f := newVaultFixture(t)
	id, err = f.as.EnsureHostAccount("records", "the records of the host")
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+id, nil, t).status)
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents", map[string]any{"account_id": id, "host_id": "h", "name": "listener"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/users", map[string]any{"account_id": id, "email": "a@example.com", "password": "made-up-password", "roles": []string{"user"}}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: id, Name: "listener", ManagedBy: "test", Kind: AgentKindHost})
	assert.ErrorIs(t, err, ErrHostAccount)
	_, err = f.as.AgentConfiguration(&user.AgentConfigurationOptions{AccountID: id, HostID: "h"})
	assert.ErrorIs(t, err, ErrHostAccount)
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/pairing-tokens?account_id="+id, map[string]any{"agent": "listener"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	_, err = f.as.pairedAgent(id, "listener", "h", "h")
	assert.ErrorIs(t, err, ErrHostAccount, "with a token from before")
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/invitations", map[string]any{"account_id": id, "email": "a@example.com"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	_, err = f.as.st.NewOAuthUser(&user.OAuthUserConfig{AccountID: id, Email: "a@example.com", Roles: []string{user.RoleUser}, OAuthProvider: "idp", OAuthSubject: "a"})
	assert.ErrorIs(t, err, ErrHostAccount, "by the sign-in of a provider")
	users, err := f.as.st.GetUsers(id)
	require.NoError(t, err)
	assert.Empty(t, *users)
	agents, err := f.as.st.GetAgents(id)
	require.NoError(t, err)
	assert.Empty(t, *agents)

	// The host's services are at home there.
	session, err := f.as.NewServiceSessionByID(id, "worker")
	require.NoError(t, err)
	defer session.Close()
	assert.Equal(t, id, session.Credentials().AccountID)
	require.NoError(t, f.as.SetServiceProcesses([]ServiceProcess{{Name: "work", Kind: AgentKindHost,
		Services: []ProcessService{{AccountID: id, Service: "worker"}}}}))

	// Every other account takes agents and users as before.
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.other, Name: "listener", ManagedBy: "test", Kind: AgentKindHost})
	assert.NoError(t, err)
}

// Names of accounts are not unique. The host's stays the one it was, whatever
// accounts of its name are made later, and one that people or agents are in
// does not become the host's.
func TestAHostAccountIsNobodyElsesOfItsName(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	defer as.Close()
	made := func(name string) string {
		t.Helper()
		a, err := as.st.NewAccount(user.AccountConfig{Name: name, OperatorID: as.OperatorID()})
		require.NoError(t, err)
		return a.ID
	}
	id, err := as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	// NewAccount makes no other of the name; an earlier version did.
	namesake(t, as, id)
	again, err := as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	assert.Equal(t, id, again)

	_, err = as.st.NewUser(&user.UserConfig{AccountID: made("taken by a user"), Email: "a@example.com", Password: "made-up-password", Roles: []string{user.RoleUser}})
	require.NoError(t, err)
	_, err = as.st.NewAgent(&user.UserConfig{AccountID: made("taken by an agent"), HostID: "h", Name: "listener"})
	require.NoError(t, err)
	for _, name := range []string{"taken by a user", "taken by an agent"} {
		_, err = as.EnsureHostAccount(name, "")
		assert.ErrorIs(t, err, ErrHostAccountTaken, name)
		a, err := as.st.GetAccountByName(name)
		require.NoError(t, err)
		assert.False(t, as.st.isHostAccount(a.ID), name)
	}

	// One with the host's services alone becomes the host's as it is.
	_, err = as.ServiceCredentials("of services", "worker")
	require.NoError(t, err)
	a, err := as.st.GetAccountByName("of services")
	require.NoError(t, err)
	kept, err := as.EnsureHostAccount("of services", "")
	require.NoError(t, err)
	assert.Equal(t, a.ID, kept)
}

// Nothing of the admin server listens in an account the host keeps: neither
// the collectors of logs, metrics and usage nor its API over NATS, which go
// over one connection for each account. That is so for one made before the
// collectors start, one made while they run, one of another that becomes the
// host's then, and after a restart.
func TestNothingOfTheAdminServerListensInAHostAccount(t *testing.T) {
	storeLocation, logs := t.TempDir()+"/admin.db", t.TempDir()+"/logs.db"
	o := CollectorOptions{Application: "unit_testing", ControllerURL: nobodyThere(t)}
	started := func() *AdminServer {
		t.Helper()
		as := newTestAdminServer(t, storeLocation)
		require.NoError(t, as.InitLogStore(logs, 10))
		return as
	}
	as := started()
	before, err := as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	col, err := as.StartCollectors(o)
	require.NoError(t, err)
	assert.True(t, col.Conn(before) == nil, "made before the collectors started")
	assert.True(t, col.Conn(as.AdminAccountID()) != nil, "every other account is collected")

	during, err := as.EnsureHostAccount("queue", "")
	require.NoError(t, err)
	col.AddAccount(during, "queue") // accountCreated does so on a goroutine of its own
	assert.True(t, col.Conn(during) == nil, "made while they run")

	_, err = as.ServiceCredentials("of services", "worker")
	require.NoError(t, err)
	a, err := as.st.GetAccountByName("of services")
	require.NoError(t, err)
	col.AddAccount(a.ID, a.Name)
	conn := col.Conn(a.ID)
	require.NotNil(t, conn)
	kept, err := as.EnsureHostAccount("of services", "")
	require.NoError(t, err)
	require.Equal(t, a.ID, kept)
	assert.Eventually(t, func() bool { return conn.IsClosed() && col.Conn(kept) == nil }, 5*time.Second, 10*time.Millisecond, "the host's from then on")
	col.AddAccount(kept, "of services")
	assert.True(t, col.Conn(kept) == nil, "and not collected again")
	as.Close()

	as = started()
	defer as.Close()
	col, err = as.StartCollectors(o)
	require.NoError(t, err)
	for _, id := range []string{before, during, kept} {
		assert.True(t, col.Conn(id) == nil, "after a restart, before the host asks again")
		services, err := as.st.GetServices(id)
		require.NoError(t, err)
		for _, s := range *services {
			if id != kept {
				assert.NotContains(t, s.ID, collectorService, "no identity of the collectors was made there")
			}
		}
	}
}
