# Upgrading the platform

This guide is for a product built on platform v0.22.x or later that moves
to a newer release, up to v0.73.0. Read the section of every release after
the one the product is built on, the oldest first. One built on v0.22.x,
with store v0.3.0 and `@bboxsys/ui` 0.22, reads
[Before you start](#before-you-start) and [v0.39.0](#v0390) first, then
v0.40.0, v0.41.0 and the later ones. The releases from v0.42.0 to v0.50.0
have no section.

Raise the store first, then the platform, then the kit. You can go from
v0.22.x to v0.41.0 in one step: the releases between them need not be
taken one at a time. The newest release comes first below. The earlier
releases follow, then the kit, then what to look at when something
breaks.

The reference for the current behaviour is [the developer
guide](DEVELOPER.md) and, for the kit, [its guide](../ui/docs/DEVELOPER.md).

Contents:

- [v0.73.0](#v0730)
- [v0.72.0](#v0720)
- [v0.71.0](#v0710)
- [v0.70.0](#v0700)
- [v0.69.0](#v0690)
- [v0.68.1](#v0681)
- [v0.68.0](#v0680)
- [v0.67.0](#v0670)
- [v0.66.0](#v0660)
- [v0.65.0](#v0650)
- [v0.64.0](#v0640)
- [v0.63.0](#v0630)
- [v0.62.0](#v0620)
- [v0.61.0](#v0610)
- [v0.60.0](#v0600)
- [v0.59.0](#v0590)
- [v0.58.0](#v0580)
- [v0.57.0](#v0570)
- [v0.56.0](#v0560)
- [v0.55.1](#v0551)
- [v0.55.0](#v0550)
- [v0.54.1](#v0541)
- [v0.54.0](#v0540)
- [v0.53.0](#v0530)
- [v0.52.0](#v0520)
- [v0.51.0](#v0510)
- [v0.41.0](#v0410)
- [v0.40.0](#v0400)
- [Before you start](#before-you-start)
- [v0.39.0](#v0390)
- [Earlier releases](#earlier-releases)
- [The kit](#the-kit)
- [If something breaks](#if-something-breaks)

## v0.73.0

### A deleted account's conversations and jobs go with it

`DELETE /api/v1/accounts/{accountID}` left what the assistant kept of the
account in `ai/ai.db` and `ai/index`, and its jobs in `queue.db`. Now:

- **The admin's own assistant.** The account's runs are cancelled, and its
  users' conversations, notes and remembered facts and the account's documents
  are deleted before the account's record is. A run that does not end within 20
  seconds, or a store that fails, answers 500 and leaves the account on record:
  delete it again. Nothing is asked of a host.
- **An assistant a service hosts itself** (`instance.New`) is the host's to
  clear, or its conversations stay:

  ```go
  adminServer.OnAccountDeleted(func(id string) {
      go func() {
          ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
          defer cancel()
          if err := inst.RemoveAccount(ctx, id); err != nil { /* log it */ }
      }()
  })
  ```

  A service in another process does it on `tenant.notify.deleted`.
- **A queue server in the admin's process**: give `qs.AccountDeleted` to
  `OnAccountDeleted` in place of `qs.Auth().RemoveTrustedAccount`, which it
  calls too.

The usage records stay until their retention ends: they hold counts and ids,
and no text. What accounts deleted before this release left is not removed.

## v0.72.0

### Several sign-ins in one browser

A kit release; the server is as in v0.71.0. A console can let its user be signed
in to more than one account and change between them. Nothing changes without the
option:

```ts
export const useSessionStore = createSessionStore({ storageKey: 'myapp.session', several: true })
```

```vue
<SignInMenuItems :session="session" @add="addAccount" @signed-out="router.push('/login')" />
```

inside the account menu, in place of its "Sign out". `addAccount` shows the
login card while a session is in use, so a guard that sends a signed-in user
away from it must let that through, and the page is loaded anew after the
sign-in. What a console keeps in the browser for one user (`signInOf(session)`
names one) and deletes when another signs in now belongs to everyone in
`otherSignIns` too. See [the kit's guide](../ui/docs/DEVELOPER.md#session-store).

## v0.71.0

### A page offers its reload when a service moved to another address

Raise the kit and add one line to the console's shell, beside its
`AppNoticeBand`:

```vue
<MovedServiceNotice :session="session" />
```

It shows a notice with a Reload button once the endpoint map names a service at
an origin that the map of the page load did not, which the page's
Content-Security-Policy refuses. A shell that does not call
`session.bootstrapEndpoints()` when it is mounted does so from now on: the first
map read is the one the later ones are held against. `LoginCard` shows the
notice by itself, and the admin console has it. Without the line the console
works as before.

### Senders of usage records in the usage summary

There is nothing to do for this. An agent or a service that reports its usage
over NATS under its own key has an eighth of the usage index for its
combinations in the summary, and another for those of its run counts, as before,
while the index is at most five eighths full. Above that each is half of what is
left below seven eighths of the index. So with more than two such senders whose
records carry very many different values, or a few beside many other records,
their new combinations count as `(other)` sooner than before, and the
combinations of all of them leave an eighth of the index to the installation's
own records and those of its gateway that name nobody. While a run is counted
so, a run count with a filter reads the records, as before.

A combination of the summary is one of an hour, so many agents in steady use
meet this too: with 18 agents that each use four models in every hour of 88
days, 9 % of their runs count as `(other)`, the latest ones, where v0.70.0
counted none so. With 10 such agents, or 50 of one model each, none do. A
gateway's calls are not concerned.

The run counts also keep the minutes in which records expire. Those are in the
index's size and in no share, as before, so they can still take of that eighth.

The totals are as before, and what is stored already keeps its values: an index
that is more than seven eighths full at the upgrade takes no new combination of
a sender until enough of its hours have expired, which is after the retention at
the latest. The stored form is the same, so an earlier version opens it.

### The lines of refused requests are bounded

There is nothing to call. The first hundred refused requests a minute of one
client address are logged as before, word for word: `http request` and the line
that says why. Those after them are at debug, and once a minute a warning says
how many there were: `refused requests counted, not written one by one`, with
`clientIP`, `status` and `count`, one line for each address and status. A
request is refused when it is answered 4xx, or 503 because its caller could not
be told. An answer that is no refusal has its line as before, and so has a
request over NATS and the check of a password.

- A program that counts `http request` lines with a 401 or another 4xx adds the
  `count` of the new line. At debug every line is there.
- Where clients come through a proxy, name it (`clientip.SetTrustedProxies`):
  otherwise all of them have one address, and one bound.
- A product that logs why it refuses a request starts the line with
  `Logger.RefusedE(r)` in place of `InfoE()`, and it is bounded too. A
  `SignInVerifier` or a `ServiceSignInVerifier` that writes a line of its own
  starts it with `Logger.RefusedLevelE(ctx, level)`: it is asked for whoever
  sends a sign-in.

The access line of `POST /api/v1/identities/resolve` is at debug when it is
answered without an error: `identities resolved` counts the questions of each
caller once a minute, as before.

### The work queue sets no limit of deliveries at the server

A product raises the version and changes nothing. `workqueue` made its
durable consumers with a `MaxDeliver` of `MaxDeliveries` plus one. They have
none now: an item still fails after `MaxDeliveries` attempts, which the
consumer counts, and one whose failure could not be reported, because the
process stopped just then, comes back until it is. `Consume` takes over a
durable as it is, with its messages and their counts, and lifts its limit.
Package `jobs` runs on it and does the same.

- `OnFailed` could always run more than once for an item. It can now do so
  more often, with a `Failure.Attempt` past `MaxDeliveries` + 1.
- An `OnFailed` that takes longer than `AckWait` runs once: the message
  stays in progress meanwhile, as it does for a handler.
- Raise every process that consumes under one durable name: each sets the
  limit as its own release does, and the last to start decides.
- A message an earlier release had already spent every delivery of, and
  asked for more work after, is not delivered again. It stays in the stream,
  as it did.
- On the way back an earlier release sets its limit again. A message that
  has had more deliveries than it allows by then is not reported.

### What an agent gives to other programs is good at one service

A product whose services run in the process of the admin server raises the
version and changes nothing: `run --bearer-file FILE` and `api` do what they
did. The rest is for one that calls `SetTokenAudiences`
([INSTALLATION.md](INSTALLATION.md), section 15).

- **`agent api --service NAME` asks for a token.** It sends the service one
  made for it and not the agent's own. Set `agent.Options.Audiences`, from
  the names your services have on NATS to the ones they have in tokens. A
  service that is not in it is asked for by its name on NATS, and where the
  admin server makes no token of that name nothing is sent. Give a service
  that takes no such token, the queue relay for one, an empty name.
- **`run --bearer-file NAME=FILE`** is new: a file with a token for one
  service, for a program that reads it at each request. Move such programs
  to it, one file for each service they call, and drop the plain `FILE`,
  whose JWT is good everywhere. The agent has to be of this version: an
  earlier one takes `NAME=FILE` for a path.
- **`mcp --url URL --audience NAME`** is new: an MCP server on standard input
  and output that acts as the agent. Use it for an MCP client that would
  otherwise be given the agent's JWT.
- A restricted agent asks over NATS only with `agent.ServiceTokenSubject` in
  its publish list. Give it to every agent once tokens for one service are
  on; without it `api` sends the agent's own, and the bearer files are asked
  for over HTTPS.

An admin server of v0.69.0 or v0.70.0 makes these tokens too.

### Log lines over NATS are signed by their sender

A `*messenger.Client` signs what it publishes under `sys.log.`, as it does
usage since v0.70.0, and the admin's log collector drops a line that is signed
by another key than the one that ends its subject, with the reason `sender`.
There is nothing to call.

- Services and agents of an earlier version are collected as before: a line
  without a signature is taken until the identity has signed one to the running
  admin server. They can be raised in any order, and an earlier admin server
  takes a signed line as any other.
- Once an identity has signed, its lines without a signature are dropped. So the
  lines of a service or an agent put back to an earlier version are collected
  again after the admin server's next start, and two processes that share one
  identity are raised together. `collectors: dropped` names the key meanwhile.
- A publisher of your own that has the seed sends
  `messenger.SenderMsg(seed, subject, data)` with `PublishMsg`.
- A signature costs a logger about 0.12 ms of processor time a line, and its
  check as much in the admin server: at the full rate of an account, 1,000
  lines a second, a quarter of a core of a 2.3 GHz Xeon D in all.

Nothing is stored differently.

### A host can ask every agent to sign its usage

Nothing changes until the host asks. As before, an agent that has not signed a
usage message over NATS to the running admin server is counted without a
signature, so that one on a release before v0.70.0 need not be raised with it.
`AIUsageStore.RequireAgentSignatures(true)`, after `InitAIUsageStore` and
before the collectors start, asks every agent for one: a record or heartbeat
under an agent's key without that agent's signature is dropped with the reason
`sender`, the first one too.

1. See which agents do not sign yet. `AIUsageStore.UnsignedAgents()` lists
   those whose messages have come without a signature since the admin server
   started. Such an agent is one line of the log at its first message, `ai
   usage: an agent reports without a signature`, and `unsigned` is true on its
   instances in `GET /api/v1/ai/usage/instances` and on AI > Usage. An agent
   that reports sends a heartbeat every minute; one that has been away since the
   start is not listed, so look for agents among the senders of the offline
   instances too.
2. Raise them to v0.70.0 or later. Each leaves the list with its first signed
   message.
3. Turn it on. An agent that is missed keeps running and is not counted: the
   list, the log line (`counted` false) and `collectors: dropped` name it.

An agent that sends its usage over HTTPS, or whose calls the gateway records,
needs nothing. Nothing is stored, so going back needs nothing either.

## v0.70.0

### The kit reads the endpoint map again

Raise the kit; there is nothing to call. A page that stays open reads
`/serviceendpoints/` again when it comes back into view and every five
minutes, and `authFor` and `authForURL` wait for that read. So a page loaded
with this kit takes up a service that became a process apart without being
loaded again. One loaded with an earlier kit does not: it is loaded again, as
before. So is a page whose service moved to another origin, which its
Content-Security-Policy does not name.

A test that counts the requests of a page, or that lets more than five
minutes pass on a fake clock, sees the reads of the map.

A product that runs its services in the process of the admin server raises
the version and changes nothing. The rest of this section is for one with
service processes that sends tokens good at one service
([INSTALLATION.md](INSTALLATION.md), section 15).

A product raises the version and changes nothing: no key names a service, no
agent is told an audience, and every route answers as it did. `GET
/api/v1/apikeys/services` is new. A table of the admin's routes in a product
needs a line for it.

Both parts below are for a product that wants a bearer to be good at one
service alone ([INSTALLATION.md](INSTALLATION.md), section 15).

### An agent's tokens for one service

`agent.Env.ClientFor(service, httpsBase, audience)` is `Env.Client` for a
service that is a process apart: the agent exchanges its JWT for a token that
is good there alone, and the service is sent nothing else. `Env.Client` sends
the JWT as before. To use it:

1. The host's section says the audience of each such service beside its
   address (`ServiceEndpoint.Audience`). An agent of an earlier release reads
   past it and goes on with its JWT, which every service takes; an agent of
   this release that is told no audience does the same.
2. An agent whose publish list is restricted gets
   `agent.ServiceTokenSubject` in it, in the same apply as the section: over
   NATS the exchange goes there. Its JWT is renewed for the change before it
   runs with the section. Leave the list of an agent that is told no
   audience as it is.
3. The product calls `ClientFor` with what the section says. An error of a
   request there can mean that no token was to be had: nothing was sent.

### API keys that name their services

A key can be made for some services alone, and every other refuses it
([DEVELOPER.md](DEVELOPER.md), "API keys"). Keys made before, and keys that
name none, are good everywhere as they were. To offer it:

1. Raise every process first. A service on an earlier release reads past what
   a key names, and takes it.
2. Give each service its `AuthConfig.Audience`, if it has none yet. A service
   without a name refuses a key that names any.
3. The host calls `SetAPIKeyServices(names, proposed)` before the admin server
   listens, with `admin.AdminServiceKind` for itself. `ApiKeysCard` then shows
   the choice in every console, with `proposed` chosen; "" proposes every
   service.

In the kit, `APIKeyForm` has an optional `services`, `createAPIKeysClient`
answers `services()`, and `ApiKeysCard` asks for them when its dialog opens. A
fake `fetch` in a test answers that request too, or with a 404.

### The removals of managed agents

Nothing has to be done. A host that keeps the definitions of its managed
agents in a store of its own, and counts their generations, can have the admin
server keep the removals:

- Delete with `AdminServer.DeleteManagedAgentAt(accountID, name, generation)`,
  or `installation.Agents.DeleteManagedAgentAt` from another process (`DELETE
  /api/v1/managed-agents/{account}/{name}?generation=N`). It also keeps the
  removal of an agent that is not there.
- `ManagedAgentRemovals` (`GET /api/v1/managed-agents/removals`, capability
  `agents.manage`) lists them. A definition that is not above the generation
  its name was removed at, of a name no managed agent has, is from before the
  removal: an older store was put back.

`installation.Agents.ManagedAgentRemovals` answers `ErrRemovalsNotKept` for an
admin server of an earlier version, which is not the word that nothing was
removed. That admin server ignores the generation and deletes the agent.

`DeleteManagedAgent` keeps nothing, as before. The removals are records of
their own in the admin store (`{account}:managedagentremoval:{name}`), go with
their account, and are in its backup. A store and a backup of v0.69.0 open as
they are, and v0.69.0 opens a store that has removals. The list of the managed
agents answers what it did.

A product without service processes ([INSTALLATION.md](INSTALLATION.md)) has
nothing to do for this:

- In a service process the questions about API keys that wait for the admin
  server have their turns in rotation of the client addresses, so that the
  many keys of one do not delay another's. `Auth` and the gateway do it by
  themselves, through `client.RequestKeyResolver`, which `Identities` is. A
  service that asks `ResolveAPIKey` itself for a request calls
  `client.ResolveRequestAPIKey(keys, r, secret)` in its place: without the
  request its questions count as those of one address. Behind a proxy name its
  networks in `clientip.SetTrustedProxies`, or all its callers are one address.

### Whom calls are made for in the usage summary

There is nothing to do for this. The share of the usage index that one caller
of the gateway has for the accounts and users it says its calls are made for is
an eighth, as before, while the index is at most half full. Above that it is
half of what is left below three quarters of the index. So with more than four
callers that each name very many users, or a few beside many other records,
`on_behalf_account` and `on_behalf_user` of new combinations count as `(other)`
sooner than before, and the callers leave a quarter of the index to the records
that name nobody. The other fields and the totals are as before, and what is
stored already keeps its values: an index that is more than three quarters full
at the upgrade takes no new account or user of that kind until enough of its
hours have expired, which is after the retention at the latest. The stored form
is the same, so an earlier version opens it.

### Usage over NATS is signed by its sender

A usage record or heartbeat on `sys.ai.>` is signed with the key that ends its
subject, and the admin's collector takes a service's or a user's only so. What
is not signed by that key, or is under a key that no identity of the account
has, is dropped and counted in `collectors: dropped` with the reason `sender`.

- A recorder (`ai/instance`, `ai/usage`, the gateway) with a
  `*messenger.Client` as its publisher signs by itself: raise the version of
  every service that reports over NATS, before or together with the admin
  server. The usage of a service on an earlier version is not counted by an
  admin server of this one. An earlier admin server takes a signed message as
  any other.
- Code that publishes usage on a NATS connection of its own sends
  `messenger.SenderMsg(seed, subject, data)` with `PublishMsg`.
- Agents need nothing: one of an earlier version is counted as before. Once an
  agent has signed, the running admin server takes only signed messages of it,
  so the usage of one put back to an earlier version counts again after the
  admin server's next start.
- `POST /api/v1/ai/usage/records` (`installation.NewUsage`) and usage in the
  admin's process (`Local`) are as before: neither is signed.

### The names of the host's own accounts

`AdminServer.ReserveAccountNames(names...)` is new. A product that makes
accounts of its own by a name (`EnsureHostAccount`, `ServiceCredentials`,
`NewServiceSession`), some of them only once a feature is turned on, names them
all at every start, before the admin server listens. `POST /api/v1/accounts`
and `POST /api/v1/oauth/accounts` then answer 409 for such a name before the
product has made its account, as they do for `SYS`, `nodes` and `fleet-link`.
Without the call nothing changes: the name is refused once its account is on
record.

Nothing is stored, and an account that has the name already stays as it is: it
takes users and agents and is deleted when asked, until the product makes it its
own. Look for one before you make the call part of a release, and say in your
notes what becomes of it. Once it is deleted, nobody but the product makes
another of the name.

### Going back from v0.70.0

An earlier version reads past the services of a key, takes it everywhere, and
drops them from its record at the key's next use. Revoke the keys that name
services before you go back: `GET /api/v1/accounts/me/apikeys` shows them in
`services`. An earlier service sends or takes nothing else differently, and an
agent goes back by itself with a section that names no audience. What the
removals of managed agents, the usage summary and the signed usage mean for an
earlier version is in their sections above.

## v0.69.0

A product that runs its services in the process of the admin server, or
that has none beside it, raises the version and changes nothing: no token
names a service, `POST /api/v1/service-tokens` answers 404, and every other
route answers every caller as v0.68.1 does, but for a new account under a
reserved name ([Accounts found by a name](#accounts-found-by-a-name)). The
rest of this section is for a product with service processes
([INSTALLATION.md](INSTALLATION.md)). It raises every process to this version,
and:

- to have a stream that no other service can delete, give it an account of
  its own and move what is kept ([An account for a work
  queue](#an-account-for-a-work-queue));
- to have tokens that are good at one service alone, follow [Bearers for one
  service](#bearers-for-one-service), with the kit of this release.

Neither is needed for what worked before to go on working. What changes
without your doing is under [Usage records](#usage-records) and [Small
changes](#small-changes).

### An account for a work queue

`AdminServer.EnsureHostAccount(name, description)` makes an account the host
keeps for its own services: no user and no agent is made in it, and it is not
deleted (INSTALLATION.md, section 2). A product whose service works on a
stream in a process of its own puts the stream there:

1. At every start of the host, once the admin server is ready:
   `EnsureHostAccount`, then name the process with one identity more, of that
   account, whose publish list is the queue's `PublishSubjects` and nothing
   else. Take those subjects out of the service's list in the account it
   shares with others.
2. The host makes the stream on a connection of that account; the service
   opens a second connection as the new identity, for `jobs.New` or
   `workqueue.New` with `Existing`.
3. Move what an earlier version kept. The host can rename the directory
   `{StoreDir}/jetstream/{account}/streams/{stream}` to the new account's
   before it starts the controller: the files name the stream and no account,
   so records keep their revisions and ages, and consumers what was delivered.
   Do not make the stream in the new account before that.

Choose a name nobody gives an account. One that is there already and has a user
or an agent is refused (`ErrHostAccountTaken`): say so and leave what needs
the account off, until that account is deleted or the name is another.
Nobody makes a second account of the name.

The admin server does not listen in the account: it collects no logs, metrics
or usage there, and does not serve its API over NATS in it. What the service
says to anybody else goes over its connection in the account it shares.

### Accounts found by a name

This goes for every product. The platform and its host find some accounts by
their name: `SYS`, `nodes`, `fleet-link`, the admin account, those of
`EnsureHostAccount` and those `ServiceCredentials` or `NewServiceSession`
names. From now on the store has on record which account each name means.

- A new account does not get such a name: `POST /api/v1/accounts` and `POST
  /api/v1/oauth/accounts` answer 409, and `Store.NewAccount`
  `ErrAccountNameReserved`. `SYS`, `nodes` and `fleet-link` are refused to
  people before the platform has made them too.
- `Store.GetAccountByName` answers the account on record, and without one the
  account of that name that was made first. Before, of several accounts of a
  name it answered the one whose id sorts first.
- **A store that holds two accounts of such a name already** starts on the one
  that was made first, or, for `nodes`, on the one the hub used last when nodes
  are paired in it. An earlier version may have used the other. A warning
  names the name, at each start: `accounts: more than one account has this
  name` (`account`). `GET /api/v1/accounts/name/{name}` answers the one that is
  used. Look at what is in the other, which is an account as any now, and
  delete it: `DELETE /api/v1/accounts/{id}` refuses the platform's own and the
  host's with 409. What the host kept in the other, such as a stream,
  is not moved.

### Bearers for one service

A product with service processes can have each service sent a token that is
good at that service alone (INSTALLATION.md, section 15). In this order:

1. Every service takes its name: `AuthConfig.Audience`. The gateway has its
   own.
2. The host names the services, before the admin server listens:
   `SetTokenAudiences`.
3. Raise the kit, and send every request to a service with
   `await session.authFor(kind)` in place of `session.auth`, which is for the
   admin server alone from then on.
4. Set `Audience` in the endpoint of each service that is a process apart.
   Consoles of this release then ask for a token for it; an older one goes
   on with the session's own. The job queue relay (package `queue`) and
   `docsite` take no such token: leave theirs empty.
5. What one process sends another goes through a `client.TokenBinder`: the
   host's `*admin.AdminServer`, `installation.NewBinder` elsewhere.
6. Once `AuthConfig.Unbound` tells of nobody, set `RequireBound`.

### Usage records

- The records a gateway in a process of its own sends (`POST
  /api/v1/ai/usage/records` with the bearer that holds `gateway.keys`) count
  in `GET ai/usage/summary` under the account and the identity they name, as
  in one process. Before, all of them counted under the gateway's account,
  and their identity began with its account and key. `sender` names the
  gateway as before; `source_account` is empty. Records stored before keep
  what they have, so a summary over both shows the two forms side by side.
  Code that reads `identity` strips `{source_account}/{sender}/` only from a
  record that has a source account. A record of any other sender counts as it
  did.
- The usage store takes the records and heartbeats of an instance in its own
  process at once. Before, for up to three minutes after the instance's last
  report from another process on the same host, it refused them (`record from
  another sender than the instance's`), and those records were lost. A report
  from another process is refused as before while the row is online under
  another key.
- Once the host has named a holder of `gateway.keys`, that identity alone
  reports as the instance `gateway`, over the route and over NATS, and takes
  the row of its instance at once. Another agent or service that reports under
  that name is answered 409 (`reserved`), or dropped over NATS: give its
  instance a name of its own. Where the host names no such holder, nothing
  changes.
- `AIUsageStore.ReserveInstanceFor(name, capability)` does the same for a name
  of the product's: a host that let the holder of a capability report under a
  reserved name with a route of its own can use it in its place.
- The hourly totals behind the summary bound a gateway apart as one in the
  admin server's process: each caller has a share of its own for the accounts
  and users it says its calls are made for (an eighth of the index, about 15,000
  combinations of an hour, a model and a user). A caller past it is refused
  nothing: `on_behalf_account` and `on_behalf_user` of its further calls count
  as `(other)`, every other field stays exact, and so does everything of the
  other callers. Before, all callers of such a gateway had one share together.
- `GET ai/usage/sessions` names a session as the summary does: one that came
  from another sender than the installation's gateway has the identity
  `{source_account}/{sender}/{user_id}` and that sender's account. This also
  goes for a gateway without `gateway.keys` that reports over NATS.
- A `usage.Recorder` with a `Local` and no `Publisher` gives `Local` what
  waits in the outbox of its store, at `Start` and, after a failure, at each
  heartbeat: what an instance could not send while it ran apart. A `Local` of
  your own must take a record it has already, by its ID, as stored;
  `AIUsageStore` does.

### Small changes

- `POST /api/v1/identities/resolve` answers every question of an API key,
  however many of them nobody has: it has no 429 any more. A product that
  calls the route itself and waits on one may drop that. `Identities` still
  takes a 429 of an earlier admin server for "ask again", so the admin server
  and the services may be raised in either order as far as this goes.
- `Identities` lets the answers about API keys nobody has go first when its
  cache is full, so that they take the place of no identity. It asks for at
  most 32 API keys at once; more wait for a moment.
- The line `identities: too many unknown API keys asked` (`refused`) is gone.
  A caller that asked for 300 or more in a minute has `identities: many unknown
  API keys asked` (warn: `caller`, `unknown`).
- `user.ValidateUserToken` refuses a token that names a service
  (`ErrTokenBound`). None exists until a host names services. Code that
  reads a token for whose it is, and leaves the check to `Auth`, calls
  `ValidateBoundToken`.
- The kit's `ApiExplorer` gives `authHeaders` the address a request goes to,
  and takes a promise. A function without a parameter goes on as it was.
- `ServiceEndpoint` has `audience`, left out when it is empty.
- The kit's `authFor` and `authForURL` reject while the page has not been able
  to read the endpoint map, but for the server the session came from, the
  page's own origin and a service that is sent a token made for it: show it as
  any failure of a request. The map saved with the session may be from before a
  service moved. They reject for a kind the map does not have, too. Ask for the
  credentials before you read `endpoint(kind)`. `ServiceApiExplorer` asks
  `authForURL` for every address, so a fake session in a test needs it.

### Going back from v0.69.0

Take every process back together: a service of v0.68.1 reads no audience, so
it takes a token made for another. Nothing is stored differently, but for the
following.

- The accounts of `EnsureHostAccount` stay, and an earlier version lets users
  and agents be made in them and deletes them when asked. Streams that were
  moved are not moved back.
- Which account a name means is no longer asked: an earlier version finds them
  by the name alone, and lets a second one be made.
- The endpoints the host writes at its start have `audience`.
- Usage records of a gateway apart that were stored meanwhile have no
  `source_account`; an earlier version shows their identity with an empty
  first part.

## v0.68.1

Additive. A product that opens its jobs service and its work queues as it
did changes nothing: the same streams, subjects and limits, made and updated
at the same moments.

### Streams that another process makes

A product that runs a service apart, on NATS lists of its own
([INSTALLATION.md](INSTALLATION.md), section 2), gives that service no right
to make or change a stream. The server holds no stream's configuration to
the lists of the client that writes it. So:

1. The process that hosts the NATS server makes the streams, at every start
   and before the others need them: `jobs.Ensure(ctx, nc, jobs.Config{Domain,
   MaxAge})` for the jobs service, `workqueue.New` with the queue's
   configuration for a work queue (it starts nothing; drop the `Queue`).
   Both are safe to repeat, and bring a stream of an earlier version to this
   one's configuration. Try again when one fails.
2. The service apart sets `Existing: true` in its `jobs.Config` or
   `workqueue.Config`. `New` then sends no create and no update. While a
   stream or the bucket is not there, or lacks a subject, it answers
   `workqueue.ErrStreamNotReady`: try again.
3. Its publish list has `jobs.PublishSubjects(domain)` or
   `workqueue.PublishSubjects(cfg)`, and no other subject of the JetStream
   API. Take out `$JS.API.STREAM.*.{stream}`, `$JS.API.CONSUMER.*.{stream}`
   and `$JS.API.DIRECT.GET.{stream}.>` where a list has them.

A stream whose configuration changes in a later release is changed by the
host, so upgrade the host first, as ever.

What the lists do not hold is written at `workqueue.PublishSubjects`: a
client of a work queue can have an answer sent to any subject of its account,
and with an empty one delete or purge a stream there. A service that must
not be able to needs an account of its own.

### Small changes

- The jobs service reads a record with `$JS.API.STREAM.MSG.GET.KV_JOBS` and
  lists them with `$JS.API.STREAM.INFO.KV_JOBS`. It asks for neither
  `$JS.API.DIRECT.GET.KV_JOBS.>` nor a consumer on the bucket any more. An
  identity whose publish list names the old subjects one by one needs the
  first two.

### Going back from v0.68.1

Nothing is stored differently. A product that set `Existing` gives its lists
back what v0.68.0's `jobs.New` and `workqueue.New` ask for.

## v0.68.0

Additive. A product that runs its services in one process changes nothing:
every route answers every caller as v0.67.0 does, but for a log level
without a name ([below](#small-changes)). Without `SetServiceProcesses`
nobody holds a capability and nobody pairs.

Upgrade the process that hosts the admin server before anything else that
is to use what is new.

### A product in more than one process

[INSTALLATION.md](INSTALLATION.md) has it whole. The host names its service
processes with `AdminServer.SetServiceProcesses`; each pairs or signs in,
renews its own credentials by proving its key, asks the admin server whose
a bearer is, and reports. The other processes import the new package
`installation`, which links neither the admin server nor its store.

What a product does to split:

1. **At every start of the host**, once the admin server is ready:
   `SetServiceProcesses` with each process, its service identities, their
   capabilities and their NATS lists; then `SetServiceSignInVerifier` when a
   process signs in from Kubernetes, `SetServiceReports` for the product's
   half of the reports, and `EnableStepUp` when several processes ask for
   the authenticator code. Until then a process is told to come again (503
   with `Retry-After`) and not that it is nobody. A host that goes back to
   one process calls it with an empty list.
2. **Before a service is named for the first time**, make sure that nobody
   holds its credentials file (`POST /api/v1/services/{id}/credentials`): who
   has the seed has what the host gives the identity, past the service's own
   account. The admin's log says who was given one (`credentials file`,
   `outcome` `issued`). Delete such a service: the host's next start makes it
   again with a new key, and what was granted to the old key is granted
   again. A service that was never given out keeps its key and its grants.
3. **In each other process**: `installation.Join`, then
   `installation.NewSession` for each identity, `NewIdentities` as
   `AuthConfig.Identities`, and the clients of the routes it needs
   (`NewAgents`, `NewUsage`, `NewStepUp`, `NewReporter`, and
   `gateway.NewRemoteKeys` and `NewRemoteGrants`).
4. **A lookup that cannot be made is a 503.** Where the product itself asks
   an identity lookup, it tells an error that wraps
   `client.ErrIdentitiesUnavailable` from "nobody" and answers 503 with
   `Retry-After`, never 401 or 403. `RequireRole`, `RequireAdmin` and
   `RequireSuperAdmin` need a store and answer everybody 403 without one: a
   process without it checks the caller's roles itself.
5. **Connections to the controller** in a process without it take
   `ReconnectForever` ([below](#connections-that-do-not-give-up)).

### Capabilities

A service identity may hold a named right on a route
(`Auth.RequireCapability`, `Auth.HasCapability`, `AuthConfig.Capabilities`,
`client.ValidCapability`). The host gives it at its start and it is kept in
memory alone. A person, an agent and an API key never hold one, and a
service that holds every one is still no administrator.

| Capability | New routes | Routes that also take its holder |
|---|---|---|
| `identities.resolve` | `POST /api/v1/identities/resolve` | |
| `agents.manage` | `PUT` and `DELETE /api/v1/managed-agents/{account}/{name}`, and on the gateway `/api/v1/gateway/managed-grants/{identity}` | `GET /api/v1/managed-agents`, whole |
| `gateway.keys` | `GET` and `PUT /api/v1/ai/upstream-keys/{name}` | |
| `gateway.read` | | the gateway's `GET /api/v1/gateway/upstreams`, `/aliases` and `/spend` |

`agents.manage` and `gateway.keys` are wide: who holds the first can come to
read every account's secrets, the second reads the providers' keys. Give each
to the one service that needs it, trusted as the host is; what each means is in
[INSTALLATION.md](INSTALLATION.md#1-capabilities).

The other new routes: `/api/v1/services/processes`,
`/api/v1/services/pairing-tokens` (super administrators),
`/api/v1/services/pair`, `/signin` and `/renew` (no bearer: the body is the
proof), `/api/v1/services/me/status` (a process's own identities),
`/api/v1/ai/usage/records` (any agent or service), and
`/api/v1/users/me/step-up` (a person's own sign-in; 404 until
`EnableStepUp`). A product that keeps lists of the admin's routes, such as
those an assistant or a bot may call, places them.

### A 503 where a bearer cannot be judged

A lookup of identities, keys or capabilities that wraps
`client.ErrIdentitiesUnavailable` is answered with 503, `Retry-After: 5` and
`client.UnavailableBody`, never with 401 or 403. `*admin.Store` never
answers it to a bearer check, so nothing changes in the process that hosts
it. `client.KeyResolver` is a lookup of API keys that can say so, and
`client.ErrNoAccount` what a lookup that is not the store answers for an
account that does not exist: an `IdentityStore` of your own for the gateway
answers that or `badger.ErrKeyNotFound`, and any other error for a fault.

A model call whose upstream's key could not be read (`vault_error`) answers
503 with `Retry-After: 5`, in one process too.

### Connections that do not give up

`admin.CollectorOptions`, `gateway.Options` and `server.ServerOptions`
(`MessengerReconnectForever`) take what `messenger.ClientOptions` has:
`ReconnectForever`. Set it where the controller runs in another process;
without it a connection closes for good after ten minutes without the
controller, as before. Who opened it closes it. `server.NewServer` and
`gateway.NewServer` close the connection they opened when they answer an
error.

### Usage records with an answer

`installation.NewUsage` is a `usage.Publisher` over `POST
/api/v1/ai/usage/records`. It is a `usage.AnsweringPublisher`: a recorder
with one keeps each record in its outbox from the commit that stores it
until the admin has it. A recorder with any other publisher, or a `Local`,
works as before.

### Small changes

- `PUT /api/v1/config/loglevel` without a level is a 400. It was a 200 that
  silenced the log.
- `POST /api/v1/services/{id}/credentials` is for super administrators alone
  for a service the host names in a process, or has ever named.
- `GET /api/v1/services` answers `process` and `capabilities` for a service
  that has them. `GET /api/v1/managed-agents` answers `sign_in` for a managed
  agent that has one, and takes `?sections=false`; another value of it is a
  400.
- `ManagedAgent.SignIn` is new: the subject an agent of kind kubernetes signs
  in as, which `AdminServer.AgentBySignIn` finds it by. Two managed agents
  never have the same. Leave it empty and nothing asks for it.
- `ManagedAgent`, `ManagedAgentState`, `AgentReport`, `IdentityName`, the
  `IdentityKind*` constants, `RenewProof`, `RenewProofMessage`,
  `ErrAgentNameTaken`, `ErrAgentNotManaged` and `ErrSignInUnavailable` are in
  `admin/client`. The root package `admin` keeps every name as an alias.
- A NATS client of the platform (`messenger.Client`, a leaf remote,
  `User.NATSCreds`) signs what a server sends it as a nonce only when it is
  base64, as every NATS server's is. A product that connects with an
  identity's seed by `nats.UserJWTAndSeed` signs whatever it is sent: use
  `messenger.Client`.
- `APITokenResolver.BearerUntil` and `GatewayKeyVault.KeyUntil` answer the
  expiry of a minted bearer too.
- The kit's `Service` type has `process` and `capabilities`.

### Going back from v0.68.0

An earlier version opens the stores. It ignores what is new in the admin's
(which identities were named, when a process joined, the pairing tokens) and
knows no service process: a product goes back to one
process first. It drops `sign_in` from an agent it writes, so after a later
upgrade the host applies its managed agents once before a sign-in can be
judged by it. A pairing of a service process outlives the way back and
forth.

## v0.67.0

Additive: a product that uses none of it changes nothing. There is no
clean way back once a store holds what is new ([below](#going-back-from-v0670)).
Upgrade the admin before anything that sends it notional records.

### Notional cost

A tool on a subscription may report what its tokens would have cost at
list price. `ai.RunRecord.Notional` (`notional` in a record) marks such a
cost: nobody paid it. `usage.Totals` keeps it in `NotionalMicros`
(`notional_micros`, absent when there is none) and never in
`Usage.CostMicros`; its tokens, runs and errors count as any. `GET
/api/v1/ai/usage/summary` and `/instances` answer both, `/runs` the record
as it was reported, `/sessions` the money spent alone. `ai/budget` and the
gateway's month counters charge nothing for it, and nothing the platform
makes itself is notional.

What this asks of a product that sums costs itself:

- **From records** (`/runs`, `AIUsageStore.Runs`, `Recorder.Records`, an
  `ai.UsageSink` or a `usage.Local` of its own): `usage.cost_micros` of a
  record with `notional` is no money. Leave it out of the sum, or sum it
  apart.
- **From totals**: `usage.cost_micros` is money spent alone, as before.
  Code that adds `usage.Totals` field by field, or keeps them in a type of
  its own, adds `NotionalMicros` too, or loses it. The kit's
  `addUsageTotals`, `sumUsageGroups` and `foldUsageGroups` do.
- Never add the two, and show them in two columns.

A process of an earlier version that collects the records of one of this
version drops the flag as it reads them, and stores the cost as spent for
good: hence the admin first.

### The usage store's retention

- `InitAIUsageStore` and `NewAIUsageStore` take another retention than the
  last time, longer or shorter. A record keeps the life it was written
  with; those stored from then on have the new one. The first open writes
  the key `auv:retention`, the list of retentions the store was opened
  with. A store without it, from an earlier version, gives its retention
  by the expiry of what it holds.
- For as long as the longer of the two retentions after a change, a
  summary that reaches back before the change may walk more records than
  it did.
- `(*AIUsageStore).AddRecord` is `PutRecord` for a record made elsewhere:
  it says whether the record was new, and refuses one whose ID is not a
  ULID within a minute of its time. The store takes its word for who made
  the call and what it cost.
- A record dated more than a minute ahead lives the retention from its
  time, not from when it was stored.

### Going back from v0.67.0

An earlier version opens the stores, but:

- It does not know `notional`. A read of the records counts the cost as
  spent; its hour totals and those of the instances leave the cost out;
  and each total it writes again loses the notional part, which a later
  upgrade does not bring back to the summary. The gateway's month counters
  are not touched.
- It ignores `auv:retention` and takes the retention it is given for the
  one everything was written with: go back only with the retention
  unchanged since the store's first open.
- A job of an `AtMostOnce` kind is an ordinary one to it: a run that was
  interrupted is started again. Let those jobs end first.

### Jobs that run at most once

`jobs.Kind.AtMostOnce` is for work whose effect must not happen twice.
The handler is called at most once for a job: its error is not retried,
and a run whose end nobody heard ends the job `failed` with the outcome
`interrupted` (`jobs.OutcomeInterrupted`), at the next delivery or, at the
latest, a minute past the deadline (`Kind.Deadline`, an hour by default).

- A view of jobs shows a `failed` job by its `outcome`: whether an
  `interrupted` one took effect is not known, and a person has to look.
- A job cancelled as it runs ends `succeeded` when its handler returned
  without an error all the same: the work was done.
- The property rests on the job's record. A NATS server, the embedded
  controller among them, syncs its streams to disk every two minutes by
  default, so a machine that loses power may forget that a run was started.
- A job an attempt of which had failed when its kind became `AtMostOnce`
  ends interrupted.
- The sweep of a process that did not register a job's kind ends a run
  past its deadline `interrupted` as well, where it said `failed` with the
  code 504.

### Routes of the host's on the gateway's port

`gateway.Server.HandleCaller(method, path, handler)`, called before
`Start`, serves a route of the host's to a caller the gateway knows and
that has a grant ([DEVELOPER.md](DEVELOPER.md#a-route-of-the-hosts-v0670)).
The gateway answers for it:

| Status | When | A client |
|---|---|---|
| 401 | no credential, or one the gateway does not take | stops |
| 403 | no grant, or a viewer or a read-only API key on a method that writes | stops |
| 405 | the path has no such method | stops |
| 503 with `Retry-After` | the caller's key, account, identity or grant could not be read | sends it again |

The handler bounds the request's body itself (`http.MaxBytesReader`); the
gateway charges and records nothing.

For the 503 the identity store tells a record it could not read from one
that is not there. `*admin.Store` does: `ReadAPIKey` is new
(`client.KeyReader`), and `GetUserByPublicKey` answers an error when the
lookup among the agents or the services failed, where it answered an empty
user. An `IdentityStore` of your own answers `badger.ErrKeyNotFound` or an
empty record for what is not there, and any other error for a fault.

### New packages

- `ai/agentkit`: one bounded model run for a program with nobody to ask,
  over an in-memory file set, with structured output and a check of the
  evidence it quotes
  ([AI.md](AI.md#22-one-bounded-run-for-a-program-aiagentkit)).
  `ai/agentkit/agentkittest` is a scripted provider for tests.
- `textsafe`: text from outside made safe to place in markdown and short
  messages ([DEVELOPER.md](DEVELOPER.md#19-text-from-outside-textsafe)).
- `pki.WithExtraCA`: a transport that trusts one more certificate
  authority.
- `github.com/google/jsonschema-go`, which the MCP SDK brought before, is
  a direct dependency.

## v0.66.0

The admin and the agents can be upgraded in either order. Nothing to change
in a product, but for one that reads the websocket's log line or calls
`host.GetHostname` (below).

- **An agent that was away.** `GET /api/v1/agents/me/config` answers an agent
  `access_version` (`AgentConfigResponse.AccessVersion`), the version of the
  roles and NATS permissions its next JWT would carry
  (`user.AccessVersion`). An agent whose own JWT is of another version renews
  at once, and its product is not called before that was tried, for 10 s at
  most. So permissions changed while an agent was down or out of reach are
  there when its product starts. An agent of an earlier release ignores the
  field, and an admin of one does not send it: either way the agent renews on
  the notice and at three quarters of the lifetime, as before
  ([AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md#permissions-of-a-managed-agent)).
- **The host's name.** `host.GetHostname` gives the resolver up after two
  seconds and answers `host.ErrHostnameTimeout`, where it used to wait as
  long as the resolver did. A caller that can do with the name the host has
  of itself takes `os.Hostname` then, as `agent pair` and `agent register`
  do. `GetHost`, `GetPfs` and `GetVfs` do so themselves.
- **Pairing.** Each step of `agent pair` that waits is bounded, all of them
  together under 30 s. One that takes more than two seconds says on standard
  error what it waits for, and one that runs out ends the command with an
  error that names it. When the request had been sent, the error says that
  the token may be spent: make a new one.
- **Memory at the start.** The admin's AI usage store has memory tables of
  16 MiB, not 64 MiB, and reads its indexes in room that does not grow with
  the records. After a process that did not close the store, the next start
  opens it with 64 MiB once more. The gateway's store has a block cache of
  16 MiB, not 256 MiB. Nothing to migrate, and an earlier release opens both
  stores.
- **Usage totals after a downgrade.** `usage.NewRecorder` counts the records
  that a version before v0.41.0 stored since, before it returns; `Start`
  counted them before, and missed them when a run had been stored already. A
  store that never saw such a version has none to count.
- **The websocket's line.** `websocket client connected` names the client as
  `clientIP`, the address of `clientip.FromRequest`, in the place of
  `remoteAddr`, which had the port too. Change a search or a rule that reads
  the old field.
- **Invitation links.** The links the admin console makes are
  `/invite/accept#token=...`: a browser sends the fragment to no server. The
  page still takes `?token=...`, and removes the token from the address bar
  in either form, so the links given out before the upgrade work. A console
  of an earlier release does not read the fragment: after a downgrade, copy
  the link of an open invitation again. The link in an invitation's e-mail is
  `{invite_accept_url}?token=...`, as before.

The kit is unchanged from v0.65.0.

## v0.65.0

Upgrade the admin before the agents. Nothing to change in the product.

A managed agent's section has a generation, which the admin raises at each
change: `AgentConfigResponse.Generation`, `ManagedAgentState.ConfigGeneration`.
A section stored by an earlier release is generation 0 until it changes. An
agent says which section it runs at `POST /api/v1/agents/me/status`, and
`ManagedAgentState.Report` carries its last report, nil until one arrives
after a start of the admin. `ManagedAgentState.FirstReportAt` is the time of
its first report ever, which is stored: zero is an agent that never sent one,
such as one older than this release
([AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md#the-sections-generation-and-the-agents-report-v0650)).
A product that checks every admin operation against a list of its own has
one more to place.

A product's agent now keeps its section in `{config dir}/section.json`,
unless it runs with `--no-section-copy`. `Run` is still called on a
connection alone. A product that can work without the hub sets
`Options.RunOffline`: after 30 s without reading the section from the hub
`Run` is called with the copy and `Env.Offline` set, until the first good
read on a connection (one behind a proxy that answers for a hub that is down
does not end it). `Env.NATS` is nil then and `Env.Client` answers
`ErrOffline`: look at `Env.Offline` before either. An agent the admin
answers 401 loses the copy and stops running from it.

A `SignInVerifier` that cannot tell yet whose a credential is (it is not
ready after a start, or what it asks does not answer) returns
`admin.ErrSignInUnavailable`: the sign-in is a 503 then. Any other error is
the 401 it was, and an agent now takes a 401 for the loss of its identity.
An agent that signs in no longer ends when its first sign-in gets no answer
or a 5xx: it asks again.

An agent that met an admin without the
report route asks it again every 15 minutes and at a NATS reconnect, so an
admin upgraded under it gets reports without a restart of the agent.
An agent that signs in (`--signin kubernetes`) no longer opens its link and
calls `Run` again at each sign-in for the new certificate alone.
`Options.Live`, `Options.RunOffline` and `Options.Version` are there to take
up
([AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md#the-copy-live-sections-and-the-report-on-the-agent-v0650)).

## v0.64.0

Nothing to change. The kit gains a text editor, a comparison of two texts and
a view, in an entry of their own, `@bboxsys/ui/editor` ([the kit's
guide](../ui/docs/DEVELOPER.md#text-editor)). CodeMirror and Mermaid are
optional peers for it: an app that does not import the entry installs
nothing.

## v0.63.0

Take this release before a deployment's assistant, or a gateway alias it
uses, moves to Claude Opus 5.6 or Sonnet 5.6. From 5.6 on the Messages API
refuses a conversation whose system prompt or tools changed since the model
last thought in it, and a new release of a product changes both for every
session that is still open. The `anthropic` provider now sends such a turn
once more without the model's earlier reasoning, and the session goes on.
Nothing to change in the product.

`gateway.Server.LiveConfig` answers the upstreams and aliases the gateway
calls through now, the console's included, for a host that checks them.
`instance.Options` gains `LiveInstructions`: a block of the system prompt
asked for at each run, for guidance that is kept elsewhere.

In the kit, a vertical `Separator` is centered in its row.

## v0.62.0

Nothing to change. `fleet.Member.Remotes` answers an error for a pairing the
controller cannot use, where v0.61.0 let it end the process at the start.
`server.FollowAccounts` returns once the NATS server has its subscriptions: an
account created in that moment used to be missed until the next start.
`controller.LeafRemoteOptions` gives a leaf remote as nats-server takes it, for a
program that runs a server for one link and no controller.

## v0.61.0

Three things a product should take up; nothing breaks without them.

- **Order of the log's start.** A logger now keeps what it wrote before its
  publisher was attached and publishes it then. Call
  `AdminServer.StartCollectors` before `Logger.AttachPublisher`, or those
  lines are published before anyone listens.
- **Health.** Mount `server.HealthHandler` at `server.HealthPath` beside
  `VersionHandler`.
- **Fleet.** Package `fleet` joins the installation to a monitor
  ([FLEET.md](FLEET.md)). Without a `[fleet]` section it does nothing.

A log store may gain a new warn entry, `logger: lines not published`, where
lines over the rate limit used to vanish. `messenger.Client` gains `Flush`
and `supervisor.RoutineSupervisor` `IsReady`.
The kit is unchanged from v0.59.0.

## v0.60.0

Nothing to change. `admin.AIOptions`, `instance.Options` and
`ai.ServiceOptions` gain `AllowWriteTools`: the names of write tools the
assistant may run in a conversation though `AllowWrites` is off, for a user
who may write. A viewer is not offered them, and they are not served on
`/mcp` nor given to the All assistant. The kit is unchanged from v0.59.0.

## v0.59.0

Nothing to change. The kit's `AssistantDrawer` gains `beside`: the drawer
stands beside the page instead of over it, with no dimmed layer, and the
page keeps its clicks, keys and scrolling. `ASSISTANT_DRAWER_WIDTH` is the
room it takes on a wide screen, for a host that pads its page while the
drawer is open. `SheetContent` gains `overlay` (default true) for the same
purpose. No Go change: a product may take the kit at 0.59 with the module
at v0.57.0 or v0.58.0.

## v0.58.0

**The gateway of another deployment is now offered to the admin account
alone.** v0.57.0 offered its aliases to the callers of every account. An
installation that sets `ai.gateway_url` and whose users are all in the
admin account changes nothing. One whose users are in other accounts must
name those accounts, or their assistants lose the aliases with this
release:

```toml
[ai]
gateway_accounts = ["household", "guests"]   # account ids or names
# gateway_accounts = ["*"]                   # every account, as in v0.57.0
```

A name means the oldest account that has it, and an id is exact. An entry
that names no account is logged as a warning at the start.

The gateway key belongs to the deployment, and so does the bill for every
call made with it. Where the other accounts belong to other people, such
as the customers or players of a product, the old default paid for their
questions without anyone having decided it. It is now a decision.

What a caller of an account that is not named meets:

- The model picker shows the vault's model credentials alone, also with
  `ai.gateway_offer_credentials = false`. Without such a credential the
  caller has no model, and a new conversation answers 412.
- A conversation started on an alias under v0.57.0 answers 412 to its next
  message. The caller switches it to a credential of the same wire format,
  or starts a new one. Naming the account brings the conversation back.

An installation without `ai.gateway_url`, and a product that sets
`AIOptions.ModelGateway`, see no change: that gateway is offered to every
account unless the host sets the new `ModelGateway.Accounts`.

In code:

- A product that reads the keys with `admin.AIRemoteGateway` and passes
  the result to `StartAI` changes nothing. The new key is read with the
  others.
- `admin.AIConfig` has gained `GetStringSlice(key string) []string`. A
  `*viper.Viper` has it. A product that passes a type of its own adds the
  method.
- A host that gives `RemoteGateway.ModelGateway()` to an `ai/instance`
  itself offers the aliases to every account, as before. To narrow them it
  sets `ModelGateway.Accounts`; `RemoteGateway.Accounts()` answers the
  configured names.

**An assistant of the product's own** beside the admin's can now share its
model gateway, its budgets and whether these are required. The product
passes its options through `AdminServer.AIHostOptions`, after `StartAI`:

```go
opts := adminServer.AIHostOptions(instance.Options{Name: "media_service", /* ... */})
```

Its runs then count against the same limits as the admin's assistant, and
a caller that a budget holds is refused on the vault's credentials there
too. When the admin's budget store cannot be opened, the product's assistant
refuses its runs as well, unless the budgets are optional or it has some of
its own ([the assistant's guide](AI.md#an-assistant-beside-the-admins)). A
product that does not call it keeps its assistant as it was.

**Users keep their groups.** At each sign-in through an identity provider
the groups the id token names are stored on the user
(`user.User.Groups`, `groups` in the users API), whether or not the
connection maps groups to roles. They are read-only here, authorize
nothing and are not in the JWT. A user who has not signed in through the
provider since the upgrade has none yet. A connection whose groups claim
is not sent leaves them empty.

**A budget for a group.** A super administrator can give a group of an
account an allowance on AI > Budgets, or with
`PUT /api/v1/ai/budgets/accounts/{accountID}/groups/{group}`. It is for
each member, never a sum they share. A user is held by their own limit,
else by the most generous allowance among their groups, else by the
default for users, and by the account's budget beside it. Until one is set
nothing changes. The members of a group whose allowance has an amount are
held callers from then on: they are refused with 409 on a model that reports no cost, such as every vault
credential. [The assistant's guide](AI.md#an-allowance-for-a-group)
has the rule, an example and the limits: groups change only at a sign-in.

New in the Go API:

- `budget.ScopeGroup`, `Limit.Group`, `Effective.Group`,
  `Options.Groups`, `(*Budgets).DeleteGroupLimit` and `GroupsOf`. A host
  that keeps budgets of its own sets `Options.Groups` to have group
  allowances, and changes nothing otherwise.
- A client that lists the scopes of a limit, or the `source` of a budget
  row, adds `group`. The answers of the budget routes have new fields:
  `groups` in the settings, which holds the groups' allowances (`limits`
  does not), and `groups` and `group` on a row.
- `instance.ModelGateway.Accounts`, `RemoteGatewayOptions.Accounts` and
  `RemoteGateway.Accounts()`, `admin.AIGatewayAccountsKey`,
  `AdminServer.AIHostOptions`, `user.CleanGroups`.
- A product that keeps a generated copy of the admin's OpenAPI document
  regenerates it.
- In the kit, the `User` type has an optional `groups`.

```sh
go get github.com/bboxsys/platform@v0.58.0
npm install @bboxsys/ui@0.58.0
```

## v0.57.0

The admin's assistant can call its models through the model gateway of
another deployment, with a gateway key read from a file. Its spend can be
held to budgets per account and per user. No configuration key and no code
is needed to upgrade. Two things change without any. The admin's assistant
opens a budget store at its start and answers only while it can read it
("Budgets" below). An answer that was cut off on its way is an error in
every assistant, no longer a finished answer ("A cut answer is an error"
below).

What a product that hosts the admin's assistant with its own `startAI`
adds, to have the mode:

```go
rg, err := admin.AIRemoteGateway(c.V, logger) // nil when ai.gateway_url is unset
// on err: log it and start the assistant without the gateway
adminServer.StartAI(admin.AIOptions{ /* ... */ RemoteGateway: rg})
```

The installation then sets `ai.gateway_url` and `ai.gateway_key_file`.
The other keys are optional: `ai.gateway_alias`,
`ai.gateway_offer_credentials`, `ai.gateway_refresh` and
`ai.gateway_ca_file`. The aliases come from the gateway, and the vault's
model credentials stay offered beside them by default. A product that sets
`AIOptions.ModelGateway` leaves `RemoteGateway` nil: both together are an
error. [The assistant's guide](AI.md#the-model-gateway-of-another-deployment)
has the rest. `cmd/admin` reads the keys already.

A host that runs an assistant through `ai/instance` uses
`instance.NewRemoteGateway` (assistant guide, section 10).

**Cost on the run records.** A run through the gateway of another
deployment keeps the cost that gateway answers, so AI > Usage shows the
dollars of each user and AI > Budgets those of each account and user.
Nothing has to be set. A run through a gateway of the same deployment is
recorded with cost zero, as before, since the gateway's own records
count it. A host that builds an `instance.ModelGateway` with a `Token`
of its own for another deployment's gateway sets `Remote: true` to keep
the cost. What a model call that failed after its answer had begun had
used is now on the run's record too, and the record is marked `estimated`
when its cost was estimated. A call that was refused or never reached the
model costs nothing.

**A cut answer is an error.** A model stream that ends without saying that
the answer is complete now fails the run: `error` in the stream,
`TurnResult.Error` from `Turn`. Before, a host got what had arrived as a
finished answer, with stop reason `end_turn`. It is what a gateway sends
when its upstream breaks in the middle of an answer. On the Messages API
it is a stream with neither a stop reason nor `message_stop`; on chat
completions through the gateway, one with neither a `finish_reason` nor
`[DONE]`. A chat-completions server that is called directly is still taken
at its word. A host that relied on the partial answer handles the error;
the text that arrived was sent as `text` events and is not in the stored
conversation.

**Budgets.** The admin's assistant can hold each account and each user to
an amount per UTC day and month. A super administrator sets limits on
AI > Budgets, and until one is set nobody is held. Each model call is
charged when it ends, through this deployment's own gateway as through
another's. Before setting a limit, know what a held caller meets:

- 429 with `Retry-After` when the budget is spent, and when 4 runs of the
  caller are in flight already;
- 409 on a model that reports no cost: every vault credential, and a
  gateway alias without a price. Price the aliases first, and give one
  that is free on purpose `prices = { request = "0" }`: it counts as
  costing nothing and is allowed. That an alias has no price shows only in
  an answer, so one call can be made on it before the refusals begin. The
  vault's credentials may stay offered, for callers no budget holds.

[The assistant's guide](AI.md#21-budgets-aibudget) has the rules and the
known limits.

`StartAI` opens a new store for them, `{Dir}/ai/budget.db`, and the
budgets are a condition of answering, also with no limit set. When the
store cannot be opened or read, every message is refused with 503. To let
the assistant answer without budgets then, an installation sets
`ai.budgets_optional = true`. `cmd/admin` reads the key; a product with
its own `startAI` passes it on:

```go
admin.AIOptions{ /* ... */ BudgetsOptional: c.V.GetBool(admin.AIBudgetsOptionalKey)}
```

A product that lists the admin's stores for its store metrics, or backs
them up, adds the new one:

```go
if st := adminServer.AIBudgetStore(); st != nil {
    stores = append(stores, storemetrics.StoreInfo{Name: "ai/budget.db", Store: st})
}
```

An assistant outside the admin server has budgets when its host passes
`instance.Options.Budgets`. There a store that fails lets the run go on,
unless the host sets `BudgetsRequired`.

**Attribution.** `ai.gateway_attribution = true` names the caller of each
run to the gateway in the headers `X-Gateway-Account`, `X-Gateway-User`
and `X-Gateway-Session`. It is off by default, because it sends this
deployment's ids to another party. The gateway records them from this
release on; an earlier one ignores them.

New in the Go API and the records:

- `ai.RunRecord` has `OnBehalfAccount` and `OnBehalfUser`
  (`on_behalf_account`, `on_behalf_user`), set on a gateway call that
  named its caller. `GET /api/v1/ai/usage/summary` groups by both.
- Four stop reasons: `budget_exceeded`, `budget_uncosted`,
  `budget_in_flight` and `budget_unavailable` (`ai.StopReasonBudget` and
  those beside it). All four are on the record of a run refused before its
  first turn. All but `budget_in_flight` can also end a run that has
  started, in the `done` event and in `TurnResult.StopReason`. A client
  that lists the stop reasons it knows adds them.
- `ai.Service.Turn` can answer an `*ai.LimitError`, an
  `*ai.InFlightError`, an `*ai.UncostedError` or
  `ai.ErrLimiterUnavailable` before a run. A host that relays its errors
  shows their text to the user.
- `ai.RunLimiter`, `ai.RunMeter`, `ai.ServiceOptions.Limiter` and
  `LimiterRequired`, and package `ai/budget`.
- For providers, all optional: `ai.CostReporter`, `ai.GatewayCosted`,
  `ai.AssistantTexter` and `ai.TurnError`.
- `AdminServer.AIBudgets()` and `AIBudgetStore()`, and the routes under
  `/api/v1/ai/budgets`. A product that keeps a generated copy of the
  admin's OpenAPI document, or of the gateway's, whose descriptions name
  the new headers, regenerates it.
- In the kit, `AssistantChat` shows no "Stopped:" note for a stop reason
  that begins with `budget_`, since the last text says it.

A host with its own `ai.Provider` changes nothing, and none of the new
interfaces is required. What each one adds:

- `ai.CostReporter`, when the provider fills `Turn.Usage.CostMicros`.
  Without it, a caller that a budget holds is refused on this provider.
  Such a provider also sets the new `Turn.Usage.CostReported` when it read
  a cost: without that, a call that cost zero counts as one without a
  cost.
- `ai.GatewayCosted`, when it reports `ViaGateway` and its gateway belongs
  to another deployment. Without it the cost is cleared from the run's
  record, as before.
- `*ai.TurnError` around the error of a call that failed after its answer
  had begun, with the usage read so far. Its cost is estimated when the
  provider reports cost and that usage has none. Without it the call counts
  as costing nothing.
- `ai.AssistantTexter`, to build the sentence that ends a run in the
  provider's own message format. Without it the loop turns the role of a
  `UserMessage`.

A host with its own `ai.RunLimiter` needs `Allow` alone. Before a further
turn it is asked with the run's cost so far plus the cost of the last
turn. One that is an `ai.RunMeter` too is charged call by call, and is
asked with the cost of the last turn and of any charge that failed. An
error that is no refusal lets the run go
on, unless `LimiterRequired` is set.

A host with its own `ai.UsageSink` now also receives runs that a budget
refused, with a `budget_` stop reason and no turns, and should not count
them as answered. `RunRecord.Metered` says that the limiter has charged
the run's cost already: a sink that charges the same ledger from records
skips such a record.

One fix: with an `instance.ModelGateway` that offers the host's
credentials too, whose `More` answers no alias, and a host with no model
credential, asking for the default model panicked. It now answers
`ai.ErrNoCredential`, as an assistant without a model credential does.
Two more of the same kind: an instance whose gateway is all there is
(`OfferCredentials` off), with no `Alias` and a `More` that answers
nothing yet, panicked at its start and now starts with no model; and an
`Alias` that `Offered` does not name takes its type from what `More`
answers, so a chat alias as the default is called on
`/v1/chat/completions` and no longer as a messages alias.

```sh
go get github.com/bboxsys/platform@v0.57.0
npm install @bboxsys/ui@0.57.0
```

## v0.56.0

In the kit only; nothing changes in Go and nothing breaks without the
steps below. A product's assistant drawer can now say what the user is
looking at, draw a block of a reply with a component of its own, and send
a link of a reply through its router (UI kit guide, "Assistant"):

- `AssistantDrawer` takes `context: () => string`, as `AssistantChat`
  already did, and hands it on: it is read at each send and reaches the
  model before the question.
- `AssistantDrawer` and `AssistantChat` take `blocks`
  (`AssistantBlocks`: a component by language tag). A fenced code block of
  a reply with such a tag is mounted as that component with the block's
  body as `source`, once the block is whole. Telling the model to write
  the block is the product's, in its `Instructions`.
- Both emit `link(href, event)` for a plain click on a link of a reply.
  A product calls `event.preventDefault()` for an address of its own app
  (`appLinkPath(href)`, new in the barrel) and routes there; left alone, a
  link opens in a new tab as before.

A code block's language tag is now the first word of the fence's info
string, so a fence written as `echarts {...}` is drawn as a chart where it
was shown as code.

```sh
go get github.com/bboxsys/platform@v0.56.0
npm install @bboxsys/ui@0.56.0
```

## v0.55.1

The store is v0.7.3, and nothing in the platform's own API changes. Two
things in the store do, for a product that calls it directly:

- A time range in a `store.Query` is read from the two segments after the
  prefix in an account-scoped key too, and the streams and the counts
  honor it. Before, `ListScopedWithQuery` with a start matched nothing,
  and `GetStream`, `GetCount` and their scoped forms ignored the range. A
  product that passed a range to a stream or a count and relied on it
  being ignored now gets the filtered answer.
- `GetScopedStream` and `GetScopedStreamProjected` refuse an account ID or
  a prefix that is empty or contains `:`, as the other scoped methods do:
  the reader gets an empty array and the error goes to the log. A product
  that streamed a nested prefix such as `media:camera-roll` through them
  puts the nested name at the front of the key and scans with `Get`
  (store guide, "Account-Scoped Operations").

Also in this release: `architecture/`, an interactive viewer of how the
platform, the UI kit and the store work, and the guides brought in line
with the code. The model gateway's API description for a Vertex alias now
says that the betas also go upstream as the `anthropic-beta` header, so a
product that keeps a generated copy of that document regenerates it.

```sh
go get github.com/bboxsys/store@v0.7.3
go get github.com/bboxsys/platform@v0.55.1
npm install @bboxsys/ui@0.55.1
```

## v0.55.0

A console shows the release it runs, and a tab left open across an upgrade
finds its way to the new console. Nothing breaks without the steps below;
a product that takes none shows no version and keeps the dead clicks.

What a product should look at:

- Its UI server: mount `server.VersionHandler` for `GET server.VersionPath`
  (`/api/v1/version`) beside `SPAHandler`, with the version, commit and
  build time its build stamps into the binary, and call
  `adminServer.SetBuild` with the same `server.Build` so the embedded admin
  console shows it too. The route is unauthenticated and never cached.
- Its console: `<VersionLabel />` in the sidebar's footer, and
  `recoverFromStaleBuild(router)` once where the router is made (UI kit
  guide, "Version and upgrades"). In development, pass `/api/v1/version`
  through the Vite proxy.
- A product that merges the admin's API document with its own (a console
  fragment that documents the UI server): `/api/v1/version` is now in the
  admin's document, so the path is shared by both.
- A product that sorts the admin's routes (an approval list, a deny list):
  `GET /api/v1/version` is a public read, marked `x-ai-read-only: false`
  like the other unauthenticated routes.

```sh
go get github.com/bboxsys/platform@v0.55.0
npm install @bboxsys/ui@0.55.0
```

## v0.54.1

Two changes in the kit; nothing to do in Go. `refreshUser()` applies the
theme saved on the user's record only when it changed there, so a refresh
when the page comes back into view no longer undoes a theme picked on the
page. `ApiKeysCard` takes `defaultReadOnly`: a new key starts as
read-only and the user can switch it off.

```sh
go get github.com/bboxsys/platform@v0.54.1
npm install @bboxsys/ui@0.54.1
```

## v0.54.0

Five changes: the `viewer` role is enforced; there are API keys; a user
without the administrator role hears less on NATS; so do agents and the
holders of a service's credentials file; and the job queue's API answers
an account its own jobs.

**A viewer reads only.** Until v0.53.0 the roles `user` and `viewer` were
names with the same rights: every `Bearer` route took both. Now a viewer
(a user whose roles hold `viewer` and neither `user` nor `administrator`)
is answered 403 `{"result":"error", "message": "read only"}` on every
`Bearer` route whose method is not GET, HEAD or OPTIONS. Users with the
`user` or `administrator` role, users with no role, agents and services
are as they were.

What a product should look at:

- Its routes behind `auth.Bearer` that are not a GET and that a viewer
  should still reach: a search or another read that takes a body, the
  caller's own settings, a conversation or an `/mcp` endpoint whose tools
  call checked routes. Register those with `auth.BearerViewer`. A handler
  there that also writes asks `admin.ReadOnlyFromContext(r.Context())`.
- Its GET routes that write: a viewer reaches them. Make them a POST.
- Its assistant: for a viewer, and for a read-only API key, the model runs
  read-only tools and the tools of `AllowTools` alone
  (`ai.Caller.ReadOnly`). A host that builds an `ai.Caller` itself (a
  `Turn` for a chat bot) sets `ReadOnly` for such a user. A host tool that
  changes nothing on the server must say `ReadOnly`, or a viewer loses it.
  The model is not offered the other tools either. Of a remote MCP server
  a viewer has the tools marked `readOnlyHint: true`, and only when the
  credential trusts the server's hints (`mcp_trust_read_only`): set that
  on a server you control if viewers should have its reads.
- Its own role or grant checks stand: a viewer who holds a product's write
  grant is still refused by `Bearer`.
- A service in another process, without `Identities`, goes by the role
  tags of the token, so a role change counts there once the user's token
  is renewed.
- The console: the kit's session store has `isViewer` and `canWrite`; hide
  or disable what writes with them. Its `refreshUser()` reads the caller's
  own record (the new `GET /api/v1/users/me`) so a role changed since the
  sign-in shows without a new one: call it once per page load and when the
  page comes back into view. A write refused as a viewer's makes the
  session a viewer's at once, and `errorMessage` reads it as "Your account
  is read-only."
- The API explorer: `ApiExplorer` and `ServiceApiExplorer` take `mayRun`,
  a rule per operation, and by default a viewer is offered the reads
  alone (`sessionOperationRule`). `readOnly` is as it was.
- The identity provider's group mappings and the invitations that give
  `viewer`: those users can no longer write.

**API keys.** A user makes a key for itself (`POST /api/v1/apikeys`), an
administrator one for a service identity (`POST
/api/v1/services/{id}/apikeys`); either may be `read_only`. A key is a
bearer (`bbk_...`) wherever the admin store is in the process, with the
rights its identity has at each request. It never passes for an
administrator and is refused where a sign-in is required. Developer guide,
"API keys".

What a product should look at:

- Its own administrator checks that read roles from the store (not
  `RequireAdmin`): a request with an administrator's key reaches them. Ask
  `admin.APIKeyFromContext(r.Context())` and refuse, as the platform does.
- Its routes on the caller's own sign-in or profile: `auth.BearerSession`.
- A service in the admin's process that keeps its own list of trusted
  accounts (a queue server's `Auth`, a product service's) follows the
  accounts made and deleted while it runs with
  `adminServer.OnAccountCreated` and `OnAccountDeleted`, as `cmd/admin`
  does for its queue. Without it a tenant made after the start is answered
  401 there until a restart.
- Logs: a platform key (`bbk_`, `bgw_`) is cut to its prefix in every
  event before any writer or publisher sees it (`logger`), whatever field
  or message it was put in. A product's own code need not redact one, and
  a test that looked for a whole key in a log line finds the prefix.
- A handler that reads `ClaimsFromContext`: it is nil for a key. The
  account and the identity are in the context as for a token.
- `AuthConfig.Keys` is set by itself when the `Auth` has the admin's Store
  (`SetStore`, `AuthConfig.Store`); a service in another process answers a
  key 401.
- The five new admin routes are writes or answer key lists: a product that
  sorts the admin's routes (an approval list, a deny list) places them.

**Agents and service credentials files.** Until v0.53.0 an agent with no
permissions on record, and the JWT in a service's downloaded credentials
file, could use every subject of their account. Now both always have
allow lists (developer guide, section 12, "Who may listen").

What a product should look at:

- An agent that was registered or paired without permissions and uses
  subjects of the product's own, or JetStream: write them in its
  permissions (`publish_allow`, `subscribe_allow`). It still calls every
  API (`api.>`) and gets its secrets, its configuration notice and its own
  replies.
- An agent older than v0.34.0 asks for replies under `_INBOX` and gets none
  once its JWT is renewed: upgrade it.
- A program that runs on a service's credentials file: it sets the inbox
  prefix `_INBOX.{publicKey}` (`messenger.ClientOptions.InboxPrefix`, `nats
  --inbox-prefix`), serves the API of the service's own name, and needs
  the service's permissions written for anything else. A service session
  inside the admin's process is as it was.
- A service built on package `server` that runs on such a file sets
  nothing: `NewServer`, `AddMessenger` and `FollowAccounts` read the prefix
  from the JWT. `ServerOptions.MessengerInboxPrefix` names another. A
  product that built its own NATS client for this can drop it.
- A subject under `_INBOX` in the `subscribe_allow` of an agent or a
  service: it is left out of the JWT, whatever its form (`_INBOX.*.>` too).
- A test that asserts an agent's JWT has no permissions.

**The job queue** (package `queue`). Until v0.53.0 `GET /api/v1/queue` and
`GET /api/v1/queue/{id}` answered every account's jobs to any caller of a
trusted account. Now a caller reads the jobs of its own account, and a
super administrator all of them (developer guide, section 9, "Whose job it
is").

What a product should look at:

- Pass `queue.WithAdminAccount(adminServer.AdminAccountID())` to
  `queue.NewQueueServer`, beside `queue.WithIdentities(adminServer.Store())`.
  Without it the server builds and runs, but nobody reads across accounts
  and the admin console's Queue page shows the ADMIN account's jobs alone.
- Jobs stored before the upgrade have no recorded account: only a super
  administrator sees them. A page that shows users their jobs starts empty.
- A producer that dispatches over NATS for a tenant sets `Job.AccountID`
  (and `Job.Identity`), or the tenant does not see the job.
- A worker that takes the tenant from the payload: any user of a trusted
  account can submit any payload. Take it from `Job.AccountID`.
- A client that sends an `id` of its own to `POST /api/v1/queue`, or a
  service or job name with a dot: 409 for an id in use elsewhere, 400 for
  more than one subject token (such a job never reached a worker). A body
  over the NATS server's largest message answers 413, where it was a 500.
- A producer that dispatches over NATS: the relay now refuses a request
  whose body names another `service` or `name` than its subject, or an
  `account_id` the queue server does not trust (`TrustedAccounts`), and a
  status whose `job_id` is not its subject's. `Dispatch` and
  `DispatchStatus` send what agrees. A product that creates tenants while
  it runs calls `qs.Auth().AddTrustedAccount(accountID)`, as it does for
  the API. A bare `queue.Queue` takes any account until the host sets its
  `ServesAccount`.
- The relay refuses a request over NATS that names an account under an id
  already known by a status alone, as `POST /api/v1/queue` does (409). A
  producer that reports a status of its own before it dispatches such a job
  dispatches first.
- A worker that is an agent or runs on a credentials file needs its
  subjects written, or it gets no job once its JWT is renewed:
  `job.queue.{service}.{name} workers` in `subscribe_allow` (with the queue
  group, so that it cannot listen beside it) and `job.status.*` in
  `publish_allow`. Developer guide, section 9, "Who reaches the queue's
  subjects over NATS".
- Optional: `queue.WithSubmitRule` (which account may submit which job)
  and `queue.WithAccountRequests` (a request subject bound to an account);
  developer guide, section 9, "Who reaches the queue's subjects over
  NATS". Neither is on by default. A relay on a credentials file that turns
  the second on adds `job.request.*.*.*` to its `subscribe_allow`.

**Users on NATS.** On NATS, a user without the administrator role now hears its own messages
alone. Until v0.53.0 it was kept from `api.>` only: with the credentials
file any user can download, it could read the replies to every other
client of its account, the account's events, and through the JetStream
API the messages stored in its streams.

What a product should look at:

- The JWT of such a user has allow lists (`user.MemberSessionPermissions`).
  It subscribes to `_INBOX.{publicKey}.>` and the subjects of its own
  `subscribe_allow`; it publishes on `api.>`, `_INBOX.>` and `$SRV.>`, or on
  its own `publish_allow`.
- A program that connects as such a user must ask for replies under its own
  inbox: `messenger.ClientOptions.InboxPrefix` (or `nats --inbox-prefix`) set
  to `user.AgentInboxPrefix(publicKey)`. With another prefix its calls time
  out. One that listens to events or uses JetStream takes a service or an
  agent, or an administrator's `subscribe_allow` for the user.
- A sign-in whose groups take the administrator role away ends the user's
  earlier sessions, in the API and on NATS.
- Administrators, and services on a session inside the admin's process, are
  as they were. Agents are above.
- A JWT issued before the upgrade keeps what it allowed until it expires
  (`tokenValidMinutes`); "revoke sessions" ends it at once.

**The admin API and the servers.** Small changes a product may meet:

- `?account_id=` of a super administrator works on `GET /api/v1/services`,
  `GET /api/v1/agents`, `DELETE /api/v1/agents/{id}`, the two creates and
  `GET /api/v1/managed-agents`, as on the other admin routes, and the
  admin's `GET /api/v1/queue` passes it on to the queue service.
- A super administrator's `DELETE /api/v1/users/{userID}` deletes the user
  of the account `?account_id=` names or, without it, of the account in
  the id (`{accountID}:{email}`). It worked on the caller's own account
  alone and answered 204 having deleted nobody.
- What is not there answers 404, where it was a success that did nothing:
  `DELETE` of a user, a service, an agent, a service endpoint and an
  account's OIDC connection, `GET /api/v1/accounts/name/{name}` (it
  answered an empty account), and an invitation into an account that does
  not exist. A script that deletes to be sure takes a 404 as done.
- `DELETE /api/v1/serviceendpoints/{endpointURL}` deletes: it takes the
  endpoint's kind, or a URL with no slash in it. It never deleted before.
- `server.ServerOptions.HTTPHost` is the address a server binds
  (`admin_server.host`, `queue_server.host` and `gateway_server.host` of
  `cmd/admin`). Unset, nothing changes: every interface. A product that
  wants it reads a key of its own section into the field.
- `controller.ControllerConfig` has `Host`, `WebsocketHost` and `LeafHost`,
  the addresses the embedded NATS server's client, WebSocket and leaf
  listeners bind (`controller.host` of `cmd/admin`, for the client
  listener). Unset, nothing changes: every interface. A product that binds
  the client listener to an address other than loopback also points its own
  NATS clients (`controller.url`) at it, under a name of the certificate.
- The scheme of an `Authorization` header is matched whatever its case.
  Code of a product that reads the bearer itself calls
  `admin.BearerCredential(header)`.
- A request line, and a sign-in's log line, cuts an API key or a gateway
  key in it to its prefix. A product that logs a caller's own words passes
  them through `logger.RedactKeys`.
- `RequireRole` with a role other than `administrator` refuses a write with
  a read-only API key, and `POST /api/v1/oauth/accounts` refuses any key.
- With `trust_all_accounts` the model gateway takes an API key of an
  account it has not met before, as it takes a token.
- `/api` and any path under `/api/` that no route takes answers 404
  `{"error":"not found"}` for every method, on the admin server and
  wherever a product serves its console with `server.SPAHandler`. It was
  200 with the console's index.html for a GET. A product's console must
  have no page under `/api/`.
- `GET /api/v1/servicecredentials/{accountName}/{serviceName}` no longer
  makes the account: a name no account has answers 404. Create the account
  first (`POST /api/v1/accounts`). `ServiceCredentials` and
  `NewServiceSession` in process make it as before.

```sh
go get github.com/bboxsys/platform@v0.54.0
npm install @bboxsys/ui@0.54.0
```

## v0.53.0

A super administrator is now a user of the ADMIN account **with the
administrator role**. Until v0.52.0 every user of that account was one,
whatever its role: a person whose identity provider group maps to `user`
or `viewer` there could manage the whole installation. Those users now
have what their role gives them in that account, as in any other.

Before you upgrade, look at the ADMIN account's users: those who should
manage the installation need the administrator role. The first
administrator has it. A start that finds none logs `no user of the admin
account has the administrator role`; nothing is changed by itself.

What a product should look at:

- `RequireSuperAdmin`, `RequireRole` and `RequireAdmin` answer 403 to the
  ADMIN account's users without the role. The signatures are the same.
- A service that compares the caller's account with the ADMIN account
  itself, to take `?account_id=` for example, has the old rule still: use
  the new `Auth.IsSuperAdmin(r, adminAccountID)`.
- `is_super_admin` of a sign-in follows the rule. A console keeps the flag
  of a session made before the upgrade until the next sign-in; the server
  refuses the requests either way.
- Without `TelegramOptions.MayLink`, only super administrators link the
  bot; a link of another user of the ADMIN account stops being answered.
- The NATS JWT of a user without the administrator role is denied to
  subscribe to `api.>` (`user.UserSubscribeDeny`), where requests carry
  the bearer of others. A program that serves an API over NATS uses a
  service or an agent, not a user.

```sh
go get github.com/bboxsys/platform@v0.53.0
npm install @bboxsys/ui@0.53.0
```

## v0.52.0

v0.52.0 lets one OIDC connection return to more than one console. Every
exported name of v0.51.0 is kept but the signature of
`admin.OIDCProvider.AuthorizationURL`, which takes the origin of the page
that starts the sign-in as its last argument (`""` for none).

A connection has `additional_redirect_uris` beside `redirect_uri`: the
callback addresses of the other consoles, one per origin. A sign-in
returns to the console it started from, chosen by the request's `Origin`.
A connection without the key behaves as before. To let the admin console
of a product sign in through the product's connection:

1. Register `https://{admin console}/api/v1/oidc/{slug}/callback` at the
   identity provider, beside the callback already there.
2. Add the same address under Additional redirect URIs of the account's
   identity provider tab (with the client secret: adding an address asks
   for it), or as `additional_redirect_uris` of `PUT
   /api/v1/oidc/connection`.
3. Sign in at `https://{admin console}/login?sso={slug}`.

A `PUT` replaces the connection: a script that writes it and leaves the key
out removes the addresses.

```sh
go get github.com/bboxsys/platform@v0.52.0
npm install @bboxsys/ui@0.52.0
```

## v0.51.0

v0.51.0 adds `pki/servicecerts` and single sign-on in the kit, and changes
nothing else: every exported
name of v0.50.0 is kept, and a product that does not call the package
behaves as before.

A product whose `[security]` pair may only be used by a server (a public
certificate, an OpenShift service-serving certificate) has every NATS
client of its own refused by its NATS server: the log says `TLS handshake
error ... certificate specifies an incompatible key usage`, the
controller's `/connz` shows no connection, and the Logs page, stored
metrics and the assistant relays stay empty while HTTPS works. Call
`servicecerts.Prepare` at each start ([the developer
guide](DEVELOPER.md#10-pki-and-lets-encrypt)) and set

```toml
[security]
issue_client_certificate = true
```

The NATS clients then present a certificate from the admin server's own
authority, made in `{app.root_path}/pki` on first use unless
`admin_server.intermediate_*` names one. Back that directory up with the
stores. A product that carried this logic itself (`security.ca_files`,
`issue_client_certificate`, `controller.external_hosts`) moves to the
package: the keys and their meaning are the same, and the intermediate
authority no longer has to be listed in `security.ca_files`.

The kit 0.51.0 adds single sign-on for product consoles: `<LoginCard
sso>` and `<SignInCallback>` ([the kit's
guide](../ui/docs/DEVELOPER.md#sign-in-through-an-identity-provider)),
with `oidcConfig`, `startSSO`, `rememberSSO`, `rememberedSSO`,
`SSO_BUTTON_LABEL`, `SSO_CALLBACK_PATH` and `SSO_SLUG_KEY`. The admin
console's own single sign-on button takes the short label, with the
account and provider in its tooltip. A product that built its own button
replaces it with the prop and the component.

```sh
go get github.com/bboxsys/platform@v0.51.0
npm install @bboxsys/ui@0.51.0
```

## v0.41.0

v0.41.0 needs store v0.7.0, retires the GET forms of the two sign-in
authorize routes, keeps the usage totals on disk, and lets keyword
searches and writes run without waiting for one another. Every exported
name of v0.40.0 is kept. A product that implements `vector.Bulk` itself
adds one method (item 3).

```sh
go get github.com/bboxsys/store@v0.7.0
go get github.com/bboxsys/platform@v0.41.0
go mod tidy
npm install @bboxsys/ui@0.41.0
```

### What v0.41.0 refuses

| v0.40.0 accepted | v0.41.0 | What to change |
|---|---|---|
| `GET /api/v1/oauth/google/authorize` and `GET /api/v1/oidc/{slug}/authorize` (deprecated in v0.40.0) | 410 with a JSON body, with or without `invite_token`; nothing is read; no longer in `admin/openapi.json` | Call `POST` with `{"invite_token", "return_to"}` and navigate to the `url` it answers (`googleAuthorize`, `oidcAuthorize`, `beginSignIn` in `@bboxsys/ui`; v0.40.0 item 8) |
| An invitation carried by any account's OIDC connection, signing in whoever the provider named | `POST /api/v1/oidc/{slug}/authorize` answers 400 for an invitation that cannot be accepted or is for another account than the connection's. The sign-in an invitation carries (OIDC or Google) creates the invited user alone: the provider must assert the invited e-mail as verified, and a user already on record is answered 409, never signed in. It creates the invitee whatever the connection's `auto_provision` says | Invite through the account's own connection; a user on record signs in without the invitation |

A Login URL an administrator copied from the identity provider tab
before v0.41.0 (`.../api/v1/oidc/{slug}/authorize`) now shows that 410
in the browser. Hand out the tab's new Login URL instead: the console's
sign-in page, `{console}/login?sso={slug}`, which offers "Continue with
single sign-on to {account} ({provider host})" for an enabled connection.
The tab shows the Login URL of the connection as saved, and only while it
is enabled. A slug stays reserved to the account that claimed it after a
rename or a delete of its connection (it answers as no connection), so
another account can no longer take it; deleting the account releases it.

### The first start of v0.41.0

Two stores count their records once at the first start, then never
again:

- **`ai_usage.db` keeps its usage index on disk.** Each record's
  transaction also writes its hourly aggregate, its run count and a key
  under its instance. At the first open by v0.41.0 the store counts every
  record once (one info line, `ai usage store: records counted into the
  persisted index`, with counts; about 5 s at 100,000 records, about 45 s
  at a million) and marks itself with `auv:index`. Until then a summary
  or a filtered run count waits for it, at most two minutes. Later opens
  read the aggregates (about 0.15 s for 30 days of a gateway). The store
  grows by about a third (about 70 bytes a record, plus a few hundred
  bytes per hour and combination). A record stored one at a time (the
  NATS collector) commits about 1.5 KB more: about 3 ms instead of 1 ms.
  Records written by v0.40.0 after v0.41.0 (a downgrade and back) are
  counted at the next open.
- **The usage recorder counts its stored records once.** Each
  instance's `usage.Recorder` (the gateway's and every `ai/instance`
  store) counts the records it holds into hour totals
  (`ai_usage_hour:{hour}`, marked by `ai_usage_totals_version`): about
  2 s at 100,000 records, 15 to 20 s at a million. Later starts read at
  most the retention window's hour keys, about 20 ms. Records written
  by v0.40.0 after v0.41.0 (a downgrade and back) are counted at the
  next start: each commit of records writes the marker again, and a
  start reads only the records of later versions.

### Checklist

1. **Store v0.7.0.** `store.Options` gains `ValueLogFileSize`,
   `MemTableSize` and `NumMemtables` (zero keeps Badger's defaults).
   `CollectMetrics`' `NumKeys` also counts the store's writes still in
   memory tables. `Backup` and `BackupCounted` write only the newest
   version of each live key; backups from earlier versions still load.
2. **Keyword index: searches and writes no longer wait for each other.**
   `search/bm25` searches read a published state without a lock. A search
   answers the index as it was when it began. `SearchOptions.Filter` no
   longer runs under a lock and may call the index. Term ids are no
   longer reused at once: a word no record holds stays in the vocabulary,
   skipped, until a rebuild. `Has` waits for a write in progress. No API
   change.
3. **Vector index: a bulk load that stops, and `Normalize`.**
   `vector.Bulk` gains `FinishContext(ctx) error`: the graph build checks
   `ctx` between insertions and, once it ends, answers `ctx.Err()` and
   leaves the index as `BeginBulk` found it. `Finish()` is unchanged. A
   product that implements `vector.Bulk` itself (it is returned only by
   `BeginBulk`) adds the method. `vector.Normalize(dst, src)` is the
   normalization an index applies on insert.
4. **Usage.** New: `usage.Put`, `usage.HourPrefix`,
   `usage.TotalsVersionKey`, `(*Recorder).Write`, `(*Recorder).Flush`.
   The gateway's spend counters are written by the recorder's writer, so
   a call's end never waits on the store; the spend listing no longer
   holds up a call's budget check.
5. **Sign-in.** The console's login page offers single sign-on at
   `/login?sso={slug}`; the identity provider tab's Login URL links to
   it. The two GET authorize forms answer 410 (the table above).
   `GET /api/v1/oidc/config` adds `account_name` and `issuer_host`;
   the kit's `ssoLabel(cfg)` makes the button's label from them.
6. **Go.** CI builds with Go 1.27.x. `go.mod`'s `go` line is unchanged.

## v0.40.0

v0.40.0 refuses what v0.39.0 still accepted from older peers, seals the
admin store at rest, and needs store v0.6.0. Every exported name of
v0.39.0 is kept but one: `clientip.SetTrustForwardedFor` is gone
(`clientip.SetTrustedProxies` replaces it, [item 10](#10-http-servers-and-the-client-address)).
`admin.ServiceJWTLifetime` and `admin.HostJWTLifetime` are now variables.

Upgrade in this order: every agent and every process that calls another
over NATS to v0.39.0 or later, then the store, then the hub (the process
that hosts the admin server) to v0.40.0. A peer built on v0.38.0 or
earlier can no longer call a v0.40.0 service over NATS, and an agent
before v0.39.0 that reaches the admin over NATS alone can no longer renew.

```sh
go get github.com/bboxsys/store@v0.6.0
go get github.com/bboxsys/platform@v0.40.0
go mod tidy
npm install @bboxsys/ui@0.40.0
```

### What v0.40.0 refuses

| v0.39.0 accepted | v0.40.0 | What to change |
|---|---|---|
| A natsapi request without `X-Reply-Token`, and a reply without it from a service older than the token | The service answers 400 `missing X-Reply-Token` before the handler runs; the caller ends the call with `natsapi.ErrReplyToken` | Call through `natsapi.Transport`. Code that publishes raw natsapi requests sets the header (`natsapi.NewToken()`) |
| An agent's renewal (`POST /api/v1/agents/renew`) by bearer alone | 401 `{"error": "renewal refused"}` unless the body is a fresh proof of the agent's own seed; kind `kubernetes` agents never renew | Renew through the `agent` package or `host.Agent` (both send `host.RenewProof`) ([AGENT_PAIRING_AND_SECRETS.md](AGENT_PAIRING_AND_SECRETS.md#renewal)) |
| Logs on `sys.log.{service}` (`sys.log.agent` included) and usage on `sys.ai.usage.{instance}` and `sys.ai.heartbeat.{instance}` | The collectors drop them, counted with reason `subject`, and a JWT with a publish allow list is no longer allowed `sys.log.agent`; a publisher without a key publishes nothing | Publish through a `*messenger.Client` with a seed, or give your publisher `PublicKey() string` |
| `GET /api/v1/invitations/{token}` and `POST /api/v1/invitations/{token}/accept`, with `Deprecation: true` | 410 `{"error": "moved to POST /api/v1/invitations/lookup"}` (or `/redeem`); neither the token nor the body is read | Use `POST /api/v1/invitations/lookup` and `/redeem` (v0.39.0, [item 5](#5-invitations-the-token-goes-in-the-body)) |

A publisher without a `PublicKey() string` method, or with an empty key,
publishes nothing: `logger.AttachPublisher` and `NewNATSHook` keep the
lines on the console, and a `usage.Recorder` keeps its records (in the
outbox when it has no Local) and logs one warn line when it is made.
`logentry.NATSSubjectFor`, `usage.UsageSubjectFor` and
`usage.HeartbeatSubjectFor` answer "" for an empty key. A test fake that
captures log lines through `AttachPublisher`, or usage through a
Recorder's `Publisher`, needs a `PublicKey() string` answering a user
public key (`nkeys.CreateUser`) when the test hands what it captured to
`LogStore.Collect`; any non-empty string is enough when the test only
reads the lines.

Test: call every service over NATS through the `Transport`; renew an
agent and find `outcome=renewed`; open the Logs page and find each
service's entries; open an invitation link.

### The first start of v0.40.0

- **The admin store is sealed at rest.** Every seed, stored token and
  secret is re-sealed once, bound to its record (enc2), and the store gets
  a `seal_version` marker; one line, `admin store: sealed at rest`, gives
  the counts. Take a backup first. The re-sealing cannot be undone. A
  platform before v0.40.0 on the sealed store starts and reports ready
  but signs nothing (sign-in, new users, NATS credentials), still accepts
  bearers issued before, and writes values v0.40.0 then refuses as
  legacy. So going back means restoring that backup into an empty
  directory, never running an older build on the same data, and never
  rolling an image tag back. A store that holds sealed values no longer
  starts without its key file (`secrets.key`, or
  `admin_server.secrets_key_file`), and it no longer makes a new one.
- **The gateway seeds its upstream month counters** from the month's
  usage records, once: about 20 s at a million records.
- **`ai_usage.db` fills an in-memory index** at every open with one walk
  of its records: about 30 s at a million records. Until it is filled,
  a summary or a filtered run count waits for it (at most two minutes)
  rather than walk the records beside it, and the admin console's
  gateway sessions load when their tab is opened.

### Checklist

#### 1. The admin store: sealed values and deleted accounts

- A product that reads admin records with the store's own methods
  (`GetScoped`, `ListScoped`, `GetOne` on `operator:`, `account:`, user,
  service, agent, apitoken, secretversion, totp, oidcconn) now gets enc2
  strings where seeds and secrets were. Read them through `admin.Store`'s
  methods. The `Get*Stream` methods of users, agents, services, operators
  and accounts leave seed and token out.
- `admin.VerifySealed`'s report gains `Seeds`, `IdentityTokens`,
  `OIDCSecrets`, `SealVersion`, each count's `Legacy`, and `Clear()`:
  values in clear where a sealed one belongs. That is every `Plain` plus
  `Legacy` with `seal_version` 2, and the vault's versions and the TOTP
  secrets in clear without it.
- `AdminStoreOptions` gains `Logger`, for the line of the start pass.
- `DELETE /api/v1/accounts/{accountID}` now removes the account's records
  and the e-mail, OAuth and invitation index entries that name it, stops
  trusting its tokens at once (`Auth.RemoveTrustedAccount`, new), and
  revokes every JWT it signed on NATS before its record goes. An ID that
  names no account answers 404 and deletes nothing.

Test: start on a copy of your data and find the `sealed at rest` line;
run `VerifySealed` on a backup of it and check `Clear()` is 0.

#### 2. Store v0.6.0: synced commits and value size

- `store.Options` gains `SyncWrites` (a commit returns once it is synced
  to disk; two `msync` a commit, a millisecond or more) and
  `ValueThreshold` (values of at least that many bytes go to Badger's
  value log; 0 keeps Badger's 1 MiB, and a low threshold needs
  `StartGC`). The platform opens `admin.db`, `ai.db`, `gateway.db` and
  `ai_usage.db` with `SyncWrites`; `logs.db` and `metrics.db` stay
  unsynced and can lose their last seconds if the machine stops. Open
  your own stores with it where a commit must survive the machine.
- `BackupCounted(w)` returns the key counts of the backup it writes;
  `store.ErrTxnTooBig`, `Store.EntrySize` and `Tx.Fits` let a large write
  split itself over transactions.
- `Backup` and `Load` hold a bounded amount of memory whatever the size
  of the store, and `Backup` fails on a value Badger cannot read.
- `CollectMetrics` reads no key: the sizes are bytes on disk (allocated
  blocks) and `NumKeys` is an estimate from the tables' index. A size
  that looked like 2 GiB for an empty store is now what `du` says.
- `StartGC` stops when the store is closed.

Nothing to migrate: a store written by v0.5.0 opens as it is.

#### 3. natsapi: a caller that leaves cancels the request

- A caller that stops reading before the end (its context ends, it times
  out, it closes the body, it refuses a reply) publishes a cancel on
  `natsapi.CancelSubject(service)` (`api.{service}.CANCEL`). The handler's
  `r.Context()` ends and `Write` returns `context.Canceled`. A handler that
  does work after the client left should check the context.
- A JWT with a narrow publish allow list needs `api.{service}.CANCEL` to
  cancel. `user.ReadOnlyAPIPermissions` and
  `user.AgentSessionPublishSubjects` add it; without it the server refuses
  the cancel, logs a publish violation, and the call runs to its end as
  before.
- A cancel that reaches a service before its request still ends that
  request: the handler does not run, and the request line shows status
  499 with `canceled=true`. `Transport.RoundTrip` returns the context's
  error, and publishes nothing, for a request whose context has already
  ended.
- A GET or HEAD may reach a handler twice when the caller's connection
  reopens while it waits: GET handlers must stay free of side effects.
- A reply message out of sequence ends the body with `natsapi.ErrSequence`.
- New exported names: `natsapi.CancelSubject`, `natsapi.ErrSequence`.

#### 4. Agents and hosts

- `host.Agent` renews its own JWT. A host started with `Agent.Start` from
  a configuration that carries `jwt_expires_at` renews the JWT at half of
  its remaining lifetime with `POST /api/v1/agents/renew`, its bearer and
  a proof of its seed (`host.RenewProof`, the function the `agent`
  package also sends), then moves its NATS connection to the new JWT;
  after a failure it tries again every minute. It renews at the
  configuration's `admin_url`, or else at its `https` transport; a
  configuration with neither is not renewed, and the agent logs a
  warning. A configuration without `jwt_expires_at` runs as before.
  `StartWith` does not renew: its caller (the `agent` package) keeps the
  JWT current. Read the current JWT with `Agent.JWT()`, not from `Config`,
  while the agent runs.
- Agent and node certificates are issued for client authentication alone
  (`pki.Intermediate.NewClientCertificate`, `CertificateOptions.ClientOnly`).
  No leaf certificate carries `CertSign` any more; only a certificate
  authority does. Certificates issued before stay valid until they
  expire. A product that served TLS with an agent's certificate must
  issue a server certificate for that.
- `agent`: the product section read is bounded at 5 s, and a failed read
  is retried after `DefaultRunRetry` even when a section is already known.
- `ApplyManagedAgent` writes, logs and announces nothing when the agent is
  unchanged.

#### 5. The queue takes the identity store

`queue.NewQueueServer(o, opts...)` takes `queue.WithIdentities(adminServer.Store())`.
With it, the queue API refuses a token without an expiry, one whose
identity is not on record, and one issued before the identity's sessions
were revoked. `AddHandlers` (called by `Start`) now keeps the server's
`Auth` (`QueueServer.Auth()`) instead of making a new one, so trusted
accounts added to it before `Start` stay trusted. Pass the option
wherever you build a queue server; without it the check is signature,
issuer, lifetime and trusted account alone.

#### 6. Documentation sessions follow revocation

Give `docsite.HandlerOptions.Users` (`adminServer.Store()`, or the
`IdentityLookup` your `Auth` uses). With it the default check refuses a
token without an expiry, an identity not on record and a token issued
before the identity's `tokens_valid_after`, and a documentation session
ends at the next request once revoke-sessions (or a password change)
passes its start. A custom `Validate` may set `Identity.IssuedAt`; left
zero, the session's start is when it was established.

#### 7. Service sessions, claims and tests

- `admin.NewServiceSessionByID(accountID, serviceName)` is a session for
  an account known by its ID; it never makes an account, fails when none
  has the ID, and its renewals fail once the account is deleted
  (`NewServiceSession` by name still makes the account on first use).
- A process that does not run `StartCollectors` calls
  `adminServer.StartClaimsPush(admin.CollectorOptions{Application,
  ControllerURL, PrivateKey, Certificate, CA})` once its controller runs.
  The admin then keeps a connection of its own in the system account
  (service `claims_push`) and pushes the queued account JWTs on it: at
  once, when the connection comes back, and every minute while any stay
  queued, revocations included. `Close` stops it. A process that runs the
  collectors does not call it.
- `admin.SetLifetimesForTest(service, host)` shortens
  `admin.ServiceJWTLifetime` and `admin.HostJWTLifetime` (variables now,
  for tests only); call it before the admin server starts and call the
  function it returns after everything has closed (`t.Cleanup`). A
  `ServiceSession` then renews at half the lifetime; with 4 s the first
  renewal comes after about 2 s.
- Tests that create users with passwords set
  `user.PasswordHashCost = bcrypt.MinCost` in a `TestMain`; the product's
  cost stays `user.DefaultPasswordHashCost` (12).

#### 8. Sign-in through Google or OIDC by POST

`POST /api/v1/oauth/google/authorize` and
`POST /api/v1/oidc/{slug}/authorize` take `{"invite_token", "return_to"}`
in the body and answer `{"url"}`; navigate to it. The GET forms still
answer in v0.40.0, deprecated, and answer 410 from v0.41.0. The admin
console and `@bboxsys/ui` call the POST (`googleAuthorize`,
`oidcAuthorize`, `beginSignIn`). A product console that links to
`GET /api/v1/oidc/{slug}/authorize?invite_token=...` or calls the GET
Google route moves to the POST before v0.41.0. An OIDC callback returns
to `return_to` with the session in the fragment, or with
`#oidc_error=sign_in_failed` and no reason; `takeSignInFragment` reads
it. A `return_to` is kept only as a path with a single leading `/` and
an optional query, with no backslash, whitespace, control character or
fragment; anything else returns to `/` ([the kit's guide](../ui/docs/DEVELOPER.md#sign-in-through-an-identity-provider)).

#### 9. Logs and AI usage reads

- `GET /api/v1/ai/usage/runs` answers `more` beside `records` and
  `total`.
- `group` of `GET /api/v1/ai/usage/summary` takes up to 8 comma-separated
  fields, with the new `operation`, `provider` and `sender`. Each group
  gains `values`, `first_at` and `last_at`.
- `AIUsageStore` gains `RunsPage`, `CountRuns`, `ParseAIUsageGroups` and
  `Close`; `Runs` and `Summary` keep their signatures. It implements
  `usage.QueuedLocal`: a Recorder hands it each record through
  `QueueRecord`, so `RecordRun` does not wait for its write, and every
  read sees what was queued before it.
- `ai.Usage.ThinkingTokens` and `ai.RunRecord.Estimated` are new
  (omitempty).
- The usage collector refuses a record whose id time and `at` are more
  than a minute apart (reason `decode`).
- `ai_usage.db` syncs each commit and has a 16 MiB block cache.
- The embedded NATS server now logs warnings and errors through the
  controller's logger (component `nats-server`), capped at 10 lines a
  second once ready. Expect `authentication error` and
  `Publish Violation` lines where there were none.

#### 10. HTTP servers and the client address

- `clientip.SetTrustForwardedFor` is gone.
  `clientip.SetTrustedProxies([]netip.Prefix)` names the proxies in front
  of the process; none are trusted by default, so the address is the
  connection's peer. From a trusted peer, X-Forwarded-For is walked from
  the right and the first untrusted entry is the client. Behind a reverse
  proxy, call `SetTrustedProxies` at start with its networks, or every
  user shares the proxy's bucket at sign-in.
- Every server `server.NewServer` makes sets `ReadHeaderTimeout`
  (`server.ReadHeaderTimeout`, 10 s, the TLS handshake included); a
  product's own `http.Server` should set the same.

#### 11. The model gateway

- The caller's grant is checked before the request body is read. Each
  identity has at most `budget.max_in_flight` calls in flight (default 8),
  past which the answer is 429 `too_many_in_flight` with `Retry-After: 1`
  and `X-Should-Retry: true`. A request body that sends nothing for 30 s
  is answered 408.
- A chat or messages body that names its model more than once is a 400;
  `models` and `route` are a 400 on a chat alias of an upstream that sends
  the provider policy.
- Upstream clients do not follow redirects: a 3xx is a 502 and does not
  try the fallback.
- A streamed line is at most 8 MiB. A stream left after its last content
  is read on to its usage for at most 60 s; any other call that ends
  without usage is charged an estimate, recorded with `estimated: true`.
- A configuration whose fallback sends a looser data policy than its
  alias is refused. Set `fallback_policy = "account"` on the alias to
  accept it.
- Unpriced aliases now include openai_compatible upstreams that send no
  provider policy, and `NewServer` warns of them. An alias that is free on
  purpose sets `prices.request = "0"`. New prices: `web_search` and
  `us_factor`.
- On Bedrock and Vertex the anthropic-beta values now reach the cloud in
  the body's `anthropic_beta`. A body `anthropic_beta` that is not an
  array of strings answers 400.
- `Options.GrantBudgets` gives static grants a budget (`budget_source`
  `static`). `PutManagedGrant` writes nothing when the grant is unchanged.
- `gateway.db` syncs every commit.

#### 12. Vector index: bulk loads, unchanged vectors, snapshots

`vector.BeginBulk(ix, n)` loads an empty index from vectors appended one
at a time: `Append` normalizes the caller's buffer in place and copies it
once, and `Finish` builds the graph (`vector.ErrBulk` if the index was
written meanwhile). A loader that collected every vector for one
`AddBatch` can move to it and hold the vectors once instead of three
times. `HNSW` now leaves a vector the id already holds as it is, so
`Stats().Tombstones` and rebuilds count only real changes. `HNSW.Save` no
longer holds writes for the length of the write: a snapshot is the index
as it was when `Save` began, apart from links to vectors added since,
which it leaves out. No code change is required.

#### 13. The kit 0.40.0

All additive. The types follow the routes above (`AIUsageGroup.values`,
`first_at`, `last_at`; `AIUsageRunsPage.more`; `thinking_tokens`,
`estimated`; the gateway's `unpriced`, `fallback_policy`, `web_search`,
`us_factor` and budget source `static`; `SignInAuthorizeRequest`,
`SignInAuthorizeResponse`). `lib/signin.ts` is the sign-in by POST
(item 8), `lib/usage.ts` folds a summary grouped by several fields
(`usageGroupParam`, `foldUsageGroups`, `sumUsageGroups`), and a
`DataTable` column may carry a header tooltip (`title`). The admin
document marks `x-ai-read-only: false` on every GET the assistant is
denied, so the kit's `ApiExplorer` in `readOnly` greys those reads.

### Testing the v0.40.0 upgrade

- Start once on a copy of your data: find `admin store: sealed at rest`,
  sign in, and read a secret.
- Restore your backup into an empty directory once, as a downgrade
  would, and keep it until the new build has run a while: it is the only
  way back.
- Call each service over NATS through the `Transport`, leave a call
  before its end, and find `canceled=true` in the service's request line.
- Renew every agent once and find `outcome=renewed`.
- Delete a test account and see its tokens answer 401 at once.
- Sign in with Google and with an OIDC connection from an invitation.
- Behind a proxy, sign in from two addresses and see two buckets.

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

5. Upgrade every process that talks to another over NATS, and every
   agent, to v0.39.0 before the hub goes to v0.40.0. v0.39.0 still
   accepts what older peers send in three places (natsapi replies without
   a token, log and usage messages on the old subjects, an agent's
   renewal without a proof); v0.40.0 does not ([What v0.40.0
   refuses](#what-v0400-refuses)).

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
  From v0.40.0, `adminServer.StartClaimsPush` does this for you
  ([v0.40.0, item 7](#7-service-sessions-claims-and-tests)).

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

Test: in v0.39.0 `admin.ServiceJWTLifetime` and `admin.HostJWTLifetime`
are constants, so a product cannot run a renewal with a short lifetime in
its own tests; from v0.40.0 `admin.SetLifetimesForTest` shortens them
([v0.40.0, item 7](#7-service-sessions-claims-and-tests)). Test what is yours: that every client is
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

The two old routes still answer, with `Deprecation: true`; from v0.40.0
they answer 410. The lookup's answer holds no token. Change an invitation page to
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

The client address is `clientip.FromRequest`'s. From v0.40.0 nothing
believes X-Forwarded-For by default: behind a reverse proxy, name it with
`clientip.SetTrustedProxies` ([v0.40.0, item
10](#10-http-servers-and-the-client-address)), or every user shares the
proxy's bucket.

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
  than the token, until one with the token has arrived. v0.40.0 requires
  it: upgrade every caller and every service before then.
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
  `PublicKey() string` method, or it publishes on the old subjects
  (v0.39.0) or not at all (v0.40.0).
- Every JWT with a publish allow list has its `sys.log.*` and `sys.ai.*`
  entries replaced by the identity's own subjects
  (`user.OwnPublishSubjects`). A user's JWT without an allow list is
  denied `sys.log.>` and `sys.ai.>`.
- The collectors still accept the old subjects (`sys.log.{service}`,
  `sys.ai.usage.{instance}`) in v0.39.0, from an identity allowed to
  publish there; v0.40.0 drops them.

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
  from such a configuration on its own does not renew it in v0.39.0. From
  v0.40.0, `host.Agent.Start` renews it itself ([v0.40.0, item
  4](#4-agents-and-hosts)); before that, renew with
  `POST /api/v1/agents/renew` before `jwt_expires_at`, or move the host to
  the `agent` package (`agent.Execute`, `register` or `pair`). A host still on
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
  ignores it; v0.40.0 requires it. Upgrade agents (the `agent` package)
  before the admin server goes past v0.39.0.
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
| 429 or 403 `account locked` at sign-in | The per-address limit or the user's lock | Wait for `Retry-After`, or unlock the user. Behind a proxy, list it in `clientip.SetTrustedProxies` |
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
| natsapi calls answer 400 `missing X-Reply-Token`, or end with `natsapi.ErrReplyToken` (v0.40.0) | A peer older than the token | Upgrade it, or set `X-Reply-Token` in raw requests ([What v0.40.0 refuses](#what-v0400-refuses)) |
| An agent's renewal answers 401 `renewal refused` (v0.40.0) | It renewed by bearer alone, or it is a kubernetes agent | Upgrade the agent to v0.39.0 or later; a kubernetes agent signs in again |
| The admin server does not start: `sealed values without the seal marker`, `the key does not open this store`, or a missing key file (v0.40.0) | The store is sealed and its key file is missing or another store's | Put back the key file that sealed it; never make a new one |
| An earlier build cannot read the admin store (v0.40.0) | The first start sealed it at rest | Restore the backup taken before the upgrade into an empty directory |
| A handler sees its context end before it answered (v0.40.0) | Its caller left and the call was canceled | Stop work on `r.Context().Done()` |
| `Publish Violation` for `api.{service}.CANCEL` in the controller's log (v0.40.0) | The caller's allow list lacks the cancel subject | Add `natsapi.CancelSubject(service)` to it |
| 429 `too_many_in_flight` from the gateway (v0.40.0) | The identity has `budget.max_in_flight` calls running | Retry after a second, or raise `budget.max_in_flight` |
| The gateway does not start: `fallback sends a looser data policy` (v0.40.0) | An alias's fallback is held to the alias's data policy | Fix the fallback, or set `fallback_policy = "account"` |
| Every sign-in shares one limit behind a proxy (v0.40.0) | X-Forwarded-For is no longer believed by default | `clientip.SetTrustedProxies` with the proxy's networks |
