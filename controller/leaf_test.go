package controller

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/user"
)

// leafSubject is the one subject the test's node may publish on the hub.
const leafSubject = "node.test.status"

// testOperator is an operator, its system account and an account resolver
// over plain HTTP serving the account JWTs it signed. Each side of a leaf
// test has its own: the hub is not the node's trust anchor.
type testOperator struct {
	key      nkeys.KeyPair
	jwt      string
	sysID    string
	resolver *httptest.Server
	mu       sync.Mutex
	accounts map[string]string
}

func newTestOperator(t *testing.T) *testOperator {
	t.Helper()
	key, err := nkeys.CreateOperator()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	o := &testOperator{key: key, accounts: map[string]string{}}
	o.resolver = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/jwt/v1/accounts/")
		if id == "" {
			return // the resolver's probe at start
		}
		o.mu.Lock()
		token, ok := o.accounts[id]
		o.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(token))
	}))
	t.Cleanup(o.resolver.Close)
	sys, _ := o.account(t, "SYS", false)
	o.sysID = sys
	claims := jwt.NewOperatorClaims(public)
	claims.SystemAccount = sys
	o.jwt, err = claims.Encode(key)
	require.NoError(t, err)
	return o
}

// account signs an account and serves its JWT, and answers its public key
// and key pair.
func (o *testOperator) account(t *testing.T, name string, jetStream bool) (string, nkeys.KeyPair) {
	t.Helper()
	key, err := nkeys.CreateAccount()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	claims := jwt.NewAccountClaims(public)
	claims.Name = name
	if jetStream {
		claims.Limits.JetStreamLimits = user.JetStreamLimits()
	}
	token, err := claims.Encode(o.key)
	require.NoError(t, err)
	o.mu.Lock()
	o.accounts[public] = token
	o.mu.Unlock()
	return public, key
}

// testUser is a user JWT and its seed.
type testUser struct{ jwt, seed string }

// newTestUser signs a user of account; perms, when not nil, sets its
// permissions.
func newTestUser(t *testing.T, account nkeys.KeyPair, perms func(*jwt.UserClaims)) testUser {
	t.Helper()
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	claims := jwt.NewUserClaims(public)
	if perms != nil {
		perms(claims)
	}
	token, err := claims.Encode(account)
	require.NoError(t, err)
	seed, err := key.Seed()
	require.NoError(t, err)
	return testUser{jwt: token, seed: string(seed)}
}

// config is a controller of this operator on any port, JetStream on.
func (o *testOperator) config(t *testing.T, p testPKI, domain string) ControllerConfig {
	t.Helper()
	return ControllerConfig{
		Application:     "unit_testing",
		Port:            anyPort,
		KeyFile:         p.keyFile,
		CertFile:        p.certFile,
		CAFile:          p.caFile,
		OperatorJWT:     o.jwt,
		SystemAccountID: o.sysID,
		ResolverURL:     o.resolver.URL + "/jwt/v1/accounts/",
		JetStream:       true,
		StoreDir:        t.TempDir(),
		JetStreamDomain: domain,
	}
}

// leafWorld is a hub and the accounts and users of both sides.
type leafWorld struct {
	hubPKI, nodePKI testPKI
	hubOp, nodeOp   *testOperator

	// The hub's nodes account: the node's status-only leaf user, the same
	// with its subscribe permission written as a deny, a leaf user
	// without any permission, and a client that watches.
	nodesAccount string
	leafUser     testUser
	denyAllUser  testUser
	wideUser     testUser
	hubClient    testUser

	// The node's bound account and another one, each with a client.
	linkAccount string
	linkClient  testUser
	workAccount string
	workClient  testUser
}

// StatusOnly is the leaf user's permissions docs/NODES.md section 3 asks
// for: publish the status subject alone and subscribe nothing. The leaf
// protocol itself needs no subscribe permission (nats-server never checks
// the loop-detection subject $LDS.>), but "nothing" has to be an allow
// list: an empty allow list in a JWT means everything, and a deny of ">"
// silences the link (TestLeafSubscribeDenySilencesTheLink).
func statusOnly(c *jwt.UserClaims) {
	c.Pub.Allow.Add(leafSubject)
	c.Sub.Allow.Add("$LDS.>")
}

