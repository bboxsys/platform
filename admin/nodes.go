package admin

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// The hub's side of docs/NODES.md: the nodes account, node pairing
// tokens, pairing, the node list, removal and the status subscriber. A
// pairing token, a node's seed and JWT and a status body never reach a
// log, an error or a list view.

const (
	// NodesAccountName is the account a node's user lives in.
	NodesAccountName = "nodes"
	// EndpointNodeLeaf and EndpointNodeLeafWebsocket are the service
	// endpoint kinds whose URLs a pairing answers as LeafURLs, in that
	// order.
	EndpointNodeLeaf          = "node_leaf"
	EndpointNodeLeafWebsocket = "node_leaf_websocket"
	// NodeJWTLifetime is how long a node's user JWT lasts. A node pairs
	// again within it; there is no renewal.
	NodeJWTLifetime = 365 * 24 * time.Hour
	// MaxNodeNameLength bounds a node's name, a DNS label.
	MaxNodeNameLength = 40

	nodeRecordPrefix   = "node"
	nodeSeenPrefix     = "nodeseen"
	nodePairingPrefix  = "nodepairing"
	nodesHubKey        = "nodes_hub"
	nodeStatusSubject  = "node.*.status"
	nodeDefaultEvery   = 60 * time.Second
	nodeMaxEvery       = time.Hour
	errNodesNotEnabled = "nodes are not enabled"
	errNodeNotFound    = "node not found"
	errPairingNotReady = "pairing is not configured"
)

// The node's side is package node, which imports the controller; the
// controller's tests import this package, so the types the two share are
// mirrored here, JSON for JSON (TestNodeTypesMatch keeps them in step).

// NodeTokenPrefix starts every node pairing token (node.TokenPrefix).
const NodeTokenPrefix = "bbn1."

// NodeMaxStatusBytes and NodeMaxTotals bound a status (NodeMaxStatusBytes,
// NodeMaxTotals).
const (
	NodeMaxStatusBytes = 16 << 10
	NodeMaxTotals      = 32
	// NodeMaxConsoleURL is node.MaxConsoleURL.
	NodeMaxConsoleURL = 300
)

// NodeStatus is node.Status: what a node publishes on node.{name}.status.
type NodeStatus struct {
	Node      string             `json:"node"`
	Version   string             `json:"version"`
	At        time.Time          `json:"at"`
	StartedAt time.Time          `json:"started_at"`
	Interval  string             `json:"interval"`
	Services  []NodeServiceState `json:"services"`
	Totals    map[string]int64   `json:"totals"`
	// ConsoleURL is where a person opens the node's own console. The hub
	// keeps only what nodeConsoleURL lets through.
	ConsoleURL string `json:"console_url,omitempty"`
}

// NodeServiceState is node.ServiceState.
type NodeServiceState struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// NodeConfig is node.Config: what pairing answers. It holds the node's
// seed and private key: never logged.
type NodeConfig struct {
	Name         string          `json:"name"`
	AccountID    string          `json:"account_id"`
	JWT          string          `json:"jwt"`
	Seed         string          `json:"seed"`
	Certificate  pki.Certificate `json:"certificate"`
	PrivateKey   pki.PrivateKey  `json:"private_key"`
	CA           pki.Certificate `json:"ca"`
	LeafURLs     []string        `json:"leaf_urls"`
	JWTExpiresAt time.Time       `json:"jwt_expires_at"`
}

// nodeSubject is node.Subject.
func nodeSubject(name string) string { return "node." + name + ".status" }

// newNodeToken is node.NewToken.
func newNodeToken(adminURL, accountID, secret string) string {
	b, _ := json.Marshal(pairingPayload{U: adminURL, A: accountID, S: secret})
	return NodeTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseNodeToken is node.ParseToken: the admin URL, the nodes account and
// the secret of a node pairing token. Its errors never quote the token.
func ParseNodeToken(token string) (adminURL, accountID, secret string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), NodeTokenPrefix)
	if !ok {
		return "", "", "", errors.New("node pairing token: wrong prefix")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(rest, "="))
	if err != nil {
		return "", "", "", errors.New("node pairing token: not base64url")
	}
	var p pairingPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.A == "" || p.S == "" {
		return "", "", "", errors.New("node pairing token: malformed")
	}
	return p.U, p.A, p.S, nil
}

