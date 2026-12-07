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

The host turns the hub on with `AdminServer.EnableNodes()` when its
controller has a leaf listener (`LeafPort` > 0), before or after
`StartCollectors`; until then every nodes route answers 503 `nodes are not
enabled` (`pair`: `pairing is not configured`). `EnableNodes` ensures an
account named `nodes` (`NodesAccountName`) without JetStream
(`AccountConfig.NoJetStream`), created once and kept; an existing account
of that name with JetStream is signed again without it and pushed. The
store remembers which account it is (`nodes_hub`), so
`EnableAccountsJetStream` leaves it alone at every start. A node's user
lives in it. `NodesAccountID()` names it.

The admin does not import package `node`: `node` imports the controller,
whose tests import the admin. `admin.NodeStatus`, `NodeServiceState`,
`NodeConfig`, `NodeTokenPrefix`, `NodeMaxStatusBytes`, `NodeMaxTotals`
and `ParseNodeToken` mirror `node`'s, JSON for JSON; `TestNodeTypesMatch`
fails when the two drift.

The admin subscribes to `node.*.status` (section 4) on the collectors'
connection in that account, a service credential of `nodes`
(`log_collector`): `Collectors.AddAccount` subscribes whenever it opens
that connection, and `EnableNodes` on a running collector does it at once.
nats.go subscribes again after a reconnect. A second `EnableNodes`
changes nothing but a subscription on a connection the collectors no
longer hold.

## 3. Pairing a node

The hub's super administrators manage nodes: the routes are behind
`RequireSuperAdmin` and the handler also refuses an agent or a service of
the admin account (403 `a super administrator is required`).

| Route | Body / answer |
|-------|---------------|
| `POST /api/v1/nodes/pairing-tokens` | `{"node": NAME, "ttl_minutes": 60}` (NAME a DNS label of at most 40, neither `pair` nor `pairing-tokens`; TTL 1 to 1440, default 60) answers 201 `NodePairingToken` with `token` once |
| `GET /api/v1/nodes/pairing-tokens` | the open tokens, never the secret (array, or a page with `limit`/`offset`) |
| `DELETE /api/v1/nodes/pairing-tokens/{id}` | `{"id", "deleted"}` |
| `GET /api/v1/nodes` | `[]Node` by name (or a page) |
| `GET /api/v1/nodes/{name}` | `Node`; 404 `node not found` |
| `DELETE /api/v1/nodes/{name}` | revokes the node (below), `{"name", "deleted": true, "pushed"}`; 404 if unknown |
| `POST /api/v1/nodes/pair` | no bearer: `{"token": "bbn1....", "hostname": "..."}` answers `node.Config`; 401 `pairing token not valid` for any refusal (malformed, wrong, spent, expired, another account's, or `X-Blackbox-AccountID` other than the token's) |

A node pairing token is `bbn1.` and base64url (no padding) of
`{"u": adminURL, "a": accountID of nodes, "s": secret}` (`node.NewToken`,
`node.ParseToken`). `u` is the `agent_https` endpoint, else
`admin_service`, as for agents. The secret is 32 random bytes; the store
keeps its SHA-256 in the nodes account (`nodepairing`), with a TTL of the
token's plus a day. One use; never logged, as agents' `bbp1.` tokens are.
Pairing a name that is already paired replaces it: the old key is revoked
in the same step.

```go
type NodePairingToken struct { // admin
    ID        string    `json:"id"`
    Node      string    `json:"node"`
    Token     string    `json:"token,omitempty"`
    ExpiresAt time.Time `json:"expires_at"`
    CreatedBy string    `json:"created_by"`
    CreatedAt time.Time `json:"created_at"`
}
type Node struct { // admin
    Name       string    `json:"name"`
    PublicKey  string    `json:"public_key"`
    Hostname   string    `json:"hostname,omitempty"`
    PairedAt   time.Time `json:"paired_at"`
    PairedBy   string    `json:"paired_by"`          // who minted the token
    ExpiresAt  time.Time `json:"expires_at"`         // the JWT's
    LastSeen   time.Time `json:"last_seen,omitzero"` // the last status received
    Connected  bool      `json:"connected"`          // a status within 3 intervals
    Status     *NodeStatus `json:"status,omitempty"` // the last one, from memory
}
type Config struct { // node.Config (node/types.go)
    Name, AccountID, JWT, Seed string
    Certificate pki.Certificate; PrivateKey pki.PrivateKey; CA pki.Certificate
    LeafURLs     []string  `json:"leaf_urls"`
    JWTExpiresAt time.Time `json:"jwt_expires_at"`
}
```

