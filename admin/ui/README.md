# admin UI

Vue 3 single-page app for the admin service: accounts, users, invitations,
service and agent identities, PKI, NATS service status, logs, store metrics,
profile, and API tokens. Built with shadcn-vue (Reka UI + Tailwind v4),
Pinia, and vue-router.

The app is served by the admin server on the same origin as its API, so
there is no CORS, no service discovery, and no separate deployment. The Go
binary embeds `dist/` when built with `-tags adminui`.

## Shared kit

Login, the session store, the admin API types, and the generic components
come from `@bboxsys/ui`, which is the sibling directory `../../ui` linked by
path (`"file:../../ui"` in package.json). Edits there show up here on the
next Vite reload; `npm run build` type-checks the kit source too.

## Develop

```
../../run.sh                       # admin server on https://localhost:8901
npm install
npm run dev                        # http://localhost:4400
```

The Vite dev server proxies `/api`, `/serviceendpoints`, and `/jwt` to a
running admin server so the SPA behaves exactly as it does embedded. The
default target is the `run.sh` test profile on port 8901; set
`ADMIN_PROXY_TARGET=https://localhost:8900` to develop against another
running admin server instead.

## Build and embed

```
npm run build                      # writes dist/
cd .. && go build -tags adminui ./cmd/admin
```

## Test

```
npm test                           # vitest; the kit has its own specs in ../../ui
```

Specs sit beside the files they cover. `src/lib/adminOperations.spec.ts`
fails when `src/lib/adminOperations.json` and `../openapi.json` do not name
the same operations.

## Layout

```
src/
  api/admin.ts        typed client for every admin route
  types/admin.ts      TypeScript transcriptions of the Go structs
  stores/session.ts   login, token, super-admin flag (persisted in localStorage)
  router.ts           routes and guards (public, by role, tenant-scoped)
  views/              one file per screen; account/ holds the account tabs
  components/         DataTable, ConfirmDialog, PageHeader, StatusBadge
  components/ui/      shadcn-vue components (generated; edit freely)
  lib/access.ts       who may use what (below)
  lib/adminOperations.json
                      the server's wrapper of every admin operation
```

Auth model: bearer tokens are NATS user JWTs from `/api/v1/login`; every
request also carries `X-Blackbox-AccountID`. `is_super_admin` means the user
is an administrator of the ADMIN account; tenant administrators are confined to their own
account by the router guard and by the server.

Who may use what is `src/lib/access.ts`: a route's `meta.needs`, the `needs`
of `WriteGate` around a control, and the table of the admin's operations
behind the API explorer all name one of its four levels.

That table is `src/lib/adminOperations.json`, written by hand from the Go
source. Every operation of `admin/openapi.json` has a line in `wrappers`
with the wrapper its route is registered with in `admin/*.go`; one
registered with `Bearer`, whose handler itself asks for an administrator or
a super administrator, also has a line in `handlers`. `npm test` fails for
an operation with no line and for a line with no operation. Whether a line
names the right wrapper is checked on the Go side:
`admin/operations_table_test.go` calls every `/api/v1` route as a viewer, a
user, an account administrator and a super administrator, and fails where
the server and the table disagree.

Around a control the server may refuse, put `WriteGate`:

```vue
<WriteGate needs="administrator">
  <Button :disabled="busy" @click="save">Save</Button>
</WriteGate>
```

It marks the buttons and menu items inside `aria-disabled`, describes them
by the reason, shows it on hover, focus and press, and holds the click. They
stay in the tab order, so do not disable them for the same reason.
`unavailable` is a reason other than who the caller is: something the server
does not do.

An account tab works on the account it was opened for, which for a super
administrator can be another's. Its calls pass `accountId` to the client,
whose `scoped()` sends `account_id` for a super administrator alone. An
action whose route ignores `account_id` would be `unavailable` there with
its reason; none is today.

Text stays off the page: no card subtitle and no help under a field. An
explanation is a tooltip, detail is in the inspector.