// nodeLeafSubscribe is the subscribe permission every node's user has: the
// leaf protocol's loop detection subject. nodeUserClaims adds the node's
// own calls (node.{name}.call.>). On the hub a leaf user's subscribe
// permissions are what the hub may send to the node; nothing else goes
// there.
var nodeLeafSubscribe = []string{"$LDS.>"}

// nodeTotalKey is what a key of node.Status.Totals must match.
var nodeTotalKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Reasons a status message is dropped (NodeStatusDrops).
const (
	NodeDropSize    = "size"
	NodeDropParse   = "parse"
	NodeDropName    = "name"
	NodeDropTotals  = "totals"
	NodeDropUnknown = "unknown"
)

// NodePairingToken is a node pairing token as the routes show it. Token
// is set in the answer of POST /api/v1/nodes/pairing-tokens only.
type NodePairingToken struct {
	ID        string    `json:"id"`
	Node      string    `json:"node"`
	Token     string    `json:"token,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// Node is a paired node as the routes show it.
type Node struct {
	Name      string    `json:"name"`
	PublicKey string    `json:"public_key"`
	Hostname  string    `json:"hostname,omitempty"`
	PairedAt  time.Time `json:"paired_at"`
	PairedBy  string    `json:"paired_by"`
	// ExpiresAt is the node JWT's expiry.
	ExpiresAt time.Time `json:"expires_at"`
	// LastSeen is when the last status was received.
	LastSeen time.Time `json:"last_seen,omitzero"`
	// Connected is true while the last status is younger than three of
	// its interval.
	Connected bool `json:"connected"`
	// Status is the last status, kept in memory: none after a restart
	// until the node publishes again.
	Status *NodeStatus `json:"status,omitempty"`
}

// nodeRecord is a node as the store keeps it.
type nodeRecord struct {
	Name      string    `json:"name"`
	PublicKey string    `json:"public_key"`
	Hostname  string    `json:"hostname,omitempty"`
	PairedAt  time.Time `json:"paired_at"`
	PairedBy  string    `json:"paired_by"`
	ExpiresAt time.Time `json:"expires_at"`
}

// nodePairingRecord is a node pairing token as the store keeps it: the
// SHA-256 of its secret, never the token.
type nodePairingRecord struct {
	ID        string    `json:"id"`
	Node      string    `json:"node"`
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (p nodePairingRecord) view() NodePairingToken {
	return NodePairingToken{ID: p.ID, Node: p.Node, ExpiresAt: p.ExpiresAt, CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt}
}

// nodesHubRecord names the nodes account in the store, so a start does
// not give it JetStream (Store.EnableAccountsJetStream).
type nodesHubRecord struct {
	AccountID string `json:"account_id"`
}

// nodeHub is the state of the nodes of an admin that EnableNodes turned
// them on for.
type nodeHub struct {
	accountID string
	// writeMu serializes pairing and removal: each signs the nodes
	// account again.
	writeMu sync.Mutex
	mu      sync.Mutex
	last    map[string]nodeLast
	drops   map[string]int64
	sub     *nats.Subscription
	subConn *nats.Conn
}

// nodeLast is the last status of a node and when it was received.
type nodeLast struct {
	status NodeStatus
	at     time.Time
}

// EnableNodes turns on the hub's side of docs/NODES.md. It ensures the
// account "nodes" (no JetStream), created once and kept, and subscribes to
// node.*.status on the collector connection of that account (a service
// credential of "nodes"), which reconnects and resubscribes on its own.
// The host calls it when its controller has a leaf listener
// (ControllerConfig.LeafPort > 0), before or after StartCollectors; until
// then every nodes route answers 503. A second call only subscribes again
// when the collectors have a connection the subscription is not on.
func (adminServer *AdminServer) EnableNodes() error {
	adminServer.nodesEnableMu.Lock()
	defer adminServer.nodesEnableMu.Unlock()
	if h := adminServer.nodesHub.Load(); h != nil {
		adminServer.followNodeStatus(h)
		return nil
	}
	account, created, err := adminServer.ensureNodesAccount()
	if err != nil {
		return err
	}
	h := &nodeHub{accountID: account.ID, last: map[string]nodeLast{}, drops: map[string]int64{}}
	adminServer.nodesHub.Store(h)
	if created {
		// Trusted, collected (which subscribes, through the hook in
		// Collectors.AddAccount) and announced like any new account.
		adminServer.accountCreated(account)
	} else {
		adminServer.auth.AddTrustedAccount(account.ID)
		adminServer.followNodeStatus(h)
	}
	adminServer.Logger.InfoE().Str("accountID", account.ID).Bool("created", created).Msg("nodes enabled")
	return nil
}

// NodesAccountID is the nodes account, "" until EnableNodes.
func (adminServer *AdminServer) NodesAccountID() string {
	if h := adminServer.nodesHub.Load(); h != nil {
		return h.accountID
	}
	return ""
}

// ensureNodesAccount returns the nodes account, creating it without
// JetStream, or signing an existing one again without it.
func (adminServer *AdminServer) ensureNodesAccount() (user.Account, bool, error) {
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	if err := adminServer.st.keepPairedNodesAccount(); err != nil {
		return user.Account{}, false, err
	}
	account, err := adminServer.findNamedAccount(NodesAccountName)
	if err != nil {
		return account, false, err
	}
	created := false
	if account.ID == "" {
		account, err = adminServer.st.NewAccount(user.AccountConfig{
			Name:        NodesAccountName,
			Description: "the hub's nodes (docs/NODES.md)",
			OperatorID:  adminServer.OperatorID(),
			NoJetStream: true,
		})
		if err != nil {
			return account, false, err
		}
		created = true
		if err := adminServer.st.keepNamedAccount(NodesAccountName, account.ID); err != nil {
			return account, false, err
		}
	} else if _, err := adminServer.withoutJetStream(&account); err != nil {
		return account, false, err
	}
	if err := adminServer.st.PutOne(nodesHubKey, nodesHubRecord{AccountID: account.ID}); err != nil {
		return account, false, err
	}
	return account, created, nil
}

// withoutJetStream signs the account again without JetStream when its JWT has
// limits of it, and reports whether it did.
func (adminServer *AdminServer) withoutJetStream(account *user.Account) (bool, error) {
	if account.Token == "" {
		return false, nil
	}
	claims, err := jwt.DecodeAccountClaims(account.Token)
	if err != nil || !claims.Limits.IsJSEnabled() {
		return false, err
	}
	claims.Limits.JetStreamLimits = jwt.JetStreamLimits{}
	if err := adminServer.signAccount(account, claims); err != nil {
		return false, err
	}
	adminServer.pushAccountNow(account.ID)
	return true, nil
}

// keepPairedNodesAccount settles, for a hub of an earlier version, which of
// several accounts of the nodes' name is the hub's: the one it used last, when
// nodes are paired in it. They reach no other account.
func (s *Store) keepPairedNodesAccount() error {
	var rec namedAccountRecord
	if err := s.GetOne(namedAccountPrefix+NodesAccountName, &rec); !notOnRecord(err) {
		return err
	}
	id := s.nodesAccountID()
	if exists, err := s.AccountExists(id); err != nil || !exists {
		return err
	}
	var nodes []nodeRecord
	if err := s.ListScoped(id, nodeRecordPrefix, &nodes); err != nil || len(nodes) == 0 {
		return err
	}
	return s.keepNamedAccount(NodesAccountName, id)
}

// nodesAccountID is the account EnableNodes stored, "" when none.
func (s *Store) nodesAccountID() string {
	var rec nodesHubRecord
	if err := s.GetOne(nodesHubKey, &rec); err != nil {
		return ""
	}
	return rec.AccountID
}

// signAccount signs the account's claims with the operator key and saves
// the account, so the resolver serves the new JWT.
func (adminServer *AdminServer) signAccount(account *user.Account, claims *jwt.AccountClaims) error {
	kp, err := adminServer.st.GetOperatorKeyPair(adminServer.OperatorID())
	if err != nil {
		return err
	}
	token, err := claims.Encode(kp)
	if err != nil {
		return err
	}
	account.Token = token
	account.Claims = claims
	return adminServer.st.PutAccount(*account)
}

// pushAccountNow sends the account's JWT to the controller over the system
// account's collector connection, or the admin's own (StartClaimsPush)
// when no collectors run, and reports whether it took it. Without a
// connection, or when the update fails, the account is queued: the
// collectors, or the admin's own push, send it again when the system
// connection is back and every minute until the controller takes it
// (retryClaimsOn); the resolver serves the new JWT meanwhile.
func (adminServer *AdminServer) pushAccountNow(accountID string) bool {
	var nc *nats.Conn
	if col := adminServer.collectors; col != nil {
		if sys, err := adminServer.GetSysAccountID(); err == nil && sys != "" {
			nc = col.Conn(sys)
		}
	}
	if nc == nil {
		nc = adminServer.claimsConn()
	}
	if nc != nil {
		err := pushAccountClaims(nc, adminServer.st, accountID)
		if err == nil {
			return true
		}
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("account claims push failed; queued")
	} else {
		adminServer.Logger.WarnE().Str("accountID", accountID).Msg("no system account connection; account claims push queued")
	}
	adminServer.claimUpdatesMu.Lock()
	defer adminServer.claimUpdatesMu.Unlock()
	for _, id := range adminServer.claimUpdates {
		if id == accountID {
			return false
		}
	}
	adminServer.claimUpdates = append(adminServer.claimUpdates, accountID)
	return false
}

// revokeNodeKey adds the node's public key to the nodes account's
// revocations, signs the account again and pushes it, which drops the
// link. Revocations older than a node JWT's lifetime go: the JWTs they
// stop have expired. The caller holds h.writeMu.
func (adminServer *AdminServer) revokeNodeKey(h *nodeHub, publicKey string) (bool, error) {
	account, err := adminServer.st.GetAccountByID(h.accountID)
	if err != nil {
		return false, err
	}
	claims, err := jwt.DecodeAccountClaims(account.Token)
	if err != nil {
		return false, err
	}
	claims.Revoke(publicKey)
	adminServer.pruneRevocations(h.accountID, claims, time.Now().Add(-NodeJWTLifetime-24*time.Hour))
	if err := adminServer.signAccount(&account, claims); err != nil {
		return false, err
	}
	return adminServer.pushAccountNow(h.accountID), nil
}

// followNodeStatus subscribes on the collectors' connection in the nodes
// account, or opens one, which subscribes through AddAccount.
func (adminServer *AdminServer) followNodeStatus(h *nodeHub) {
	col := adminServer.collectors
	if col == nil {
		return
	}
	if nc := col.Conn(h.accountID); nc != nil {
		adminServer.subscribeNodeStatus(h.accountID, nc)
		return
	}
	go col.AddAccount(h.accountID, NodesAccountName)
}

// subscribeNodeStatus subscribes to node.*.status on nc when accountID is
// the nodes account. Collectors.AddAccount calls it for every connection
// it opens. nats.go subscribes again after a reconnect.
func (adminServer *AdminServer) subscribeNodeStatus(accountID string, nc *nats.Conn) {
	h := adminServer.nodesHub.Load()
	if h == nil || nc == nil || accountID != h.accountID {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sub != nil && h.sub.IsValid() && h.subConn == nc {
		return
	}
	if h.sub != nil {
		_ = h.sub.Unsubscribe()
	}
	sub, err := nc.Subscribe(nodeStatusSubject, func(m *nats.Msg) {
		adminServer.handleNodeStatus(h, m.Subject, m.Data)
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("nodes: status subscribe failed")
		return
	}
	h.sub, h.subConn = sub, nc
	adminServer.Logger.InfoE().Str("accountID", accountID).Msg("nodes: subscribed to node status")
}

// handleNodeStatus keeps a node's status. A message over
// NodeMaxStatusBytes, one that does not parse, one whose node differs
// from the subject's name, one with too many or badly named totals, or one
// of a node not paired is dropped and counted; its body is never logged.
func (adminServer *AdminServer) handleNodeStatus(h *nodeHub, subject string, data []byte) {
	name := ""
	if parts := strings.Split(subject, "."); len(parts) == 3 && validNodeName(parts[1]) {
		name = parts[1]
	}
	drop := func(reason string) {
		h.mu.Lock()
		h.drops[reason]++
		h.mu.Unlock()
		adminServer.Logger.DebugE().Str("node", name).Str("reason", reason).Msg("nodes: status dropped")
	}
	if len(data) > NodeMaxStatusBytes {
		drop(NodeDropSize)
		return
	}
	if name == "" {
		drop(NodeDropName)
		return
	}
	var st NodeStatus
	if err := json.Unmarshal(data, &st); err != nil {
		drop(NodeDropParse)
		return
	}
	if st.Node != name {
		drop(NodeDropName)
		return
	}
	if len(st.Totals) > NodeMaxTotals {
		drop(NodeDropTotals)
		return
	}
	for k := range st.Totals {
		if !nodeTotalKey.MatchString(k) {
			drop(NodeDropTotals)
			return
		}
	}
	st.ConsoleURL = nodeConsoleURL(st.ConsoleURL)
	var rec nodeRecord
	if err := adminServer.st.GetScoped(h.accountID, nodeRecordPrefix, name, &rec); err != nil {
		drop(NodeDropUnknown)
		return
	}
	now := time.Now().UTC()
	h.mu.Lock()
	h.last[name] = nodeLast{status: st, at: now}
	h.mu.Unlock()
	_ = adminServer.st.PutScoped(h.accountID, nodeSeenPrefix, name, agentSeen{At: now})
}

// nodeConsoleURL is u when it can be shown as a link to a node's console:
// an https address of a host, with no user, query or fragment, of at most
// NodeMaxConsoleURL bytes. Anything else is "", and the status stands
// without it: a node's word is not a reason to open any address.
func nodeConsoleURL(u string) string {
	if u == "" || len(u) > NodeMaxConsoleURL {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.Hostname() == "" || p.User != nil || p.RawQuery != "" || p.ForceQuery || p.Fragment != "" {
		return ""
	}
	return p.String()
}

// NodeStatusDrops counts the status messages dropped since EnableNodes, by
// reason (NodeDropSize, NodeDropParse, NodeDropName, NodeDropTotals,
// NodeDropUnknown).
func (adminServer *AdminServer) NodeStatusDrops() map[string]int64 {
	out := map[string]int64{}
	h := adminServer.nodesHub.Load()
	if h == nil {
		return out
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, v := range h.drops {
		out[k] = v
	}
	return out
}

// validNodeName reports whether s is a DNS label of at most 40 and not
// one of the route names beside /api/v1/nodes/{name}.
func validNodeName(s string) bool {
	return len(s) <= MaxNodeNameLength && ValidName(s) && s != "pair" && s != "pairing-tokens"
}

// statusInterval is a status's interval: its own when it parses, 60 s
// otherwise, at most an hour.
func statusInterval(st NodeStatus) time.Duration {
	d, err := time.ParseDuration(st.Interval)
	if err != nil || d <= 0 {
		return nodeDefaultEvery
	}
	return min(d, nodeMaxEvery)
}

// nodeView is the record with its last status.
func (adminServer *AdminServer) nodeView(h *nodeHub, rec nodeRecord, now time.Time) Node {
	n := Node{
		Name:      rec.Name,
		PublicKey: rec.PublicKey,
		Hostname:  rec.Hostname,
		PairedAt:  rec.PairedAt,
		PairedBy:  rec.PairedBy,
		ExpiresAt: rec.ExpiresAt,
	}
	var seen agentSeen
	if err := adminServer.st.GetScoped(h.accountID, nodeSeenPrefix, rec.Name, &seen); err == nil {
		n.LastSeen = seen.At
	}
	h.mu.Lock()
	last, ok := h.last[rec.Name]
	h.mu.Unlock()
	if ok {
		st := last.status
		n.Status = &st
		n.LastSeen = last.at
		n.Connected = now.Sub(last.at) < 3*statusInterval(st)
	}
	return n
}

// Nodes lists the paired nodes with their last status, by name; nil
// before EnableNodes.
func (adminServer *AdminServer) Nodes() ([]Node, error) {
	h := adminServer.nodesHub.Load()
	if h == nil {
		return nil, nil
	}
	var recs []nodeRecord
	if err := adminServer.st.ListScoped(h.accountID, nodeRecordPrefix, &recs); err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]Node, 0, len(recs))
	for _, rec := range recs {
		out = append(out, adminServer.nodeView(h, rec, now))
	}
	return out, nil
}

// nodesCaller lets a super administrator (superAdministrator)
// through to an enabled hub, and answers every other request itself.
func (adminServer *AdminServer) nodesCaller(w http.ResponseWriter, r *http.Request) (idCaller, *nodeHub, bool) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser || !c.Super {
		writeErrorJSON(w, http.StatusForbidden, "a super administrator is required")
		return c, nil, false
	}
	h := adminServer.nodesHub.Load()
	if h == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, errNodesNotEnabled)
		return c, nil, false
	}
	return c, h, true
}

func (adminServer *AdminServer) nodePairingRecords(h *nodeHub) ([]nodePairingRecord, error) {
	var recs []nodePairingRecord
	if err := adminServer.st.ListScoped(h.accountID, nodePairingPrefix, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// CreateNodePairingToken serves POST /api/v1/nodes/pairing-tokens.
func (adminServer *AdminServer) CreateNodePairingToken(w http.ResponseWriter, r *http.Request) {
	c, h, ok := adminServer.nodesCaller(w, r)
	if !ok {
		return
	}
	var in struct {
		Node       string `json:"node"`
		TTLMinutes int    `json:"ttl_minutes"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	if !validNodeName(in.Node) {
		writeErrorJSON(w, http.StatusBadRequest, "node must be a DNS label of at most 40")
		return
	}
	ttl := in.TTLMinutes
	if ttl == 0 {
		ttl = defaultPairingTTL
	}
	if ttl < 1 || ttl > maxPairingTTL {
		writeErrorJSON(w, http.StatusBadRequest, "ttl_minutes is between 1 and 1440")
		return
	}
	secret, err := randomToken()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be made")
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	rec := nodePairingRecord{
		ID:        randomHex(8),
		Node:      in.Node,
		Hash:      pairingHash(secret),
		ExpiresAt: now.Add(time.Duration(ttl) * time.Minute),
		CreatedBy: c.ID,
		CreatedAt: now,
	}
	// As agents' tokens: the record outlives its token by a day so a late
	// attempt still finds it expired; both answer the same.
	if err := adminServer.st.PutScopedWithTTL(h.accountID, nodePairingPrefix, rec.ID, rec, time.Duration(ttl)*time.Minute+24*time.Hour); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("node pairing token: store failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be stored")
		return
	}
	adminServer.Logger.InfoE().Str("node", in.Node).Str("tokenID", rec.ID).Str("by", c.ID).Int("ttlMinutes", ttl).Msg("node pairing token created")
	view := rec.view()
	view.Token = newNodeToken(adminServer.pairingAdminURL(), h.accountID, secret)
	writeJSONBody(w, http.StatusCreated, view)
}