func newLeafWorld(t *testing.T) *leafWorld {
	t.Helper()
	w := &leafWorld{
		hubPKI:  newTestPKI(t),
		nodePKI: newTestPKI(t),
		hubOp:   newTestOperator(t),
		nodeOp:  newTestOperator(t),
	}
	var nodesKey, linkKey, workKey nkeys.KeyPair
	w.nodesAccount, nodesKey = w.hubOp.account(t, "nodes", false)
	w.leafUser = newTestUser(t, nodesKey, statusOnly)
	w.denyAllUser = newTestUser(t, nodesKey, func(c *jwt.UserClaims) {
		c.Pub.Allow.Add(leafSubject)
		c.Sub.Deny.Add(">")
	})
	w.wideUser = newTestUser(t, nodesKey, nil)
	w.hubClient = newTestUser(t, nodesKey, nil)
	w.linkAccount, linkKey = w.nodeOp.account(t, "node-link", true)
	w.linkClient = newTestUser(t, linkKey, nil)
	w.workAccount, workKey = w.nodeOp.account(t, "work", true)
	w.workClient = newTestUser(t, workKey, nil)
	return w
}

// hubConfig is the hub's controller with a leaf listener and a WebSocket
// port.
func (w *leafWorld) hubConfig(t *testing.T) ControllerConfig {
	t.Helper()
	cfg := w.hubOp.config(t, w.hubPKI, "")
	cfg.LeafPort = reservedPort(t)
	cfg.WebsocketPort = anyPort
	return cfg
}

// remote is a link to the hub's leaf port as user, binding node-link.
func (w *leafWorld) remote(hub ControllerConfig, u testUser) LeafRemote {
	return LeafRemote{
		URLs:         []string{fmt.Sprintf("tls://localhost:%d", hub.LeafPort)},
		LocalAccount: w.linkAccount,
		JWT:          u.jwt,
		Seed:         u.seed,
		CertPEM:      w.hubPKI.cert,
		KeyPEM:       w.hubPKI.key,
		CAPEM:        w.hubPKI.ca,
	}
}

// startNode runs the node's controller with the given remotes.
func (w *leafWorld) startNode(t *testing.T, remotes ...LeafRemote) (*Controller, ControllerConfig) {
	t.Helper()
	cfg := w.nodeOp.config(t, w.nodePKI, "node")
	cfg.LeafRemotes = remotes
	ctrl, _ := startTestController(t, &cfg)
	return ctrl, cfg
}

// client connects u to the controller of cfg with p's pair.
func client(t *testing.T, cfg ControllerConfig, p testPKI, u testUser) *nats.Conn {
	t.Helper()
	nc, err := dial(cfg, clientTLS(t, p, p.cert, p.key), nats.UserJWTAndSeed(u.jwt, u.seed))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

// requireLinked waits until ctrl has n leaf connections.
func requireLinked(t *testing.T, ctrl *Controller, n int, wait time.Duration) {
	t.Helper()
	require.Eventually(t, func() bool { return ctrl.natsdserver.NumLeafNodes() == n },
		wait, 20*time.Millisecond, "leaf connections: want %d", n)
}

// watch subscribes to everything on nc and flushes.
func watch(t *testing.T, nc *nats.Conn) *nats.Subscription {
	t.Helper()
	sub, err := nc.SubscribeSync(">")
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	return sub
}

// requireNext answers the next message's subject and data on sub.
func requireNext(t *testing.T, sub *nats.Subscription) (string, string) {
	t.Helper()
	msg, err := sub.NextMsg(10 * time.Second)
	require.NoError(t, err)
	return msg.Subject, string(msg.Data)
}

// requireSilent expects nothing on sub for a while: there is no message on
// the link's far side to mark the end of what could have crossed.
func requireSilent(t *testing.T, sub *nats.Subscription) {
	t.Helper()
	msg, err := sub.NextMsg(500 * time.Millisecond)
	require.ErrorIs(t, err, nats.ErrTimeout, "unexpected message on %v", subjectOf(msg))
}

func subjectOf(msg *nats.Msg) string {
	if msg == nil {
		return ""
	}
	return msg.Subject
}

// publishUntilSeen publishes on subject from pub until sub receives it:
// interest crosses the link a moment after the link comes up.
func publishUntilSeen(t *testing.T, pub *nats.Conn, subject string, sub *nats.Subscription) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		require.NoError(t, pub.Publish(subject, []byte("probe")))
		require.NoError(t, pub.Flush())
		msg, err := sub.NextMsg(200 * time.Millisecond)
		if err == nil {
			require.Equal(t, subject, msg.Subject)
			// Drain the probes still in flight.
			for {
				if _, err := sub.NextMsg(200 * time.Millisecond); err != nil {
					return
				}
			}
		}
	}
	t.Fatalf("nothing published on %s crossed the link", subject)
}

