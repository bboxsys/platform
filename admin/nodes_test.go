package admin

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/node"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claimsSink answers the controller's claims update requests on a test
// server and keeps the JWTs it was sent.
type claimsSink struct {
	mu   sync.Mutex
	jwts map[string]string
}

func (s *claimsSink) get(accountID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jwts[accountID]
}

// nodesFixture is the vault fixture with nodes enabled, node endpoints,
// and collector connections for SYS and the nodes account on a test NATS
// server, where a responder plays the controller's claims update.
func nodesFixture(t *testing.T) (*vaultFixture, string, *nats.Conn, *claimsSink) {
	t.Helper()
	f := newVaultFixture(t)
	require.NoError(t, f.as.EnableNodes())
	nodes := f.as.NodesAccountID()
	require.NotEmpty(t, nodes)
	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		EndpointNodeLeaf:          {Kind: EndpointNodeLeaf, URL: "tls://hub-leaf.example.com:443"},
		EndpointNodeLeafWebsocket: {Kind: EndpointNodeLeafWebsocket, URL: "wss://hub-ws.example.com:443"},
	}))
	srv := startTestNATS(t)
	sys, err := f.as.GetSysAccountID()
	require.NoError(t, err)
	sysMC, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
	require.NoError(t, err)
	nodesMC, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{sys: sysMC, nodes: nodesMC}}
	sink := &claimsSink{jwts: map[string]string{}}
	responder := natsConnect(t, srv)
	_, err = responder.Subscribe("$SYS.REQ.ACCOUNT.*.CLAIMS.UPDATE", func(m *nats.Msg) {
		id := strings.Split(m.Subject, ".")[3]
		sink.mu.Lock()
		sink.jwts[id] = string(m.Data)
		sink.mu.Unlock()
		_ = m.Respond([]byte(`{"data":{"code":200}}`))
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	// A second call subscribes on the nodes connection the fixture set.
	require.NoError(t, f.as.EnableNodes())
	return f, nodes, natsConnect(t, srv), sink
}

func (f *vaultFixture) nodeToken(t *testing.T, name string) NodePairingToken {
	t.Helper()
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/nodes/pairing-tokens", map[string]any{"node": name}, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var tok NodePairingToken
	r.decode(t, &tok)
	return tok
}

func (f *vaultFixture) pairNode(t *testing.T, token, hostname string) node.Config {
	t.Helper()
	r := f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": token, "hostname": hostname})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var cfg node.Config
	r.decode(t, &cfg)
	return cfg
}

func accountRevokes(t *testing.T, as *AdminServer, accountID, publicKey string) bool {
	t.Helper()
	claims, _ := accountClaims(t, as, accountID)
	_, ok := claims.Revocations[publicKey]
	return ok
}

func TestNodesNotEnabled(t *testing.T) {
	f := newVaultFixture(t)
	assert.Empty(t, f.as.NodesAccountID())
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/nodes"}, {"GET", "/api/v1/nodes/n1"}, {"DELETE", "/api/v1/nodes/n1"},
		{"GET", "/api/v1/nodes/pairing-tokens"}, {"POST", "/api/v1/nodes/pairing-tokens"}, {"DELETE", "/api/v1/nodes/pairing-tokens/x"},
	} {
		r := f.as_(f.super, f.adminAccount, c.method, c.path, map[string]any{"node": "n1"}, t)
		assert.Equal(t, http.StatusServiceUnavailable, r.status, "%s %s", c.method, c.path)
		assert.Equal(t, errNodesNotEnabled, errorBody(t, r))
	}
	r := f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": node.NewToken("https://admin.example.com", "A", "s")})
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Equal(t, errPairingNotReady, errorBody(t, r))
}