// GetNodePairingTokens serves GET /api/v1/nodes/pairing-tokens: the
// tokens neither used nor expired, without their secret.
func (adminServer *AdminServer) GetNodePairingTokens(w http.ResponseWriter, r *http.Request) {
	_, h, ok := adminServer.nodesCaller(w, r)
	if !ok {
		return
	}
	recs, err := adminServer.nodePairingRecords(h)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the tokens could not be read")
		return
	}
	now := time.Now()
	out := []NodePairingToken{}
	for _, p := range recs {
		if now.Before(p.ExpiresAt) {
			out = append(out, p.view())
		}
	}
	writeList(w, r, out, func(a, b NodePairingToken) bool { return a.CreatedAt.After(b.CreatedAt) })
}

// DeleteNodePairingToken serves DELETE /api/v1/nodes/pairing-tokens/{id}.
func (adminServer *AdminServer) DeleteNodePairingToken(w http.ResponseWriter, r *http.Request) {
	c, h, ok := adminServer.nodesCaller(w, r)
	if !ok {
		return
	}
	id := mux.Vars(r)["id"]
	var rec nodePairingRecord
	deleted := false
	if err := adminServer.st.GetScoped(h.accountID, nodePairingPrefix, id, &rec); err == nil {
		if err := adminServer.st.DeleteScoped(h.accountID, nodePairingPrefix, id); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, "the token could not be deleted")
			return
		}
		deleted = true
		adminServer.Logger.InfoE().Str("tokenID", id).Str("by", c.ID).Msg("node pairing token deleted")
	}
	writeJSONBody(w, http.StatusOK, map[string]any{"id": id, "deleted": deleted})
}