// TestLeafStatusOnlyLink is the node's link as docs/NODES.md has it: a leaf
// user that may publish node.test.status alone and subscribe nothing, and
// one bound account.
func TestLeafStatusOnlyLink(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	hub, hubLog := startTestController(t, &hubCfg)
	require.Equal(t, hubCfg.LeafPort, hub.Options.LeafNode.Port)
	require.Len(t, hub.Options.LeafNode.TLSConfig.Certificates, 1)
	require.Equal(t, tls.RequireAndVerifyClientCert, hub.Options.LeafNode.TLSConfig.ClientAuth)
	require.False(t, hub.Options.LeafNode.TLSHandshakeFirst)

	node, nodeCfg := w.startNode(t, w.remote(hubCfg, w.leafUser))
	requireLinked(t, node, 1, 10*time.Second)
	requireLinked(t, hub, 1, 10*time.Second)

	hubNC := client(t, hubCfg, w.hubPKI, w.hubClient)
	link := client(t, nodeCfg, w.nodePKI, w.linkClient)
	work := client(t, nodeCfg, w.nodePKI, w.workClient)
	seen := watch(t, hubNC)
	// The admin's subscription, a wildcard as the hub's own JetStream
	// interest is.
	statuses, err := hubNC.SubscribeSync("node.*.status")
	require.NoError(t, err)
	publishUntilSeen(t, link, leafSubject, seen)

	t.Run("the status subject alone reaches the hub", func(t *testing.T) {
		for _, s := range []string{"node.test.other", "node.other.status", "greeting", "_INBOX.x"} {
			require.NoError(t, link.Publish(s, []byte("denied")))
		}
		require.NoError(t, work.Publish(leafSubject, []byte("work")))
		require.NoError(t, work.Publish("greeting", []byte("work")))
		require.NoError(t, work.Flush())
		require.NoError(t, link.Publish(leafSubject, []byte("marker")))
		require.NoError(t, link.Flush())
		// One link, in order: what was published before the marker and
		// is not the marker never crossed.
		subject, data := requireNext(t, seen)
		require.Equal(t, leafSubject, subject)
		require.Equal(t, "marker", data)
		requireSilent(t, seen)
		for {
			msg, err := statuses.NextMsg(time.Second)
			require.NoError(t, err)
			if string(msg.Data) == "marker" {
				break
			}
			require.Equal(t, "probe", string(msg.Data))
		}
	})

	t.Run("nothing published on the hub reaches the node", func(t *testing.T) {
		nodeSeen := watch(t, link)
		for _, s := range []string{leafSubject, "greeting", "node.test.x"} {
			require.NoError(t, hubNC.Publish(s, []byte("from the hub")))
		}
		require.NoError(t, hubNC.Flush())
		requireSilent(t, nodeSeen)
	})

	t.Run("the link survives and the hub logged no violation", func(t *testing.T) {
		require.Equal(t, 1, node.natsdserver.NumLeafNodes())
		require.False(t, hubLog.has("Permissions Violation"), "hub errors: %v", hubLog.lines)
	})
}

// TestLeafWideUserCarriesOnlyTheBoundAccount gives the leaf user every
// permission and imports everything: the link still carries the bound
// account alone, never the node's other accounts.
func TestLeafWideUserCarriesOnlyTheBoundAccount(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	startTestController(t, &hubCfg)
	node, nodeCfg := w.startNode(t, w.remote(hubCfg, w.wideUser))
	requireLinked(t, node, 1, 10*time.Second)

	hubNC := client(t, hubCfg, w.hubPKI, w.hubClient)
	link := client(t, nodeCfg, w.nodePKI, w.linkClient)
	work := client(t, nodeCfg, w.nodePKI, w.workClient)
	seen := watch(t, hubNC)
	publishUntilSeen(t, link, leafSubject, seen)

	// Wide: any subject of the bound account crosses, and the hub reaches
	// the node, so the silence of the work account below is the binding's.
	require.NoError(t, work.Publish(leafSubject, []byte("work")))
	require.NoError(t, work.Publish("greeting", []byte("work")))
	require.NoError(t, work.Flush())
	require.NoError(t, link.Publish("greeting", []byte("marker")))
	require.NoError(t, link.Flush())
	subject, data := requireNext(t, seen)
	require.Equal(t, "greeting", subject)
	require.Equal(t, "marker", data)

	workSeen := watch(t, work)
	linkSeen := watch(t, link)
	publishUntilSeen(t, hubNC, "hub.hello", linkSeen)
	requireSilent(t, workSeen)
}

