# Service processes: a product in more than one process

"The admin server" is `admin.AdminServer`, "the host" the product's process
that runs it, and "an installation" every process of the product that works
with that one admin server. A product whose services all run in the host's
process needs nothing of this: without `SetServiceProcesses` nobody holds a
capability, nobody pairs, and nothing else changes.

A product may run its services in processes of their own, beside one
process that hosts the admin server. The admin server then knows these
service processes, gives each its credentials, answers whose a token is,
and lets a service do the few things its work needs. A product does this to
give a service its own store, its own restart and its own place, or to keep
the parts that face the outside away from the ones that hold keys.

The host's side is in package `admin`. The other processes import package
`installation`, which holds the clients of every route below and never links
the admin server or its store.

| Section | What |
|---|---|
| [1](#1-capabilities) | Capabilities: what a service identity may do |
| [2](#2-service-processes) | The processes, as the host names them |
| [3](#3-the-first-credentials) | The first credentials |
| [4](#4-renewal) | Renewal |
| [5](#5-whose-a-credential-is) | Whose a credential is, asked from another process |
| [6](#6-a-session-on-renewed-credentials) | A session on renewed credentials |
| [7](#7-a-processs-report) | A process's report |
| [8](#8-managed-agents-and-grants-from-another-process) | Managed agents and grants |
| [9](#9-a-providers-key) | A provider's key |
| [10](#10-usage-records-with-an-answer) | Usage records with an answer |
| [11](#11-the-step-up) | The step-up |
| [12](#12-what-the-admin-server-shows) | What the console shows |
| [13](#13-calls-between-processes) | The rules of every call between two processes |
| [14](#14-connections-to-a-controller-in-another-process) | NATS connections when the controller is in another process |
| [15](#15-bearers-for-one-service) | Bearers for one service |
| [16](#16-rules-and-their-tests) | The rules and the tests that hold them |

## 1. Capabilities

A capability is a named right of a service identity on the routes of the
admin server and of the services that ask it. A person has roles, an
agent has grants, a service process has capabilities.

| Name | What it opens |
|---|---|
| `identities.resolve` | `POST /api/v1/identities/resolve` |
| `agents.manage` | `PUT` and `DELETE /api/v1/managed-agents/{account}/{name}`, `GET /api/v1/managed-agents` over every account, `GET /api/v1/managed-agents/removals`, and the gateway's managed grants |
| `gateway.keys` | `GET` and `PUT /api/v1/ai/upstream-keys/{name}` |
| `gateway.read` | The gateway's `GET /api/v1/gateway/upstreams`, `/aliases` and `/spend`, whole |

Give each identity the ones its work needs and no more.

**`agents.manage` is as wide as the host itself.** Give it only to a process
that is trusted as the host is, and keep it from one that faces the outside.
Its holder makes and changes managed agents in every account, the admin
account included, and decides which secrets each reads and what each hears
on NATS. No answer hands it an agent's credentials, but where agents sign in
from Kubernetes it needs none: it can name the subject it signs in as itself
as an agent's `sign_in`, and has that agent's credentials, and every secret
it named for it, at the next sign-in. An agent whose subscribe list takes in
an account hears its messages, the bearers that requests over NATS carry
among them, those of administrators too. A verifier that never answers an
agent for a subject that is a service process's own closes the shortest of
these ways. Where every agent pairs, its credentials take a pairing token,
which an administrator makes; what a paired agent may read is the holder's to
decide all the same. On the gateway it gives any identity without a grant of
an administrator's any alias under any budget, itself included. It writes no
unmanaged agent, no person, no service, and no agent of the system's or the
nodes' account.

**`gateway.keys` is every provider's key**, in clear, and the right to
replace each. Whoever has read one can use it with the provider, past every
grant, budget and usage record of the gateway, until it is changed there:
taking the capability away takes back no key that was read. It reads no
secret, no model credential of an assistant and nothing else of the vault.

A product may name its own (`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$`, at
most 64 characters) and check them in its services.

- **Recorded nowhere but in the memory of the process that hosts the
  admin server**, from what the host gives `SetServiceProcesses` at its
  start. No route, no store record and no token holds one: there is
  nothing to write for a caller who would give itself one, a backup
  carries none, and a host that names a service no more has taken its
  capabilities away.
- **Held by service identities alone.** An agent, a user and an identity
  not on record never hold one, whatever a host names. A request
  authenticated with an API key (`bbk_`) never has one, though the key
  belongs to a service that does, and neither has a gateway key.
- **Held by a key, not by a name.** The host names a service by its account
  and name; what is kept is the public key it had then, and each question
  finds the service on record again. A service that is deleted holds
  nothing from that moment, and one made again under its name nothing until
  the host names it at its next start.
- **It opens the routes that name it, and nothing else.** A capability is no
  role: a service that holds every one of them is still refused where an
  administrator is asked for. The routes that name one refuse everybody
  else, a super administrator included, with one answer. Where a route was
  open to people before it named a capability (the gateway's lists and its
  spend, the list of managed agents), it stays open to them.
- **Not known is not "no".** After a start of the host, and until it has
  named its processes, a capability asked of an identity that it named at
  an earlier start is `client.ErrIdentitiesUnavailable`, and the route
  answers 503 with `Retry-After`. Every other identity is answered as at any
  time.
- **Nothing a request carries adds one.** `Auth.HasCapability` reads the
  subject of the token that was checked and the account that signed it, and
  asks the lookup. Roles, tags, headers, parameters and bodies are not read.
- **Shown.** A row of `GET /api/v1/services` has `process` and
  `capabilities` (both left out when empty), and
  `GET /api/v1/services/processes` lists the processes.

```go
// package client (admin/client)

const (
    CapabilityIdentitiesResolve = "identities.resolve"
    CapabilityAgentsManage      = "agents.manage"
    CapabilityGatewayKeys       = "gateway.keys"
    CapabilityGatewayRead       = "gateway.read"
)

// CapabilityLookup says whether a service identity holds a capability.
// *admin.Store and *installation.Identities are ones. An error that wraps
// ErrIdentitiesUnavailable is no answer.
type CapabilityLookup interface {
    HasCapability(accountID, publicKey, capability string) (bool, error)
}

// AuthConfig gains Capabilities. Unset, a Store or an Identities that is
// also a CapabilityLookup serves, as Keys does.

// ValidCapability reports whether s can name a capability. A product checks
// its own names with it.
func ValidCapability(s string) bool

// HasCapability reports whether the caller of a request the Bearer
// middleware passed holds the capability; false for an API key, and without
// Identities.
func (auth *Auth) HasCapability(r *http.Request, capability string) (bool, error)

// RequireCapability lets only its holders through: 403 "forbidden" for
// every other caller, 503 when it cannot be told now.
func (auth *Auth) RequireCapability(capability string, h http.HandlerFunc) http.HandlerFunc
```

A product's own capability, on a route of a service of its own:

```go
router.Handle("/api/v1/jobs/run", auth.RequireCapability("jobs.run", runJob)).Methods("POST")
```

**The credentials file of such an identity.** Who holds a service's seed is
that service, with its capabilities, and they reach past the service's own
account. So `POST /api/v1/services/{id}/credentials` answers 403 to an
account's administrator for an identity the host names in a process, or
named in one at any start before, and the file is for super administrators
alone. A service keeps its key when it is first named in a process. One
whose file was given out before then is deleted first, which makes a new key
at the host's next start: the log's lines `credentials file` with `outcome`
`issued` say whose were.

**Its bearer stays off NATS.** A request over NATS (package `natsapi`)
carries its bearer in a message of the account, which the account's
administrators hear, and so does an identity whose subscribe list takes the
subject in: whoever hears it holds the capabilities, in every account, until
the JWT expires. A process with a capability sends its own bearer over HTTPS
alone ([section 13](#13-calls-between-processes)).

## 2. Service processes

```go
// package admin

// ServiceProcess is one process of a product beside the one that hosts
// the admin server: the service identities it runs as.
type ServiceProcess struct {
    // Name is a DNS label, unique in the product.
    Name string
    // Kind is AgentKindHost (it pairs) or AgentKindKubernetes (it signs
    // in), or "" for identities of the hosting process itself, which
    // neither pair nor sign in.
    Kind     string
    Services []ProcessService
}

type ProcessService struct {
    AccountID    string
    Service      string   // the service user's name in the account
    Capabilities []string
    // Permissions are the NATS lists of its JWT. Its own inbox, log and
    // usage subjects are added (user.ServiceProcessPermissions). Nil gets
    // the default lists of a service's credentials file. Never the whole
    // account.
    Permissions *user.NATSPermissions
}

// SetServiceProcesses replaces the set, and makes the identity of each
// service that has none, so that its public key is known before its
// process first starts. Called by the host once the admin server is
// ready, at every start, with an empty list when it names processes no
// more. An error names the process and what is wrong with it; the set
// before stands.
func (adminServer *AdminServer) SetServiceProcesses(list []ServiceProcess) error

// SetServiceSignInVerifier sets who judges a service's sign-in. Its
// errors are SignInVerifier's: ErrSignInUnavailable is a 503, any other a
// 401.
type ServiceSignInVerifier interface {
    VerifyServiceSignIn(ctx context.Context, kind, credential string) (process string, err error)
}
func (adminServer *AdminServer) SetServiceSignInVerifier(v ServiceSignInVerifier)

// SetServiceReports sets the host's side of POST services/me/status: it
// is given a process's report and gives the answer. Called for one report
// of a process at a time. Nil answers {"product": null}.
func (adminServer *AdminServer) SetServiceReports(fn func(process string, product json.RawMessage) json.RawMessage)

// ServiceProcessStates is what GET services/processes answers.
func (adminServer *AdminServer) ServiceProcessStates() []ServiceProcessState
```

An identity is in one process alone, and none is of the system account. One
that is in no process of the set can neither pair, sign in nor renew: 401.
Its report is a 403. Until the host has named a set after a start, and while
the admin server closes, nothing can be said of either: 503 with
`Retry-After`, so that a process does not take a restart of the host for the
loss of its identity. Of the reports, that 503 is for an identity a set has
named before; any other service still gets the 403.

A set that names an identity no more takes its capabilities and its renewals
away at once. Its NATS connection lasts until its JWT expires, 24 hours at
most; deleting the service ends the connection at once.

**The lists.** A subject that begins with `>` or `*` is an error of
`SetServiceProcesses`. A subscribe subject that would hear the inboxes of
others (`_INBOX.>`) is left out of the JWT, since NATS cannot allow it
without them: the identity hears `_INBOX.{public key}.>`, and its clients
ask for replies there (`messenger.ClientOptions.InboxPrefix` with
`user.AgentInboxPrefix`; `server.NewServer` reads it from the JWT). Lists
that are given with an empty publish list publish the identity's own log and
usage subjects and nothing else: an empty list is no default.

**JetStream.** The server holds no stream's configuration to the lists of
the client that writes it: whoever may create or update one stream of an
account can have it capture any subject there. So give no service process
`$JS.API.STREAM.CREATE`, `UPDATE`, `RESTORE`, `SNAPSHOT`, `DELETE` or
`PURGE`, `$JS.API.DIRECT.GET`, or a wildcard that takes one in. The host
makes the streams (`jobs.Ensure`, `workqueue.New`) and the service opens them
(`Existing` in `jobs.Config` and `workqueue.Config`) on
`jobs.PublishSubjects` or `workqueue.PublishSubjects`. A client of a work
queue can still have an answer sent to any subject of its account, an empty
one to the JetStream API included, which deletes or purges a stream. So give
each work queue an account of its own, and the service an identity there
beside its own one, with the queue's `PublishSubjects` alone: in that account
there is nothing else to reach.

```go
// EnsureHostAccount answers the id of the account of that name, made on
// first use, and keeps it for the host's own services: no user and no agent
// is made in it, and it is not deleted.
func (adminServer *AdminServer) EnsureHostAccount(name, description string) (accountID string, err error)
```

The host calls it at every start, once the admin server is ready and before
it names the processes. From the first call on the account is the host's, at
a start before the next call too: `POST /api/v1/users`,
`POST /api/v1/invitations`, `POST /api/v1/agents`,
`POST /api/v1/pairing-tokens` and
`PUT /api/v1/managed-agents/{account}/{name}` answer 400 for it,
`DELETE /api/v1/accounts/{id}` 409, and the methods that make a user or an
agent `ErrHostAccount`. An account that had the name
before the first call becomes the host's with the services in it, but one with
a user or an agent does not: the answer is `ErrHostAccountTaken`, and the host
goes on without that account. A super administrator can still make a service
in it.

Nothing of the admin server listens there: it collects no logs, metrics and
usage in the account, and its API over NATS is not served in it. So what a
service there says to anybody else goes over its connection in another account.

Names of accounts are not unique, but for those an account is found by: the
platform's own (`SYS`, `nodes`, `fleet-link`), the admin account's, the ones
the host keeps, and each name `ServiceCredentials` or `NewServiceSession` was
asked for. Which account such a name means is on record from the first time
on, and nobody makes a second one of it: `POST /api/v1/accounts` and a
sign-in's own account answer 409, `Store.NewAccount`
`ErrAccountNameReserved`. A store of an earlier version may hold two. Then the
name means the one that was made first (for `nodes`, the one the hub used last
if nodes are paired in it), and each start says so (`accounts: more than one
account has this name`, a warning with `account`, the name).

`SYS`, `nodes` and `fleet-link` are refused to people before the platform has
made them. A host asks the same for the accounts it makes itself, some only once
a feature is turned on: `ReserveAccountNames(names...)`, at every start, before
the admin server listens. Nothing of it is stored, the host's own calls make the
accounts as before, and an account that has such a name already stays as it is.

The store keeps the public keys a set has named, beside when their process
joined, and nothing of what they may do.

```go
err := adminServer.SetServiceProcesses([]admin.ServiceProcess{{
    Name: "search", Kind: admin.AgentKindHost,
    Services: []admin.ProcessService{{
        AccountID: home, Service: "search_server",
        Capabilities: []string{admin.CapabilityIdentitiesResolve, "jobs.run"},
        Permissions: &user.NATSPermissions{
            PublishAllow:   []string{"_INBOX.>", "sys.metrics.>"},
            SubscribeAllow: []string{"api.search_server.>"},
        },
    }},
}})
```

## 3. The first credentials

A service process gets them as an agent does.

**On a host: a pairing token.** Super administrators, a sign-in's token
alone (`RequireSuperAdmin`):

| Route | Body and answer |
|---|---|
| `POST /api/v1/services/pairing-tokens` | `{"process": "NAME", "ttl_minutes": 60}` (1 to 1440). 201 `{"id", "process", "token", "expires_at", "created_by", "created_at"}`; the token in this answer alone. 404 for a name that is no process, 409 for one of kind `kubernetes` |
| `GET /api/v1/services/pairing-tokens` | The tokens neither used nor expired, without `token` |
| `DELETE /api/v1/services/pairing-tokens/{id}` | `{"id", "deleted"}` |

The token is `bbs1.` and base64url without padding of `{"u": admin URL,
"p": process, "s": 32 random bytes, base64url}`. The store keeps the
SHA-256 of `s`, as for agents and nodes. A token of one kind is refused by
the route of another.

`POST /api/v1/services/pair` (no bearer): `{"token", "hostname"}`. 200
with the `ServiceConfiguration`. A wrong, spent or expired token is 401
`{"error": "pairing token not valid"}`, the same for all. A token is spent by
the first answer, one that fails with a 500 after that included; a 503
spends none.

**On Kubernetes: a ServiceAccount token.** `POST
/api/v1/services/signin` (no bearer): `{"kind": "kubernetes",
"credential": "..."}`. 200 with the `ServiceConfiguration`, 401
`{"error": "sign-in refused"}`, or 503 with `Retry-After: 5` when it
cannot be judged now. A pod signs in at every start and keeps nothing.

```go
// package client
type ServiceConfiguration struct {
    Process       string               `json:"process"`
    AdminURL      string               `json:"admin_url"`
    ControllerURL string               `json:"controller_url,omitempty"`
    AdminAccount  string               `json:"admin_account"`
    Services      []ServiceCredentials `json:"services"`
    // A client certificate of the admin server's intermediate authority
    // (clientAuth alone, common name svc-{process}), and the chain that
    // signs it. Empty when the admin server has no such authority.
    Certificate          string    `json:"certificate,omitempty"` // PEM
    PrivateKey           string    `json:"private_key,omitempty"` // PEM
    CA                   string    `json:"ca,omitempty"`          // PEM
    CertificateExpiresAt time.Time `json:"certificate_expires_at,omitzero"`
}

type ServiceCredentials struct {
    Service      string    `json:"service"`
    AccountID    string    `json:"account_id"`
    PublicKey    string    `json:"public_key"`
    Seed         string    `json:"seed"`
    JWT          string    `json:"jwt"`
    JWTExpiresAt time.Time `json:"jwt_expires_at"`
    Capabilities []string  `json:"capabilities,omitempty"`
}
```

The seed is handed over at pairing and sign-in and in no other answer.
Pairing a process again hands out the same identities; an administrator
who means the old host to lose them deletes the services
(`DELETE /api/v1/services/{id}`), which revokes their tokens, and pairs
again after the host's next start. A paired host pairs again too when its
process gains an identity: the file has the seeds of those it paired with.

Pairing, sign-in and renewal are asked over HTTPS alone: over NATS each is a
403, and nothing is spent.

One log line per pairing, sign-in and renewal: the process, the services,
the hostname, the outcome. Never a token, a seed or a JWT.

## 4. Renewal

`POST /api/v1/services/renew` (no bearer; `X-Blackbox-AccountID` names the
account). The body is the proof an agent renews with (`RenewProof`: the
nkey signature of `renew:{public_key}:{at}`, `at` within five minutes,
each proof once), with one field more:

```json
{"public_key": "U...", "at": "...", "signature": "...", "certificate": false}
```

200:

```json
{"jwt": "...", "jwt_expires_at": "...", "capabilities": ["..."],
 "certificate": "PEM", "private_key": "PEM", "certificate_expires_at": "..."}
```

The certificate's three are there when `certificate` was true and the
admin server has the authority. It renews the identity whose key signed
and no other: no field names another service or asks for a permission.
The JWT carries the lists the host names now, so a changed list arrives
at a renewal. A proof that does not hold, an identity in no process and
an agent's or a user's key are one 401 `{"error": "renewal refused"}`.
Services of either kind renew this way; lifetime `ServiceJWTLifetime`
(24 h).

## 5. Whose a credential is

`POST /api/v1/identities/resolve`, capability `identities.resolve`. One of
four questions, the last for the account itself:

```json
{"account_id": "A...", "public_keys": ["U...", "U..."]}
{"api_key": "bbk_..."}
{"account_id": "A...", "services": ["search_server"]}
{"account_id": "A..."}
```

200, whatever was found:

```json
{"account": {"id": "A...", "name": "..."},
 "identities": [
  {"account_id": "A...", "public_key": "U...", "kind": "user",
   "id": "A...:person@example.com", "email": "person@example.com",
   "name": "A Person", "first_name": "A", "last_name": "Person",
   "roles": ["administrator"], "tokens_valid_after": 0,
   "capabilities": [], "key_id": "", "read_only": false}]}
```

- What is not on record is left out: an empty list means "nobody", and is
  the only way to say it. `account` is null when the account does not
  exist.
- `kind` is `user`, `agent` or `service`. `key_id`, `read_only` and
  `key_services` (left out for a key that is good everywhere) are the
  API key's and set for that question alone, whose `capabilities` are always
  empty.
- The route never sees a token, so it cannot say that one was revoked: it
  answers `tokens_valid_after`, and the bearer check of the service that
  asked refuses a token issued before it.
- At most 100 keys or names a request, else 400. A body is at most
  32 KiB.
- An API key nobody has is answered like any other, however many are asked:
  it costs one read of a hash that is not there, and a key is 256 random
  bits, so none is found by asking. A caller that asked for 300 of them in a
  minute has a line of its own (`identities: many unknown API keys asked`:
  `caller`, `unknown`). `Identities` keeps "nobody" for two seconds, and
  drops those answers first when its cache is full. It has 32 questions of
  API keys out at once, and the others wait their turn, in rotation of the
  client addresses that have one waiting: many keys of one address wait behind
  each other, and a key of another address has one of the next turns. Nobody is
  refused for it, and one address alone has every turn. A question whose
  request has ended keeps its place and is asked, so that what a service takes
  in stays bounded by what the admin server answers. A question of a token
  waits for none of them. The address is `clientip.FromRequest`'s: behind a
  proxy that `clientip.SetTrustedProxies` does not name every caller has the
  proxy's, and they wait together. An IPv6 address counts by its /64, and
  requests over NATS, which have none, count as one.
- Never in the answer: a seed, a token, claims, a password, an activity,
  a preference, a list of what the caller did not name.
- A service checks a JWT's signature itself, against the account that
  issued it, and asks by the public key it names. The token stays where
  it is. An API key can only be told by the admin server, so it is sent,
  in the body, over TLS; it is in no path, query or log line.
- `last_used_at` of an API key is written as in process.
- The log has no line per request above debug; one a minute with counts per caller
  (`identities resolved`: `caller`, `asked`, `found`).

```go
// package installation (github.com/bboxsys/platform/installation)
// imports admin/client, messenger, user; never the root admin package.

// Identities answers the bearer checks of a process without the admin's
// store. It is client.IdentityLookup, client.KeyResolver,
// client.CapabilityLookup, and has what a job list and a gateway ask.
type Identities struct{ /* ... */ }

type IdentitiesOptions struct {
    AdminURL string
    Token    func() (string, error) // of an identity with identities.resolve
    Account  string                 // that identity's account
    Client   *http.Client
    Log      *logger.Logger
    Now      func() time.Time
}

func NewIdentities(o IdentitiesOptions) (*Identities, error) // an error without AdminURL or Token
func (i *Identities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error)
func (i *Identities) ResolveAPIKey(secret string) (client.APIKey, bool, error)
func (i *Identities) ResolveRequestAPIKey(r *http.Request, secret string) (client.APIKey, bool, error)
func (i *Identities) HasCapability(accountID, publicKey, capability string) (bool, error)
func (i *Identities) IdentitiesByPublicKey(accountID string, keys []string) (map[string]client.IdentityName, error)
func (i *Identities) GetAccountByID(id string) (user.Account, error)
func (i *Identities) Services(accountID string, names []string) (map[string]string, error) // name to public key, never cached
func (i *Identities) Available() bool // the last request was answered
```

`GetUserByPublicKey` answers what the store does: a user, or an agent or a
service folded into a `user.User` without an e-mail, or an empty user when
nobody has the key. Seeds and claims are empty. `GetAccountByID` answers an
error that wraps `client.ErrNoAccount` for an account that does not exist.

`Identities` goes into `AuthConfig.Identities`. The wrappers that ask for a
role (`RequireRole`, `RequireAdmin`, `RequireSuperAdmin`) need an
`AuthConfig.Store` and answer everybody 403 without one: such a service
reads the caller's record itself and checks its roles.

**The cache.** Per identity, and per SHA-256 of an API key (never the
key):

| What | Value |
|---|---|
| An answer is used without asking | 10 s |
| After that it is asked again; when the admin server does not answer, the old answer is still used until it is | 60 s old |
| "Nobody has this key" is used for | 2 s |
| One request to the admin server | 5 s at most; one at a time per key, the others wait for it |
| After a request that failed, no other is sent for | 1 s |
| Entries | 10,000; the oldest used goes first |

So a deleted identity, a revoked session and a role taken away act within
10 s on such a service, and within 60 s while the admin server cannot be
reached. In the process that hosts the admin server they act at the next
request, as before.

**When nothing can be said.** Every method then answers an error that
wraps `client.ErrIdentitiesUnavailable`. The bearer check answers it with
503, never with a 401: a 401 tells a browser that its session is over and
an agent that it has no identity.

```go
// package client
var ErrIdentitiesUnavailable = errors.New("the identities cannot be read now")

// KeyResolver is KeyLookup that can say it does not know. keyBearer
// prefers it.
type KeyResolver interface {
    ResolveAPIKey(secret string) (APIKey, bool, error)
}

// RequestKeyResolver is a KeyResolver that is told the request a key came
// with. keyBearer prefers it, and so does ResolveRequestAPIKey, which a
// service that asks whose a key is before the bearer check calls.
type RequestKeyResolver interface {
    KeyResolver
    ResolveRequestAPIKey(r *http.Request, secret string) (APIKey, bool, error)
}

// UnavailableBody is the body of that 503, sent with Retry-After: 5.
const UnavailableBody = `{"result":"error", "message": "sign-in cannot be checked now"}`
```

`Auth.bearer`, `keyBearer`, `userOnRecord` and the wrappers on it, and the
gateway's `callerFromRequest` (in the gateway's error shape, type
`api_error`) make that one distinction. Nothing else of them changes.

The gateway asks its `IdentityStore` in three more places, and makes the
distinction there too: a gateway key, an API key, and an account at its
first request with `TrustAllAccounts`.

`IdentityName`, the `IdentityKind*` constants, `ManagedAgent`,
`ManagedAgentState`, `AgentReport`, `RenewProof`, `RenewProofMessage`,
`ErrAgentNameTaken`, `ErrAgentNotManaged` and `ErrSignInUnavailable` are in
`admin/client`, with the bodies of the routes here; the root package keeps
its names as aliases.

## 6. A session on renewed credentials

```go
// package installation

// Join gets the ServiceConfiguration of this process.
type JoinOptions struct {
    Process  string
    AdminURL string
    Client   *http.Client
    // One of the two. File: a paired host's, read at each try. TokenFile:
    // a ServiceAccount token, read at each try.
    File, TokenFile string
    Log *logger.Logger
}
// Join tries until it has it or ctx ends: 2 s, then twice as long each
// time up to 30 s. A file that is not there yet is a try that failed. The
// identities of a file are each renewed first, so the admin server has
// answered for every one: one that is refused refuses the whole. It never
// writes the file.
func Join(ctx context.Context, o JoinOptions) (*client.ServiceConfiguration, error)

// Pair spends a token and writes the file (0600, atomically).
func Pair(ctx context.Context, token, hostname, file string, c *http.Client) (*client.ServiceConfiguration, error)
// PairingTokenProcess is the process a token is for, asked before it is
// spent.
func PairingTokenProcess(token string) (string, error)
// ReadConfiguration and WriteConfiguration read and write that file.
func ReadConfiguration(file string) (*client.ServiceConfiguration, error)
func WriteConfiguration(file string, c *client.ServiceConfiguration) error

// ErrRefused is wrapped by what a 401 to a pairing, a sign-in or a renewal
// gives.
var ErrRefused error

// Session is a service's renewed credentials in a process without the
// admin server: the methods of admin.ServiceSession.
type Session struct{ /* ... */ }

type SessionOptions struct {
    AdminURL    string
    Client      *http.Client
    Credentials client.ServiceCredentials
    // Renewed, when set, is given each new JWT, to be written back. It must
    // not call Close, which waits for it.
    Renewed func(service, accountID, jwt string, expires time.Time)
    // Refused, when set, is called once when a renewal is answered 401, in
    // a goroutine of its own. The session goes on trying.
    Refused func(service string)
    Log     *logger.Logger
}
func NewSession(o SessionOptions) *Session
func (s *Session) Credentials() user.Credentials
func (s *Session) Token() (string, error)
func (s *Session) Attach(mc *messenger.Client)
// RenewCertificate renews now and asks for a new client certificate.
func (s *Session) RenewCertificate(ctx context.Context) (client.ServiceRenewResponse, error)
func (s *Session) Close()
```

It renews at half the lifetime, a failure again every minute, and at once
when it is opened on a JWT past half its life or expired.

A process writes what `Join` answered back into its file, and each new JWT
after it. The certificate is not renewed by itself: ask for one with
`RenewCertificate` when less than a third of its life is left.

`Join` logs `installation: waiting for the admin server` (`process`, `why`:
`not paired`, `no answer`, `not now` or `refused`), once for each reason, and
`installation: joined` (`process`, `services`, `for_seconds`).

## 7. A process's report

`POST /api/v1/services/me/status`, the bearer of any identity of a
process: `{"version": "...", "product": {...}}`, at most 64 KiB, else 413.
The process is the one the identity belongs to; a body cannot name
another. 200 `{"product": <the host's answer>}`, at most 256 KiB. Any
other caller gets 403, an API key of the service included.

The admin server keeps the time and the version of each process's last
report in memory. `GET /api/v1/services/processes` (super administrators):

```json
[{"process": "search", "kind": "host",
  "services": [{"service": "search_server", "account_id": "A...",
                "public_key": "U...", "capabilities": ["jobs.run"]}],
  "joined_at": "...", "hostname": "...", "version": "...",
  "reported_at": "..."}]
```

`joined_at` (the last pairing or sign-in) and `hostname` are stored; a
time that is not known is left out. The report itself is the product's
and is not shown.

```go
// package installation
type ReporterOptions struct {
    AdminURL string
    Client   *http.Client
    Token    func() (string, error)
    Account  string
    Version  string
    Process  string                               // for the log lines alone
    Every    time.Duration                        // 15 s when zero
    Collect  func() json.RawMessage               // the product's report
    Answered func(answer json.RawMessage, at time.Time)
    Log      *logger.Logger
}
func NewReporter(o ReporterOptions) *Reporter
func (r *Reporter) Run(ctx context.Context)
func (r *Reporter) Nudge() // report within a second; never blocks
```

It logs `installation: the admin server does not answer` (`process`,
`since_unix`) once when that begins, and `installation: the admin server
answers again` (`process`, `for_seconds`) once when it ends.

## 8. Managed agents and grants from another process

Capability `agents.manage`.

| Route | Body and answer |
|---|---|
| `PUT /api/v1/managed-agents/{account}/{name}` | A `ManagedAgent` without `account_id` and `name` (sent, they must match). 200 with the `ManagedAgentState`. It is `ApplyManagedAgent`. 400 for a value refused and for the system's, the nodes' and the host's own accounts, 404 for no such account, 409 when an unmanaged agent has the name. A body is at most 128 KiB |
| `DELETE /api/v1/managed-agents/{account}/{name}` | 200 `{"name", "deleted"}`; `deleted` false when there was none. 409 for an agent that is not managed. `?generation=N` keeps the removal too, also of an agent that is not there: it is `DeleteManagedAgentAt`. 400 for a generation that is no whole number above 0 |
| `GET /api/v1/managed-agents/removals` | `[{"account_id", "name", "generation", "removed_at"}]`: the removals kept, of every account, whole. It is `ManagedAgentRemovals` |
| `GET /api/v1/managed-agents` | For a holder every account's, whole and unpaged: `limit`, `offset` and `account_id` are a 400, and a record that cannot be read fails the whole. `?sections=false` leaves `config` out and keeps `config_version` and `config_generation` |

**A removal outlives the agent.** A host whose definitions are in a store of
its own can lose that store, or put an older one back. The generation of the
definition an agent was removed at is kept with the account, the highest one
of each name, and it stays when an agent is made again under the name. A
definition that is not above it, of a name no managed agent has, is from before
the removal. The platform keeps and lists; what follows is the host's to
decide.

No answer holds an agent's seed or JWT. Administrators keep what they
have: the list of their account, and no write.

`ManagedAgent` gains one field:

```go
// SignIn is the subject this agent signs in as, for an agent of kind
// kubernetes: the text the host's verifier gives one, such as
// "namespace/serviceaccount". Opaque here. Two managed agents never have
// the same.
SignIn string `json:"sign_in,omitempty"`
```

Two agents that are to exchange theirs are both refused until one of them
is changed to something else or removed.

```go
// AgentBySignIn is the managed agent whose SignIn is subject. known is
// false while some managed kubernetes agent was stored without one: whose
// an unmatched subject is cannot be said then, and the verifier answers
// ErrSignInUnavailable and no refusal. It answers that for an error too.
func (adminServer *AdminServer) AgentBySignIn(subject string) (accountID, name string, known bool, err error)
```

The gateway, capability `agents.manage`:

| Route | Body and answer |
|---|---|
| `PUT /api/v1/gateway/managed-grants/{identity}` | `{"aliases": [...], "budget": {...} or null, "managed_by": "..."}`. 200 with the grant. It is `PutManagedGrant`. 400 for an alias or a budget refused, 409 for an administrator's grant |
| `DELETE /api/v1/gateway/managed-grants/{identity}` | 200 `{"identity", "deleted"}`. 409 for an administrator's grant |

```go
// package installation
func NewAgents(o ClientOptions) *Agents // ApplyManagedAgent, DeleteManagedAgent, DeleteManagedAgentAt, ManagedAgentStates, ManagedAgentRemovals, AccountExists
var ErrRemovalsNotKept error            // ManagedAgentRemovals of an admin server before v0.70.0
func (a *Agents) ManagedAgentStatesWithoutSections() ([]client.ManagedAgentState, error) // ?sections=false
// package gateway
func NewRemoteGrants(o RemoteOptions) *RemoteGrants // PutManagedGrant, DeleteManagedGrant
```

with the signatures of `AdminServer` and `gateway.Server`. The log line of
each write has the caller's public key (`by`) beside `managedBy`, which is the
caller's own word. An answer
that is not 200 is an error: the sentinel of the status
(`client.ErrAgentNameTaken`, `client.ErrAgentNotManaged`,
`gateway.ErrNotManaged`), an `*installation.StatusError` for what the other
service refuses for what it is (400, 404, 413; the same again ends the same,
and why is in that service's log), or one that wraps
`installation.ErrUnavailable`.
`ClientOptions` is `{BaseURL string; Token func() (string, error); Account
string; Client *http.Client}`, and `gateway.RemoteOptions` is the same type.
`AccountExists` asks `POST /api/v1/identities/resolve`, so its identity
holds `identities.resolve` too, and answers true when it could not be asked:
the apply that follows says why.

## 9. A provider's key

Capability `gateway.keys`. They reach the credentials of resource type
`ai_upstream` of the admin account, and nothing else of the vault.

| Route | Body and answer |
|---|---|
| `GET /api/v1/ai/upstream-keys/{name}` | 200 `{"name", "key", "expires_at"}` with `Cache-Control: no-store`; `expires_at` for a key that was minted (OIDC), else left out. 404 `{"error": "no key"}`, 409 `{"error": "not an upstream key"}` |
| `PUT /api/v1/ai/upstream-keys/{name}` | `{"key": "..."}`: `GatewayKeyVault.Import`. 204; 409 as above |

Each request is one record of the vault's audit and one log line
(`upstream key`: `caller`, `credential`, `action` `read` or `import`,
`outcome`): never the key. The audit has it under the name
`upstream-key.{name}` (`GET /api/v1/secrets/upstream-key.{name}/audit`),
about one record a minute for a key in use, kept 90 days. A key whose read
cannot be recorded is not answered. Over NATS both routes answer 403. A vault
that cannot answer now, such as a provider that mints no key at the moment,
is a 503. There is no list of names and no list of
values. The key that seals the vault, a sealed value and a refresh token
are in no answer. Like `getSecretValue`, both operations are marked
`x-ai-read-only: false` in the document, so that no assistant and no API
page runs the read as one.

```go
// package gateway
// NewRemoteKeys is a KeyVault over those routes.
func NewRemoteKeys(o RemoteKeysOptions) *RemoteKeys // RemoteOptions, Now and Log
```

It uses a key for 60 s without asking again and never in the last minute
before its `expires_at`. When the admin server does not answer, a key in
hand is used until it is 15 minutes old, when it leaves the memory whether
or not anybody asks for it; then, and for a key it never had, `Key`
answers an error that wraps `ErrKeysUnavailable`, and the call is 503
with `Retry-After: 5`. An answer that there is no key, or of another
kind, empties the entry at once. A key entered in the console is used
within 60 s; in the process that hosts the admin server at once, as
before. A refusal of the gateway itself (401 or 403) counts as no answer: a
gateway that lost `gateway.keys` uses the keys it has for up to 15 minutes.

## 10. Usage records with an answer

`POST /api/v1/ai/usage/records`, any machine's own bearer: `{"subject":
"sys.ai.usage.{instance}.{public key}", "data": {...}}`, what a recorder
publishes on NATS, a heartbeat included. 204 once it is stored, or was
before: a record's id is stored once. The checks are the collector's: the last token must be the
caller's key; a record refused for what it is is 400 and not worth a
second try, another's subject included; over the rate is 429 with
`Retry-After`; one that cannot be taken now is 409 (dated ahead of the admin
server's clock, another sender still online as the instance, or an instance
name the host's process has), or 503 without a usage store, and is sent
again. A record counts under the sender's own account, whatever account it
names. Those of the holder of `gateway.keys` count under the account and the
identity they name, as in one process: the gateway found each caller by the
admin server.

An instance name is taken by whoever reports under it first, for as long as it
is online. Two kinds are not:

- **The gateway's** (`gateway.UsageInstance`). Once the host has named a holder
  of `gateway.keys`, only that identity reports under it, over this route and
  over NATS, and it has the row of its instance at once. Between a start and
  the host's word nobody does. A gateway in the admin server's process has the
  name to itself, and in a product whose host names no gateway it is a name as
  any other.
- **One the host reserves**: `AIUsageStore.ReserveInstanceFor(name,
  capability)` for the holder of a capability, `ReserveInstance(name)` for the
  host's own process. Call either before the admin server listens.

Anybody else's record is answered 409 with the reason `reserved`, and dropped
over NATS.

```go
// package installation
// NewUsage is a usage.Publisher over that route. An error keeps the
// record in the recorder's outbox, which sends it again; a 400 is logged
// once and is no error.
func NewUsage(o ClientOptions, publicKey string) *Usage
```

`Usage` is a `usage.AnsweringPublisher`: its nil says that the record is
stored. A `usage.Recorder` with one puts each record into its outbox in the
commit that stores it and takes it out once it was answered, so a process
that is killed loses none that it had stored. Set `Usage.Log` before the
first use for a line when the records stop being taken, when they are again,
and for those refused.

## 11. The step-up

The authenticator code that opens, for a while, what a product asks it
for. It lives with the admin server when several processes ask.

```go
// package admin
type StepUpOptions struct {
    Required bool          // false: nothing asks, and State says so
    Window   time.Duration // 1 minute to 24 hours
}
// EnableStepUp turns the two routes on; without it they answer 404. Called
// again it takes the new options and shuts whatever is open.
func (adminServer *AdminServer) EnableStepUp(o StepUpOptions) error
func (adminServer *AdminServer) StepUpState(accountID, userID string) (client.StepUpState, error)
func (adminServer *AdminServer) OpenStepUp(accountID, userID, code string) (client.StepUpState, error)
```

| Route | Body and answer |
|---|---|
| `GET /api/v1/users/me/step-up` | 200 `{"required", "enrolled", "until"}`; `until` left out while it is shut |
| `POST /api/v1/users/me/step-up` | `{"code"}`. 200 with the state. 403 `{"error", "reason": "not_enrolled"}` or `"invalid"`, 429 with reason `rate_limited`, 400 without a code, which counts towards no lockout. With `required` false the code is not looked at |

Both take the user's own sign-in (`BearerSession`): no API key, no
service, no agent, and no field that names a user. A service that asks
for a person forwards that person's bearer; one that was made for the
service ([section 15](#15-bearers-for-one-service)) is taken here too. What is open is in memory, by
user: a restart shuts it, and so does a revocation of the user's
sessions. The code is in no log line and is kept nowhere; failures count
towards the lockout of `VerifyTOTP`.

```go
// package installation
func NewStepUp(o StepUpClientOptions) *StepUp // {AdminURL, Client}
func (s *StepUp) State(ctx context.Context, accountID, bearer string) (client.StepUpState, error)
func (s *StepUp) Open(ctx context.Context, accountID, bearer, code string) (client.StepUpState, error)
```

A refusal is a `*client.StepUpRefusal{Reason string}`; anything else wraps
`ErrUnavailable`. No answer is cached.

## 12. What the admin server shows

The console's services page of an account (`ServicesTab.vue`) shows a
service's process and capabilities. The operations page
(`ServicesView.vue`) lists the processes with kind, services, version,
joined and last report, mints a pairing token for one of kind `host`
(shown once, with the command to run), and deletes an open one.

## 13. Calls between processes

Every client of package `installation`, and those of `ai/gateway`, send
their requests with one function, and a product's own calls to another of
its processes can too:

```go
func Send(ctx context.Context, o ClientOptions, c Call) (Answer, error)

a, err := installation.Send(ctx, o, installation.Call{
    Method: http.MethodPut,
    Path:   "/api/v1/things/{name}",
    Vars:   map[string]string{"name": name},
    Body:   thing,
})
```

- **HTTPS alone.** An address with another scheme is an error, and nothing
  skips the check of the certificate. `ClientOptions.Client` brings the
  authorities to trust.
- **No redirect is followed.** A 3xx is an answer like any other.
- **Who asks.** The process's own token (`Token`, read at each request) with
  its own account; or, for a person's request, that person's bearer as it
  came (`Call.Bearer`, `Call.Account`); never both. `Call.Open` sends
  neither, for the routes whose body is the proof.
- **Bounds.** 10 s and 8 MiB unless the call says otherwise. An answer past
  its bound is no answer.
- **Silence is silence.** No connection, a timeout, a 5xx and an answer that
  does not decode (`Answer.Decode`) wrap `ErrUnavailable`. It never means
  "no", "not found" or "empty", and a route that rests on such a call
  answers 503 with `Retry-After: 5`. A 5xx is an `*UnansweredError` with its
  status, for who waits and for a log line.
- **A refusal of the process itself** is `*RefusedError` for a 401 or 403 to
  the process's own token. It wraps `ErrUnavailable` too: it is about this
  process, and never reaches a person as a 401, which would end their
  session. A 401 or 403 to a person's bearer is an answer.
- **A value is one segment of a path.** `Vars` are escaped, and an empty one,
  `.` and `..` are an error before any request.
- **Errors name the method and the path as written**, never a value, a URL, a
  query, a body or a token. A client writes one line when the other side
  stops answering and one when it answers again, not one per call.

## 14. Connections to a controller in another process

A NATS connection of the platform gives up for good after ten minutes
without the controller. In one process that never tells: the controller goes
and comes with what connects to it. Where it runs in another process, set the
option that keeps a connection trying for as long as it is open, every
second for ten minutes and then every 30 s, a refused authorization
included:

| Who connects | Option |
|---|---|
| A client of the product's own | `messenger.ClientOptions.ReconnectForever` |
| The collectors of the admin server, and its claims push | `admin.CollectorOptions.ReconnectForever` |
| A `server.Server` with `Messenger`, and the account connections of `FollowAccounts` | `server.ServerOptions.MessengerReconnectForever` |
| The gateway | `gateway.Options.ReconnectForever` |

Whoever makes such a connection closes it, and nothing else ends its tries:
the client's `Close`, `Collectors.Close` or the admin server's `Close`, the
gateway's `Close`. `server.NewServer` and `gateway.NewServer` close the one
they opened when they answer an error.

## 15. Bearers for one service

A sign-in's token, and the token of an agent and of a service, is good at
every service that trusts its account, the admin server among them. In one
process that is one place. Where services are processes apart, each would
hold tokens that are good at all the others. So a client can exchange its
token for one that is good at a single service, and send that service
nothing else.

```go
// package admin: the host, once, before the admin server listens
adminServer.SetTokenAudiences([]string{"library_service", "model_gateway"})

// package client: each service, under its own name
admin.AuthConfig{Audience: "library_service", RequireBound: false, Unbound: nil, ...}
```

| Route | Body and answer |
|---|---|
| `POST /api/v1/service-tokens` | `{"audience"}`. 200 `{"token", "audience", "expires_in"}` with `Cache-Control: no-store`. 400 for a service the host did not name, 403 for an API key, 401 for a token made for a service, 404 until the host names any |

- **What it is.** The caller's own token (`user.MintBoundToken`): the same
  identity, the roles on record, the `aud` claim, no right on NATS. It
  lasts ten minutes and never longer than the token it was exchanged for,
  and ends with the identity's sessions. It is exchanged for no other.
- **Who may ask.** Any identity with its own token: a person, an agent, a
  service. An API key may not.
- **Where it is taken.** `Auth` takes a token with an audience only when
  that is its own `Audience`. The admin server has none, and refuses every
  one but at the caller's step-up. `AlsoFor` lets a route take the tokens
  of other services: for one a service asks on behalf of the person whose
  request it has, that reaches what is that person's own and nothing else.
  Whoever has that service has those tokens too, and can ask the route.
  `user.ValidateUserToken` refuses such a token, so code that checks tokens
  itself takes none by accident; `ValidateBoundToken` takes one and leaves
  the audience to the caller.
- **The gateway** calls itself `gateway.EndpointKind`
  (`Options.RequireBoundTokens`, `UnboundToken`).
- **Which service wants one.** `ServiceEndpoint.Audience`, in the map of
  `/serviceendpoints/` and in the answer of a sign-in. Set it for a service
  that is a process apart. The kit's session store does the rest (`authFor`;
  while a page cannot read the endpoint map, it sends the session's own token
  to none of the services; an open page reads the map again when it comes back
  into view and every five minutes, so it takes up a service that became a
  process apart), and the console's pages that the admin server
  proxies are sent on with one. A client that does not know the field sends
  what it always sent.
- **What a process sends on.** `client.TokenBinder` exchanges a bearer:
  `*admin.AdminServer` in the host's process, `installation.NewBinder` in
  another, which asks the route with the bearer it replaces and keeps the
  answer in memory for half of its life. Use it for a service's own token
  as well: one that holds a capability is worth more than most people's.
- **An API key** is not exchanged. It can name the services it is good at
  when it is made, and every other refuses it
  ([DEVELOPER.md](DEVELOPER.md), "API keys"): the host names the services
  with `SetAPIKeyServices`, and `identities/resolve` answers `key_services`,
  by which a process without the store refuses it.
- **What an agent sends.** `agent.Env.ClientFor(service, httpsBase,
  audience)` exchanges the agent's JWT over the link it has, NATS or HTTPS,
  and sends the service the token made for it. The product's section says
  which service has an audience, and a restricted agent publishes on
  `agent.ServiceTokenSubject`. Without a token for the service nothing is
  sent.
- **What an agent gives to other programs.** `run --bearer-file NAME=FILE`
  keeps a token for the service NAME alone in FILE; `mcp --url URL
  --audience NAME` serves its MCP endpoint to a client on the host, which is
  given no token; `api --service` sends one made for the service
  (`agent.Options.Audiences` maps the names on NATS to those in tokens;
  give `queue_server` an empty one, which is sent the agent's own).
  [AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md), "For
  programs beside the agent".

`RequireBound` refuses a user's token that is good everywhere, with a 403
that says what to do (`BoundRequiredBody`) and never a 401. Turn it on once
every client sends bound ones; `Unbound` is told of each that does not. It
finds clients that were forgotten. It is no protection by itself: a process
that somebody else controls reads what it is sent, whatever it answers.

What stays good everywhere: an API key that names no service; a gateway
key at the gateway; and the token of a client that does not exchange its
own, such as an agent built on a release before v0.70.0, or a program that
is handed an agent's JWT (`run --bearer-file FILE`, without a service's
name). So does the token of a
person who talks to another process's assistant through the admin server
(`AssistantGateway`, [AI.md](AI.md), section 17): it goes over NATS as it
came, so the `Auth` of that `natshost` leaves `RequireBound` off.

The job queue relay (package `queue`) and `docsite` take no token made for a
service: give the endpoint of neither an `Audience`.

## 16. Rules and their tests

| Rule | Test |
|---|---|
| A route that names a capability lets its holders through and nobody else | `TestRequireCapability` (`admin`, every kind of caller), `TestRequireCapabilityAsksTheLookup` (`admin/client`), `TestTheGatewaysCapabilities` (`ai/gateway`) |
| A capability opens the routes that name it and no other. The list is `capabilityRoutes` in the test: a route added to it is a decision | `TestACapabilityOpensItsRoutesAlone` |
| No route, record or token gives one | `TestNoRouteGivesACapability` |
| Only a service on record holds one | `TestOnlyAServiceHoldsACapability` |
| `UserToken` is the host's method and no route: no answer carries another user's token | `TestNoRouteAnswersATokenForAnother` |
| What cannot be told now is a 503, never a 401 or a 403 | `TestRequireCapabilityAsksTheLookup`, `TestAnIdentityStoreThatIsAwayIsNoRefusal` |
| Every route of a service process, called by every kind of caller, at a host that named its processes and at one that never did | `TestTheTableOfEveryServiceRouteAndCaller` |
| Between a start and the set nobody gains or loses a right | `TestBetweenAStartAndTheSetNobodyGainsOrLosesARight`, `TestBeforeTheHostNamesItsProcessesNobodyIsRefused` |
| A renewal renews the identity whose key signed, and names no other | `TestARenewalNamesNoOther` |
| A process's credentials are answered over HTTPS alone | `TestAProcesssCredentialsAreAskedOverHTTPSAlone` |
| No answer holds the authority's key or the key that seals the store | `TestNoAnswerCarriesTheAuthoritysKeyOrTheSealKey` |
| Each read of a provider's key is audited, or is not answered | `TestEveryRequestForAnUpstreamsKeyIsAudited`, `TestAKeyWhoseReadCannotBeRecordedIsNotAnswered` |
| A caller nobody knows is refused by a gateway in another process too | `TestAGatewayApartRefusesWhomNobodyKnows` |
| A gateway and a service in processes of their own do their work, and a silent admin server refuses nobody | `TestAGatewayInAProcessOfItsOwn` |
| The credentials file of an identity in a process is a super administrator's | `TestAProcessIdentitysFileIsASuperAdministrators` |
| A call between two processes keeps section 13 | the tests of `installation/client_test.go` |
| A token made for one service is refused by every route of the admin server but the caller's step-up | `TestATokenForOneServiceIsRefusedByTheAdminServer` |
| It is the caller's own, ends with the token it came from, and is exchanged for no other | `TestATokenForOneServiceIsTheCallersOwn`, `TestARevocationEndsTheTokensForServices` |
| It is signed under the lock the user records are written under, and a revocation takes its time under that lock: none made once a revocation has begun is good | `TestNoTokenMadeOnceARevocationHasBegunIsGood` |
| A service takes those made for it alone, whatever wrapper a route has | `TestATokenIsTakenAtItsOwnServiceAlone`, `TestTheGatewayTakesTheTokensMadeForItAlone` |
| A person's whole token is refused only where the host says so, and with no 401 | `TestAUsersWholeTokenIsRefusedOnlyWhereBoundOnesAreRequired` |
| Made-up API keys keep neither a valid one nor a token waiting for good | `TestMadeUpAPIKeysKeepNoValidOneOut`, `TestMadeUpAPIKeysAreAskedAFewAtATime` |
| An API key that names services is refused at every other, the admin server and a gateway included | `TestAKeyThatNamesServicesIsGoodAtThoseAlone`, `TestAnAPIKeyIsTakenAtTheServicesItNames`, `TestTheGatewayTakesTheAPIKeysThatNameIt` |
| An agent sends a service with an audience the token made for it, and without one nothing | `TestAServiceWithAnAudienceIsSentATokenMadeForIt`, `TestTheAgentTakesNoAnswerThatIsNoTokenForTheService` |
| A bearer file kept for one service holds a token good there alone, and is not there without one | `TestABearerFileForOneServiceHoldsATokenGoodThereAlone`, `TestABearerFileIsNeverTheAgentsOwnToken` |
| `agent api` sends a service the token made for it, and the agent's own only where the admin server makes none | `TestAPISendsAServiceATokenMadeForIt` |
| An MCP client that acts as the agent is given no token, and the endpoint one for it alone | `TestAnMCPClientActsAsTheAgentAndIsGivenNoToken` |
| The clock of an agent's host, ahead or set back, or the host asleep, keeps no token from it and none for too long | `TestTheClockOfAnAgentsHostIsItsOwn` |
| The keys of one address wait behind each other | `TestTheKeysOfOneAddressWaitBehindEachOther`, `TestTheAddressAQuestionCountsUnder` |
| A process sends on nothing but what it asked for | `TestAnAnswerThatIsNoTokenForTheServiceIsNone`, `TestTheProxySendsAServiceApartATokenForIt` |
| A console sends a person's whole token to no address that the endpoint map read on that page does not give as the core's | `ui/src/session/serviceTokens.spec.ts` |
| A page that stays open asks for a token for a service that moved before its next request, once it is back in view or some minutes later | `ui/src/session/serviceTokens.spec.ts` (`a page that stays open`) |
| The gateway's usage records count under their callers, everyone else's under the sender | `TestTheGatewaysRecordsCountUnderTheirCallers` |
| The gateway's instance name, and one the host reserves, is its holder's alone, over the route and over NATS | `TestAnInstanceTheHostGaveIsItsHoldersAlone`, `TestTheGatewaysNameIsNobodysUntilTheHostHasNamedItsProcesses` |
| A session is listed under whom the summary counts it | `TestTheSessionsAreCountedUnderWhomTheSummaryCountsThem` |
| No user and no agent is made in an account the host keeps for its services, and it is not deleted | `TestAHostAccountIsTheHostsServicesAlone` |
| Nothing of the admin server listens in such an account: no collector, and not its API over NATS | `TestNothingOfTheAdminServerListensInAHostAccount` |
| An account of the same name that somebody else has does not become the host's | `TestAHostAccountIsNobodyElsesOfItsName` |
| An account the platform or its host finds by a name stays the one it was, and no second one of the name is made | `TestAnAccountFoundByItsNameStaysTheOneItWas`, `TestNoSecondAccountOfAReservedName` |
| A start with two accounts of such a name takes the first | `TestAStartWithTwoSystemAccountsTakesTheFirst`, `TestAHubWithTwoNodesAccountsKeepsItsNodes` |
| A process beside the admin server does not link it | `TestTheClientLinksNoAdminServer` |
