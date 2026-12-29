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
| [14](#14-rules-and-their-tests) | The rules and the tests that hold them |

## 1. Capabilities

A capability is a named right of a service identity on the routes of the
admin server and of the services that ask it. A person has roles, an
agent has grants, a service process has capabilities.

| Name | What it opens |
|---|---|
| `identities.resolve` | `POST /api/v1/identities/resolve` |
| `agents.manage` | `PUT` and `DELETE /api/v1/managed-agents/{account}/{name}`, `GET /api/v1/managed-agents` over every account, and the gateway's managed grants |
| `gateway.keys` | `GET` and `PUT /api/v1/ai/upstream-keys/{name}` |
| `gateway.read` | The gateway's `GET /api/v1/gateway/upstreams`, `/aliases` and `/spend`, whole |

Give each identity the ones its work needs and no more. `agents.manage` is
the widest: who applies a managed agent decides its NATS permissions and
which secrets of its account it reads. `gateway.keys` reads providers' keys.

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
account's administrator for an identity the host named in a process, and
the file is for super administrators alone. A service keeps its key when it
is first named in a process. One whose file was given out before then is
deleted first, which makes a new key at the host's next start.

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
    // usage subjects are added (user.ServiceFilePermissions). Nil gets
    // that function's defaults. Never the whole account.
    Permissions *user.NATSPermissions
}

// SetServiceProcesses replaces the set, and makes the identity of each
// service that has none, so that its public key is known before its
// process first starts. Called by the host once the admin server is
// ready, at every start. An error names the process and what is wrong
// with it; the set before stands.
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

An identity is in one process alone. One that is in no process of the set
can neither pair, sign in nor renew: 401. Its report is a 403. Until the
host has named a set after a start, nothing can be said of either: 503 with
`Retry-After`, so that a process does not take a restart of the host for the
loss of its identity.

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
`{"error": "pairing token not valid"}`, the same for all.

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
again after the host's next start.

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
three questions:

```json
{"account_id": "A...", "public_keys": ["U...", "U..."]}
{"api_key": "bbk_..."}
{"account_id": "A...", "services": ["search_server"]}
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
- `kind` is `user`, `agent` or `service`. `key_id` and `read_only` are the
  API key's and set for that question alone.
- At most 100 keys or names a request, else 400. A body is at most
  32 KiB.
- A caller that asks for many API keys nobody has is answered 429 with
  `Retry-After`.
- Never in the answer: a seed, a token, claims, a password, an activity,
  a preference, a list of what the caller did not name.
- A service checks a JWT's signature itself, against the account that
  issued it, and asks by the public key it names. The token stays where
  it is. An API key can only be told by the admin server, so it is sent,
  in the body, over TLS; it is in no path, query or log line.
- `last_used_at` of an API key is written as in process.
- The log has no line per request; one a minute with counts per caller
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
func (i *Identities) HasCapability(accountID, publicKey, capability string) (bool, error)
func (i *Identities) IdentitiesByPublicKey(accountID string, keys []string) (map[string]client.IdentityName, error)
func (i *Identities) GetAccountByID(id string) (user.Account, error)
func (i *Identities) Services(accountID string, names []string) (map[string]string, error) // name to public key, never cached
func (i *Identities) Available() bool // the last request was answered
```

`GetUserByPublicKey` answers what the store does: a user, or an agent or a
service folded into a `user.User` without an e-mail, or an empty user when
nobody has the key. Seeds and claims are empty.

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
// time up to 30 s. A file that is not there yet is a try that failed.
func Join(ctx context.Context, o JoinOptions) (*client.ServiceConfiguration, error)

// Pair spends a token and writes the file (0600, atomically).
func Pair(ctx context.Context, token, hostname, file string, c *http.Client) (*client.ServiceConfiguration, error)

// Session is a service's renewed credentials in a process without the
// admin server: the methods of admin.ServiceSession.
type Session struct{ /* ... */ }

