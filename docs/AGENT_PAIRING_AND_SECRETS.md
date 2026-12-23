# Agent pairing, sign-in and secrets (contract)

The contract for agents that reach the control plane from anywhere, and for
the secrets the admin vault hands them. The Go surface is stubbed in
`admin/managed_agents.go`, `admin/secrets_vault.go`, `ai/gateway/caller.go`
(`Grant.ManagedBy`), `user/agent.go` (`Transport`, the new
`AgentConfiguration` fields), `host/agent.go`, `controller/controller.go`
and `messenger/client.go`. Change this file and the stubs together.

## Identities

- An agent is a platform identity of kind agent (`user.Agent`) in one
  account, with a **name**: a DNS label, unique in its account. Its
  identity is its NATS public key, as today.
- A **managed agent** is defined outside the console (a host such as Brian
  turns a `BrianAgent` resource into one with `ApplyManagedAgent`). It
  carries `managed_by` (free text, for example `BrianAgent brian/reader`),
  a kind (`kubernetes` or `host`), its roles and the names of the secrets
  it may read. The console shows it read-only; the console's and the API's
  writes to it, to its secret grants and to its gateway grant answer 409
  with `{"error": "managed by <managed_by>"}` (the gateway's grant routes
  in the gateway's own error shape, message `managed by <managed_by>`).
- An unmanaged agent is one the console created, or one that paired with a
  token minted for a name no managed agent has.
- Agent user JWTs issued by pairing, sign-in and renewal expire:
  `KubernetesJWTLifetime` (60 minutes) for kind `kubernetes`,
  `HostJWTLifetime` (24 hours) for every other agent. The NATS server
  closes a connection when its JWT expires; the agent renews first.
- Deleting an agent deletes its identity, its secret grants and its
  pairing tokens; the host removes its gateway grant
  (`DeleteManagedGrant`), since the admin does not hold the gateway. Its bearer stops at once (it is no longer in the store); its
  NATS connection ends no later than its JWT's expiry.
- The seed stays on the server for managed agents and is handed over TLS
  at each pairing and sign-in, as `AgentConfiguration` does today; an
  agent on Kubernetes keeps it in memory, a paired host writes its
  configuration file with mode 0600.

## Transports

`AgentConfiguration.Transports` lists the ways to the control plane in the
order the agent tries them. A `Transport` is `{kind, url, server_name,
handshake_first}`:

| kind | url | Notes |
|------|-----|-------|
| `nats` | `tls://host:port` | NATS. With `handshake_first` the client starts TLS before reading INFO (a passthrough route needs the ClientHello first). The client presents its certificate. |
| `websocket` | `wss://host:port` | NATS over WebSocket. No client certificate; the JWT and nkey authenticate. |
| `https` | `https://host:port` | The admin API over HTTPS with the agent's JWT as bearer. Rotations are found by polling `GET /api/v1/agents/me/secrets` every `PollInterval` (60 s). |

The admin fills them from the service endpoint map:

- kind `kubernetes`: `nats` from `controller_service` (no handshake first),
  then `https` from `admin_service`.
- kind `host` and unmanaged agents: `nats` from `agent_nats` (with
  `handshake_first`), `websocket` from `agent_websocket`, `https` from
  `agent_https`; each that is absent is left out. With none of the three,
  `controller_service` and `admin_service` as for kubernetes.

`agent_nats`, `agent_websocket` and `agent_https` are valid kinds of the
service endpoint map.

`AdminURL` is the `https` transport's URL, used for renewal. The CA bundle
(`ca`) is the intermediate's chain plus the server CA, as today; the agent
trusts it together with the system roots, for every transport.

## Pairing

A pairing token lets one host become one agent, once.

- `POST /api/v1/pairing-tokens` (account administrator): `{"agent":
  "<name>", "ttl_minutes": 60}` (default 60, at most 1440) answers 201
  `{"id", "agent", "token", "expires_at", "created_by"}`. `token` is shown
  in this answer only. The agent must not be a managed `kubernetes` agent
  (409).
- `GET /api/v1/pairing-tokens` (account administrator): the tokens not yet
  used or expired, without `token`.
- `DELETE /api/v1/pairing-tokens/{id}` (account administrator):
  `{"id", "deleted"}`.
- The token is `bbp1.` followed by base64url (no padding) of
  `{"u": "<admin https URL>", "a": "<account id>", "s": "<32 random bytes, base64url>"}`.
  `u` is the `agent_https` endpoint, else `admin_service`. The store keeps
  the SHA-256 of `s` only.
- `POST /api/v1/agents/pair` (no bearer; `X-Blackbox-AccountID` is the
  token's `a`): `{"token", "hostname", "host_id"}` answers 200 with the
  `AgentConfiguration` JSON. The token is spent by the first answer. A
  wrong, spent or expired token is 401 `{"error": "pairing token not
  valid"}`, the same for all three. One audit line: account, agent name,
  hostname, outcome; never the token.
- A token for a name no agent has creates an unmanaged agent of kind
  `host`, keyed by `host_id` when it is free. A token for an existing host
  agent (managed, or unmanaged and pairing again) hands that agent, with
  its nkey, its configuration again.
- The certificate that pairing, sign-in, node pairing and registration
  issue (`addAgentTLS`) has extended key usage clientAuth alone (`pki`
  `NewClientCertificate`, v0.40.0): it does not serve TLS for its name.
  Certificates issued before stay valid until they expire.

## Sign-in (Kubernetes)

- `POST /api/v1/agents/signin` (no bearer): `{"kind": "kubernetes",
  "credential": "<projected ServiceAccount token>"}` answers 200 with the
  `AgentConfiguration` JSON, or 401 `{"error": "sign-in refused"}`.
- The admin calls the `SignInVerifier` the host set
  (`SetSignInVerifier`); without one every sign-in is 401. The verifier
  answers the account and the name of a managed agent of kind
  `kubernetes`; the admin issues for that agent. The platform holds no
  Kubernetes code: Brian's verifier calls TokenReview with audience
  `brian`.

## Renewal

- `POST /api/v1/agents/renew` with the agent's JWT as bearer (valid,
  unexpired) answers `{"jwt", "jwt_expires_at"}`. From v0.39.0 the agent
  sends a fresh proof of its seed as the body beside the bearer, over
  HTTPS and over NATS (the JSON of the renewal without a bearer below;
  each request signs its own). From v0.40.0 the admin requires it: the
  bearer must authenticate and name the proof's `public_key`, and the
  proof must be valid and unused; a bearer alone, or a proof of another
  key, is 401 `{"error": "renewal refused"}` (logged reason `proof`). An
  agent built on a platform before v0.39.0 that has an admin URL falls
  back to the proof alone over HTTPS on that 401; one that reaches the
  admin over NATS alone cannot renew, so every agent moves to v0.39.0 or
  later before the hub runs v0.40.0.
  Both forms send `X-Blackbox-AccountID` (the NATS bridge sets it).
- Without a bearer, a paired host whose JWT expired renews with proof of
  its seed: `{"public_key", "at": "<RFC 3339>", "signature": "<base64url
  (no padding) of the nkey signature of renew:{public_key}:{at}>"}` (the
  agent writes `at` with nanoseconds, UTC, so two proofs in one second
  differ; the admin parses RFC 3339 with or without a fraction), with
  `X-Blackbox-AccountID` set, `at` within five minutes of the server's
  clock, each proof accepted once. Kind `kubernetes` agents never renew,
  by bearer or by proof (logged reason `kind`); they sign in again.
- A `host.Agent` started from a configuration that carries
  `jwt_expires_at` renews itself from v0.40.0, at half of its remaining
  lifetime, with its bearer and `host.RenewProof` (the proof the `agent`
  package also sends).
- Pairing, sign-in, renewal, every secret read and every read of the
  product section (`GET /api/v1/agents/me/config`) set the agent's
  `last_seen`.

## Secrets

A secret belongs to one account: a name (a DNS label), a description, and
versions. A version holds one to 16 named values (key
`[a-z0-9][a-z0-9_.-]{0,62}`, value at most 64 KiB), sealed with the
store's secrets key. Values are written and never shown again to a
person; only a granted identity reads them.

Account administrators of the secret's account (a super administrator for
any, naming it with `?account_id=`, which an account administrator cannot
use). An administrator is a user with the administrator role; agents and
services never are:

- `GET /api/v1/secrets`: `[SecretView]`.
- `GET /api/v1/secrets/{name}`: `SecretView`.
- `PUT /api/v1/secrets/{name}`: `{"description"?, "values"?: {key:
  value}}`. With `values` it writes a new version (the first is 1) and
  publishes the rotation notice. Answers `SecretView`.
- `DELETE /api/v1/secrets/{name}`: `{"name", "deleted"}`; its grants and
  versions go, its audit stays until it ages out.
- `PUT /api/v1/secrets/{name}/grants/{identity}`, `DELETE` the same:
  grant or revoke one identity (the public key of an agent or a service
  of the account; a person is 400, so no person ever reads a value). The
  body, `{}` or none, is ignored; both answer `SecretView`. A managed
  agent or a managed grant is 409.
- `GET /api/v1/secrets/{name}/audit?limit=100`: `[AuditRecord]`, newest
  first.

`SecretView`: `{"name", "description", "keys": [..], "version",
"versions": [{"version", "created_at", "created_by", "readable_until"?}],
"grants": [{"identity", "name", "managed_by"?}], "updated_at",
"updated_by"}`. `readable_until` is set on an earlier version while its
overlap lasts.

Granted identities:

- `GET /api/v1/secrets/{name}/value?version=N`: `{"name", "version",
  "values": {key: value}, "created_at"}`. Without `version` the current
  one; an earlier version only while its overlap lasts (else 404). An
  identity without a grant, and a secret that does not exist, are both
  404 `{"error": "secret not found"}`.