func TestNodesAccount(t *testing.T) {
	storeLocation := t.TempDir() + "/admin.db"
	as := newTestAdminServer(t, storeLocation)
	// An account named nodes made before, with JetStream, loses it.
	existing := makeAccount(t, as, NodesAccountName)
	claims, _ := accountClaims(t, as, existing)
	require.True(t, claims.Limits.IsJSEnabled())
	require.NoError(t, as.EnableNodes())
	require.NoError(t, as.EnableNodes(), "idempotent")
	assert.Equal(t, existing, as.NodesAccountID())
	claims, _ = accountClaims(t, as, existing)
	assert.False(t, claims.Limits.IsJSEnabled(), "the nodes account has no JetStream")
	assert.Contains(t, as.claimUpdates, existing, "queued for the controller")
	as.Close()

	// A start does not give it JetStream again.
	as = newTestAdminServer(t, storeLocation)
	assert.NotContains(t, as.claimUpdates, existing)
	claims, _ = accountClaims(t, as, existing)
	assert.False(t, claims.Limits.IsJSEnabled())
	as.Close()

	// A fresh admin creates it without JetStream.
	as = newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	require.NoError(t, as.EnableNodes())
	a, err := as.Store().GetAccountByName(NodesAccountName)
	require.NoError(t, err)
	assert.Equal(t, a.ID, as.NodesAccountID())
	claims, _ = accountClaims(t, as, a.ID)
	assert.False(t, claims.Limits.IsJSEnabled())
}

