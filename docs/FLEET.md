# Fleet: an installation watched by a monitor

A *member* is an installation that lets another one, the *monitor*, see
whether it is well and read its log. Package `fleet` is the member's side.
It is built on nodes ([NODES.md](NODES.md)): the member is a node of the
monitor, so it dials out over one leaf link, and the monitor reaches
nothing of it but what this page lists.

## What crosses the link

| Subject | Direction | What |
|---|---|---|
| `node.{name}.status` | member to monitor | `node.Status` every `fleet.interval` (30 s): version, when the process started, each service and whether it is ready |
| `node.{name}.call.logs.page` | monitor to member | A question for a page of the log (`fleet.LogsRequest`) |
| `node.{name}.reply.{id}` | member to monitor | The page (`admin.LogPage`) |

Any other call answers 404. A member has no operation that changes
anything; a monitor that repairs things needs another way in, with its own
rules.

The log stays in the member's own log store and the monitor pulls it. A
page starts after a cursor, the ID of the last entry the monitor has read,
and answers the next cursor, which moves past entries that did not match as
well. So a link, a monitor or a member that was away costs nothing that the
log store still holds. When the store pruned entries after the cursor, the
page says `gap`. A page is at most 40 KiB and reads at most 20,000 entries;
`more` says to ask again at once.

## What a member lets out

`fleet.limit_fields = true` sends of each entry only its id, time, service,
component, level and message, and of its other fields only those named in
`fleet.fields`. The member applies it before an entry leaves, so the
monitor cannot ask for more. The message is always sent: with structured
logging a message is a constant, and a product that writes values into its
messages should move them into fields first.

## Joining

1. On the monitor, a super administrator makes a pairing token for the
   member's name (`POST /api/v1/nodes/pairing-tokens`).
2. The member's configuration names it:

   ```toml
   [fleet]
   name = "shop"
   # credentials_file = "{app.root_path}/fleet/credentials.json"
   # interval = "30s"
   # console_url = "https://shop-admin.example.com"
   # limit_fields = false
   # fields = []
   ```

3. The product's command spends the token with `fleet.Pair` (read it from
   standard input, never from an argument) and the process is restarted.

The credentials last a year. Pair again to renew them, and to move to
another monitor.

## In a product

```go
cfg, err := fleet.ReadConfig(c.V)
member, err := fleet.Load(fleet.Options{Config: cfg, Version: Version, Services: services, Logger: l,
    Application: app, ControllerURL: url, PrivateKey: key, Certificate: cert, CA: ca})
// nil without [fleet]; fleet.ErrNotPaired before pairing: log it and go on

remotes, err := member.Remotes(adminServer)        // admin server ready, controller not started
controllerConfig.LeafRemotes = append(controllerConfig.LeafRemotes, remotes...)

err = member.Start(adminServer)                    // controller ready, log store open
defer member.Close()                               // before the admin server and the controller close
```

Every method is safe on a nil `*Member`. A member that cannot link runs as
it would without one: nothing here may stop a product from starting. A
process may be a node of another hub at the same time; the member's link
binds an account of its own, `fleet-link`.