// TestLeafDenySilencesTheLink pins two behaviours of nats-server v2.15.1
// that docs/NODES.md works around. A remote's import denies, and the
// subscribe denies the hub hands the node in its INFO, are also applied to
// what the node sends as soon as the hub announces a wildcard interest that
// overlaps them (client.go, loadMsgDenyFilterIfNeeded and checkDenySub).
// The hub always announces one ($JS.API.> with JetStream, node.*.status for
// the admin), so a deny of ">" stops the status as well. When a release
// changes that, these fail and the workaround can go.
func TestLeafDenySilencesTheLink(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	startTestController(t, &hubCfg)
	hubNC := client(t, hubCfg, w.hubPKI, w.hubClient)
	seen, err := hubNC.SubscribeSync("node.*.status")
	require.NoError(t, err)
	require.NoError(t, hubNC.Flush())

	requireNothingCrosses := func(t *testing.T, link *nats.Conn) {
		t.Helper()
		for i := 0; i < 5; i++ {
			require.NoError(t, link.Publish(leafSubject, []byte("status")))
			require.NoError(t, link.Flush())
			requireSilent(t, seen)
		}
	}

	t.Run("DenyImports on the remote", func(t *testing.T) {
		remote := w.remote(hubCfg, w.wideUser)
		remote.DenyImports = []string{">"}
		node, nodeCfg := w.startNode(t, remote)
		requireLinked(t, node, 1, 10*time.Second)
		link := client(t, nodeCfg, w.nodePKI, w.linkClient)

		// What it is for: nothing published on the hub reaches the node,
		// even with a node-link subscriber and a hub user that allows it.
		nodeSeen := watch(t, link)
		for i := 0; i < 5; i++ {
			require.NoError(t, hubNC.Publish("hub.hello", []byte("from the hub")))
			require.NoError(t, hubNC.Flush())
			requireSilent(t, nodeSeen)
		}
		// What it costs: the status stays on the node too.
		requireNothingCrosses(t, link)
		node.Close()
	})

	t.Run("a subscribe deny in the leaf user's JWT", func(t *testing.T) {
		node, nodeCfg := w.startNode(t, w.remote(hubCfg, w.denyAllUser))
		requireLinked(t, node, 1, 10*time.Second)
		requireNothingCrosses(t, client(t, nodeCfg, w.nodePKI, w.linkClient))
	})
}