The pairing answer is issued as an agent's is. The admin makes the node's
user key pair (the seed is answered once and not stored) and signs its JWT
with the `nodes` account, for one year (`NodeJWTLifetime`), with:

- publish allow `node.{name}.status`, nothing else;
- subscribe allow `$LDS.>`, nothing else. On the hub a leaf user's
  subscribe permissions are what the hub may send to the node. An empty
  allow list would mean everything, and any subscribe deny (even
  `Deny [">"]`) silences the link, so "nothing" is written as the leaf
  protocol's loop-detection subject alone;
- allowed connection types `LEAFNODE` and `LEAFNODE_WS`: the credential
  opens a leaf link and nothing else.

It issues a client pair from the intermediate CA for the hostname (or the
name when none is sent), with the intermediate's chain and the server CA
as `CA`, and records the node (`node` in the nodes account). `LeafURLs`
are the service endpoints of kinds `node_leaf` and `node_leaf_websocket`
(`EndpointNodeLeaf`, `EndpointNodeLeafWebsocket`), in that order (the host
sets them, for example `tls://hub-leaf.example.com:443` and
`wss://hub-ws.example.com:443`); with neither set, or without an
intermediate CA, pairing answers 503 `pairing is not configured` before
the token is spent.

Removal (`DELETE nodes/{name}`) adds the node's public key to the `nodes`
account's revocations (dropping revocations older than a JWT's lifetime
and a day), signs the account again with the operator key and pushes the
claims to the controller (`$SYS.REQ.ACCOUNT.{id}.CLAIMS.UPDATE` on the
collectors' SYS connection), which drops the link and refuses it after;
then deletes the record, its last seen, its pairing tokens and its status.
Without a SYS connection, or when the push fails, the new account JWT is
stored and queued for the next `PushAccountClaims`, and the answer says
`"pushed": false`. A renewal does not exist: a node pairs again within the
year.

The test `TestNodeLeafLink` runs a hub in operator mode with the admin as
its resolver and a node server whose remote signs in with the pairing
answer (no `DenyImports`, so the JWT alone is tested): the status arrives,
the node's other subjects and another node's subject do not, nothing the
hub publishes reaches the node, and removal drops the link for good.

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
received in its store (`nodeseen`, `LastSeen`). A message is dropped and
counted by reason (`NodeStatusDrops()`: `size`, `parse`, `name`,
`totals`, `unknown`), never logged with its body, when it is over
`node.MaxStatusBytes` (16 KiB), does not parse, comes on a subject whose
name is not a node name or differs from its `node`, has more than
`node.MaxTotals` totals or a key that does not match, or names a node
that is not paired. `Connected` is true when the last status was received
less than three of its `Interval` ago (60 s when it does not parse, at
most an hour). After a restart a node has its `LastSeen` and no status
until it publishes again.

## 5. The `node` package (the node's side)

```go
// Pair spends a bbn1. token at the admin URL it names (https only):
// POST {u}/api/v1/nodes/pair with {"token","hostname"} and
// X-Blackbox-AccountID set to the token's account. A nil client is one
// with a 30 s timeout. Errors never carry the token; a refusal names the
// status and the server's message.
func Pair(ctx context.Context, token, hostname string, client *http.Client) (*Config, error)
// ParseToken reads the admin URL, the nodes account and the secret out of
// a token (errors never quote it); NewToken makes one (the hub's side).
func ParseToken(token string) (adminURL, accountID, secret string, err error)
func NewToken(adminURL, accountID, secret string) string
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

No route answers an account's seed. `GET /api/v1/accounts/me`,
`GET /api/v1/accounts`, `GET /api/v1/accounts/name/{name}` and
`POST /api/v1/accounts` answer `admin.AccountView`: a `user.Account`
without `seed`. The store keeps it (it signs the account's users).
`TestAccountRoutesAnswerNoSeed` fails if any accounts route answers a
`seed` key at any depth. The console never read it; the kit's `Account`
type (`ui/src/types/admin.ts`) no longer has it. Users' and services'
seeds (the console's "Download credentials") are unchanged.
(Brian's `issues/0002`.)