// GetNodes serves GET /api/v1/nodes.
func (adminServer *AdminServer) GetNodes(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := adminServer.nodesCaller(w, r); !ok {
		return
	}
	nodes, err := adminServer.Nodes()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the nodes could not be read")
		return
	}
	writeList(w, r, nodes, func(a, b Node) bool { return a.Name < b.Name })
}

// GetNode serves GET /api/v1/nodes/{name}.
func (adminServer *AdminServer) GetNode(w http.ResponseWriter, r *http.Request) {
	_, h, ok := adminServer.nodesCaller(w, r)
	if !ok {
		return
	}
	var rec nodeRecord
	name := mux.Vars(r)["name"]
	if !validNodeName(name) || adminServer.st.GetScoped(h.accountID, nodeRecordPrefix, name, &rec) != nil {
		writeErrorJSON(w, http.StatusNotFound, errNodeNotFound)
		return
	}
	writeJSONBody(w, http.StatusOK, adminServer.nodeView(h, rec, time.Now()))
}

// DeleteNode serves DELETE /api/v1/nodes/{name}: the node's key is
// revoked in the nodes account, the account pushed to the controller, and
// the record and the name's pairing tokens deleted. pushed is false when
// no controller took the new account JWT yet (it is queued).
func (adminServer *AdminServer) DeleteNode(w http.ResponseWriter, r *http.Request) {
	c, h, ok := adminServer.nodesCaller(w, r)
	if !ok {
		return
	}
	name := mux.Vars(r)["name"]
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	var rec nodeRecord
	if !validNodeName(name) || adminServer.st.GetScoped(h.accountID, nodeRecordPrefix, name, &rec) != nil {
		writeErrorJSON(w, http.StatusNotFound, errNodeNotFound)
		return
	}
	pushed, err := adminServer.revokeNodeKey(h, rec.PublicKey)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("node", name).Msg("node removal: revocation failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the node could not be revoked")
		return
	}
	if err := adminServer.forgetNode(h, name); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("node", name).Msg("node removal: delete failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the node could not be deleted")
		return
	}
	adminServer.Logger.InfoE().Str("node", name).Str("publicKey", rec.PublicKey).Str("by", c.ID).Bool("pushed", pushed).Msg("node removed")
	writeJSONBody(w, http.StatusOK, map[string]any{"name": name, "deleted": true, "pushed": pushed})
}