- `GET /api/v1/agents/me/secrets`: `[{"name", "version"}]`, the secrets the
  caller (any identity on record) is granted and their current versions (missing ones left out).
  Not audited.

Rotation: a new version keeps the previous one readable for the overlap
(`SetSecretOverlap`, 24 hours by default) and publishes
`secrets.rotated.{name}` in the secret's account, payload `{"name",
"version"}`, never a value. Agent JWTs issued here allow subscribe on
`secrets.rotated.>` and the agent's own inbox `_INBOX.{key}.>` (never a
wider one, `user.AgentSessionPermissionsFor`) and publish on
`api.admin_service.GET.agents`, `api.admin_service.POST.agents` and
`api.admin_service.GET.secrets` (the subjects of the agent's own routes; a
subject carries only the first path segment, so GET and POST
/api/v1/agents are reachable too and the wrappers refuse them).

Audit: one `AuditRecord` per value read, write, grant, revoke and delete:
`{"at", "identity", "identity_name", "action": "read|write|grant|revoke|delete",
"secret", "version", "transport": "nats|https|local", "outcome": "ok|denied|not_found"}`.
`local` is `ImportSecret`. A read without a grant is `denied`, a refused
management write `denied` in the caller's account. Kept 90 days in the
admin store. Never a value.

Import: `ImportSecret` writes a new version only when the values differ
from the current version's, as `import:<source>`. A host calls it at start
for values that arrive as files.

Every secret route is under `/api/v1/`, so the NATS bridge serves it as
`api.admin_service.{METHOD}.{resource}` in each account.

## Managed agents in the console

`GET /api/v1/managed-agents` (account administrator; a super
administrator sees every account): `[{"name", "account_id", "managed_by",
"kind", "roles", "secrets", "missing_secrets", "public_key", "paired",
"last_seen"}]`.

`GET /api/v1/agents` and `GET /api/v1/services` are open to account
administrators for their own account's identities (the grant picker);
super administrators are unchanged. An agent there carries `name`,
`kind`, `managed_by` and `last_seen`.

## Gateway

`gateway.Grant` gains `managed_by`. `Server.PutManagedGrant` and
`Server.DeleteManagedGrant` write and remove one; `PUT` and `DELETE
/api/v1/gateway/grants/{identity}` answer 409 for a managed grant.

## NATS from outside

`controller.ControllerConfig` gains:

- `HandshakeFirst`: the server waits for the client's TLS first and falls
  back to sending INFO after `HandshakeFirstFallback` (300 ms by default),
  so clients inside that do not start with TLS still connect.
- `ExternalCertPEM`, `ExternalKeyPEM`: a second server pair, presented to a
  client whose SNI matches one of its names (a passthrough route's host).
  The service pair stays the default.
- `WebsocketPort`: when set, NATS over WebSocket on that port with
  `CertFile` and `KeyFile` (and the external pair by SNI, as above), no
  client certificate.

`messenger.ClientOptions` gains `HandshakeFirst`, `ServerName` and
`SystemRoots` (add the system roots to `CA`); `Certificate` and
`PrivateKey` may be empty (a `wss://` URL needs none). `messenger.Dial`
connects once and answers the error, for a caller that chooses among
transports; `Client.SetJWT` replaces the JWT presented at the next
connect, and `Client.Reconnect` moves the connection to it before the
old one expires.

