# Nodes: a second installation joined by a leaf link

Contract for platform v0.35.0 (K6 of Brian's knowledge plan). A node is a
whole installation of its own (its own operator, admin, controller and
products) on another host. It joins a hub, another installation, with one
NATS leaf link that carries the node's status and the events it shares to
the hub, the hub's calls to the node and their answers (section 7), and
nothing else.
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
`TestLeafDenySilencesTheLink` pins it. A node imports nothing but its own
calls because the hub's leaf user may subscribe to `$LDS.>` and
`node.{name}.call.>` alone (section 3), which the hub enforces and the
node applies from the hub's INFO.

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

A server with leaf remotes pings at `LeafPingInterval` (15 s, two
missed pings) instead of NATS's 2 minutes: through a TLS passthrough the
router can hold a dead link open, and the node should notice within a
minute and dial again (v0.35.1; seen in the lab's first link cut).

## 2. The hub's nodes account

The host turns the hub on with `AdminServer.EnableNodes()` when its
controller has a leaf listener (`LeafPort` > 0), before or after
`StartCollectors`; until then every nodes route answers 503 `nodes are not
enabled` (`pair`: `pairing is not configured`). `EnableNodes` ensures an
account named `nodes` (`NodesAccountName`) without JetStream
(`AccountConfig.NoJetStream`), created once and kept; an existing account
of that name with JetStream is signed again without it and pushed, and no
other is made under the name afterwards (409). The
store remembers which account it is (`nodes_hub`), so
`EnableAccountsJetStream` leaves it alone at every start. A node's user
lives in it. `NodesAccountID()` names it. The accounts API does not
delete it: `DELETE /api/v1/accounts/{id}` answers 409 for the `nodes`
account, as for the system account and the admin account.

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

- publish allow `node.{name}.status`, `node.{name}.event.>` and
  `node.{name}.reply.>` (section 7), nothing else;
- subscribe allow `$LDS.>` and `node.{name}.call.>` (section 7),
  nothing else. On the hub a leaf user's subscribe permissions are what
  the hub may send to the node. An empty allow list would mean
  everything, and any subscribe deny (even `Deny [">"]`) silences the
  link, so everything else is kept out by the allow list alone;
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
stored and queued, and the answer says `"pushed": false`. The collectors
push the queue again when the SYS connection is back and every minute
while anything is queued (`Collectors.retryClaims`, looking every 2 s), so
the link drops without a restart. A renewal does not exist: a node pairs
again within the year.

The test `TestNodeLeafLink` runs a hub in operator mode with the admin as
its resolver and a node server whose remote signs in with the pairing
answer (no `DenyImports`, so the JWT alone is tested): the status arrives,
the node's other subjects and another node's subject do not, nothing the
hub publishes reaches the node but its own calls, a call to another node
does not reach it, its events and answers arrive and another node's do
not, and removal drops the link for good.

A node paired before section 7 holds a JWT without the call, event and
reply subjects until it pairs again (`brian node pair` with a new token):
its status is unchanged, and calls to it get no answer.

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
    ConsoleURL string           `json:"console_url,omitempty"` // https, at most 300 bytes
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

`ConsoleURL` is where a person opens the node's own console; a product
leaves it out when only the node's machine reaches it. The hub keeps an
`https` address of a host with no user, query or fragment, and keeps the
status without any other. Nothing on the hub calls it: it is a link. A hub
from before v0.50.0 ignores the field.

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

No route answers an account's seed. `GET /api/v1/accounts/me`,
`GET /api/v1/accounts`, `GET /api/v1/accounts/name/{name}` and
`POST /api/v1/accounts` answer `admin.AccountView`: a `user.Account`
without `seed`. The store keeps it (it signs the account's users).
`TestAccountRoutesAnswerNoSeed` fails if any accounts route answers a
`seed` key at any depth. The console never read it; the kit's `Account`
type (`ui/src/types/admin.ts`) no longer has it. Users' and services'
seeds (the console's "Download credentials") are unchanged.
(Brian's `issues/0002`.)

## 7. Calls and events

Besides its status, a node and its hub exchange three kinds of message,
each on subjects that name the node, in the hub's `nodes` account and
the account the node's remote binds:

| Subject | Direction | What |
|---|---|---|
| `node.{name}.event.{kind}` | node to hub | An event the node chose to share |
| `node.{name}.call.{op}` | hub to node | A call the node chose to answer |
| `node.{name}.reply.{id}` | node to hub | The answer of a call |

The node user's JWT (section 3) allows exactly these, so no node hears
another's calls, answers as another, or reaches any other subject or
account of the hub; the hub sends a node nothing else. What a node
answers and shares, and who on the hub may call, is the product's: the
platform carries bytes.

Package `node` (`node/calls.go`):

- `CallSubject`, `CallWildcard`, `ReplySubject`, `EventSubject`,
  `EventWildcard`; `ValidOp`: an op or event kind is one to four dotted
  lower-case words.
- `Serve(nc, name, timeout, h)`: on a connection of the bound account,
  answers `node.{name}.call.>` with `h(ctx, op, body) Answer` (`status`
  and a JSON `body`), each call in its own goroutine bounded by
  `timeout`. A call whose reply subject is not under
  `node.{name}.reply.`, whose op `ValidOp` refuses, or whose body is over
  `MaxCallBytes` (64 KiB) is dropped; an answer over it becomes a 500.
- `Call(ctx, nc, name, op, body)`: on a connection of the hub's `nodes`
  account, sends the call with a reply subject `node.{name}.reply.{nuid}`
  and waits for one answer until `ctx` ends (`ErrNoAnswer`).

Tests: `node/calls_test.go`, and `TestNodeLeafLink` (section 3) through a
real leaf link.

