# Nodes: a second installation joined by a status-only leaf link

Contract for platform v0.35.0 (K6 of Brian's knowledge plan). A node is a
whole installation of its own (its own operator, admin, controller and
products) on another host. It joins a hub, another installation, with one
NATS leaf link that carries the node's status to the hub and nothing else.
The hub lists its nodes and their last status; it is not the node's trust
anchor and cannot sign anything the node accepts.

Three pieces: the controller's leaf listener and remotes, the admin's
nodes (account, pairing, list, removal, status), and the `node` package a
node's product uses (pairing client, credentials, the remote, the status
publisher). The admin API's account answers lose the account seed at the
same release (section 6).

## 1. The controller

`ControllerConfig` has, as built (`controller/controller.go`,
`controller/leaf.go`):

```go
// LeafPort, when > 0, opens a leaf listener with the server's TLS. The
// WebSocket port then also accepts leaf links (wss://, no client
// certificate).
LeafPort int `json:"leaf_port"`
// LeafHandshakeFirst makes the leaf listener expect TLS first, with INFO
// after HandshakeFirstFallback for links that wait for it. Nil follows
// HandshakeFirst.
LeafHandshakeFirst *bool `json:"leaf_handshake_first,omitempty"`
// LeafRemotes are the links this server opens to hubs.
LeafRemotes []LeafRemote `json:"-"`

type LeafRemote struct {
    URLs                     []string // tls:// or wss://, all of one scheme
    LocalAccount             string   // the one bound account; never the system account
    JWT, Seed                string   // sign the connection from memory
    CertPEM, KeyPEM, CAPEM   []byte   // client pair and the hub's CA; no CA is the system roots
    ServerName               string   // empty is the URL's host
    HandshakeFirst           bool     // TLS first on tls:// (nothing on wss://)
    DenyImports, DenyExports []string // nats-server's; see below
}

// ValidateLeafRemotes checks the remotes as NewController does, so a host
// can refuse a configuration before it closes a running controller.
func ValidateLeafRemotes(cfg ControllerConfig) error
```

The listener (`LeafNode.Port`) serves the client port's TLS config: the
pair from `CertFile`/`KeyFile`, the external pair chosen by SNI, and a
client certificate verified against `CAFile` unless
`NoClientCertificates`. With TLS first on, a link that waits for INFO
still gets it after `HandshakeFirstFallback` (300 ms when zero), as on the
client port. Leaf users authenticate with their JWT through the account
resolver like any client. nats-server serves a WebSocket upgrade on the
path `/leafnode` as a leaf link whenever the leaf port is open, so the
`WebsocketPort` takes `wss://host:port` remotes with no further setting;
it asks for no client certificate there, as for WebSocket clients.

Each remote becomes one nats-server `RemoteLeafOpts`. `NewController`
refuses (fatally, as for its other configuration errors) a remote whose
`LocalAccount` is not an account key or is the system account, whose URLs
are empty, not `tls://` or `wss://`, or mix the two (nats-server does not
take a mix), whose `Seed` is not a user seed or whose `JWT` is not that
user's, and whose PEM does not parse. Errors name the remote's index and
the field, never a value. The connection is signed through
`SignatureCB` with the key held in memory; no credentials file is ever
written. The remote ignores the URLs the hub advertises
(`IgnoreDiscoveredServers`): a hub behind a route advertises addresses a
node cannot reach. It reconnects on its own at nats-server's default
interval (one second), so a node starts with its hub out of reach and
links when the hub comes up.

`DenyImports [">"]` is not usable on a node. nats-server v2.15.1 applies
a connection's subscribe denies (a remote's `DenyImports`, and the hub
user's subscribe denies the hub sends in its INFO) at delivery time to
what the node sends, as soon as the hub announces a wildcard interest that
overlaps them (`client.go`, `loadMsgDenyFilterIfNeeded`, `checkDenySub`).
A hub always announces one (`$JS.API.>` with JetStream, `node.*.status`
for the admin), so a deny of `>` stops the status too.
`TestLeafDenySilencesTheLink` pins it. A node imports nothing because the
hub's leaf user may subscribe to nothing (section 3), which the hub
enforces and the node applies from the hub's INFO, and because the bound
account holds the publisher alone: nothing on the node subscribes to what
the hub could send.

