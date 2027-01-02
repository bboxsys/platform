# platform Developer Reference

The API contract and integration recipes for `github.com/bboxsys/platform`
(go 1.26). A typical product imports `admin/client`, `server`, `config`,
`logger`, `messenger`, `job`, `worker`, `queue`, `workqueue`, `supervisor`,
`controller`, `host`, `pki`, `storemetrics`, `logentry`, `letsencrypt`, and root `admin`
only from the command that hosts the admin server; a process that only
serves a SPA needs just `server` for SPAHandler.

Moving a product from an earlier release: [UPGRADING.md](UPGRADING.md).

Contents:
1. [Authenticating a service (admin/client)](#1-authenticating-a-service-adminclient)
2. [The base HTTP server (server)](#2-the-base-http-server-server)
3. [Hosting the admin server (admin)](#3-hosting-the-admin-server-admin)
4. [Identity model (user)](#4-identity-model-user)
5. [Process composition (supervisor, controller, host)](#5-process-composition)
6. [Config (config)](#6-config)
7. [Logging and telemetry (logger, logentry, storemetrics)](#7-logging-and-telemetry)
8. [NATS client (messenger)](#8-nats-client-messenger)
9. [Asynchronous jobs (job, worker, queue, workqueue)](#9-asynchronous-jobs)
10. [PKI and Let's Encrypt (pki, letsencrypt)](#10-pki-and-lets-encrypt)
11. [SPA dev servers (@bboxsys/ui/vite)](#11-spa-dev-servers)
12. [The API over NATS (natsapi)](#12-the-api-over-nats)
13. [AI assistant (ai)](#13-ai-assistant-ai)
14. [Embedded documentation (docsite, ai/docsearch)](#14-embedded-documentation-docsite-aidocsearch)
15. [Keyword search (search/bm25)](#15-keyword-search-searchbm25)
16. [Vector search (ai/vector)](#16-vector-search-aivector)
17. [Gotchas](#17-gotchas)
18. [Model gateway (ai/gateway)](#18-model-gateway-aigateway)
19. [Text from outside (textsafe)](#19-text-from-outside-textsafe)

---

## 1. Authenticating a service (admin/client)

Import as `admin "github.com/bboxsys/platform/admin/client"`. Bearer tokens
are NATS user JWTs signed by an account nkey; `Auth` verifies the
signature, the lifetime and that the issuing account is trusted. With
`AuthConfig.Identities` (an `IdentityLookup`:
`GetUserByPublicKey(accountID, publicKey)`; a `Store` serves as one, and
`SetStore` sets it) every bearer must also carry an expiry, name an
identity of the account on record, and have been issued (`iat`) at or
after that identity's `TokensValidAfter`; otherwise 401 with the usual
body. There is no cache: a deletion or a revoke acts on the next request.
A process without the store takes `installation.Identities`, with the cache
of [INSTALLATION.md](INSTALLATION.md#5-whose-a-credential-is). A lookup whose
error wraps `ErrIdentitiesUnavailable` is answered 503 with `Retry-After`,
never 401.
A service in another process without `Identities` checks signature,
issuer, lifetime and trusted account only, with no callback to the admin
server.

**Wiring (the canonical recipe):**

```go
id := admin.NewID(admin.IDConfig{Logger: s.Logger, BasicAuth: false})
s.Router.Use(id.Middleware)                       // MUST run before auth
s.auth = admin.NewAuth(admin.AuthConfig{
    Logger:          s.Logger,
    BasicAuth:       false,
    TrustedAccounts: s.TrustedAccounts,           // account public keys from admin
    Identities:      s.IdentityStore,             // the admin's Store, or a lookup of it:
})                                                // without one the Require* wrappers answer 403

// routes
s.Router.HandleFunc("/api/v1/things", s.auth.Bearer(s.GetThings)).Methods("GET")
s.Router.HandleFunc("/api/v1/admin/x", s.auth.RequireAdmin(s.adminAccountID, s.AdminX)).Methods("POST")

// handler
accountID := admin.AccountIDFromContext(r.Context())
userID := admin.UserIDFromContext(r.Context())    // NATS public key after Bearer
```

When the process also hosts the admin server, inject the store so tenant
admins (not only the super admin) pass role gates, and learn the admin
account:

```go
mediaServer.SetAdminAccountID(adminServer.AdminAccountID())
mediaServer.SetAuthStore(adminServer.Store())      // calls auth.SetStore
```

**ID middleware resolution** (`NewID(IDConfig{BasicAuth, Store, Logger})`,
`(*ID).Middleware`): accountID from header `X-Blackbox-AccountID` -> mux
var `{accountID}` -> query `?accountID=`; the accountID IS the account
public key. userID from header/var/query, else decoded from the
Authorization credential (Bearer: token subject; Basic with
`BasicAuth:true`: store lookup by email, which can also fill accountID).

**Auth** (`NewAuth(AuthConfig{BasicAuth, Store, Identities, Keys, Capabilities, Logger, TrustedAccounts})`):

```go
func (auth *Auth) Basic(h http.HandlerFunc) http.HandlerFunc
func (auth *Auth) Bearer(h http.HandlerFunc) http.HandlerFunc
func (auth *Auth) BearerViewer(h http.HandlerFunc) http.HandlerFunc     // Bearer without the viewer check
func (auth *Auth) BearerSession(h http.HandlerFunc) http.HandlerFunc    // BearerViewer that refuses an API key
func (auth *Auth) BasicOrBearer(h http.HandlerFunc) http.HandlerFunc
func (auth *Auth) IsSuperAdmin(r *http.Request, adminAccountID string) bool  // after Bearer
func (auth *Auth) RequireSuperAdmin(adminAccountID string, h http.HandlerFunc) http.HandlerFunc
func (auth *Auth) RequireRole(adminAccountID, role string, h http.HandlerFunc) http.HandlerFunc
func (auth *Auth) RequireAdmin(adminAccountID string, h http.HandlerFunc) http.HandlerFunc  // == RequireRole(..., user.RoleAdministrator, ...)
func (auth *Auth) RequireCapability(capability string, h http.HandlerFunc) http.HandlerFunc  // a service that holds it, nobody else
func (auth *Auth) HasCapability(r *http.Request, capability string) (bool, error)  // after Bearer
func (auth *Auth) AddTrustedAccount(id string)
func (auth *Auth) SetStore(st IdentityStore)
func (auth *Auth) IsPublicKeyTrusted(publicKey string) bool
func BearerCredential(header string) string   // the credential of a Bearer header, "" for any other
```

- **The Authorization header.** The scheme is matched whatever its case,
  `Basic` and `Bearer` alike (RFC 9110), and the header is exactly a scheme
  and a credential. Code that needs the bearer itself (to pass it on, to
  tell a key by its prefix) calls `BearerCredential`, as the assistant and
  the model gateway do, and never splits the header again.

- `Bearer`: 401 unless the context account key is trusted, then
  `user.ValidateUserToken(credential, publicKey)`; on success overwrites
  the context userID with `claims.Subject`.
- **A viewer reads only.** A viewer is an identity whose roles hold
  `viewer` and neither `user` nor `administrator` (`user.ReadOnly`).
  `Bearer` answers 403 `{"result":"error", "message": "read only"}` to a
  viewer's request that is not GET, HEAD or OPTIONS, before the handler
  runs, over HTTP and over NATS alike (the bridge runs the same router).
  With `Identities` the roles are the record's at the request, so a change
  of role counts at once; without them, the role tags of the token. An
  identity with no role is not a viewer: agents and services have none.
  Register a route a viewer may call whatever its method with
  `BearerViewer`: one that changes only the caller's own sign-in or profile,
  a read that takes a body (a search), or one whose handler runs each step
  through routes that check for themselves (a conversation whose tools call
  the API with the caller's bearer; the assistant and the model gateway are
  mounted so). A handler behind it asks `ReadOnlyFromContext(ctx)` when part
  of what it does is a write. The assistant does: for a caller that reads
  only (`ai.Caller.ReadOnly`, set by `ai.CallerFromRequest`) it runs
  read-only tools and the tools of `AllowTools` alone, whatever
  `AllowWrites` says and whoever approves (`Caller.MayRun`), so a write
  tool that reaches no checked route (a remote MCP server's, a host's own)
  never runs for a viewer. The model is offered only what it may run, and
  the check at the call stays: a remote MCP server's tool is offered only
  when its credential trusts the server's annotations
  (`mcp_trust_read_only`) and the server marks the tool `readOnlyHint:
  true`. A server without that trust is not connected for such a caller,
  and one with nothing to offer it is not in `Status`'s `mcp_servers`
  (`ai.ServerTool` names a tool's server). A read the contract does not mark read-only (a
  POST search) is not offered to one either. `BasicOrBearer` (a session's token, the
  sign-out) applies no viewer check, and neither do the role wrappers: the role
  they name is their whole rule, but for an API key: a read-only one, a
  viewer's included, is refused a write there too. `admin/viewer_routes_test.go` walks
  the admin's router and names every route a viewer may write
  (`viewerMay`); a new one is closed until it is named there.
- What each operation requires is also the console's table
  `admin/ui/src/lib/adminOperations.json`. `TestTheConsolesOperationsTable`
  (`admin/operations_table_test.go`) calls every `/api/v1` route as a
  viewer, a user, an account administrator and a super administrator and
  fails when a 403 and the table disagree, or a route has no line. A new
  route gets its line in the same change.
- `GET /api/v1/users/me` answers the caller's own record and
  `is_super_admin` as they are at the request (`MeResponse`): what a
  console reads to learn a role given or taken since the sign-in. A user
  on record only; with an API key `is_super_admin` is false.
- `RequireSuperAdmin`/`RequireRole`/`RequireAdmin`: a user on record only
  (`GetUserByPublicKey`, Email set). A super administrator is a user of
  the ADMIN account with the administrator role, and passes all three;
  otherwise `user.HasRole` in the user's own account decides, the ADMIN
  account's other users included. The role is the record's at the
  request, never the token's. Agents and services: 403. No store: 403 for
  everyone. A service that lets the ADMIN account name another tenant
  (`?account_id=`) asks `IsSuperAdmin` and never compares the account
  alone.
- `RequireCapability`: a service identity the host gave the capability to
  ([INSTALLATION.md](INSTALLATION.md#1-capabilities)), and nobody else: 403
  `forbidden` for a super administrator, an agent, an API key and a service
  that holds another one alike, 503 with `Retry-After` when it cannot be
  told now. A route that people may use too asks `HasCapability` in its
  handler, beside its own check of them. It asks a `CapabilityLookup`:
  `AuthConfig.Capabilities`, else the Store or the Identities when it is one
  (`*admin.Store` is), and only together with Identities.
- Basic paths: a per-address bucket (10, 10 a minute, 429 with
  Retry-After) before any password check; 5 failures within 15 min lock
  password sign-in for 15 min (403 `{"error":"account locked"}` with
  Retry-After), and the lock ends by itself.
  `POST /api/v1/accounts/{accountID}/users/{userID}/unlock` ends it early,
  and creates the activity record if there is none (404 for an unknown
  user). `LoginFailureLimit` bounds the password checks of one user,
  running or failed, within the window: concurrent tries past it wait for
  the running checks and then see the lock.

**Context accessors**: `AccountIDFromContext`, `UserIDFromContext`,
`AccountPublicKeyFromContext`, `ValidTokenFromContext`,
`ClaimsFromContext`, `NoAuthFromContext`, `ValidBasicAuthFromContext`.

A lookup that cannot be made is no answer: it wraps
`ErrIdentitiesUnavailable`, and the caller gets 503 with `Retry-After`,
never a 401. That is for a service whose identities are in another process
(`installation.Identities`).

**IdentityStore** (what Basic/RequireRole need; `*admin.Store` satisfies it)
and **IdentityLookup** (what the bearer check needs):

```go
type IdentityLookup interface {
    GetUserByPublicKey(accountID, publicKey string) (*user.User, error)
}

type IdentityStore interface {
    GetUserByEmail(email string) (*user.User, string, error)
    GetUserByPublicKey(accountID, publicKey string) (*user.User, error)
    GetActivity(accountID, activityID string) (user.Activity, error)
    UpdateActivity(accountID string, a user.Activity) error
    PutActivity(accountID string, activity user.Activity) error
    ValidateUserPassword(accountID, userID, password string) (bool, error)
}
```

**Service endpoints**: `ServiceEndpoint{Kind, URL, ProxyHost, ProxyPort}`,
`NewServiceEndpoint(kind, url)`, `ServiceEndpoints.AddEndpoint` (errors on
unknown kind), `EndpointKinds()`. Valid kinds: login_service,
admin_service, proxy_service, messenger_service, blackbox_service,
media_service, queue_service, controller_service, host_service,
comms_service, model_gateway, proxy, and agent_nats, agent_websocket,
agent_https (the ways an agent outside the cluster reaches the control
plane; section 3, Agents), and node_leaf, node_leaf_websocket (the URLs a
node dials for its leaf link; docs/NODES.md). The SPA bootstraps from the
unauthenticated `/serviceendpoints/` route.

**Tenant lifecycle over NATS** (`admin/client/messages.go`):
`SubjectTenantCreated/Updated/Deleted` = `tenant.notify.created|updated|deleted`
with `TenantCreatedNotification{AccountID, AccountName, Timestamp}`
(Updated adds `PreviousName`; Deleted carries the last-known name).
Services subscribe to add trusted accounts / provision per-tenant
resources at runtime; e.g. a media service mkdirs the tenant
media directory and calls `AddTrustedAccount` on create.

---

## 2. The base HTTP server (server)

Every HTTP service embeds `*server.Server`: mux router with client-IP +
request-logging + permissive CORS middleware preinstalled, TLS from static
PEMs, from a certificate file and a key file that are followed when they
change, or from Let's Encrypt, optional NATS client.

```go
type Server struct {
    ServerOptions   *ServerOptions
    Srv             *http.Server
    Logger          *logger.Logger
    Router          *mux.Router
    Websocket       *Websocket
    MessengerClient *messenger.Client
    TrustedAccounts []string
    LetsEncryptMgr  *letsencrypt.Manager
    CertificateFiles *pki.FilePair             // set when TLS comes from CertificateFile/PrivateKeyFile
}
func NewServer(options *ServerOptions) (*Server, error)
func (s *Server) AddMessenger(options *messenger.ClientOptions) error
func (s *Server) Serve()                       // blocking; starts LE auto-renew if it owns the mgr,
                                               // and the certificate file reload until the server closes
func (s *Server) Stop()
func (s *Server) ServeOpenAPI(spec []byte)     // GET /api/v1/openapi.json, unauthenticated
func SPAHandler(fsys fs.FS) http.Handler
func VersionHandler(b Build) http.Handler      // GET VersionPath (/api/v1/version), unauthenticated
func HealthHandler(ready func() bool) http.Handler // GET HealthPath (/api/v1/health), unauthenticated
```

A service whose routes are described by `apicontract` serves the
contract's document there. An `apicontract.Operation` has `Tags` and a
`RequestSchema` (a required JSON request body, documentation only), and
every `{name}` of its path that it does not declare becomes a required
string path parameter. `apicontract.NewWithInfo` sets the document's
description; `Schema[T]` leaves out an empty `required`, as OpenAPI 3.0
wants.

`ServerOptions` (the one struct every service builds): `Application`,
`Component`, static TLS (`PrivateKey/Certificate/CA` PEM bytes), OR
`CertificateFile` + `PrivateKeyFile` (paths, followed while serving; below)
with `CertificateReloadInterval`, OR
`LetsEncrypt *config.LetsEncryptConfig` (server-owned manager) OR
`LetsEncryptManager *letsencrypt.Manager` (shared -- preferred in the
all-in-one binary; owner handles renewal), `HTTPHost` + `HTTPPort` (below), `Messenger` +
`MessengerServerURL/ServerName/JWT/Seed/AccountID/InboxPrefix`, `TrustedAccounts`,
`BasicAuth`, and the untyped `Metadata map[string]interface{}` extension
point. CORS allows headers `X-Requested-With, content-type, authorization,
X-Blackbox-AccountID, X-Filename, X-Last-Modified, X-Subpath`, and exposes
`Retry-After` (`Access-Control-Expose-Headers`), so a console on another
origin reads the wait of a 429 or a locked 403.

`HTTPHost` is the address the listener binds, `127.0.0.1` for this machine
alone; empty, the default, is every interface, as before v0.54.0. `Serve`
listens on `ServerOptions.GetConnectionString()`. It is the bind address
and nothing else: the certificate's names and the published endpoints stay
the host's to set, and whatever connects to the server must reach it at
that address (`localhost` reaches a loopback one). `cmd/admin` reads it
from `admin_server.host`, `queue_server.host` and `gateway_server.host`,
beside each `port`. The embedded NATS controller has the same for each of
its listeners, in `controller.ControllerConfig`: `Host` (clients),
`WebsocketHost` and `LeafHost`, each every interface when empty and none
following another, and `MonitorHost` (`controller.monitoring_host`),
127.0.0.1 when empty. `cmd/admin` reads `Host` from `controller.host`; it
opens no WebSocket or leaf listener, so it has no key for the other two,
which a product reads beside its own ports. The NATS clients of the
process must reach the client listener where it is bound: without
`controller.url`, `cmd/admin` dials `localhost` for an unset, unspecified
or loopback (127.0.0.1, ::1) host and the host itself otherwise, and the
server's certificate must name it. A `controller.url` that is set
(`-init` writes one with `localhost`) is dialed as written: change it with
`controller.host`. A product that dials a fixed `localhost` does the same.

The messenger connection asks for replies under `MessengerInboxPrefix`.
Leave it empty: when `MessengerJWT` may subscribe to its own inbox by name
(`_INBOX.{publicKey}.>`), as the JWT of a service's downloaded credentials
file does (section 12, "Who may listen"), the server uses that inbox by
itself, and nats.go's `_INBOX` with any other JWT. `AddMessenger` does the
same for a `ClientOptions` without an `InboxPrefix`. A value must be
`_INBOX` or a literal subject under it, or `NewServer` fails. Each account
connection of `FollowAccounts` is an identity of its own: it uses the inbox
its own JWT names, and `MessengerInboxPrefix` only when it names none. A
connector of the host's own (`WithAccountConnector`) sets its prefix
itself. The prefix is fixed when a connection opens: a JWT renewed on it
does not change it.

`NewServer` sets `MaxHeaderBytes` (`server.MaxHeaderBytes`, 64 KiB; 431
above it over HTTP/1.1, where Go reads up to 4 KiB more before it refuses,
so a header block of about 68 KiB may still pass; over HTTP/2 a block over
it resets the stream instead of answering 431), `ReadHeaderTimeout`
(`server.ReadHeaderTimeout`, 10 s; a connection whose header block, TLS
handshake included, is not complete by then is closed) and `server.APIHeaders`: `X-Content-Type-Options: nosniff` and
`Cache-Control: no-store` (a handler may set its own) on every answer
under `/api/`, `/v1/` and `/mcp`. A console's document and bootstrap
routes go through `server.ConsoleHeaders(h, origins)`: on HTML answers the
`ConsolePolicy` Content-Security-Policy (connect-src is the console's own
origin plus `EndpointOrigins` of the endpoint map) and
`X-Frame-Options: DENY`; on every answer nosniff and
`Referrer-Policy: no-referrer`, HSTS over TLS, and `no-store` where the
handler set no Cache-Control. The admin wraps its SPA,
`/serviceendpoints/` and `/branding/`.

TLS from files: set `CertificateFile` and `PrivateKeyFile` (both, or
`NewServer` fails) and the server serves that pair through
`tls.Config.GetCertificate`, so a changed pair reaches new handshakes
without a restart. This is what a certificate mounted from a Kubernetes
Secret needs, an OpenShift service-serving certificate for one.

- Precedence: Let's Encrypt when enabled, then the files, then the static
  PEM bytes. Without the two fields nothing changes: the static pair is
  parsed once, as before.
- `NewServer` loads the pair and fails when a file is missing, does not
  parse, or the key does not belong to the certificate.
- `Serve` reads both files again every `CertificateReloadInterval`
  (default `pki.DefaultFilePairInterval`, 30 seconds) and compares what
  they hold, so a Secret volume's `..data` symlink swap is followed as
  well as a rewrite in place. The reload ends when the server closes
  (`Srv.Close`, `Srv.Shutdown`) or on `Stop`; a server that never serves
  starts no goroutine.
- A half-updated pair is never served: when the new files do not parse or
  do not match, the earlier pair stays, the failure is logged once (file
  names and the kind of failure, never key material), and the next tick
  tries again. A successful reload logs the serial and expiry.
- The reloader is `Server.CertificateFiles` (`*pki.FilePair`, section 10);
  hand its `GetCertificate`/`GetClientCertificate` to another
  `tls.Config` to follow the same files there. A host that serves
  `Srv` itself instead of calling `Serve` calls `CertificateFiles.Start()`
  and `Stop()`.
- The messenger clients are not part of this (`Messenger`, the per-account
  NATS API connections): they still present `PrivateKey`/`Certificate` as
  read at start, with `CA` as their roots, and do not connect without a
  pair. A host with `security.cert_file`/`key_file` in config passes the
  paths in the two file fields and `CA` as before, and keeps passing the
  PEM bytes as well whenever the server runs a messenger client.

`SPAHandler` contract: GET/HEAD only; serves precompressed `.br`/`.gz`
variants by Accept-Encoding; `Cache-Control: public, max-age=31536000,
immutable` for `assets/**`, `no-cache` otherwise; refuses direct
`.gz`/`.br` requests; missing paths with asset extensions
(`.js .css .map .woff2 .png ...`) get 404 instead of index.html (stale
chunk hashes must fail loudly, not execute HTML); `/api` and every path
under `/api/` that no route took get 404 `{"error":"not found"}`, for every
method, never index.html; everything else falls
back to index.html for client-side routing. Every SPA serves through this -- pair it with a build that emits
`.br`/`.gz`.

`VersionHandler(Build{Version, Commit, Built})` answers the release the
process runs, as JSON, without a sign-in and never cached. A product mounts
it beside `SPAHandler`, on the server its console is loaded from:

```go
mux.Handle("GET "+server.VersionPath, server.VersionHandler(server.Build{
    Version: Version, Commit: GitCommit, Built: BuildDate,
}))
adminServer.SetBuild(server.Build{Version: Version, Commit: GitCommit, Built: BuildDate})
```

`AdminServer.SetBuild` gives the admin console the same answer at the
admin's own `GET /api/v1/version` (404 until a host calls it). A console is
part of the binary it is served from, so the answer a page reads when it
loads is the version of the console in that tab, and a later answer that
names another release means the tab was left open across an upgrade. The
kit's `VersionLabel` shows the version and offers the reload, and its
`recoverFromStaleBuild(router)` reloads a tab whose page files the upgrade
replaced (UI kit guide, "Version and upgrades"). Nothing in a `Build` is a
secret; put nothing in it that is.

`HealthHandler(ready)` answers `GET /api/v1/health` (`HealthPath`) beside
it: 200 `{"status":"ok"}` while `ready()` is true, 503
`{"status":"unavailable"}` otherwise, without a sign-in and never cached.
Mount it on the server its console is loaded from, with a `ready` that
reads a flag (every service of the process is up): anyone may ask, and an
outside probe asks once a minute. It names no service; a monitor learns
which one is down from the member's status ([FLEET.md](FLEET.md)).

Serving an OpenAPI spec: embed the JSON and call
`srv.ServeOpenAPI(openapiSpec)`. Every service should expose one; the shared
ApiExplorer consumes them.

---

## 3. Hosting the admin server (admin)

Only the hosting process imports the root package. Reference
implementation: `cmd/admin/main.go` (standalone).

```go
adminServer, err := admin.NewAdminServer(&server.ServerOptions{
    Application: appName, Component: "admin_server",
    PrivateKey: keyPEM, Certificate: certPEM, CA: caPEM,   // or CertificateFile + PrivateKeyFile,
                                                           // or LetsEncryptManager
    HTTPPort: adminPort,
    Metadata: map[string]interface{}{
        // REQUIRED (panic if missing): storeLocation (string), tokenValidMinutes (int)
        "storeLocation":     rootPath + "/admin.db",
        "tokenValidMinutes": 60,
        // secrets: secretsKeyFile (string) overrides the AES key file that
        //          seals stored API token secrets; default is secrets.key
        //          beside the store directory, generated 0600 on first run
        // first-run init: accountServerURL, operatorServiceURL,
        //                 defaultAdminEmail, defaultAdminPassword
        // PKI: intermediate_ca_file, intermediate_cert_file, intermediate_key_file
        // OAuth: oauth_enabled, google_client_id, google_client_secret,
        //        oauth_redirect_uri, oauth_state_ttl_minutes,
        //        allow_self_service_accounts
        // invites/email: invitation_default_ttl_hours, smtp_host, smtp_port,
        //        smtp_username, smtp_password, smtp_from, smtp_from_name,
        //        invite_accept_url, app_display_name
        // console branding (GET /branding/): branding_name, branding_logo_url,
        //        branding_brand ("blue" default, "orange": a @bboxsys/ui preset
        //        the SPA applies over its stylesheet), branding_css (the host's
        //        own :root / .dark brand token block when it is not a preset;
        //        no fonts by relative URL). Buttons, links, focus rings and the
        //        PageTabs underline follow it; the SPA caches the last brand
        //        per browser so a reload does not flash the default. Write
        //        them with admin.HostBranding{Name, LogoSVG, Brand, UI}.Metadata():
        //        UI is the host's embedded SPA, whose dist/brand-tokens.css
        //        (emitted by @bboxsys/ui/vite's brandTokens() from the SPA's
        //        src/brand.css) becomes branding_css, so the brand is written
        //        once in the SPA and never mirrored in Go. With a logo the
        //        console's /favicon.svg is the host's mark: a data URI
        //        (LogoSVG) is served as is, a URL is a redirect to it.
    },
})
adminServer.PutServiceEndpointsMap(serviceEndpoints)
if uiFS := admin.UIFS(); uiFS != nil { adminServer.ServeUI(uiFS) }  // BEFORE Start(); needs -tags adminui
adminServer.InitLogStore(rootPath+"/logs.db", 100000)
// or InitLogStoreWithOptions(path, admin.LogStoreOptions{MaxEntries: 100000, MaxBytes: 256 << 20})
adminServer.InitMetricsStore(rootPath+"/metrics.db", 100000)
adminServer.SetMonitoringPort(natsMonitoringPort)
adminServer.StartNATSAPI(admin.NATSAPIOptions{})  // admin_service over NATS on every collector connection (section 12)
go adminServer.Start()          // AddHandlers + Serve; poll Ready()
// ... on shutdown:
adminServer.Close()
```

First boot creates operator, the ADMIN account, the default admin user
(role `administrator`), and the SYS account (found from then on by a record,
as every account the platform or its host names is; `named_accounts.go`),
persisting
`InitializerData{OperatorID, AdminAccountID}`. Super admin == a user of the
ADMIN account with the administrator role. A start that finds none logs an
error.

Every account the admin issues carries JetStream limits,
`user.JetStreamLimits()`, except SYS, where NATS refuses JetStream
(`AccountConfig.NoJetStream`). The limits are unlimited: the controller's
`JetStreamMaxMemory` and `JetStreamMaxStore` bound what all accounts store
together. Every start signs again, with the operator key, any stored
account whose JWT has no JetStream limits and saves it, so the resolver
serves the new JWT (`Store.EnableAccountsJetStream`; a second start changes
nothing). A controller that has already loaded such an account keeps the
old JWT, because the URL resolver does not fetch it again, so
`StartCollectors` sends the new ones on its SYS connection to
`$SYS.REQ.ACCOUNT.{id}.CLAIMS.UPDATE` (`PushAccountClaims`; a host without
collectors calls `StartClaimsPush`, which keeps its own SYS connection and
pushes the queue as the collectors do).

Host-process integration methods you will actually call:
`Store()`, `GetBaseStore()`, `AdminAccountID()`, `OperatorID()`,
`GetSysAccountID()`, `GetOperatorJWT()` (both feed the NATS controller),
`AddTrustedAccount(id)`,
`ServiceCredentials(accountName, serviceName) (*user.Credentials, error)`,
`NewServiceSession(accountName, serviceName)`,
`NewServiceSessionByID(accountID, serviceName)`,
`EnsureHostAccount(name, description)` (an account for the host's own
services alone, such as a work queue's; [INSTALLATION.md](INSTALLATION.md),
section 2), `ReserveAccountNames(names...)` (the names of the accounts the
host makes itself, which no person gives an account, called at every start
before the admin server listens), `AgentConfiguration(...)`,
`StartCollectors(opts)`, `StartClaimsPush(opts)`,
`LogStore()`, `MetricsStore()`, `SetConfigPersister(fn)`.

`ServiceCredentials(accountName, serviceName)` mints a JWT for the service
identity (made on first use, with its account) that expires after
`admin.ServiceJWTLifetime` (24 h); `Credentials.Expires` says when.
`admin.SetLifetimesForTest(service, host)` shortens it and
`HostJWTLifetime` for a test and returns the restore. Nothing stores it. A process that keeps a connection or a bearer opens
`NewServiceSession(accountName, serviceName)`: `Credentials()`, `Token()`
(the current JWT, for a bearer), `Attach(*messenger.Client)`, `Close()`.
At half the lifetime it mints again (a failure is retried every minute),
calls `SetJWT` and `Reconnect` on every attached client, and logs one line
naming account, service and outcome, never the JWT or the seed. No
identity record keeps a JWT: the admin clears stored tokens at its start
(one log line with counts), and sign-in, `CreateToken`, `UserToken`, the
credentials routes and `ServiceCredentials` mint through
`user.UserBase.MintToken`. Deleting a user, an agent or a service writes
`Revocations[publicKey]=now` into the account JWT and pushes it;
`POST /api/v1/users/me/revoke-sessions` and
`/api/v1/users/{userID}/revoke-sessions` (and a password change) set the
user's `tokens_valid_after` to now and write the revocation at
`tokens_valid_after-1`. That now is taken under the store's lock of the user
records. What rests on a session or a sign-in is signed under the same lock: a
token for one service, the caller's own credentials file and the session of
every sign-in (`signServiceBearer`, `signOwnCredentials`, `signSession`), so
none made once the revocation has begun is good. A sign-in reads the user's
record before it checks who somebody is (`beforePassword`, or
`OIDCClaims.AskedAt`) and gets 401, or `#oidc_error=sign_in_failed`, when the
sessions were revoked or the password was changed since: it is made again.
Entries older than the longest JWT lifetime the account issues are dropped at
the next write, except `jwt.All` and the keys of the account's legacy set
(`Store.LegacyJWTKeys`: every identity whose stored token the first start of
v0.39.0 cleared, since a JWT handed out before may carry no expiry). The clearing also revokes those keys
on NATS at the moment of the clearing less a second
(`revokeLegacyJWTs`), so a stored token or credentials file handed out
before v0.39.0 no longer connects while a JWT minted after does: a
user's and a service's at once (their JWTs are minted afresh after the
start), an agent's 24 h and a minute later, once its paired JWT has
renewed. A key still pending is kept in the legacy set and revoked at the
next start if the admin stops first. Revoking sessions does not unlink
Telegram.

`UserToken(accountID, userID string, ttl time.Duration) (string, error)`
is for a host that acts as a user it authenticated another way (a chat
bot, for a linked user; `docs/TELEGRAM.md` section 4): a user JWT like a
sign-in's (`UserBase.MintToken`: the user's key, roles and permissions,
signed by the account; `iss` is the account and `issuer_account` is not
set), valid `ttl`, more than zero and at most `admin.MaxUserTokenTTL`
(one hour; `admin.ErrUserTokenTTL` otherwise). `userID` is the store id
`GetUserByID` takes. It writes nothing (no user record, activity or login
count), logs nothing, and is never a route or a tool; an unknown account
or user is an error. With it a host runs the assistant as that user
through `AI().Turn` (`docs/AI.md` section 20).

Route auth tiers (as registered in AddHandlers): unauthenticated --
openapi.json, `/serviceendpoints/`, `/jwt/v1/accounts/*` (NATS account
resolver), OAuth and OIDC authorize (`POST`, the invitation and `return_to` in
the body; the GET forms answer 410 since v0.41.0; an OIDC connection takes
only an invitation to its own account, Google's any; the sign-in an
invitation carries creates the invited user alone, whose e-mail the
provider asserts as verified, whatever `auto_provision` says, and answers
409 for a user already on record, as redeem does), OAuth callback and
config,
invitation lookup and redeem
(`POST /api/v1/invitations/lookup` and `/redeem`, token in the body; the
deprecated `GET /{invitation}` and `POST /{invitation}/accept`); Basic --
`GET /api/v1/login`; Bearer -- roles, apitokens, accounts/me/apitokens
reads, users/me/* reads; BearerSession -- users/me/* writes, `POST
users/me/credentials` among them (users on record only);
RequireAdmin -- account-local user/invitation/activity management,
accounts/me/apitokens writes, `GET services`, `GET agents`, `POST
services/{id}/credentials`;
RequireSuperAdmin -- accounts, the other services and agents routes,
identity-names, serviceendpoints, pki, proxy, logs, metrics;
RequireCapability -- identities/resolve, `PUT` and `DELETE
managed-agents/{account}/{name}`, ai/upstream-keys
([INSTALLATION.md](INSTALLATION.md)).

Identity answers are views (`OperatorView`, `IdentityView`, `UserView`,
`ServiceView`, `AgentView` in `admin/server.go`): no seed and no stored
token. Only these answer an identity's seed or JWT:
- `GET /api/v1/servicecredentials/...`
- agent configuration, pairing, sign-in and renewal
- node pairing
- the pairing, the sign-in and the renewal of a service process
- the two credentials routes. A service's file is for super administrators
  alone once the host has named the service in a process
  ([INSTALLATION.md](INSTALLATION.md#1-capabilities)).

`TestIdentityRoutesAnswerNoSecrets` walks the router and fails on any
other. A credentials file is minted at the call with
`user.UserBase.MintToken(kp, ttl)` and nothing keeps it. An API token
update that changes `id`, `metadata.resource_type`, `metadata.endpoint`,
`metadata.tags.ai_provider` or an `oidc_*` tag of a credential with a
secret must carry the secret (`destinationChanges`, 400 with `fields`).
So must a `PUT /api/v1/oidc/connection` that changes `issuer_url`,
`client_id` or `redirect_uri`, or adds an `additional_redirect_uris`
address, of a connection with a client secret (`oidcDestinationChanges`,
the same 400).

One connection can serve several consoles, each on its own origin (a
product's console and the platform admin console). `redirect_uri` is the
callback of the first, `additional_redirect_uris` those of the others, one
per origin, each registered at the identity provider and each served by an
address that reaches the admin server's `/api/v1/oidc/`. `POST
/api/v1/oidc/{slug}/authorize` reads the request's `Origin` and picks the
additional address of exactly that origin, else `redirect_uri`
(`OIDCConnection.RedirectURIFor`); the single-use state keeps the choice,
the code exchange repeats it, and an address taken off the connection
meanwhile ends the sign-in. A reverse proxy must pass `Origin` on.

**Groups of a federated sign-in.** The connection's `groups_claim`
(`groups` by default) names the claim of the id token that lists the
user's groups, an array of strings or one string. Two things are made of
it at every sign-in:

- **Roles**, when the connection has `group_role_mappings`. The provider
  then decides the user's roles, and `default_roles` apply when no group
  maps to one. Without mappings the groups decide no role, and an existing
  user's roles stay as they are managed here.
- **`user.User.Groups`** (`groups` in the users API), with mappings or
  without. They replace what was there, and a token that names none, as
  Google's does, empties them. `user.CleanGroups` keeps them trimmed, in
  the token's order and each once. It drops an empty name, one longer than
  128 bytes and one that is not printable UTF-8, and keeps the first 64
  that remain.

The stored groups authorize nothing: a check asks the roles. They are what
the assistant's budgets give a group's allowance by (section 13,
"Budgets"). The users routes answer them and no route sets them, no JWT
carries them, and a password sign-in leaves them as they are. Disabling or
deleting the connection leaves them too, until the next sign-in through a
provider.

Every `/api/v1` route is in `admin/openapi.json` (written by hand,
embedded, exported as `admin.OpenAPI()`) but the document's own route:
`TestOpenAPIDocumentsRoutes` fails on any other, so a new route is
documented in the change that adds it. An operation tagged `Auth` is never
an assistant tool; a `GET` with side effects is marked
`x-ai-read-only: false` (`GET /api/v1/servicecredentials/...`), which a
read-only API browser will not run. v0.38.0 removed the 501 placeholders
(`PUT`/`DELETE /api/v1/admin`, `PUT`/`DELETE /api/v1/accounts`,
`GET`/`PUT /api/v1/accounts/{accountID}`, `PUT /api/v1/users`,
`PUT /api/v1/users/{userID}`, `GET`/`PUT`/`DELETE
/api/v1/users/{userID}/token`, `GET /api/v1/register`,
`PUT /api/v1/serviceendpoints/{endpointURL}`) and documented the OIDC
routes. `TestOpenAPIDocumentsRoutes` keeps its exceptions in two maps:
`routesNotDocumented` (the document's own route) and `routesRetired`, the
routes left only to answer 410: `GET /api/v1/oauth/google/authorize` and
`GET /api/v1/oidc/{slug}/authorize`, whose POST is documented. Do not
document those two; the test fails if one is, or is no longer routed.

`GET /api/v1/identity-names?id=ID&id=ID...` (super admins) names the
identities that stores keep as ids: a user's store id
`{accountID}:{email}`, or the NATS public key of a user, an agent or a
service, from any account. 1 to 500 `id` parameters (else 400);
duplicates are answered once, in the order of first appearance. The
answer is a JSON array, not paged, of `{identity, kind, name,
account_id, account_name}` with `kind` `user`, `agent`, `service` or
`unknown` (a malformed id or one found nowhere) and the other fields
omitted when unknown; `name` is a user's "First Last", else the email,
an agent's hostname, a service's name. The accounts are listed once per
request and each account's identities at most once
(`Store.IdentitiesByPublicKey`, which tells the kinds apart where
`GetUserByPublicKey` folds them into a user). Neither the ids nor the
names are logged: the access line names the path alone. The console's Gateway and Usage
pages read it once per load.

List routes (`GET /api/v1/accounts`, `users`, `activities`, `services`,
`agents`, `serviceendpoints`, `pki/certificates`, `apitokens`,
`accounts/me/apitokens`, `invitations`) answer the complete collection,
sorted (accounts and services by name, users by email, agents by
hostname, activities and invitations newest first, tokens by name), unless
the request names `limit` (1 to `apicontract.MaxPageLimit`, 200) or
`offset`. Then the body is a page object: `apicontract.Page` (`total`,
`limit`, `offset`, `has_more`, `next_offset`) plus `items`; the service
endpoint page lists the endpoints that the complete form keys by kind.
Out-of-range values are a 400. The two forms exist so the console, the
agent CLI and older SPAs keep their arrays while the assistant (whose
tool results are bounded to 32 KiB) and scripts page; `admin.writeList`
is the one place that decides, and a new list handler should go through
it. `@bboxsys/ui` exports the `Page` and `ListPage<T>` types. Logs, store
metrics history and AI usage runs page the way they always did.

`admin.Store` wraps `store.Store` with typed methods for users, passwords,
agents, services, operators, accounts, activity, endpoints, proxy config,
API tokens, OAuth identities/state, and invitations, plus the secondary
indexes `user_email_index:{email}`, `oauth_index:{provider}:{subject}`,
`invitation_index:{token}`.

User records are written through `Store.UpdateUser(accountID, userID,
func(*user.User) error)`: a read, a change and a write under one lock,
`ErrUserNotFound` for a user with no record. `PutUser` is for creation and
takes the same lock; neither ever lowers `TokensValidAfter`. Do not read a
user, change it and `PutUser` it back. The theme, preference and
profile-photo routes answer 404 when the user's record is gone.

`LogStore` and `MetricsStore` are rolling BadgerDB buffers fed by the NATS
log and metrics subjects.
- `LogStore` is bounded in entries and in bytes:
  `InitLogStoreWithOptions(location, admin.LogStoreOptions{MaxEntries,
  MaxBytes})`. Zero means 100,000 entries and `DefaultLogMaxBytes`
  (256 MiB). `InitLogStore(location, maxEntries)` uses the default bytes.
- It counts entries and their bytes (key plus value) at open, on each
  write and on each prune; `Size()` answers both.
- A prune runs every 1,000 writes or 16 MiB written, and whenever a write
  leaves the store over a bound. It deletes the oldest entries until the
  store is at or under 90% of both bounds. The directory on disk can hold
  up to about twice `MaxBytes` until compaction reaches deleted entries.
- The open deletes keys whose id is not an upper-case ULID or is dated
  more than a minute ahead. It logs one `log store opened` line with the
  counts.
- Reads walk the keys newest first (oldest first for `sort=asc`), with
  `since` and `until` as key bounds. They decode one entry at a time and
  stop at offset plus limit. A count with a filter and the summary use the
  same walk and keep only counts.
- `MetricsStore` prunes to MaxEntries.

### Sealed at rest (v0.40.0)

Every value below is stored as enc2 and nothing else: the seed of
`operator:{id}` and `account:{id}`; the seed and token of
`{account}:user:`, `:service:` and `:agent:` records; the token of
`{account}:apitoken:`; the sealed field of `{account}:secretversion:`;
secret and pending_secret of `{account}:totp:` (one label, totp); the
client_secret of `{account}:oidcconn:`. enc2 is AES-256-GCM under the
seal key (`secrets.key`, or `admin_server.secrets_key_file`), with the
associated data `bbox-seal/2\x00{the record's full store key}\x00{label}`.
A value moved to another record, account or field does not open, and a
value in clear or enc1 is refused at its read.

`secretBox.seal(plain, sealContext{Key, Label})` writes enc2 only; `open`
reads enc2 only; `openLegacy` (enc1 and clear) is for the start pass and
`VerifySealed` alone. The table is `sealedFieldsOf` in
`admin/sealrecords.go`. Every write of those kinds goes through a `Store`
method (`putSealed` and the methods built on it), every read opens with
the key it read, and nothing copies a sealed string between records. A
sealed field is read by its exact JSON name: a record that holds the field
under any other spelling encoding/json would accept for it (the same name
under case folding) is refused at its read, and `VerifySealed` counts that
value in clear (`Plain`) and the record as `Unreadable`. TOTP secrets are
bytes: they stay sealed in memory and are opened under their record by
`openTOTPSecret`. A TOTP record is read only for the user its `user_id`
names; one stored at another user's key is refused.

The first start of v0.40.0 seals every product's admin store once
(`sealAtRest`, `admin/sealatrest.go`): every enc1 and clear value is
re-sealed as enc2, at most 1000 records a transaction, and then the
unscoped marker `seal_version` (`{"version":2}`) is written; one log line
`admin store: sealed at rest` gives the counts per kind and the duration.
The pass writes an unscoped `seal_started` record before its first batch.
Its check value is sealed for the key `seal_started` with the label
`marker`. Each re-sealed record is written with Badger's
discard-earlier-versions bit, so a backup stops at it and holds none of
the values from before the pass. After `seal_version` the pass deletes
`seal_started` through `DropPrefix`, which writes the memory tables out
and compacts level 0, and then `Flatten`s the store: the earlier versions
leave the files too. A start that finds both `seal_version` and
`seal_started` (a pass stopped in that step) runs the step again. A store without `seal_version` that holds an enc2 value
starts only while a `seal_started` that opens with the key is present (a
pass cut short). Otherwise `NewStore` fails with `admin store: sealed
values without the seal marker`. A `seal_started` that does not open fails
with `secrets key: the key does not open this store`. A value that does
not open fails `NewStore` with counts per kind, and nothing is written.
With the marker, a version above 2 is refused and every operator seed must
open. The key file is created only for a store with no marker and no
sealed value; otherwise a missing key file fails `NewStore`. The
re-sealing cannot be undone. A platform before v0.40.0 on a sealed store
still starts and reports ready, but it opens no seed: it signs nothing
(sign-in, new users, NATS credentials), it still accepts bearers issued
before, and it writes enc1 values that v0.40.0 then refuses as legacy
(`VerifySealed`'s `Clear()`). Never run one on the data of a sealed
store; the way back is a backup from before the upgrade, restored into
an empty directory.

The Get*Stream methods of users, agents, services, operators and accounts
leave seed and token out. A product that reads admin records with the
store's own methods (`GetScoped`, `ListScoped`, `GetOne`) gets enc2
strings where seeds and secrets were: read them through `admin.Store`'s
methods.

### API keys (v0.54.0)

An API key is a long-lived, revocable bearer for one identity, so a script
or another system can call the API without a sign-in. Not to be confused
with the API tokens below, which are credentials for *other* systems that
the store keeps. A key is `bbk_` (`client.APIKeyPrefix`) and the base64url
(no padding) of 32 random bytes; it goes in `Authorization: Bearer` and
needs no `X-Blackbox-AccountID`: the key carries its account, and a header
that names another answers 401. `admin/apikeys.go`,
`admin/client/apikey.go`.

| Route | Auth | What |
|---|---|---|
| `GET /api/v1/apikeys` | BearerSession | the caller's own keys |
| `POST /api/v1/apikeys` | BearerSession | a key for the caller's own identity, a user's: `{name, expires_in_days, read_only, services}`, 201 with `key` once |
| `GET /api/v1/apikeys/services` | BearerSession | the services a key may name, and the one a console offers first: `{services, proposed}` |
| `DELETE /api/v1/apikeys/{id}` | BearerSession | the holder, an administrator of the key's account or a super administrator; `{id, deleted}` |
| `GET /api/v1/accounts/me/apikeys` | RequireAdmin | every key of the account (`?account_id=` for a super administrator) |
| `GET/POST /api/v1/services/{id}/apikeys` | RequireAdmin | the keys of a service; the POST makes one for a program |

- **Whose.** A person's key is their own. A program's key belongs to a
  service identity that an administrator made, never to a person: it has
  no role, and what it may do is what a product grants that identity.
- **Rights.** `Auth.Bearer` takes a key as its identity (`keyBearer`):
  the account must be trusted and the identity on record, both read at the
  request, so a deleted identity's keys stop at once and a role taken away
  counts at once. A viewer's key reads only; `read_only` makes any key a
  viewer's (`ReadOnlyFromContext`). Revoking a user's sessions does not
  revoke its keys: revoke the keys.
- **Services.** A key may name the services it is good at
  (`APIKey.Services`): every other refuses it with the 401 of a key nobody
  has, the admin server included, whose name is `admin.AdminServiceKind`
  (`Auth.takesKey`). A service is known by its `AuthConfig.Audience`
  (`KeyName` for one that takes no token made for a service); one with
  neither takes no such key. A route that takes the tokens of another
  service (`AlsoFor`) takes the keys that name that one. A key that names
  none, as every key from before v0.70.0, is good everywhere. The host says
  which names there are with `SetAPIKeyServices(names, proposed)`, and until
  it does a key cannot name any (400). An assistant's tools carry the key to
  each service they call, so a key for the admin server alone reaches no
  other through it (`TestAKeyThatNamesServicesIsGoodAtThoseAlone`,
  `TestAnAPIKeyIsTakenAtTheServicesItNames`).
- **Limits, kept by the wrappers.** A key never passes for an
  administrator: `IsSuperAdmin` is false, `RequireAdmin` and
  `RequireSuperAdmin` answer 403, and the admin's and the gateway's own
  administrator checks say no (`idCaller.KeyID`, `Caller.KeyID`). A key is
  refused (403 `a sign-in is required`) where a sign-in is needed:
  `Auth.BearerSession` (the caller's own password, second factor, sessions,
  credentials file, profile, and the key routes) and `BasicOrBearer` (a
  session's token). So a key never mints a session, changes a password or
  makes another key. A product's own administrator check asks
  `admin.APIKeyFromContext(ctx)` and decides.
- **Where.** Only where the store is in the process: an `Auth` takes keys
  with a `KeyLookup` (`AuthConfig.Keys`; a Store that is one serves, and
  `SetStore` sets it) and `Identities`. A service in another process
  answers a key 401. The assistant's conversation and the model gateway
  take a key as its identity (its tools' calls carry the key).
- **Storage.** Only the SHA-256 of the secret: unscoped `apikey:{sha256
  hex}` holds id (16 hex), name, account, the identity's public key, kind
  and store id, who made it, `read_only`, `services`, `created_at`, `expires_at` and
  `last_used_at` (written at most once a minute); `apikey_id:{id}` maps
  the id to the hash. Neither is a sealed kind. At most 20 keys per
  identity (409); `expires_in_days` 0 or absent is no expiry, at most 3650.
  Deleting a user, a service or an account removes its keys.
- **In the logs.** The logger cuts every platform key (`bbk_`, `bgw_`)
  in an event to its prefix before any writer, the capture or a publisher
  sees it (`redactingWriter`, `logger.RedactKeys`), so a key a caller put
  in a name, an id, a header or a path is never stored. A key sent as
  `X-Request-Id` is not kept as the request's id.
- **A pasted secret.** `DELETE /api/v1/apikeys/{id}` with a secret in the
  place of the id answers `deleted: false`, and the request line names
  the route's template (`logger.LogPath`), never the path. The gateway's
  key route does the same. Where the handler never runs (a refused
  request, a route that does not exist) the request line cuts the key to
  its prefix itself, and so do the sign-in's lines for a key sent as a
  user name or an account (`logger.RedactKeys`: `bbk_...`, `bgw_...`).
- **Consoles.** The kit's `ApiKeysCard` (ui/docs/DEVELOPER.md, "API
  keys") lists, makes and revokes keys in three modes. The admin console
  shows a person's own on Profile, a service's from its row on the
  Services tab, and the account's on its API keys tab. A product console
  mounts the same card for its users' own keys.
- **Logs.** One line per create and per revoke: the caller, the key id and
  the outcome. Never the secret or its hash; a refused key is logged with
  a reason and nothing of the credential. The routes are tagged `Auth` and
  are never assistant tools.

### API tokens (bring-your-own credential vault)

`admin.APIToken` stores a credential the caller supplies (`Type`, `ID`,
`Token`, optional `Metadata{ResourceType, ResourceID, ResourceName,
Endpoint, Tags}`) and never returns the secret: every handler responds with
`APITokenView`, which has `has_token` instead of `token`. The secret is
sealed with AES-256-GCM before it is written (key: `AdminStoreOptions.
SecretsKey`, else `SecretsKeyFile`, else `secrets.key` beside the store,
created on the first run of a store that holds nothing sealed), as enc2
bound to its record (see "Sealed at rest" below).

`admin.VerifySealed(st, secretsKey)` opens every sealed value of an admin
store with a key and reports how many opened (`SealedReport`: seeds of
the operator, accounts, users, services and agents, identity tokens, API
token secrets, vault secret versions, two-factor secrets and OIDC client
secrets, in every account, each count with its `Legacy` (enc1) values,
with the values stored in clear and the records that do not parse; never
a name or a value). `SealVersion` is the store's marker, and `Clear()` the
number of values in clear where a sealed one belongs: every `Plain` and
`Legacy` with `seal_version` 2; without it, the vault's versions and the
TOTP secrets in clear, and every kind once the store holds an enc2 value. It takes a plain `store.Store` and reads only: a host
that restores a backup into a scratch directory uses it to show that the
copy can be read with the key it keeps, before anything depends on it.
`SealedReport.Failed()` is the number of sealed values the key did not
open. `admin.ReadSecretsKey(path)` reads the key file as the store does,
without ever creating it.

`Scope` is `user` (owner only; the default, and what every pre-scope record
normalizes to) or `account` (visible to and usable by everyone in the
account, managed by administrators). The scope is fixed by the route, never
by the request body:

| Route | Auth | Scope |
|---|---|---|
| `GET/POST /api/v1/apitokens`, `GET/PUT/DELETE /api/v1/apitokens/{name}` | Bearer | user (the list also includes account tokens, each tagged with `scope`) |
| `GET /api/v1/accounts/me/apitokens[/{name}]` | Bearer | account |
| `POST /api/v1/accounts/me/apitokens`, `PUT/DELETE .../{name}` | RequireAdmin | account |

Storage key is `{accountID}:apitoken:{owner}:{name}` where owner is the
user's NATS public key or the reserved `_account` segment; a user-scoped
and an account-scoped token may share a name. `PUT` with `token` absent,
empty, or `"********"` keeps the stored secret; zero `metadata` keeps the
stored association. Names must be non-empty, at most 128 characters, and
free of `: / \ ? #`. Create, update, and delete are logged with the acting
user's public key and email.

Backend code that USES a credential on a user's behalf reads it from the
store, never from the API: `GetAPITokenVisibleTo(accountID, userID, name)`
(user token first, then account), `GetAPITokensVisibleTo`,
`GetAPITokensVisibleToByType`, `GetAPITokensByResource(accountID, userID,
resourceType, resourceID)`. `GetAPIToken`, `GetAPITokensByUser`,
`GetAPITokensByType`, `DeleteAPIToken` stay user-scoped; the account
variants are `GetAccountAPIToken`, `GetAccountAPITokens`,
`DeleteAccountAPIToken`. `PutAPIToken` validates and seals; it does not
mutate the caller's copy. Whether a stored credential still works is a
product question (what counts as a successful probe), so validation
endpoints belong in the service that hosts the admin server, reading the
credential in-process.

#### Renewable OIDC credentials (admin/apitoken_oidc.go, oidctoken)

Full reference: [OIDC_API_TOKENS.md](OIDC_API_TOKENS.md).

A token's secret is either the bearer itself or the durable OIDC inputs a
bearer is minted from. The mode is the `oidc_auth_mode` tag
(`APITokenAuthModeTag`): absent or `static` means `Token` is the bearer;
`client_credentials`, `password`, and `refresh_token` are OAuth grants. For
the OIDC modes the client ID is the token's `ID`, the non-secret settings
are tags (`oidc_issuer`, `oidc_scopes`, `oidc_username`, `oidc_token_field`
= access_token|id_token, `oidc_client_auth_method` =
auto|client_secret_basic|client_secret_post|none,
`oidc_insecure_skip_verify` for the identity provider only), and the client
secret, password, and refresh token are one JSON document
(`APITokenOIDCSecret{version:1, client_secret, password, refresh_token}`)
in the sealed `Token`. `@bboxsys/ui` reads and writes exactly this shape
(`readAPITokenAuth`, `withAPITokenAuth`, `ApiTokenAuthFields`), so a
product only adds its own resource type, endpoint, and tags.

```go
resolver := admin.NewAPITokenResolver(store)          // once per process
token, _ := store.GetAPITokenVisibleTo(accountID, userID, name)
bearer, err := resolver.Bearer(ctx, accountID, token) // static or minted
```

`APITokenResolver.Bearer` returns a static token as stored and mints an
OIDC one through a shared `oidctoken.Manager`: discovery from the issuer's
`/.well-known/openid-configuration` (issuer must match, https only, no
redirects), the grant against the advertised token endpoint, a cache keyed
by every input that renews 60s before expiry (or a fifth of a short
lifetime) and collapses concurrent mints, and a rotated refresh token
sealed back with `PutAPIToken` before it is needed again. `Forget(token)`
drops the cached bearer when the resource server rejects an unexpired one.
`token.AuthMode()`, `token.OIDCSource()`, and `Metadata.Flag(tag)` are the
building blocks. `oidctoken` itself has no admin dependency
(`Source`, `Mint`, `Manager`, `Expiration`) and `oidctoken/oidctokentest.
NewIssuer(t, authMethods...)` is a TLS fake provider for tests.

`admin/email`: `Sender` interface (`SendInvitation`), `NewSMTPSender`
(STARTTLS submission; Google Workspace app password in production),
`NewNoopSender` (logs the invitation's id and address, never its token).
SMTP is chosen only when host, username, password, from, AND
invite_accept_url are all set. The e-mail's link is
`{invite_accept_url}?token=...`, for whatever page a product serves there.

The links the admin console makes itself carry the token in the fragment
(`/invite/accept#token=...`, `inviteLink` in `admin/ui/src/lib/invitation.ts`),
which no server, log or Referer sees. Its invitation page takes a link of
either form, removes the token from the address bar at once, and keeps it in
the history entry's state, so that a reload and a return from an identity
provider still have it.

### Agents: pairing, sign-in and secrets (managed_agents.go, pairing.go, secrets_vault.go)

The contract is [AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md);
this is how the admin builds it.

**Names and managed agents.** Every agent created from now on has a
`name`, a DNS label unique in its account (`Store.NewAgent` takes
`UserConfig.Name` or makes one from the hostname; `ErrAgentNameTaken`,
`ErrAgentNameInvalid`). A host defines managed agents in Go:

```go
st, err := adminServer.ApplyManagedAgent(admin.ManagedAgent{
    AccountID: accountID, Name: "reader", ManagedBy: "BrianAgent brian/reader",
    Kind: admin.AgentKindKubernetes, Roles: nil, Secrets: []string{"db"},
    Config:      json.RawMessage(`{"jobs":["sweep"]}`),          // the product section, opaque; nil for none
    Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}}, // nil: its own subjects and API calls
})
// st.ConfigVersion is the hex SHA-256 of the stored (compacted) section,
// st.ConfigGeneration counts its changes, st.Report is what the agent last said it runs
adminServer.DeleteManagedAgent(accountID, "reader") // identity, grants, pairing tokens
adminServer.DeleteManagedAgentAt(accountID, "reader", 7) // the same, and keeps that it was removed at generation 7
adminServer.ManagedAgentRemovals()                  // the removals kept: account, name, generation, time
adminServer.SetSignInVerifier(verifier)             // POST /api/v1/agents/signin
```

Apply keeps the identity (its nkey) across calls, reissues its claims
when the roles change, and makes its secret grants exactly the
`Secrets` it lists (managed grants; a secret created later is granted at
once). A name an unmanaged agent has is `ErrAgentNameTaken`. `Config`
is the product's section (a JSON object of at most 64 KiB, stored
compacted in `user.Agent.ManagedConfig`, replaced by every apply); a
change to it on an existing agent publishes an empty message on
`agents.config.{publicKey}` in its account, on the collector connection
as rotation notices are, and the agent reads it at
`GET /api/v1/agents/me/config`. `Permissions` become the agent's own
(a change reissues its claims) and reach its JWTs at the next
pairing, sign-in or renewal, which an agent makes at once: on the notice, or,
when it was away, on the `access_version` it reads with its section. AGENT_PAIRING_AND_SECRETS.md, "Products on
the agent", has the rules. The gateway
grant of a managed agent is the host's: `gateway.Server.PutManagedGrant`
and `DeleteManagedGrant` (section 18). The console's and the API's writes
to a managed agent (`DELETE /api/v1/agents/{id}`,
`POST /api/v1/agents/configuration`), to its secret grants and to its
gateway grant answer 409 `{"error": "managed by ..."}`; the gateway's
grant routes keep the gateway's error shape. `GET /api/v1/agents` and
`GET /api/v1/services` are open to account administrators for their own
account (the grant picker), and agents carry `name`, `kind`,
`managed_by`, `last_seen`. A super administrator names another account
with `?account_id=` on both lists, on `DELETE /api/v1/services/{id}` and
`DELETE /api/v1/agents/{id}`, and on the two creates, where the body's
`account_id` comes first; without it each is about their own account
(v0.54.0). The parameter is ignored for an account administrator.

A route that names a user (`GET` and `DELETE /api/v1/users/{userID}`,
`DELETE /api/v1/users/{id}/totp`) takes the account from
`AdminServer.targetUserAccount`: the caller's own, and for a super
administrator the one `?account_id=` names or else the account part of the
id. A new handler that takes an id calls that, `resolveTargetAccountID` or
`targetAccount`, never `AccountIDFromContext` alone, and answers 404 when
nothing was found: a 204 for a delete that deleted nothing is a bug
(`TestNothingFoundIsNoSuccess`). A delete that answers
`{"deleted": false}` says so itself. A delete of the caller's own setting,
photo or Telegram link, and the reset of a two-factor enrolment a user does
not have, stay 204: what was asked holds.

**Agent sessions.** Pairing, sign-in and renewal issue an expiring JWT
(`KubernetesJWTLifetime` 60 min, `HostJWTLifetime` 24 h) from the agent's
roles and permissions (`UserBase.IssueToken`); a restricted agent's allow
lists gain `secrets.rotated.>`, its own inbox `_INBOX.{publicKey}.>` and
its own `agents.config.{publicKey}` (subscribe; any other subject under
`_INBOX` is left out), and
`user.AgentSessionPublishSubjects` (the baseline plus
`api.admin_service.GET.agents`, `api.admin_service.POST.agents` and
`api.admin_service.GET.secrets`) and the agent's own log and usage
subjects (publish) (`user.AgentSessionPermissionsFor(p, publicKey)`). An
agent with no permissions on record is not left unrestricted (v0.54.0):
its JWT publishes on `user.MachinePublishSubjects` (`api.>`, `_INBOX.>`,
`$SRV.>`, `sys.metrics.>`) with the same additions, and subscribes to
those three subjects alone; a list that is missing on an agent with the
other one gets the same half. `POST /api/v1/agents/configuration`
answers a JWT minted the same way, with `jwt_expires_at`; no agent keeps a
stored token.
`AgentConfiguration` gains `name`, `kind`, `admin_url`, `transports`,
`jwt_expires_at` and `secrets`. Transports come from the endpoint kinds:
`agent_nats` (with `handshake_first`), `agent_websocket`, `agent_https`
for hosts, else (and always for kubernetes) `controller_service` and
`admin_service`.

| Route | Who | |
|---|---|---|
| `POST /api/v1/pairing-tokens` | account administrators | `{agent, ttl_minutes}` (60, at most 1440); 201 with `token` once; a managed kubernetes agent 409 |
| `GET /api/v1/pairing-tokens`, `DELETE .../{id}` | account administrators | unspent, unexpired tokens without `token`; `{id, deleted}` |
| `POST /api/v1/agents/pair` | no bearer | `{token, hostname, host_id}`: `AgentConfiguration`; every failure the same 401 `pairing token not valid` |
| `POST /api/v1/agents/signin` | no bearer | `{kind: "kubernetes", credential}` through the verifier; 503 when it answers `ErrSignInUnavailable`; else 401 `sign-in refused` |
| `POST /api/v1/agents/renew` | the agent's bearer, or a seed proof | `{jwt, jwt_expires_at}`; the account header is required |
| `GET /api/v1/managed-agents/removals` | a holder of `agents.manage` alone | `ManagedAgentRemoval` list: the generation each name was removed at last |
| `GET /api/v1/managed-agents` | account administrators; super admins all accounts, or the one of `?account_id=`; a holder of `agents.manage` all accounts ([INSTALLATION.md](INSTALLATION.md#8-managed-agents-and-grants-from-another-process)) | `ManagedAgentState` list (with `config`, `config_version`, `config_generation`, `permissions`, `report`, `first_report_at`) |
| `GET /api/v1/agents/me/config` | the agent's bearer (any identity on record) | `{config, version, generation, access_version}`; a managed agent's section, else `{"config": null, "version": "", "generation": 0}`; `access_version` for an agent alone: the version of the access its next JWT carries (`user.AccessVersion`) |
| `POST /api/v1/agents/me/status` | the agent's bearer (agents alone) | the agent's report of the section it runs, at most 32 KiB; 204. Kept in memory, listed as `report` |

A token is `bbp1.` + base64url(`{"u","a","s"}`); the store keeps the
SHA-256 of `s`, and the first pairing deletes the record. A token for a
name with no agent creates an unmanaged `host` agent keyed by its
`host_id`; one for an existing host agent (managed or not) hands that
agent its configuration again. A seed proof is
`{public_key, at, signature}` with the base64url nkey signature of
`renew:{public_key}:{at}` (`admin.RenewProofMessage`), `at` within five
minutes, each proof once; kubernetes agents sign in again instead.
Pairing, sign-in, renewal, a read of the section, a report and every
secret read set `last_seen` (kept apart from the agent record, `lastseen`
prefix).

**Secrets.** A secret is a record (`secret`), sealed versions
(`secretversion`, one sealed JSON document of the values per version with
the store's secrets key), grants (`secretgrant`, keyed
`{name}:{identity}`) and audit records (`secretaudit`, kept 90 days by
TTL, newest first). Writes serialize on `AdminServer.vaultMu`.

| Route | Who | |
|---|---|---|
| `GET /api/v1/secrets`, `GET /api/v1/secrets/{name}` | account administrators | `SecretView`, never a value |
| `PUT /api/v1/secrets/{name}` | account administrators | `{description?, values?}`; values make a new version and the rotation notice |
| `DELETE /api/v1/secrets/{name}` | account administrators | `{name, deleted}`; versions and grants go, the audit stays |
| `PUT`, `DELETE /api/v1/secrets/{name}/grants/{identity}` | account administrators | an agent's or a service's public key (a person is 400); body ignored; answers `SecretView`; managed 409 |
| `GET /api/v1/secrets/{name}/audit?limit=` | account administrators | `[AuditRecord]`, limit 1 to 1000, default 100 |
| `GET /api/v1/secrets/{name}/value?version=` | granted identities | `{name, version, values, created_at}`; no grant and no secret the same 404 |
| `GET /api/v1/agents/me/secrets` | any identity on record | `[{name, version}]`; not audited |

"Account administrators" are users with the administrator role in the
account; super administrators (administrators of the ADMIN account) act on any
account with `?account_id=`, which account administrators cannot use.
Agents and services never manage, whatever their roles, and a person
never reads a value. An earlier version stays readable for the overlap
(`SetSecretOverlap`, 24 h by default) and then goes at the next write.
A new version publishes `secrets.rotated.{name}` (`{name, version}`) on
the account's collector connection; without collectors the notice is
skipped and logged. The audit's `transport` is `nats` for a request the
NATS bridge delivered (its `X-Transport` header and `nats:` remote
address together), `https` otherwise, `local` for `ImportSecret`, which
writes a version only when the values differ (`import:{source}`). The
routes that carry credentials or values (pair, sign-in, renew, minting a
pairing token, `PUT` of a secret, its value) are tagged `Auth`, so the
assistant never calls them.

### Telegram links and TOTP (telegram.go, totp.go)

`docs/TELEGRAM.md` sections 2 and 3 are the reference. A host turns links
on with `EnableTelegram(admin.TelegramOptions{MayLink})` and names its bot
with `SetTelegramBot`; it spends `/start CODE` with `RedeemTelegramCode`
and finds who wrote with `TelegramLinkFor` (whose `PublicKey` is the
user's `ai.Caller.UserID`). TOTP is always on: users enrol from the
console's profile page, a host checks a code with `VerifyTOTP` (a step
once, five failures in 15 minutes lock for 15). Link codes and TOTP
secrets are kept as a SHA-256 and sealed with the secrets key; the
routes (`/api/v1/telegram...`, `/api/v1/users/{me,id}/totp...`) are
tagged `Auth` and in `aiDeniedRoutes`.

---

## 4. Identity model (user)

Pure data/crypto; no storage, no HTTP. Everything is a NATS nkey identity
with JWT claims.

- `UserBase{ID, Roles, PublicKey, Claims, Token, Seed, AccountID,
  TokensValidAfter}`; `User` adds email/name/OAuth/profile fields and
  `Groups`, what the identity provider named at the last federated sign-in
  (section 3, "Groups of a federated sign-in"; they authorize nothing). Store ID
  is `"{accountID}:{email}"` (`GetID()`); the NATS public key is separate.
  `Token` is no longer written: `UserBase.MintToken(kp, ttl)` mints a JWT
  with an expiry when one is needed. `TokensValidAfter`
  (`tokens_valid_after`, Unix seconds, 0 for never set) refuses every
  token issued before it.
- `NewUser(userConfig, accountSigningKeyPair) (*User, *UserPassword, error)`
  -- bcrypt cost `user.PasswordHashCost` (`DefaultPasswordHashCost`, 12;
  tests set `bcrypt.MinCost` in a TestMain). `ValidatePassword(hash, pw)`.
- Tokens: `NewUserToken(user, minutes, keyPair)`,
  `user.CreateToken(minutes, keyPair)`,
  `ValidateUserToken(token, accountPublicKey) (*UserClaims, error)`
  (errors when issuer != that account key).
  CAVEAT: `DecodeUserClaims` does NOT populate the custom `User`/`Roles`
  fields from the JWT (the roles appear only as claim tags) -- role checks
  must go through the store (`GetUserByPublicKey` + `HasRole`), which is
  what `Auth.RequireRole` does. `GetUserByPublicKey` falls back to `agent`
  and `service` records, but the wrappers let through users (records with
  an e-mail address) only, so an agent's or a service's roles open no
  wrapper.
- NATS subject permissions: `UserConfig.Permissions *NATSPermissions`
  (`publish_allow|publish_deny|subscribe_allow|subscribe_deny`) is written
  into the JWT and enforced by the controller; nil means unrestricted.
  `ReadOnlyAPIPermissions(services...)` = `BaselinePublishSubjects()`
  (`_INBOX.>`, `$SRV.>`, `sys.metrics.>`) plus
  `APIPublishSubjects(service, "GET", "HEAD")`. Once an allow list exists
  everything else is denied, so always include the baseline. Every JWT
  with a publish allow list has its `sys.log.*` and `sys.ai.*` subjects
  replaced by `user.OwnPublishSubjects(publicKey)`: `sys.log.*.{pk}`,
  `sys.ai.usage.*.{pk}` and `sys.ai.heartbeat.*.{pk}`
  (`user.OwnPublishAllow`; from v0.40.0 no longer `sys.log.agent`); an agent's session JWT
  logs under `sys.log.agent.{pk}` alone (`user.AgentLogSubject`), never a
  service's name. A user's JWT
  (`User.MintToken`, `UserBase.MintUserToken`: sign-in, `UserToken`, the
  user's credentials file) without a publish allow list is denied
  `sys.log.>` and `sys.ai.>` (`user.UserSessionPermissions`): a user
  publishes no logs or usage. One without the administrator role has allow
  lists too (`user.MemberSessionPermissions`; section 12, "Who may
  listen"). Every agent's JWT has both allow lists too
  (`user.AgentSessionPermissionsFor`), and so has the JWT of a service's
  credentials file (`user.ServiceFilePermissions`), so the sender of a log
  line or usage record is proved for all of them. A service session inside
  the admin's process carries the service's permissions as written, nil
  for none; the sender of a usage record is proved by its signature,
  whatever its JWT allows (`docs/AI.md` section 11), and so is the sender of
  a log line once its identity has signed one (section 7).
  `UserBase.Reissue(accountKeyPair)` rebuilds the claims from the current
  `Roles` and `Permissions` for the same nkey and keeps no token.
- Roles: `RoleAdministrator|RoleUser|RoleViewer`; `HasRole` accepts legacy
  plurals (administrators/users/viewers). What they mean, for users:

  | Role | May |
  |---|---|
  | `administrator` | Everything in its account: its users, invitations, services, agents and secrets. In the ADMIN account it is the super administrator, over every account. |
  | `user` | Read and write the account's data (every `Bearer` route). |
  | `viewer` | Read (`user.ReadOnly`; section 1, "A viewer reads only"), and change its own sign-in and profile. |

  A super administrator is not a fourth role but the administrator of the
  ADMIN account; it may sign in through the account's identity provider
  like any user. Roles are for people. A machine is a `service` or an
  `agent`: no role wrapper lets it through, and what it may do is its NATS
  permissions and the grants a product gives it. A link between
  installations is a machine's (a node's user, docs/NODES.md), never a
  person's credentials: a person who acts across it is carried as data and
  recorded, and the other side decides by what it shares.
- `Account`/`Operator` with `New*`, `GetSigningKeyPair()`.
- `Service`/`Agent` (also nkey users); `Service.Credentials()` and
  `Credentials{AccountID, JWT, Seed, TrustedAccounts, PrivateKey,
  Certificate, CA, Expires}` -- what `ServiceCredentials` returns for
  messenger bootstrap; `Expires` is when `JWT` expires.
- `Invitation` (token, TTL default 72h, status pending/accepted/expired/
  revoked, `CanBeAccepted()`), `OAuthIdentity`/`OAuthState` (Google),
  `Activity` (login/lockout accounting; `Locked` holds for
  `LoginLockDuration` from `LockedAt`, `FirstFailedLogin` starts the
  count's window).

---

## 5. Process composition

**supervisor** -- named long-lived goroutines with ready/close barriers:

```go
svisor := supervisor.NewSupervisor()
rc := svisor.Register("admin-server")
go adminServerRoutine(c, rc)
svisor.Get("admin-server").WaitReady()   // dependency ordering
svisor.WaitAllReady()
// shutdown: svisor.SignalAllClose(); svisor.WaitAllClose()
```

The routine contract every service follows:

```go
func xRoutine(c *config.Config, rs *supervisor.RoutineSupervisor) {
    defer rs.Done()
    // construct; go srv.Start()
    // poll srv.Ready() on a 10ms ticker, abort on <-rs.HasBeenClosed()
    rs.SetReady()
    <-rs.HasBeenClosed()
    srv.Close()
}
```

Typical routine names: ui-server, admin-server, controller-server,
proxy-server, queue-server, media-server, proxy.
Dependency edges: controller waits on admin; queue/proxy wait on
controller; media/proxy wait on admin.

**controller** -- embedded NATS server with JWT auth: trusts the operator
JWT and resolves account JWTs from the admin service's
`/jwt/v1/accounts/` URL.

```go
controller.NewController(controller.ControllerConfig{
    Application,                            // app.name, for log lines
    Port, OperatorJWT, SystemAccountID,
    MonitorPort, MonitorHost,               // monitoring listener (no sign-in); MonitorHost empty is 127.0.0.1 (DefaultMonitorHost)
    ResolverURL, ResolverServerName,        // ServerName = SNI through a TCP proxy
    KeyFile, CertFile, CAFile, InsecureSkipVerify,
    NoClientCertificates,                   // ask NATS clients for no TLS certificate
    JetStream, StoreDir,                    // off by default; StoreDir required when on
    JetStreamMaxMemory, JetStreamMaxStore,  // bytes over all streams; 0 lets the server choose
    JetStreamDomain,                        // empty is the default domain
    HandshakeFirst, HandshakeFirstFallback, // TLS before INFO; INFO after 300 ms for clients that wait
    ExternalCertPEM, ExternalKeyPEM,        // a second pair, served to clients whose SNI names it
    WebsocketPort,                          // NATS over WebSocket, TLS, no client certificate
    LeafPort, LeafHandshakeFirst,           // leaf listener for nodes (docs/NODES.md); nil follows HandshakeFirst
    LeafRemotes,                            // []LeafRemote: links this server opens to hubs
})
// Start() blocks until ReadyForConnections (Fatal on 10s timeout); Close()
```

The server runs with `NoSigs`: it leaves SIGINT and SIGTERM to the hosting
process, which must call `Close` in its own shutdown order. `cmd/admin`
closes the collectors, the gateway, the queue server, the service
sessions, the admin server and then the controller.

The server's own lines go through the controller's logger (component
`nats-server`): notices at info, warnings at warn, errors and fatals at
error. Debug and trace are off, so no line holds a payload. An inbox
subject keeps `_INBOX` and, when more tokens follow, the next one (an
agent's public key); the rest becomes `*`. Each line is cut to 1,024
bytes. Once the server is ready, at most 10 lines a second of each kind
are written: permission violations, refused connects (authentication),
connections that fail before their connect (TLS handshakes, parse and
read errors), and the rest. A flood of one kind never hides another. The
excess is counted in one warn line a minute per kind (`kind`, `dropped`). A refused
client and a publish or subscribe outside a client's permissions each
leave one error line (`controller/serverlog_test.go`).

JetStream is off unless `JetStream` is set, so a product that does not ask
for it runs as before. Its config keys are `controller.jetstream`,
`controller.store_dir` (`cmd/admin` defaults it to
`{app.root_path}/jetstream`), `controller.jetstream_max_memory` and
`controller.jetstream_max_store` (bytes; 0 is three quarters of system
memory and the disk space available), and `controller.jetstream_domain`.
Streams live in `{StoreDir}/jetstream` and survive a restart on the same
directory. A client in a tenant account uses JetStream with its own user
JWT; with a domain set it addresses `$JS.{domain}.API` (for example
`jetstream.NewWithDomain`). `controller/jetstream_test.go` runs the whole
path: admin server as URL resolver, a tenant's work-queue stream across a
controller restart, and an account migrated while the controller runs.

The resolver connection trusts the system roots plus `CAFile`, so an admin
server with a private or self-signed certificate verifies as long as that
certificate (or its CA) is the configured `security.ca_file`.
`InsecureSkipVerify` should not be needed outside throwaway setups.

By default a NATS client must present a TLS certificate signed by `CAFile`
and good for client authentication, on top of its user JWT.
`NoClientCertificates` (`controller.no_client_certificates` in
`cmd/admin`) drops that layer: the server still serves TLS with its own
certificate, asks clients for none, and authenticates every client by its
user JWT and nkey as before. Set it where clients have no such
certificate. An OpenShift service-serving certificate is for server
authentication only, and the server refuses it in the TLS handshake
(`x509: certificate specifies an incompatible key usage`), before it looks
at the JWT. The messenger client sends its certificate only to a server
that asks, and may have none. The resolver connection is the same either
way. `controller/clientcert_test.go` pins both modes.

For agents that reach the controller from outside
(`docs/AGENT_PAIRING_AND_SECRETS.md`): `HandshakeFirst` lets a client start
TLS before the server's INFO, as a passthrough route needs, while clients
inside that wait for INFO still get it after `HandshakeFirstFallback`.
`ExternalCertPEM` and `ExternalKeyPEM` add a second pair after the service
pair; Go's TLS stack picks the first pair whose names match the client's
SNI and the first pair when none does, so the service pair stays the
default and the external one answers only its own names. The resolver
presents the service pair alone. `WebsocketPort` serves NATS over
WebSocket with `CertFile` and `KeyFile` (and the external pair by SNI), no
client certificate, and operator-mode JWT authentication.
`controller/external_test.go` covers the three.

Leaf links (`docs/NODES.md` section 1, `controller/leaf.go`): `LeafPort`
opens a leaf listener with the client port's TLS config (the service
pair, the external pair by SNI, a client certificate unless
`NoClientCertificates`) and TLS first per `LeafHandshakeFirst`, which
follows `HandshakeFirst` when nil and keeps the same fallback. With the
leaf port open, the WebSocket port also takes leaf links on `wss://`
(nats-server routes the `/leafnode` upgrade to them). Each `LeafRemote`
binds one local account (never the system account), signs from memory
with its `JWT` and `Seed` through nats-server's signature callback (no
credentials file), presents `CertPEM`/`KeyPEM`, trusts `CAPEM` (the system
roots without it), checks the hub's name against `ServerName` or the
URL's host, ignores the URLs the hub advertises, and reconnects every
second, so a node starts with its hub down. `ValidateLeafRemotes` runs the
same checks as `NewController` without starting anything; errors name the
field, never a value. A remote's `DenyImports` also drops what the node
sends once the hub announces an overlapping wildcard (nats-server
v2.15.1), so the link restricts the hub's leaf user instead: publish
`node.{name}.status`, `node.{name}.event.>` and `node.{name}.reply.>`,
subscribe allow `$LDS.>` and `node.{name}.call.>`.
`controller/leaf_test.go` runs two servers under two operators.

OperatorJWT/SystemAccountID come from config or, in the all-in-one
process, from `adminServer.GetOperatorJWT()` / `GetSysAccountID()`.
The standalone `cmd/admin` does the same when `controller.embedded = true`
and `controller.port` is set: it starts the controller after the admin
server is ready (the controller fetches the system account JWT from
`/jwt/v1/accounts/` at startup), passes `controller.monitoring_port` to
`SetMonitoringPort`, and its host, if any (`controller.monitoring_host`),
to `SetMonitoringHost` and the controller's `MonitorHost`; the Services
page's proxies dial 127.0.0.1 for an empty or unspecified host. The
monitoring listener binds `controller.MonitorHost`, 127.0.0.1 when empty
(v0.39.0), so its pages, which need no credential, are reached from the
machine or the pod alone; read them through the admin's proxy or
`kubectl port-forward`. With `admin_server.messenger = true`, connects
its own messenger client. Whenever a controller is configured it also
feeds the Logs and Store metrics pages (the console labels `num_keys`
"Keys, estimated", with the store's definition as its tooltip: superseded
and deleted keys count until compaction, memory tables only after a
flush): `adminServer.StartCollectors`
(`admin/collectors.go`) subscribes to `sys.log.>` and `sys.metrics.>`
once per account, as that account's `log_collector` service user, and
follows accounts as they are created and deleted. Each collector
connection runs on that identity's service session (section 3), so its
JWT is renewed. NATS accounts isolate
subjects, so a single SYS subscription would never see a host agent or a
tenant-scoped service publishing inside its own account. On top of that,
`cmd/admin/collectors.go` attaches SYS-account publishers to the admin and
controller loggers and starts a periodic metrics publisher for `admin.db`,
`logs.db`, and `metrics.db`. Without both the stores open but stay empty.
`GET /api/v1/logs` and `/logs/count` (super admin) filter by `service`,
`host`, `level` (lowercase; that level and every one above it, so `warn`
is also `error` and `fatal`), `account` (the account the entry arrived in),
`search` (substring on the message), and a
time window: `since` and `until` take RFC 3339, Unix seconds or
milliseconds, or a duration such as `15m` meaning that long before now.
The list route pages with `limit` (default `DefaultLogLimit`, 200; at
most `MaxLogLimit`, 1,000, and a 400 above it) and `offset`, newest
first. `GET /api/v1/logs/summary?by=message|service|level|
host|component|account&limit=10` returns the largest groups under the same
filters, the one-call answer to "which messages are most common". These
routes are the assistant's `admin_list_logs`, `admin_count_logs`, and
`admin_summarize_logs` tools, so their OpenAPI descriptions are what the
model reads.
With `admin_server.nats_api` (default true once a controller is
configured) the admin API is also served over NATS as `admin_service` on
those same per-account connections (section 12).
`logging.level` from the config is applied at startup. `admin -init`
writes the controller section into a development profile on the two ports
after the admin port, with JetStream on, and keeps `security.ca_file` pointed at `trust.pem`,
a bundle of the localhost certificate plus the dev root and intermediate
CA, so the controller accepts agent certificates and agents trust it.

The host agent (`host.Agent.Start`) connects to `controller_url` from its
registration with the credentials the admin server issued and publishes
its loggers' events as service `agent` on `sys.log.agent.{publicKey}`
inside its tenant account; `agent/run.go` attaches the command logger too. The agent
configuration's `ca` carries the issuing chain plus the admin server's
own CA (`security.ca_file`), which is what the agent needs to verify the
controller. A configuration saved without `controller_url` runs with
local-only logging and says so; `./run-agent.sh` re-registers such a file.
With `jwt_expires_at` in the configuration, `Start` also renews the JWT at
half of its remaining lifetime (`host/renew.go`: `POST
/api/v1/agents/renew` with the bearer and `host.RenewProof`, a reconnect
with the new JWT, a retry every minute); `Agent.JWT()` reads the current
one. `StartWith` leaves renewal to its caller.

With `queue_server.port` set as well, `cmd/admin/queue.go` runs the job
queue relay (section 9) in-process as the `queue` service account, adds
its `queue.db` to the metrics publisher and its logger to the log
publishers, and the admin publishes it as `queue_service`. With
`queue_server.nats_api` (default true) its API is served over NATS as
`queue_server` inside the `queue` account. `admin -init` seeds it on the
port after the monitoring port.

**host** -- host facts (`host.GetHostname()` FQDN, `host.ErrHostnameTimeout` when the resolver takes longer than two seconds) and the on-host agent
(`AgentConfigFromFile`, `NewAgent`, `Start`) with SR-IOV PF/VF management
on Linux.

**agent** -- the headless agent CLI built on `host`, for a host or a pod
(`docs/AGENT_PAIRING_AND_SECRETS.md` is the contract). A product ships its
own binary by branding the command and naming its directories:

```go
import "github.com/bboxsys/platform/agent"

func main() {
    if err := agent.Execute(agent.Options{
        Name:       "acme-agent",              // binary name, logger application
        ConfigDir:  "/etc/acme-agent",          // default: ~/.config/blackbox, /etc/blackbox with --as-service
        SecretsDir: "/run/acme-agent/secrets",  // default: {config dir}/secrets
        Run:        runProduct,                 // optional: the product's own work on the connection
        Version:    version,                    // optional: reported to the admin
        // Live, RunOffline: Run takes a changed section, and an Env without the hub
    }); err != nil {
        os.Exit(1)
    }
}
```

`agent.NewCommand(opts)` returns the cobra root. Its persistent flags are
`--config` (the configuration file), `--config-dir`, `--as-service` and
`--ca-file` (certificate authorities to trust besides the system roots and
the configuration's `ca`). The configuration directory is `--config-dir`,
else the directory of `--config`, else `Options.ConfigDir`, else the
platform default; the file is `--config`, else `{config dir}/{Name}.json`
when the product sets `Options.ConfigDir`, else
`{config dir}/blackbox-agent.json`; the secrets directory is
`--secrets-dir`, else `Options.SecretsDir`, else `{config dir}/secrets`.
The subcommands:

- `pair TOKEN` redeems a pairing token from the console (`bbp1.` plus
  base64url of `{u, a, s}`): `POST {u}/api/v1/agents/pair` with
  `X-Blackbox-AccountID: a`, and writes the `AgentConfiguration` answer
  to the configuration file (0600, replaced by rename).
- `run` reads that file, connects, and blocks until SIGINT or SIGTERM.
  It tries the configuration's `transports` in order (`nats`, then
  `websocket`, then `https`; a configuration from `register` has only
  `controller_url`), three attempts each, and from a later transport tries
  the first again every five minutes. It renews the JWT at three quarters
  of its lifetime (`POST /api/v1/agents/renew` with the JWT as bearer, or
  with the seed's proof once it has expired), writes it back into the file
  (other keys untouched, 0600) and reconnects NATS with it
  (`messenger.Client.SetJWT`, `Reconnect`). A write to the file by anyone
  else restarts the agent with it. With `--signin kubernetes --admin-url
  URL [--token-file F]` (default the pod's ServiceAccount token) it signs
  in instead (`POST /api/v1/agents/signin`), keeps the configuration in
  memory, and signs in again before each expiry, reading the token file
  afresh. The granted secrets are read at `{secrets-dir}/{name}/{key}`:
  `{name}` is a relative symbolic link to `.{name}.{version}/`, which
  holds the keys (0600) and `.version` (directories 0700). A new version
  is written in full in its own directory, the link replaced by a rename
  and the previous directory removed, so the keys change together; a
  plain `{name}/` directory of the older layout is replaced at the first
  sync. A secret no longer granted loses its link and directories. Over NATS the agent follows
  `secrets.rotated.>` and reads the list again on every reconnect; over
  HTTPS it polls `GET /api/v1/agents/me/secrets` every 60 s, and three
  failed polls in a row send it back to choosing a transport. Its admin
  calls go over the chosen transport: natsapi on a NATS connection, else
  HTTPS with the JWT as bearer and `X-Blackbox-AccountID`. A NATS
  connection is pinged every 20 s and dropped when two pings go
  unanswered; three failed reconnects close it and the agent tries the
  transports after it, as at start. It records how it is connected in
  `{config dir}/status.json` (no secret in it). With `--bearer-file PATH`
  it writes the current JWT there (the JWT alone, 0600, replaced by
  rename) after each sign-in and renewal, and removes it when it stops.
  With `--bearer-file NAME=PATH`, once for each service, PATH holds a
  token that is good at the service NAME alone.
  The first time it holds a JWT, has written the bearer files (when set)
  and a sync has written every granted secret, the status gains
  `"ready": true`.
- `secret get NAME [KEY]` prints one value as is from the files (KEY may
  be left out when the secret has one key); without the files it reads the
  value once with the paired configuration and writes nothing.
  `secret list` prints names and versions from the files, else the
  granted list. `status [--json]` prints name, kind, account, public key,
  JWT expiry, transport and readiness, and the product's report when
  there is one (`Env.Report`). `status --check` prints nothing and
  exits 0 when the status file says ready and its `pid` runs, 1
  otherwise (a startup probe).
- `register -a <accountID> -u <adminServerURL> -t <token>` is the older way
  in for a super administrator: it POSTs `{account_id, hostname, host_id}`
  to `/api/v1/agents/configuration` and writes the answer to the
  configuration file.

Every connection verifies the server against the system roots plus the
configuration's `ca` and `--ca-file`; nothing skips verification, so
`pair` and `register` against an admin server on the internal PKI need its
CA in `--ca-file`. No log line carries a token, a seed, a key or a secret
value. The PF configs of a configuration are applied at each start.
`cmd/agent` is the unbranded build; a product wraps it under its own name.

**The run hook.** `Options.Run func(ctx, *agent.Env) error` is the
product's own work. `run` calls it in its own goroutine once a connection
is up and the product section was read (`GET /api/v1/agents/me/config`
over the link), cancels and waits for it before any teardown (a lost
link, a changed configuration file or identity, the first transport
back, a stop), calls it again when the section's version changes
(`agents.config.{key}` over NATS, a read on every reconnect, a
five-minute poll over HTTPS), and 30 s after an error return while the
connection lasts; nil is "nothing to do" until one of those events. A
panic counts as an error. Without a transport it is not called.

```go
func runProduct(ctx context.Context, env *agent.Env) error {
    var cfg productConfig
    if env.Config != nil {
        if err := json.Unmarshal(env.Config, &cfg); err != nil {
            return err                              // logged; called again in 30 s
        }
    }
    c, base, err := env.Client("knowledge_server", cfg.KnowledgeURL) // natsapi on NATS; HTTPS base else
    if errors.Is(err, agent.ErrNotOverHTTPS) {
        return nil                                  // wait for a NATS connection
    }
    s, err := schedule.Parse(cfg.Every, time.Local)
    if err != nil {
        return err
    }
    schedule.Run(ctx, s, func(ctx context.Context) {
        // requests to base+"/api/v1/..." carry the bearer and account
        env.Report(map[string]any{"last_run": time.Now().UTC()})
    })
    return nil
}
```

`Env` carries `Name`, `AccountID`, `PublicKey`, `Config` (nil when
none), `Version`, `Transport`, `NATS` (nil over HTTPS), `SecretsDir` and
`Logger`. `Token()` is the current JWT. `Client(service, httpsBase)`
answers a client and its base: natsapi to `nats://{service}` on NATS,
`httpsBase` with the agent's CA bundle over HTTPS (or
`ErrNotOverHTTPS` when it is ""); every request carries the bearer at
send time and `X-Blackbox-AccountID`, and the client has no timeout of
its own. `Report(v)` writes a JSON object of at most 16 KiB under
`product` in the status file; `status` prints it under a `product`
heading and `status --json` returns it.

The agent keeps a copy of the section (`{config dir}/section.json`, 0600;
`--section-file`, `--no-section-copy`), which names the agent it is of. With
`Options.RunOffline`, after 30 s without a good read of the section and until
there is one, it calls `Run` with the copy, `Env.Offline` set, `Env.NATS` nil
and `Env.Client` answering `ErrOffline`, while it was read less than
`--section-max-age` ago (`Options.SectionMaxAge`, 24 h) and the admin has not
refused the agent (401). Without it `Run` is called on a connection alone. With `Options.Live` a changed section is
delivered on `Env.Sections()` and `Run` goes on; `Env.Applied(version,
generation)` says which one it runs. While connected the agent reports
that, `Options.Version` and the last `Report` to the admin
(`POST /api/v1/agents/me/status`) on a change and every 60 s. The rules are
in `docs/AGENT_PAIRING_AND_SECRETS.md`, "The copy, live sections and the
report, on the agent".

**schedule** -- cron-style schedules for products (no third-party
dependency): `schedule.Parse(spec, loc)` reads five fields (minute,
hour, day of month, month, day of week; lists, ranges, steps, `jan`..`dec`,
`sun`..`sat`, 0 or 7 Sunday, cron's either-day rule) or `@every D` (at
least 1m), `@hourly`, `@daily`, `@weekly`; `Schedule.Next(after)` is the
next instant in `loc` (UTC when nil), skipping local times a clock change
skips and running a repeated one once; `schedule.Run(ctx, s, fn)` calls
`fn` at each, never two at once, without catching up missed runs, and
waits for a running call when `ctx` ends.

`api METHOD PATH` calls any service's HTTP API over the controller with
the agent's own credentials (section 12): `--data` takes inline JSON,
`@file`, or `-` for stdin, `--service` picks the target (default
`admin_service`), `--header 'Key: value'` repeats, and `--timeout` bounds
the wait per response message. The body goes to stdout, the status line
to stderr, and the exit code is 1 for a status of 400 or more, a path
outside `/api/`, or no responder. A service other than the admin server is
sent a token made for it alone where the admin server makes such tokens
(`Options.Audiences`, [INSTALLATION.md](INSTALLATION.md), section 15).
`services` lists what answers the nats
micro `$SRV.INFO` request in the agent's account, one line per service
with its endpoint subjects, or the raw documents with `--json`. Both read
the configuration file and connect over its first `nats` or `websocket`
transport that answers.

What the agent may do is decided at registration. The configuration
request accepts `roles` (roles an agent carries open no admin route: the
wrappers let through users only) and
`permissions` (a `NATSPermissions` allow list the controller enforces,
for example read-only access to one service). Re-registering an existing
host with either field updates the agent and reissues its token;
re-registering without them leaves it untouched. The same fields exist on
`POST /api/v1/services` and `POST /api/v1/agents`.

The registration endpoint is super-admin only (`RequireSuperAdmin`), reads
the account from `X-Blackbox-AccountID`, and signs the per-host certificate
with the admin server's intermediate CA, so
`admin_server.intermediate_{ca,cert,key}_file` must be configured or the
server returns 500 with "no intermediate CA configured". `admin -init`
seeds a development root and intermediate in the profile directory and adds
those keys to the TOML, and `./run-agent.sh` exercises the whole flow
against `./run.sh`: it logs in as the default super admin, registers with
that account's ID and session token, writes
`~/.config/agent-test/blackbox-agent.json`, and runs the agent.

---

## 6. Config

`config.New(kind)` (kind "user" -> ~/.config/blackbox, "service" ->
/etc/blackbox, "test" -> ~/.gounittests) + `FromFile()` loads
`blackbox-server.{toml,json,...}` into `c.V` (viper). Precedence:
`--config` flag -> `$BBOXSYS_CONFIG` -> default path. Services read keys
directly (`c.V.GetString("admin_server.url")`) rather than unmarshalling.

`ConfigTemplate` + `DefaultConfig(fqdn, kind, adminPort)` +
`WriteToDisk[TOML]` generate the initial config (used by `init` commands).
Sections: app (name, root_path, per-service URLs, account credentials),
admin_server (host, port, admin email/temp password, OAuth, SMTP, invites),
ui/proxy_server/queue_server/host_server/blackbox_server/media_server
(ports + per-service options, queue_server's host), controller (NATS ports, account server,
operator, JetStream), security (browser + internal cert/key/ca files), lets_encrypt
(provider, domains, challenge type, dns credentials, cert cache,
apply_to list), proxy (SNI routes), logging, metrics.

---

## 7. Logging and telemetry

`logger.NewLogger(application, component)` -> `Debug/Info/Warn/Error/
Panic/Fatal(msg string)`, `LogRequest` middleware, `SetLevel`,
`ZeroLogger()`. `LogRequest` writes each request's path, never its
query, through `logger.LoggablePath`: every byte JSON would escape or that
is not printable ASCII is percent-encoded (a path from `EscapedPath`
changes only at '&', written %26), a platform API key or gateway key in it
is cut to its prefix (`logger.RedactKeys`, for any other caller's word on
its way to a log too), and the result is cut to
`MaxLoggedPathBytes` (2,048), so the line's JSON is no longer than that. A
handler whose path can carry a token calls `logger.LogPath(r, template)`
and the line names the template. `OmitQuery` is deprecated and does
nothing. A server that writes a request line of its own beside
`LogRequest`'s wraps the request with `logger.TrackPath(r)`, which returns
the request and a function giving the same path, honouring `LogPath`.
natsapi's `natsapi: request` line does this. An inbound `X-Request-Id` is
kept only when it is 1 to 64 characters of `[A-Za-z0-9._-]`. Otherwise a
generated id replaces it on the request, on the response and in the line.

The lines of refused requests are bounded by client address
(`clientip.FromRequest`, so by the trusted proxies; an IPv6 address counts
by its /64). A request is refused when it is answered 4xx, or 503 where the
handler said why with `Logger.RefusedE(r)`; any other 5xx is a fault and is
always written. The first hundred of an address
in a minute have their lines at info: the access line, and the one that
`RefusedE` starts. Those after it have them at debug and are counted, and
once a minute a warning for each address and status says how many:
`refused requests counted, not written one by one`, with `clientIP`,
`status` and `count`. 256 addresses a minute are counted on their own, the
ones after them together, as `other addresses`. A request over NATS, or
of a tool in the process, has no address and is always written; one served
inside another is refused, written and counted on its own. Start the line that says why a request is
refused with `RefusedE(r)` in place of `InfoE()`; where the line has another
level, or the code has the request's context alone (a `SignInVerifier`), with
`RefusedLevelE(ctx, level)`. A server that closes writes
what it has counted (`Logger.WriteRefused`). A handler whose requests are
counted in a line of its own calls `logger.LogCounted(r)`, and the access line
of an answer without an error is at debug, as the admin server's for
`POST /api/v1/identities/resolve` is (`identities resolved`).

`AttachPublisher` (and `AttachHook` + `NewNATSHook(&NATSHookOptions{Publisher,
Service, Component, MaxPerSec})`) mirrors log events to NATS,
rate-limited and fire-and-forget, on `sys.log.{service}.{publicKey}`, the
key being what the publisher's `PublicKey()` method answers
(`*messenger.Client`: the key of its seed). A publisher without the
method, or with an empty key, publishes nothing, since the collectors
refuse a subject without the key; its lines stay on the console.
`*messenger.Client` signs each line with its key (`messenger.SenderMsg`), in
the goroutine that publishes it, so the caller does not wait for it; the
client's `Close` waits for the lines it is signing
(`TestCloseWaitsForWhatIsBeingSigned`). A publisher of your own that has the
seed does the same.

A logger keeps its last 200 lines (256 KiB) while it has nowhere to publish:
before `AttachPublisher`, and while the publisher is disconnected. They are
published once it can, each with the time it was written in the field
`writtenAt`. So call `StartCollectors` before `AttachPublisher`: what a
service logged while it started is then in the log store. Lines that could
not be kept, and lines over the rate limit, are counted in a warn entry,
`logger: lines not published`. `Fatal` waits up to a second for its line to
leave the process. A crash of the Go runtime itself writes no line; a
monitor sees it as a new start.

Third-party libs with their own logging get adapters
(see `letsencrypt.NewLegoLogger`).

`logentry.LogEntry{ID(ulid), Timestamp, Service, Level, Message,
Component, Hostname, Fields, Account, Sender, Truncated}` with
`NATSSubjectFor(service, publicKey)` ("" for an empty key),
`NATSSubject(service)` (the legacy form, refused by the collectors since
v0.40.0) and
`NATSSubjectWildcard` (`sys.log.>`). The admin's collectors subscribe in
every account, but for those the host keeps (`EnsureHostAccount`). A line is
taken as the sender's whose key ends its subject:
- a signed one (header `X-Sender-Signature`) when that key signed it, else it
  is dropped with reason `sender`;
- one without a signature until that identity, on record in the account, has
  signed a line to the running admin server, and is dropped with reason
  `sender` from then on. So agents and services of a version before v0.71.0,
  which do not sign lines, are collected as before;
- at most 500 failed checks a second under one key and 1,000 in an account.
  Past that, signed lines under the key, or in the account, are dropped with
  reason `rate` until the next is due.

A signature says who wrote a line, not how often it was sent: the collector
keeps none, and stores what arrives twice twice. A line dropped here costs the
identity its subject names nothing of its rate.
A signature and its check cost about 0.12 ms of processor time each on a
2.3 GHz Xeon D (`BenchmarkLogLine`): a quarter of a core for an account at its
full rate. What is taken goes to `LogStore.Collect(accountID,
subject, data)`. `Collect` stores the entry as the hub decides, not as the
publisher claims:
- the subject is `sys.log.{service}.{publicKey}` (the legacy
  `sys.log.{service}`, `sys.log.agent` included, is dropped with reason
  `subject`);
- at most 1 MiB;
- per sender 100 entries a second with a burst of 300, per account 1,000,
  checked before the message is decoded (the usage collector does the
  same);
- the subject's service must be the entry's;
- the fields hold at most 1,024 values (keys and array elements at every
  depth) nested at most 16 deep, or the entry is dropped;
- a new ULID of the hub's clock as id and key, the arrival as timestamp,
  and the account and the subject's key as account and sender;
- control characters become U+FFFD;
- an entry over `logentry.MaxEntryBytes` (16 KiB) is cut and marked
  truncated.

`LogStore.LogEntriesAfter(LogPageQuery)` reads forward from a cursor, for a
reader outside the process that must miss nothing (package `fleet`).

What is dropped is counted, and one warn line, `collectors: dropped`, per
account and kind each minute names the account, the sender, the kind, the
reason and the count.

`storemetrics.StoreMetricsEntry{..., Metrics store.Metrics}` on
`sys.metrics.{service}`; `NewPublisher(service, []StoreInfo{{Name,
Store}}, interval, messengerClient, logger).Start()` snapshots every
store on a ticker; admin host feeds `MetricsStore().PutMetricsEntry`.

---

## 8. NATS client (messenger)

```go
mc, _ := messenger.NewClient(&messenger.ClientOptions{
    Application, Component, AccountID,
    PrivateKey, Certificate, CA,      // mTLS PEMs
    JWT, Seed,                        // from admin ServiceCredentials
    ControllerURL,                    // tls://host:port, or wss://host:port for WebSocket
    HandshakeFirst,                   // start TLS before INFO (a passthrough route)
    ServerName,                       // TLS name when not the URL's host
    SystemRoots,                      // trust the system roots besides CA
    PingInterval, MaxPingsOut,        // notice a dead connection (zero: nats.go's)
    MaxReconnects, ReconnectWait,     // reconnects before it closes (zero: 600, 1 s)
    ReconnectForever,                 // never close: then every 30 s, auth refusals included
    InboxPrefix,                      // replies under this prefix (section 12, "Who may listen")
})                                    // Certificate/PrivateKey may be empty (WebSocket)
mc.Connect()                          // FATAL (exits) on failure
mc, err := messenger.Dial(opts)       // one attempt, the error answered (choosing a transport)
mc.SetJWT(jwt); mc.Reconnect()        // present a renewed JWT; reconnect with it now
mc.PublicKey()                        // the key of Seed, "" without one: the per-key log and usage subjects
mc.Publish(subject, obj)              // JSON-encoded conn
mc.Subscribe(subject, func(obj interface{}) {})   // typed handlers work too:
//   Subscribe(subj, func(subj, reply string, msg *SomeStruct) {})
mc.PublishRaw / mc.SubscribeRaw       // byte pipelines (logs/metrics)
mc.RegisterWorker(subject, cb)        // QueueSubscribe group "workers"
messenger.NewClientFromConn(nc, app, component)  // wrap an existing *nats.Conn
                                      // (embedded server, tests); no mTLS/JWT
```

Reconnect: retry-on-failed-connect (`NewClient`), 1 s between attempts,
at most 600 (ten minutes), then the connection closes. `MaxReconnects`
and `ReconnectWait` change both; the agent sets three, and a ping every
20 s with two outstanding at most, so it moves to another transport
within a minute or so. `ReconnectForever` never closes the connection:
after those tries it tries every `ReconnectForeverWait` (30 s), and a
refused authorization does not end it; a `host.Agent` whose JWT is
renewed sets it, so a renewal after an outage past the JWT's expiry
reconnects it. A process whose controller is in another one sets it too
(v0.68.0): `CollectorOptions.ReconnectForever`,
`ServerOptions.MessengerReconnectForever`, `gateway.Options.ReconnectForever`
([INSTALLATION.md](INSTALLATION.md#14-connections-to-a-controller-in-another-process)).
Who opened the connection closes it; nothing else ends the tries.

---

## 9. Asynchronous jobs

`job` is the message model, `worker` the receiving side, and `queue` an
optional relay service of a small job bus over the tenant's NATS account.
Three subjects carry it:

| Subject | Published by | Meaning |
|---|---|---|
| `job.request.{service}.{name}` | `Job.Dispatch` | A producer asks for the job to run; the queue relay records it |
| `job.queue.{service}.{name}` | `Job.Enqueue` (relay or producer) | Offered to the worker queue group; exactly one worker takes it |
| `job.status.{id}` | `Job.DispatchStatus` / `Worker.Run` | Progress for one job: `started`, `complete`, `error` (`waiting`, `cancelled` reserved) |

```go
// Producer
j := job.New("media", "thumbnail", thumbnailArgs{ItemID: id, Size: 256})
sub, _ := j.SubscribeStatus(mc, func(s *job.Status) { ... })   // optional
j.Dispatch(mc)      // through a relay that stores requests (package `queue`)
j.Enqueue(mc)       // or straight to the workers, no relay needed

// Worker process (any number; each job reaches one of them)
w := worker.New(&worker.Options{Service: "media", JobName: "thumbnail", MC: mc, Logger: l})
w.Run(func(j *job.Job) (string, error) {
    var p thumbnailArgs
    if err := j.DecodePayload(&p); err != nil { return "", err }   // payload arrives as generic JSON
    return render(p)                                              // result text goes in the complete status
})
// w.Subscribe(cb) is the raw form: cb reports status itself via w.DispatchStatus.

// Relay service: one per deployment, in its own supervisor routine
qs, _ := queue.NewQueueServer(&server.ServerOptions{
    Application, Component: "queue_server", HTTPPort, PrivateKey, Certificate, CA,
    Messenger: true, MessengerServerURL, MessengerJWT, MessengerSeed, TrustedAccounts,
    Metadata: map[string]interface{}{"storeLocation": root + "/queue.db"},
}, queue.WithIdentities(adminServer.Store()),   // bearer check follows revocations; qs.Auth() is the routes' Auth
   queue.WithAdminAccount(adminServer.AdminAccountID()))   // its administrators read every account's jobs
go qs.Start()            // relay + REST; qs.Ready(), qs.Close(), qs.GetBaseStore() for metrics
```

The relay (`queue.Queue`) subscribes to `job.request.*.*`, stores each job,
and republishes it with `Enqueue`; it subscribes to `job.status.*` and keeps
the latest status per job. Its REST surface, all bearer-authenticated,
through `qs.Auth()`, which `Start` keeps:
`POST /api/v1/queue` takes `{service, name, payload}` and answers
`{"status": "created", "id"}`; `GET /api/v1/queue` lists the account's jobs
with their latest status, oldest first; `GET /api/v1/queue/{id}` returns
one. The store (`queue.Store`) is also usable directly: `PutJob`,
`PutJobStatus`, `GetRecord`, `ListRecords`, `ListAccountRecords`.

**Whose job it is** (v0.54.0). A job records an account and a submitter
(`Job.AccountID`, `Job.Identity`; `account_id` and `identity` in JSON, left
out when empty), which travel to the worker and stand in every answer.

- `POST /api/v1/queue` writes the caller's own, from the checked bearer. A
  body with another `account_id` is refused (403), a super administrator's
  too; an `identity` in the body is ignored. An `id` of the caller's own
  choice that another account's job has, or one with no recorded account,
  or a status without a job, answers 409. `service`, `name` and `id` are
  each one subject token (400).
- A caller reads the jobs of its own account. Another account's job answers
  404 like an unknown one.
- A super administrator reads every job, and with `?account_id=` those of
  one account (ignored for anyone else). The server knows one only with
  `WithAdminAccount` and `WithIdentities(adminServer.Store())`; without
  either nobody crosses accounts, and the admin's Queue page shows the
  ADMIN account's jobs alone. An administrator's API key does not cross.
- A job with no recorded account is shown to super administrators alone:
  one stored before v0.54.0, or dispatched over NATS by a producer that did
  not set `AccountID`. It is not taken for a job of the account the relay
  is connected in.
- Over NATS the relay takes a request for an account the server serves and
  no other, and among those takes `AccountID` as the producer wrote it
  (below). It drops a request whose id is that of a stored job of another
  account, and one that names an account under an id known by its status
  alone (a job sent straight to the workers), whose result the account
  would otherwise read.
- Workers are not divided by account. All of them listen in the relay's
  NATS account, `job.queue.{service}.{name}` names no tenant, and the
  group hands each job to any one of them: a worker gets the jobs of every
  account the server serves, and any caller that may submit reaches any
  `service` and `name`. This is a line inside the host's own workers, not
  one a tenant can cross: a program connected in a tenant's NATS account
  hears no job, its own tenant's included, and what a worker reports is
  read over the API by the job's account alone. A worker that acts on a
  tenant's data takes the tenant from `Job.AccountID`, never from the
  payload, and refuses a job without one.

**Who reaches the queue's subjects over NATS** (v0.54.0). NATS tells a
subscriber nothing about who published, so who may publish and hear
`job.>` is the queue's first rule, and it is written in the JWTs of the
account the relay is connected in. What each side does with a message:

| Subject | Heard by | Taken on trust |
|---|---|---|
| `job.request.{service}.{name}` | the relay | the account among those served, the identity and the payload; the rest is checked (below) |
| `job.request.{account}.{service}.{name}` | the relay with `WithAccountRequests` | the identity and the payload; the account is the subject's |
| `job.queue.{service}.{name}` | the workers, in queue group `workers` | everything: a worker checks nothing of a job |
| `job.status.{id}` | the relay, `Job.SubscribeStatus` | everything but the id, which must be the subject's (the relay's check) |

| Identity of the queue's account | Publishes | Hears |
|---|---|---|
| A service session inside the admin's process | every subject | every subject |
| A program on credentials from `GET /api/v1/servicecredentials` | every subject, unless the service's permissions name others | the same |
| An administrator's user JWT (the queue in the ADMIN account: the super administrators) | every subject, but by its own deny list | the same |
| Any other user, an agent, a service's credentials file | none, unless an administrator wrote it in `publish_allow` | none, unless in `subscribe_allow` |
| An identity of another account, whatever its role or lists | none: accounts share no subjects | none |

An API served in the account does not widen this: it answers a call on an
inbox alone (`natsapi.ValidInbox`), so nobody has a service publish on a
`job.` subject by naming it as the reply. `admin/queue_subjects_test.go`
holds both tables on an operator-mode server.

A worker that is an agent or runs on a credentials file is given, for each
job it does, `job.queue.{service}.{name} workers` in `subscribe_allow` and
`job.status.*` in `publish_allow` (beside `user.MachinePublishSubjects()`,
which a list replaces). The group after the space matters: without it the
holder may also listen outside the group and read every such job without
taking it.

`cmd/admin` connects the queue in an account of its own ("queue"), which
holds no users unless somebody makes one there, so its publishers are the service sessions the process
opens there. A queue in a process of its own runs on a credentials file
whose permissions name `job.request.*.*`, `job.queue.*.*` and
`job.status.*`; whoever else holds identities in that account decides who
may publish.

What the relay checks on a request, whoever sent it; a refused one is
logged as a warning (its subject and the reason) and neither stored nor
offered:

- The body's `service` and `name` are those of the subject, so a producer
  allowed `job.request.media.thumbnail` alone runs nothing else. They, the
  `id` (made when absent) and the account are each one subject token.
- `account_id` is an account the server serves: one its bearer check
  trusts (`TrustedAccounts`, `qs.Auth().AddTrustedAccount`), read at each
  request. A request that names no account passes, and its job is a super
  administrator's to see. A bare `queue.Queue` sets `ServesAccount`
  itself; nil serves any.
- `queue.WithSubmitRule(func(j *job.Job) bool)`, when the host gives one:
  which account may ask for which `service` and `name`, over HTTP (403) and
  over NATS alike.
- A status is recorded only for the job its subject names.

Among the accounts it serves, the relay takes `AccountID` as the producer
wrote it, and `Identity` over NATS is never checked. To bind a producer to
its account, build the server with `queue.WithAccountRequests()`: the
relay then also takes `job.request.{accountID}.{service}.{name}`
(`Job.DispatchForAccount`), where the account is the subject's and a body
that names another is refused. Give the producer
`job.AccountRequestSubject(accountID, "*", "*")` in its `publish_allow` and
no other `job.request` subject, and a relay on a credentials file
`job.AccountRequestWildcard` in its `subscribe_allow`. The plain subject
stays served, so a producer moves when it is ready.

What stays open, and what closing it would take:

- `job.queue.>` and `job.status.>` go around the relay: whoever may publish
  the first runs a job no relay saw, under any account and past
  `WithSubmitRule`, and the second reports on any job, not only on one it
  was handed. Give the first to the relay alone and the second to workers
  alone, and count a worker allowed `job.status.*` as trusted with the
  status and the result of every account's jobs.
- Workers are not divided by account. That needs the account in the
  subjects workers use (`job.queue.{account}.{service}.{name}` and
  `job.status.{account}.{id}`), so a change in every worker and permission
  list, or a NATS account and a relay per tenant. Until then use
  `WithSubmitRule`, and check `Job.AccountID` in the worker.
- The relay cannot verify a submitter. That needs the request signed with
  the producer's key, or sent through the API, whose bearer is checked:
  `POST /api/v1/queue`, over NATS too, is the way in for a caller that is
  not trusted with the account's subjects.

None of this will be built here: package `jobs` (9.1) replaces this bus,
and a product that needs jobs divided by tenant moves to it.

The same REST surface is served over NATS as `queue_server` inside the
queue account when `ServerOptions.NATSAPI` is set (section 12), so a
worker or agent in that account can submit jobs, and read those of that
account, with `agent api POST /api/v1/queue --service queue_server`.

The admin SPA's Queue page (Platform section, super admins) is a table of
those records. It reads them through the admin server, which proxies
`GET /api/v1/queue` and `GET /api/v1/queue/{id}` to the `queue_service`
endpoint from its service endpoint map, forwarding the caller's bearer and
`X-Blackbox-AccountID` headers so the queue service authenticates the user
itself. Of the list's query it passes on `account_id` alone; the queue
service decides who may name an account. No endpoint published answers 503; an unreachable queue answers 502.

- `Run` publishes `started` before the handler and `complete` (with the
  returned string as `Result`) or `error` (with `Errors`) after; a handler
  panic becomes an `error` status and the worker keeps running.
- Handlers run on the subscription goroutine, one job at a time per
  process. Run more processes for more parallelism.
- IDs are ULIDs (`job.NewID`), so they sort by creation time. `Status`
  carries `Errors []string`; `StatusOptions.Errors []error` is flattened.
- Every call returns `job.ErrNotConnected` when the client has no NATS
  connection instead of panicking. Subscriptions are returned so callers can
  `Unsubscribe`.
- All three packages are product-neutral. Tests spin up an embedded
  `nats-server` and wrap the connection with `messenger.NewClientFromConn`;
  the queue tests build a `QueueServer` around that client and a temp store
  without TLS.

### Work queues on JetStream (workqueue)

`job` and `worker` ride core NATS: a job published while no worker listens
is gone. `workqueue` is the durable form, on a JetStream work-queue stream
(work-queue retention, file storage). A message stays in the stream until a
consumer acknowledges it, waits there while no consumer runs, and is
delivered again with backoff when a handler fails or stops answering. It
needs JetStream on the server and on the account. Like the job bus it knows
only subjects, message ids and bytes; what the work means is the product's.

```go
q, err := workqueue.New(ctx, nc, workqueue.Config{   // nc: a *nats.Conn, e.g. mc.Client.Conn
    Stream:   "MEDIA_WORK",
    Subjects: []string{"media.work.>"},
    // Duplicates (15m), MaxAge, MaxMsgs, MaxBytes, Replicas, Domain, Logger
})
dup, err := q.Publish(ctx, workqueue.Item{Subject: "media.work.thumb", MsgID: id + ":" + hash, Data: b})

c, err := q.Consume(ctx, workqueue.ConsumerConfig{
    Name:     "thumb",                // durable; processes with the same name share the work
    Subject:  "media.work.thumb",     // one consumer per kind of work
    OnFailed: func(ctx context.Context, f workqueue.Failure) { markFailed(f.MsgID, f.Err) },
    // Concurrency (1), AckWait (30s), MaxDeliveries (5), Backoff (1s 5s 30s 2m), FetchWait (5s)
}, func(ctx context.Context, m workqueue.Message) error {
    return render(ctx, m.Data)        // nil acks; an error retries; workqueue.Permanent(err) fails at once
})
st, _ := c.Stats(ctx)                 // Pending, InProgress, Redelivered, Completed, Failed
c.Stop(stopCtx)                       // or cancel ctx

r := q.StartReconciler(ctx, outstanding, 5*time.Minute)   // Reconcile(ctx, fn) for one pass
r.Stop()
```

- `New` is idempotent: it creates the stream, updates one whose subjects,
  duplicate window or limits changed, and returns `ErrIncompatibleStream`
  for a stream of that name with other retention or storage. A full stream
  refuses new messages (`DiscardNew`) rather than dropping old work.
- With `Config.Existing` `New` opens the stream another process makes and
  changes nothing: `ErrStreamNotReady` while it is not there or lacks a
  subject. `PublishSubjects(cfg)` is what such a client publishes to
  JetStream and all it needs; it has no create, update or delete of a
  stream and no `DIRECT.GET`, and its comment says why, and what a list
  cannot hold.
- `Publish` needs a message id (`ErrNoMsgID`) and sends it as
  `Nats-Msg-Id`; JetStream drops a repeat within the duplicate window and
  `Publish` reports it as `duplicate`, not as an error. Make the id name the
  work, such as a record id and a content hash, not the attempt.
- The consumer fetches only as many messages as it has free handler slots,
  so none waits in the client while its ack timer runs. While a handler
  or `OnFailed` runs it sends an in-progress note every `AckWait/3`, so
  long work does not expire (`TestALongReportOfAFailureRunsOnce`). A
  handler panic is an error like any other.
- An error is retried with `NakWithDelay` after `Backoff[attempt-1]` (the
  last value repeats). After `MaxDeliveries` attempts, or at once for an
  error wrapped with `Permanent`, the item fails: `OnFailed` runs, then the
  message is terminated, which removes it from the stream. Failure is
  detected in the consumer, not from the server's max-deliveries advisory:
  the advisory is a core NATS message lost when nobody listens, carries
  only a sequence number, and leaves the message in the stream. The durable
  has no `MaxDeliver`: the consumer counts the attempts, and an item whose
  last attempt never answered (its process died) comes back and fails with
  `ErrExhausted` without running the handler. When that delivery is lost
  too it comes back again after `AckWait`, until the failure is reported
  and the message removed (`TestALostReportOfAFailureComesBack`). So
  `OnFailed` can run more than once for one item, at every start if it
  ends the process itself; record failures idempotently. `Stats.Failed`
  counts this process only; the product's record of a failure is what
  `OnFailed` writes.
- `Stop(ctx)` and cancelling the `Consume` context stop fetching and wait
  for running handlers. Handlers get the context's values but not its
  cancellation; if `Stop`'s own context ends first, the handlers' context
  is cancelled, `Stop` returns its error, and their items go back to the
  stream at once. Anything else not acknowledged is delivered again after
  `AckWait`, a message the server was sending as `Stop` ended the last fetch
  included; that delivery counts as an attempt although no handler ran, so
  leave `MaxDeliveries` above 1 where a stop must not fail an item. `Done()`
  closes when every handler has returned.
- The reconciler covers what a publish cannot: being in the same
  transaction as the product's write. `Outstanding(ctx)` returns what the
  product's own store says is still owed, and the reconciler publishes it
  at start and on each interval; the duplicate window makes the repeats
  free. Keep the interval shorter than the window. An item still waiting
  after its id left the window is queued twice, so a handler first checks
  that its work is still outstanding.
- Handlers must be idempotent: an ack that does not reach the server, a
  reconciled repeat, or a stop past its deadline delivers an item again.
- Tests run against an embedded `nats-server` with `JetStream: true` and a
  `t.TempDir()` `StoreDir` (`workqueue/natstest_test.go`); a restart on the
  same directory keeps the stream, its messages and its duplicate window.

---

### 9.1 Package jobs (the JetStream form)

`job`, `worker` and `queue` are deprecated. `jobs` keeps a record of every
job in the KV bucket `JOBS` (key `j.{id}`, its latest revision alone, 30
days after the last change) and runs jobs from the work-queue stream `JOBS`
(`jobs.run.{kind}`, package `workqueue`): durable, retried with backoff,
cancellable (`jobs.cancel.{id}`), with progress, a timeout per attempt and
a deadline. A kind with `Approval` waits in `awaiting_approval` until
`Decide`; every change is a compare-and-set on the record's revision. An
`Inline` kind is run by the process that submitted it (`Start`, `Finish`;
`Expire` when that process is gone); a `Redact` kind's payload is cleared
when the job ends; `Wait` follows a record until a condition holds. The
record never holds an error's text: a failure keeps an HTTP-like `Code`
(`jobs.Fail`). A kind with `AtMostOnce` never starts a run twice, for
work whose effect must not happen twice: its handler's error is not
retried, and a run whose worker went away ends `failed` with the
`Outcome` `interrupted` (`jobs.OutcomeInterrupted`), found by the next
delivery, by deliveries that ran out or by the sweep a minute past the
deadline. Whether it took effect is not known, and a person has to look.
A job still queued was not started, and runs. Brian's contract is its `docs/a1-contract.md`.

`New` makes the stream and the bucket and brings them to this version's
configuration. Where the service runs in a process that may not
(`Config.Existing`, on `jobs.PublishSubjects(domain)`), the host makes them
with `jobs.Ensure` at every start, and `New` answers
`workqueue.ErrStreamNotReady` until it has. The records are read with
`STREAM.MSG.GET` and listed with the subjects of `STREAM.INFO`
(`jobs/bucket.go`), never with `DIRECT.GET` or a consumer on the bucket.

```go
svc, _ := jobs.New(ctx, nc, jobs.Config{Logger: l})
svc.Register(jobs.Kind{Name: "media.thumbnail", Timeout: time.Minute, Describe: describe})
w, _ := svc.Work(ctx, "media.thumbnail", jobs.WorkerConfig{Concurrency: 2},
    func(ctx context.Context, j *jobs.Job) (json.RawMessage, error) {
        j.Progress(50, "half way")
        return json.RawMessage(`{"ok":true}`), nil
    })
rec, _ := svc.Submit(ctx, jobs.Request{Kind: "media.thumbnail", Payload: p, Requester: who, Key: idem})
svc.Decide(ctx, id, jobs.Decision{Approved: true, By: who, Via: "console"})
svc.Cancel(ctx, id, who)
page, _ := svc.List(ctx, jobs.Filter{States: []jobs.State{jobs.StateAwaitingApproval}})
```

## 10. PKI and Let's Encrypt

`pki`: `NewCA(name, org)` (10-year self-signed root),
`NewIntermediate(caFile, certFile, keyFile, org)` +
`Intermediate.NewCertificate/NewTLSCertificate/Chain()` (server leaves:
serverAuth and clientAuth), `Intermediate.NewClientCertificate(cn, sans)`
(clientAuth alone, for agents and nodes; `CertificateOptions.ClientOnly`);
`CertSign` is set only on a certificate authority (`IsCA`),
`NewSelfSignedCertificatePair`, PEM/DER parse/write helpers,
`CertInfoFromFile` (+`Status()` valid/expiring/expired, `DaysRemaining`),
OS trust store `InstallCA`/`UninstallCA` (darwin/linux).

`WithExtraCA(base, caFile)` is the transport of a client of a service
behind a private authority: the system's roots and one PEM file, read
once. Its errors name neither the path nor a setting.

`pki/servicecerts` is the certificates of a process that hosts platform
services. The pair in `[security]` is what its servers present. The NATS
server asks every client for a certificate besides its JWT, and a pair from
a public authority (Let's Encrypt) or an OpenShift service-serving
certificate may only be used by a server, so its own NATS clients are
refused. With `security.issue_client_certificate = true` they present a
certificate issued at each start, in memory only, from the admin server's
intermediate authority (`admin_server.intermediate_ca_file`,
`intermediate_cert_file`, `intermediate_key_file`); without those three
keys `Config.EnsureAuthority` makes the authority in `{app.root_path}/pki`
on first use. A product calls, once per start and before any service reads
a certificate:

```go
cfg := servicecerts.FromViper(c.V, runsController)
if _, err := cfg.EnsureAuthority(); err != nil { ... }
certs, err := servicecerts.Prepare(cfg)
// every NATS client (messenger.ClientOptions, CollectorOptions,
// ServerOptions with Messenger):
key, cert, ca, err := certs.Client()
// the controller: ControllerConfig.CAFile = certs.CAFile(), and
// ExternalCertPEM/ExternalKeyPEM = certs.External when not nil
// the admin server's metadata: intermediate_*_file = cfg.Intermediate*File
```

`certs.CAFile()` is `security.ca_file`, or a bundle (`ca-bundle.pem` in the
data directory) of `security.ca_files` or `security.ca_file` followed by
the intermediate authority when certificates are issued, so the authority
needs no listing. A server whose `PrivateKey` and `Certificate` are the
issued pair must serve from `CertificateFile` and `PrivateKeyFile`: the
issued certificate is for clients alone. `servicecerts.WriteAuthority(dir,
name, org)` writes a root and an intermediate for a product's `pki init`.
`cfg.Check()` does what `Prepare` would and writes nothing, for a
command that validates a configuration; `servicecerts.Existing(cfg)` is the
certificates of a process that prepares none. `cmd/admin` is the example.

`pki.NewFilePair(pki.FilePairOptions{CertFile, KeyFile, Interval, OnReload,
OnError})` is a TLS pair that follows its files: it loads at once (an
error on a bad pair), `Start()` reads the files every `Interval` (default
30 s) on one goroutine, `Stop()` ends it and waits, `Reload()` reads now.
`Certificate()`, `GetCertificate` and `GetClientCertificate` give the pair
being served, so one `FilePair` fits a server, a NATS and a client
`tls.Config`. It compares file content, which follows a Kubernetes Secret
volume's symlink swap, and replaces the pair only when both files parse
and match; `OnError` fires once per failure, not per tick. `server` uses
it for `ServerOptions.CertificateFile`/`PrivateKeyFile` (section 2).

`letsencrypt.NewManager(config.LetsEncryptConfig, zerolog)` ->
`Initialize()`, `EnsureCertificate()`, `GetTLSConfig()` (SNI
GetCertificate), `StartAutoRenewal(12h)`, `Stop()`. HTTP-01 or DNS-01
(cloudflare, route53, digitalocean, godaddy, namecheap; credentials JSON
file). Shared-manager pattern: the all-in-one process creates ONE manager
and hands it to each `ServerOptions.LetsEncryptManager`; servers with a
shared manager do not start/stop renewal themselves.

---

## 11. SPA dev servers

Every consumer SPA signs in through this module's admin server and finds it
in the service endpoint map the hosting server publishes at
`/serviceendpoints/` (`login_service`, derived from `app.hostname` plus
`admin_server.port`, or an explicit `app.login_service`). In development the
SPA runs on a Vite port and proxies that route to a running server, so it
stays same-origin exactly as it is when embedded.

`@bboxsys/ui/vite` supplies both halves, so every app configures this the
same way:

```ts
import { devEndpoints, devProxy } from '@bboxsys/ui/vite'

const devServer = { fallback: 'https://localhost:8880', env: 'MYAPP_UI_SERVER', project: 'myapp' }

export default defineConfig({
  plugins: [vue(), devEndpoints(devServer)],
  server: { proxy: devProxy(['/serviceendpoints'], devServer) },
})
```

- `ADMIN_PROXY_TARGET_DEV` moves the proxy target -- which server the dev
  SPA asks for the endpoint map (and, for the admin SPA, `/api` and `/jwt`).
  The app's own variable (`ADMIN_PROXY_TARGET`, `MYAPP_UI_SERVER`) still works as the next
  fallback.
- `BBOX_DEV_ENDPOINTS` rewrites entries of the map itself. This is the knob
  that changes where the SPA signs in: a bare URL repoints
  `login_service` + `admin_service`, and `kind=url` pairs repoint anything
  else. Unlisted kinds keep what the server published.

The two are not interchangeable, and that catches people out: the proxy
target is often a different port from the admin server (a product
may serve the SPA on 8880 and the admin API on 8900), and the URLs inside the
map always win over where the map was fetched from. Pointing the proxy at
another port cannot change the sign-in URL; only `BBOX_DEV_ENDPOINTS` or the
server's own `app.login_service` can.

Full reference, including the
`~/.config/{project}-test/dev-endpoints.json` file form: `ui/docs/DEVELOPER.md`.

## 12. The API over NATS

`natsapi` carries a service's whole HTTP API over NATS request/reply, so a
host agent or an AI service that knows only the controller and holds its
own credentials can call the same endpoints as the SPA: same verbs, paths,
headers, payloads, and status codes. It is a bridge, not a second API. On
the service side each request becomes an `*http.Request` dispatched through
the service's normal router, so the ID middleware and every `Bearer`,
`RequireAdmin`, and `RequireSuperAdmin` wrapper run unchanged and
permissions cannot drift from REST.

**Wire format.** One request message on
`api.{service}.{METHOD}.{resource}`, where `resource` is the first path
segment after `/api/v1/` (`natsapi.ResourceToken`). Headers are the HTTP
headers plus `X-Path`, the full path and query, which is authoritative; the
subject token exists only so a JWT can restrict a caller to, say,
`api.admin_service.GET.>`, and the service refuses a request whose token
does not match its path. Responses stream on the reply inbox in chunks
below the NATS max payload: the first message carries `X-Status` and the
response headers, each carries `X-Seq`, the last carries `X-End`. A request
body larger than one chunk is pulled: the caller publishes `X-Body-Stream`
naming a subject it serves and the service requests chunks from it.

Replies and body pulls are bound to the caller. The service drops a
request whose reply subject is not an inbox before the handler runs.
Nothing is published, and the request line has status 400 and
`reason=reply`. It answers 400 `bad body stream` to an `X-Body-Stream`
that is not an inbox. An inbox (`natsapi.ValidInbox`) is `_INBOX.` and at
least one more token, at most 255 bytes, with no empty token and no
wildcard, whitespace or control character. For each request the
Transport draws a reply inbox, a body inbox and a token from crypto/rand:
`natsapi.NewInbox`, under the connection's inbox prefix (an agent keeps
`_INBOX.{publicKey}`), and `natsapi.NewToken`, 22 base62 characters. It
sends the token in `X-Reply-Token`. The service sends the token back on
every reply message and every body pull, and it pulls into an inbox of its
own. Either side drops a message that carries another token. From
v0.40.0 the token is required: the service answers 400 `missing
X-Reply-Token` to a request without one, before the handler runs. The
caller ends the call with `natsapi.ErrReplyToken` on a reply message
without one, and ignores a body pull without one. A reply message whose
`X-Seq` is not the next one ends the body with `natsapi.ErrSequence`,
never a body with a gap.
`X-Reply-Token` is a protocol header: a handler never sees it, a response
never carries it, and it is never logged. A connection whose inbox prefix
is not under `_INBOX` cannot call over natsapi.

**Cancel.** A caller that stops reading before `X-End` publishes one empty
message carrying the request's `X-Reply-Token` on
`natsapi.CancelSubject(service)` (`api.{service}.CANCEL`; three tokens, so
no endpoint receives it). It stops reading when its context ends, a wait
times out, it closes the body early, it sends a GET again (below), or it
refuses a reply. It never sends a cancel after `X-End`, and a failed
publish is ignored. `RoundTrip` publishes nothing for a request whose
context has already ended and returns the context's error, as net/http
does. Every served connection subscribes the cancel subject without a
queue group. A matching token ends the handler's context; from then on
`Write` returns `context.Canceled`, nothing more is published (no
`X-End`), and the request line gains `canceled=true`. A cancel whose token
matches no request in flight is kept for 10 s (at most 4,096 tokens,
oldest dropped first): a request that arrives with a kept token runs no
handler, and its request line has status 499 and `canceled=true`. An
unknown token is never logged. A caller that may publish `api.{service}.>`
may cancel; a narrower allow list needs `api.{service}.CANCEL` beside its
methods (`user.ReadOnlyAPIPermissions` and
`user.AgentSessionPublishSubjects` carry it). A service older than v0.40.0
has no subscriber, and its call runs to its end.

**Reconnects.** An answer the service publishes while the caller is not
connected is lost. While a GET or HEAD whose body fit in the request
message waits for its first reply message, the Transport watches the
connection (`StatusChanged(CONNECTED)`, one listener shared by the reads
in flight on a connection). If the connection reopened after the publish
and nothing arrived 250 ms later, the request is published once more with
a new inbox and token, and the first is canceled. Any other request waits
for its timeout as before, so a write is never sent twice. GET handlers
must therefore stay free of side effects.

The bridge's `natsapi: request` line names the path as `LogRequest`'s
access line does (`logger.TrackPath`): no query, the template a handler
gave to `logger.LogPath`, cut to 2,048 bytes.

Store list endpoints that stream to the `ResponseWriter` therefore stream over
NATS too. Every bridged request carries `X-Transport: nats` and a
`RemoteAddr` of `nats:{accountID}`.

**Identity.** The bearer is the caller's own NATS user JWT: an agent's
`AgentConfiguration.JWT` or a service's `ServiceCredentials` JWT is signed
by the tenant account and validated by `Auth.Bearer` exactly like a login
token. NATS adds a check REST cannot make: the service knows which account
each of its connections belongs to and refuses (403) a request whose
`X-Blackbox-AccountID` names another account; when the header is absent it
is filled from the connection. Agents and services pass role gates through
`Store.GetUserByPublicKey`, which falls back to `agent` and `service`
records; both have no roles unless they were granted at registration
(`roles` in `POST /api/v1/agents/configuration` or `POST /api/v1/services`;
re-registering a host with roles or permissions updates the agent and
reissues its token).

**Serving (any service built on `server`):**

```go
opts.Messenger = true          // the API rides on the messenger connection
opts.NATSAPI = true            // subscribe as api.{Component}.{METHOD}.>
opts.NATSAPIService = "media_service"   // optional; default is Component
srv.Serve()                    // starts it; srv.NATSAPI is the natsapi.Service
```

NATS accounts isolate subjects, so a service connected in one account
hears only that account. A multi-tenant service follows the tenants with
`srv.FollowAccounts(provider, accounts)`: it opens one connection per
account with credentials from the provider, serves the API on each, and
tracks `tenant.notify.created|deleted` on the primary connection. The
admin server hosts the store, so it rides on its collectors instead: call
`adminServer.StartNATSAPI(admin.NATSAPIOptions{})` before or after
`StartCollectors` and every account the collectors follow (including the
ADMIN account, so super admins too) is served as `admin_service`.
`cmd/admin` turns it on with `admin_server.nats_api` and the queue relay
with `queue_server.nats_api`, served as `queue_server` inside the queue
account; both default to true when a controller is configured and
`admin -init` seeds them. The model gateway (section 18) is served as
`gateway_server` inside the admin account with `gateway_server.nats_api`.

**Calling (Go):**

```go
client := natsapi.NewClient(mc.Client.Conn)                 // *http.Client
req, _ := natsapi.NewRequest(ctx, "GET", "admin_service", "/api/v1/users", nil)
req.Header.Set("Authorization", "Bearer "+cfg.JWT)
resp, err := client.Do(req)        // natsapi.ErrNoService when nobody answers
```

`natsapi.Transport` is an `http.RoundTripper`, so code written against
`*http.Client` works unchanged with `nats://{service}/api/...` URLs. From a
registered host the agent CLI does the same with its own credentials:

```
agent api GET /api/v1/users
agent api POST /api/v1/users --data @user.json      # or --data '{...}' or --data -
agent api GET /api/v1/queue --service queue_server  # default service is admin_service
agent services [--json]                             # what answers $SRV.INFO in the account
```

The body goes to stdout, the status line to stderr, and the exit code is
1 for a status of 400 or more, a path outside `/api/`, or no responder.

**Discovery.** Every served connection answers the nats `micro` discovery
verbs, `$SRV.PING`, `$SRV.INFO` and `$SRV.STATS` (bare, `.{service}` and
`.{service}.{id}`), inside each account, with micro's documents: one
endpoint per verb and `metadata.account`. natsapi answers them itself, not
through `micro.AddService`, and only to an inbox (`ValidInbox`), like every
other reply. A discovery request with any other reply is dropped with the
request line's `reason=reply`. The controller keeps the JetStream API
strict (nats-server's default; `controller/jetstream_test.go` checks it).

**Who may listen.** A request on `api.>` carries its caller's bearer. The
JWT of a user without the administrator role is denied to subscribe there
(`user.UserSubscribeDeny`), and hears nothing else meant for others
(`user.MemberSessionPermissions`):

- It subscribes to its own inbox, `_INBOX.{publicKey}.>`, and to the
  subjects of its `subscribe_allow`. One that takes in the inboxes of
  others (`_INBOX.>`, `>`, `*.>`) is left out: name the subjects.
- It publishes on `api.>`, `_INBOX.>` and `$SRV.>`, so not on the JetStream
  API, which would send it the stored messages of any stream. A
  `publish_allow` of its own replaces the list as written; do not put
  `$JS.API.>` or `>` in it for a user who may not read every stream.
- Its client asks for replies under its own prefix
  (`user.AgentInboxPrefix(publicKey)` as `messenger.ClientOptions.InboxPrefix`,
  `nats --inbox-prefix`), or they never arrive. The public key is
  the `sub` of the JWT in the credentials file.

The machines whose credentials leave the admin's process are held the
same way (v0.54.0):

- An agent, whatever its permissions on record, subscribes to its own
  inbox, `secrets.rotated.>`, its own `agents.config.{publicKey}` and the
  subjects of its `subscribe_allow`; with no `publish_allow` it publishes
  on `user.MachinePublishSubjects` (`api.>`, `_INBOX.>`, `$SRV.>`,
  `sys.metrics.>`) and its own log and usage subjects
  (`user.AgentSessionPermissionsFor`).
- The holder of a service's credentials file (`POST
  /api/v1/services/{id}/credentials`) subscribes to its own inbox and, when
  the service has no `subscribe_allow`, to the API of its own name
  (`api.{name}.>`) and `$SRV.>`; it publishes as an agent without a list
  does (`user.ServiceFilePermissions`). Its client sets the inbox prefix as
  a user's does; a service built on package `server` has nothing to set,
  since the server reads the prefix from the JWT
  (`ServerOptions.MessengerInboxPrefix`, section 2).
- A subject under `_INBOX` in either's `subscribe_allow` (`_INBOX.>`,
  `_INBOX.*.>`, another identity's inbox) is left out.
- An administrator who means such a machine to use every subject, or the
  JetStream API, writes it in the identity's lists (`>`, `$JS.API.>`).

One route hands out a JWT without these lists: `GET
/api/v1/servicecredentials/{accountName}/{serviceName}`, for a super
administrator's sign-in alone (an API key is refused). The service is made
on first use, the account never: a name no account has answers 404. In
process `ServiceCredentials` still makes both. It is how a service of the installation in
a process of its own gets what a session inside the admin's process has
(24 hours, the service's permissions as written, everything in its account
without any). Its holder hears that whole account. Give the service
permissions, or the program a credentials file, where that is more than it
needs.

NATS has no way to allow "everything but the inboxes of others": a deny
of `_INBOX.>` takes the identity's own inbox too. So an identity hears
its own replies alone only with a full subscribe allow list, and that is
why these JWTs have one. An administrator, and a service on a session
inside the admin's process (`NewServiceSession`), still hear their whole
account: that process holds the account's keys anyway. A sign-in whose
groups take the administrator role away ends the user's earlier
sessions, on NATS as well.

`admin/machine_listening_test.go` holds both on a real server.

**Scoping a caller.** A JWT with a publish allow list is limited to those
subjects by the controller itself, before any handler runs.
`user.ReadOnlyAPIPermissions("admin_service")` builds the allow list for a
read-only caller: `api.admin_service.GET.>` plus the baseline every agent
needs (`_INBOX.>`, `$SRV.>`, metrics), with the caller's own log and
usage subjects added at issue (`user.OwnPublishSubjects`). Pass it as
`Permissions` in `AgentConfigurationOptions` (`POST
/api/v1/agents/configuration`) or `UserConfig`. An agent with an empty
permissions set gets the defaults of "Who may listen", never everything.
Roles for an agent go in the same request.

**Limits.** Only `/api/` paths are bridged; the SPA, websocket, OAuth,
and Basic login routes are not. The service runs each request on its own
goroutine, instances of a service share queue group `api`, and the client
waits `Transport.Timeout` (30s) for each response message. The handler's
context ends when the caller cancels (above); a handler that streams
should stop on `r.Context().Done()`. All packages
test against an embedded `nats-server`; `natsapi/natsapi_test.go` is the
reference for wiring a router behind the bridge.

---

## 13. AI assistant (ai)

`ai` and its subpackages are a tenant-aware agent any service can host:
an agent loop over an append-only history, a model provider, tools
generated from the service's own OpenAPI document, retrieval and memory
on an embedded vector store, and MCP in both directions. Model and
embedding keys are API tokens in the admin vault. The full design,
including the walkthrough for configuring a model and the Claude Code
MCP example, is `docs/AI.md`.

Deleting an account deletes what the admin's assistant keeps of it
(`Instance.RemoveAccount`: conversations, notes, facts, documents; never the
usage records). `Service.DropAccount` ends the account's runs first and refuses
every session of it from then on, so nothing a run stores as it ends comes
back. A service that hosts an instance of its own calls `RemoveAccount` from
`OnAccountDeleted`, in a goroutine.

```go
// ai: the contract and the loop
type Tool interface { Name() string; Description() string; InputSchema() json.RawMessage; ReadOnly() bool
    Execute(ctx context.Context, input json.RawMessage) (Result, error) }
ai.NewTool(name, description string, schema json.RawMessage, readOnly bool, fn) *FuncTool
ai.WithCaller(ctx, ai.Caller{AccountID, UserID, Bearer}); ai.CallerFromContext(ctx); ai.CallerFromRequest(r)
type Provider interface { Name() string; Model() string; UserMessage(string) Message
    ToolResultMessage([]ToolResult) Message; Turn(ctx, TurnInput, emit func(Event)) (*Turn, error) }
type ProviderFactory func(cred Credential) (Provider, error)
type GatewayRouted interface { ViaGateway() bool }                 // optional: the model is a gateway alias; the run's record carries no cost unless GatewayCosted
type GatewayCosted interface { GatewayCost() bool }                // optional, beside it: the gateway is another deployment's; the record keeps Turn.Usage.CostMicros
type CostReporter interface { ReportsCost() bool }                 // optional: Turn.Usage.CostMicros is what the call cost, and Turn.Usage.CostReported that one was read, zero included; without it a caller a budget holds is refused
type AssistantTexter interface { AssistantMessage(text string) Message }   // optional: the sentence that ends a run, in the provider's own format
ai.TurnError{Usage, Err}                                           // optional: the error of a Turn that failed after its answer had begun; the usage is counted, and a cost it does not say is estimated. A plain error costs nothing
type RunLimiter interface { Allow(ctx, c Caller, spentMicros int64) error }   // nil goes on, *ai.LimitError refuses, another error is a failure: logged and goes on, or refused with LimiterRequired
type RunMeter interface { Begin(ctx, c Caller, costed bool) (end func(), err error)   // optional, of a RunLimiter: admits a run (*ai.InFlightError, *ai.UncostedError)
    Charge(ctx, c Caller, started time.Time, micros int64) error }                    // each model call's cost when it ends, 0 when it reported none (*ai.UncostedError ends a run that asked for tools); not called for a reported cost of 0; the run's record is then Metered
ai.LimitError{Scope, Period, LimitMicros, SpentMicros, RetryAt}   // Error() is the sentence the caller reads; stop reason ai.StopReasonBudget ("budget_exceeded")
ai.InFlightError{Max}; ai.UncostedError{Scope}; ai.ErrLimiterUnavailable   // stop reasons ai.StopReasonInFlight ("budget_in_flight"), StopReasonUncosted ("budget_uncosted"), StopReasonBudgetUnavailable ("budget_unavailable")
ai.GatewayCallerHeaders(ctx) map[string]string                     // X-Gateway-Account, X-Gateway-User, X-Gateway-Session of the run's caller, with attribution on
type Checker interface { Check(ctx) (CheckResult, error) }          // optional: a token-free credential test
type ModelLister interface { ListModels(ctx) ([]ModelInfo, error) } // optional: the endpoint's models, for the form
type CredentialResolver interface { Model(ctx, accountID, userID, name string) (Credential, error)
    Embedding(ctx, accountID, userID, name string) (Credential, error)
    MCPServers(ctx, accountID, userID string) ([]Credential, error) }
type CredentialLister interface { Models(ctx, accountID, userID string) ([]Credential, error) } // optional: Status.models
type SessionStore interface { Put; Get(ctx, accountID, userID, id); List(ctx, accountID, userID); Delete }
ai.NewStoreSessions(st *store.Store) SessionStore   // {accountID}:ai_session:{userID}:{id}; NewMemorySessions for tests
ai.New(ai.Options{Provider, Tools, System, MaxTurns, Approve, MaxToolResultBytes, Limit, Logger}) (*Agent, error)
(*Agent).Run(ctx, session *Session, prompt string, emit func(Event)) error
ai.RepairDanglingToolCalls(session, provider) bool  // answer an interrupted run's tool_use with error results
ai.WithStatus(err, status) error; ai.ErrorStatus(err) int  // a provider error's HTTP status; a Service logs a run the API
    // ended as one warning "ai: run failed" (session, provider, model, credential, status), never the error's text
ai.NewService(ai.ServiceOptions{Credentials, Providers, Sessions, Tools, System, Preamble, Memory,
    MaxTurns, SetupTimeout, AllowWrites, AllowTools, AllowWriteTools, Usage, Limiter, LimiterRequired, Logger}) (*Service, error)
ai.StaticCredentials{ModelCredential, EmbeddingCredential *Credential; MCPServerCredentials []Credential}
    // a CredentialResolver without the vault: host agents, products with a key in their own config
    // SetupTimeout default ai.DefaultSetupTimeout (20s, 504 when it fires); provider cache ai.MaxCachedProviders (256)
(*Service).Mount(router *mux.Router, prefix string, wrap func(http.HandlerFunc) http.HandlerFunc)

// ai/anthropic
anthropic.New(cred ai.Credential, anthropic.Options{Effort, MaxTokens, Fallbacks, DisableCompaction, CacheConversation, HTTPClient, GatewayToken, GatewayCost, GatewayLocal, GatewayAttribution, Logger})
    // CacheConversation: a top-level cache_control beside the system breakpoint, off by default; the gateway moves it onto the last block on bedrock and vertex; a step that adds more than 18 blocks (many parallel tool calls) also gets a breakpoint on the last block of the message the previous call ended with, three in all, so the next call still finds the earlier conversation within the cache's 20-block lookback
anthropic.Factory(opts) ai.ProviderFactory          // default model claude-opus-5-5, effort medium, 16000 tokens
    // GatewayToken func(ctx) (string, error): a client of the model gateway's POST /v1/messages; cred.Endpoint the /v1 base,
    // cred.Model the alias, the token as Authorization: Bearer on every request; no API key, no environment credentials
    // with GatewayToken only, here and in ai/openai: GatewayCost reads usage.cost_micros of the answer into Turn.Usage.CostMicros (ReportsCost);
    // GatewayLocal beside it, for the deployment's own gateway, leaves the cost off the run's record;
    // GatewayAttribution sends ai.GatewayCallerHeaders with every request

// ai/openai: the OpenAI chat completions dialect (Ollama /v1, llama-server, vLLM, LM Studio, gateways)
openai.New(cred ai.Credential, openai.Options{Effort, MaxTokens, HTTPClient, GatewayToken, GatewayCost, GatewayLocal, GatewayAttribution, Logger})   // openai_compat: endpoint is the base URL, required
    // GatewayToken func(ctx) (string, error): a client of the model gateway's POST /v1/chat/completions; cred.Endpoint the /v1 base,
    // cred.Model a chat alias, the token as Authorization: Bearer on every request; cred.Bearer never read; ViaGateway() true
openai.NewOllama(cred, opts)                        // ollama: endpoint is the server root (default http://localhost:11434), /v1 appended
openai.Factory(opts), openai.OllamaFactory(opts) ai.ProviderFactory   // no default model; a credential test lists the server's models
ai.OllamaBaseURL(endpoint) string                   // server root for an ollama credential: default, trailing /api or /v1 stripped

// ai/apitool
apitool.FromOpenAPI(spec []byte, h http.Handler, apitool.Options{Prefix, Include, ReadOnly, BaseURL, MaxBodyBytes}) ([]ai.Tool, error)
    // read-only: Options.ReadOnly, then the x-ai-read-only extension, then GET/HEAD
apitool.NewRequestTool(h, opts) ai.Tool             // {Prefix}api_request, always a write; /api/ only, canonical paths, honors Include

// ai/rag
rag.Open(dir) (*Index, error); (*Index).Collection(accountID, purpose, embed) (*rag.Collection, error)
    // "{purpose}:{accountID}"; a per-caller handle, embeds only with that caller's embed
rag.Embedder(cred ai.Credential) (chromem.EmbeddingFunc, error)              // voyage, openai_compat, ollama
rag.NewEmbeddingClient(cred, rag.EmbeddingOptions{Dimensions, DimensionMode, BatchSize, Timeout, HTTPClient}) (*EmbeddingClient, error)
(*EmbeddingClient).Embed(ctx, texts) ([][]float32, error); Model(); Dimensions(); Func()
    // batches, unit vectors in input order; an asked size is cut and renormalized when the server ignores it
rag.Add(ctx, col, []rag.Document); rag.Query(ctx, col, text, n, where); rag.Delete(ctx, col, sourceID)
    // Add embeds every chunk before replacing the old ones; Query filters on embed_dim
rag.SearchTool(index, embed, purpose) ai.Tool       // search_documents, read-only

// ai/rank
rank.Fuse(lists [][]string, rank.FuseOptions{K, Weights}) []rank.Scored          // reciprocal rank, K 60
rank.NewClient(cred ai.Credential, rank.ClientOptions{Timeout, HTTPClient}) (*rank.Client, error)  // ai_rerank
(*rank.Client).Rerank(ctx, query, documents, topN) ([]rank.Relevance, error)     // implements rank.Reranker
rank.Reorder(n, results) []int                      // reranked first, the rest in their order

// ai/memory
memory.NewNotes(st *store.Store) *Notes; memory.NotesTool(notes) ai.Tool          // "memory"
notes.Memory(ctx, accountID, userID, max) (string, error)  // the notes for a session's first message
memory.NewRecall(index, embed) *Recall; Remember, Recall, Forget, Preamble
memory.RememberTool(r) ai.Tool; memory.RecallTool(r) ai.Tool                      // "remember", "recall"

// ai/instance: how every host runs an assistant
instance.New(instance.Options{Name, Service, Dir, Credentials, ModelGateway, Budgets, BudgetsRequired, Providers, Effort, CacheConversation, System, MaxTurns,
    SetupTimeout, AllowWrites, AllowWriteTools, OpenAPI, Handler, ToolPrefix, ToolFilter,
    Publisher, Local, UsageRetention, HeartbeatInterval, Version, Logger}) (*Instance, error)
    // own store {Dir}/ai.db and index {Dir}/index; usage recorder started
instance.ModelGateway{URL, Alias, Offered []instance.GatewayAlias{Name, Type}, Aliases, More, OfferCredentials, Token, HTTPClient, Remote, Accounts, Attribution}
    // the gateway's messages and chat aliases; alone (Credentials optional then) or, with OfferCredentials, beside the model credentials
    // Remote: another deployment's gateway, the cost it answers stays on the run records (off, only the budgets are charged with it); Attribution: name the caller of each run to it
    // Accounts func(accountID string) bool: whose callers get the aliases; the others have the model credentials alone, with OfferCredentials on or off; nil: every account
instance.NewRemoteGateway(instance.RemoteGatewayOptions{URL, KeyFile, Key, Alias, OfferCredentials, Attribution, Accounts, Refresh, HTTPClient, Logger}) (*RemoteGateway, error)
    // the gateway of another deployment, called with a gateway key; KeyFile or Key, not both
(*RemoteGateway).ModelGateway() *ModelGateway; Accounts() []string (as configured; the host makes ModelGateway.Accounts of them, StartAI does it for the admin); Aliases() []GatewayAlias; State() RemoteGatewayState; Close()
admin.AIRemoteGateway(c admin.AIConfig, l *logger.Logger) (*instance.RemoteGateway, error)   // from the ai.gateway_* keys; nil without ai.gateway_url
admin.AIConfig interface{ IsSet; GetString; GetBool; GetDuration; GetStringSlice }   // a *viper.Viper is one
(*AdminServer).AIHostOptions(o instance.Options) instance.Options   // o with the admin's model gateway, Budgets and BudgetsRequired, for an assistant of the product's own; after StartAI
serverhost.New(srv *server.Server, opts) (*instance.Instance, error)  // ai/instance/serverhost: Publisher, Handler, Name, Logger from srv
(*Instance).Mount(r *mux.Router, prefix string, bearer, requireAdmin func(http.HandlerFunc) http.HandlerFunc)
    // service routes, documents (POST requireAdmin), credentials/test, credentials/models, and /mcp
(*Instance).Service() *ai.Service; Store() *store.Store; Usage() *usage.Recorder; Budgets() *budget.Budgets
(*Instance).Tools(ctx, caller) ([]ai.Tool, error); instance.CloseTools(tools); (*Instance).Close() error
instance.PathHasPrefix(path, prefix) bool  // "*" and "{x}" match one segment; for ToolFilter deny lists

// ai/budget: what an account, a user and each member of a group may spend per UTC day and month
budget.New(budget.Options{Store, Now, Logger, Groups, MaxInFlight}) (*Budgets, error)   // an ai.RunLimiter, an ai.RunMeter and an ai.UsageSink; keys under ai_budget:; MaxInFlight default budget.DefaultMaxInFlight (4); Groups func(accountID, userID string) ([]string, error), nil: nobody has a group
(*Budgets).SetLimit(budget.Limit{Scope, AccountID, UserID, Group, Budget: budget.Budget{DailyUSD, MonthlyUSD}, SetBy, SetAt}) error   // errors.Is budget.ErrInvalid
(*Budgets).DeleteLimit(scope, accountID, userID) (bool, error); Limits() ([]Limit, error)   // scopes default_account, default_user, account, group, user
(*Budgets).DeleteGroupLimit(accountID, group) (bool, error); GroupsOf(accountID, userID) ([]string, error)   // DeleteLimit does not take a group
(*Budgets).EffectiveAccount(accountID); EffectiveUser(accountID, userID) (Effective, error)  // the budget that holds it, its Source and, for a group's allowance, the Group
(*Budgets).SpendOf(accountID, userID) (Spend, error); SpendList(accountID) ([]Spend, error)  // this UTC day and month, in micros
(*Budgets).Held(accountID, userID) (scope string, err error)   // whose budget holds the caller, "" for none
(*Budgets).InFlight(accountID, userID) int; MaxInFlight() int   // the runs of a held caller in flight in this process, and their bound
budget.ParseUSD(s) (int64, error); budget.FormatUSD(micros) string

// ai/usage
usage.UsageSubjectFor(instance, publicKey) // sys.ai.usage.{instance}.{publicKey}; HeartbeatSubjectFor: sys.ai.heartbeat.{instance}.{publicKey}; SubjectWildcard sys.ai.>
messenger.SenderMsg(seed, subject, data) (*nats.Msg, error)  // data signed by the key that ends the subject (header X-Sender-Signature): how a usage record or heartbeat, and a log line, go over NATS. (*messenger.Client).PublishRaw does it for sys.ai.> and sys.log.>; a publisher of your own calls this. VerifySender(msg, publicKey) bool checks it
usage.UsageSubject(instance)               // legacy sys.ai.usage.{instance}: refused by the collectors since v0.40.0
usage.NewRecorder(usage.RecorderOptions{Instance, Service, Host, Version, Store, Publisher, Local,
    Retention, HeartbeatInterval, Provider, Model, Logger}) (*Recorder, error)  // implements ai.UsageSink
(*Recorder).Start(); Close(); Records(ctx, since, limit); Totals(); Write(puts, done); Flush()   // totals per UTC hour of the records: in memory as RecordRun adds them, and in the store as ai_usage_hour:{hour} (usage.HourPrefix), which the writer updates in each record's transaction and which expire Retention after their hour; Start gets the retention window's hour keys one by one and reads no record; a store without ai_usage_totals_version (usage.TotalsVersionKey, written before v0.41.0) has its records counted into them once, with one line "usage: the stored records counted into the hour totals, once"; the writer writes the key again in each commit of records, so a record of a later version than the key's was stored by an older version since (a downgrade and back): NewRecorder counts those before the writer runs ("usage: records stored by an earlier version counted into the hour totals"); the writer commits through store.Update, so the store's num_keys counts its keys; a heartbeat reads no record; RecordRun does not wait on the store: a writer commits the records, several a commit, and Records answers once those recorded before it are stored; Write hands a host's own keys (usage.Put) to the same writer, puts read under its commit lock and done called with the outcome; Flush waits for what was queued before it
usage.Totals{Runs, Turns, ToolCalls, Errors, Usage, NotionalMicros}   // the cost of a record marked ai.RunRecord.Notional (list price, reported on a subscription) is in NotionalMicros and never in Usage.CostMicros; never add the two
(*AIUsageStore).RequireAgentSignatures(on)   // off by default: an agent that has not signed a usage message over NATS yet is counted without a signature. On, call it before the collectors start: every agent signs or is dropped with the reason sender
(*AIUsageStore).UnsignedAgents() ([]UnsignedAgent, error)   // the paired agents whose messages came without a signature since the start and that have signed none: whom the switch would not count
InitAIUsageStore(location, retention); NewAIUsageStore(location, retention, logger)   // zero is 90 days; it may differ from the last open's: a record keeps the life it was written with (auv:retention holds the retentions a store was opened with)
AIUsageStore: PutRecord(r); AddRecord(r) (added, err)   // by ID: one already stored changes nothing, and AddRecord says so
AIUsageStore: Runs(q) (records, total); RunsPage(q) (records, more); CountRuns(q); Summary(since, "field[,field...]") (up to 8 of instance, model, account, day, identity, alias, operation, provider, sender, on_behalf_account, on_behalf_user; ParseAIUsageGroups); Sessions(q); Instances() (rows only)
// The store keeps the run counts and the summary's hourly totals in memory and on disk, written in each record's transaction (auh:{hour}:{digest}, auc:{expiry hour}:{digest}, aux:{instance digest}:{ULID}, the version key auv:index, rewritten with each transaction so its version marks the newest counted record). The open reads them back (`ai usage store: index filled`, keys and runs) and counts the records stored after that version without an aux key. A store written before v0.41.0 is counted once at its first open (`ai usage store: records counted into the persisted index`, records and counts). RunsPage filtered by an instance reads that instance's keys. An open allocates by the hours and combinations the indexes hold, not by the records. The store's memory tables are 16 MiB; one opened after a process that did not close it has Badger's 64 MiB until the next open, since the log left behind may not fit in less.

// ai/mcp
mcp.Handler(get func(*http.Request) ([]ai.Tool, error)) http.Handler  // stateless streamable HTTP
mcp.ConnectWithOptions(ctx, name, endpoint, bearer string, mcp.ClientOptions{TrustReadOnly, HTTPTimeout}) (*Client, error)
mcp.Connect(ctx, name, endpoint, bearer string) (*Client, error)  // zero options: untrusted, 30s HTTP timeout
(*Client).Tools(ctx); (*Client).Close()   // remote tools are writes unless TrustReadOnly
```

**Credential contract.** A credential is an API token whose metadata says
what it opens. Go constants in `ai/credential.go`, browser mirror in
`@bboxsys/ui` `src/lib/aiCredential.ts`; change both together.

| Field | `ai_model` | `ai_embedding` | `ai_rerank` | `mcp_server` |
|---|---|---|---|---|
| `metadata.resource_type` | `ai_model` | `ai_embedding` | `ai_rerank` | `mcp_server` |
| `metadata.endpoint` | base URL; empty for the public API (`anthropic`) or `http://localhost:11434` (`ollama`), required for `openai_compat` | base URL, empty for the provider default | base URL of `/rerank` (required) | server URL (required) |
| tag `ai_provider` | `anthropic` (default), `openai_compat`, `ollama` | `voyage`, `openai_compat`, `ollama` | `openai_compat` or empty | |
| tag `ai_model` | default `claude-opus-5-5` for `anthropic`, none for the others | default `voyage-3` / `nomic-embed-text` | required | |
| tag `ai_effort` | `low` ... `max` (unless `ai.effort` is set) | | | |
| tag `ai_max_output` | output token cap | | | |
| tag `mcp_trust_read_only` | | | | `"true"` trusts the server's `readOnlyHint` |
| `token` (sealed) | API key | API key | API key (optional) | bearer |

`admin.NewAICredentialResolver(store)` implements the resolver: the
user's tokens before the account's, by name, `name ""` for the first, the
bearer through `APITokenResolver` (static or OIDC). The chat model
providers are `anthropic` (`ai/anthropic`), `openai_compat` and `ollama`
(both `ai/openai`); an `ai/instance` registers all three by default.

**One way to host.** Every assistant (the admin's, a product's, a host
agent's) is an `ai/instance`. It owns its store (`{Dir}/ai.db`: sessions,
notes, usage records and outbox) and index (`{Dir}/index`), generates the
API tools, connects remote MCP servers (15 s to connect and list; a
repeated credential name keeps the user's, a colliding tool name is
skipped and logged), and serves the documents routes (ingestion answers
413 over 16 MiB), the credential test, and `/mcp` (`?accountID={account}`,
since MCP clients cannot send the account header; only read-only tools
plus `memory` and `remember` unless `AllowWrites`).

```go
inst, _ := serverhost.New(srv, instance.Options{
    Dir:         filepath.Join(root, "ai"),
    Credentials: resolver,   // admin.NewAICredentialResolver(adminServer.Store()) in a process hosting the admin,
                             // ai.StaticCredentials{...} without the vault
    OpenAPI:     spec, ToolPrefix: "media_",
})
inst.Mount(srv.Router, "", auth.Bearer, adminOnly)   // ID.Middleware already on the router
defer inst.Close()
```

**Usage.** Each run is stored in the instance for 30 days and, with a
`Publisher` (the host's `*messenger.Client`; `serverhost.New` sets it), published
on `sys.ai.usage.{name}.{publicKey}`; a heartbeat with totals goes out
every 60 s on `sys.ai.heartbeat.{name}.{publicKey}`, both signed with the
publisher's key (`messenger.SenderMsg`). A publisher without
a key is not used: the records stay in the outbox (or go to Local).
Unpublished records wait in an outbox and are
retried each heartbeat. The admin collectors subscribe to `sys.ai.>` in
every account into `ai_usage.db`; super admins read it on AI > Usage.
See `docs/AI.md` section 11.

**Admin hosting.** `adminServer.StartAI(admin.AIOptions{Dir, Providers,
Effort, CacheConversation, System, MaxTurns, AllowWrites, AllowWriteTools, Version})` builds the instance
`admin_service` in `{Dir}/ai` over the vault resolver, with `admin_*` tools
from the embedded OpenAPI document over `Srv.Handler`, and mounts it under
`/api/v1/ai` and `/mcp`. Its usage goes into the AI usage store in-process
(`Local`), so call `InitAIUsageStore` first. The tools exclude a deny list
(`aiDeniedRoutes`: service credentials, an agent's configuration, login,
logout, register,
`users/*/token`, `users/*/revoke-sessions`, OAuth, OIDC authorize and
callback, invitations (list, create and by token: their answers hold the
token),
`/jwt`, `/serviceendpoints`, the assistant's own routes, `/mcp`) and every
operation tagged `Auth`; `admin_api_request` refuses the same.
`AIOptions.ModelGateway` sends its model calls (and the All assistant's)
through the model gateway, and `AIOptions.RemoteGateway` through the
gateway of another deployment; see below for both. `AI()` is its
`ai.Service`, whose `Turn` runs one turn for a caller without HTTP, with
a per-call approval hook and `apitool.Describe` to show a write's exact
request (`docs/AI.md` section 20). `AIInstance()` and `AIStore()` expose
it, and `AIBudgets()` and `AIBudgetStore()` its budgets (the store
metrics list `ai/ai.db`, `ai/budget.db` and `ai_usage.db`).
`AIHostOptions(o)` gives an assistant of the product's own the same model
gateway and budgets ("An assistant of the product's own" below). On first
start it moves sessions and notes an earlier release kept in `admin.db`,
and index collections kept directly in `{Dir}/ai`, into the new layout.
`cmd/admin` calls it unless `ai.enabled = false`; `ai.allow_writes` and
`ai.max_turns` tune it, `ai.budgets_optional` lets it answer when its
budgets cannot be read, and `ai.effort`, only when set, overrides every
credential's `ai_effort` tag (otherwise the tag applies, then `medium`).

`AIOptions.Tools` adds the host's own tools to every run, built per
caller (`func(ctx, ai.Caller) ([]ai.Tool, error)`), and
`AIOptions.Instructions` appends the host's guidance to the system prompt.
A product service's reads fit there: `apitool.FromOpenAPI` over the
service's OpenAPI document and its handler gives one tool per operation,
dispatched with the caller's bearer, so the service applies the caller's
own grants; GET operations are read-only and need no approval. They are
offered on `/mcp` too.

**Through the model gateway.** With `instance.Options.ModelGateway` (and
`admin.AIOptions.ModelGateway`, which passes it on) the assistant offers
the platform's model gateway's aliases (section 18) and calls each
through the gateway, which holds the provider key. `URL` is the gateway's
`/v1` base, `Token` the bearer of each request, called per request, and
`HTTPClient` carries the TLS roots of the gateway's certificate.
`Offered` lists the aliases a conversation may choose with their type:
`instance.GatewayMessages` (`messages`: posted to `{URL}/messages`, the
Messages API passed through, by the anthropic provider in gateway mode)
or `instance.GatewayChat` (`chat`: posted to `{URL}/chat/completions`,
the OpenAI chat completions API passed through, tools and streaming
included, by the openai provider in gateway mode; any model an
`openai_compatible`, `bedrock` or `vertex` upstream serves). `Aliases`
is the earlier shape of `Offered`, more `messages` aliases. Grant the
assistant's identity each alias offered. `Status` lists one model
credential per alias, `{name: <alias>, provider: "gateway", model:
<alias>}`; a session starts on any of them and `PATCH /sessions/{id}`
with `credential` switches it.

A session's provider kind is the wire format of its history, and a
switch keeps it (another kind answers 409, and a new conversation is
needed): a `messages` alias is `anthropic`, the same kind as a vault
anthropic credential, and a `chat` alias `openai_compat`, the same as a
vault openai_compat credential. So a conversation moves between a vault
Claude credential and a `messages` alias, and between `chat` aliases,
and never from one kind to the other.

Two modes:

- **The gateway alone** (`OfferCredentials` false, the earlier
  behaviour). No model credential is read. `Alias`, or the first alias
  offered, is the default. A session that names no offered alias (one
  made with a vault credential, an alias since removed, or the name
  `gateway`, `instance.GatewayCredentialName`, from before there was a
  choice) goes on with the gateway's default: `Alias`, else the first
  `messages` alias, else the first alias.
- **Beside the credentials** (`OfferCredentials` true). The model
  credentials of `Credentials` (the vault's, in the admin) are offered
  too, and the default of a new conversation is `Alias` when set, else
  the caller's default model credential, else the first alias. `Status`
  lists the default's group first: the aliases, then the credentials, or
  the other way round. A name resolves in this order: an offered alias
  is the gateway's (the sessions the first mode stored name their alias,
  and stay on the gateway), `gateway` is the gateway's default, then a
  credential of that name, and any name neither holds goes on with the
  gateway's default. A credential whose name is an offered alias, or
  `gateway`, is shadowed: never listed or resolved, with one warning per
  name that names only the name. A credential whose `ai_provider` is
  `gateway` is never listed or resolved either.

Either way, embedding, rerank and MCP server credentials come from
`Credentials` (nil is allowed with a gateway), and the credential test
still tests the vault's. The gateway's provider is the service's alone
and always built from `URL` and an offered alias (one not offered is
refused): the credential test and the model list, which build providers
from what a caller names or sends, cannot reach it, and no stored
credential can point it, or its token, anywhere else. A URL that is not
a `/v1` base, an alias of an unknown type, no alias at all, or a missing
token fails `New` naming the field.

In the admin a nil `Token` is the admin's own: the assistant calls as
the service identity `admin.AIServiceName` (`admin_assistant`) of the
admin account, made on first use like any service identity. The bearer is
the current JWT of a `ServiceSession` of that identity (24 h, renewed at
12 h), opened on first use and closed with the assistant. It lives in
memory only: never in
the vault, a log line or a usage record. The gateway grants machines by
public key, so the host gives that identity a static grant of the aliases;
`AIGatewayIdentity()` returns it (and needs the admin account, so call it
after the admin server has bootstrapped). The identity is the assistant's,
whoever asks: the gateway's records attribute the spend to
`admin_assistant`; the assistant's own records keep the user.

```go
id, err := adminServer.AIGatewayIdentity()
gw, err := gateway.NewServer(gateway.Options{ /* ... */ Grants: map[string][]string{id: {"claude-opus-5-5", "claude-sonnet-5-5", "gemini-pro"}}})
err = adminServer.StartAI(admin.AIOptions{
    Dir: root,
    ModelGateway: &instance.ModelGateway{
        URL:   "https://" + host + ":9930/v1",
        Alias: "claude-opus-5-5", // the default; "" is the vault's default credential with OfferCredentials
        Offered: []instance.GatewayAlias{
            {Name: "claude-opus-5-5", Type: instance.GatewayMessages},
            {Name: "claude-sonnet-5-5", Type: instance.GatewayMessages},
            {Name: "gemini-pro", Type: instance.GatewayChat},
        },
        OfferCredentials: true,          // the vault's model credentials too
        HTTPClient:       gatewayClient, // TLS roots of the gateway's certificate; nil: the system roots
        // Token nil: the admin's own identity
    },
})
```

Usage is counted once. The gateway records every call it relays, with
its cost; the assistant still records each run (turns, tool calls,
tokens, the caller), but a run whose provider reports `ViaGateway`
(`ai.GatewayRouted`) is recorded with provider `gateway`, `alias` set to
the model, no `credential` and `cost_micros` zero. So AI > Usage's spend
comes from the gateway's records alone; token totals summed over every
instance count such a run twice (once per run, once per call), so read
tokens per instance. The assistant's budgets are charged with the cost the
gateway answers all the same ("Budgets" below).

**Through the gateway of another deployment.** `ModelGateway` with a nil
`Token` needs a gateway that trusts this admin's accounts.
`AIOptions.RemoteGateway` is for one that does not, because another
operator runs it:

| | `ModelGateway`, nil `Token` | `RemoteGateway` |
|---|---|---|
| Bearer | the JWT of this admin's `admin_assistant` service | a gateway key (`bgw_`), read from a file |
| Grant | static, given by the host that runs both | the grant and budget of the key's identity, in the other deployment |
| Offered to | every account, unless the host sets `Accounts` | the accounts `ai.gateway_accounts` names; the admin account alone without it |
| Aliases | named by the host (`Alias`, `Offered`, `More`) | read from the gateway's `GET /v1/models`, at the start and every minute by default |
| Cost | in the gateway's records, collected by this admin | on this admin's run records, as the gateway answers it, and in the other deployment's own records |
| Assistant's budgets | charged with the cost the gateway answers | the same |
| Caller named to the gateway | no, unless `Attribution` is set | with `ai.gateway_attribution = true` |

A product hosts it with two lines and no configuration code of its own:

```go
rg, err := admin.AIRemoteGateway(c.V, logger) // nil when ai.gateway_url is unset
// on err: log it and go on; rg is nil and the assistant uses the vault's credentials
err = adminServer.StartAI(admin.AIOptions{Dir: root, RemoteGateway: rg})
```

The installation sets `ai.gateway_url` and `ai.gateway_key_file`. When its
users are in other accounts than the admin's it also sets
`ai.gateway_accounts`, a list of account ids or names, or `["*"]` for every
account: without it the aliases are offered to the admin account alone, and
a caller of another account has the vault's model credentials and nothing
else. Optional are `ai.gateway_alias`, `ai.gateway_offer_credentials`
(default true), `ai.gateway_refresh` (default `1m`), `ai.gateway_ca_file`
and `ai.gateway_attribution` (default false). The constants are
`admin.AIGatewayURLKey` and those beside it. `StartAI` owns `rg` from the
call on and closes it; `RemoteGateway` and `ModelGateway` together are an
error. A gateway that cannot be reached is not an error: the last list of
aliases stays offered. What a user sees and how to rotate the key are in
`docs/AI.md` section 9.

The code: `ai/instance/gateway_remote.go` (the key file, the alias list,
the refresh), `admin/ai_remote_gateway.go` (the configuration),
`admin/ai_gateway_accounts.go` (which accounts it is offered to) and
`StartAI` in `admin/ai.go`. The model calls themselves are
`ai/instance/gateway.go`'s, as for any `ModelGateway`.

**An assistant of the product's own.** A product that runs an
`ai/instance` beside the admin's assistant passes its options through
`AdminServer.AIHostOptions`, after `StartAI`:

```go
opts := adminServer.AIHostOptions(instance.Options{Name: "media_service", /* ... */})
```

The instance then offers the admin's model gateway to the same accounts,
and is held by the same budgets, required or not as the admin's are. A
field the admin has nothing for stays as it was. `docs/AI.md` section 10
has a full example (`admin/ai_host.go`).

**Budgets.** The admin's assistant holds each account and each user to a
daily and a monthly amount in US dollars (`ai/budget`). `StartAI` opens
the store `{Dir}/ai/budget.db`, gives the assistant and the All assistant
the same `*budget.Budgets`, and mounts `/api/v1/ai/budgets`. A product
adds only the store to its metrics:

```go
if st := adminServer.AIBudgetStore(); st != nil {
    stores = append(stores, storemetrics.StoreInfo{Name: "ai/budget.db", Store: st})
}
```

A super administrator sets the limits on AI > Budgets; with none set nobody is
held. A user's own limit comes first, then the most generous allowance among
the groups their identity provider named (section 3, "Groups of a federated
sign-in"), then the default for users. A group's limit is an allowance for
each member, not a sum they share. Each model call is charged as soon as it
ends, with the cost the gateway answers, whether the gateway is this
deployment's or another's. A caller that a budget holds has at most 4 runs in
flight, and is refused on a model that reports no cost: a vault credential, or
an alias without a price once an answer has shown it. An alias priced at zero
on purpose (`prices.request = "0"`) reports a cost of zero and is allowed.

The budgets are a condition of answering: a store that cannot be opened or
read refuses the runs with 503. `cmd/admin` reads `ai.budgets_optional`
to let them go on; a product with its own `startAI` passes it:

```go
admin.AIOptions{ /* ... */ BudgetsOptional: c.V.GetBool(admin.AIBudgetsOptionalKey)}
```

A host without the admin server passes `instance.Options.Budgets` and
`BudgetsRequired`, and one with rules of its own sets
`ai.ServiceOptions.Limiter`. `docs/AI.md` section 21 has the refusals, the
known limits and an example. These are not the gateway's budgets (section
18), which hold one calling identity, such as the whole of another
deployment.

The code: `ai/budget` (limits, ledger, the check, the meter; `groups.go`
has the rule for groups), `admin/ai_groups.go` (a user's groups), `ai/limit.go`
(the contract), `ai/service.go` and `ai/agent.go` (where a run asks),
`admin/ai_budget.go` and `admin/ai_budget_handlers.go` (the routes).

**Import boundary.** `ai/...` imports `admin/client`, `logger`, and
`github.com/bboxsys/store`, never root `admin` or a product; only
`ai/instance/serverhost` imports `server` (no cycle: `server` imports no
`ai` package), so a host agent can use `ai/instance` without linking the
HTTP server. Root `admin` imports `ai/instance` to host it. The SDKs
(anthropic-sdk-go, the MCP go-sdk, chromem-go) are linked only into
processes that import those subpackages.

**Append-only history.** `Message.Content` is the provider's native
content-block JSON and is never edited after it is appended: current
models bind reasoning blocks to the conversation that produced them.
Context pressure is handled by the provider's server-side compaction
(on unless `anthropic.Options.DisableCompaction`), not by trimming
history. A session with messages is bound to its provider kind: `PATCH
/sessions/{id}` with `credential` switches its credential and model within
that kind, and anything that would rewrite history is a new session.
Unanswered tool calls are
answered, never removed: a turn that stopped with calls for a reason other
than `tool_use` gets `not run: ...` error results appended, and the
service runs `RepairDanglingToolCalls` on every session it loads. The
service locks a session (by account, user, and id) before loading it, and
a panic in a run becomes an `error` event.

**Approval.** The default denies every tool that is not read-only.
`AllowWrites` lifts that for all tools; `AllowTools` names the few whose
writes stay in the caller's own scope (`memory`, `remember`), so memory
works with writes off. API tools dispatch through the service's own
handler with the caller's bearer: there is never a tool-only path to a
store. Remote MCP tools are writes unless their credential sets
`mcp_trust_read_only = "true"`.
`AllowWriteTools` (also in `instance.Options` and `AIOptions`) names writes
the assistant may make in a conversation though `AllowWrites` is off, such
as saving a draft: for a user who may write, never for a viewer, and not on
`/mcp`. The tools keep saying that they write; do not mark a write tool
read-only to get it past the policy.

---

## 14. Embedded documentation (docsite, ai/docsearch)

A product ships its Starlight documentation inside its binary, serves it
at a prefix of its UI server behind a session cookie the SPA sets with
the user's bearer, and gives its assistant the pages as searchable,
citable sections. The Go half is `docsite` (load, keyword search, gated
handler) and `ai/docsearch` (corpus, vectors, tools); the browser and
Starlight half is `@bboxsys/ui` (`docsSite`, `DocsGate`,
`openDocsSession`). `docs/DOCSITE.md` is the reference, with the
checklist for a new product. The keyword search is `search/bm25`
(section 15).

## 15. Keyword search (search/bm25)

`search/bm25` is an in-memory BM25 index over generic records: an id and
weighted text fields. It never knows what a record stands for; the caller
keeps its own map from id to its data and narrows a search with a filter.

```go
ix := bm25.New(bm25.Options{})    // Tokenizer (bm25.Tokenize), K1 (1.2), B (0.75)
err := ix.Add(bm25.Record{ID: id, Fields: []bm25.Field{
    {Text: title, Weight: 3}, {Text: headingPath, Weight: 2}, {Text: body, Weight: 1},
}})                                // replaces a record with the same id
ix.Remove(id)
res := ix.Search(ix.Parse(`rotate "signing key" -staging`), bm25.SearchOptions{
    Limit: 50, Filter: inScope, ExpandBelow: 10, // Match: AllFirst (default), All, Any
})
// res.Hits: ID, Score, All; res.Total before the limit; res.Expanded
err = ix.Add(bm25.Record{ID: id, Fields: fields, Group: scope}) // statistics kept per group
res = ix.Search(q, bm25.SearchOptions{Groups: []string{"a", "b"}})  // nil: every group; empty: none
ix.StatsOf([]string{"a"}); ix.DocFreqIn(term, []string{"a"})       // Stats and DocFreq of those groups
```

- A field's weight multiplies its term counts and its length, as if the
  field were written that many times. Positions are kept per field, so a
  phrase never spans two fields.
- `Parse` reads the syntax of PostgreSQL's `websearch_to_tsquery`: every
  word is required, `"quoted words"` are a phrase, `-word` and
  `-"a phrase"` exclude, and `or` between two items makes them
  alternatives. A word that gives several terms (`ai.allow_writes`) is a
  phrase of them. `Query`, `Clause` and `Phrase` are exported, so a caller
  can build a query in code; `bm25.Terms(...)` makes one clause per term.
  A query of exclusions only matches nothing.
- `Match`: `AllFirst` ranks records that match every positive clause
  ahead of records that match some, each group by score, ties by id;
  `All` drops partial matches; `Any` is plain BM25. `Hit.All` says which
  group a hit is in.
- With `ExpandBelow` set, a search that finds fewer records than that and
  excludes nothing runs again with each plain term of four runes or more
  widened to the vocabulary words within `MaxEdits` (one edit up to seven
  runes, two from eight; a transposition is one edit), at most eight per
  term, scored at `1/(1+edits)`. `Result.Expanded` lists the words added.
  The vocabulary is bucketed by length with a rune-mask prefilter; a
  lookup over 300,000 words takes well under a millisecond.
- `Filter` is asked once per matching record. A search reads the index
  as it was after the last write that returned before the search began.
  It takes that state with one atomic load and holds no lock while it
  runs, so searches never wait for one another and `Add` and `Remove`
  never wait for a search. Writers wait for one another, and `Add`
  tokenizes before it takes the writer's lock. The first search after a
  write publishes the writer's state, waiting at most for a write in
  progress. The next write copies what it changes: pages of 64 terms,
  groups or dead-set words, a term's per-group lists, and the maps of
  group names and vocabulary buckets. A write after a search therefore
  copies a few KiB per term it touches plus the term directory (8 bytes
  per 64 terms), and a bulk load with no search between its writes copies
  nothing. Records, posting arrays and vocabulary buckets are only
  appended to; a compaction or a rebuild writes new ones.
  `search/bm25/cow.go` explains this at its top.
  `TestASearchReadsTheIndexAsItBegan` holds a search across replacements,
  renumbering and dropped terms and compares it with an index of the
  records it began with. `BenchmarkBehindACostlySearch` measures a write
  and a typical search behind a costly one.
- A record may name a `Group` ("" is a group like any other; at most
  `MaxGroups`, 65535, at once, and `Add` fails past it). A search with
  `Groups` set sees only those groups. The record count, average length,
  each term's and phrase's document frequency, `Filter`, `Total`,
  `ExpandBelow` and the spelling variants (words a visible record holds,
  ordered by their frequency there) are all taken over the visible
  records. So the search answers as an index of those records alone
  would, which `TestGroupsRankAsTheirOwnIndex` holds. Each term keeps a
  posting list per group, so a search reads the visible groups' postings
  only. `Add` moves a replaced record's statistics to its new group. Put
  records whose readers must not learn about one another (Brian: the
  scopes of an account) in groups instead of narrowing them with `Filter`
  alone, since a filter runs after the statistics are counted. Record
  length totals, per group and for the index, are kept with compensated
  summation.
- `Tokenize` lowercases, splits Unicode letters and digits, folds simple
  plurals, and indexes a compound identifier whole and by its parts, with
  the parts at consecutive positions. `WithoutStopWords(t,
  bm25.EnglishStopWords)` drops PostgreSQL's English stop words and keeps
  their positions. There is no stemmer beyond plurals.
- `Stats` and `DocFreq` are exact after every change. A removed record
  leaves dead postings until its lists are half dead, and slots are renumbered once dead records outnumber live ones. A word
  no record holds any longer keeps its place in the vocabulary, and
  searches and spelling variants skip it, until dead words pass 1,024 and
  outnumber live ones; the index is then rebuilt with new term ids. A
  rebuild holds the writer's lock while it runs, and a search that arrives
  after a write it has not seen waits for it. 100,000 records of 50
  words take about a second to index and about 50 MB.

## 16. Vector search (ai/vector)

`ai/vector` is nearest-neighbour search over vectors held in memory, by
cosine similarity. Like `search/bm25` it is generic: a vector has a string
id and nothing else. The caller keeps its own map from id to what the
vector stands for, keeps one index per partition it must keep apart (an
account, a scope, an embedding model), and narrows a search with a filter.

```go
ix, err := vector.New(vector.Options{Dim: 1024}) // HNSW; M 16, EfConstruction 200, EfSearch 100,
                                                 // RebuildFraction 0.2, ExactBelow 5000, Int8 false
err = ix.Add(id, vec)                 // replaces id; copied and normalized; ErrDim, ErrVector
err = ix.AddBatch(ids, vecs)          // all or none; a large batch builds the graph on all cores
b, err := vector.BeginBulk(ix, n)     // an empty index; n sizes its arrays (0 is fine)
err = b.Append(id, buf)               // normalizes buf in place and copies it once; buf is yours again
err = b.Finish()                      // builds the graph once; vector.ErrBulk if the index was written meanwhile
err = b.FinishContext(ctx)            // Finish that stops between the graph's insertions; ctx.Err(), the index as BeginBulk found it
ix.Remove(id)                         // a tombstone in the graph until the next rebuild
hits, err := ix.Search(query, 10, inScope) // []Hit{ID, Score}, best first; filter may be nil
ix.Len(); ix.Dim(); ix.Stats()        // Kind, Len, Tombstones, Graph, Levels, Rebuilds, Bytes, ...
err = ix.Save(w, seq)                 // seq: the caller's change-log number the snapshot covers
ix, seq, err := vector.Load(r, opts)  // errors.Is(err, vector.ErrSnapshot): rebuild from your records
vector.NewExact(opts)                 // the brute-force scan, and the yardstick for recall
err = vector.Normalize(dst, src)      // the normalization an index applies on insert; dst may be src
```

- Vectors are normalized on insert, so the score is the dot product,
  between -1 and 1. A zero, NaN or infinite vector is refused.
  `vector.Normalize(dst, src)` is that normalization, for a caller that
  holds the vectors elsewhere and orders candidates exactly (a rescoring
  pass after an int8 search): the dot product of two `Normalize`'d
  vectors is the score a float32 index gives them. A `dst` of another
  length is `ErrDim`, a vector that cannot be normalized `ErrVector`, and
  `dst` is untouched then.
- `HNSW` keeps no graph below `ExactBelow` live vectors and scans, which
  at that size is exact and faster. It builds the graph when the index
  reaches `ExactBelow` and drops it under half of it; negative always
  keeps one. A removed or replaced vector stays in the graph as a
  tombstone that searches walk through and never return; past
  `RebuildFraction` of the graph it is built again from the live vectors.
  `Rebuild` forces that.
- A vector added again unchanged (the same vector once normalized; with
  `Int8`, the same quantized vector) changes nothing: no graph insert and
  no tombstone. `AddBatch` leaves such vectors out before it decides
  whether the batch rebuilds the graph. An id a batch names twice is
  applied in order.
- Searches run in parallel. Writes are serialized; a write computes its
  links while searches go on and holds the lock only to apply them. A
  whole graph (at `ExactBelow`, on a rebuild, for an `AddBatch` of at
  least a quarter of the index) is built aside on all cores and swapped
  in, so searches never wait for it. Load an index with `BeginBulk` when
  its vectors are read one by one, from a store or a file: each `Append`
  normalizes the caller's buffer in place and copies it into the index's
  own arrays, so the load holds the vectors once. `Finish` builds the
  graph once and installs the load. It fails with `ErrBulk` if the index
  was written since `BeginBulk`: an `Add`, an `AddBatch`, a `Remove` that
  found its id, a `Rebuild`, or another Bulk's `Finish`. This holds even
  when those writes left the index empty again, and the index then keeps
  what those writes left. A `Bulk` dropped without `Finish` changes
  nothing. `FinishContext(ctx)` is `Finish` that checks `ctx`
  before the build and between the graph's insertions; once `ctx` ends it
  answers `ctx.Err()` and the index stays as `BeginBulk` found it (empty,
  its write count and its random source unchanged, so a new `BeginBulk`
  succeeds and a seeded index builds the same graph). The `Bulk` is done
  after it either way. `Finish()` is `FinishContext(context.Background())`,
  which costs no check. `AddBatch` needs every vector held first and makes a
  normalized copy of them all; use it for a batch already in memory.
  Never load with one `Add` at a time. `Seed` builds on one goroutine so the same
  writes give the same graph; it is for tests.
- A filter is a `func(id string) bool`, asked under the read lock: keep it
  fast and never call the index from it. The search estimates from a
  random sample of 256 what share of the index the filter lets through and
  takes the cheaper of a walk through the graph (about 16 x `EfSearch` /
  share comparisons, each costing about three of a scan's, the rate
  measured from the index's own searches) and a scan of the vectors the
  filter passes. A walk that runs past twice its estimate scans instead.
  Both keep their recall (at least 0.99 down to 1/70 in the tests). A
  filter is not a substitute for a separate index when partitions must
  never mix.
- `Int8` stores each vector as int8 with one float32 scale; the query
  stays float32. It cuts the vectors to a quarter at a small cost in
  recall (below).
- A snapshot is versioned and carries the kind, dimension, `M`,
  `EfConstruction`, int8, the caller's sequence number, the slots with
  their tombstones, the graph link for link, and a CRC-32C. `Load` checks
  them and the options the caller passes (a nonzero `Dim`, `M`,
  `EfConstruction`, and `Int8` must match), so a foreign, damaged, cut or
  outdated file, or one built with other parameters, returns
  `ErrSnapshot` and never a half-loaded index. `EfSearch`,
  `RebuildFraction`, `ExactBelow` and `Seed` are taken from the caller.
  Save writes a snapshot with the sequence it covers; at start, load it and
  replay only the changes after that sequence. Save does not hold writes
  while it writes to disk. With a graph, it copies the tombstones under
  the writer's lock and reads the links in pieces under it, so writes
  wait only while a piece is copied; the snapshot is the index as it was
  when `Save` began, less any link to a vector added since. Without a
  graph, a write changes a vector in place, so Save copies the store
  under the lock and writes the copy. That costs a second copy of the
  scope's vectors while the snapshot is written: 5,000 vectors of 1,024
  dimensions are about 20 MiB. The copy is bounded at 64 MiB. A larger
  store without a graph, which only a high `ExactBelow` allows, is written
  under the writer's lock instead, so its writes wait for the disk while
  it is saved. `Exact.Save` holds writes for its whole write.

Measured on an Apple M4 Max (16 cores) with defaults, on clustered
synthetic data (1,000 centres), recall at 10 against `Exact`; the commands
are at the top of `bench_test.go`. Build is one `AddBatch` on all cores.

| Vectors | Dim | Index | Search | Recall@10 | Heap per vector | Build |
|---|---|---|---|---|---|---|
| 100,000 | 384 | Exact | 5.8 ms | 1 | 1.6 KB | |
| 100,000 | 384 | HNSW | 0.30 ms | 0.9995 | 1.7 KB | 7 s |
| 100,000 | 384 | HNSW int8 | 0.27 ms | 0.988 | 0.6 KB | 6 s |
| 100,000 | 1024 | Exact | 17 ms | 1 | 4.2 KB | |
| 100,000 | 1024 | HNSW | 0.52 ms | 0.999 | 4.3 KB | 13 s |
| 100,000 | 1024 | HNSW int8 | 0.50 ms | 0.986 | 1.2 KB | 15 s |
| 1,000,000 | 384 | Exact | 57 ms | 1 | 1.6 KB | |
| 1,000,000 | 384 | HNSW | 0.31 to 0.36 ms | 0.95 to 0.97 | 1.8 KB | 58 s |
| 1,000,000 | 384 | HNSW int8 | 0.33 ms | 0.949 | 0.6 KB | 48 s |
| 1,000,000 | 1024 | Exact | 176 ms | 1 | 4.2 KB | |
| 1,000,000 | 1024 | HNSW | 0.66 to 0.74 ms | 0.90 to 0.93 | 4.3 KB | 93 s |
| 1,000,000 | 1024 | HNSW int8 | 0.58 ms | 0.934 | 1.3 KB | 97 s |

- The graph's links cost about 150 bytes a vector over the vectors
  themselves; the rest is the id and its map entry. `Stats().Bytes`
  estimates the heap within 2 percent.
- At a million vectors `EfSearch` 100 is not enough on this data: 200
  gives 0.995 (384 dimensions, 0.40 ms) and 0.978 (1024, 0.78 ms), 400
  gives 1.000 and 0.999 (0.51 and 0.94 ms). Two parallel builds of the
  same data differ by one to three points of recall at `EfSearch` 100.
- `Add` into a graph of 100,000 takes about 1 ms at 384 dimensions and
  2.2 ms at 1024, about 13 times a vector's share of a parallel build.
- A filter letting half through costs 0.74 ms at 100,000 vectors of 384
  (a walk); narrower ones scan, about 1 to 3 ms, exact.
- Random Gaussian vectors, with no structure, are the hard case: at
  10,000 of 384 dimensions recall at 10 is 0.54 with `EfSearch` 100 and
  0.89 with 400. Real embeddings sit between that and the table.
- On a Xeon D-2146NT (16 cores), 100,000 vectors of 1,024 dimensions read
  one by one (`BenchmarkLoad`): `AddBatch` peaks at 870 MiB of heap for
  the 411 MiB the index keeps (2.1 times), a bulk load at 476 MiB (1.16
  times). A snapshot of a graph of 100,000 (`BenchmarkSaveWhileAdding`)
  holds an `Add` for at most 16 ms, where it held one for 478 ms when
  `Save` kept the lock.

`github.com/coder/hnsw` was evaluated and not adopted: at 100,000 vectors
of 384 and 1024 dimensions its recall at 10 was 0.00 to 0.05, at 20,000
it found a stored vector as its own nearest neighbour 90 times in 500,
replacing an id
panicked, a search after deletes panicked, and an import with a flipped
byte succeeded silently. It also has no locking, no filter and no
checksum. The graph here follows the HNSW paper and hnswlib's neighbour
heuristic.

## 17. Gotchas

- `ID.Middleware` before `auth.*` -- always (401s everywhere otherwise).
- Over NATS the account is the connection's: `natsapi` refuses a request
  naming another account (403) and fills the header when it is absent.
  `StartCollectors` needs a log store, a metrics store, or a started NATS
  API, else it errors; `StartNATSAPI` works before or after it.
- NATS headers are case-sensitive; `natsapi` reads them through an
  `http.Header` on both sides, so use the exported constants when
  publishing raw messages. nats.go 1.54 surfaces no responders as
  `nats.ErrNoResponders`; the transport maps it to `natsapi.ErrNoService`.
- A publish allow list on a JWT denies everything else: a scoped agent
  needs `user.BaselinePublishSubjects()` or it cannot get replies; the
  admin adds its own log and usage subjects (`user.OwnPublishSubjects`)
  to every such list it issues.
- `UserIDFromContext` after Bearer is the NATS public key; store lookups
  use `GetUserByPublicKey(accountID, publicKey)`.
- Without a store `RequireSuperAdmin`, `RequireRole` and `RequireAdmin`
  answer 403 to every caller.
- `NewAdminServer` panics on missing `Metadata["storeLocation"]` /
  `["tokenValidMinutes"]`.
- `NewStore` fails if `secrets.key` beside the store (or `SecretsKeyFile`)
  exists but is not a base64 32-byte key, and, for a store that holds
  sealed values, if it is missing: it never makes a new key for such a
  store. Losing the key makes every seed, token and secret of the store
  unreadable; list reads skip such records and log them, single reads
  fail.
- `ServeUI` must be called before `Start()` (AddHandlers reads the FS).
- A dev SPA's sign-in URL comes from the endpoint map, not the dev proxy.
  Use `BBOX_DEV_ENDPOINTS`; `ADMIN_PROXY_TARGET_DEV` only moves the proxy.
- Build tags: `-tags adminui` (admin SPA, this repo) vs `-tags ui`
  (a product's own SPA). Tags are global across modules -- that
  is why they differ.
- Root `admin` re-exports all of `admin/client` (compat.go aliases).
  Non-hosting services import `admin/client`.
- `messenger.Connect` and `controller.NewController` Fatal (exit) on
  failure; `supervisor.Get` Fatals on unknown name.
- `clientip.Middleware`, which every `server.Server` runs, passes the
  request on with the client address in its context
  (`clientip.FromContext`); `logger.LogRequest` calls
  `clientip.FromRequest(r)` directly.
- The client address is `clientip.FromRequest`: the peer, or, from a peer
  in `clientip.SetTrustedProxies`, the right-most untrusted
  X-Forwarded-For entry. Nothing believes the header by default. It is the
  one reader of the header and of a request's `RemoteAddr`
  (`clientip/readers_test.go` walks the module); `requestTransport` alone
  looks at `RemoteAddr` for the NATS bridge's mark.
- admin root `server_test.go`/`store_test.go` note in README is stale:
  admin tests were rewritten 2026-08-30 and pass.
- After adding an import of a module the workspace has not vendored yet
  (a new SDK, say), run `go work vendor`. The workspace vendor tree is
  gitignored, so nobody else's refresh brings it in, and the build fails
  with "inconsistent vendoring" until you do.
- An AI session with messages is bound to the provider kind that created
  it. `PATCH /sessions/{id}` with `credential` switches the credential and
  model within that kind and answers 409 for another; a session with no
  messages takes the new kind. A credential that now resolves to another
  provider makes `SendMessage` answer 409. Another kind means a new
  session, never an edit of the stored history.

---

## 18. Model gateway (ai/gateway)

One service in front of the model APIs a platform calls. Callers name an
alias and authenticate with the identity they already have; the provider
keys stay sealed in the vault and never leave the gateway. It serves
embeddings and rerank (G1), and OpenAI chat completions and the Anthropic
Messages API with streaming, prices, fallbacks and budgets (G2), so
Claude Code can run through it. The package is product-free: it knows
aliases, upstreams, identities and grants, never what a text stands for.

**Hosting** (the process that hosts the admin store; a gateway in a process
of its own takes `installation.Identities`, `gateway.NewRemoteKeys` and
`installation.NewUsage` in the place of the three,
[INSTALLATION.md](INSTALLATION.md)):

```go
cfg, unknown, err := gateway.ParseConfig(c.V.GetStringMap("gateway_server"))
if err == nil && len(unknown) > 0 { /* warn: keys, never values */ }
gw, err := gateway.NewServer(gateway.Options{
    Server: &server.ServerOptions{                   // Component gateway.ServiceName ("gateway_server")
        Application: app, Component: gateway.ServiceName,
        PrivateKey: key, Certificate: cert, CA: ca,  // or CertificateFile + PrivateKeyFile
        HTTPPort: 9930,
        // optional: Messenger + MessengerAccountID/JWT/Seed and NATSAPI: true
    },
    Config:           cfg,                            // validated by NewServer
    AdminAccountID:   adminServer.AdminAccountID(),   // the gateway's account; trusted
    IdentityStore:    adminServer.Store(),            // users vs agents/services, roles, accounts
    TrustedKeys:      trustedAccounts,
    TrustAllAccounts: false,
    StorePath:        root + "/gateway.db",           // grants and usage records
    Keys:             admin.NewGatewayKeyVault(adminServer.Store(), adminServer.AdminAccountID()),
    Grants:           map[string][]string{agentKey: {"embed"}}, // static, read-only
    UsageLocal:       adminServer.AIUsageStore(),     // in process; or UsagePublisher: messenger client
})
go gw.Start()        // poll gw.Ready(); gw.Close() on shutdown
// publish it: admin.ServiceEndpoint{Kind: gateway.EndpointKind ("model_gateway"), URL: ...}
// backup and store metrics: gw.Store(); log publishing: gw.Logger.AttachPublisher(...)
```

`cmd/admin` runs it from `[gateway_server]` with a port
(`cmd/admin/gateway.go`); `admin -init` seeds the section on the port after
the queue's, with an OpenRouter upstream and two aliases commented out.

**Configuration.** `ParseConfig` decodes the section and reports unknown
keys; the host's own keys (`port`, `trusted_accounts`,
`trust_all_accounts`, `nats_api`) are skipped. `Config.Validate` errors
name keys, never values. Names of upstreams and aliases are 1 to 64
lower-case letters, digits, `-`, `_`, `.`.

| Key | Meaning |
|---|---|
| `upstreams.{name}.kind` | `openai_compatible` (OpenRouter, llama.cpp, vLLM: embeddings, rerank, chat), `anthropic` (the Messages API; the key goes as `x-api-key`), `bedrock` or `vertex` (every type; below) |
| `upstreams.{name}.base_url` | base the routes hang off, e.g. `https://openrouter.ai/api/v1`; no user info, query or fragment. `nats://{service}/api/v1` reaches an `openai_compatible` API over natsapi (below) |
| `upstreams.{name}.credential` | name of the `ai_upstream` vault credential in the gateway's account; empty for a server that takes no key |
| `upstreams.{name}.credential_file` | optional file imported into that credential at start and again when it changes (checked at most every 30 s on use); trimmed |
| `upstreams.{name}.timeout` | per call, e.g. `"60s"` (default) |
| `upstreams.{name}.provider_policy` | default true on `openai_compatible`: send the alias's data policy as OpenRouter's `provider` object; false for a local server that refuses it. Never sent to `anthropic` |
| `upstreams.{name}.monthly_limit_usd` | the spend limit set at the provider for a month, as a decimal string; the upstreams view shows it less the cost the gateway recorded for the upstream this UTC month, as an estimate (Anthropic reports no balance to an API key) |
| `upstreams.{name}.balance_api` | `openrouter` reads the balance from `GET {base_url}/key` with the upstream's key (the key's `limit`, `limit_remaining`, usage for its `limit_reset` period; kept 5 minutes), `none` turns balances off; empty uses OpenRouter's when `base_url` is openrouter.ai |
| `aliases.{name}.type` | `embedding`, `rerank`, `chat` (openai_compatible) or `messages` (anthropic; name the alias after the Claude model id) |
| `aliases.{name}.upstream`, `.model` | the upstream and its model id |
| `aliases.{name}.dimensions` | embedding only: fixed size, a guarantee (below) |
| `aliases.{name}.input_type` | embedding only: fixed `query` or `document` |
| `aliases.{name}.data_collection` | `deny` (default) or `allow` |
| `aliases.{name}.zdr` | send `zdr: true` |
| `aliases.{name}.providers` | OpenRouter provider slugs (lower-case letters, digits, `-_./`): sent as `order` and `only` with `allow_fallbacks: false`, so a call never reaches another provider |
| `aliases.{name}.prices.{input,output,cache_read,cache_write_5m,cache_write_1h}` | US dollars per million tokens as decimal strings; price calls whose upstream reports no cost. Input and output once any is set; `cache_read` too on a messages alias; cache writes default to 1.25 and 2 times input |
| `aliases.{name}.prices.long_prompt_tokens`, `.long_prompt_factor` | every rate times the factor when the prompt (input plus cache reads and writes) passes the threshold (Claude Haiku 5.5: 100000, "5") |
| `aliases.{name}.prices.request` | US dollars per call, added to the token prices; may be set alone (a rerank on a cloud) |
| `aliases.{name}.prices.fast_factor` | every rate times the factor for a call run in fast mode (`usage.speed: "fast"`; Claude Opus 5.5: "2") |
| `aliases.{name}.prices.web_search` | US dollars per web search a messages call ran (`usage.server_tool_use.web_search_requests`), added to the token prices; may be set alone ("0.01" for Anthropic's $10 per 1,000 searches) |
| `aliases.{name}.prices.us_factor` | every token rate times the factor for a call whose request has a top-level `inference_geo: "us"` ("1.1" for Claude models that charge 1.1 times); needs `input` and `output` |
| `aliases.{name}.fallback` | another alias of the same type, tried once on a 429, a 5xx, a timeout, an unreachable upstream or the upstream refusing the gateway's key, before anything reached the caller; not followed further. An embedding fallback must serve the same model and dimensions. When the alias's upstream sends the provider policy, the fallback must send at least as much: an upstream that sends the policy, no looser `data_collection`, `zdr` when the alias has it, and `providers` that are a subset of the alias's. Otherwise the configuration is refused (`... fallback sends a looser data policy than the alias ({keys}); set fallback_policy = "account" to accept it`) |
| `aliases.{name}.fallback_policy` | `account` accepts a fallback whose data policy is looser than the alias's: one on an upstream whose policy is the account's (anthropic, bedrock, vertex) or that sends none. Needs `fallback` |
| `budget.daily_usd`, `budget.monthly_usd` | the spend limit of every caller whose grant sets none, administrators included; UTC periods; empty or "0" is none; a period can end above its limit by at most `max_in_flight` calls of one identity |
| `budget.max_in_flight` | how many calls one identity may have in flight at once, 1 to 1024, default 8; a gateway key counts as its owner; administrators and `count_tokens` included; not settable per grant. Past it a call is a 429 `too_many_in_flight` (`rate_limit_error` on the messages routes) with `Retry-After: 1` and `X-Should-Retry: true`, which clients retry |

An alias that sets no price, on an upstream not known to report its cost,
is unpriced (`Config.UnpricedAliases()`). Only an openai_compatible
upstream that sends the provider policy, as OpenRouter's does, is known to
report it. An unpriced alias's calls are recorded at 0 and count nothing
against a budget. `NewServer` logs one warning naming the unpriced
aliases. An alias that is free on purpose sets `prices.request = "0"` and
is not unpriced.

**Routes.** All bearer-authenticated; an unknown query parameter is a 400
(`apicontract`, document at `GET /api/v1/openapi.json`, exported as
`gateway.OpenAPI()`, every operation tagged `Gateway` with its request
body; `TestOpenAPIMatchesRoutes` holds it to the router).

| Route | Who | What |
|---|---|---|
| `POST /v1/embeddings` | granted | OpenAI shape: `model` (alias), `input` (string or at most 1000 strings), `dimensions`, `input_type`, `encoding_format` (`float` only). Answer `{object: "list", data: [{object, index, embedding}], model: <upstream model>, usage: {prompt_tokens, total_tokens}}` |
| `POST /v1/rerank` | granted | `model`, `query`, `documents` (at most 1000), `top_n`. Answer `{model: <upstream model>, results: [{index, relevance_score}], usage}`, best first; documents an upstream echoes are dropped |
| `GET /v1/models` | granted | `{object: "list", data: [{id: alias, object: "model", owned_by: "gateway", type, model, dimensions}]}`; clients key stored vectors by `model` and `dimensions`. `limit` is accepted and ignored (Claude Code's model discovery sends `limit=1000` and keeps ids containing `claude`) |
| `POST /v1/chat/completions` | granted | OpenAI shape, whole or streamed; model set to the alias's, the alias's `provider` policy and `usage: {include: true}` added on OpenRouter-style upstreams, `stream_options.include_usage` forced on a stream; a caller's `provider` is a 400 |
| `POST /v1/messages` | granted | Anthropic Messages, passed through: the body byte for byte but for `model` when the alias names another; `anthropic-version` (default `2023-06-01`) and `anthropic-beta` forwarded unfiltered; `?beta=true` passed on; a stream relayed event by event with a flush per event, pings included. The caller's `Authorization`/`x-api-key` never goes upstream; on bedrock and vertex no header goes upstream but the betas to vertex: the `anthropic-beta` values go into the body's `anthropic_beta`, and to vertex as the `anthropic-beta` header too |
| `POST /v1/messages/count_tokens` | granted | passed through like messages; logged, no usage record, no budget |
| the same under `/api/v1/` | granted | for callers over NATS: `natsapi` bridges `/api/` paths only, and a stream arrives whole there |
| `GET /api/v1/gateway/upstreams` | administrators | name, kind, base URL, credential name, `key_present`, `key_problem`, last failure kind and times and last success time (`last_error`, `last_error_at`, `last_ok_at`; kept in the store, below), and `balance` `{source: openrouter|estimate, limit_usd, remaining_usd, used_usd, period, checked_at, error}` when one can be known (the estimate is `monthly_limit_usd` less the upstream's month counter); `unpriced_aliases` (the upstream's unpriced aliases, for every kind); never the key |
| `GET /api/v1/gateway/aliases` | administrators | each alias with its fixed parameters, data policy, providers, prices, fallback and `fallback_policy`, and `unpriced` |
| `GET /api/v1/gateway/grants` | administrators | stored and static grants (`static: true`, read-only; `managed_by` on a managed one; a static grant carries the budget the host gave it) |
| `PUT /api/v1/gateway/grants/{identity}` | administrators | body `{aliases: [...]}`, `"*"` for all; records `updated_by` and `updated_at`; unknown alias 400, static or managed 409 |
| `DELETE /api/v1/gateway/grants/{identity}` | administrators | `{identity, deleted}`; static or managed 409 |
| `GET /api/v1/gateway/keys` | anyone; not with a key | gateway keys: every key for administrators, the caller's own otherwise; `[{id, name, identity, account, created_at, expires_at?, last_used_at?}]`, never the secret |
| `POST /api/v1/gateway/keys` | granted; not with a key | body `{name, expires_in_days?}`; a key for the caller's own identity; 201 `{id, name, identity, account, created_at, expires_at?, key}`, the secret shown only here; 21st key 409 |
| `DELETE /api/v1/gateway/keys/{id}` | owner or administrators; not with a key | `{id, deleted}`; someone else's key answers as an unknown one, `deleted: false` |
| `GET /api/v1/gateway/spend` | anyone | spend this UTC day and month against the budget: every identity with spend this month, a grant budget or an override for administrators, the caller alone otherwise |
| `GET /api/v1/gateway/budgets` | administrators | the configured default, the default override, the default in effect, every identity's override, and `overrides_enabled` |
| `PUT`, `DELETE /api/v1/gateway/budgets/default` | administrators; not with a key | override the default budget, or return it to the configuration's; 409 while `budget_overrides` is false |
| `PUT`, `DELETE /api/v1/gateway/budgets/identities/{identity}` | administrators; not with a key | override one identity's budget, or return it to the configured one; 409 while `budget_overrides` is false |
| `GET /api/v1/gateway/console` | administrators | the console's entries that do not apply: `shadowed` (names the configuration took) and `problem` (why none applies) |
| `PUT`, `DELETE /api/v1/gateway/upstreams/{name}` | administrators; not with a key | a console upstream (`UpstreamInput`; `api_key` imported into the vault, never stored or answered), applied at once; a configured name 409, an upstream an alias calls 409 on delete, the merged configuration checked whole (400 naming the key) |
| `PUT`, `DELETE /api/v1/gateway/aliases/{name}` | administrators; not with a key | a console alias (`AliasInput`), callable at once; a configured name 409, the merged configuration checked whole (400) |

**Console upstreams and aliases** (`catalog.go`). Upstreams and aliases
an administrator adds from the console live in the gateway's store
(`gateway_console_upstream:{name}`, `gateway_console_alias:{name}`)
beside the configuration's, which is never written; `GET upstreams` and
`GET aliases` say each entry's `source` (`config` or `console`), and a
console upstream's saved `settings` without its key. The gateway calls
through one catalog, the two merged and checked as one `Config`
(`Validate`): a write builds the next catalog, checks it, stores the
entry and swaps it in, so a call in flight keeps the catalog it began
with and nothing restarts; an upstream whose settings did not change
keeps its state. A console name the configuration takes later is kept
and not applied (`shadowed`); a configuration that no longer fits the
console's entries applies none of them and says why (`problem`).
`Server.AliasTypes` is the live list, for a host that offers aliases
(`instance.ModelGateway.More`); a static grant of `"*"` covers console
aliases too. `Server.LiveConfig` is the merged configuration itself, a
copy, for a host that checks what its aliases call.

The last call of each upstream survives a restart: it is kept in the
gateway's store under `gateway_upstream:{name}` and loaded at start,
where the records of upstreams no longer configured are deleted. A
record is written when the outcome kind changes (ok to failed, failed to
ok, one error kind to another) or when the one written is more than a
minute old, never once per call, and `Close` writes what is pending. A
write that fails is logged by kind (`store_write`) and never fails the
call; the view then answers from memory.

The list routes answer the whole array unless `limit` or `offset` is
named, then a `ListPage` (the admin's convention). "Administrators" are
account administrators of `AdminAccountID`: grants name identities of
every account, so a tenant's administrators do not manage them.

A host that defines identities outside the console (Brian's
`BrianAgent`) writes their grants with `Server.PutManagedGrant` (a
`Grant` with `managed_by`) and removes them with `DeleteManagedGrant`.
The routes answer 409 `managed by {managed_by}` for such a grant, and the
two methods return `ErrNotManaged` rather than touch a grant an
administrator set. `PutManagedGrant` writes nothing when the stored grant
has the same aliases, budget and `managed_by`: its `updated_at` stays the
time of its last change, and no `gateway: managed grant set` line is
written.

**Callers.** The bearer is a user's, an agent's or a service's NATS user
JWT, from `Authorization: Bearer` or `x-api-key`. OpenAI-style clients do
not send `X-Blackbox-AccountID`; without it (and without `?accountID=`)
the account is the token's issuer, and `Auth.Bearer` still requires that
account to be trusted and validates the token against it. With
`TrustAllAccounts` an account the identity store knows is trusted on its
first request. The identity follows Brian's knowledge service: a user is
`{accountID}:{email}` (looked up by public key), an agent or a service its
public key. An account administrator (a user of the request's account
with the administrator role; agents and services never) may call every
alias. Anyone else needs a static grant (`Options.Grants`; their budgets,
by identity, are `Options.GrantBudgets`, amounts checked as a `Budget`'s)
or a stored
one listing the alias. No grant is a 403; an alias the caller may not
call answers 404 exactly like a missing one.

**Upstream calls.** `POST {base_url}/embeddings` and `{base_url}/rerank`
with `Authorization: Bearer <key>`, `model` the alias's model, the fixed
parameters and, with `provider_policy`, `provider: {data_collection, zdr,
order, only, allow_fallbacks}`. A caller-sent `provider` is a 400, and a
caller `dimensions` or `input_type` that differs from the alias's fixed one
is a 400; where the alias fixes neither, the caller's goes through. Fixed
(or asked) dimensions are a guarantee: an upstream that answers longer
vectors has each cut to the first N components and scaled to unit length
(`rag.Shorten`); a shorter one fails the call (502). The key is read from
the vault on every call, so a key entered on the Credentials page (Gateway
keys tab) applies at once. A missing key or an unreadable credential file
never fails the start; that upstream answers 503 and the upstreams view
says why.

| Outcome | Answer | Kind (usage `error`, log) |
|---|---|---|
| no key | 503 | `no_key`, `key_type`, `no_vault`, `vault_error`, `credential_file_unreadable`, `credential_import_failed` |
| upstream 401 or 403 (about the gateway's key) | 502 | `upstream_auth` |
| upstream timeout | 504 | `timeout` |
| other upstream status | 502 | `status_{code}` |
| upstream redirect (3xx) | 502 | `status_{code}`; never followed, no fallback |
| unreachable, malformed answer | 502 | `unreachable`, `malformed` |
| a bedrock or vertex credential that does not parse | 502 | `credential` |
| upstream over NATS: no connection or no instance | 503 | `unreachable` |

Request bodies are at most 8 MiB (32 MiB for chat and messages). Every
model route runs the same steps in this order: the caller and its grant
(401, 403) before a byte of the body is read; a slot among the caller's
calls in flight (429 `in_flight`); the body, read under a 30 s idle
deadline that moves forward as bytes arrive (408 `body_timeout`; over NATS
the body is already in memory); then the alias, its type and the budget
(404, 400, 429 `budget_*`). The slot is held until the call's usage record
is written. No
error, log line or usage record carries a text, a query, a document, an
upstream answer, a URL with its query, or a key.

**Chat and messages.** An upstream answer other than 200 from the last
alias tried reaches the caller as it came (status, body, `retry-after`,
`x-should-retry`, `anthropic-ratelimit-*`, `request-id`): Claude Code
recovers by the upstream's wording. A 401 or 403 is about the gateway's
key and stays a 502, and so does a redirect: no upstream client follows
one. Such an answer's log line is a warning when it is a 4xx other than
429 (the upstream refused the request; a 5xx always is one), and names
the upstream's error type (`errorType`) and the request field its
message begins with (`errorField`, as `context_management` in
"context_management: Extra inputs are not permitted"), each only when it
is a single token: the message itself is never logged (`refusal.go`).
The gateway's own refusals, a spent budget among them, stay at info. To
Vertex the betas go both in the body's `anthropic_beta` and as the
`anthropic-beta` header: Vertex enables a beta that changes the
request's shape (compaction's `context_management`) from the header
alone. Server-side refusal fallback is on neither cloud: the body's
`fallbacks` and any `server-side-fallback-*` beta are left out of a
Bedrock or Vertex request (`cloudOnlyBeta`), so a refusal there stays a
refusal. Errors the gateway makes itself are in Anthropic's
shape (`{type: "error", error: {type, message}}`) on the messages routes
and the OpenAI shape elsewhere. A chat or messages body that names its
model more than once (`model` twice, or a key such as `Model`) is a 400,
and on a chat alias whose upstream (or fallback's) sends the data policy
so are `models` and `route`. The upstream's `timeout` bounds the wait
for the answer's headers; a stream then runs as long as the upstream
sends. A stream line is at most 8 MiB; a longer one ends the call
(`malformed`) and the caller's stream where it stands. Once a stream's
headers are in, the gateway, not the caller, ends the upstream request. A
caller that leaves after the answer's last content (a `content_block_stop`
with no `content_block_start` after it; a chunk with a `finish_reason`) is
read on, written nothing, to the end marker, the upstream's end or 60 s,
so the upstream's own usage is recorded (outcome `canceled`); this holds
for Bedrock's event stream too, and for a caller gone before the write of
that last content returns. A caller that leaves at any other point,
or content that starts again while draining, cancels the upstream request
at once. A call that ends without its usage is charged an estimate: output
tokens are the most reported or the generated content relayed at 4 bytes
a token, input tokens those reported or the body's at 4 bytes a token,
where a picture sent inline in a message counts 1,600 tokens (or its own
size when smaller) instead of its base64. It is priced at the alias's
prices, else, for an alias whose upstream reports its cost, at the
highest rate a call of at least 1,000 tokens of that alias reported since
the start, else at 0. Its record says `estimated: true`, and it counts
against the budget. A stream that ends without
`message_stop` or `[DONE]` is recorded as `stream_incomplete`, one broken
off as `stream_broken`. Usage comes from the answer (`message_start` and
`message_delta` on a stream; the final chunk of a chat stream). Cost is
the upstream's `usage.cost` when it reports one, else the alias's prices;
an alias without prices records 0 (it is unpriced, above). A 200 answer
the gateway priced carries that cost to the caller as `usage.cost_micros`
(an integer, millionths of a US dollar, the number the usage record
gets): in a whole answer's `usage`, in the `usage` of a messages stream's
`message_delta` event (priced with `message_start`'s input), or in the
`usage` of the chat chunk that carries it; on every upstream kind, a
Bedrock event stream included. An unpriced call gets no field, a stream
without its usage none, and the upstream's own `usage.cost` stays as it
came; nothing else of the answer changes. The record
carries the thinking tokens (`usage.output_tokens_details.thinking_tokens`
on messages, `completion_tokens_details.reasoning_tokens` on chat), as
part of the output and priced once. The log line adds `thinkingTokens`,
`webSearches` and `estimated` when they apply. A spent budget
answers 429 `budget_exceeded` (`rate_limit_error` on messages) with
`Retry-After` in seconds until the period ends and `X-Should-Retry:
false`, so clients do not retry it.

**Usage.** One `ai/usage` record per call that reaches the upstream stage
(instance `gateway`, service `gateway_server`, stored in the gateway's
store), with the identity as `user_id`, `alias` (the one that served the
call: the fallback when it did), `operation` (`embeddings`, `rerank`,
`chat`, `messages`), `session_id` and `agent_id` (Claude Code's
`x-claude-code-session-id` and `x-claude-code-agent-id`),
`on_behalf_account` and `on_behalf_user` (below), the upstream as
`provider`, its model and credential name, input, output, cache-read and
cache-write tokens, thinking tokens, `estimated` when they are an
estimate, `cost_micros` (OpenRouter's `usage.cost`, credits, which are
US dollars, else the alias's prices), latency and outcome. It goes
to `UsageLocal` (the admin's `AIUsageStore` in process) or out through
`UsagePublisher`. Every call, refused ones included, logs one line:
identity, account, alias, operation, status, outcome, latency, tokens and
cost.

**On behalf of.** A client that calls for users of its own, such as the
assistant of another deployment with `ai.gateway_attribution = true`, may
name them: `X-Gateway-Account`, `X-Gateway-User` and `X-Gateway-Session`
on the messages, `count_tokens`, chat, embeddings and rerank routes. The
gateway puts them on the call's log line and usage record
(`on_behalf_account`, `on_behalf_user`, and `session_id` when Claude Code's
header is absent); `count_tokens` leaves no record, only the log line. A
value longer than 128 bytes or not printable ASCII is dropped. They are the key holder's claim: authentication, grants, budgets
and charges never read them, and they are not sent upstream. AI > Usage
has a tab for the account and one for the user.

**Console.** AI > Gateway (`/ai/gateway`, super admins) shows upstreams,
aliases and grants and edits stored grants. It reads the admin's proxy,
`GET /api/v1/ai/gateway/{upstreams,aliases,grants,keys,spend}`, `PUT`/`DELETE
/api/v1/ai/gateway/grants/{identity}`, `POST /api/v1/ai/gateway/keys` (the
answer carries the new key once, `Cache-Control: no-store`) and `DELETE
/api/v1/ai/gateway/keys/{id}`, which forwards to the
`model_gateway` endpoint with the caller's bearer and account header (a
401 from the gateway answers 502, so the console is not signed out).
Without the endpoint the proxy answers 503 "model gateway not configured"
and the page shows an empty state. Its tabs add each alias's prices and
fallback (detail in the inspector), a grant's budget in the grant editor,
the caller's keys (created and revoked there; the secret is shown once)
and spend against budgets per identity, whose inspector lists the
identity's sessions. AI > Usage shows cost and spend per
identity, per alias and per client session (`GET
/api/v1/ai/usage/sessions`, docs/AI.md section 11).

**Clients.** `rag.NewEmbeddingClient` and `rank.NewClient` work against
the gateway unchanged: provider `openai_compat`, endpoint the gateway's
`/v1` base, model the alias, bearer the caller's platform token
(`TestPlatformClientsAgainstTheGateway`).

### Upstreams over NATS (v0.34.0)

An upstream whose `base_url` is `nats://{service}/api/v1` is reached over
natsapi on the gateway's own NATS connection (its messenger's, the one it
is served over), in the gateway's account: a request for
`{base}/chat/completions` goes to `nats://{service}/api/v1/chat/completions`
through `natsapi.Transport` (`natsTransport` in `upstream.go`, which looks
the connection up for each call, so a host may attach its messenger after
`NewServer`; `Options.HTTPClient` is never used for it). A host wraps
that transport with `Options.NATSTransport` (v0.49.0): it is given the
gateway's natsapi transport and answers the one every upstream over NATS
calls through, which is where a host signs its requests for a service
that takes its own callers alone; the request's URL host is the service.
Over HTTPS nothing is wrapped. The upstream's
`timeout` is the transport's `Timeout`, the wait for each message: before
the first one it is the call's 504 `timeout`, and between two messages of
a stream a wait that runs out breaks the stream (`stream_broken`), so a
long first answer is not cut at natsapi's 30 s and a stalled one is not
held longer than the upstream allows. It is the way to a model on a host
the gateway cannot dial: an agent there serves the host's
OpenAI-compatible server as that natsapi service. `kind` must be
`openai_compatible`; `credential` may be empty, and then no
`Authorization` goes with the call; set `provider_policy` false, and no
`provider` or `usage` object is sent. Streaming answers pass through as
natsapi carries them, chunk by chunk: each message the service flushes
reaches the caller as it arrives, and usage is read from the final chunk
as for an HTTPS upstream.

With no NATS connection (none attached, or not connected), or no
instance answering (`natsapi.ErrNoService`), the call fails as an
unreachable upstream: 503 with kind `unreachable` (the kind the gateway
already uses for an upstream it cannot reach; over HTTPS that is a 502),
and the alias's fallback applies. Only `nats` is a new scheme: `base_url`
validation accepts it with a host that `natsapi.ValidService` accepts (so
no port) and the path `/api/v1` (a trailing slash is dropped), and still
refuses user info, a query or a fragment. The upstreams view and
`/v1/models` show it as any other upstream; its balance is unknown (the
view's `balance` is absent and nothing is asked of the service), so
`balance_api = "openrouter"` and `monthly_limit_usd` are refused on it.

### Bedrock and Vertex upstreams (v0.35.0)

Two more `kind`s for clouds whose model APIs are not OpenAI-shaped and
whose sign-in is not a static key: `bedrock` (Amazon Bedrock) and
`vertex` (Google Cloud Vertex AI). The gateway translates its own routes
(`/v1/embeddings`, `/v1/rerank`, `/v1/messages`, `/v1/chat/completions`)
to each cloud's API and back (`ai/gateway/cloud.go`); callers see no
difference. Both kinds serve all four alias types. Neither sends a
`provider` object: `provider_policy = true` is refused on them, and so are
an alias's `data_collection`, `zdr` and `providers`; the data policy is
the cloud account's own.

```toml
[gateway_server.upstreams.bedrock]
kind = "bedrock"
region = "us-east-1"
credential = "bedrock"                  # an ai_upstream credential, as for any upstream

[gateway_server.upstreams.vertex]
kind = "vertex"
project = "my-project"
location = "us-east5"
credential = "vertex"
credential_file = "/run/secrets/vertex.json"

[gateway_server.aliases."claude-opus-5-5"]
type = "messages"
upstream = "bedrock"
model = "anthropic.claude-opus-5-5-v1:0"
prices = { input = "5", output = "25", cache_read = "0.5" }

[gateway_server.aliases.rerank]
type = "rerank"
upstream = "bedrock"
model = "cohere.rerank-v3-5:0"
prices = { request = "0.002" }
```

`Upstream` keys:

| Key | Kinds | Meaning |
|-----|-------|---------|
| `region` | bedrock (required) | an AWS region, e.g. `us-east-1`; the hosts are `bedrock-runtime.{region}.amazonaws.com` and `bedrock-agent-runtime.{region}.amazonaws.com`, and the region is SigV4's and the rerank model ARN's |
| `project` | vertex (required) | the Google Cloud project id (a domain-scoped `example.com:project` too) |
| `location` | vertex (required) | e.g. `us-central1` or `global`; the host is `{location}-aiplatform.googleapis.com` (`aiplatform.googleapis.com` for `global`) |
| `base_url` | both (optional) | an http or https URL (never `nats://`) that replaces the derived hosts, the rerank host included: a test's fake server, or a private endpoint. Every call then goes to `{base_url}` plus the cloud's own path |
| `credential` | both (required) | the vault credential, below |

`region` on a vertex upstream, `project` or `location` on a bedrock one,
and any of the three on another kind are refused, as is `balance_api =
"openrouter"`; `monthly_limit_usd` works as for any upstream. Validation
names keys, never values.

The credential (`credential`, `credential_file`, as for any upstream: one
vault value) is, for `bedrock`, one of:

- a Bedrock API key (the bare value, `ABSK...`, long- or short-term): sent
  as `Authorization: Bearer`;
- JSON `{"api_key": "..."}`: the same;
- JSON `{"access_key_id": "...", "secret_access_key": "...",
  "session_token": "..."}` (`session_token` optional): every request is
  signed with SigV4 by `aws-sdk-go-v2`'s signer (service `bedrock`, the
  upstream's region, a SHA-256 of the body), after every other header is
  set. Model ids go into the path escaped as the AWS SDKs escape them
  (`anthropic.claude-...-v1%3A0`), and the signer escapes that once more,
  as AWS expects.

and for `vertex`, a Google credentials JSON as Google writes it:

- `"type": "service_account"` (a key file: `client_email` and a PEM
  `private_key` are checked before use);
- `"type": "authorized_user"` (what `gcloud auth application-default
  login` writes: `client_id`, `client_secret`, `refresh_token`).

Any other type (an external account above all, which names URLs or
commands to run) is refused. The token source is
`google.CredentialsFromJSONWithTypeAndParams` with that type and the scope
`https://www.googleapis.com/auth/cloud-platform`, built once per value
(keyed by its SHA-256, so a new value in the vault builds a new one) and
kept on the upstream: `oauth2` caches the access token and mints a new one
when it is within 10 s of expiry. The token exchange goes to the JSON's
`token_uri` (Google's endpoint when absent; tests point it at a fake)
through the upstream's HTTP client, bounded by its timeout. The token goes
as `Authorization: Bearer`; `X-Goog-User-Project` is the JSON's
`quota_project_id`, else the upstream's project for an authorized user,
else absent.

A value that does not parse fails the call with kind `credential` (502 at
the caller; the alias's fallback applies) and the upstreams view reports
`key_problem: "credential"`; no error, log line or record carries the
value or why it did not parse. A short-term Bedrock key that expired is an
upstream 401/403, and a token endpoint that refuses the grant (a revoked
refresh token, a deleted key: any 4xx) is too: kind `upstream_auth`, 502.
The token endpoint's answer is never read into an error.

What each alias type reaches (the alias's `model` is the cloud's model id):

| Type | bedrock | vertex |
|------|---------|--------|
| `embedding` | `POST /model/{model}/invoke`. Cohere Embed (`cohere.embed-*`, inference profiles such as `us.cohere.embed-v4:0` too): `{"texts", "input_type": "search_query"/"search_document" (document when the call names none), "embedding_types": ["float"], "output_dimension"?}`, at most 96 texts per request, `output_dimension` not sent to a `-v3` model; Titan (`amazon.titan-embed-text-*`): one request per text, `{"inputText", "dimensions"?, "normalize": true}` (v1 gets `inputText` alone). Requests of one call run 4 at a time (Titan 8). Tokens from `X-Amzn-Bedrock-Input-Token-Count`, summed, else Titan's `inputTextTokenCount`. Other models are refused by validation | `POST /v1/projects/{p}/locations/{l}/publishers/google/models/{model}:predict` with `{"instances": [{"content", "task_type": "RETRIEVAL_QUERY"/"RETRIEVAL_DOCUMENT"}], "parameters": {"outputDimensionality"}}` (`task_type` absent when the call names no input type, `parameters` without dimensions), 16 texts per request (one for `gemini-embedding-*`); tokens from `predictions[].embeddings.statistics.token_count` |
| `rerank` | `POST {agent runtime}/rerank`: `queries` one text query, `sources` inline text documents, `rerankingConfiguration` of type `BEDROCK_RERANKING_MODEL` with `modelArn` `arn:aws:bedrock:{region}::foundation-model/{model}` (a model that is already an ARN as it is) and `numberOfResults` = `top_n` or all; `results[].index`, `relevanceScore` | `POST https://discoveryengine.googleapis.com/v1/projects/{p}/locations/global/rankingConfigs/default_ranking_config:rank` with `{"model", "query", "records": [{"id": "{i}", "content"}], "topN"}`, at most 200 records per request (the scores are absolute, so runs merge); `records[].id`, `score` (absent is 0) |
| `messages` | `POST /model/{model}/invoke` with the Anthropic body less `model` and `stream`, plus `"anthropic_version": "bedrock-2023-05-31"`; streamed through `/model/{model}/invoke-with-response-stream` | `POST /v1/projects/{p}/locations/{l}/publishers/anthropic/models/{model}:rawPredict` (`:streamRawPredict` when streamed) with the body less `model`, plus `"anthropic_version": "vertex-2023-10-16"` |
| `chat` | `POST /openai/v1/chat/completions` on the runtime host (Bedrock's OpenAI-compatible endpoint), body as for any chat upstream without `provider` | `POST /v1/projects/{p}/locations/{l}/endpoints/openapi/chat/completions`, `model` as `google/{model}` unless it names a publisher |

The body edits keep every other value byte for byte (`cloudBody`), and a
caller's `anthropic_version` is replaced. No request header of the caller
goes to a cloud but the betas to Vertex (its `anthropic-beta` header holds
the body's final list): no `anthropic-version`, and no `?beta=true`. The values
of the `anthropic-beta` headers, split at commas and trimmed, with empty
values and repeats dropped, go into the body's `anthropic_beta` after the
values the body already carries. A body `anthropic_beta` that is not an
array of strings answers 400. A top-level `cache_control` is removed and
put on the last content block of the last message when that block has
none; a string content first becomes one text block.

Answers. An embedding is checked and fitted to the asked dimensions as on
any upstream; a rerank's indexes must be in range and seen once. A
messages or chat answer passes as the cloud gave it, metered as today.
Bedrock's stream (`application/vnd.amazon.eventstream`) is decoded frame
by frame with `aws-sdk-go-v2/aws/protocol/eventstream`, which checks both
CRCs of every frame; each `chunk` event's `bytes` (base64) is one Anthropic
event, written to the caller as `event: {type}` and `data: {event}` and
flushed. An `exception` or `error` frame ends the stream with an Anthropic
`error` event naming the exception's type (`throttlingException` is
`rate_limit_error`, `serviceUnavailableException` `overloaded_error`,
`validationException` `invalid_request_error`, others `api_error`), never
its message; it and a frame that fails its CRC are recorded as
`stream_broken`. Vertex's `streamRawPredict` is already server-sent events
and is relayed as any stream. A cloud's answer other than 200 on the
messages route reaches the caller with the cloud's status in Anthropic's
shape: an Anthropic error as it came, else the cloud's `message` (or
Google's `error.message`) under the type its status stands for. On chat it
passes as it came. A 401 or 403 stays a 502 `upstream_auth`.

`count_tokens` answers 400 `count_tokens is not offered by this upstream`
on a bedrock or vertex alias, and a cloud fallback is never tried for it.

Fallbacks apply on these kinds as on any other, and on every alias type:
embeddings and rerank now try the alias's fallback once too, on the same
failures as chat and messages (judged by the upstream's own status when it
answered one), before anything reached the caller.

Cost: no cloud reports one. A call is priced from the alias's `prices` and
its token counts, plus `prices.request`, US dollars per call, a new price
key that may be set alone (a rerank counts no tokens). `Rates.Cost` adds
it to every priced call of the alias. With no prices the call costs zero,
and the upstreams view lists the alias under `unpriced_aliases` (for every
upstream that reports no cost; see unpriced aliases above). Embeddings and
rerank on any upstream are now priced from the alias when the upstream
reports no `usage.cost`. The balance is never read from either cloud
(`balance` is absent unless `monthly_limit_usd` gives an estimate).

The upstreams view adds `region`, `project` and `location`, shows the
derived runtime host as `base_url`, and reports `key_problem:
"credential"` for a value that is there but does not parse. The console's
Gateway page shows that problem and the price per call.

Tests (`ai/gateway/cloud_test.go`): one fake server stands in for Bedrock,
Vertex, Discovery Engine and Google's token endpoint, built from each
API's documented request and response shapes (recorded in
`testdata/bedrock` and `testdata/vertex`; bodies are compared as JSON).
They cover every type on both kinds; both Bedrock sign-ins, the SigV4
`Authorization` checked by a hand-written implementation of AWS's
algorithm for a fixed clock (`Server.now`), which with the SDK's signer
reproduces a published SigV4 test answer; both Vertex credential types,
the service account's JWT checked against its key, the token cached while
valid and renewed after it expires, a refused refresh token; streaming of
messages (event-stream frames, an exception frame, a corrupt CRC, and
server-sent events); fallbacks across kinds on a bad credential, a 429 and
a 503; usage and cost; the upstreams view; validation; and that no answer,
log line or usage record carries a credential, a token or a text.

### Gateway keys

A gateway key is a long-lived, revocable bearer for one identity, so a
tool on a laptop (Claude Code, an OpenAI SDK) can call the gateway without
holding a platform JWT, which the platform cannot revoke. A key is
`bgw_` and the base64url (no padding) of 32 random bytes; `authenticate`
tells one from a JWT by the prefix (`IsGatewayKey`) and resolves it in
`keyCaller`. It goes in `Authorization: Bearer` or `x-api-key`, and needs
no `X-Blackbox-AccountID`: the key carries its account. A header naming
another account is a 401.

```
curl -X POST https://gateway.example.com:9930/api/v1/gateway/keys \
  -H "Authorization: Bearer $PLATFORM_TOKEN" -d '{"name":"laptop","expires_in_days":90}'
# {"id":"3f9c...","name":"laptop",...,"key":"bgw_..."}   the only time the secret is shown
ANTHROPIC_BASE_URL=https://gateway.example.com:9930 ANTHROPIC_API_KEY=bgw_... claude
```

The assistant of another deployment calls the gateway with such a key too
(`admin.AIRemoteGateway`, section 13, "Through the gateway of another
deployment"). To hold that deployment's own accounts and users, budgets
are set there (section 13, "Budgets"); this gateway's budget holds the
key's identity.

- **Storage.** Only the SHA-256 of the secret is stored:
  `gateway_key:{sha256 hex}` holds id (16 hex), name, identity, account,
  the creator's NATS public key, kind, `created_at`, `expires_at` and
  `last_used_at`; `gateway_key_id:{id}` maps the id to the hash, for
  revocation. `last_used_at` is written at most once a minute per key.
- **Who.** A key is made for the caller's own identity, which must be an
  administrator or hold a grant (else 403); an identity the identity store
  does not know cannot hold one. At most 20 keys per identity (409).
  `expires_in_days` 0 or absent is no expiry, at most 3650. Owners list and
  revoke their own keys; administrators of the gateway's account list and
  revoke every key. A request authenticated with a key gets 403 on all
  three key routes: a key never makes or revokes keys. That is a gateway
  key and a platform API key (`bbk_`) alike.
- **Viewers.** A viewer that holds a grant may make a gateway key. A model
  call is a POST that writes nothing of the account's, so the gateway's
  routes are mounted `BearerViewer` and the grant alone decides; the key
  calls the aliases of that grant and nothing else, and stops with it. To
  keep a viewer from the models, give it no grant.
- **An administrator's keys.** A gateway key carries its identity's
  administrator rights over the aliases (every alias, without a grant). A
  platform API key carries none: an administrator's calls the aliases of a
  grant written for that identity, and without one gets 403.
- **Every request** re-resolves the identity through
  `IdentityStore.GetUserByPublicKey(account, public_key)`, so the key has
  the grants and administrator rights its identity has now, and a deleted
  identity's keys stop working (401). The account must still be trusted.
  Without an identity store the stored record is used as is, never an
  administrator. Unknown, revoked and expired keys are 401. The caller's
  `KeyID` is set; usage records and log lines name the identity, as for
  its token.
- **Logs.** One line per create and per revoke: identity, key id and
  outcome (`created`, `limit`, `revoked`, `not_found`, `error`). Never the
  secret or its hash. A path segment that is not a key id is answered
  `deleted: false` and not logged by the gateway.

### A route of the host's (v0.67.0)

The process that hosts the gateway may serve a route of its own on the
gateway's port, for the callers the gateway knows: an exporter that has a
gateway key and nothing else, for one.

```go
gw.HandleCaller(http.MethodPost, "/export/v1/things", func(w http.ResponseWriter, r *http.Request, c gateway.Caller) { ... })
gw.Start()
```

The caller is one the gateway authenticates (a gateway key, an API key, a
platform token) that has a grant; without one it is 403, and a viewer (by
a gateway key of its own too) and a read-only API key are refused every
method that is no read. A caller whose key, account, identity or grant
could not be read is answered 503 with `Retry-After`, so that an exporter
sends its batch again; that takes a store that does not answer, and
nothing a caller sends brings it about. The handler gets the caller
(`Account`, `Identity`, `Kind`). Which aliases the grant names does not
matter. The handler bounds the body itself (`http.MaxBytesReader`): the
gateway does not. It charges nothing and records nothing for the call. A
path the gateway serves itself, one registered twice, one that is no route
and one registered after `Start` are a panic, never at a request. The
statuses of the gateway's own: 401 for a caller it does not know, 403 for
one without a grant or without the right to write, 503 for one it could
not judge, 405 for another method of the path. The gateway's
OpenAPI document does not hold the route: the host documents it. Over
NATS only paths under `/api/` are carried.

### Budgets

A budget caps what one identity may spend through the gateway per UTC day
and per UTC month, in US dollars as decimal strings (`ParseUSD`, at most
six decimals; empty or `"0"` is no limit).

```toml
[gateway_server.budget]          # the default of every identity whose grant sets none
daily_usd = "5"
monthly_usd = "50"
```

- **Effective budget.** The stored grant's `budget` when it has one
  (`PUT /api/v1/gateway/grants/{identity}` with `{aliases, budget:
  {daily_usd, monthly_usd}}`; a bad amount is a 400 naming
  `budget.daily_usd` or `budget.monthly_usd`; `{}` exempts the identity
  from the default), else `Config.Budget`, administrators included. The
  PUT replaces the grant, so a PUT without `budget` returns the identity
  to the default. A static grant's budget is `Options.GrantBudgets[identity]`
  (`budget_source` `static`). A stored grant's budget comes first, then the
  static one, then the default. A static budget replaces the default as a
  whole.
- **Overrides** (`overrides.go`). An administrator of the gateway's
  account sets a budget over the configured one from the console: the
  default's (`PUT`/`DELETE /api/v1/gateway/budgets/default`) or one
  identity's (`.../budgets/identities/{identity}`), body `{daily_usd,
  monthly_usd}`. Kept in the store under `gateway_budget_override:`,
  read into memory at start, applied to the next call; never written to
  the configuration, so a file or a resource a GitOps tool owns is left
  as it is. An identity's override wins over its stored grant (a managed
  agent's included: the reconcile rewriting the grant leaves the
  override), its static grant and the default; the default override
  replaces `Config.Budget`'s amounts (`max_in_flight` stays the
  configuration's). An override with no limit exempts. `GET
  /api/v1/gateway/budgets` lists them with who set each and when; the
  spend listing carries `budget_source: override`, the `override`, and
  `configured`/`configured_source`, what removing it returns to.
  `budget_overrides = false` makes the configuration the only source: the
  writes answer 409 and stored overrides are kept but not applied. One
  info line per write names the scope, identity, amounts and author.
- **Spend.** `budgetCharge` adds a call's cost in micros to
  `gateway_spend:{identity}:d:{YYYY-MM-DD}` and `...:m:{YYYY-MM}` under the server's lock in memory, reading from the store any counter it
  does not hold. It then hands their write to the usage recorder's writer
  (`usage.Recorder.Write`), which commits the newest values with the
  records it stores, so a call's end never waits on the store's commit.
  The spend reads, the budget check, the listing (which scans the counters
  outside the lock) and the balance estimate take a value not yet
  committed before the store's; one whose write failed stays in memory
  until the counter's next charge writes it. An identity's first charge of a
  day prunes its daily counters older than 40 days and monthly ones older
  than 13 months. A call made with a gateway key is charged to the
  key's identity. The same write adds the cost to
  `gateway_upstream_spend:{upstream}:m:{YYYY-MM}`, the counter of the
  upstream that served the call. It is written also for a caller without
  an identity, and pruned after 13 months. The balance estimate reads that
  counter. On the first start of v0.40.0 (no
  `gateway_upstream_spend_seeded` marker), one scan of the current month's
  usage records sets each upstream's counter, then the marker.
- **Check.** `budgetCheck` is over once the day's spend has reached the
  daily limit or the month's the monthly one; a spent month wins, and
  `retryAfter` is the time to the end of that UTC period. The model routes
  answer it with 429. The call that crosses a limit is not cut short, so a
  period can end above its limit by at most `max_in_flight` calls of one
  identity. A budget or spend that
  cannot be read lets the call through, with a log line.
- **`GET /api/v1/gateway/spend`.** Administrators of the gateway's account
  see every identity with spend this month or a budget on its stored or
  static grant;
  anyone else sees their own entry. Each entry: `{identity, day, month,
  daily_micros, monthly_micros, budget: {daily_usd, monthly_usd},
  budget_source}`, `budget_source` `grant`, `static`, `default` or empty
  for none.
  Paging as on the other list routes. A host reads the administrator's
  answer without a request through `gateway.Server.Spend(now)`
  (`[]SpendInfo` for the UTC day and month of `now`, sorted by identity);
  the route calls it.
- `gateway.db` is opened with `SyncWrites`: a commit returns once it is
  on disk.

## 19. Text from outside (textsafe)

`textsafe` (v0.67.0) makes text a program did not write itself safe to
place in markdown and short messages: values from other systems (a name,
a reason, a log line) and prose a model wrote after reading them.

| Function | For |
|---|---|
| `OneLine(s, limit)` | a title, a summary: one line |
| `Prose(s, limit)` | a paragraph or a list item: one line, no HTML, no link whose text hides its address, nothing that starts a block (a heading, a list, a rule, a fence, a link definition), no backtick left open |
| `Paragraphs(s, limit)` | prose of several paragraphs, each as `Prose` |
| `Cell(s, limit)` | a table cell, a space at each side: as `Prose`, with its pipes escaped |
| `Code(s, limit)` | inline code: one line, no backtick |
| `Block(s, limit)` | a fenced block: lines kept, no fence |
| `StripControl(s)` | control characters (C0 and C1, but tab, newline and carriage return), and what shows nothing itself (bidirectional marks, zero-width characters, variation selectors, tags), taken out |
| `Truncate(s, limit)` | at most `limit` characters, a cut marked `...`, never between a letter and its accent or in the middle of a flag |

All but the last two strip first. A limit counts characters before markup
is escaped. It escapes for the place in markdown the table names, not for
HTML attributes, a shell or a query, and what it answers is not for a plain
text message (`OneLine` is). Emphasis and inline code in prose stay markup,
and a bare address stays one, which some renderers link. No dependency; `ai/agentkit` ([AI.md](AI.md#22-one-bounded-run-for-a-program-aiagentkit))
is what usually needs it.