// TestLeafTLSFirst links through a leaf listener that expects TLS first,
// set apart from the client port's choice.
func TestLeafTLSFirst(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	first := true
	hubCfg.LeafHandshakeFirst = &first
	hub, _ := startTestController(t, &hubCfg)
	require.True(t, hub.Options.LeafNode.TLSHandshakeFirst)
	require.Equal(t, DefaultHandshakeFirstFallback, hub.Options.LeafNode.TLSHandshakeFirstFallback)
	require.False(t, hub.Options.TLSHandshakeFirst, "the client port keeps its own choice")

	hubNC := client(t, hubCfg, w.hubPKI, w.hubClient)
	seen := watch(t, hubNC)

	t.Run("the listener waits for the client's TLS", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", hubCfg.LeafPort), 5*time.Second)
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(DefaultHandshakeFirstFallback/2)))
		n, _ := conn.Read(make([]byte, 1))
		require.Zero(t, n, "no INFO before the fallback")
	})

	t.Run("a TLS-first remote", func(t *testing.T) {
		remote := w.remote(hubCfg, w.leafUser)
		remote.HandshakeFirst = true
		node, nodeCfg := w.startNode(t, remote)
		requireLinked(t, node, 1, 10*time.Second)
		publishUntilSeen(t, client(t, nodeCfg, w.nodePKI, w.linkClient), leafSubject, seen)
		node.Close()
		requireLinked(t, hub, 0, 10*time.Second)
	})

	t.Run("a remote that waits for INFO gets it after the fallback", func(t *testing.T) {
		node, nodeCfg := w.startNode(t, w.remote(hubCfg, w.leafUser))
		requireLinked(t, node, 1, 10*time.Second)
		publishUntilSeen(t, client(t, nodeCfg, w.nodePKI, w.linkClient), leafSubject, seen)
	})

	t.Run("a TLS-first remote does not link to a listener that speaks first", func(t *testing.T) {
		plain := w.hubConfig(t)
		plainHub, _ := startTestController(t, &plain)
		remote := w.remote(plain, w.leafUser)
		remote.HandshakeFirst = true
		node, _ := w.startNode(t, remote)
		time.Sleep(2 * time.Second)
		require.Zero(t, node.natsdserver.NumLeafNodes())
		require.Zero(t, plainHub.natsdserver.NumLeafNodes())
	})

	t.Run("nil follows HandshakeFirst", func(t *testing.T) {
		cfg := ControllerConfig{HandshakeFirst: true}
		require.True(t, leafHandshakeFirst(cfg))
		off := false
		cfg.LeafHandshakeFirst = &off
		require.False(t, leafHandshakeFirst(cfg))
	})
}

// TestLeafClientCertificates: the leaf listener asks for the client pair
// as the client port does, and stops asking with NoClientCertificates.
func TestLeafClientCertificates(t *testing.T) {
	w := newLeafWorld(t)
	withoutPair := func(hub ControllerConfig) LeafRemote {
		r := w.remote(hub, w.leafUser)
		r.CertPEM, r.KeyPEM = nil, nil
		return r
	}

	t.Run("refused without a pair", func(t *testing.T) {
		hubCfg := w.hubConfig(t)
		hub, _ := startTestController(t, &hubCfg)
		node, _ := w.startNode(t, withoutPair(hubCfg))
		time.Sleep(2 * time.Second)
		require.Zero(t, node.natsdserver.NumLeafNodes())
		require.Zero(t, hub.natsdserver.NumLeafNodes())
	})

	t.Run("linked without a pair with NoClientCertificates", func(t *testing.T) {
		hubCfg := w.hubConfig(t)
		hubCfg.NoClientCertificates = true
		hub, _ := startTestController(t, &hubCfg)
		require.Equal(t, tls.NoClientCert, hub.Options.LeafNode.TLSConfig.ClientAuth)
		node, _ := w.startNode(t, withoutPair(hubCfg))
		requireLinked(t, node, 1, 10*time.Second)
	})
}

// TestLeafOverWebSocket links through the hub's WebSocket port with a
// wss:// URL.
func TestLeafOverWebSocket(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	hub, _ := startTestController(t, &hubCfg)
	remote := w.remote(hubCfg, w.leafUser)
	remote.URLs = []string{fmt.Sprintf("wss://localhost:%d", hubCfg.WebsocketPort)}
	remote.HandshakeFirst = true // means nothing on WebSocket
	node, nodeCfg := w.startNode(t, remote)
	requireLinked(t, node, 1, 10*time.Second)
	requireLinked(t, hub, 1, 10*time.Second)

	hubNC := client(t, hubCfg, w.hubPKI, w.hubClient)
	link := client(t, nodeCfg, w.nodePKI, w.linkClient)
	seen := watch(t, hubNC)
	publishUntilSeen(t, link, leafSubject, seen)
	require.NoError(t, link.Publish("greeting", []byte("denied")))
	require.NoError(t, link.Publish(leafSubject, []byte("marker")))
	require.NoError(t, link.Flush())
	_, data := requireNext(t, seen)
	require.Equal(t, "marker", data)
}