func TestNodePairing(t *testing.T) {
	f, nodes, _, sink := nodesFixture(t)

	// Super administrators only: a tenant administrator, and an agent or a
	// service of the admin account, are refused.
	body := map[string]any{"node": "edge-1"}
	assert.Equal(t, http.StatusForbidden, f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/nodes/pairing-tokens", body, t).status)
	_, agentBearer := f.agentToken(t, f.adminAccount, "admin-agent")
	assert.Equal(t, http.StatusForbidden, f.do(t, agentBearer, f.adminAccount, "POST", "/api/v1/nodes/pairing-tokens", body).status)
	sc, err := f.as.serviceCredentialsForAccount(f.adminAccount, "some_service")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, f.do(t, sc.JWT, f.adminAccount, "POST", "/api/v1/nodes/pairing-tokens", body).status)
	for _, path := range []string{"/api/v1/nodes", "/api/v1/nodes/edge-1", "/api/v1/nodes/pairing-tokens"} {
		assert.Equal(t, http.StatusForbidden, f.as_(f.tenantAdmin, f.tenant, "GET", path, nil, t).status, path)
		assert.Equal(t, http.StatusForbidden, f.do(t, agentBearer, f.adminAccount, "GET", path, nil).status, path)
	}
	assert.Equal(t, http.StatusForbidden, f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/nodes/edge-1", nil, t).status)

	// Names and TTLs.
	for _, bad := range []map[string]any{
		{"node": "Edge"}, {"node": "edge_1"}, {"node": "pair"}, {"node": "pairing-tokens"}, {"node": strings.Repeat("a", 41)}, {"node": ""},
		{"node": "edge-1", "ttl_minutes": 1441}, {"node": "edge-1", "ttl_minutes": -1},
	} {
		assert.Equal(t, http.StatusBadRequest, f.as_(f.super, f.adminAccount, "POST", "/api/v1/nodes/pairing-tokens", bad, t).status, "%v", bad)
	}
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/nodes/pairing-tokens", map[string]any{"node": strings.Repeat("a", 40), "ttl_minutes": 1440}, t)
	assert.Equal(t, http.StatusCreated, r.status)

	tok := f.nodeToken(t, "edge-1")
	assert.Equal(t, "edge-1", tok.Node)
	assert.Equal(t, f.super.user.ID, tok.CreatedBy)
	assert.WithinDuration(t, time.Now().Add(time.Hour), tok.ExpiresAt, time.Minute)
	require.True(t, strings.HasPrefix(tok.Token, node.TokenPrefix))
	u, account, secret, err := node.ParseToken(tok.Token)
	require.NoError(t, err)
	assert.Equal(t, "https://admin.example.com", u)
	assert.Equal(t, nodes, account)
	raw, _ := base64.RawURLEncoding.DecodeString(secret)
	assert.Len(t, raw, 32)

	// The list never has the token.
	r = f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/pairing-tokens", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.NotContains(t, string(r.body), secret)
	var open []NodePairingToken
	r.decode(t, &open)
	assert.Len(t, open, 2)
	for _, p := range open {
		assert.Empty(t, p.Token)
	}

	// Without a leaf endpoint pairing is not configured, and the token is
	// not spent.
	require.NoError(t, f.as.Store().DeleteServiceEndpoint(ServiceEndpoint{Kind: EndpointNodeLeaf}))
	require.NoError(t, f.as.Store().DeleteServiceEndpoint(ServiceEndpoint{Kind: EndpointNodeLeafWebsocket}))
	r = f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": tok.Token, "hostname": "edge-1.example.com"})
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Equal(t, errPairingNotReady, errorBody(t, r))
	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		EndpointNodeLeafWebsocket: {Kind: EndpointNodeLeafWebsocket, URL: "wss://hub-ws.example.com:443"},
		EndpointNodeLeaf:          {Kind: EndpointNodeLeaf, URL: "tls://hub-leaf.example.com:443"},
	}))
	// Nor without an intermediate CA.
	ca := f.as.intermediateCA
	f.as.intermediateCA = nil
	assert.Equal(t, http.StatusServiceUnavailable, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": tok.Token}).status)
	f.as.intermediateCA = ca

	// Pairing.
	cfg := f.pairNode(t, tok.Token, "edge-1.example.com")
	assert.Equal(t, "edge-1", cfg.Name)
	assert.Equal(t, nodes, cfg.AccountID)
	assert.Equal(t, []string{"tls://hub-leaf.example.com:443", "wss://hub-ws.example.com:443"}, cfg.LeafURLs)
	assert.NotEmpty(t, cfg.Certificate)
	assert.NotEmpty(t, cfg.PrivateKey)
	assert.NotEmpty(t, cfg.CA)
	assert.WithinDuration(t, time.Now().Add(NodeJWTLifetime), cfg.JWTExpiresAt, time.Minute)
	claims, err := jwt.DecodeUserClaims(cfg.JWT)
	require.NoError(t, err)
	assert.Equal(t, nodes, claims.Issuer)
	assert.Equal(t, mustPublicKey(t, cfg.Seed), claims.Subject)
	assert.Equal(t, cfg.JWTExpiresAt.Unix(), claims.Expires)
	assert.Equal(t, jwt.StringList{"node.edge-1.status", "node.edge-1.event.>", "node.edge-1.reply.>"}, claims.Pub.Allow)
	assert.Empty(t, claims.Pub.Deny)
	assert.Equal(t, jwt.StringList{"$LDS.>", "node.edge-1.call.>"}, claims.Sub.Allow)
	assert.ElementsMatch(t, []string{jwt.ConnectionTypeLeafnode, jwt.ConnectionTypeLeafnodeWS}, []string(claims.AllowedConnectionTypes))
	vr := jwt.CreateValidationResults()
	claims.Validate(vr)
	assert.Empty(t, vr.Errors())

	// The record.
	r = f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/edge-1", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var n Node
	r.decode(t, &n)
	assert.Equal(t, "edge-1", n.Name)
	assert.Equal(t, claims.Subject, n.PublicKey)
	assert.Equal(t, "edge-1.example.com", n.Hostname)
	assert.Equal(t, f.super.user.ID, n.PairedBy)
	assert.Equal(t, cfg.JWTExpiresAt, n.ExpiresAt.UTC())
	assert.False(t, n.Connected)
	assert.Nil(t, n.Status)
	assert.NotContains(t, string(r.body), cfg.Seed)
	assert.NotContains(t, string(r.body), cfg.JWT)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/nope", nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/NOPE", nil, t).status)

	// Spent, wrong, malformed and expired tokens, and a token with another
	// account's header, get the same answer.
	refused := f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": tok.Token, "hostname": "h"})
	assert.Equal(t, http.StatusUnauthorized, refused.status)
	assert.Equal(t, errPairingTokenInvalid, errorBody(t, refused))
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": node.NewToken(u, nodes, "nope")}))
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": "garbage"}))
	// An agent token is not a node token.
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": strings.Replace(tok.Token, node.TokenPrefix, PairingTokenPrefix, 1)}))
	tok2 := f.nodeToken(t, "edge-2")
	_, _, secret2, _ := node.ParseToken(tok2.Token)
	assert.Equal(t, refused, f.do(t, "", f.tenant, "POST", "/api/v1/nodes/pair", map[string]any{"token": tok2.Token}))
	// The same secret under another account is not this hub's.
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": node.NewToken(u, f.tenant, secret2)}))
	var rec nodePairingRecord
	require.NoError(t, f.as.Store().GetScoped(nodes, nodePairingPrefix, tok2.ID, &rec))
	rec.ExpiresAt = time.Now().Add(-time.Second)
	require.NoError(t, f.as.Store().PutScoped(nodes, nodePairingPrefix, rec.ID, rec))
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": tok2.Token}))
	assert.Equal(t, http.StatusBadRequest, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": tok2.Token, "hostname": "a b"}).status)

	// Pairing the name again replaces the node: the old key is revoked and
	// the account pushed to the controller.
	oldKey := n.PublicKey
	assert.False(t, accountRevokes(t, f.as, nodes, oldKey))
	again := f.nodeToken(t, "edge-1")
	cfg2 := f.pairNode(t, again.Token, "")
	newKey := mustPublicKey(t, cfg2.Seed)
	assert.NotEqual(t, oldKey, newKey)
	assert.True(t, accountRevokes(t, f.as, nodes, oldKey))
	assert.False(t, accountRevokes(t, f.as, nodes, newKey))
	pushed, err := jwt.DecodeAccountClaims(sink.get(nodes))
	require.NoError(t, err)
	assert.Contains(t, pushed.Revocations, oldKey, "the controller was told")
	var list []Node
	f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes", nil, t).decode(t, &list)
	require.Len(t, list, 1)
	assert.Equal(t, newKey, list[0].PublicKey)
	assert.Empty(t, list[0].Hostname)
	pair, err := tls.X509KeyPair(cfg2.Certificate, cfg2.PrivateKey)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	assert.Equal(t, []string{"edge-1"}, leaf.DNSNames, "without a hostname the certificate names the node")

	// Deleting a pairing token.
	later := f.nodeToken(t, "later")
	var del map[string]any
	f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/pairing-tokens/"+later.ID, nil, t).decode(t, &del)
	assert.Equal(t, true, del["deleted"])
	f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/pairing-tokens/"+later.ID, nil, t).decode(t, &del)
	assert.Equal(t, false, del["deleted"])
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": later.Token}))

	// Removal revokes, pushes, and deletes the node and its tokens.
	pending := f.nodeToken(t, "edge-1")
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-1", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	del = nil
	r.decode(t, &del)
	assert.Equal(t, map[string]any{"name": "edge-1", "deleted": true, "pushed": true}, del)
	assert.True(t, accountRevokes(t, f.as, nodes, newKey))
	pushed, err = jwt.DecodeAccountClaims(sink.get(nodes))
	require.NoError(t, err)
	assert.Contains(t, pushed.Revocations, newKey)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/edge-1", nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-1", nil, t).status)
	assert.Equal(t, refused, f.do(t, "", "", "POST", "/api/v1/nodes/pair", map[string]any{"token": pending.Token}), "its tokens go with it")

	// Without a controller connection the revocation is stored and queued.
	cfg3 := f.pairNode(t, f.nodeToken(t, "edge-3").Token, "edge-3.example.com")
	f.as.collectors = nil
	f.as.claimUpdates = nil
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-3", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &del)
	assert.Equal(t, false, del["pushed"])
	assert.True(t, accountRevokes(t, f.as, nodes, mustPublicKey(t, cfg3.Seed)))
	assert.Equal(t, []string{nodes}, f.as.claimUpdates)

	f.noLeak(t, []string{secret, secret2, tok.Token, tok2.Token, again.Token, cfg.Seed, cfg.JWT, cfg2.Seed, cfg2.JWT, string(cfg.PrivateKey)})
}

