package admin

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// TestAgentSessionSubjectsOnNATS: in operator mode, an agent whose session
// JWT restricts publishing reaches the admin API only on the subjects of
// its own routes; a publish to any other admin resource is a permissions
// violation.
func TestAgentSessionSubjectsOnNATS(t *testing.T) {
	f := newVaultFixture(t)
	resolver := httptest.NewServer(f.as.Srv.Handler)
	t.Cleanup(resolver.Close)
	operatorJWT, err := f.as.GetOperatorJWT()
	require.NoError(t, err)
	op, err := jwt.DecodeOperatorClaims(operatorJWT)
	require.NoError(t, err)
	sys, err := f.as.GetSysAccountID()
	require.NoError(t, err)
	acc, err := natsd.NewURLAccResolver(resolver.URL + "/jwt/v1/accounts/")
	require.NoError(t, err)
	hub, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: acc,
	})
	require.NoError(t, err)
	go hub.Start()
	require.True(t, hub.ReadyForConnections(5*time.Second))
	t.Cleanup(hub.Shutdown)

	agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, HostID: "subjects", Hostname: "subjects.example.com"})
	require.NoError(t, err)
	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	perms := user.AgentSessionPermissionsFor(&user.NATSPermissions{PublishAllow: []string{"api.example_service.>"}}, agent.PublicKey)
	tok, err := agent.IssueToken(kp, perms, time.Now().Add(time.Hour))
	require.NoError(t, err)

	violations := make(chan string, 8)
	nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(tok, agent.Seed),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { violations <- err.Error() }))
	require.NoError(t, err)
	t.Cleanup(nc.Close)

	publish := func(subject string) string {
		t.Helper()
		require.NoError(t, nc.Publish(subject, nil))
		require.NoError(t, nc.Flush())
		select {
		case v := <-violations:
			return v
		case <-time.After(300 * time.Millisecond):
			return ""
		}
	}
	for _, s := range []string{"api.admin_service.GET.agents", "api.admin_service.POST.agents", "api.admin_service.GET.secrets"} {
		require.Empty(t, publish(s), s)
	}
	for _, s := range []string{"api.admin_service.GET.accounts", "api.admin_service.GET.logs", "api.admin_service.PUT.config", "api.admin_service.POST.users"} {
		v := publish(s)
		require.True(t, strings.Contains(strings.ToLower(v), "permissions violation"), "%s: %q", s, v)
	}
}
