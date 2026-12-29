package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/require"
)

// remoteFixture is an admin server with service identities the host gave
// capabilities, reached over TLS as a process beside it would.
type remoteFixture struct {
	*vaultFixture
	web *httptest.Server
	// agents holds agents.manage, keys holds gateway.keys (both in the ADMIN
	// account), plain is a service of a process with neither, and far holds
	// a capability nobody asks for in another account.
	agents, keys, plain, far machine
}

// machine is a service identity with its bearer.
type machine struct {
	account, name, id, key, bearer string
}

func (f *remoteFixture) machine(t *testing.T, account, name string) machine {
	t.Helper()
	s, err := f.as.NewServiceSessionByID(account, name)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	svc, err := f.as.Store().GetServiceByName(account, name)
	require.NoError(t, err)
	token, err := s.Token()
	require.NoError(t, err)
	return machine{account: account, name: name, id: svc.ID, key: svc.PublicKey, bearer: token}
}

func (m machine) named(capabilities ...string) processIdentity {
	return processIdentity{Process: "beside", Kind: AgentKindHost, AccountID: m.account, Service: m.name, PublicKey: m.key, Capabilities: capabilities}
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	f := &remoteFixture{vaultFixture: newVaultFixture(t)}
	f.agents = f.machine(t, f.adminAccount, "knowledge_server")
	f.keys = f.machine(t, f.adminAccount, "gateway_server")
	f.plain = f.machine(t, f.adminAccount, "sessions_server")
	f.far = f.machine(t, f.other, "knowledge_server")
	require.NoError(t, f.as.st.setProcessIdentities([]processIdentity{
		f.agents.named(CapabilityAgentsManage), f.keys.named(CapabilityGatewayKeys),
		f.plain.named(CapabilityIdentitiesResolve), f.far.named(CapabilityGatewayRead),
	}))
	f.web = httptest.NewTLSServer(f.as.Srv.Handler)
	t.Cleanup(f.web.Close)
	return f
}

// options are a client's, as m.
func (f *remoteFixture) options(m machine) installation.ClientOptions {
	return installation.ClientOptions{BaseURL: f.web.URL, Client: f.web.Client(), Account: m.account,
		Token: func() (string, error) { return m.bearer, nil }}
}

// apiKeyOf is an API key of a service.
func (f *remoteFixture) apiKeyOf(t *testing.T, m machine) string {
	t.Helper()
	_, secret, err := f.as.st.addAPIKey(apiKeyRecord{Name: "program", Account: m.account, PublicKey: m.key, Kind: IdentityKindService, Identity: m.id}, 0)
	require.NoError(t, err)
	return secret
}

type remoteCaller struct{ name, account, bearer string }

// strangers is every kind of caller without the capability m holds: nobody
// among them may be told anything.
func (f *remoteFixture) strangers(t *testing.T, m machine) []remoteCaller {
	t.Helper()
	other := f.keys
	if m == f.keys {
		other = f.agents
	}
	_, agent := f.agentToken(t, f.adminAccount, "stranger")
	viewer := makeTokenTestUser(t, f.as, f.adminAccount, "viewer@admin.example.com", []string{user.RoleViewer})
	return []remoteCaller{
		{"a super administrator", f.adminAccount, f.super.bearer},
		{"an account administrator", f.tenant, f.tenantAdmin.bearer},
		{"a member", f.tenant, f.member.bearer},
		{"a viewer", f.adminAccount, viewer.bearer},
		{"an agent of the admin account", f.adminAccount, agent},
		{"an API key of the holder", m.account, f.apiKeyOf(t, m)},
		{"an API key of the holder that names no account", "", f.apiKeyOf(t, m)},
		{"a service that holds another capability", other.account, other.bearer},
		{"a service that holds none of these", f.plain.account, f.plain.bearer},
		{"a service of the same name in another account", f.far.account, f.far.bearer},
		{"the holder's token under another account", f.tenant, m.bearer},
		{"no bearer", m.account, ""},
	}
}

// refused is what a stranger gets: 403, or 401 for who is not signed in.
func refused(status int) bool {
	return status == http.StatusForbidden || status == http.StatusUnauthorized
}