func TestNodeStatus(t *testing.T) {
	f, nodes, pub, _ := nodesFixture(t)
	f.pairNode(t, f.nodeToken(t, "edge-1").Token, "edge-1.example.com")
	f.pairNode(t, f.nodeToken(t, "edge-2").Token, "edge-2.example.com")

	get := func(name string) Node {
		t.Helper()
		var n Node
		f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes/"+name, nil, t).decode(t, &n)
		return n
	}
	status := func(name string, mutate func(*node.Status)) []byte {
		st := node.Status{
			Node: name, Version: "v1.2.3", At: time.Now().UTC(), StartedAt: time.Now().UTC().Add(-time.Hour),
			Interval: "60s", Services: []node.ServiceState{{Name: "knowledge", Ready: true}},
			Totals: map[string]int64{"documents": 12, "notes_2": 3},
		}
		if mutate != nil {
			mutate(&st)
		}
		b, err := json.Marshal(st)
		require.NoError(t, err)
		return b
	}
	publish := func(subject string, data []byte) {
		t.Helper()
		require.NoError(t, pub.Publish(subject, data))
		require.NoError(t, pub.Flush())
	}
	console := func(u string) func(*node.Status) { return func(st *node.Status) { st.ConsoleURL = u } }
	waitDrops := func(reason string, want int64) {
		t.Helper()
		require.Eventually(t, func() bool { return f.as.NodeStatusDrops()[reason] == want }, 2*time.Second, 10*time.Millisecond, "%s drops: %v", reason, f.as.NodeStatusDrops())
	}

	// A status is kept over NATS, with the time it came.
	publish(node.Subject("edge-1"), status("edge-1", nil))
	require.Eventually(t, func() bool { return get("edge-1").Status != nil }, 2*time.Second, 10*time.Millisecond)
	n := get("edge-1")
	assert.True(t, n.Connected)
	assert.WithinDuration(t, time.Now(), n.LastSeen, 5*time.Second)
	assert.Equal(t, "v1.2.3", n.Status.Version)
	assert.Equal(t, int64(12), n.Status.Totals["documents"])
	assert.Equal(t, []NodeServiceState{{Name: "knowledge", Ready: true}}, n.Status.Services)
	assert.Nil(t, get("edge-2").Status)

	// Dropped and counted, never kept.
	publish(node.Subject("edge-2"), append(status("edge-2", nil), make([]byte, node.MaxStatusBytes)...))
	waitDrops(NodeDropSize, 1)
	publish(node.Subject("edge-2"), []byte("{not json"))
	waitDrops(NodeDropParse, 1)
	publish(node.Subject("edge-2"), status("edge-1", nil))
	waitDrops(NodeDropName, 1)
	publish("node.EDGE.status", status("EDGE", nil))
	waitDrops(NodeDropName, 2)
	publish(node.Subject("edge-2"), status("edge-2", func(s *node.Status) {
		s.Totals = map[string]int64{}
		for i := 0; i <= node.MaxTotals; i++ {
			s.Totals[fmt.Sprintf("t%d", i)] = 1
		}
	}))
	waitDrops(NodeDropTotals, 1)
	for _, key := range []string{"Documents", "1docs", "with-dash", "a" + strings.Repeat("b", 40), ""} {
		publish(node.Subject("edge-2"), status("edge-2", func(s *node.Status) { s.Totals = map[string]int64{key: 1} }))
	}
	waitDrops(NodeDropTotals, 6)
	publish(node.Subject("ghost"), status("ghost", nil))
	waitDrops(NodeDropUnknown, 1)
	assert.Nil(t, get("edge-2").Status)
	assert.True(t, get("edge-2").LastSeen.IsZero())

	// Exactly 32 totals with good keys pass.
	publish(node.Subject("edge-2"), status("edge-2", func(s *node.Status) {
		s.Totals = map[string]int64{}
		for i := 0; i < node.MaxTotals; i++ {
			s.Totals[fmt.Sprintf("t%d", i)] = 1
		}
		s.Interval = "10s"
	}))
	require.Eventually(t, func() bool { return get("edge-2").Status != nil }, 2*time.Second, 10*time.Millisecond)

	// Connected follows three of the status's interval (60 s when it does
	// not parse).
	h := f.as.nodesHub.Load()
	age := func(name string, d time.Duration) {
		h.mu.Lock()
		l := h.last[name]
		l.at = time.Now().Add(-d)
		h.last[name] = l
		h.mu.Unlock()
	}
	age("edge-2", 29*time.Second)
	assert.True(t, get("edge-2").Connected)
	age("edge-2", 31*time.Second)
	assert.False(t, get("edge-2").Connected)
	age("edge-1", 179*time.Second)
	assert.True(t, get("edge-1").Connected)
	age("edge-1", 181*time.Second)
	assert.False(t, get("edge-1").Connected)
	publish(node.Subject("edge-1"), status("edge-1", func(s *node.Status) { s.Interval = "soon" }))
	require.Eventually(t, func() bool { return get("edge-1").Connected }, 2*time.Second, 10*time.Millisecond)
	age("edge-1", 181*time.Second)
	assert.False(t, get("edge-1").Connected)

	// The list carries the statuses; last seen is stored.
	var list []Node
	f.as_(f.super, f.adminAccount, "GET", "/api/v1/nodes", nil, t).decode(t, &list)
	require.Len(t, list, 2)
	assert.Equal(t, "edge-1", list[0].Name)
	assert.NotNil(t, list[1].Status)
	var seen agentSeen
	require.NoError(t, f.as.Store().GetScoped(nodes, nodeSeenPrefix, "edge-1", &seen))
	assert.False(t, seen.At.IsZero())

	// Removal forgets the status.
	require.Equal(t, http.StatusOK, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-2", nil, t).status)
	h.mu.Lock()
	_, kept := h.last["edge-2"]
	h.mu.Unlock()
	assert.False(t, kept)
	assert.Error(t, f.as.Store().GetScoped(nodes, nodeSeenPrefix, "edge-2", &seen))

	// No status body reaches the log.
	f.noLeak(t, []string{"v1.2.3", "notes_2", "{not json"})

	// A console's address is kept when it is one; a status with another
	// is kept without it.
	publish(node.Subject("edge-1"), status("edge-1", console("https://edge-1.example.com:9880")))
	require.Eventually(t, func() bool {
		st := get("edge-1").Status
		return st != nil && st.ConsoleURL == "https://edge-1.example.com:9880"
	}, 2*time.Second, 10*time.Millisecond)
	publish(node.Subject("edge-1"), status("edge-1", console("javascript:alert(1)")))
	require.Eventually(t, func() bool { return get("edge-1").Status.ConsoleURL == "" }, 2*time.Second, 10*time.Millisecond)
}

// TestAccountRoutesAnswerNoSeed fails if any route under /api/v1/accounts
// answers a seed key, at any depth.
func TestAccountRoutesAnswerNoSeed(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.EnableNodes())
	var hasSeed func(v any) bool
	hasSeed = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if strings.EqualFold(k, "seed") || hasSeed(e) {
					return true
				}
			}
		case []any:
			for _, e := range x {
				if hasSeed(e) {
					return true
				}
			}
		}
		return false
	}
	check := func(r vaultReply, what string) {
		t.Helper()
		var v any
		if json.Unmarshal(r.body, &v) == nil {
			assert.False(t, hasSeed(v), "%s answers a seed: %s", what, string(r.body))
		}
	}
	vars := strings.NewReplacer("{accountName}", "tenant", "{accountID}", f.tenant, "{userID}", f.tenantAdmin.user.ID, "{name}", "x")
	routes := 0
	for _, path := range []string{
		"/api/v1/accounts", "/api/v1/accounts?limit=10", "/api/v1/accounts/me", "/api/v1/accounts/name/{accountName}",
		"/api/v1/accounts/name/ADMIN", "/api/v1/accounts/name/nodes", "/api/v1/accounts/stats", "/api/v1/accounts/{accountID}",
		"/api/v1/accounts/me/apitokens",
	} {
		p := vars.Replace(path)
		for _, u := range []struct {
			who     tokenTestUser
			account string
		}{{f.super, f.adminAccount}, {f.tenantAdmin, f.tenant}} {
			r := f.as_(u.who, u.account, "GET", p, nil, t)
			check(r, "GET "+p)
			if r.status == http.StatusOK {
				routes++
			}
		}
	}
	assert.GreaterOrEqual(t, routes, 6)
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/accounts", map[string]any{"name": "fresh"}, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	check(r, "POST /api/v1/accounts")
	assert.Contains(t, string(r.body), `"public_key"`)

	// The store keeps its copy.
	a, err := f.as.Store().GetAccountByID(f.tenant)
	require.NoError(t, err)
	assert.NotEmpty(t, a.Seed)
	_, err = f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
}