type SessionOptions struct {
    AdminURL    string
    Client      *http.Client
    Credentials client.ServiceCredentials
    // Renewed, when set, is given each new JWT, to be written back.
    Renewed func(service, accountID, jwt string, expires time.Time)
    // Refused, when set, is called once when a renewal is answered 401.
    Refused func(service string)
    Log     *logger.Logger
}
func NewSession(o SessionOptions) *Session
func (s *Session) Credentials() user.Credentials
func (s *Session) Token() (string, error)
func (s *Session) Attach(mc *messenger.Client)
func (s *Session) Close()
```

It renews at half the lifetime, a failure again every minute, and at once
when it is opened on a JWT past half its life or expired.

## 7. A process's report

`POST /api/v1/services/me/status`, the bearer of any identity of a
process: `{"version": "...", "product": {...}}`, at most 64 KiB, else 413.
The process is the one the identity belongs to; a body cannot name
another. 200 `{"product": <the host's answer>}`, at most 256 KiB. Any
other caller gets 403.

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
    Every    time.Duration                        // 15 s when zero
    Collect  func() json.RawMessage               // the product's report
    Answered func(answer json.RawMessage, at time.Time)
    Log      *logger.Logger
}
func NewReporter(o ReporterOptions) *Reporter
func (r *Reporter) Run(ctx context.Context)
func (r *Reporter) Nudge() // report within a second; never blocks
```

## 8. Managed agents and grants from another process

Capability `agents.manage`.

| Route | Body and answer |
|---|---|
| `PUT /api/v1/managed-agents/{account}/{name}` | A `ManagedAgent` without `account_id` and `name` (sent, they must match). 200 with the `ManagedAgentState`. It is `ApplyManagedAgent`. 400 for a value refused, 404 for no such account, 409 when an unmanaged agent has the name. A body is at most 128 KiB |
| `DELETE /api/v1/managed-agents/{account}/{name}` | 200 `{"name", "deleted"}`; `deleted` false when there was none. 409 for an agent that is not managed |
| `GET /api/v1/managed-agents` | For a holder every account's, whole and unpaged: `limit` and `offset` are a 400. `?sections=false` leaves `config` out and keeps `config_version` and `config_generation` |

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

```go
// AgentBySignIn is the managed agent whose SignIn is subject. known is
// false while some managed kubernetes agent was stored without one: whose
// an unmatched subject is cannot be said then, and the verifier answers
// ErrSignInUnavailable and no refusal.
func (adminServer *AdminServer) AgentBySignIn(subject string) (accountID, name string, known bool, err error)
```

The gateway, capability `agents.manage`:

| Route | Body and answer |
|---|---|
| `PUT /api/v1/gateway/managed-grants/{identity}` | `{"aliases": [...], "budget": {...} or null, "managed_by": "..."}`. 200 with the grant. It is `PutManagedGrant`. 400 for an alias or a budget refused, 409 for an administrator's grant |
| `DELETE /api/v1/gateway/managed-grants/{identity}` | 200 `{"identity", "deleted"}`. 409 for an administrator's grant |

```go
// package installation
func NewAgents(o ClientOptions) *Agents // ApplyManagedAgent, DeleteManagedAgent, ManagedAgentStates, AccountExists
// package gateway
func NewRemoteGrants(o RemoteOptions) *RemoteGrants // PutManagedGrant, DeleteManagedGrant
```

with the signatures of `AdminServer` and `gateway.Server`. An answer
that is not 200 is an error: the sentinel of the status
(`client.ErrAgentNameTaken`, `client.ErrAgentNotManaged`,
`gateway.ErrNotManaged`) or one that wraps `installation.ErrUnavailable`.
`ClientOptions` is `{BaseURL string; Token func() (string, error); Account
string; Client *http.Client}`, and `gateway.RemoteOptions` is the same type.
`AccountExists`
answers true when it could not be asked: the apply that follows says why.

## 9. A provider's key

Capability `gateway.keys`. They reach the credentials of resource type
`ai_upstream` of the admin account, and nothing else of the vault.

| Route | Body and answer |
|---|---|
| `GET /api/v1/ai/upstream-keys/{name}` | 200 `{"name", "key", "expires_at"}` with `Cache-Control: no-store`; `expires_at` for a key that was minted (OIDC), else left out. 404 `{"error": "no key"}`, 409 `{"error": "not an upstream key"}` |
| `PUT /api/v1/ai/upstream-keys/{name}` | `{"key": "..."}`: `GatewayKeyVault.Import`. 204; 409 as above |

Each request is one record of the vault's audit and one log line
(`upstream key`: `caller`, `credential`, `action` `read` or `import`,
`outcome`): never the key. There is no list of names and no list of
values. The key that seals the vault, a sealed value and a refresh token
are in no answer. Like `getSecretValue`, both operations are marked
`x-ai-read-only: false` in the document, so that no assistant and no API
page runs the read as one.

```go
// package gateway
// NewRemoteKeys is a KeyVault over those routes.
func NewRemoteKeys(o RemoteKeysOptions) *RemoteKeys // RemoteOptions and Now
```

It keeps a key in memory for 60 s and never longer than a minute before
its `expires_at`. When the admin server does not answer, a key in hand is
used until it is 15 minutes old; then, and for a key it never had, `Key`
answers an error that wraps `ErrKeysUnavailable`, and the call is 503
with `Retry-After: 5`. An answer that there is no key, or of another
kind, empties the entry at once. A key entered in the console is used
within 60 s; in the process that hosts the admin server at once, as
before.

## 10. Usage records with an answer

`POST /api/v1/ai/usage/records`, any machine's own bearer: `{"subject":
"sys.ai.usage.{instance}.{public key}", "data": {...}}`, what a recorder
publishes on NATS. 204 once it is stored, or was before: a record's id is
stored once. The checks are the collector's: the last token must be the
caller's key; a record refused for what it is is 400 and not worth a
second try; over the rate is 429 with `Retry-After`; one that
cannot be taken now is 409, or 503 without a usage store, and is sent again.

```go
// package installation
// NewUsage is a usage.Publisher over that route. An error keeps the
// record in the recorder's outbox, which sends it again; a 400 is logged
// once and is no error.
func NewUsage(o ClientOptions, publicKey string) *Usage
```

## 11. The step-up

The authenticator code that opens, for a while, what a product asks it
for. It lives with the admin server when several processes ask.

```go
// package admin
type StepUpOptions struct {
    Required bool          // false: nothing asks, and State says so
    Window   time.Duration // 1 minute to 24 hours
}
// EnableStepUp turns the two routes on; without it they answer 404.
func (adminServer *AdminServer) EnableStepUp(o StepUpOptions) error
func (adminServer *AdminServer) StepUpState(accountID, userID string) (client.StepUpState, error)
func (adminServer *AdminServer) OpenStepUp(accountID, userID, code string) (client.StepUpState, error)
```

| Route | Body and answer |
|---|---|
| `GET /api/v1/users/me/step-up` | 200 `{"required", "enrolled", "until"}`; `until` left out while it is shut |
| `POST /api/v1/users/me/step-up` | `{"code"}`. 200 with the state. 403 `{"error", "reason": "not_enrolled"}` or `"invalid"`, 429 with reason `rate_limited`, 400 without a code. With `required` false the code is not looked at |

Both take the user's own sign-in (`BearerSession`): no API key, no
service, no agent, and no field that names a user. A service that asks
for a person forwards that person's bearer. What is open is in memory, by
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
  answers 503 with `Retry-After: 5`.
- **A refusal of the process itself** is `*RefusedError` for a 401 or 403 to
  the process's own token. It wraps `ErrUnavailable` too: it is about this
  process, and never reaches a person as a 401, which would end their
  session. A 401 or 403 to a person's bearer is an answer.
- **A value is one segment of a path.** `Vars` are escaped, and an empty one,
  `.` and `..` are an error before any request.
- **Errors name the method and the path as written**, never a value, a URL, a
  query, a body or a token. A client writes one line when the other side
  stops answering and one when it answers again, not one per call.

## 14. Rules and their tests

| Rule | Test |
|---|---|
| A route that names a capability lets its holders through and nobody else | `TestRequireCapability` (`admin`, every kind of caller), `TestRequireCapabilityAsksTheLookup` (`admin/client`), `TestTheGatewaysCapabilities` (`ai/gateway`) |
| A capability opens the routes that name it and no other. The list is `capabilityRoutes` in the test: a route added to it is a decision | `TestACapabilityOpensItsRoutesAlone` |
| No route, record or token gives one | `TestNoRouteGivesACapability` |
| Only a service on record holds one | `TestOnlyAServiceHoldsACapability` |
| `UserToken` is the host's method and no route: no answer carries another user's token | `TestNoRouteAnswersATokenForAnother` |
| What cannot be told now is a 503, never a 401 or a 403 | `TestRequireCapabilityAsksTheLookup`, `TestAnIdentityStoreThatIsAwayIsNoRefusal` |
| The credentials file of an identity in a process is a super administrator's | `TestAProcessIdentitysFileIsASuperAdministrators` |
| A call between two processes keeps section 13 | the tests of `installation/client_test.go` |
| A process beside the admin server does not link it | `TestTheClientLinksNoAdminServer` |