// TestLeafNodeStartsWithTheHubDown starts the node first: it starts, and
// links once the hub comes up.
func TestLeafNodeStartsWithTheHubDown(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	node, nodeCfg := w.startNode(t, w.remote(hubCfg, w.leafUser))
	require.True(t, node.Ready())
	require.Equal(t, 0, node.natsdserver.NumLeafNodes())
	// A node pings its hub often enough to notice a dead link held open
	// by a router.
	require.Equal(t, LeafPingInterval, node.Options.PingInterval)
	require.Equal(t, 2, node.Options.MaxPingsOut)
	link := client(t, nodeCfg, w.nodePKI, w.linkClient)
	require.NoError(t, link.Publish(leafSubject, []byte("nobody")))
	require.NoError(t, link.Flush())

	hub, _ := startTestController(t, &hubCfg)
	require.NotEqual(t, LeafPingInterval, hub.Options.PingInterval)
	requireLinked(t, node, 1, 20*time.Second)
	publishUntilSeen(t, link, leafSubject, watch(t, client(t, hubCfg, w.hubPKI, w.hubClient)))
}

// TestValidateLeafRemotes refuses what NewController would, naming the
// field and never a value.
func TestValidateLeafRemotes(t *testing.T) {
	w := newLeafWorld(t)
	hubCfg := w.hubConfig(t)
	good := w.remote(hubCfg, w.leafUser)
	cfg := ControllerConfig{SystemAccountID: w.nodeOp.sysID, LeafRemotes: []LeafRemote{good}}
	require.NoError(t, ValidateLeafRemotes(cfg))

	other := newTestUser(t, mustAccount(t), nil)
	cases := map[string]func(*LeafRemote){
		"system account":   func(r *LeafRemote) { r.LocalAccount = w.nodeOp.sysID },
		"not an account":   func(r *LeafRemote) { r.LocalAccount = "node-link" },
		"no URL":           func(r *LeafRemote) { r.URLs = nil },
		"nats scheme":      func(r *LeafRemote) { r.URLs = []string{"nats://localhost:4222"} },
		"mixed schemes":    func(r *LeafRemote) { r.URLs = append(r.URLs, "wss://localhost:443") },
		"no seed":          func(r *LeafRemote) { r.Seed = "" },
		"bad seed":         func(r *LeafRemote) { r.Seed = "SUnot-a-seed" },
		"account seed":     func(r *LeafRemote) { r.Seed = accountSeed(t) },
		"bad JWT":          func(r *LeafRemote) { r.JWT = "not.a.jwt" },
		"another user JWT": func(r *LeafRemote) { r.JWT = other.jwt },
		"broken pair":      func(r *LeafRemote) { r.KeyPEM = w.nodePKI.key },
		"empty CA":         func(r *LeafRemote) { r.CAPEM = []byte("no certificate") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			r := good
			r.URLs = append([]string(nil), good.URLs...)
			change(&r)
			err := ValidateLeafRemotes(ControllerConfig{SystemAccountID: w.nodeOp.sysID, LeafRemotes: []LeafRemote{good, r}})
			require.Error(t, err)
			require.Contains(t, err.Error(), "leaf remote 1:")
			for _, secret := range []string{r.Seed, r.JWT, w.leafUser.seed, w.leafUser.jwt} {
				if secret != "" {
					require.NotContains(t, err.Error(), secret)
				}
			}
		})
	}
}

func mustAccount(t *testing.T) nkeys.KeyPair {
	t.Helper()
	key, err := nkeys.CreateAccount()
	require.NoError(t, err)
	return key
}

func accountSeed(t *testing.T) string {
	t.Helper()
	seed, err := mustAccount(t).Seed()
	require.NoError(t, err)
	return string(seed)
}

// The remote's TLS client trusts CAPEM alone when it is set.
func TestRemoteLeafTLS(t *testing.T) {
	w := newLeafWorld(t)
	r := w.remote(w.hubConfig(t), w.leafUser)
	o, err := remoteLeafOpts(r, w.nodeOp.sysID)
	require.NoError(t, err)
	require.True(t, o.TLS)
	require.Len(t, o.TLSConfig.Certificates, 1)
	require.Empty(t, o.TLSConfig.ServerName, "the URL's host names the hub")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(w.hubPKI.ca)
	require.True(t, o.TLSConfig.RootCAs.Equal(pool))
	require.True(t, o.IgnoreDiscoveredServers)

	r.ServerName = "hub.example.com"
	r.CAPEM = nil
	o, err = remoteLeafOpts(r, w.nodeOp.sysID)
	require.NoError(t, err)
	require.Equal(t, "hub.example.com", o.TLSConfig.ServerName)
	require.Nil(t, o.TLSConfig.RootCAs, "the system roots")
}
