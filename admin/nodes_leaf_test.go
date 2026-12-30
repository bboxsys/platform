package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/node"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNodeLeafLink runs a hub in operator mode with the admin as its
// account resolver and a node server whose leaf remote signs in with what
// pairing answered. The node's user carries a status to the hub and
// nothing else, receives nothing from the hub (the remote here sets no
// DenyImports, so the JWT alone is tested), and removal drops the link.
func TestNodeLeafLink(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.EnableNodes())
	nodes := f.as.NodesAccountID()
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
	hubOptions := &natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: acc,
		LeafNode: natsd.LeafNodeOpts{Host: "127.0.0.1", Port: natsd.RANDOM_PORT},
	}
	hub, err := natsd.NewServer(hubOptions)
	require.NoError(t, err)
	go hub.Start()
	require.True(t, hub.ReadyForConnections(5*time.Second))
	t.Cleanup(hub.Shutdown)

	// The collectors' connections: SYS (claims updates) and nodes (status).
	connectAs := func(accountID string) *nats.Conn {
		sc, err := f.as.serviceCredentialsForAccount(accountID, collectorService)
		require.NoError(t, err)
		nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(sc.JWT, sc.Seed))
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	sysMC, err := messenger.NewClientFromConn(connectAs(sys), "test", "collector")
	require.NoError(t, err)
	nodesConn := connectAs(nodes)
	nodesMC, err := messenger.NewClientFromConn(nodesConn, "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{sys: sysMC, nodes: nodesMC}}
	require.NoError(t, f.as.EnableNodes())
	everything := make(chan *nats.Msg, 16)
	_, err = nodesConn.ChanSubscribe(">", everything)
	require.NoError(t, err)
	require.NoError(t, nodesConn.Flush())

	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		EndpointNodeLeaf: {Kind: EndpointNodeLeaf, URL: fmt.Sprintf("nats-leaf://127.0.0.1:%d", hubOptions.LeafNode.Port)},
	}))
	cfg := f.pairNode(t, f.nodeToken(t, "edge-1").Token, "edge-1.example.com")

	creds := filepath.Join(t.TempDir(), "node.creds")
	userConfig, err := jwt.FormatUserConfig(cfg.JWT, []byte(cfg.Seed))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(creds, userConfig, 0o600))
	leafURL, err := url.Parse(cfg.LeafURLs[0])
	require.NoError(t, err)
	edge, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		LeafNode: natsd.LeafNodeOpts{ReconnectInterval: 100 * time.Millisecond, Remotes: []*natsd.RemoteLeafOpts{{URLs: []*url.URL{leafURL}, Credentials: creds}}},
	})
	require.NoError(t, err)
	go edge.Start()
	require.True(t, edge.ReadyForConnections(5*time.Second))
	t.Cleanup(edge.Shutdown)
	require.Eventually(t, func() bool { return hub.NumLeafNodes() == 1 }, 5*time.Second, 20*time.Millisecond, "the link comes up")
	// The hub counts the link before the node has heard what the hub
	// subscribes to, and a node drops what it knows nobody to want.
	require.Eventually(t, func() bool { return edge.GlobalAccount().Interest(node.Subject("edge-1")) > 0 }, 5*time.Second, 5*time.Millisecond, "the node hears of the hub's subscriptions")

	local, err := nats.Connect(edge.ClientURL())
	require.NoError(t, err)
	t.Cleanup(local.Close)
	fromHub := make(chan *nats.Msg, 16)
	_, err = local.ChanSubscribe(">", fromHub)
	require.NoError(t, err)
	require.NoError(t, local.Flush())

	// The status reaches the admin; nothing else of the node reaches the hub.
	st, _ := json.Marshal(node.Status{Node: "edge-1", Version: "v1", Interval: "60s", At: time.Now()})
	require.NoError(t, local.Publish("node.edge-2.status", st))
	require.NoError(t, local.Publish("other.subject", st))
	require.NoError(t, local.Publish(node.Subject("edge-1"), st))
	require.NoError(t, local.Flush())
	require.Eventually(t, func() bool {
		ns, err := f.as.Nodes()
		return err == nil && len(ns) == 1 && ns[0].Connected
	}, 5*time.Second, 20*time.Millisecond, "the status arrives")
	select {
	case m := <-everything:
		assert.Equal(t, node.Subject("edge-1"), m.Subject)
	case <-time.After(2 * time.Second):
		t.Fatal("no status on the hub")
	}

	// Nothing published on the hub reaches the node.
	require.NoError(t, nodesConn.Publish("other.subject", []byte("x")))
	require.NoError(t, nodesConn.Publish(node.Subject("edge-1"), []byte("x")))
	require.NoError(t, nodesConn.Flush())
	time.Sleep(300 * time.Millisecond)
	for len(fromHub) > 0 {
		m := <-fromHub
		// The node's own publishes come back to its local subscriber.
		assert.NotEqual(t, []byte("x"), m.Data, "the hub's %s reached the node", m.Subject)
	}
	for len(everything) > 0 {
		m := <-everything
		if string(m.Data) == "x" {
			continue // the hub's own publishes
		}
		assert.NotEqual(t, "other.subject", m.Subject, "the node's other.subject reached the hub")
		assert.NotEqual(t, "node.edge-2.status", m.Subject, "the node published as another node")
	}
	assert.Equal(t, 1, hub.NumLeafNodes(), "the link stays up")

	// Calls and events (section 7): the hub's call to this node reaches it
	// and its answer comes back; a call to another node does not reach
	// it; the node's events reach the hub, and it cannot publish as
	// another node, nor send calls.
	served, err := node.Serve(local, "edge-1", 2*time.Second, func(_ context.Context, op string, body []byte) node.Answer {
		return node.Answer{Status: 200, Body: json.RawMessage(`{"op":"` + op + `","got":` + string(body) + `}`)}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = served.Unsubscribe() })
	require.NoError(t, local.Flush())
	var answer node.Answer
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		a, err := node.Call(ctx, nodesConn, "edge-1", "items.list", map[string]int{"n": 1})
		answer = a
		return err == nil
	}, 20*time.Second, 50*time.Millisecond, "a call reaches the node and its answer the hub")
	assert.Equal(t, 200, answer.Status)
	assert.JSONEq(t, `{"op":"items.list","got":{"n":1}}`, string(answer.Body))

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	_, err = node.Call(ctx, nodesConn, "edge-2", "items.list", nil)
	cancel()
	assert.ErrorIs(t, err, node.ErrNoAnswer, "a call to another node is answered by this one")

	for len(fromHub) > 0 {
		<-fromHub
	}
	for len(everything) > 0 {
		<-everything
	}
	require.NoError(t, nodesConn.Publish(node.CallSubject("edge-2", "items.list"), []byte("y")))
	require.NoError(t, nodesConn.Flush())
	require.NoError(t, local.Publish(node.EventSubject("edge-1", "triage"), []byte("e1")))
	require.NoError(t, local.Publish(node.EventSubject("edge-2", "triage"), []byte("e2")))
	require.NoError(t, local.Publish(node.ReplySubject("edge-2", "abc"), []byte("r2")))
	require.NoError(t, local.Publish(node.CallSubject("edge-1", "items.list"), []byte("c1")))
	require.NoError(t, local.Flush())
	gotEvent := false
	// The event is the first of the four: the others would come behind it.
	for wait := time.After(10 * time.Second); wait != nil; {
		select {
		case m := <-everything:
			switch string(m.Data) {
			case "e1":
				gotEvent = true
				wait = time.After(300 * time.Millisecond)
				assert.Equal(t, node.EventSubject("edge-1", "triage"), m.Subject)
			case "e2", "r2", "c1":
				t.Errorf("the node's %s reached the hub", m.Subject)
			}
		case <-wait:
			wait = nil
		}
	}
	assert.True(t, gotEvent, "the node's event did not reach the hub")
	for len(fromHub) > 0 {
		m := <-fromHub
		assert.NotEqual(t, "y", string(m.Data), "a call to another node reached this node")
	}
	assert.Equal(t, 1, hub.NumLeafNodes(), "the link stays up")

	// Removal revokes the key, pushes the account and drops the link, for
	// good.
	r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-1", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var del map[string]any
	r.decode(t, &del)
	assert.Equal(t, true, del["pushed"])
	require.Eventually(t, func() bool { return hub.NumLeafNodes() == 0 }, 5*time.Second, 20*time.Millisecond, "the link drops")
	time.Sleep(time.Second)
	assert.Equal(t, 0, hub.NumLeafNodes(), "the revoked node cannot link again")
}