## The agent

`agent` gains, beside `register`, `run` and `api`:

- `pair TOKEN [--ca-file F]`: pairs and writes the configuration (0600).
- `run [--signin kubernetes --admin-url URL --token-file F --ca-file F]`:
  with `--signin` it signs in at start and again before each expiry,
  keeping the configuration in memory; without, it reads the paired
  configuration and renews before expiry, writing it back. It connects
  over the transports in order, falls back to the next after three failed
  attempts, and tries the first again every five minutes. The secrets
  client fetches every granted secret, writes
  `{secrets-dir}/{name}/{key}` (0600, directory 0700, replaced
  atomically) and `{secrets-dir}/{name}/.version`, and follows
  `secrets.rotated.>` on NATS or polls over HTTPS. A secret that leaves the
  granted list loses its directory. The running agent records its
  transport in `{config-dir}/status.json`.
- `secret get NAME [KEY]`: prints one value (the only key when KEY is
  omitted and there is one) from the files, or fetched once when the files
  are absent.
- `secret list`, `status`: names and versions; transport, name, account,
  public key, JWT expiry.

`agent.Options` gains `ConfigDir` and `SecretsDir` defaults per product
(`--config-dir`, `--secrets-dir` override them; the secrets default is
`{config-dir}/secrets`), and the root command `--ca-file`. `register`
verifies the admin server like every other call: system roots plus
`--ca-file`.

### For programs beside the agent (v0.33.0)

A program in the same pod or on the same host, that is not built on this
package, reaches the host's services with the agent's identity:

- `run --bearer-file PATH` writes the identity's current JWT there: the
  JWT alone, no newline, mode 0600, replaced atomically (a temporary file
  in the same directory, then a rename), after each sign-in and renewal.
  A JWT is renewed at 75% of its lifetime, so the file always holds one
  with at least a quarter of its life left. The file is removed when the
  agent stops cleanly. The program reads it at each request and sends it
  as `Authorization: Bearer`.
- The first time after start that the agent holds a JWT, has written the
  bearer file (when set) and every granted secret, its status file gains
  `"ready": true`. `status --check` prints nothing and exits 0 when a
  running agent's status says ready, 1 otherwise: the `startupProbe` of a
  Kubernetes native sidecar, so the pod's other containers start once
  the files are there. "Every granted secret" is a sync that wrote the
  whole granted list, so an agent that reaches no transport is not
  ready; "running" is the status file's `pid` alive, and the agent
  removes a status file left from before at start.
- A dead NATS connection is noticed within a minute (a ping every 20 s,
  two missed close it). After three failed reconnects the agent moves to
  the next transport, as at start, and tries the first again every five
  minutes.
- A secret's keys change together: `{secrets-dir}/{name}` is a symbolic
  link to `{secrets-dir}/.{name}.{version}/`, which holds the keys and
  `.version`. A new version is written in full in its own directory, then
  the link is replaced by a rename and the previous directory removed.
  Readers keep the paths `{secrets-dir}/{name}/{key}`. The link is
  relative (`.{name}.{version}`), so the directory reads the same where
  another container mounts it. A plain `{name}/` directory of the older
  layout is replaced at the first sync, even at the same version; a
  rename cannot put a link over a directory, so the directory steps
  aside first and `{name}` is missing for that moment.

## Products on the agent (v0.34.0)