// TestNodeTypesMatch keeps the admin's mirrors of package node's types and
// constants in step with it (the import cycle through the controller's
// tests keeps the admin from importing node).
func TestNodeTypesMatch(t *testing.T) {
	assert.Equal(t, node.TokenPrefix, NodeTokenPrefix)
	assert.Equal(t, node.MaxStatusBytes, NodeMaxStatusBytes)
	assert.Equal(t, node.MaxTotals, NodeMaxTotals)
	assert.Equal(t, node.Subject("x"), nodeSubject("x"))
	fields := func(v any) []string {
		var out []string
		var walk func(rt reflect.Type, prefix string)
		walk = func(rt reflect.Type, prefix string) {
			for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice {
				rt = rt.Elem()
			}
			if rt.Kind() != reflect.Struct || rt.PkgPath() == "time" {
				return
			}
			for i := 0; i < rt.NumField(); i++ {
				f := rt.Field(i)
				name := prefix + f.Tag.Get("json") + ":" + f.Type.Kind().String()
				out = append(out, name)
				walk(f.Type, name+".")
			}
		}
		walk(reflect.TypeOf(v), "")
		return out
	}
	assert.Equal(t, fields(node.Status{}), fields(NodeStatus{}))
	assert.Equal(t, fields(node.Config{}), fields(NodeConfig{}))
	assert.Equal(t, node.MaxConsoleURL, NodeMaxConsoleURL)

	tok := node.NewToken("https://a.example.com", "A", "s")
	assert.Equal(t, tok, newNodeToken("https://a.example.com", "A", "s"))
	u, a, sec, err := ParseNodeToken(tok)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example.com", "A", "s"}, []string{u, a, sec})
	for _, bad := range []string{"", "bbp1.x", NodeTokenPrefix + "!!", NodeTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(`{"u":"x"}`))} {
		_, _, _, err := ParseNodeToken(bad)
		assert.Error(t, err, bad)
	}

	in := node.Status{Node: "n", Version: "v", At: time.Now().UTC(), Interval: "60s",
		Services: []node.ServiceState{{Name: "s", Ready: true}}, Totals: map[string]int64{"a": 1}, ConsoleURL: "https://n.example.com:9880"}
	b, _ := json.Marshal(in)
	var mid NodeStatus
	require.NoError(t, json.Unmarshal(b, &mid))
	b2, _ := json.Marshal(mid)
	assert.JSONEq(t, string(b), string(b2))
}