Tests (`controller/leaf_test.go`): two embedded servers in operator mode
under two operators, JetStream on both, each with an account resolver of
its own. A remote binding `node-link` as a status-only leaf user carries a
publish on `node.test.status` to the hub's `nodes` account (to `>` and to
`node.*.status` subscribers), and nothing on any other subject; nothing of
the node's `work` account crosses, even with a leaf user that may do
everything; nothing published on the hub reaches a `node-link`
subscriber. A TLS-first listener sends nothing before the fallback, takes
a TLS-first remote and, after the fallback, one that waits; a TLS-first
remote does not link to a listener that speaks first. The listener
refuses a remote without a client pair unless `NoClientCertificates`.
`wss://` links through the WebSocket port. A node started with its hub
down links when the hub comes up.

## 2. The hub's nodes account

When `LeafPort` > 0 the admin ensures an account named `nodes` (no
JetStream: `NoJetStream`), created once and kept. A node's user lives in
it. The admin subscribes, with a service credential of `nodes`, to
`node.*.status` (section 4).

## 3. Pairing a node

The hub's super administrators manage nodes (routes in the admin account,
`RequireSuperAdmin`):

| Route | Body / answer |
|-------|---------------|
| `POST /api/v1/nodes/pairing-tokens` | `{"node": NAME, "ttl_minutes": 60}` (NAME a DNS label of at most 40, TTL 1 to 1440, default 60) answers `NodePairingToken` with `token` once |
| `GET /api/v1/nodes/pairing-tokens` | the open tokens, never the secret |
| `DELETE /api/v1/nodes/pairing-tokens/{id}` | |
| `GET /api/v1/nodes` | `[]Node` |
| `GET /api/v1/nodes/{name}` | `Node` |
| `DELETE /api/v1/nodes/{name}` | revokes the node (below); 404 if unknown |
| `POST /api/v1/nodes/pair` | no bearer: `{"token": "bbn1....", "hostname": "..."}` answers `node.Config`; 401 `pairing token not valid` for any refusal |

A node pairing token is `bbn1.` and base64url (no padding) of
`{"u": adminURL, "a": accountID of nodes, "s": secret}`, one use, stored
as the SHA-256 of the secret, never logged, as agents' `bbp1.` tokens are.
Pairing a name that is already paired replaces it: the old key is revoked
in the same step.

```go
type NodePairingToken struct {
    ID, Node string; Token string `json:"token,omitempty"`
    ExpiresAt time.Time; CreatedBy string; CreatedAt time.Time
}
type Node struct {
    Name       string    `json:"name"`
    PublicKey  string    `json:"public_key"`
    Hostname   string    `json:"hostname,omitempty"`
    PairedAt   time.Time `json:"paired_at"`
    PairedBy   string    `json:"paired_by"`
    ExpiresAt  time.Time `json:"expires_at"`        // the JWT's
    LastSeen   time.Time `json:"last_seen,omitzero"` // the last status received
    Connected  bool      `json:"connected"`          // a status within 3 intervals
    Status     *Status   `json:"status,omitempty"`   // the last one, from memory
}
type Config struct { // node.Config (node/types.go)
    Name, AccountID, JWT, Seed string
    Certificate pki.Certificate; PrivateKey pki.PrivateKey; CA pki.Certificate
    LeafURLs     []string  `json:"leaf_urls"`
    JWTExpiresAt time.Time `json:"jwt_expires_at"`
}
```

