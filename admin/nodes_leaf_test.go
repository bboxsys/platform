package admin

import (
	"encoding/json"
	"fmt"
	"net"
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

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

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
	leafPort := freePort(t)
	hub, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: acc,
		LeafNode: natsd.LeafNodeOpts{Host: "127.0.0.1", Port: leafPort},
	})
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
		EndpointNodeLeaf: {Kind: EndpointNodeLeaf, URL: fmt.Sprintf("nats-leaf://127.0.0.1:%d", leafPort)},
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