// TestNodeConsoleURL: only a plain https address of a host is kept.
func TestNodeConsoleURL(t *testing.T) {
	for _, ok := range []string{"https://n.example.com:9880", "https://n.example.com/", "https://192.0.2.7:9880", "https://[2001:db8::1]:9880"} {
		assert.Equal(t, ok, nodeConsoleURL(ok))
	}
	for _, bad := range []string{"", "http://n.example.com", "javascript:alert(1)", "https://", "https://:9880", "//n.example.com", "n.example.com",
		"https://user:pw@n.example.com", "https://n.example.com/?next=x", "https://n.example.com/#x", "https://n.example.com/\n",
		"https://n.example.com/" + strings.Repeat("a", NodeMaxConsoleURL)} {
		assert.Empty(t, nodeConsoleURL(bad), bad)
	}
}

// TestQueuedRevocationIsPushedWithoutARestart: a removal whose push the
// controller did not take is pushed again when the system connection is
// back, and every claimsRetryEvery while it is up.
func TestQueuedRevocationIsPushedWithoutARestart(t *testing.T) {
	f, nodes, _, sink := nodesFixture(t)
	cfg := f.pairNode(t, f.nodeToken(t, "edge-1").Token, "edge-1.example.com")
	key := mustPublicKey(t, cfg.Seed)
	col := f.as.collectors
	sys, err := f.as.GetSysAccountID()
	require.NoError(t, err)

	// The system connection is gone when the node is removed.
	sysMC := col.clients[sys]
	col.mu.Lock()
	delete(col.clients, sys)
	col.mu.Unlock()
	var del map[string]any
	f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/nodes/edge-1", nil, t).decode(t, &del)
	assert.Equal(t, false, del["pushed"])
	assert.Equal(t, []string{nodes}, f.as.claimUpdates)
	revoked := func() bool {
		claims, err := jwt.DecodeAccountClaims(sink.get(nodes))
		if err != nil {
			return false
		}
		_, ok := claims.Revocations[key]
		return ok
	}
	assert.False(t, revoked())

	// Nothing to push over: the queue waits.
	var r claimsRetry
	now := time.Now()
	col.retryClaims(&r, now)
	assert.Equal(t, []string{nodes}, f.as.claimUpdates)

	// The connection is back: the next look pushes at once.
	col.mu.Lock()
	col.clients[sys] = sysMC
	col.mu.Unlock()
	col.retryClaims(&r, now.Add(time.Second))
	assert.Empty(t, f.as.claimUpdates)
	assert.True(t, revoked(), "the controller was told without a restart")

	// A push the controller refuses stays queued, and is tried again only
	// a claimsRetryEvery later.
	f.as.claimUpdates = []string{"no-such-account"}
	col.retryClaims(&r, now.Add(2*time.Second))
	assert.Equal(t, []string{"no-such-account"}, f.as.claimUpdates, "within the minute nothing is tried")
	f.as.claimUpdates = []string{nodes}
	col.retryClaims(&r, now.Add(time.Second+claimsRetryEvery))
	assert.Empty(t, f.as.claimUpdates)
}

