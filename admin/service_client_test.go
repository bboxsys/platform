package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAProcessPairsJoinsReportsAndIsCutOff runs a process's whole life with
// package installation against a real admin server and a real NATS server: it
// pairs, joins from its file, renews (its connection moves to the new JWT
// and to the lists the host names by then, past the first JWT's expiry),
// reports, and is refused once its service is deleted.
func TestAProcessPairsJoinsReportsAndIsCutOff(t *testing.T) {
	t.Cleanup(SetLifetimesForTest(4*time.Second, HostJWTLifetime))
	f := newProcessFixture(t)
	hub := startOperatorHub(t, f.as)
	server := httptest.NewTLSServer(f.as.Srv.Handler)
	t.Cleanup(server.Close)
	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{"admin_service": {Kind: "admin_service", URL: server.URL}}))
	f.set[0].Services = f.set[0].Services[:1]
	require.NoError(t, f.as.SetServiceProcesses(f.set))

	file := filepath.Join(t.TempDir(), "credentials.json")
	token := f.mint(t, "library").Token
	_, err := installation.Pair(t.Context(), token, "library.example.com", file, server.Client())
	require.NoError(t, err)
	_, err = installation.Pair(t.Context(), token, "library.example.com", file+".2", server.Client())
	require.ErrorIs(t, err, installation.ErrRefused)
	joined, err := installation.Join(t.Context(), installation.JoinOptions{Process: "library", File: file, Client: server.Client()})
	require.NoError(t, err)
	mine := joined.Services[0]
	assert.NotEmpty(t, joined.Certificate)

	refused := make(chan string, 1)
	session := installation.NewSession(installation.SessionOptions{
		AdminURL: joined.AdminURL, Client: server.Client(), Credentials: mine,
		Refused: func(service string) { refused <- service },
	})
	defer session.Close()

	var mc atomic.Pointer[messenger.Client]
	denied := &refusals{}
	nc, err := nats.Connect(hub.ClientURL(),
		nats.UserJWT(func() (string, error) {
			if c := mc.Load(); c != nil {
				return c.JWT(), nil
			}
			return mine.JWT, nil
		}, func(nonce []byte) ([]byte, error) {
			kp, err := nkeys.FromSeed([]byte(mine.Seed))
			if err != nil {
				return nil, err
			}
			return kp.Sign(nonce)
		}),
		nats.CustomInboxPrefix(user.AgentInboxPrefix(mine.PublicKey)), nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { denied.add(err.Error()) }))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	attached, err := messenger.NewClientFromConn(nc, "unit_testing", "library")
	require.NoError(t, err)
	attached.SetJWT(mine.JWT)
	mc.Store(attached)
	session.Attach(attached)

	require.NoError(t, nc.Publish("library.later", nil))
	require.Eventually(t, func() bool { return denied.has(`publish to "library.later"`) }, 5*time.Second, 5*time.Millisecond)

	// The report, and what the host answers.
	f.as.SetServiceReports(func(process string, product json.RawMessage) json.RawMessage {
		return json.RawMessage(`{"process":"` + process + `","took":` + string(product) + `}`)
	})
	answers := make(chan string, 16)
	ctx, stop := context.WithCancel(t.Context())
	reporter := installation.NewReporter(installation.ReporterOptions{
		AdminURL: joined.AdminURL, Client: server.Client(), Token: session.Token, Account: mine.AccountID, Version: "v1",
		Collect:  func() json.RawMessage { return json.RawMessage(`{"ready":true}`) },
		Answered: func(a json.RawMessage, _ time.Time) { answers <- string(a) },
	})
	ran := make(chan struct{})
	go func() { reporter.Run(ctx); close(ran) }()
	assert.JSONEq(t, `{"process":"library","took":{"ready":true}}`, <-answers)
	stop()
	<-ran

	// The host names another list: it arrives with a renewal, and the
	// connection outlives the JWT it was opened with.
	f.set[0].Services[0].Permissions.PublishAllow = append(f.set[0].Services[0].Permissions.PublishAllow, "library.later")
	require.NoError(t, f.as.SetServiceProcesses(f.set))
	heard, err := f.as.NewServiceSessionByID(f.tenant, "neighbor")
	require.NoError(t, err)
	defer heard.Close()
	other, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(heard.Credentials().JWT, heard.Credentials().Seed), nats.MaxReconnects(-1))
	require.NoError(t, err)
	defer other.Close()
	time.Sleep(time.Until(mine.JWTExpiresAt.Add(-1500 * time.Millisecond)))
	later, err := other.SubscribeSync("library.later")
	require.NoError(t, err)
	require.NoError(t, other.Flush())
	require.Eventually(t, func() bool {
		_ = nc.Publish("library.later", nil)
		_, err := later.NextMsg(50 * time.Millisecond)
		return err == nil
	}, 10*time.Second, 10*time.Millisecond, "the new list is in force")
	time.Sleep(time.Until(mine.JWTExpiresAt.Add(500 * time.Millisecond)))
	require.Eventually(t, nc.IsConnected, 5*time.Second, 10*time.Millisecond)
	assert.GreaterOrEqual(t, nc.Stats().Reconnects, uint64(1))

	// Deleted: the next renewal is the last thing it hears.
	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/services/"+f.tenant+":library?account_id="+f.tenant, nil, t).status)
	select {
	case service := <-refused:
		assert.Equal(t, "library", service)
	case <-time.After(10 * time.Second):
		t.Fatal("the session was not refused")
	}
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err = installation.Join(short, installation.JoinOptions{Process: "library", File: file, Client: server.Client()})
	assert.True(t, errors.Is(err, context.DeadlineExceeded))
	f.noLeak(t, []string{token, mine.Seed, mine.JWT, session.Credentials().JWT, joined.PrivateKey})
}