What a product (Brian's `brian-agent`) needs to run its own work inside
the agent: a configuration section it defines, a hook that runs it on
the agent's connection, a schedule, and NATS permissions it chooses. The
platform never reads the section.

### The product section

- `admin.ManagedAgent` has `Config json.RawMessage`: a JSON object of
  at most 64 KiB (`admin.MaxManagedConfigBytes`), opaque to the
  platform, stored with the agent (`user.Agent.ManagedConfig`) and
  replaced by every apply. Empty or `null` is no section; anything but
  one object is refused with an error that names no value. It is stored
  compacted (`json.Compact`; keys keep their order), so whitespace alone
  is no change. `ManagedAgentState` carries it back, with
  `ConfigVersion` (`admin.ConfigVersion`), the lowercase hex SHA-256 of
  the stored bytes ("" when none).
- `GET /api/v1/agents/me/config` (the agent's bearer; over HTTPS and
  natsapi like `agents/me/secrets`): `{"config": {...} | null,
  "version": "..."}` (`admin.AgentConfigResponse`). Only a managed agent
  has one; any other identity on record gets `{"config": null,
  "version": ""}`. An identity not on record is 401.
- When an apply changes the section of an agent that exists, the admin
  publishes an empty message on `agents.config.{publicKey}`
  (`user.AgentConfigSubject`) in the agent's account, on the account's
  collector connection as the rotation notices are; without one the
  notice is skipped and logged. Creating an agent publishes nothing: no
  agent holds its key yet. The agent's JWT may subscribe to its own
  subject (`user.AgentSessionPermissionsFor` adds
  `agents.config.{its key}` when it restricts subscriptions).
- The agent reads the section after each connection, on that notice, on
  every NATS reconnect (a notice sent while it was down is lost), and
  every five minutes over HTTPS. An admin that answers 404 (older than
  v0.34.0) has no section for it. The configuration file and the status
  file never hold it.

### The run hook

`agent.Options` has `Run func(ctx context.Context, env *agent.Env) error`.
Nil runs nothing. The agent calls it in its own goroutine once a
connection is up and the section was read, and cancels `ctx` (then waits
for `Run` to return) before the connection is torn down, before a
restart for a changed configuration file or identity, and when the
section's version changes, after which it calls `Run` again with the new
section. `Run` returning early with an error is logged and called again
after 30 s while the connection lasts; returning nil is "nothing to do"
and is not called again until one of the events above. A panic in `Run`
is recovered and counts as an error. When the first read of the section
fails, `Run` waits for it and the read is tried again after 30 s. With
no transport at all `Run` is not called.

```go
type Env struct {
    Name       string          // the agent's name ("" for an unnamed agent)
    AccountID  string
    PublicKey  string
    Config     json.RawMessage // the product section; nil when none
    Version    string          // its version
    Transport  string          // "nats", "websocket" or "https"
    NATS       *nats.Conn      // nil over https
    SecretsDir string
    Logger     *logger.Logger
}

// Token is the identity's current JWT (renewals are seen at once).
func (e *Env) Token() string
// Client returns an HTTP client for a service's API and the base its
// request URLs start with. On NATS it is natsapi to {service} (base
// "nats://{service}"); over HTTPS it is httpsBase with the agent's CA
// bundle, or nil and ErrNotOverHTTPS when httpsBase is "". Every request
// it sends carries the agent's bearer and account header.
func (e *Env) Client(service, httpsBase string) (*http.Client, string, error)
// Report records the product's own status under "product" in the status
// file (`status` prints it, `status --json` returns it). v must marshal
// to a JSON object of at most 16 KiB; it never holds a secret.
func (e *Env) Report(v any)
```

- `Client` sets the bearer (the JWT current when each request is sent)
  and `X-Blackbox-AccountID` on every request, over either transport.
  Over HTTPS it trusts the system roots, the configuration's CA bundle
  and `--ca-file`, as the agent's own client does; a trailing `/` of
  `httpsBase` is dropped. The client sets no timeout: bound each request
  with its context. A service name natsapi cannot address is an error.
- `Report` logs and drops a value that does not marshal to one object
  of at most 16 KiB (`agent.MaxReportBytes`). The last report stays in
  the status file until the agent stops; `status` prints it indented
  under a `product` heading.

### Several agents in one run (v0.44.0)

One `run` serves the configuration directory's own agent and one more
per folder of `{config dir}/agents/` (`agent.MembersDirName`), each named
by its folder (a DNS label, `agent.ValidMemberName`). A member is an
agent of its own: its pairing in `{folder}/{name}.json`, its JWT and
renewal, its connection and transports, its secrets in
`{folder}/secrets`, its `status.json`, and a logger of its own whose
lines carry `agent` and are published under the member's key. Each runs
in a goroutine of the process; a member that stops (a panic included)
starts again after 30 s, and the others keep running. The host's own
duties stay with the directory's agent: the PF plan and the
process-wide loggers of `host` and `supervisor` (`host.Agent.StartMember`).

`run` reads the folder at start, on its events and every 10 s:

- A folder with a configuration file is started; one whose
  configuration file or folder is gone is stopped.
- A folder with a `pair-token` file (`agent.PairTokenFileName`, a
  regular file readable by its owner alone) is paired with that token
  first, then started; a running member is stopped before. A token the
  admin refused, or a file others can read, is removed; one that could
  not be sent stays for the next read. `pair.json`
  (`agent.PairResultFileName`) records `outcome` (`paired`, `refused`,
  `failed`), the admin's `status` and `at`, never the token.
- A directory that is not paired runs its members alone; without a
  members folder `run` is what it was.

Whoever may write the members folder may give this host a new agent:
keep it the agent user's alone (mode 0700). `--agent NAME` makes any
command act on a member (`brian-agent --agent NAME status`, `pair`,
`secret get`), and `Env.ConfigDir` and `Env.Member` tell the product's
`Run` which agent it runs for. `agent.Members(dir)` lists the members.
`run --signin kubernetes` serves no members.

### Schedules

Package `schedule`: `Parse(spec string, loc *time.Location)
(Schedule, error)` with `Schedule.Next(after time.Time) time.Time` (the
first instant strictly after `after`, in `loc`; zero when none within
five years). A spec is five cron fields (minute, hour, day of month,
month, day of week; `*`, lists, ranges, steps, names `jan`..`dec` and
`sun`..`sat`, day of week 0 or 7 Sunday; when both day fields are
restricted either matches, as cron does) or `@every DURATION` (at least
one minute, counted from the previous run) or `@hourly`, `@daily`,
`@weekly`. A nil `loc` is UTC. Daylight saving: a local time that does
not exist is skipped; one that occurs twice runs once. `schedule.Run(ctx,
s, fn)` calls `fn` at each `Next`, never two at once: a run that is
still going when the next is due skips that one. Missed runs (the host
asleep, the agent stopped) are not caught up.

- A field is restricted when it does not start with `*`: `*/7` in the
  day of month leaves the day of week alone to decide. `5/10` is 5 to
  the field's end every 10. Names are case-insensitive. A day of month
  that occurs in none of the months (`0 0 30 2 *`) is refused by
  `Parse`.
- A time that occurs twice runs at its first occurrence; `Next` from
  between the two goes on to the next day's.
- `@every` is `after` plus the interval. `Run` counts each run from the
  one before (a late wake-up does not shift the next), unless the one
  after it is already past.
- `Run` reads the wall clock at least once a minute (a monotonic timer
  may not count a host's sleep) and skips a run it finds more than a
  minute late. The first run is the first instant after `Run` is
  called. When `ctx` ends, `Run` waits for a call still going and
  returns; `fn` gets `ctx`.

### Permissions of a managed agent

`admin.ManagedAgent` has `Permissions *user.NATSPermissions`, stored as
the agent's own permissions. Every JWT issued to the agent (pairing,
sign-in, registration, renewal) is written by
`user.AgentSessionPermissionsFor(permissions, publicKey)` and always has
both allow lists (v0.54.0; until v0.53.0 an agent with nil or empty
permissions was unrestricted in its account). A publish allow list that is
missing is `user.MachinePublishSubjects` (`api.>`, `_INBOX.>`, `$SRV.>`,
`sys.metrics.>`), and a subscribe allow list that is missing is the three
subjects below alone. To each list it adds the session's subjects: to
publishing the
admin API subjects of its own routes (`user.AgentSessionPublishSubjects`:
GET agents, POST agents, GET secrets), the baseline every agent uses
(`user.BaselinePublishSubjects`: replies, discovery and metrics) and its
own log and usage subjects (`user.OwnPublishSubjects`, with its logs
under its own name alone: `user.AgentLogSubject`, `sys.log.agent.{key}`,
so it never logs under a service's name); to subscribing the rotation
notices, its own inbox
`_INBOX.{key}.>` and its own `agents.config.{key}`. A subscribe allow
list never keeps `_INBOX.>`: with every inbox an agent could read the
replies sent to every other client of its account. The agent asks for
its replies under `user.AgentInboxPrefix(key)` on every NATS connection
(`messenger.ClientOptions.InboxPrefix`), so an agent older than v0.34.0
cannot use NATS once its JWT is restricted. Deny lists are kept. An apply that changes them
(or the roles) publishes the agent's config notice, and an agent on NATS
renews its JWT on that notice (v0.34.1), so the change reaches it in
seconds; an agent over HTTPS gets it at its next renewal. The admin does
not end a connection. An agent whose record has no subscribe allow list
hears its own subjects alone; an administrator who means every subject
writes `>` in the list.
`user.AgentSessionPermissions(p)` is the same without a key.