The pairing answer is issued as an agent's is: the admin makes the node's
user key pair, signs its JWT with the `nodes` account (one year;
permissions: publish `node.{name}.status` only; subscribe allow
`$LDS.>` alone, which is to say nothing: nats-server never checks the
loop-detection subject `$LDS.>`, the one thing the leaf protocol
subscribes to, so the protocol needs no subscribe permission, but a JWT's
empty allow list means everything, and a subscribe deny of `>` silences
the link (section 1). `controller/leaf_test.go` establishes both),
and issues a client pair from the intermediate CA for the hostname (or the
name). `LeafURLs` are the service endpoints of kinds `node_leaf` and
`node_leaf_websocket`, in that order (the host sets them, for example
`tls://hub-leaf.example.com:443` and `wss://hub-ws.example.com:443`);
with neither set pairing answers 503 `pairing is not configured`, as it does without an intermediate CA.

Removal (`DELETE nodes/{name}`) adds the node's public key to the `nodes`
account's revocations, signs the account again and pushes the claims to
the controller (`PushAccountClaims`), which drops the link; then deletes
the record and its pairing tokens. A renewal does not exist: a node pairs
again within the year.

## 4. Status

```go
// node.Status (node/types.go): what a node publishes on node.{name}.status.
// The platform knows nothing of a product's totals.
type Status struct {
    Node      string            `json:"node"`
    Version   string            `json:"version"`
    At        time.Time         `json:"at"`
    StartedAt time.Time         `json:"started_at"`
    Interval  string            `json:"interval"`   // e.g. "60s"
    Services  []ServiceState    `json:"services"`   // name, ready
    Totals    map[string]int64  `json:"totals"`     // keys ^[a-z][a-z0-9_]{0,39}$, at most 32
}
type ServiceState struct { Name string `json:"name"`; Ready bool `json:"ready"` }
```

The admin keeps the last status per node in memory and the time it was
received in its store (`LastSeen`). A message over 16 KiB, one that does
not parse, or one whose `node` differs from the subject's name is dropped
and counted, never logged with its body. `Connected` is true when the last
status is younger than three of its `Interval` (default 60 s).

## 5. The `node` package (the node's side)

```go
// Pair spends a bbn1. token at the admin URL it names and returns the
// configuration. Errors never carry the token.
func Pair(ctx context.Context, token, hostname string, client *http.Client) (*Config, error)
// Save writes it to path, mode 0600, through a temporary file, a sync and
// a rename; Load reads it and refuses one without name, JWT, seed or
// leaf URLs. Errors name the file, never its content.
func Save(path string, c *Config) error
func Load(path string) (*Config, error)
// Remote is the controller's LeafRemote for c, binding localAccount.
func Remote(c *Config, localAccount string) controller.LeafRemote
// Publisher publishes Collect() on node.{name}.status over Conn (a
// connection of the bound account) at start and every Interval (a minute
// when unset), until ctx ends.
type Publisher struct {
    Conn     *nats.Conn
    Name     string
    Interval time.Duration
    Collect  func() Status
}
func (p *Publisher) Run(ctx context.Context)
```

`Remote` takes the scheme of the first of `c.LeafURLs` and the URLs of
that scheme alone, since one remote cannot mix them: pairing answers the
`node_leaf` URL first, so a node links over `tls://` with TLS first, and a
node that must go through WebSocket puts its `wss://` URL first. The
URL's host is the name the hub's certificate is checked against
(`ServerName` stays empty). It sets no `DenyImports` (section 1).

The publisher sets `node`, `at` and, when `Collect` leaves it empty,
`interval`. A status over `MaxStatusBytes` is dropped, and so is every
status while the connection is not connected: nats.go would buffer it
during a reconnect and send it late. Nothing is queued; the next tick
publishes a fresh one.

The bound account on the node is the product's choice (Brian's is
`node-link`, holding only the publisher). Nothing in the package binds a
second account. Tests: `node/node_test.go`.

## 6. Account seeds

`GET /api/v1/accounts/me` and `GET /api/v1/accounts` (and every other
route that answers a `user.Account`) answer no `seed`: `user.Account`
gets a view type for the routes, or the field is cleared before encoding;
the store keeps it. A test fails if any accounts route answers one.
(Brian's `issues/0002`.)
