package admin

import (
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAMachineWithoutPermissionsHearsNobodyElse: an agent on record with no
// permissions, and the holder of a service's credentials file, connect with
// the JWT the admin issues them. On an operator-mode server neither
// receives the reply sent to another client or the account's events, both
// get the replies to their own calls, neither reads a stream, and the
// file's holder serves the API of its own name and no other.
func TestAMachineWithoutPermissionsHearsNobodyElse(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHubWith(t, f.as, func(o *natsd.Options) { o.JetStream, o.StoreDir = true, t.TempDir() })
	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	connect := func(token, seed string, options ...nats.Option) *nats.Conn {
		t.Helper()
		options = append(options, nats.UserJWTAndSeed(token, seed), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		nc, err := nats.Connect(hub.ClientURL(), options...)
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}

	// The service of the process, as a service session connects it, and an
	// administrator who calls it.
	echo, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.adminAccount, Name: "echo"})
	require.NoError(t, err)
	echoToken, err := echo.MintToken(kp, time.Hour)
	require.NoError(t, err)
	service := connect(echoToken, echo.Seed)
	root, err := f.as.Store().NewUser(&user.UserConfig{Email: "root3@example.com", Password: "pw", Roles: []string{user.RoleAdministrator}, AccountID: f.adminAccount})
	require.NoError(t, err)
	rootToken, err := root.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	admin := connect(rootToken, root.Seed, nats.CustomInboxPrefix("_INBOX."+root.PublicKey))

	agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: "plain", HostID: "plain-host", Hostname: "plain"})
	require.NoError(t, err)
	require.Nil(t, agent.Permissions)
	agentToken, _, err := f.as.issueAgentJWT(f.adminAccount, agent)
	require.NoError(t, err)

	reports, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.adminAccount, Name: "reports"})
	require.NoError(t, err)
	require.Nil(t, reports.Permissions)
	file, err := credentialsFile(&reports.UserBase, reports.Name, false, kp, time.Hour)
	require.NoError(t, err)
	fileToken, err := jwt.ParseDecoratedJWT(file)
	require.NoError(t, err)

	machines := map[string]*nats.Conn{
		"agent":        connect(agentToken, agent.Seed, nats.CustomInboxPrefix(user.AgentInboxPrefix(agent.PublicKey))),
		"service file": connect(fileToken, reports.Seed, nats.CustomInboxPrefix(user.AgentInboxPrefix(reports.PublicKey))),
	}

	_, err = service.Subscribe("echo.secret", func(m *nats.Msg) { _ = m.Respond([]byte("for the administrator alone")) })
	require.NoError(t, err)
	_, err = service.Subscribe("api.echo.GET.ping", func(m *nats.Msg) { _ = m.Respond([]byte("pong")) })
	require.NoError(t, err)
	require.NoError(t, service.Flush())

	heard := map[string][]*nats.Subscription{}
	for name, nc := range machines {
		for _, s := range []string{">", "_INBOX.>", "*.*.>", admin.Opts.InboxPrefix + ".>", "events.>", "api.>", "api.echo.>"} {
			sub, err := nc.SubscribeSync(s)
			require.NoError(t, err)
			heard[name] = append(heard[name], sub)
		}
		require.NoError(t, nc.Flush())
	}

	reply, err := admin.Request("echo.secret", nil, 5*time.Second)
	require.NoError(t, err)
	require.Equal(t, "for the administrator alone", string(reply.Data))
	_, err = admin.Request("api.echo.GET.ping", []byte("a request with its caller's bearer"), 5*time.Second)
	require.NoError(t, err)
	require.NoError(t, service.Publish("events.made", []byte("event")))
	require.NoError(t, service.Flush())
	time.Sleep(200 * time.Millisecond)
	for name, nc := range machines {
		require.NoError(t, nc.Flush())
		for _, sub := range heard[name] {
			for m, err := sub.NextMsg(20 * time.Millisecond); err == nil; m, err = sub.NextMsg(20 * time.Millisecond) {
				t.Errorf("%s: subscription %q heard %q: %q", name, sub.Subject, m.Subject, m.Data)
			}
		}
	}

	for name, nc := range machines {
		// Its own call is answered on its own inbox.
		reply, err := nc.Request("api.echo.GET.ping", nil, 5*time.Second)
		require.NoError(t, err, name)
		assert.Equal(t, "pong", string(reply.Data), name)
		// It reads no stream: the JetStream API is not among its subjects.
		_, err = nc.Request("$JS.API.INFO", nil, 500*time.Millisecond)
		assert.Error(t, err, name)
		// And it publishes nothing that is not a call.
		probe, err := service.SubscribeSync("events.forged")
		require.NoError(t, err)
		require.NoError(t, service.Flush())
		_ = nc.Publish("events.forged", []byte("x"))
		require.NoError(t, nc.Flush())
		_, err = probe.NextMsg(200 * time.Millisecond)
		assert.Error(t, err, name)
	}

	// The file's holder serves the API of its own name.
	served, err := machines["service file"].Subscribe("api.reports.GET.ping", func(m *nats.Msg) { _ = m.Respond([]byte("reports")) })
	require.NoError(t, err)
	require.NoError(t, machines["service file"].Flush())
	reply, err = admin.Request("api.reports.GET.ping", nil, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "reports", string(reply.Data))
	require.NoError(t, served.Unsubscribe())
}
