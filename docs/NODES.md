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

`ControllerConfig` gains:

```go
// LeafPort, when > 0, opens a leaf listener on the hub. Its TLS is the
// server's: the pair from CertFile/KeyFile, the external pair by SNI when
// set, client certificates verified against CAFile unless
// NoClientCertificates. Leaf users authenticate with their JWT, resolved
// through the account resolver like any client.
LeafPort int
// LeafHandshakeFirst makes the leaf listener expect TLS first (a
// passthrough Route forwards by SNI). Nil follows HandshakeFirst.
LeafHandshakeFirst *bool
// LeafRemotes are the links this server opens to hubs.
LeafRemotes []LeafRemote `json:"-"`
```

`LeafRemote` is in `controller/controller.go` (the contract commit):

```go
type LeafRemote struct {
    // URLs: tls://host:port (TLS first when HandshakeFirst) or
    // wss://host:port (a leaf link over WebSocket).
    URLs []string
    // LocalAccount is the public key of the one local account bound to the
    // hub. Never the system account (refused).
    LocalAccount string
    // JWT and Seed sign the connection (the remote's signature callback;
    // nothing is written to disk by the controller).
    JWT, Seed string
    // TLS: the client pair and the hub's CA. ServerName defaults to the
    // URL's host.
    CertPEM, KeyPEM, CAPEM []byte
    HandshakeFirst bool
    // DenyImports and DenyExports as nats-server's. A node sets
    // DenyImports [">"]: nothing published on the hub reaches the node.
    DenyImports, DenyExports []string
}
```

On a WebSocket port (`WebsocketPort`) the server also accepts leaf
connections when `LeafPort` > 0, so a node behind a network that passes
only HTTPS can use `wss://`. The remote reconnects on its own (nats-server's
`ReconnectInterval`, kept at its default), so a link that drops comes back
when the hub does; a node never fails to start because its hub is out of
reach. `Varz`/`Leafz` of the monitoring port show the link as usual.

Tests: two embedded servers in operator mode under two operators; a
remote binding one account carries a publish on an allowed subject to the
hub, carries nothing of any other account of the node, and with
`DenyImports [">"]` delivers nothing from the hub to the node; TLS first
and WebSocket both connect; the node starts with the hub down and links
when it comes up.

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
permissions: publish `node.{name}.status` only; subscribe nothing but what
the leaf protocol itself needs, which the two-server test establishes),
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
// Save writes it to path, mode 0600, atomically; Load reads it.
func Save(path string, c *Config) error
func Load(path string) (*Config, error)
// Remote is the controller's LeafRemote for c, binding localAccount, with
// DenyImports [">"] and TLS first for tls:// URLs.
func Remote(c *Config, localAccount string) controller.LeafRemote
// Publisher publishes collect() on node.{name}.status over conn (a
// connection of the bound account) at start and every interval, until ctx
// ends. A publish that fails is dropped; nothing is queued.
type Publisher struct {
    Conn     *nats.Conn
    Name     string
    Interval time.Duration
    Collect  func() Status
}
func (p *Publisher) Run(ctx context.Context)
```

The bound account on the node is the product's choice (Brian's is
`node-link`, holding only the publisher). Nothing in the package binds a
second account.

## 6. Account seeds

`GET /api/v1/accounts/me` and `GET /api/v1/accounts` (and every other
route that answers a `user.Account`) answer no `seed`: `user.Account`
gets a view type for the routes, or the field is cleared before encoding;
the store keeps it. A test fails if any accounts route answers one.
(Brian's `issues/0002`.)