// TestCollectorsRetryLoopStops: the loop StartCollectors starts ends with
// Close, and pushes what is queued meanwhile.
func TestCollectorsRetryLoopStops(t *testing.T) {
	f, nodes, _, sink := nodesFixture(t)
	old := claimsRetryPoll
	claimsRetryPoll = 10 * time.Millisecond
	t.Cleanup(func() { claimsRetryPoll = old })
	col := f.as.collectors
	col.stop = make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		col.retryClaimsLoop(col.stop)
	}()
	sink.mu.Lock()
	delete(sink.jwts, nodes)
	sink.mu.Unlock()
	f.as.claimUpdatesMu.Lock()
	f.as.claimUpdates = []string{nodes}
	f.as.claimUpdatesMu.Unlock()
	require.Eventually(t, func() bool { return sink.get(nodes) != "" }, 5*time.Second, 10*time.Millisecond)
	col.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry loop did not stop")
	}
	col.Close() // a second close is harmless
}

// TestPlatformAccountsCannotBeDeleted: the accounts API refuses the
// system account, the admin account and the nodes account, and still
// deletes any other.
func TestPlatformAccountsCannotBeDeleted(t *testing.T) {
	f, nodes, _, _ := nodesFixture(t)
	sys, err := f.as.GetSysAccountID()
	require.NoError(t, err)
	for name, id := range map[string]string{"system": sys, "admin": f.adminAccount, "nodes": nodes} {
		r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+id, nil, t)
		assert.Equal(t, http.StatusConflict, r.status, name)
		assert.Contains(t, errorBody(t, r), "the "+name+" account cannot be deleted")
		_, err := f.as.Store().GetAccountByID(id)
		assert.NoError(t, err, "%s is still there", name)
	}
	assert.Equal(t, nodes, f.as.NodesAccountID())
	r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+f.other, nil, t)
	assert.Equal(t, http.StatusNoContent, r.status)
	_, err = f.as.Store().GetAccountByID(f.other)
	assert.Error(t, err)
}
