# platform Developer Guide

The Black Box Systems control plane (admin server + Vue admin SPA) and the
platform packages its services are built on. Full API
reference and integration recipes: `docs/DEVELOPER.md`. Read it before
wiring a new service or changing any exported surface.

## Rules

- No emojis in code, comments, or docs. No AI-tool attribution in commits.
- **API boundary**: services that only authenticate requests import
  `admin/client` (conventionally aliased `admin`). Only a process that
  HOSTS the admin server imports the root `admin` package (it drags in
  BadgerDB, PKI, OAuth, and the SPA embed). `admin/compat.go` re-exports
  the whole client surface from the root package for legacy imports --
  keep it in sync when adding client symbols.
- **Middleware order is a hard requirement**: `ID.Middleware` on the
  router BEFORE any `auth.Bearer/Basic/Require*` handler wrapper.
  `Bearer` reads the account public key that `ID` put in the context.
- After `Bearer`, `UserIDFromContext` returns the user's NATS public key
  (claims.Subject), NOT the store ID `{accountID}:{email}`. Look users up
  with `GetUserByPublicKey(accountID, publicKey)`.
- `RequireSuperAdmin`, `RequireRole` and `RequireAdmin` let through users
  on record only, meaning a record found with `GetUserByPublicKey` that
  has an e-mail address. `RequireSuperAdmin` takes a user of the ADMIN
  account with the administrator role (`Auth.IsSuperAdmin`,
  `AdminServer.superAdministrator`: the one rule, never the account
  alone); the other two take a super administrator or a user with the
  role in its own account. Agents and services never pass, whatever
  their roles or account; their bearer-only routes (`agents/me/*`,
  `agents/renew`, `secrets/{name}/value`, own `apitokens`, `roles`) use
  `Bearer`. The wrappers need an `IdentityStore` (AuthConfig.Store, or
  `SetStore` later); without one every caller gets 403. `*admin.Store`
  satisfies the interface.
- A capability (`docs/INSTALLATION.md`, `admin/capabilities.go`,
  `admin/client/capability.go`) is what the host gave a service identity,
  such as `agents.manage`: the one way a machine passes a gate that is not
  a grant. It opens the routes that name it (`RequireCapability`, or
  `HasCapability` in a handler that lets people in too) and nothing else.
  The set is in memory alone, keyed by account and public key.
  `SetServiceProcesses`, the host's method, is its one way in: never write a
  capability to the store or into a token, and never add a route that sets
  one. No agent, no user, no API key and no gateway key has one, whoever
  holds it. A new route that names one goes into `capabilityRoutes`
  (`admin/capabilities_test.go`); a new capability also into
  `admin/ui/src/lib/capabilities.ts`. The store keeps which identities a set
  has ever named (`AdminServer.namedBefore`), and nothing of what they may
  do: until the host has named a set after a start, a capability asked of one
  of them is a 503, and its credentials file is a super administrator's for
  good.
- A bearer may name one service (`aud`, `user.MintBoundToken`; section 15 of
  `docs/INSTALLATION.md`). `Auth` takes it at the service of that name alone
  (`AuthConfig.Audience`), and the admin server at the caller's own step-up
  alone: never add `AlsoFor` to another route of the admin server, and in a
  product only to one that reaches what is the caller's own and nothing else
  (`TestATokenForOneServiceIsRefusedByTheAdminServer`). What one process
  sends another goes through a `client.TokenBinder`, and what an agent sends
  a service with an audience through `agent.Env.ClientFor`. A host that names no
  service has none of it.
- An account the host keeps (`EnsureHostAccount`, `admin/host_accounts.go`)
  takes no user and no agent and is not deleted: a new way to make either, or
  to delete an account, asks `isHostAccount` first
  (`TestAHostAccountIsTheHostsServicesAlone`). Nothing of the admin server
  listens in it: `Collectors.AddAccount` leaves it out, and its API over NATS
  with it (`TestNothingOfTheAdminServerListensInAHostAccount`).
- An account the platform or its host finds by a name (`SYS`, `nodes`,
  `fleet-link`, the admin account, a host's own, what `ServiceCredentials` is
  given) is the one on record for it (`admin/named_accounts.go`): look one up
  with `findNamedAccount` or `Store.GetAccountByName` and never by a scan for
  the name (`TestAnAccountFoundByItsNameStaysTheOneItWas`,
  `TestAHostAccountIsNobodyElsesOfItsName`). An account a person asks for is
  made with `newPersonsAccount`, which refuses those names
  (`TestNoSecondAccountOfAReservedName`). A new name of the platform's goes
  into `platformAccountNames`.
- A usage record counts under the account and the key it came from, whatever
  it says of itself. The one exception is the holder of `gateway.keys` at
  `POST /api/v1/ai/usage/records`, whose records count under the callers they
  name (`collectFrom`, `TestTheGatewaysRecordsCountUnderTheirCallers`); never
  widen it to another capability or to what arrives over NATS. `Sessions`
  names a caller as the summary does
  (`TestTheSessionsAreCountedUnderWhomTheSummaryCountsThem`).
- What a gateway's caller names (`on_behalf`) is paid from a share of that
  caller's, wherever the gateway runs (`usageCombo.payer`,
  `TestACallerOfAGatewayApartFillsItsOwnShareAlone`).
