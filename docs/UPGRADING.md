# Upgrading to platform v0.39.0

This guide is for a product built on platform v0.22.x, with
`github.com/bboxsys/store` v0.3.0 and `@bboxsys/ui` 0.22, that moves to
platform v0.39.0, store v0.5.0 and `@bboxsys/ui` 0.39.0.

Raise the store first, then the platform, then the kit. You can go from
v0.22.x to v0.39.0 in one step: the releases between them need not be
taken one at a time. v0.39.0 changes the most a caller can notice, so it
comes first below. The earlier releases follow, then the kit, then what
to look at when something breaks.

The reference for the current behaviour is [the developer
guide](DEVELOPER.md) and, for the kit, [its guide](../ui/docs/DEVELOPER.md).

Contents:

- [Before you start](#before-you-start)
- [v0.39.0](#v0390)
- [Earlier releases](#earlier-releases)
- [The kit](#the-kit)
- [If something breaks](#if-something-breaks)

## Before you start

1. Back up every data directory: the admin store above all, and your own
   stores. The first start of v0.39.0 changes stored identities and
   account JWTs, and an earlier version cannot run on what it leaves
   (see [The first start](#the-first-start)). A store open in a running
   process can be copied with `Store.Backup(w)` (store v0.5.0); otherwise stop
   the process and copy the directory.
2. Build with Go 1.26 (the platform's `go.mod` says `go 1.26.0`) and
   Node.js 22 for the kit.
3. Raise the modules:

   ```sh
   go get github.com/bboxsys/store@v0.5.0
   go get github.com/bboxsys/platform@v0.39.0
   go mod tidy
   go build ./... && go vet ./... && go test ./...
   ```

4. Raise the kit in each SPA, with the font it now imports:

   ```sh
   npm install @bboxsys/ui@0.39.0 @fontsource-variable/geist
   npm run build
   ```

5. Plan to upgrade every process that talks to another over NATS, and
   every agent, before v0.40.0. v0.39.0 still accepts what older peers
   send in three places (natsapi replies without a token, log and usage
   messages on the old subjects, an agent's renewal without a proof);
   v0.40.0 will not.

## v0.39.0

Most of what changed is behaviour, not Go API. Only one exported type
changed: `admin.SessionResponse.User` is now `*admin.UserView`. Nothing
exported was removed. The checklist below says what to change and how to
see that it works.

### The first start

The first start of an admin server at v0.39.0 does this once:

- It clears the JWT every stored user, service and agent record kept
  (`UserBase.Token`), and logs one line with the counts. From now on no
  record keeps a JWT; every one is minted, with an expiry, when it is
  needed.
- It revokes on NATS, in the account JWTs, every JWT handed out before
  it: users' and services' at once, agents' once their paired JWTs have
  renewed (24 hours and a minute later). A JWT minted after the start
  connects as usual.

What this means for you:

- Browser sessions from before the upgrade keep working over HTTPS until
  they expire (`token_valid_minutes`, 30 days by default): a sign-in token
  carries an expiry, its user is on record, and the first start sets no
  user's `tokens_valid_after`. To end them at once, revoke each user's
  sessions (`POST /api/v1/users/{userID}/revoke-sessions`), or have each
  user sign out everywhere. A token without an expiry answers 401.
- A credentials file, a stored token or a service JWT that a process got
  before the upgrade no longer connects. Get a new one after the start.
- It cannot be undone. An earlier version finds no stored JWT to hand out
  and the revocations stay in the account JWTs. To go back, restore the
  backup you took before the first start.
- In a process where the admin server starts before the controller it
  hosts, the first start logs `no system account connection; account
  claims push queued`, one warning per account. The account JWTs are
  queued, not lost: `AdminServer.StartCollectors` pushes them once its
  system-account connection is up, and a controller that starts after
  the admin server reads the account JWTs from the resolver anyway. The
  warning is harmless there.
- A process that does not run `StartCollectors` has nothing that pushes
  the queue. A later revocation on NATS (a deleted identity, a user's
  revoked sessions) is queued the same way, so it reaches a running
  controller only when the controller fetches the account again. Open a
  connection in the system account and call
  `adminServer.PushAccountClaims(nc)` once it is up, then again every
  minute or so: accounts whose push fails stay queued for the next call.

### Checklist

#### 1. Service credentials expire after 24 hours

`AdminServer.ServiceCredentials(accountName, serviceName)` now mints a
JWT that expires after `admin.ServiceJWTLifetime` (24 hours);
`user.Credentials.Expires` says when. Nothing stores it. A process that
keeps a NATS connection or a bearer open longer than that opens a
`ServiceSession`: it mints again at half the lifetime and moves every
attached client to the new JWT.

Before:

```go
sc, err := adminServer.ServiceCredentials("myaccount", "my_service")
if err != nil {
    return err
}
mc, err := messenger.NewClient(&messenger.ClientOptions{
    JWT:  sc.JWT,
    Seed: sc.Seed,
    // ...
})
```

After:

```go
session, err := adminServer.NewServiceSession("myaccount", "my_service")
if err != nil {
    return err
}
defer session.Close() // before adminServer.Close()
sc := session.Credentials()
mc, err := messenger.NewClient(&messenger.ClientOptions{
    JWT:  sc.JWT,
    Seed: sc.Seed,
    // ...
})
if err != nil {
    return err
}
session.Attach(mc) // SetJWT and Reconnect at each renewal

// For a bearer, ask for the current JWT on each use:
token, err := session.Token()
```

A server whose messenger connection `server.NewServer` opens from
`ServerOptions.MessengerJWT` and `MessengerSeed` (a queue server, a
service with `Messenger: true`) takes them from the session the same way
and attaches its client once it is connected:

```go
sc := session.Credentials()
opts.MessengerJWT, opts.MessengerSeed = sc.JWT, sc.Seed
srv, err := server.NewServer(opts)
// ...
session.Attach(srv.MessengerClient)
```

The same goes for every client you hand to `logger.NewNATSHook`,
`logger.AttachPublisher`, `storemetrics.NewPublisher` or the assistant:
each runs on a session's credentials. Close the sessions before the admin
server.

Also:

- `user.Service.Credentials()` carries no JWT, and `UserBase.Token` is
  empty on every record, a user `user.NewUser` just made included. Do not
  read either; ask `ServiceCredentials` or a `ServiceSession`, and in a
  test mint a token with `user.NewUserToken` or `UserBase.MintToken`.
- A process that gets its service credentials over HTTPS
  (`GET /api/v1/servicecredentials/{accountName}/{serviceName}`) gets a
  JWT with `expires` set and must fetch again before then.
- `user.UserBase.MintToken(kp, ttl)` mints a JWT with an expiry from a
  record's key, roles and permissions, if you mint your own.

Test: `admin.ServiceJWTLifetime` and `admin.HostJWTLifetime` are
constants and the renewal's timing is not exported, so a product cannot
run a renewal with a short lifetime in its own tests; the platform's
tests cover the renewal itself. Test what is yours: that every client is
attached to a session (`Attach`), that `Credentials().Expires` is set,
and that every session is closed before the admin server. In a running
process, look for the `service session renewal` line with
`outcome=renewed` (it names the account and the service) about 12 hours
after the start, at half the lifetime, and check that the connections
still work after the first day.

#### 2. The role wrappers let through users on record only

`RequireSuperAdmin`, `RequireRole` and `RequireAdmin` (package
`admin/client`) pass only a user on record: an identity of the request's
account, found by `GetUserByPublicKey`, with an e-mail address. The ADMIN
account's users pass all three; elsewhere `user.HasRole` decides, in the
user's own account.

- An agent or a service gets 403 from every wrapped route, whatever its
  account or roles.
- An `Auth` without a store answers 403 to every caller of a wrapped
  route. Before, `RequireSuperAdmin` let the ADMIN account through without
  one.

What to change:

- In the process that hosts the admin server, give every `Auth` the store:
  `AuthConfig{Store: adminServer.Store()}` or `auth.SetStore(adminServer.Store())`.
- In a process without the admin store, the wrappers cannot tell a user
  from a service. Use `Bearer` there and decide in the handler, or move
  the route to the process that hosts the admin server.
- A service or agent that called a wrapped admin route (a user list, an
  account write) must stop: give it what it needs another way, or let a
  user do it.

Test: call each wrapped route with a user's token (200), a service's (403)
and an agent's (403).

#### 3. The bearer check asks the identity store

With `AuthConfig.Identities` set (an `IdentityLookup`; a `Store` serves as
one, and `Store` or `SetStore` sets it), every bearer must also:

- carry an expiry;
- name an identity of the account on record;
- have been issued (`iat`) at or after that identity's
  `TokensValidAfter` (`tokens_valid_after`).

Otherwise it is 401. There is no cache: a deletion or a revoke acts on
the next request. `tokens_valid_after` is in seconds and a token issued
in the same second as the revoke passes, so a route can revoke and then
answer a fresh token. An `Auth` without `Identities` checks the signature, the
issuer, the lifetime and the trusted account, as before, with no call to
the admin server.

New routes end sessions:

- `POST /api/v1/users/me/revoke-sessions`: the caller's own.
- `POST /api/v1/users/{userID}/revoke-sessions`: an administrator, for a
  user of the account.
- A password change (`PUT /api/v1/users/me/password`) ends every session
  of the user, the one that made it included.

Deleting a user, an agent or a service revokes its key on NATS.

Code that checks a token itself with `user.ValidateUserToken`, outside
`Auth.Bearer`, gets none of these checks.
Put the request through `Auth.Bearer` instead, so a revoked session is
refused there too.

Every `Auth` of the process, not only the admin's. In the process that
hosts the admin server, each `Auth` your own services make with
`client.NewAuth` follows revocations only when it has the identity store:
`AuthConfig{Identities: adminServer.Store()}` (or `Store`), or
`auth.SetStore(adminServer.Store())`. Without it that service keeps
accepting a revoked token, or one whose identity was deleted, until the
token expires. The store belongs to that one `Auth`: an `Auth` made later
with `NewAuth` and put in its place (by your code or a package you call)
has none. Check each `Auth` your routes use once everything has started,
not only the one you configured.

**Minted tokens carry no `IssuerAccount`.** Before v0.39.0 a sign-in
token (`user.NewUserToken`) set the `IssuerAccount` claim to the account
that signed it. The tokens the admin server mints now (sign-in, service
credentials, `UserBase.MintToken`, `UserBase.IssueToken`) leave it empty.
Code that read the account from `claims.IssuerAccount` gets an empty
string. Take the account from the verified issuer (`claims.Issuer`: the
account's public key, which signed the token), or from the request's
context after `Auth.Bearer` (`client.AccountIDFromContext`). The roles
are in the token's tags (`claims.Tags`), as before, as of when it was
minted. The `User` and `Roles` fields of `user.UserClaims` are never
written into a token and are empty after `user.DecodeUserClaims`, in
v0.22 as now. Code that needs who the caller is or their current roles
reads the identity record (`GetUserByPublicKey(account, claims.Subject)`).

**A token in a query string.** A browser cannot set headers on a
WebSocket, so a client sends its token as a query parameter. That
request cannot simply go through `Auth.Bearer`: `Bearer` reads the
`Authorization` header, and the ID middleware takes the account from the
`X-Blackbox-AccountID` header, the path or `?accountID=`, never from the
token. Check such a token as the bearer check does, with the account
taken from the verified issuer:

```go
// queryToken checks ?token= the way Auth.Bearer checks a bearer.
// auth is the service's *client.Auth; ids its identity store.
func queryToken(r *http.Request, auth *client.Auth, ids client.IdentityLookup) (*user.UserClaims, error) {
    token := r.URL.Query().Get("token")
    claims, err := user.DecodeUserClaims(token) // verifies the signature
    if err != nil {
        return nil, err
    }
    account := claims.Issuer
    if !auth.IsPublicKeyTrusted(account) {
        return nil, errors.New("account not trusted")
    }
    if claims, err = user.ValidateUserToken(token, account); err != nil { // issuer and lifetime
        return nil, err
    }
    if claims.Expires == 0 {
        return nil, errors.New("token has no expiry")
    }
    id, err := ids.GetUserByPublicKey(account, claims.Subject)
    if err != nil || id == nil || id.PublicKey == "" || id.PublicKey != claims.Subject {
        return nil, errors.New("no identity on record")
    }
    if claims.IssuedAt < id.TokensValidAfter {
        return nil, errors.New("token issued before the identity's sessions were revoked")
    }
    return claims, nil
}
```

Answer every refusal with the same 401, and log neither the token nor
the query string. The check runs when the socket opens: a revoke does
not close a socket that is already open.

Test: sign in, call `POST /api/v1/users/me/revoke-sessions`, and see the
old token answer 401 while a new sign-in works.

#### 4. Identity answers carry no seed or token

Identity answers are views (`OperatorView`, `IdentityView`, `UserView`,
`ServiceView`, `AgentView`): no `seed` and no `token`. This covers the
user, service, agent and operator lists, the session answer and sign-in.
`admin.SessionResponse.User` is a `*admin.UserView`.

A client that took a seed or a JWT from such an answer uses one of the
two credentials routes instead. Each answers a NATS credentials file
(`text/plain`, `Content-Disposition: attachment; filename="{name}.creds"`)
with a JWT minted at the call:

| Route | Who |
|---|---|
| `POST /api/v1/users/me/credentials` | a user on record, for themself |
| `POST /api/v1/services/{id}/credentials` | an administrator of the service's account; a super administrator names another account with `?account_id=` |

The kit reads such a file with `requestText` and saves it with
`attachmentFilename` and `saveText`.

Sign-in through an identity provider no longer copies the provider's
`picture` into the user record. Show `profile_photo`, else the user's
initials; a record that already has a `picture` keeps it.

#### 5. Invitations: the token goes in the body

| Before | Now |
|---|---|
| `GET /api/v1/invitations/{token}` | `POST /api/v1/invitations/lookup` with `{"token"}` |
| `POST /api/v1/invitations/{token}/accept` | `POST /api/v1/invitations/redeem` with `{"token", "email", "password", "firstname", "lastname"}` |
| `DELETE /api/v1/invitations/{token}` | `DELETE /api/v1/invitations/{invitation}`, where `{invitation}` is the invitation's id |

The two old routes still answer, with `Deprecation: true`, and go in
v0.40.0. The lookup's answer holds no token. Change an invitation page to
read the token from its link and post it.

#### 6. Sign-in is limited and locks

- Password sign-in is limited per client address: 10 attempts, refilled
  at 10 a minute. Past it the answer is 429 with `Retry-After`.
- 5 failures within 15 minutes lock the user's password sign-in for 15
  minutes: 403 `{"error":"account locked"}` with `Retry-After`. The lock
  ends by itself, or an administrator ends it with
  `POST /api/v1/accounts/{accountID}/users/{userID}/unlock`.
- The current password of a password change counts toward the lock.
- CORS answers expose `Retry-After`, so a console on another origin can
  read it.

The client address is `clientip.FromRequest`'s. Behind a reverse proxy,
keep `X-Forwarded-For` trusted (`clientip.SetTrustForwardedFor`, true by
default), or every user shares the proxy's bucket.

The kit's `LoginCard` shows the wait. Elsewhere, read
`HttpError.retryAfter`.

#### 7. Moving a stored secret needs the secret

An API token update (`PUT /api/v1/apitokens/{name}`,
`PUT /api/v1/accounts/me/apitokens/{name}`) that changes where its secret
is sent must carry the secret again. The fields are `id`,
`metadata.resource_type`, `metadata.endpoint`,
`metadata.tags.ai_provider` and any `oidc_*` tag. Without the secret the
answer is 400 with `fields` naming them. An OIDC connection update
(`PUT /api/v1/oidc/connection`) that changes its issuer, client or
redirect needs the client secret again.

The kit's `secretDestinationChanges(stored, input)` names the fields, so
a form can ask for the secret before it sends.

#### 8. natsapi replies go only to the caller's inbox

- A service drops a request whose reply subject is not an inbox
  (`natsapi.ValidInbox`: `_INBOX.` and at least one more token) before
  the handler runs. Its request line has status 400 and `reason=reply`.
  An `X-Body-Stream` that is not an inbox is answered 400.
- The `Transport` draws a reply inbox, a body inbox and a token for each
  request (`natsapi.NewInbox`, `natsapi.NewToken`) and sends the token in
  `X-Reply-Token` (`natsapi.HeaderReplyToken`). The service sends it back
  on every reply and body pull; either side drops a message with another
  token.
- In v0.39.0 a message without a token is still taken, from a peer older
  than the token, until one with the token has arrived. v0.40.0 will
  require it: upgrade every caller and every service before then.
- A connection whose inbox prefix (`messenger.ClientOptions.InboxPrefix`)
  is not under `_INBOX` cannot call over natsapi.
- The discovery verbs (`$SRV.PING`, `$SRV.INFO`, `$SRV.STATS`) are
  answered by natsapi itself, and only to an inbox.

What to change: nothing, if every caller uses `natsapi.Transport` at
v0.39.0. A caller that sends requests with its own NATS code must use an
`_INBOX.` reply subject and should send a fresh `X-Reply-Token`.

Test: call a route over NATS through the `Transport`, and check the
service's request line has no `reason=reply`.

#### 9. Logs and AI usage go on per-key subjects

- A publisher with a key publishes logs on `sys.log.{service}.{publicKey}`
  (`logentry.NATSSubjectFor`) and usage on
  `sys.ai.usage.{instance}.{publicKey}` and
  `sys.ai.heartbeat.{instance}.{publicKey}` (`usage.UsageSubjectFor`,
  `usage.HeartbeatSubjectFor`). The key is the publisher's
  `PublicKey() string`; `*messenger.Client` has one
  (`messenger.Client.PublicKey`, the key of its seed). With
  `logger.AttachPublisher(mc, ...)` and a `*messenger.Client` there is
  nothing to change.
- A publisher of your own (a wrapper around the client) must have a
  `PublicKey() string` method, or it publishes on the old subjects.
- Every JWT with a publish allow list has its `sys.log.*` and `sys.ai.*`
  entries replaced by the identity's own subjects
  (`user.OwnPublishSubjects`). A user's JWT without an allow list is
  denied `sys.log.>` and `sys.ai.>`.
- The collectors still accept the old subjects (`sys.log.{service}`,
  `sys.ai.usage.{instance}`) in v0.39.0, from an identity allowed to
  publish there; a later release drops them.

The collectors now decide what is stored, not the publisher: the
arrival account and the subject's key become the entry's `account` and
`sender`; the hub's clock gives the id and the time; a message over
1 MiB is dropped; each sender may send 100 entries a second (a burst of
300) and each account 1,000; an entry over `logentry.MaxEntryBytes`
(16 KiB) is cut and marked `truncated`. Drops are counted in one
`collectors: dropped` warn line per account and kind each minute.

Code that subscribes to `logentry.NATSSubjectWildcard` (`sys.log.>`)
and stores what arrives with `LogStore().PutLogEntry` still receives both
subject forms, but stores what the publisher claims. Hand each message to
`LogStore().Collect(accountID, subject, data)` instead to get the checks
and stamps above, or use `AdminServer.StartCollectors`.

The log store is bounded in bytes as well as entries:
`InitLogStoreWithOptions(path, admin.LogStoreOptions{MaxEntries, MaxBytes})`;
zero means 100,000 entries and 256 MiB. `InitLogStore(path, maxEntries)`
still works, with the default bytes. `GET /api/v1/logs` answers at most
1,000 entries a page (`admin.MaxLogLimit`); a larger `limit` is 400.

Test: open the console's Logs page and filter by your service; each
entry shows its account and sender.

#### 10. The request log writes the path alone

`logger.LogRequest` writes the path, never the query, percent-encoded
and cut to 2,048 bytes (`logger.MaxLoggedPathBytes`). A route whose path
can hold a secret calls `logger.LogPath(r, template)`, and the line names
the template. `logger.OmitQuery` does nothing. An `X-Request-Id` is kept
only when it is 1 to 64 characters of `[A-Za-z0-9._-]`; otherwise a new
id replaces it. A server that writes a request line of its own beside
`LogRequest`'s wraps the request with `logger.TrackPath(r)`.

#### 11. Response headers

- Every server `server.NewServer` makes sets `MaxHeaderBytes`
  (`server.MaxHeaderBytes`, 64 KiB): a larger header block is answered
  431. A product's own `http.Server` should set the same. The 431 shows
  over HTTP/1.1; over HTTP/2 the client may see no status at all (the
  stream is reset, and curl prints `000`), so test it with HTTP/1.1
  (`curl --http1.1`).
- Every answer under `/api/`, `/v1/` and `/mcp` carries
  `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`
  (`server.APIHeaders`). A handler that sets its own `Cache-Control`
  replaces it.
- A console's document routes can be wrapped in
  `server.ConsoleHeaders(h, origins)`. On HTML answers it sets the
  `ConsolePolicy` Content-Security-Policy and `X-Frame-Options: DENY`; on
  every answer nosniff, `Referrer-Policy: no-referrer`, HSTS over TLS and
  `no-store` where the handler set no `Cache-Control`. The admin wraps its
  own console, `/serviceendpoints/` and `/branding/` with it, so a host
  that adds to the admin console's pages (a stylesheet, a font) must
  serve them from the console's own origin.

```go
origins := func() []string {
    return server.EndpointOrigins(endpointURLs()) // the https and wss origins your SPA calls
}
router.PathPrefix("/").Handler(server.ConsoleHeaders(spaHandler, origins))
```

`ConsolePolicy` allows the page's own origin for scripts, styles, fonts
and images, `data:` images, inline styles, and connections to its own
origin and the origins given. A SPA that loads anything from another
origin (a font host, a CDN, map tiles) breaks under it: ship those files
with the app (see [The kit](#the-kit)), or, for an app that must load
images from other origins, send a policy of its own built the same way
with those origins added to `img-src`, rather than `ConsoleHeaders`.

`ConsolePolicy` allows scripts from the page's own origin alone
(`script-src 'self'`), so it blocks inline scripts. A documentation site
built with the kit's Starlight helpers (`@bboxsys/ui/starlight`,
`docsSite`) has inline scripts in its pages: serve it outside
`ConsoleHeaders`, or with a policy of its own that allows them.

#### 12. The controller's monitoring listener binds 127.0.0.1

`controller.ControllerConfig.MonitorHost` is the address the NATS
monitoring listener binds; empty is `controller.DefaultMonitorHost`
(127.0.0.1). Its pages need no credential, so they are reached from the
machine or the pod alone. To serve them elsewhere, set `MonitorHost`
(config key `controller.monitoring_host`, `config.ControllerConfig.MonitoringHost`)
and give the admin the same host with `AdminServer.SetMonitoringHost`,
which its Services page dials. Otherwise read them through the admin's
proxy or a port forward.

#### 13. bm25 groups

`bm25.Record.Group` puts a record in a group, and
`bm25.SearchOptions.Groups` limits a search to some groups. A search then
counts its statistics (record count, lengths, document frequencies,
spelling variants) over the visible groups alone. `nil` sees every group;
an empty, non-nil list sees none. Code that sets neither is unchanged.
Put records whose readers must not learn about one another in separate
groups rather than relying on `Filter` alone, which runs after the
statistics are counted. `StatsOf` and `DocFreqIn` answer the statistics
of some groups; an index holds at most `bm25.MaxGroups` (65,535).

#### 14. Agents

- A host registered with `POST /api/v1/agents/configuration` now gets a
  JWT that expires after `admin.HostJWTLifetime` (24 hours), with
  `jwt_expires_at`; before, it got the stored JWT, which did not expire.
  The `agent` package's command renews it. A host that runs `host.Agent`
  from such a configuration on its own does not: renew with
  `POST /api/v1/agents/renew` before `jwt_expires_at`, or move it to the
  `agent` package (`agent.Execute`, `register` or `pair`). A host still on
  the stored JWT from before the upgrade is refused 24 hours and a minute
  after the first start; register it again.
- The `agent` package's command (`agent.NewCommand`, or `agent.Execute`)
  can replace a product's own register-and-run commands around
  `host.Agent` as they are. Its `register` takes the same flags
  (`--account-id`, `--admin-server-url`, `--token`) and posts to the same
  route; its `run` sets up `host.Agent` as such a loop did
  (`ApplyPfConfigs`, then `StartWith`) and renews the JWT. With
  `agent.Options.ConfigDir` unset, the configuration file is the
  platform's default path (the `config` package's `DefaultUserConfigDir`,
  or `DefaultServiceConfigDir` with `--as-service`, and
  `DefaultAgentConfigFilename`), so a product that overrides those
  package defaults keeps its file; with `ConfigDir` set it is
  `{ConfigDir}/{Name}.json`. `register` verifies the admin server's
  certificate against the system roots and `--ca-file`: a command that
  skipped verification before needs the certificate authority of an
  admin server on an internal PKI given with `--ca-file`.
- A renewal by bearer (`POST /api/v1/agents/renew`) carries a fresh proof
  of the agent's seed as its body, over HTTPS and NATS. The v0.39.0 admin
  ignores it; a later release requires it. Upgrade agents (the `agent`
  package) before the admin server goes past v0.39.0.
- An agent's session JWT may publish to the admin API only on the subjects
  of its own routes (`user.AgentSessionPublishSubjects`), and its logs on
  `sys.log.agent.{publicKey}`.
- Roles an agent carries open no wrapped admin route (item 2).

#### 15. The model gateway and the assistant's tools

- With `gateway.Options.IdentityStore` set, the gateway's bearer check
  asks it, as in item 3: no expiry, no identity on record, or an issue
  time before `tokens_valid_after` is 401.
- An `ai/apitool` path parameter must be one segment: a value with a
  slash, a backslash or a dot segment is refused before the call.

#### 16. Writing user records

Write a stored user with `Store.UpdateUser(accountID, userID, func(*user.User) error)`:
a read, a change and a write under one lock, `admin.ErrUserNotFound` for
a user with no record. `PutUser` is for creation. Neither lowers
`TokensValidAfter`. Do not read a user, change it and `PutUser` it back.

### Testing the upgrade

- Start once on a copy of your data. Find the line that reports the
  cleared tokens, then sign in again.
- Look for each `ServiceSession`'s `service session renewal` line with
  `outcome=renewed` about 12 hours after the start, and check the
  connections after a day.
- Call each of your own services with a revoked token: every `Auth` in
  the admin server's process answers 401.
- Check an oversized header with HTTP/1.1, which shows the 431.
- Call each role-wrapped route as a user, a service and an agent.
- Revoke your sessions and see the old token refused.
- Open the Logs page and find your services' entries, with sender.
- Call every natsapi service through the `Transport`, and look for
  `reason=reply` in the request lines.
- Load each SPA with the browser's console open: no blocked font, style or
  connection.

## Earlier releases

What changed between v0.22.x and v0.38.0 is mostly new packages and new
fields. These are the changes a caller notices.

### store v0.4.0 and v0.5.0

Both add and change nothing that exists. Platform v0.25.0 and later
require store v0.5.0.

- v0.4.0: transactions (`Store.Update`, `Store.View`, `Tx` with `Get`,
  `Put`, `Delete`, `Scan`), leased sequences (`Store.Sequence`, numbered
  from 1; `Close` releases them), and key escaping (`JoinKey`, `SplitKey`,
  `EscapeKeySegment`). Prefer `Tx` to raw `Store.DB` transactions.
- v0.5.0: online backup and restore (`Store.Backup(w)`, `Store.Load(r)`;
  `store.ErrInvalidBackup`, `store.ErrNotEmpty` for a store that holds
  any key).

### JetStream, work queues and search (v0.23.0, v0.24.0)

New packages: `search/bm25`, `workqueue`, `ai/vector`, `ai/rank`, and the
markdown chunker and embedding client in `ai/rag`. The controller runs
JetStream when `ControllerConfig.JetStream` is set, with `StoreDir`,
`JetStreamMaxMemory`, `JetStreamMaxStore` and `JetStreamDomain`.

Every account the admin issues carries JetStream limits
(`user.JetStreamLimits`), except SYS. Each start signs again any stored
account JWT without them and pushes it to a running controller
(`Store.EnableAccountsJetStream`, `AdminServer.PushAccountClaims`).

### Certificates from files (v0.25.0, v0.25.1)

- `server.ServerOptions.CertificateFile` and `PrivateKeyFile` serve TLS
  from files and follow their changes (`pki.FilePair`). Set both or
  neither.
- `ControllerConfig.NoClientCertificates`
  (`controller.no_client_certificates`) stops the controller asking NATS
  clients for a certificate; the JWT still authenticates them.

### The model gateway (v0.26.0 to v0.31.0, v0.34.0, v0.35.0)

`ai/gateway` serves embeddings, rerank, chat completions and Anthropic
messages through aliases, over HTTPS and NATS, with grants, keys, budgets
and usage records. It is new; nothing that existed changed for it. The
assistant may call its model through the gateway
(`AIOptions.ModelGateway`). Upstream keys are `ai_upstream` credentials.
v0.35.0 adds Bedrock and Vertex upstreams.

### Agents and products (v0.32.0 to v0.34.1)

- The `agent` package pairs or signs in, renews its JWT, keeps its
  granted secrets on disk (`agent/secrets`) and runs a product's hook on
  each connection (`agent.Options.Run`). A product's directory holds
  `{name}.json`.
- `host.AgentConfig` and `user.AgentConfiguration` gain `Name`, `Kind`,
  `AdminURL`, `Transports`, `JWTExpiresAt` and `Secrets`;
  `host.Agent.StartWith` starts on a connection its caller opened.
- An agent whose JWT restricts subscribing may subscribe to its own inbox
  alone (`user.AgentInboxPrefix`); its clients set
  `messenger.ClientOptions.InboxPrefix`, and natsapi follows the
  connection's prefix.
- `messenger.ClientOptions` gains `HandshakeFirst`, `ServerName`,
  `SystemRoots`, `PingInterval`, `MaxPingsOut`, `MaxReconnects`,
  `ReconnectWait` and `InboxPrefix`; `messenger.Dial` connects once.
  `SetJWT`, `JWT` and `Reconnect` serve renewals. A reconnect now waits a
  second between tries.

### Nodes (v0.35.0, v0.35.1)

The controller gains leaf links (`LeafPort`, `LeafRemotes`,
`controller.ValidateLeafRemotes`) and the `node` package pairs a node
with a hub. Account answers of the admin API no longer carry the
account's seed: a client that read one there must stop. See
[NODES.md](NODES.md).

### Telegram (v0.36.0)

`notify/telegram` is a Bot API client, and the admin gains Telegram
links, TOTP enrolment (`/api/v1/users/me/totp`) and
`AdminServer.UserToken` for a host that acts as a user it authenticated
another way. Nothing existing changed. See [TELEGRAM.md](TELEGRAM.md).

### Sealed values and accounts (v0.37.0)

`admin.VerifySealed` and `admin.ReadSecretsKey` check sealed values
against the key. The accounts the platform depends on (the admin account,
the system account and a hub's nodes account) cannot be deleted: the
delete answers 409.

### The admin's documents and apicontract (v0.38.0)

- `apicontract.Operation` gains `Tags` and `RequestSchema`
  (`RequestBody` is written from it), and `apicontract.NewWithInfo` takes
  a title and description. `New` adds a required string path parameter
  for every `{name}` of a path that declares none, and an object schema
  leaves out an empty `required`. A golden copy of a generated document
  changes: generate it again.
- `admin.OpenAPI()` and `gateway.OpenAPI()` return the two documents.
- These admin routes are gone (each answered 404 before): `PUT` and
  `DELETE /api/v1/admin`; `PUT` and `DELETE /api/v1/accounts`; `GET` and
  `PUT /api/v1/accounts/{accountID}`; `PUT /api/v1/users`;
  `PUT /api/v1/users/{userID}`; `GET`, `PUT` and
  `DELETE /api/v1/users/{userID}/token`; `GET /api/v1/register`;
  `PUT /api/v1/serviceendpoints/{endpointURL}`.
- The OIDC routes are never the assistant's tools.

## The kit

`@bboxsys/ui` 0.39.0 needs `@fontsource-variable/geist` as a peer
dependency. Everything below applies from 0.39.0 unless it says otherwise.

### Rendered text: one sanitizer

`sanitizeHTML(purify, html)` and `SANITIZE_CONFIG` are the one sanitizer
for text shown as HTML; `AssistantMarkdown` uses it. Pass the app's
DOMPurify instance. It removes:

- `style`, `form`, `input`, `button`, `select`, `textarea`, `option` and
  `dialog` elements, and the `open` and `popover` attributes;
- `style`, `id`, `srcset` and `background` attributes;
- every class but those a renderer adds (`language-*`, `hljs`, `hljs-*`,
  `cm-lp-*`).

An `img` whose source is neither `data:image/` nor the page's origin
becomes a link to that address. An `href` outside `http:`, `https:`,
`mailto:`, a same-origin path or a fragment is removed, and every link
opens in a new tab with `rel="noopener noreferrer"`.

What to change: send every `v-html` of your own through `sanitizeHTML`.
Text that relied on your classes, inline styles, forms or remote images
renders plain; style it from the parent element instead
(`.prose :where(table)`), and serve images from your own origin.

### Charts only in assistant replies

`AssistantMarkdown` draws a fenced `echarts` block as a chart only with
its `charts` prop set; without it the block is shown as code.
`AssistantChat` sets it. A view of your own that drew charts from text it
renders opts in:

```vue
<AssistantMarkdown :text="report" :charts="true" />
```

Do this only for text your app or the assistant wrote, never for text a
user can write. `safeChartOption(raw)`, which `AssistantChart` draws
through, keeps a fixed set of top-level keys (`title`, `legend`, `grid`,
`tooltip`, axes, `dataset`, `series`, `visualMap`, `color`), drops string
formatters, links, images and `url()` strings, and draws tooltips as rich
text, never HTML.

### The session store keeps no seed or token

- The stored `user` holds no identity seed and no stored token. `adopt`
  drops both from any answer, and a session saved by an older kit is
  cleaned when it loads. The session's own bearer is
  `StoredSession.token`, as before.
- The types follow the admin: `UserBase` (users, services, agents) has no
  `seed` or `token`, `Account` no `seed`, and `PublicInvitation` no
  `token`. A TypeScript error there is a read to remove; for a credentials
  file use the routes in [item 4](#4-identity-answers-carry-no-seed-or-token).
- New actions: `signOutEverywhere()` (posts `users/me/revoke-sessions`,
  then signs out) and `changePassword(current, next)` (signs out after a
  change, since the admin ends every session of the user). A page that
  changed a password with its own request must now expect the next call
  to answer 401, or use `changePassword`.
- `HttpError` carries the answer's `headers` and `retryAfter`;
  `requestText` returns a text answer with its headers.

### Geist is shipped

`theme.css` and `starlight.css` import `@fontsource-variable/geist`, so
the font comes with the app and no font host is asked at run time.

- Install the peer: `npm install @fontsource-variable/geist`.
- If your app loaded Geist itself, remove that: a Google Fonts `<link>`
  in `index.html`, an `@import url(...)` in your stylesheet, or your own
  `@fontsource` import, and any `--font-sans` override that named
  `'Geist'`. The token is `'Geist Variable'`.
- If your app uses another face, keep its `@theme inline` override of
  `--font-sans` and `--font-heading`, and load the face from the app's
  own origin (an `@fontsource` package or `@font-face` over files you
  serve) rather than from a font host.
- An app that does not import `theme.css` gets no font from the kit:
  import `@fontsource-variable/geist` in its own stylesheet.
- A stylesheet a host has the admin console inject (`HostBranding.CSS`,
  the `branding_css` metadata) should be the brand's token block alone.
  One that imports the kit's `theme.css` now also names the Geist font
  files, by relative URL, which resolve against the console's origin:
  serve those files from the console's origin too, or they fail to load.

### Fonts and a Content-Security-Policy

With the font in the bundle, `font-src 'self'` is enough; drop font hosts
from your policy. `server.ConsolePolicy` allows `font-src 'self'`,
`style-src 'self' 'unsafe-inline'` and `img-src 'self' data:`, so a SPA
served under `ConsoleHeaders` that still loads a font or a stylesheet from
another origin shows it blocked in the browser's console.

### Other kit changes since 0.22

- `ApiExplorer` calls an operation's own server, taken from the
  document's `servers` (an operation's, a path's, then the document's; a
  relative URL resolved against where the document was loaded from), and
  from `baseUrl` only when the document names none: a document whose
  `servers` names another origin sends its calls there. It also takes `readOnly` (`GET` and `HEAD`
  only), and clears its last answer when another operation is selected
  (0.38.0, 0.39.0).
- The Gateway and Usage pages name identities through
  `GET /api/v1/identity-names` (`IdentityName`, 0.31.0).
- Types for agents, pairing tokens, secrets and their access records (0.32.0 on).

## If something breaks

| What you see | What it means | What to do |
|---|---|---|
| Old browser sessions still work after the upgrade | The first start ends no sign-in token over HTTPS; those carry an expiry | Revoke each user's sessions, or wait for their expiry |
| A process's old credentials no longer connect to NATS | The first start revoked on NATS every JWT handed out before it | Get new credentials after the start (a `ServiceSession` for a service) |
| A service's NATS connection or bearer fails about a day after start | Its JWT expired: service JWTs last 24 hours | Open a `ServiceSession` and `Attach` the client; use `session.Token()` for a bearer ([item 1](#1-service-credentials-expire-after-24-hours)) |
| A credentials file or stored token from before the upgrade no longer connects | It was revoked at the first start | Get a new file from `POST /api/v1/users/me/credentials` or `POST /api/v1/services/{id}/credentials` |
| A registered host agent stops connecting a day after it starts, or a day after the upgrade | Its JWT expired, or its stored JWT from before the upgrade was revoked | Renew before `jwt_expires_at`, or run it with the `agent` package ([item 14](#14-agents)) |
| 401 for a token that verifies, in a process with the admin store | The token has no expiry, its identity is gone, or it was issued before the identity's sessions were revoked | Mint a new token; see [item 3](#3-the-bearer-check-asks-the-identity-store) |
| 403 for an agent or a service on an admin route | The role wrappers let through users on record only | Let a user do it, or give the agent what it needs another way ([item 2](#2-the-role-wrappers-let-through-users-on-record-only)) |
| 403 for every caller of a `RequireAdmin` route in your own service | That `Auth` has no store | Pass the admin store, or use `Bearer` and decide in the handler |
| 429 or 403 `account locked` at sign-in | The per-address limit or the user's lock | Wait for `Retry-After`, or unlock the user. Behind a proxy, check that `X-Forwarded-For` is trusted |
| 400 with `fields` when saving a credential | The edit moves where the secret is sent | Send the secret with the edit ([item 7](#7-moving-a-stored-secret-needs-the-secret)) |
| natsapi calls time out; the service logs `reason=reply` | The reply subject is not an `_INBOX.` inbox | Call through `natsapi.Transport`, or reply to an inbox; keep `InboxPrefix` under `_INBOX` |
| The Logs page is empty for a service, or usage is missing | Its publisher has no key and its JWT allows only per-key subjects, or a user's JWT is publishing | Publish through a `*messenger.Client`, or give your publisher `PublicKey() string` ([item 9](#9-logs-and-ai-usage-go-on-per-key-subjects)) |
| Log entries are cut and marked `truncated`, or a `collectors: dropped` line | An entry over 16 KiB, or a sender over its rate | Log less per entry or less often |
| `GET /api/v1/logs` answers 400 | `limit` is over 1,000 | Page with `limit` at most 1,000 |
| 431 Request Header Fields Too Large | The header block is over 64 KiB | Send smaller headers (cookies, long tokens) |
| No status at all (curl `000`) for a request with very large headers | Over HTTP/2 the oversized header block resets the stream | Test with HTTP/1.1, which answers 431 |
| An empty account read from a token | Minted tokens carry no `IssuerAccount` | Take the account from the verified issuer ([item 3](#3-the-bearer-check-asks-the-identity-store)) |
| A revoked token still works on one of your own services | That service's `Auth` has no identity store | Give it the admin store ([item 3](#3-the-bearer-check-asks-the-identity-store)) |
| `no system account connection; account claims push queued` at the first start | The admin server started before the controller | Nothing, with the collectors running; otherwise push the claims yourself ([The first start](#the-first-start)) |
| A documentation site's scripts are blocked by the Content-Security-Policy | `ConsolePolicy` refuses inline scripts | Serve the site outside `ConsoleHeaders`, or with a policy of its own ([item 11](#11-response-headers)) |
| The NATS monitoring pages do not answer from another machine | The listener binds 127.0.0.1 | Set `MonitorHost` and `SetMonitoringHost`, or use the admin's proxy |
| A chart in rendered text shows as an `echarts` code block | Charts are drawn only where `charts` is set | Set `:charts="true"` where the text is your app's own ([Charts](#charts-only-in-assistant-replies)) |
| Rendered text lost its layout, colours or images | The sanitizer removed classes, styles or remote images | Style from the parent; serve images from your origin |
| The browser's console shows a font blocked by the Content-Security-Policy, or text falls back to a system font | A font is still loaded from a font host | Install `@fontsource-variable/geist` and remove your own font import ([Geist](#geist-is-shipped)) |
| A build fails: `@fontsource-variable/geist` not found | The kit's new peer is not installed | `npm install @fontsource-variable/geist` |
| A TypeScript error on `user.seed`, `user.token` or `account.seed` | The kit's types no longer have them | Remove the read; use a credentials route |
| A new federated user has no avatar | The provider's picture is no longer copied | Show `profile_photo`, else initials |
| A page that changed a password gets 401 on its next call | A password change ends every session | Use `changePassword` from the session store, then sign in |