// forgetNode deletes the node's record, last seen, pairing tokens and
// last status.
func (adminServer *AdminServer) forgetNode(h *nodeHub, name string) error {
	if err := adminServer.st.DeleteScoped(h.accountID, nodeRecordPrefix, name); err != nil {
		return err
	}
	_ = adminServer.st.DeleteScoped(h.accountID, nodeSeenPrefix, name)
	recs, err := adminServer.nodePairingRecords(h)
	if err != nil {
		return err
	}
	for _, p := range recs {
		if p.Node == name {
			if err := adminServer.st.DeleteScoped(h.accountID, nodePairingPrefix, p.ID); err != nil {
				return err
			}
		}
	}
	h.mu.Lock()
	delete(h.last, name)
	h.mu.Unlock()
	return nil
}

// spendNodePairingToken finds the unexpired token whose secret hashes to
// the secret's and deletes it, so only the first caller gets it.
func (adminServer *AdminServer) spendNodePairingToken(h *nodeHub, secret string) (nodePairingRecord, bool) {
	adminServer.pairingMu.Lock()
	defer adminServer.pairingMu.Unlock()
	recs, err := adminServer.nodePairingRecords(h)
	if err != nil {
		return nodePairingRecord{}, false
	}
	hash := []byte(pairingHash(secret))
	now := time.Now()
	for _, p := range recs {
		if subtle.ConstantTimeCompare([]byte(p.Hash), hash) != 1 {
			continue
		}
		if !now.Before(p.ExpiresAt) {
			return nodePairingRecord{}, false
		}
		if err := adminServer.st.DeleteScoped(h.accountID, nodePairingPrefix, p.ID); err != nil {
			return nodePairingRecord{}, false
		}
		return p, true
	}
	return nodePairingRecord{}, false
}