- The usage instance `gateway` is the holder's of `gateway.keys` once the host
  has named one, and a name a host reserves (`ReserveInstanceFor`) its
  holder's: `mayReport` is the one place that says who reports under a name,
  for the route and for NATS alike
  (`TestAnInstanceTheHostGaveIsItsHoldersAlone`). A new way for a record to
  arrive goes through `collect`.
- Every route of a service process has its line in `serviceRoutes` or
  `openServiceRoutes` (`admin/service_routes_test.go`), with the callers it
  lets in, at a host that named its processes and at one that never did. One
  that answers a process's credentials or a provider's key refuses NATS.
- What cannot be told now is no refusal. A lookup of an identity, a key or a
  capability whose error wraps `client.ErrIdentitiesUnavailable` is a 503
  with `Retry-After`, never a 401 (a browser signs its user out on one) and
  never a pass.
- A process beside the admin server imports `installation`, never the root
  `admin` package. Its calls to another process go through
  `installation.Send` (HTTPS alone, no redirect, bounded, silence is
  `ErrUnavailable`, no error quotes a URL or a value).
- A viewer (`user.ReadOnly`: the `viewer` role and neither `user` nor
  `administrator`) reads only: `Auth.Bearer` answers 403 `read only` to
  its requests that are not GET, HEAD or OPTIONS, by the record's roles at
  the request (the token's tags without `Identities`). A route a viewer
  may call whatever its method (its own sign-in and profile, a read that
  takes a body, a conversation whose tools go through checked routes) is
  registered with `Auth.BearerViewer`, and in the admin named in
  `viewerMay` (`admin/viewer_routes_test.go`) with its reason. Every
  admin route also has its line in `admin/ui/src/lib/adminOperations.json`
  (`TestTheConsolesOperationsTable` compares it with the router). A GET
  handler writes nothing a viewer should not write. Roles are for people:
  never add a role for a machine; give a service or an agent permissions
  and grants.
- An API key (`bbk_`, `admin/apikeys.go`, `admin/client/apikey.go`) is
  its identity with limits the wrappers keep: never an administrator
  (`IsSuperAdmin`, `RequireAdmin`, `RequireSuperAdmin`, `idCaller.Admin`,
  the gateway's `Caller.Admin`), and refused where a sign-in is required.
  A route on the caller's own sign-in or profile, and every route that
  lists, makes or revokes keys, is registered with `Auth.BearerSession`,
  never `BearerViewer`. A new administrator check that reads roles from the
  store asks `APIKeyFromContext` first. A person's key is their own; a
  program's key belongs to a service identity, made by an administrator.
  Only the SHA-256 of a secret is stored, and neither the secret nor the
  hash reaches a log, an error or a list: a caller's own word that is
  logged (a name, an account, a path) goes through `logger.RedactKeys`,
  which `LoggablePath` applies to every request line. A route that answers
  a session's token refuses a key.
- An `Authorization` header is split in one place, `splitAuthorization`
  (`admin/client/auth.go`), the scheme in any case; other code asks
  `client.BearerCredential`.
- Every JWT that leaves the admin's process for a machine has both allow
  lists: an agent's (`user.AgentSessionPermissionsFor`), a service's
  credentials file (`user.ServiceFilePermissions`) and a service process's
  (`user.ServiceProcessPermissions`: the host's lists alone; an empty publish
  list is no default). Never return nil permissions from any, never keep a subject under `_INBOX` but the
  identity's own, and never add `$JS.API.>` or `>` to
  `MachinePublishSubjects`. The one exception is `GET
  /api/v1/servicecredentials/...`, super administrators alone: a service
  session for a process of the installation, unrestricted as in process.
  The route never makes an account: one that does not exist answers 404
  (`admin/servicecredentials_test.go`), and an API key is refused.
  `admin/machine_listening_test.go` holds it on a real server.
- Password sign-in (`Basic`, and the Basic branch of `BasicOrBearer`)
  takes the user from the pair's e-mail alone: for a Basic request the ID
  middleware ignores `X-Blackbox-UserID`, the path and the query. Each
  attempt first takes a token from the client address's bucket (10,
  refilled at 10 a minute); an empty bucket answers 429 `{"error":"too
  many sign-in attempts"}` with `Retry-After`. `LoginFailureLimit` (5)
  failures within `LoginFailureWindow` (15 min) lock the user's password
  sign-in for `LoginLockDuration` (15 min): 403 `{"error":"account
  locked"}` with `Retry-After`, answered before the password is checked.
  The lock ends by itself, and a success clears the count. `POST
  /api/v1/users/{userID}/token` signs only for the signed-in user. Never
  log an attempted user name longer than 254 bytes.
- `server.NewServer` sets `MaxHeaderBytes` (`server.MaxHeaderBytes`, 64
  KiB; 431 above it), `ReadHeaderTimeout` (10 s) and `server.APIHeaders`: `X-Content-Type-Options:
  nosniff` and `Cache-Control: no-store` (a handler may set its own) on
  every answer under `/api/`, `/v1/` and `/mcp`. A console's document and
  bootstrap routes go through `server.ConsoleHeaders(h, origins)`. On HTML
  answers it sets the `ConsolePolicy` Content-Security-Policy (connect-src
  is the console's own origin plus `EndpointOrigins` of the endpoint map)
  and `X-Frame-Options: DENY`. On every answer it sets nosniff and
  `Referrer-Policy: no-referrer`, adds HSTS over TLS, and sets `no-store`
  where the handler set no Cache-Control. The admin wraps its SPA,
  `/serviceendpoints/` and `/branding/`. A product console does the same;
  Brian does it in `uiheaders.go`. CORS answers expose `Retry-After`, so a
  console on another origin reads a sign-in wait.
- Tokens are NATS user JWTs signed by an account nkey. With
  AuthConfig.Identities (a Store sets it) a bearer must also have an
  expiry, an identity on record and an iat not before its
  TokensValidAfter. No record keeps a JWT: mint with UserBase.MintToken; a
  long-lived connection or bearer of a service identity runs on
  AdminServer.NewServiceSession. Every write of a user record goes through
  `Store.UpdateUser` (one lock; `TokensValidAfter` never moves back). A
  token that rests on a user's session or sign-in is signed under the read
  half of that lock, after a look at the record (`signServiceBearer`,
  `signOwnCredentials`, `signSession`). A new way to sign in reads the record
  before it checks who somebody is and ends in `issueSession` or
  `signSession`; a route that answers a token for a password is wrapped in
  `beforePassword` (`TestNoSignInOutlivesThePasswordItWasMadeWith`,
  `TestNoFederatedSignInOutlivesARevocation`,
  `TestNoCredentialsFileOutlivesARevocation`,
  `TestNothingIsSignedWhileARevocationIsStored`). New
  tenants created at runtime reach services via the `tenant.notify.*` NATS
  subjects + `Auth.AddTrustedAccount` / server `AddTrustedAccount`.
- A process that hosts the controller gets its certificates from
  `pki/servicecerts` (`Prepare`, then `Client()` for every NATS client and
  `CAFile()` for the controller): with `security.issue_client_certificate`
  the NATS clients present a certificate issued from the admin's
  intermediate authority, never the `[security]` pair. Products do not
  carry this themselves. An issued key is never written to a file.
- `ui/` is the shared Vue kit, published to npm as
  `@bboxsys/ui` on every `v*` tag (`.github/workflows/release.yml`). The
  session store, login card, and admin API types that product
  SPAs use live THERE, not in `admin/ui`. See `ui/AGENTS.md`.
- The admin SPA (`admin/ui/`, Vue + shadcn + @bboxsys/ui via
  `file:../../ui`) embeds behind build tag `-tags adminui` -- deliberately
  NOT `ui`, because Go build tags are global across modules and a product
  uses `ui` for its own SPA. It is one build for every host and takes its
  name, mark and brand from `GET /branding/`; a host writes those with
  `admin.HostBranding{...}.Metadata()`, which reads `brand-tokens.css`
  from the host's embedded SPA (emitted by the kit's `brandTokens()`
  plugin from the SPA's `src/brand.css`). Never mirror a brand in Go.
- API token secrets never leave the backend: handlers return
  `APITokenView` (`has_token`, no `token`), the store seals `Token` with the
  key in `secrets.key` beside the store, and scope (`user` vs `account`) is
  fixed by the route (`/api/v1/apitokens` vs `/api/v1/accounts/me/apitokens`),
  never read from the body. Backend code that uses a credential reads it
  through `Store.GetAPITokenVisibleTo` or `GetAPITokensByResource`.
- Agent pairing, sign-in and the secrets vault follow
  `docs/AGENT_PAIRING_AND_SECRETS.md` (`admin/managed_agents.go`,
  `pairing.go`, `secrets_vault.go`; DEVELOPER.md section 3). A pairing
  token, a sign-in credential and a secret value never reach a log, an
  error, a list view or an audit record; values are sealed with the
  store's secrets key and read only by granted agents and services, never
  by a person. Managed agents and their grants are written by the host
  (`ApplyManagedAgent`, `gateway.Server.PutManagedGrant`); the routes
  answer 409 `managed by ...` for them. Routes that carry credentials or
  values are tagged `Auth` in `openapi.json`, and every `/api/v1` route is
  documented there (`TestOpenAPIDocumentsRoutes`).
- A member of a fleet follows `docs/FLEET.md` (`fleet/`): it answers pages
  of its log and nothing else, `limit_fields` is applied before an entry
  leaves the process, and nothing in the package stops a product from
  starting. Do not add a call that changes something.
- Nodes follow `docs/NODES.md` (`admin/nodes.go`, `node/`). The host
  turns the hub on with `AdminServer.EnableNodes()` when its controller
  has a leaf port; the `nodes` account never gets JetStream. A node's user
  JWT is derived in `nodeUserClaims` alone: publish `node.{name}.status`,
  `node.{name}.event.>` and `node.{name}.reply.>`, subscribe allow `$LDS.>`
  and `node.{name}.call.>` (an empty allow is everything, any subscribe
  deny silences the link), leaf connections only. A node pairing token,
  a node's seed or JWT and a status body never reach a log or an error.
  No route answers an account's seed (`AccountView`).
- Telegram, TOTP, `AdminServer.UserToken` and `ai.Service.Turn` follow
  `docs/TELEGRAM.md`. `notify/telegram` sends plain text only, checks the
  sender with `Private` (never the chat alone) and never puts the bot
  token in an error. A link code, a TOTP secret or code, and a token from
  `UserToken` never reach a log, an error, a list view or an audit
  record; their routes are tagged `Auth` and never tools. `UserToken` is
  a method for the host, never a route.
- A token that authenticates with OIDC instead of a static bearer keeps
  its mode and settings in metadata tags (`oidc_auth_mode`, `oidc_issuer`,
  ...) and its client secret/password/refresh token as one sealed JSON
  document. Backends get the bearer from `admin.NewAPITokenResolver(store).
  Bearer(ctx, accountID, token)`, which mints and caches through package
  `oidctoken` (provider-neutral, no admin import) and seals rotated refresh
  tokens back. `@bboxsys/ui` owns the matching form and tag helpers
  (`ApiTokenAuthFields`, `readAPITokenAuth`, `withAPITokenAuth`,
  `validateAPITokenAuth`); products add only their resource type, endpoint,
  and extra tags. Keep the two in step; `docs/OIDC_API_TOKENS.md` is the
  reference.
- `server.SPAHandler` serves precompressed .br/.gz, immutable-caches
  `assets/`, and 404s missing asset-extension paths instead of SPA
  fallback (ChunkLoadError guard). `/api` and every path under it is
  never the console's page: an unmatched one answers 404 as JSON, for
  every method. Do not weaken these properties.
- `server.VersionHandler` (`GET /api/v1/version`, also on the admin after
  `SetBuild`) answers the release of the process, unauthenticated and
  never cached. The kit's `VersionLabel` and `recoverFromStaleBuild` rest
  on it and on the 404 for a missing asset: a tab left open across an
  upgrade is told of the new console, and loads it when a page file is
  gone. Put nothing secret in a `Build`.
- `ServerOptions.CertificateFile` + `PrivateKeyFile` serve TLS from files
  through `pki.FilePair`, which polls file content (a Kubernetes Secret
  volume swaps a symlink, so do not watch inodes) and replaces the pair
  only when both files parse and match. Let's Encrypt, then the files,
  then the static PEM bytes. The reload runs from `Serve` until the server
  closes; never start it in `NewServer`, and never log key material. The
  messenger client still takes the PEM bytes.
- `NewAdminServer` type-asserts `Metadata["storeLocation"]` (string) and
  `Metadata["tokenValidMinutes"]` (int) without ok-checks -- omitting
  them panics. See docs/DEVELOPER.md for the full metadata key list.
- `agent/` is the headless agent CLI (`pair` or `register`, then `run`;
  or `run --signin kubernetes`; `secret`, `status`, `api`, `services`,
  `mcp`).
  `docs/AGENT_PAIRING_AND_SECRETS.md` is its contract with the admin.
  Products build their own binary with `agent.Execute(agent.Options{Name,
  ConfigDir, SecretsDir, Run})`; `cmd/agent` is the unbranded build.
  `Options.Run` gets an `agent.Env` with the managed agent's product
  section (`admin.ManagedAgent.Config`, opaque to the platform, read at
  `GET /api/v1/agents/me/config`) and is cancelled and waited for before
  any teardown; with `Options.Live` a changed section reaches it on
  `Env.Sections` instead. The agent keeps the section in `section.json`
  (0600, never logged, naming its agent), runs a product with
  `Options.RunOffline` from it until the hub answers a read, removes it on
  the admin's 401, and reports what is applied (`agent/section.go`,
  `report.go`); `schedule` is the cron parser and runner products use with
  it (no third-party dependency). Keep the agent free of product imports. It never skips TLS verification (system
  roots plus the configuration's CA plus `--ca-file`) and never logs a
  token, seed, key or secret value; `agent/secrets` writes each granted
  secret's version as 0600 files in a directory of its own and swaps the
  `{name}` link to it by a rename. `run --bearer-file` keeps the JWT in a
  file for programs beside the agent, `--bearer-file NAME=FILE` a token
  good at one service alone and never the JWT, and `mcp` gives an MCP
  client none; `status --check` is its probe. The agent
  publishes its logs on `sys.log.agent.{publicKey}` inside its tenant
  account; the admin collects per account (`StartCollectors`), never from
  SYS alone.
- Fatal-on-error paths that exit the process: `controller.NewController`
  (also when `JetStream` is on without `StoreDir`, or a `LeafRemote`
  fails `ValidateLeafRemotes`; call it first to refuse a configuration),
  `messenger.Client.Connect`, `supervisor.Get` on a missing name.
- The embedded NATS server runs with `NoSigs`: the hosting process owns
  SIGINT and SIGTERM and must close the controller itself, as `cmd/admin`
  does. JetStream is off unless `ControllerConfig.JetStream` is set.
- Every account the admin issues carries `user.JetStreamLimits()` except
  SYS (`AccountConfig.NoJetStream`; NATS refuses JetStream there). Each
  admin start signs again any stored account without limits
  (`Store.EnableAccountsJetStream`) and `StartCollectors` pushes those JWTs
  to a running controller on `$SYS.REQ.ACCOUNT.{id}.CLAIMS.UPDATE`
  (`PushAccountClaims`). Re-sign an account through the operator key and
  push it the same way; the URL resolver does not fetch an account again
  once it has loaded it.
- Admin list routes answer the complete sorted array unless the request
  names `limit` or `offset`, which turns the body into an
  `apicontract.Page` plus `items` (`admin/paging.go`, `writeList`). Keep
  new list handlers on it; the console reads the array form, the
  assistant pages.
- The admin serves `GET /api/v1/queue[/{id}]` to super admins by proxying
  the `queue_service` endpoint with the caller's bearer and account
  headers; the Queue page reads that, never the queue port directly.
- Log and usage publishers hand in a `*messenger.Client`, whose
  `PublicKey()` puts them on the per-key subjects
  (`sys.log.{service}.{publicKey}`, `sys.ai.usage.{instance}.{publicKey}`,
  `sys.ai.heartbeat.{instance}.{publicKey}`). The collectors store what
  the hub decides: their own id and time, the arrival account and the
  subject's key as sender, bounded in size and rate. A usage message is
  signed with the key its subject names (`messenger.SenderMsg`, which
  `PublishRaw` calls for `sys.ai.>` and `sys.log.>`) and dropped with reason `sender`
  otherwise (`AIUsageStore.collectMsg`; an agent that has never signed is
  taken without unless the host calls `RequireAgentSignatures`): publish
  usage no other way, and hand no message of NATS to
  `handleAIUsageMessage` past that check
  (`TestAServiceReportsUsageUnderItsOwnKeyAlone`,
  `TestAHostAsksEveryAgentForASignature`). A log line goes through
  `LogStore.collectMsg` in the same way: one signed by another key is dropped,
  and one without a signature is taken only until the identity has signed a line
  to the running admin server, so that earlier versions are collected
  (`TestAServiceLogsUnderItsOwnKeyAlone`,
  `TestLinesOfAVersionThatDoesNotSignAreCollected`); the checks that fail are
  bounded (`TestAFloodOfForgedLinesIsBounded`). A JWT with a publish
  allow list may publish only its own key's subjects
  (`user.OwnPublishSubjects`); a user's JWT without one is denied
  `sys.log.>` and `sys.ai.>` (`user.UserSessionPermissions`), so mint a
  user's JWT with `User.MintToken` or `UserBase.MintUserToken`.
- A user without the administrator role hears its own inbox on NATS
  (`_INBOX.{publicKey}.>`) and the subjects an administrator named for it,
  and publishes on `api.>`, `_INBOX.>` and `$SRV.>`
  (`user.MemberSessionPermissions`). Never add `$JS.API.>` to
  `MemberPublishSubjects`: a stream is read back to the reader's own inbox.
  `admin/member_listening_test.go` holds it on a real server. A sign-in
  that takes the administrator role away ends the earlier sessions
  (`endDemotedSessions`); a new way to change a user's roles does too.
- The access line (`logger.LogRequest`) and natsapi's request line name
  the path alone, never the query, cut to 2 KiB. A handler whose path can
  carry a token calls `logger.LogPath(r, template)` before it answers.
- A line that says why a request is refused starts with
  `Logger.RefusedE(r)`, never with `InfoE()`: past a hundred refused
  requests a minute of one client address their lines are at debug and
  counted (`logger/refused.go`;
  `TestAFloodOfRefusedRequestsWritesABoundedNumberOfLines`,
  `TestTheLinesOfRefusedCallersAreBounded`,
  `TestTheLinesOfRefusedPairingsAreBounded`). The lines of a password's
  check keep `InfoE()`: the sign-in limit bounds them.
- X-Forwarded-For is believed only from `clientip.SetTrustedProxies`;
  never parse it by hand (`admin.getClientIP` calls
  `clientip.FromRequest`).
- `natsapi/` bridges a service's HTTP API over NATS: a request on
  `api.{service}.{METHOD}.{resource}` with `X-Path` becomes an
  `*http.Request` through the service's own router, so REST permissions
  apply unchanged; bodies stream in chunks. Replies and body streams go
  only to `_INBOX.` subjects, drawn fresh per request (`natsapi.NewInbox`),
  and every request carries a fresh `X-Reply-Token` (`natsapi.NewToken`)
  that replies and body pulls echo. A request or reply without the token
  is refused (v0.40.0). A caller that stops reading before `X-End`
  publishes a cancel on `natsapi.CancelSubject(service)`, which ends the
  handler's context; a handler that streams stops on it, and a narrow
  allow list needs the cancel subject beside its methods
  (`user.ReadOnlyAPIPermissions`, `user.AgentSessionPublishSubjects`). A
  GET or HEAD whose answer was lost to a reconnect is sent once more;
  nothing else is. Never give a natsapi caller a
  connection whose inbox prefix is outside `_INBOX`, and never use
  nats.go's `NewInbox` for natsapi. `ServerOptions.NATSAPI` turns
  it on for any `server.Server`; `AdminServer.StartNATSAPI` serves
  `admin_service` on every collector connection. Agents call it with
  their own JWT as the bearer (`agent api`, `natsapi.NewClient`). Never
  add NATS-only handlers for store records: the handlers are the policy.
- Every AI host (admin, product service, host agent, app) goes through
  `ai/instance` (`instance.New`, or `serverhost.New` for a service on
  package `server`); never wire `ai.NewService`
  by hand. Each instance has its own store and index under its `Dir`
  (`{Dir}/ai.db`, `{Dir}/index`; the admin's is `{root}/ai`) and reports
  usage on `sys.ai.usage.{instance}.{publicKey}` (records 30 days
  locally, heartbeat 60 s, outbox retry) to the admin collectors and the
  AI > Usage page. Never write AI
  sessions or notes into `admin.db`. Hosts without the vault use
  `ai.StaticCredentials`.
- `docsite/` serves a product's built Starlight documentation from an
  embedded `fs.FS` behind a session cookie the SPA sets with the user's
  bearer (`POST {prefix}/_session`; a page without one is redirected to
  the SPA's gate route, an asset answers 401) and reads the pages into
  sections with a keyword index; `ai/docsearch` wraps a site as an
  assistant corpus (`{prefix}docs_search`, `{prefix}docs_read`, prompt
  guidance, optional vector generations keyed by embedding profile under
  its own directory, embedded with the corpus's credential, never the
  caller's) handed to `instance.Options.Docs`. The Starlight side
  (`docsSite`, base-link rewriting, theme) and the browser side
  (`openDocsSession`, `DocsGate`) are in `@bboxsys/ui`; the product owns
  content, mount path, access policy and build steps. `docs/DOCSITE.md`
  is the reference.
- `search/bm25` is the keyword index (`docs/DEVELOPER.md` section 15):
  records of an id and weighted fields, positions, websearch-style
  queries, all-terms-first ranking, misspelling expansion. It stays
  product-free: it never knows what a record stands for, and callers
  narrow with `SearchOptions.Filter`. A partition whose statistics must
  not reach other readers is a `Record.Group`, searched with
  `SearchOptions.Groups`: an opaque name, not a scope.
  `docsite` uses it with `bm25.Any` and plain terms; keep that ranking
  unchanged unless the docs search is meant to change.
- `ai/vector` is the vector index (`docs/DEVELOPER.md` section 16):
  `Exact` and `HNSW` behind `Index`, cosine over normalized float32 or
  int8, snapshots carrying the caller's sequence and a checksum. It is
  product-free like `search/bm25`: one index per partition that must
  never mix, a filter for the rest. Load an index with `BeginBulk` when
  the vectors are read one by one, or with `AddBatch` for a batch in
  memory; never `Add` by `Add`. An unchanged vector added again leaves no
  tombstone, and `Save` holds writes only while it copies a piece. A
  snapshot `Load` refuses (`ErrSnapshot`) is rebuilt from the caller's
  records, never repaired. A change to the graph is measured against
  `Exact` (`TestRecallClustered50k`, recall at 10 of 0.95 or more).
- `job/` and `worker/` are the async job bus over NATS: `job.New` +
  `Dispatch` (to `job.request.*`, for a queue relay) or `Enqueue` (straight
  to `job.queue.{service}.{name}`), `worker.New(...).Run(handler)` takes
  jobs in queue group `workers` and reports `job.status.{id}`. `queue/` is
  the optional relay service (`queue.NewQueueServer`): it stores every
  request and latest status in `queue.db` (`Metadata["storeLocation"]`),
  forwards requests to the workers, and serves `GET/POST /api/v1/queue`:
  a caller's own account's jobs, every job to a super administrator
  (`WithAdminAccount`), and a job with no recorded account to a super
  administrator alone. Never answer such a job to anyone else. The relay
  cannot tell who published a request: it holds the body to its subject and
  the account to those the server trusts (`Queue.checkRequest`), and NATS
  permissions decide who may publish `job.>`. Never add a `job.` subject to
  a default allow list.
  All three stay product-free. Tests run against an embedded NATS server
  via `messenger.NewClientFromConn`.
- `jobs/` is the job bus on JetStream (`docs/DEVELOPER.md` 9.1): records in
  the KV bucket `JOBS`, runs on the work-queue stream `JOBS`, approvals as
  `awaiting_approval`; `job/`, `worker/` and `queue/` are deprecated by it.
  A record and a log line never hold a payload, a result, a summary or an
  error's text. A kind with `AtMostOnce` never has its handler called
  twice for a job (`TestAStartedRunIsNeverStartedAgain`): whatever finds
  its record running ends it `interrupted`, and nothing puts it back to
  `queued`. `Ensure` makes the stream and the bucket for a service that
  opens them with `Existing`. The bucket is read through `jobs/bucket.go`
  alone, and nothing it asks may need a right `PublishSubjects` lacks
  (`TestAServiceRunsOnStreamsAnotherMakes`).
- `workqueue/` is the durable form on a JetStream work-queue stream:
  `New` (idempotent stream setup), `Publish` with a message id that
  JetStream deduplicates, `Consume` (ack, backoff, `Permanent`, max
  deliveries, `OnFailed`, in-progress heartbeats, orderly `Stop`) and a
  reconciler that publishes again what the product's `Outstanding` says is
  owed. A stream whose store the server could not make is created again
  for about 1.5 s (`createStream`: the first use of JetStream by an
  account can fail that way). Failure is detected in the consumer, never
  from the advisory, and the durable has no `MaxDeliver`: the server would
  drop a message past it and never tell the consumer
  (`TestALostReportOfAFailureComesBack`). It
  knows subjects, ids and bytes only; handlers must be idempotent. Tests
  use an embedded JetStream server on a `t.TempDir()` store.
  `Config.Existing` opens a stream another process makes, with no create and
  no update. `PublishSubjects` is the whole of what such a client publishes:
  never add a call that makes, changes or deletes a stream, `DIRECT.GET`, or
  a consumer call without the stream's name
  (`TestAClientOnPublishSubjectsChangesNoStream` in `jobs`), since the server
  holds no stream's configuration to the lists of who writes it.
- `ai/` is the assistant (loop, `Service`, providers, tools, rag, memory,
  MCP); `docs/AI.md` is the reference. `ai/...` imports `admin/client`,
  never root `admin`; root `admin` hosts it via `StartAI`, a product via
  `ai.NewService` + `Mount`. The SDKs stay in `ai/anthropic`, `ai/mcp`,
  `ai/rag`. Model providers: `ai/anthropic` (`anthropic`) and `ai/openai`
  (`ollama` and `openai_compat`, the OpenAI chat-completions dialect over
  `net/http`; Ollama, llama-server, vLLM all serve it). An `ollama`
  endpoint is the server root (`ai.OllamaBaseURL`), an `openai_compat`
  endpoint the `/v1` base URL. `ai/instance` registers all three by
  default.
- `ai/agentkit` is one bounded model run for a program with nobody to ask
  (`docs/AI.md` section 22): no tool but those of the `Spec`, no file
  system, no environment, no product's name. `Run`'s error and lines
  never quote the model, the API or a tool. `textsafe` is where text from
  outside is cleaned; a new hiding character goes into its `isHidden`.
- A notional cost (`RunRecord.Notional`) is never added to money spent, in
  no sum, budget, counter or column: totals keep it in `NotionalMicros`.
  A new reader of `Usage.CostMicros` from records checks the flag.
- The admin's usage store may open with another retention each time
  (`admin/ai_usage_retention.go`). Whether an hour is read from the index
  is asked of `usageEpochs.exactFrom`, how long its totals stay on disk of
  `hourEnd`, and of nothing that reads the current retention alone.
- AI history is append-only: `Message.Content` is the provider's native
  JSON and is never edited (models bind reasoning to it). Context pressure
  is the provider's server-side compaction, not trimming; a session is
  bound to its provider and model.
- AI credentials are API tokens with `resource_type` `ai_model`,
  `ai_embedding`, `ai_rerank`, `mcp_server`, or `ai_upstream` (a model
  gateway upstream's key) and `ai_*` tags (plus
  `mcp_trust_read_only`; remote MCP tools are writes without it). The constants live in
  `ai/credential.go` and `ui/src/lib/aiCredential.ts`; change both together.
  A new kind gets an optional resolver interface (`ai.RerankResolver`),
  never a new method on `ai.CredentialResolver`.
- Embeddings go through `rag.NewEmbeddingClient` (`rag.Embedder` is its
  one-text form): batches, unit-length float32 vectors in input order, and
  an asked size that the client cuts and renormalizes when the server
  ignores it. Do not add a second embedding client. The size is an option;
  the client never reads `ai_embedding_dimensions` on its own.
- `ai/rank` holds reciprocal-rank fusion (`Fuse`, k 60) and the reranker
  (`Reranker`, `NewClient` from an `ai_rerank` credential, the Cohere and
  Jina `/rerank` shape). Fuse rankings with it rather than by hand. A
  failed rerank keeps the fused order and never fails a search.
- Errors from an embedding or rerank call carry the status or the kind
  of failure only: never the texts, the answer body, the URL, or the key.
- `ai/gateway` is the model gateway (`docs/DEVELOPER.md` section 18):
  `/v1/embeddings`, `/v1/rerank`, `/v1/models` (also under `/api/v1/`
  for natsapi, service `gateway_server`) in front of `openai_compatible`
  upstreams, plus administrator views under `/api/v1/gateway/`. It stays
  product-free: aliases, upstreams, identities and grants only. Callers
  are platform identities (bearer or `x-api-key`; without the account
  header the account is the token's issuer, still checked as trusted);
  the identity rule (`{accountID}:{email}` for a user, the public key of an
  agent or a service; administrators are users with the role, never
  machines) is Brian's knowledge service's, so change both together. No
  grant is a 403, a hidden alias a 404 like a missing one. The data policy
  (`data_collection`, `zdr`, `providers` as `order`/`only` without
  fallbacks) and fixed `dimensions`/`input_type` are the alias's; a caller
  never loosens them, and fixed dimensions are held with `rag.Shorten`.
  Upstream keys are `ai_upstream` credentials in the gateway's account,
  read per call through `gateway.KeyVault` (`admin.NewGatewayKeyVault`);
  a missing key or credential file never fails the start (503 until
  fixed). An upstream 401/403 answers 502. An upstream whose `base_url`
  is `nats://{service}/api/v1` goes through `natsapi.Transport` on the
  gateway's messenger connection with its `timeout` per message, inside
  the host's `Options.NATSTransport` when it gives one (a host signs
  its requests there); no
  connection or no instance is a 503 `unreachable`. No error, log line or usage
  record carries a text, a query, a document, an upstream answer, a URL
  with its query, or a key. One usage record per call (`ai.RunRecord`
  `Alias`, `Operation`, `Usage.CostMicros` from OpenRouter's
  `usage.cost`, else the alias's prices); a priced chat or messages answer
  carries the same number to the caller as `usage.cost_micros`
  (`withAnswerCost`), and nothing else is added to an answer. A relayed
  stream is metered, and `leaveWatch.past` set, before the event is
  written: a caller may be gone before the write returns
  (`TestACallerGoneWithTheLastContentIsDrained`). The console reaches it only through the admin's proxy
  (`/api/v1/ai/gateway/...`, endpoint kind `model_gateway`), as the Queue
  page reaches the queue. Chat, Anthropic messages, budgets and fallbacks
  are G2: do not add them without their design.
- `ServiceOptions.AllowWrites` approves every non-read-only tool;
  `AllowTools` names the few whose writes stay in the caller's own scope
  (`memory`, `remember`) so memory works with writes off. Never list a
  tool there that reaches tenant records.
- API tools (`ai/apitool`) dispatch a synthetic request through the
  service's own handler with the caller's bearer, as natsapi does. Never
  add a tool-only path to a store. Every instance's tool calls go through
  `apitool.Bounded`: a response over `MaxToolResponseBytes` (32 KiB) is a
  complete 413 problem document naming a compact query (`ToolGuidance`),
  never a truncated list, and an identical failed GET reaches the handler
  at most twice per run. A service without an OpenAPI document derives
  one from its router with `instance.RouteTools` (plus `apicontract`
  documents for its compact queries); the returned filter is its
  `ToolFilter`, so `api_request` stays on the same surface. A generated
  operation refuses a path parameter that is empty, contains `/` or `\`,
  or is `.` or `..`, before any dispatch.
- Service assistants reached through the console: `ai/instance/natshost`
  serves an instance over natsapi with request ids, cancellation and an
  orderly close; `admin.AssistantGateway` (`MountAssistantGateway`,
  `Register`) lists them at `/api/v1/ai/services` and relays the
  conversation routes on a connection inside the caller's account.
  `docs/AI.md` section 17. Products register; they do not patch the
  console or copy the host. With a service registered the gateway also hosts `all`
  (`admin/assistant_all.go`): a coordinator with one read-only `ask_{id}`
  tool per assistant that sends a self-contained question over the relay
  as the caller and returns the specialist's answer with its `session_id`;
  it has no API tools of its own and every specialist keeps its own write
  policy. Instance hosts add non-API tools through
  `instance.Options.Tools`. The kit owns the conversation UI
  (`createAssistantClient`, `AssistantChat`, `AssistantDrawer`,
  `AssistantMarkdown`); the console's Assistant page and a product's
  toolbar drawer are both built from it, never a copy. The admin keeps credential-minting and
  sign-in routes (`aiDeniedRoutes`, `Auth`-tagged operations) out of the
  tools and `admin_api_request`; `/mcp` (`?accountID=`, since MCP clients
  cannot send the account header) serves the same set filtered to
  read-only tools plus `memory` and `remember` unless `ai.allow_writes`.

## Build & test

```
go build ./...
go test ./admin/ ./admin/client/ ./installation/ ./user/ ./controller/ ./server/ ./config/ ./logger/ ./agent/... ./schedule/ ./job/ ./worker/ ./queue/ ./workqueue/ ./natsapi/ ./search/... ./docsite/ ./ai/...
cd ui && npm run typecheck && npm test   # shared Vue kit
cd admin/ui && npm run build        # admin SPA (needed before -tags adminui)
go build -tags adminui ./...        # verify the embed
```

Every package whose tests create users with passwords sets
`user.PasswordHashCost = bcrypt.MinCost` in a TestMain
(`hashcost_test.go`); `user` and `admin` check that the product's cost
is 12. A test fake that captures log lines or usage records through a
publisher has a `PublicKey() string` answering a user public key made
for the run (`capture_keys_test.go`): a publisher without one publishes
nothing.

Local dev needs a repo-local `go.work` (gitignored) that uses `.` and
`../store`; it shadows the shared `~/go/src/github.com/go.work`, whose
vendor tree goes stale and breaks `go run` with "inconsistent vendoring".
Create it with `go work init . ../store` if it is missing.

`./run.sh` runs `cmd/admin` against `~/.config/platform-test/`
(seeded by the idempotent `admin -init` on every run, port 8901, includes a
dev root + intermediate CA for agent registration, and an embedded NATS
controller on 8902, with JetStream in `jetstream/` for profiles seeded
since it was added, and monitoring on 8903 so the Services, Logs, and
Store metrics pages have a source, a queue relay service on 8904 that
feeds the Queue page, and the model gateway on 8905 that feeds the AI >
Gateway page; `controller.embedded = true`, `queue_server.port` and
`gateway_server.port` are what turn them on in a config); `./run-agent.sh`
registers a host agent with it as the default super admin and runs it from
`~/.config/agent-test/`; `cd admin/ui && npm run dev` serves the
SPA on :4400 and proxies the API to it. `ADMIN_PROXY_TARGET_DEV` moves that
proxy to another server; `BBOX_DEV_ENDPOINTS` rewrites the service URLs the
map publishes (it, not the proxy, decides where a SPA signs in). Both come
from `@bboxsys/ui/vite` and work in every consumer SPA -- see
`docs/DEVELOPER.md` section 11.

## Architecture views

`architecture/` is an interactive viewer of how the platform, the UI kit
and `bboxsys/store` work (`architecture/README.md`). It is a static Vue
app of its own, not part of any binary; its model is TypeScript under
`architecture/src/model/` (`platform/`, `ui/`, `store/`).

```
cd architecture && npm install && npm run dev   # http://localhost:4360
cd architecture && npm test                     # the model's cross-references; no host but example.com
cd architecture && npm run build                # type check, build, a page per address
```

- A change to how a part works changes its module there in the same
  change: the element in its area's catalog, the views that name it.
- It names no installation: defaults, `example.com`, what the code does.
- It takes `@bboxsys/ui` from npm, not from `../ui`, so it builds from a
  checkout of `architecture/` alone.

## Commit checks

`.githooks/pre-commit` runs gitleaks on the staged changes. Enable it once
per clone with `git config core.hooksPath .githooks`, and do not bypass it.

## Release

Apache-2.0, public module. Tag `v0.x.y` on main; the tag also publishes
`@bboxsys/ui` at that version to npm (secret `NPM_TOKEN`). Consumers update Go with
`GOWORK=off go get github.com/bboxsys/platform@v0.x.y` and the SPA with
`npm install @bboxsys/ui@^0.x.y`; neither needs a token.
Consumers develop against this checkout through their own repo-local
`go.work`, so no vendor refresh is needed after a bump.