// nodeLeafURLs are the URLs a node dials: node_leaf, then
// node_leaf_websocket.
func (adminServer *AdminServer) nodeLeafURLs() []string {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return nil
	}
	var urls []string
	for _, kind := range []string{EndpointNodeLeaf, EndpointNodeLeafWebsocket} {
		if u := endpoints[kind].URL; u != "" {
			urls = append(urls, u)
		}
	}
	return urls
}

// PairNode serves POST /api/v1/nodes/pair (no bearer). A wrong, spent or
// expired token is the same 401. One log line: node, hostname, outcome;
// never the token.
func (adminServer *AdminServer) PairNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Hostname string `json:"hostname"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	refuse := func(name, reason string) {
		adminServer.Logger.RefusedE(r).Str("node", name).Str("hostname", in.Hostname).Str("outcome", "refused").Str("reason", reason).Msg("node pairing")
		writeErrorJSON(w, http.StatusUnauthorized, errPairingTokenInvalid)
	}
	if !validHostField(in.Hostname) {
		writeErrorJSON(w, http.StatusBadRequest, "hostname is printable, without spaces")
		return
	}
	h := adminServer.nodesHub.Load()
	if h == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, errPairingNotReady)
		return
	}
	_, account, secret, err := ParseNodeToken(in.Token)
	if err != nil {
		refuse("", "malformed")
		return
	}
	if header := AccountIDFromContext(r.Context()); account != h.accountID || (header != "" && header != account) {
		refuse("", "account")
		return
	}
	leafURLs := adminServer.nodeLeafURLs()
	if adminServer.intermediateCA == nil || len(leafURLs) == 0 {
		adminServer.Logger.Error("node pairing: no intermediate CA or no node_leaf endpoint configured")
		writeErrorJSON(w, http.StatusServiceUnavailable, errPairingNotReady)
		return
	}
	rec, ok := adminServer.spendNodePairingToken(h, secret)
	if !ok {
		refuse("", "token")
		return
	}
	cfg, replaced, err := adminServer.pairNode(h, rec, in.Hostname, leafURLs)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("node", rec.Node).Msg("node pairing: configuration failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the configuration could not be issued")
		return
	}
	adminServer.Logger.InfoE().Str("node", rec.Node).Str("hostname", in.Hostname).Bool("replaced", replaced).Str("outcome", "paired").Msg("node pairing")
	writeJSONBody(w, http.StatusOK, cfg)
}

// pairNode issues the node its key, JWT and client pair and records it. A
// name already paired is revoked first.
func (adminServer *AdminServer) pairNode(h *nodeHub, rec nodePairingRecord, hostname string, leafURLs []string) (*NodeConfig, bool, error) {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	replaced := false
	var old nodeRecord
	if err := adminServer.st.GetScoped(h.accountID, nodeRecordPrefix, rec.Node, &old); err == nil && old.PublicKey != "" {
		if _, err := adminServer.revokeNodeKey(h, old.PublicKey); err != nil {
			return nil, false, err
		}
		_ = adminServer.st.DeleteScoped(h.accountID, nodeSeenPrefix, rec.Node)
		h.mu.Lock()
		delete(h.last, rec.Node)
		h.mu.Unlock()
		replaced = true
	}
	ukp, err := nkeys.CreateUser()
	if err != nil {
		return nil, replaced, err
	}
	publicKey, err := ukp.PublicKey()
	if err != nil {
		return nil, replaced, err
	}
	seed, err := ukp.Seed()
	if err != nil {
		return nil, replaced, err
	}
	akp, err := adminServer.st.GetAccountKeyPair(h.accountID)
	if err != nil {
		return nil, replaced, err
	}
	expires := time.Now().Add(NodeJWTLifetime).Truncate(time.Second).UTC()
	claims := nodeUserClaims(rec.Node, publicKey, expires)
	token, err := claims.Encode(akp)
	if err != nil {
		return nil, replaced, err
	}
	certName := hostname
	if certName == "" {
		certName = rec.Node
	}
	var tlsPair user.AgentConfiguration
	if err := adminServer.addAgentTLS(&tlsPair, certName); err != nil {
		return nil, replaced, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := adminServer.st.PutScoped(h.accountID, nodeRecordPrefix, rec.Node, nodeRecord{
		Name:      rec.Node,
		PublicKey: publicKey,
		Hostname:  hostname,
		PairedAt:  now,
		PairedBy:  rec.CreatedBy,
		ExpiresAt: expires,
	}); err != nil {
		return nil, replaced, err
	}
	return &NodeConfig{
		Name:         rec.Node,
		AccountID:    h.accountID,
		JWT:          token,
		Seed:         string(seed),
		Certificate:  tlsPair.Certificate,
		PrivateKey:   tlsPair.PrivateKey,
		CA:           tlsPair.CA,
		LeafURLs:     leafURLs,
		JWTExpiresAt: expires,
	}, replaced, nil
}

// nodeUserClaims are a node user's claims: publish its status, its events
// and the answers of its calls (node.{name}.status, node.{name}.event.>,
// node.{name}.reply.>), receive its calls (node.{name}.call.>) and the
// leaf protocol's loop detection, and only over a leaf link (plain or
// WebSocket). Every subject names the node: no node hears another's
// calls or speaks as another (docs/NODES.md, section 7).
func nodeUserClaims(name, publicKey string, expires time.Time) *jwt.UserClaims {
	claims := jwt.NewUserClaims(publicKey)
	claims.Name = "node " + name
	claims.Expires = expires.Unix()
	claims.Pub.Allow.Add(nodeSubject(name), "node."+name+".event.>", "node."+name+".reply.>")
	claims.Sub.Allow.Add(nodeLeafSubscribe...)
	claims.Sub.Allow.Add("node." + name + ".call.>")
	claims.AllowedConnectionTypes.Add(jwt.ConnectionTypeLeafnode, jwt.ConnectionTypeLeafnodeWS)
	return claims
}
