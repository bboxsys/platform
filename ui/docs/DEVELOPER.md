# @bboxsys/ui Developer Reference

Everything a consuming app (or a developer working in one) needs to use
this kit. The package ships raw `.vue`/`.ts` source (`main: ./src/index.ts`,
no build step); the consuming Vite app compiles it with its own Vue,
TypeScript, and Tailwind v4 toolchain.

The kit lives in `bboxsys/platform/ui` and is published as `@bboxsys/ui`
to the public npm registry on every platform release. Consumers:
the platform's own admin SPA (`admin/ui`, by path) and every product SPA
built on the platform.

## Contents

- [Install and consumer contract](#install-and-consumer-contract)
- [Release process](#release-process)
- [Dev server helpers (@bboxsys/ui/vite)](#dev-server-helpers)
- [Theme (@bboxsys/ui/theme.css, tokens, useTheme, ThemeToggle)](#theme)
- [Session store (createSessionStore)](#session-store)
- [LoginCard](#logincard)
- [Sign-in through an identity provider (lib/signin)](#sign-in-through-an-identity-provider)
- [ServiceApiExplorer](#serviceapiexplorer)
- [Admin API types (types/admin)](#admin-api-types)
- [API token authentication (lib/apitokenAuth, ApiTokenAuthFields)](#api-token-authentication)
- [API keys (ApiKeysCard, lib/apiKeysApi, lib/apiKeys)](#api-keys)
- [Version and upgrades (VersionLabel, MovedServiceNotice, lib/buildVersion, lib/staleBuild)](#version-and-upgrades)
- [AI credentials (lib/aiCredential)](#ai-credentials)
- [HTTP client (lib/http)](#http-client)
- [useAsync and errorMessage](#useasync)
- [usePolling and usePagedList](#usepolling-and-usepagedlist)
- [Formatting helpers (lib/format)](#formatting-helpers)
- [Geo helpers (lib/geo)](#geo-helpers)
- [DataTable](#datatable)
- [ObjectTable](#objecttable)
- [Page scroll focus (focusPageScroll)](#page-scroll-focus-focuspagescroll)
- [ObjectAction / ClearableSearchInput](#objectaction--clearablesearchinput)
- [ConfirmDialog](#confirmdialog)
- [PageHeader / StatusBadge](#pageheader--statusbadge)
- [PageTabs](#pagetabs)
- [AccentSurface / MetricTile / TermList](#accentsurface--metrictile--termlist)
- [AppNotice / AppNoticeBand](#appnotice--appnoticeband)
- [ApiExplorer](#apiexplorer)
- [Assistant (createAssistantClient, AssistantChat, AssistantDrawer, AssistantMarkdown)](#assistant)
- [Text editor (@bboxsys/ui/editor: MarkdownEditor, MarkdownCompare, MarkdownView)](#text-editor)
- [Documentation site and gate (docsSite, DocsGate, openDocsSession)](#documentation-site-and-gate)
- [Vendored shadcn primitives (src/ui)](#vendored-shadcn-primitives)

## Install and consumer contract

The package is public on npm. An app installs it like any other
dependency; no `.npmrc` scope mapping and no token are needed, locally or
in CI.

```json
"dependencies": { "@bboxsys/ui": "^0.5.0" }
```

Inside the platform repository the admin SPA depends on the kit by path
(`"file:../../ui"`) and never touches the registry. Its Vite config and
tsconfig set `preserveSymlinks` (plus `resolve.dedupe` for the shared
runtimes) so the linked source resolves Vue, Pinia, and reka-ui from the
app and the kit needs no node_modules of its own. For the same reason this
package's `tsconfig.json` must stay self-contained and never `extends` a
package.

Required app-side setup:

1. Tailwind must scan the package source. In the app's main CSS, after the
   tailwind import:
   ```css
   @source "../node_modules/@bboxsys/ui/src";
   ```
   (the admin SPA points at `../../../ui/src` directly because its copy is
   a symlink.)
2. All runtime deps are peerDependencies -- the app installs them itself:
   `vue`, `pinia`, `@vueuse/core`, `@lucide/vue`, `reka-ui`, `clsx`,
   `class-variance-authority`, `tailwind-merge`, `marked`, `dompurify`,
   `echarts`, `@fontsource-variable/geist`.
   `@fontsource-variable/geist` ships the Geist face that `theme.css` (and
   `starlight.css`) import; npm installs it as a peer, and an app lists it
   beside the others. `marked`, `dompurify` and `echarts` (since 0.19.0) are
   resolved at type-check time by the assistant components but loaded only
   when a reply is rendered or a chart drawn, so an app that never opens
   the assistant ships none of them.
3. The app imports the kit's theme stylesheet after the shadcn base:
   ```css
   @import "@bboxsys/ui/theme.css";
   ```
   It defines every shared CSS variable the components style themselves
   with (`--background`, `--primary`, `--border`, `--popover`, ...), the
   brand, status and chart tokens, the Tailwind color utilities over them,
   the `dark` variant and both themes. See [Theme](#theme).
4. Import ONLY from the package root: `import { DataTable } from '@bboxsys/ui'`.
   The exceptions are `@bboxsys/ui/editor` (the [text editor](#text-editor),
   whose CodeMirror and Mermaid only an app that uses it installs) and the
   non-TypeScript entry points: `@bboxsys/ui/vite` (dev server helpers),
   `@bboxsys/ui/theme.css` and the `@bboxsys/ui/brands/*.css` presets.

## Release process

The kit is released with the platform Go module, under the same version:

1. Merge to platform `main`.
2. Tag `v<version>` and push the tag. `.github/workflows/release.yml`
   typechecks and tests the kit, sets its package version from the tag, and
   runs `npm publish` to npm with the `NPM_TOKEN` repository secret.
3. In each consumer, bump `@bboxsys/ui` in package.json, run
   `npm install`, and build.

What a consumer changes from 0.22 to 0.39.0 is in the platform's
[upgrade guide](../../docs/UPGRADING.md).

`version` in `ui/package.json` is informational between releases; the tag
is authoritative. Keep changes backward compatible within a minor line.

## Dev server helpers

`@bboxsys/ui/vite` is the kit's second entry point, imported from an app's
`vite.config.ts`. It is plain ESM JavaScript (Node loads the config, not the
bundler) with types in `src/vite/devProxy.d.mts`.

```ts
import { devEndpoints, devProxy } from '@bboxsys/ui/vite'

const devServer = { fallback: 'https://localhost:8880', env: 'MYAPP_UI_SERVER', project: 'myapp' }

export default defineConfig({
  plugins: [vue(), devEndpoints(devServer)],
  server: { proxy: devProxy(['/serviceendpoints'], devServer) },
})
```

`devProxy(paths, opts)` returns a `server.proxy` map pointing each path
prefix at the resolved target, with `secure: false` for self-signed dev
certificates. `devProxyTarget(opts)` returns just the URL. The target is
`ADMIN_PROXY_TARGET_DEV`, then `opts.env` if the app names its own variable,
then `opts.fallback`.

`devEndpoints(opts)` is a serve-only plugin that answers `/serviceendpoints/`
from the dev server instead of proxying it: it fetches the real map from the
same target and applies overrides on top. This is the only way to change
where a SPA signs in without editing server config, because the proxy target
and the URLs published *inside* the map are different things -- a SPA reads
`login_service` from the map, so moving the proxy alone changes nothing.

```
BBOX_DEV_ENDPOINTS=https://localhost:9900 npm run dev
BBOX_DEV_ENDPOINTS=login_service=https://localhost:9900,aws_service=http://localhost:9910 npm run dev
```

`watchLinkedKit(opts)` is a serve-only plugin for an app that depends on
the kit by path (`file:../../ui`, as the admin SPA does, or a consumer's
local link). The kit is then a symlink under `node_modules`, which Vite's
watcher ignores and does not follow, so without the plugin a running dev
server keeps serving the kit as it was at startup: a new export fails to
import and a lazy route that needs it silently does not load. The plugin
watches the link's real `src`; on a change it stamps the module and every
importer up to the entry with a new timestamp and reloads the page. The
stamp matters: Vite serves `node_modules` files under a `?v=` version with
an immutable cache header, so without a new URL the browser would keep the
old module even after a reload. It is a no-op for an installed release.

```ts
plugins: [vue(), devEndpoints(devServer), watchLinkedKit()]
```

A bare URL is shorthand for `login_service` + `admin_service`. Unlisted
kinds keep the URL the server published. With `project` set the plugin also
reads `~/.config/{project}-test/dev-endpoints.json`
(`{"login_service": "..."}`); the environment variable wins over the file.
With neither configured the plugin stands aside and the route is proxied
untouched. Overrides in effect are printed at startup.

Those helpers are dev-only: `devProxy` feeds `server.proxy`, and
`devEndpoints` and `watchLinkedKit` set `apply: 'serve'`. Nothing reaches
a production build, and the SPA's runtime code is identical either way.

`brandTokens(source?)` is the one build-time plugin. A product whose brand
is not a kit preset keeps it in `src/brand.css` (see Branding an app); the
plugin reads that file at build time, keeps only the custom property
declarations of its `:root` and `.dark` blocks (comments, `@import`s, font
faces and `url()` values are left behind, since they would resolve against
the wrong origin elsewhere), and writes them to `brand-tokens.css` beside
`index.html` in `dist/`. The product already embeds `dist/`, so the admin
console it hosts reads its brand from there through `admin.HostBranding`
with no second copy in Go. The build fails, naming the path, when the file
is missing or sets no brand.

```ts
import { brandTokens, devEndpoints, devProxy } from '@bboxsys/ui/vite'

plugins: [vue(), tailwindcss(), devEndpoints(devServer), brandTokens()]
```

`extractBrandTokens(css)`, `starlightBrandCSS(css)` (the same tokens
mapped onto Starlight's two themes, used by `docsSite({ brand })`) and
`readBrandTokens(file, root?)` are exported for tests and tooling.

## Theme

The kit owns the palette. `src/theme/theme.css` is the single definition of
every shared color, published as `@bboxsys/ui/theme.css`, and `src/theme/`
holds the code that reads it. An app's own `style.css` shrinks to the
tailwind and shadcn imports, the `@source` line, the theme import, and
whatever tokens are that product's alone. The theme imports the Geist face
from `@fontsource-variable/geist` (`--font-sans: 'Geist Variable'`), so no
font host is asked at run time; an app adds no font import and no
`--font-sans` override.

```css
@import "tailwindcss";
@import "tw-animate-css";
@source "../node_modules/@bboxsys/ui/src";
@import "shadcn-vue/tailwind.css";
@import "@bboxsys/ui/theme.css";
```

The stylesheet carries the `dark` custom variant, the `:root` (light) and
`.dark` token sets, a `@theme inline` block that turns every token into a
Tailwind utility (`bg-brand`, `text-status-warn-text`, `border-sidebar-border`,
`bg-chart-3`), the base layer (`border-border`, body background and font),
and the renderer hook every app had pasted: `.themed-tooltip` for echarts.
Tailwind v4 processes `@theme` and
`@custom-variant` from an imported package stylesheet, so nothing about the
import is special.

### Tiers

A color speaks for exactly one of these; if a color could mean two things it
means nothing.

| Tier | Tokens | Says | Themed |
| --- | --- | --- | --- |
| Brand | `--brand`, `--brand-highlight`, `--brand-hue` | what a thing is, how things group, what is interactive | yes |
| Status | `--status-good` / `-warn` / `-bad` (+ `-text`) | what state a thing is in | fills no, text yes |
| Series | `--chart-1` .. `--chart-7` | which entity a mark belongs to | fills only |

`--primary`, `--ring`, `--sidebar-primary` and the accent washes are derived
from `--brand`, so the brand drives the chrome. The status FILLS are identical
in both themes because a permit/deny reading has to stay green/amber/red and
must not shift when a brand palette does; the `-text` variants are themed
because the fills are too light to read on a light surface. Status color
never carries meaning alone: ship it with a label, an icon or a number.

### Branding an app

Every surface, border and muted text is tinted toward `--brand-hue` at chroma
under 0.02 (below the point where a hue is nameable), so cards and sidebars
sit under the brand rather than beside it. An app picks its brand by importing
a preset after the theme; the chrome, the utilities and the canvas bridge all
follow:

```css
@import "@bboxsys/ui/theme.css";
@import "@bboxsys/ui/brands/orange.css";
```

| Preset | Brand | Highlight |
| --- | --- | --- |
| `brands/blue.css` (the default) | azure blue | cyan |
| `brands/orange.css` | orange | blue |

The platform admin console imports no preset: it is one build served by every
host, so it takes its brand from the host's `GET /branding/` bootstrap
(`branding_brand` names a preset, `branding_css` carries a non-preset token
block) and applies it at runtime, setting `data-brand` on `<html>`. The canvas
bridge treats that attribute like the `dark` class and re-resolves its tokens.

Both carry the identity of the app's earlier Angular Material theme (azure
plus cyan tertiary, orange plus blue tertiary). A preset sets only the five
brand tokens for both themes -- `--brand-hue`, `--brand`, `--brand-foreground`,
`--brand-highlight`, `--brand-highlight-ink` -- and a test asserts every preset
sets all of them. An app whose brand is not a preset writes the same block
itself (a product's own brand lives in that product, not here), and may go further and
override chrome tokens such as `--background` or `--muted-foreground` below the
import when the brand prescribes them.

Write that block once, in `src/brand.css`, and import it from the app's
stylesheet after the theme. The brand then reaches the two surfaces the app
does not build itself from the same file: `brandTokens()` (Dev server
helpers) copies its token blocks into `dist/brand-tokens.css` for the
admin console the app embeds, which the Go host hands over with
`admin.HostBranding{Name, LogoSVG, UI: app.UIFS()}.Metadata()`, and
`docsSite({ brand: '../app/src/brand.css' })` maps them onto the
documentation site's themes. Only `:root` and `.dark` custom properties
travel; font faces and the `@theme inline` block stay with the SPA.

```css
/* src/style.css */
@import "tailwindcss";
@import "@bboxsys/ui/theme.css";
@import "./brand.css";

/* src/brand.css */
:root {
  --brand-hue: 150;
  --brand: oklch(0.55 0.17 var(--brand-hue));
  --brand-highlight: oklch(0.78 0.15 90);
  --brand-highlight-ink: oklch(0.5 0.12 90);
}
.dark {
  --brand: oklch(0.65 0.16 var(--brand-hue));
  --brand-highlight-ink: oklch(0.82 0.12 90);
}
```

Keep every override in oklch, hex or rgb(): the canvas bridge parses those
three forms and passes anything else through as text.

The typeface is the app's: the `@import url()` that loads it must be the first
rule of the app's stylesheet, and the app then names it in its own
`@theme inline { --font-sans: ...; --font-heading: ...; }` block after the
theme import (the kit's default is Geist). `--font-heading` is what the kit's
card, dialog and sheet titles use.

Tokens a product adds for itself (entity identity colors for a graph, the
chrome of a custom diagram) go in the app's own `:root` / `.dark` blocks with a
second `@theme inline` block if they need utilities. They layer over the kit;
nothing in the kit needs to know about them.

### Canvas bridge (`token`, `palette`, `themeEpoch`)

DOM elements read the tokens through utilities or `var()`. echarts, cytoscape
and pixi paint into a bitmap and need a concrete color string, so the kit
resolves tokens for them:

```ts
import { palette, themeEpoch, token } from '@bboxsys/ui'

const stylesheet = () => [
  { selector: 'node', style: { 'background-color': token('--entity-service') } },
  { selector: 'edge.denied', style: { 'line-color': palette.value.bad } },
]
watch(themeEpoch, () => cy.style(stylesheet()))
```

`token(name, fallback?)` returns the resolved value of a custom property as a
hex string (`--` optional), or the fallback when the property is undefined --
which is the case in unit tests and on a first server-rendered paint.
Resolved values are cached per `<html>` class list, so a theme switch can
never serve a stale color regardless of watcher order. `palette` is a computed
with the common set (brand, status, series, ink, muted, grid, axis, surfaces)
that recomputes when `themeEpoch` bumps; watch `themeEpoch` from anything that
builds a chart or graph stylesheet. `colorToHex` and `oklchToHex` are exported
for tests and for code that receives a color from elsewhere.

A computed custom property is not the text written in the stylesheet: an
engine may return `oklch(55.3% .247 262)` for `oklch(0.553 0.247 262)`. The
bridge parses both, plus hex and `rgb()`.

### Chart helpers (`chartTheme`, `STATUS`, utilization bands)

`chartTheme()` returns `{ series, ink, muted, grid, axis, surface }` from the
tokens; the parameter older call sites pass is ignored. `baseTimeChartOption(t)`
is the shared axis/grid/tooltip scaffolding for a compact time-series chart
(its tooltip uses `.themed-tooltip`). `STATUS.good` / `.warning` /
`.critical` are the status fills. `utilizationBand(percent)` is `normal`
below 70, `warning` to 90, `critical` from 90 -- three bands, not four,
because two adjacent warning steps fall under the color-separation floor --
with `UTILIZATION_BAND_LABELS` and `utilizationColor(percent)` for a meter.
The series order is a CVD-safety mechanism: assign slots in the fixed order by
entity, never cycled or re-ranked.

### Tone maps (`TONE_DOT`, `TONE_TEXT`, `TONE_NOTICE`, `RAIL`)

`Tone` is `'default' | 'muted' | 'good' | 'warn' | 'bad'`. The maps resolve a
tone to utility classes over the status tokens -- a dot fill, text, and a
tinted notice (border, wash, text) -- so a dot, a banner and a chart series
read the same green. Use them instead of raw Tailwind palette classes
(`bg-emerald-500`, `text-amber-700 dark:text-amber-300`), which duplicate the
tokens by hand and cannot follow a theme change. `RAIL` / `RAIL_ICON` are the
left rail and wash for a metric tile, keyed by `Rail = 'brand' | 'highlight' |
Tone`: an app assigns the two brand rails to its own domains and a status tone
takes over whenever the tile carries a real reading. `RAIL_METER` is the fill
of a tile's meter at the same key. `ACCENT_SURFACE` is the frame and top rail
of an accent surface, keyed by `AccentTone = 'brand' | 'highlight' | 'chart-3'
| 'chart-5'`. `MetricTile`, `AccentSurface` and `AppNotice` are the components
over these maps; reach for the maps only where a component does not fit.

### Mode (`useTheme`, `ThemeToggle`)

```ts
const { mode, isDark, toggle } = useTheme()
mode.value = 'system'   // 'light' | 'dark' | 'system'
```

`useTheme()` is one shared state for the app: the persisted mode, the resolved
`isDark`, and `toggle()`. It writes the `dark` class on `<html>`, which is what
the stylesheet and the `dark:` variant key on, and stores the choice under
`vueuse-color-scheme` -- the key vueuse's `useDark` uses, so an app moving from
`useDark` keeps every user's saved preference, and a component still calling
`useDark()` stays in step through storage. Setting `isDark` to what the system
already shows returns the mode to `system` rather than pinning it.
`<ThemeToggle />` is the header's ghost icon button (sun/moon) over that state;
use it rather than re-creating the button per app.

## Session store

```ts
import { createSessionStore } from '@bboxsys/ui'

export const useSessionStore = createSessionStore({
  storageKey: 'myapp.session',              // required, unique per app
  serverName: 'myapp',                       // used in the "is the X server running?" error
  // adminBase: () => import.meta.env.VITE_ADMIN_URL || '',  // admin console only
})
```

`createSessionStore` returns a Pinia `defineStore` (id `session` unless
`id` is passed). Without `adminBase` the store fetches `/serviceendpoints/`
from its own origin and logs in at `<login_service>/api/v1/login`; with
`adminBase` it uses `<adminBase>/serviceendpoints/` and
`<adminBase>/api/v1/login` (an empty base means same-origin, as in the
embedded admin SPA).

State and getters: `session` (the persisted `StoredSession` or null),
`endpoints`, `user`, `accountId`, `isSuperAdmin`, `isTenantAdmin`,
`canAdminister`, `isViewer`, `canWrite`, `isAuthenticated`, `movedServices`
(the services this page cannot reach until it is loaded again, below), `auth` (a
`RequestAuth` for `request()`). `isViewer` is the server's rule for a
read-only user (the `viewer` role and neither `user` nor
`administrator`), from the roles of the sign-in; `canWrite` is a signed-in
user who is not one. A console hides or disables what writes with it. The
server refuses a viewer's writes whatever the console shows (403 `read
only`), by the role on record at the request.

The roles in the session are those of the sign-in: no route of the admin
answers a caller's own current ones. A write refused as a viewer's (403 with
exactly `{"result": "error", "message": "read only"}`) does say them, so on
one the store sets the roles to `viewer` and `isSuperAdmin` to false, and
the controls that write go at once. It counts only for the token the session
holds now, and from `request()`, `requestText()`, the assistant's stream and
the API explorer; an app that sends the bearer with a `fetch` of its own is
not heard. A role gained is seen at the next sign-in.

`refreshUser()` reads the signed-in user's own record as it is now (`GET
/api/v1/users/me`, platform v0.54.0) and takes its roles and its super
administrator flag over: call it once per page load and when the page
comes back into view, so a role given or taken since the sign-in shows
without a new one. It resolves false and changes nothing against an older
server. The theme saved on the record is applied only when it changed
there, never over one picked on the page since. Between two refreshes, a write refused as a viewer's (403 `read
only`) makes the session a viewer's at once.

With `several: true` the store keeps the sign-ins of several accounts in this
browser (`<storageKey>.signedin` in `localStorage`), one of them in use, for a
user of two accounts who goes from one to the other:

| Member | What it does |
|---|---|
| `otherSignIns` | the sessions beside the one in use, the oldest first |
| `switchTo(session, home = '/')` | puts one in use and loads the page anew at `home`, so nothing one account has read is left for the next. False, with the sign-in forgotten, when its token has run out: show the login card |
| `signOut(home = '/')` | signs out of the one in use and goes on with another whose token is good. False when there is none: show the login card |
| `signOutOfAll()` | signs out of every one |

`logout()` ends the session in use alone and changes to no other: it is what a
handler of a 401 calls. Signing in while a session is there (`login`, `adopt`)
adds one and puts it in use; load the page anew after it, as `switchTo` does. A
tab that is open on one account leaves the record alone once another tab has
changed to a second. `signInOf(session)` names a sign-in
(`accountId|userId`), for what an app keeps for each.

`SignInMenuItems` is the account menu of it, inside the app's own
`DropdownMenuContent`: the other accounts, "Add another account", the app's
items (default slot), "Sign out" and, with several, "Sign out of all accounts".
It takes `session` and `home`, and emits `add` (show the login card, beside the
session in use) and `signedOut` (nobody is signed in any more):

```vue
<DropdownMenuContent>
  <SignInMenuItems :session="session" @add="addAccount" @signed-out="router.push('/login')">
    <DropdownMenuItem as-child><a :href="profileUrl">Profile</a></DropdownMenuItem>
  </SignInMenuItems>
</DropdownMenuContent>
```

`authFor(kind)` answers the credentials for a request to the service of an
endpoint kind, and every request to a service goes through it:

```ts
const auth = await session.authFor('library_service')
await request(`${session.endpoint('library_service')}/api/v1/books`, { auth })
```

Ask for the credentials first and for the address after: the first call of a
page reads the endpoint map, and the service may have another address in it
than in the one saved with the session.

They are the session's own (`auth`), unless the endpoint map gives the
service an `audience`: then it is a process apart, and is sent a token made
for it alone (`POST service-tokens`, platform v0.69.0), kept in memory and
made again at half of its life. `auth` itself is for the admin server. A 401
to such a token ends no session: `request` asks for another once and sends
the request again, and only the admin server's own 401 signs out. The first
call waits for the endpoint map of this page load. `authForURL(url)` is the
same for a caller that has an address.

A service may move into a process of its own while a page is open. So the
store reads the map again when the page comes back into view and every five
minutes, as `VersionLabel` does for the version, and `authFor` and
`authForURL` wait for such a read, five seconds at most: the next request
after it carries a token made for the service. A request that comes before
either (on the way back into view, or after the machine slept) reads the map
itself, and waits for one read more when the one on its way began before the
page went out of view. There is nothing to call. A read that fails, or that
answers an empty map, leaves the map as it is, and the first request 15
seconds later or after asks again. `endpoints` changes only when the map does, so no view is drawn
again for a read that says the same. Between two reads of a page that stays in
view the map can be up to five minutes old; a service that refuses the
session's own token by then is sent one made for it at once.

The browser holds a page to the origins its Content-Security-Policy named when
it was loaded. A service that moved to another origin (scheme, host or port)
is reached after the page is loaded again, whatever the map says. The store
holds each map it reads against the first one of the page load, and
`movedServices` lists the kinds that have an https or wss origin which that
one did not name and which is not the page's own, a service that is new
included; it is empty again when they are back. The first map can be from after
the move: its read failed at the page load, or the browser opened the page from
its own store, as it does with a tab it brings back. So a kind counts too once
the browser has refused the page its origin (`securitypolicyviolation`). The
map of a sign-in is not looked at, since another server may answer it. A console offers the reload with
[`MovedServiceNotice`](#version-and-upgrades), and calls
`bootstrapEndpoints()` once when its shell is mounted, so that the first map is
that of the page load.

The session's own token goes to a service only when a map of this page load
(read, or answered with a sign-in) gives its address without an `audience`.
While the map cannot be read, both read it again, twice within about a second,
and then reject with an `Error` a view can show; the next call tries again.
Three things go on meanwhile: the server the token was made by, the page's own
origin, and a service that has an `audience` in the map saved with the
session, which is sent a token made for it. A kind the map does not have
rejects too, and so does an address of nobody's where any service has an
`audience`; where none has, such an address (a service an app lists itself in
`ServiceApiExplorer`) is sent the session's own.

Actions: `endpoint(kind)` (URL or ''), `loginBase()`, `bootstrapEndpoints()`
(the first read of a page load), `login(email, password)`, `adopt(loginResponse)` (for
OAuth callbacks and invitation acceptance), `logout()`, `patchUser(patch)`,
`applyTheme()` (applies `user.theme_preference` through `useDark`),
`signOutEverywhere()`, `changePassword(current, next)`.

`signOutEverywhere()` POSTs `users/me/revoke-sessions` to the base the
session came from, with its bearer, then calls `logout()`. On a failure it
throws and keeps the session. `changePassword(current, next)` PUTs
`users/me/password` and calls `logout()` after a 200, because the admin
ends every session of the user on a change, this one included. The app
then shows its login card. The stored user never holds an identity seed or
a stored token: `adopt` drops both from any answer, and loading a session
saved by an older kit removes them and writes it back. The session's own
token is `StoredSession.token`.

The session persists under `storageKey` in localStorage and is restored on
load. Register `setUnauthorizedHandler` in `main.ts` to call `logout()` and
route to `/login` when a bearer request returns 401.

## LoginCard

```vue
<LoginCard
  :session="session"
  title="My App"
  description="Sign in to your fishing log"
  :logo="logoUrl"            // or <template #logo>...</template>
  :oauth-enabled="oauthEnabled"
  oauth-label="Continue with Google"
  @success="router.replace(redirect)"
  @oauth="startGoogleFlow"
/>
```

Props: `session` (the store instance, required), `title` (required),
`description`, `logo` (image URL), `logoAlt`, `oauthEnabled` (default
false), `oauthLabel`. Slots: `logo` (replaces the image), default (rendered
below the form, e.g. an app-level error line). Emits: `success` after
`session.login` resolves, `oauth` when the OAuth button is clicked.

The card calls `session.bootstrapEndpoints()` on mount, trims the email,
maps 401 to "Email or password is incorrect.". A 429 (the sign-in limit)
and a 403 (a locked account) say how long to wait, read from
`Retry-After`. Without that header, a 403 keeps the locked-account message
that sends the user to an administrator. It shows `session.endpoint('login_service')` under the form,
and `MovedServiceNotice` above it when a service moved.

## Sign-in through an identity provider

Sign-in through Google or an OIDC connection is `lib/signin.ts`.
`googleAuthorize(base, body?)` and `oidcAuthorize(base, slug, body?)`
POST `/api/v1/oauth/google/authorize` and `/api/v1/oidc/{slug}/authorize`
with `{invite_token?, return_to?}` and answer `{url}`. An invitation token
goes in the body, never in a URL. `beginSignIn(res, nonce?)` accepts only
an absolute http(s) address, records in sessionStorage
(`SIGN_IN_STATE_KEY`) that this tab started a sign-in (the address's
`state`, the nonce of an OIDC `return_to`, and the time; the record lasts
`SIGN_IN_TTL_MS`, 15 minutes), and returns the address to navigate to.
Google returns to the app's OAuth callback page with `code` and `state`;
compare `state` with `pendingSignIn()`. An OIDC sign-in sends `return_to`
as `signInReturnTo('/oauth/callback', newSignInNonce())` and passes the
same nonce to `beginSignIn`; the connection returns to `return_to` with
`#session=` (unpadded base64url JSON of a `LoginResponse`) or
`#oidc_error=`. The callback page calls `takeSignInFragment(location.hash,
location.search)`: it ends the pending sign-in and takes a `#session=`
only when the query's `signin` matches the pending nonce
(`readSignInFragment(hash)` is the parse alone). Anything else is "not
started here", and an `#oidc_error=`'s text is never shown: a link can
carry any fragment. A button that starts an OIDC connection's sign-in is
labelled `ssoLabel(cfg)` from `GET /api/v1/oidc/config`: "Continue with
single sign-on to {account_name} ({issuer_host})", so the page says whose
sign-in a link starts.

A product console gets all of this from two pieces. `<LoginCard sso>`
offers single sign-on for the connection the page's address names
(`/login?sso={slug}`), else the one this browser last signed in through
(`rememberSSO`, key `SSO_SLUG_KEY`): a button labelled `SSO_BUTTON_LABEL`
("Single sign-on") whose tooltip is `ssoLabel(cfg)`, which starts the
sign-in with `startSSO(base, slug, callbackPath)`. `<SignInCallback
:session @success @back>` is the page it returns to, mounted by the app at
`SSO_CALLBACK_PATH` (`/oauth/callback`, or LoginCard's `ssoCallbackPath`)
on a public route: it takes the session with `takeSignInFragment` and
adopts it.

```ts
{ path: '/oauth/callback', component: () => import('@/views/SignInCallbackView.vue'), meta: { public: true } }
```

The sign-in returns to a path on the origin of the connection's redirect
URI. A console served apart from the admin therefore has its deployment
forward `/api/v1/oidc/` on the console's origin to the admin server, and
the connection's redirect URI is
`https://{console}/api/v1/oidc/{slug}/callback`. One connection returns to
one origin: with the redirect URI on the product console, the admin
console's own `/login?sso=` link no longer completes.

## ServiceApiExplorer

```vue
<ServiceApiExplorer :session="session" primary="blackbox_service" />
```

Lists every HTTP(S)/WS(S) endpoint in `session.endpoints` except the kinds
in `exclude` (default `login_service`, `controller_service`), converts
ws(s) URLs to http(s), points each at `/api/v1/openapi.json`, sorts
`primary` first, prepends `include`, and renders `ApiExplorer` with the
session's bearer token and account id as auth headers. The admin SPA passes
`include` with its same-origin service and adds `admin_service` to `exclude`.
`readOnly` is passed through to `ApiExplorer` (default false), and so is
`mayRun`, which defaults to `sessionOperationRule(session)`: a viewer runs
the operations that read, everyone else all of them.

## Admin API types

`src/types/admin.ts` exports the wire types of the platform admin server
(`User`, `Account`, `Invitation`, `ServiceEndpoint`, `LoginResponse`,
`PKIStatus`, `LogEntry`, `StoreMetricsEntry`, NATS monitoring shapes, ...)
and the `ROLES` / `API_TOKEN_TYPES` / `API_TOKEN_SCOPES` constants. Import
them from the package root. They are transcribed from Go; keep them in step
with the server.

`UserBase` (users, services, agents) has no `seed` or `token`. A
credentials file comes only from `POST users/me/credentials` or
`POST services/{id}/credentials`. `Operator` mirrors `GET /api/v1/admin`.
`PublicInvitation` (the `invitations/lookup` answer) has no token.
`LogEntry` carries the collector's `account`, `sender` and `truncated`.
Usage records, heartbeats and instances carry `sender`.

From 0.40.0: `AIUsageGroupBy` adds `operation`, `provider` and `sender`;
`AIUsageGroup` carries `values` (each field asked, "" when a record has
none), `first_at` and `last_at`; `AIUsageRunsPage` carries `more`;
`AIUsage` carries `thinking_tokens` (part of `output_tokens`) and
`AIUsageRecord` `estimated`. `GatewayPrices` adds `web_search` and
`us_factor`, `GatewayAlias` `unpriced` and `fallback_policy`, and
`GatewaySpend.budget_source` may be `static`. `OIDCPublicConfig` is `GET
/api/v1/oidc/config`; `SignInAuthorizeRequest` and
`SignInAuthorizeResponse` are the bodies of the two authorize routes.

### Usage summary helpers

`usageGroupParam(group)` builds the summary's `group` parameter (one
field or up to 8, each once). `foldUsageGroups(groups, field)` turns a
read grouped by several fields into the rows of one field, sorted as the
admin sorts them. `sumUsageGroups(groups)` is the whole.
`addUsageTotals`, `emptyUsageTotals` and `emptyUsage` are the parts.
`notional_micros` of the totals, the list price of a subscription's
tokens, is summed apart from `usage.cost_micros`: show it in a column of
its own and never add the two.

`IdentityName` (with `IdentityKind`) is one entry of `GET
/api/v1/identity-names`: what a stored identity (a user's store id or a
public key) stands for, with `name`, `account_id` and `account_name`
absent when unknown.

Agent pairing and secrets (`docs/AGENT_PAIRING_AND_SECRETS.md`):
`SecretView` (with `SecretVersion` and `SecretGrant`; names of keys, never
values), `SecretInput` (the body of `PUT /api/v1/secrets/{name}`; `values`
writes a new version), `SecretAuditRecord`, `PairingToken`,
`PairingTokenInput` and `PairingTokenCreated` (the one answer with
`token`), `ManagedAgentState`, `AgentTransport`, and the checks
`SECRET_KEY_PATTERN`, `SECRET_MAX_KEYS`, `SECRET_MAX_VALUE_BYTES` and
`DNS_LABEL_PATTERN`. `Agent` and `GatewayGrant` carry an optional
`managed_by`: such a record is read-only in a console.

`APIToken` is the server's response shape (`APITokenView` in Go): it has
`scope`, `metadata`, and `has_token`, and no `token` field, because the
stored secret is never returned. Send `APITokenInput` on create and a
`Partial<APITokenInput>` on update; an absent or empty `token` keeps the
stored secret.

The AI assistant's wire types are here too: `AIStatus` (`enabled`,
`model` and `embedding` as `AICredentialRef | null`, `tools`,
`mcp_servers`, `allow_writes`), `AISession` / `AISessionSummary` /
`AISessionInput`, `AIMessage` with `AIToolCall` and `AIToolResult`,
`AIUsage`, `AIEvent` / `AIEventType` (the SSE frames of
`POST /api/v1/ai/sessions/{id}/messages`), `AIDocument`, and
`AISearchResult`. They mirror `ai/message.go`, `ai/session.go`,
`ai/service.go`, and `admin/ai.go` in Go.

## API token authentication

A stored API token authenticates either with the bearer itself
(`authMode: 'static'`) or with durable OIDC inputs the backend mints
short-lived bearers from (`client_credentials`, `password`,
`refresh_token`; `admin.APITokenResolver` in Go). `src/lib/apitokenAuth.ts`
is the browser side of that contract, and `ApiTokenAuthFields` is the form
section, so a product credential page adds only its own fields (name,
scope, endpoint, resource association) around them. The whole contract,
backend included, is in the platform's `docs/OIDC_API_TOKENS.md`.

```ts
// Read: the settings the server shows (no secrets).
readAPITokenAuth(token: APIToken): APITokenAuth
// Form state: every setting plus blank secrets.
emptyAPITokenAuthForm(overrides?: Partial<APITokenAuthForm>): APITokenAuthForm
apiTokenAuthForm(auth: APITokenAuth): APITokenAuthForm      // editing a stored token
// Validate before writing; previous is the stored auth when editing, else null.
validateAPITokenAuth(form: APITokenAuthForm, previous: APITokenAuth | null): string | null
// Write: sets id (the client ID), merges the oidc_* tags into metadata, and
// sets token only when a secret was entered (so a blank edit keeps the stored one).
withAPITokenAuth(body: Partial<APITokenInput>, auth: APITokenAuthInput): Partial<APITokenInput>
// Pieces, for callers that assemble the body themselves.
apiTokenAuthTags(auth): Record<string, string>
apiTokenAuthSecret(auth): string | undefined
hasOIDCSecret(auth): boolean
normalizeIssuer(url): string
API_TOKEN_AUTH_MODE_LABELS, OIDC_TOKEN_FIELD_LABELS, OIDC_CLIENT_AUTH_METHOD_LABELS
```

Wire shape (must match `admin/apitoken_oidc.go`): mode in the
`oidc_auth_mode` tag; issuer, scopes, username, token field, client auth
method, and the provider-only TLS opt-out in `oidc_*` tags; client ID in
`id`; client secret, password, and refresh token together as
`{"version":1,...}` in `token`. Entering any OIDC secret replaces the whole
set, which is why `validateAPITokenAuth` insists on the others the mode
needs.

```vue
<ApiTokenAuthFields
  v-model="form.auth"          // APITokenAuthForm
  :editing="!!editing"         // secrets optional, placeholders say "keep stored"
  audience="Example Cloud"     // "Token sent to Example Cloud"; default "the API"
  :modes="['static', 'client_credentials']"  // default: all four
  id-prefix="credential"       // element ids; default "apitoken-auth"
/>
```

The component renders the mode select, the bearer field for `static`, and
otherwise the issuer, client ID and secret, the password or refresh-token
fields for those grants (with a legacy notice on the password grant),
scopes, token field, token endpoint authentication, and the provider TLS
checkbox. It does not validate; call `validateAPITokenAuth` on submit.

`secretDestinationChanges(stored, input)` (`src/lib/apitokenDestination.ts`)
names the fields of a stored credential's destination that an update would
move: `id`, `metadata.resource_type`, `metadata.endpoint`,
`metadata.tags.ai_provider` and each `metadata.tags.oidc_*`. The admin
refuses such an update without the secret (400 with `fields`), so a form
makes the secret required while the list is not empty. A form built on
`ApiTokenAuthFields` passes `editing` as `isEdit && !moves.length` to the
same end.

## API keys

The platform's API keys (its `docs/DEVELOPER.md`, "API keys"): a long-lived
bearer for one identity, so a program can call the API without a sign-in.
Not the API tokens above, which are credentials for other systems.
`ApiKeysCard` lists, makes and revokes them; a console mounts it on its
profile page and does not build its own.

```vue
<!-- The signed-in user's own keys -->
<ApiKeysCard :session="session" />

<!-- A service's (administrators); accountId for a super administrator -->
<ApiKeysCard :session="session" :owner="{ kind: 'service', id: service.id, accountId }" />

<!-- Every key of the account: list and revoke, no create -->
<ApiKeysCard :session="session" :owner="{ kind: 'account', accountId }" title="Account API keys" />
```

| Prop | Type | Default |
|---|---|---|
| `session` | `SessionStore` | required -- the bearer, and the server it came from |
| `owner` | `APIKeyOwner` | `{ kind: 'me' }` -- or `{ kind: 'service', id, accountId? }`, `{ kind: 'account', accountId? }`. The list is read again when what it names changes |
| `base` | string | the session's `loginService`, else `loginBase()`; `''` is same-origin |
| `title` | string | 'API keys' |
| `identityLabel` | `(key: APIKeyView) => string` | the stored id without its account -- names the identity in the account's list; an empty answer falls back to the default |
| `maxHeight` | string | '24rem' -- as `ObjectTable` |
| `defaultReadOnly` | boolean | `false` -- a new key starts as read-only, and the user can switch it off; for a console whose keys should read unless someone decides otherwise |

Emits `created: [key: APIKeyView]` (without the secret) and `revoked: [keys:
APIKeyView[]]`, for an app's toast; the card reads its list again by itself.
Exposes `reload()`. Failures show in the card: a list in the table's error,
a create in its dialog, a revocation in the confirmation.

- **The secret** is in the component's state while the dialog that made it
  is open, and nowhere else: never in an event, a store, the browser's
  storage, a log or the URL. Closing the dialog, a change of owner and
  leaving the page drop it. A click outside does not close the dialog while
  it shows a secret, nor does anything while a create is in flight.
- **The keyboard** follows the dialog: to the secret once it is made, all of
  it selected and described by the warning that it is shown once; to the
  first field that is wrong; back to the name after a refusal. The copy
  button keeps its name and "Copied" is said in a live region.
- **Revoking** is `ObjectTable`'s delete: select, then type what is deleted.
- **Services.** Where the host named services
  (`AdminServer.SetAPIKeyServices`), the dialog offers them, with the
  proposed one chosen; none chosen is every service. They are read when the
  dialog opens, and no key is made until they are known. The list has a
  Services column once a key names one.
- **A viewer** may make keys of its own; they read only, so the switch is on
  and cannot be turned off.
- The service and account forms need an administrator. The card does not
  hide itself: show it where `session.canAdminister`.

`createAPIKeysClient({ base, auth })` (`src/lib/apiKeysApi.ts`) is the
client behind it, for a view of its own:

```ts
mine(): Promise<APIKeyView[]>
services(): Promise<APIKeyServices> // none from a server without the route
createMine(input: APIKeyInput): Promise<APIKeyCreated>
ofAccount(opts?: { accountId?: string }): Promise<APIKeyView[]>
ofService(serviceId, opts?): Promise<APIKeyView[]>
createForService(serviceId, input, opts?): Promise<APIKeyCreated>
remove(id): Promise<APIKeyDeleted>     // deleted: false for an unknown key
```

The rules are `src/lib/apiKeys.ts`: `validateAPIKeyName` (1 to
`API_KEY_MAX_NAME`, 64, printable characters) and `validateAPIKeyDays`
(empty, or a whole number from 0 to `API_KEY_MAX_DAYS`, 3650; empty and 0
are no expiry), each the problem or null; `emptyAPIKeyForm` and
`apiKeyInput` for the form and its request body; `apiKeyExpiry(key, now?)`
(`never`, `active`, `soon` within `API_KEY_SOON_DAYS`, 14, or `expired`,
with a tone, a label and the day) and `apiKeyAccess(key)`. The wire types
are `APIKeyView`, `APIKeyInput`, `APIKeyCreated` and `APIKeyDeleted`.

## Version and upgrades

A console is embedded in its product's binary, and loads each page's code
on the first visit. Two things follow after an upgrade, for a tab that was
left open: it still runs the old console, and the files of pages it has
not visited yet are gone from the server, so a click on one of them does
nothing. The kit has one piece for each.

**`VersionLabel`** shows the release the tab was loaded from, with its
commit and build time as the tooltip. It reads `GET /api/v1/version` of the
page's own origin (platform `server.VersionHandler`; the admin server
answers it once its host called `SetBuild`) at mount, when the page comes
back into view and every five minutes. The first answer is the tab's own
version; a later one that names another release turns the label into a
button, "Reload for vX.Y.Z" with a dot, which reloads the page. It renders
nothing until the server has answered and nothing against a server without
the route. Nothing reloads by itself for a version alone.

```vue
<!-- in the sidebar's footer, hidden when the sidebar is icons only -->
<div class="px-2 group-data-[collapsible=icon]:hidden"><VersionLabel /></div>
```

| Prop | Type | Default |
|---|---|---|
| `base` | string | `''` -- the server to ask; the page's own origin |

In development the console's Vite server must pass the route on: add
`'/api/v1/version'` to `devProxy` unless `/api` is proxied whole.

**`recoverFromStaleBuild(router)`** is called once where the console makes
its router. When a navigation fails because a page file could not be
loaded (the words of Chrome, Firefox and Safari, and Vite's own preload
error), it loads the address that was asked for from the server, which
answers the console it embeds now. It does so at most once a minute per
address (`RELOAD_AGAIN_AFTER_MS`), so a file missing from the new build
too, or a server that is down, is not a loop, and never when session
storage cannot remember that it did. An error of the page's own code is
left alone.

```ts
export const router = createRouter({ history: createWebHistory(), routes })
recoverFromStaleBuild(router)
```

**`MovedServiceNotice`** offers the reload when a service moved to another host
or port while the page was open: the browser refuses the page every request to
the new address until it is loaded again. It is an `AppNotice` with a Reload
button, there while the session store's `movedServices` names a service, whose
kinds are its tooltip. Nothing reloads by itself. `LoginCard` has it already.

```vue
<!-- in the shell, beside its AppNoticeBand -->
<AppNoticeBand />
<MovedServiceNotice :session="session" />
```

| Prop | Type | Default |
|---|---|---|
| `session` | the store, or anything with `movedServices` | required |
| `inline` | boolean | `false` -- in place, for a page without a band |

The pure parts are exported for a console that wants its own wiring:
`runningVersion(base)`, `versionWatch(read)`, `useRunningVersion(base)`,
`sameRelease`, `versionDetail`, `VERSION_PATH`, `VERSION_CHECK_MS`;
`onRouterError(err, fullPath, deps)`, `isFailedPageLoad(err)`.

## AI credentials

`src/lib/aiCredential.ts` is the browser half of the AI credential
contract; the Go half is `ai/credential.go` in the platform (the same
split as `apitokenAuth` and `admin/apitoken_oidc.go`). A model, embedding,
rerank, or MCP server credential is an ordinary API token whose
`metadata.resource_type` is `ai_model`, `ai_embedding`, `ai_rerank`, or
`mcp_server`, whose `metadata.endpoint` is the base URL, and whose tags
carry the provider and model. A fifth type, `ai_upstream`, is the API key of
a model gateway upstream; it carries no provider or model, and its endpoint
is only a note for the reader. The platform's `docs/AI.md` has the whole contract.

```ts
// Names, mirrored from Go
AI_RESOURCE_TYPE_MODEL | _EMBEDDING | _RERANK | _MCP_SERVER | _UPSTREAM
AI_PROVIDER_TAG, AI_MODEL_TAG, AI_EFFORT_TAG, AI_MAX_OUTPUT_TAG, AI_CONTEXT_WINDOW_TAG,
AI_EMBEDDING_DIMENSIONS_TAG, MCP_TRUST_READ_ONLY_TAG, AI_TAGS
AI_PROVIDER_ANTHROPIC | _OPENAI_COMPAT | _VOYAGE | _OLLAMA, AI_PROVIDER_LABELS
AI_MODEL_PROVIDERS        // ['anthropic', 'ollama', 'openai_compat']
AI_EMBEDDING_PROVIDERS    // ['voyage', 'openai_compat', 'ollama']
AI_RERANK_PROVIDERS       // ['openai_compat']: the Cohere and Jina /rerank shape
AI_EFFORTS
AI_CREDENTIAL_USES, AI_CREDENTIAL_USE_LABELS   // 'general' plus the five resource types
// Form state and helpers
emptyAICredentialForm(overrides?): AICredentialForm   // {use, provider, model, effort, endpoint, trustReadOnly}
readAICredential(token: APIToken): AICredentialForm
withAICredential(body, form)       // sets resource_type and endpoint, writes the ai_* tags;
                                   // 'general' strips them and leaves other tags alone
validateAICredential(form): string | null   // rejects a model provider not in AI_MODEL_PROVIDERS;
                                            // a reranker needs an endpoint and a model
aiCredentialLabel(token): string | null   // "AI model: claude-opus-5-5", null for a general token
```

Presets for forms: `AI_PROVIDER_DEFAULT_ENDPOINTS` (the documented public
base URL per provider, matching the Go defaults, none for `openai_compat`),
`DEFAULT_CLAUDE_MODEL` and `CLAUDE_MODELS`, `claudeCredentialForm()` (a
form prefilled for a new Claude key), and `isClaudeCredential(token)`.

The admin Credentials page uses these on per-kind tabs; a product page
does the same and combines them with `withAPITokenAuth` when the
credential also authenticates with OIDC. `AI_MODEL_PROVIDERS` lists the
providers that have a chat model provider in Go (`anthropic`, `ollama` and
`openai_compat`), and `validateAICredential` rejects any other for a model
credential ("... is not supported for chat models yet"); `voyage` is an
embedding provider only. For an MCP server, `trustReadOnly` (a checkbox,
"Trust the server's read-only hints", on the admin Credentials page) writes
`MCP_TRUST_READ_ONLY_TAG` (`mcp_trust_read_only`) as `'true'`; without it
the assistant treats every tool of that server as a write. Offer it only
for a server the operator controls.

## HTTP client

`src/lib/http.ts`:

```ts
const outstanding: Ref<number>
class HttpError extends Error { status: number; body: string; headers?: Headers; get json(): unknown; get retryAfter(): number | undefined }
interface RequestAuth {
  token?: string; accountId?: string; basic?: { email: string; password: string }
  bound?: boolean                              // token is good at the one service it is sent to
  renew?: () => Promise<RequestAuth | null>    // others, after the service refused these; asked once
}
interface RequestOptions extends RequestInit {
  auth?: RequestAuth
  json?: unknown
  query?: Record<string, string | number | boolean | undefined>
}
function withQuery(url: string, query?: RequestOptions['query']): string
async function request<T>(url: string, opts?: RequestOptions): Promise<T>
function retryAfterSeconds(value: string | null, now?: number): number | undefined
interface TextResponse { text: string; headers: Headers }
async function requestText(url: string, opts?: RequestOptions): Promise<TextResponse>
```

- `auth.token` -> `Authorization: Bearer` plus `X-Blackbox-AccountID` when
  `accountId` is set (the platform auth contract); `auth.basic` ->
  `Authorization: Basic` (used only by login).
- `json` sets the body and Content-Type. `query` skips undefined
  only; an empty string is sent as `k=`.
- Non-2xx throws `HttpError(status, bodyText, message, headers)`; empty
  body resolves to `undefined as T`. Only a bearer 401 calls the
  unauthorized handler, and not one to a token made for a service
  (`bound`); a 429 or 403 never does.
- `requestText` is `request` for an answer that is not JSON, such as a
  credentials file. `attachmentFilename(contentDisposition, fallback)` and
  `saveText(text, filename)` (`src/lib/download.ts`) save it under the name
  the answer gives. Nothing keeps the content.
- Every call increments/decrements `outstanding`; the app shell renders THE
  ONE global progress bar from it -- components must not add their own
  HTTP loading bars.

## useAsync

`src/composables/useAsync.ts`:

```ts
function errorMessage(e: unknown): string
function useAsync<T>(fetcher: () => Promise<T>, initial: T): {
  data: Ref<T>; loading: Ref<boolean>; error: Ref<string>; run: () => Promise<T | undefined>
}
```

- A viewer's refused write (403 with the message `read only`) reads
  `Your account is read-only.`, wherever `errorMessage` is shown.
- `errorMessage` prefers an HttpError body's `.error`/`.message`, then
  friendly 401/403/404 text, then the body, then `Request failed (<status>)`.
  Note it is exported from useAsync.ts, not http.ts.
- `useAsync` uses shallowRef data and a generation counter (latest run
  wins); `run()` resolves `undefined` on failure instead of rejecting and
  stores the message in `error`.

## usePolling and usePagedList

```ts
function usePolling(fn: () => void, intervalMs = 10000, immediate = true): {
  active: Ref<boolean>; pause: () => void; resume: () => void
}
function usePagedList<T>(
  fetchPage: (limit: number, offset: number) => Promise<T[]>,
  fetchCount: () => Promise<number>,
  pageSize = 200,
): {
  rows: Ref<T[]>; total: Ref<number>; loading: Ref<boolean>; error: Ref<string>
  loaded: ComputedRef<number>; hasMore: ComputedRef<boolean>
  reload: () => Promise<void>; loadMore: () => Promise<void>
}
```

- `usePolling` calls `fn` on an interval, pauses while the tab is hidden,
  and calls it once on the way back. It does not call `fn` at start; a view
  loads in `onMounted` and polls after. The interval stops with the
  component. Use it instead of `setInterval` in a component.
- `usePagedList` is server-side "load more": `reload()` fetches the count and
  the first page, `loadMore()` appends the next. Errors land in `error` as
  `errorMessage` text.

## Formatting helpers

`src/lib/format.ts` -- display is imperial by default (matches the Go geo
package):

```ts
isZeroTime(iso?)            // true for empty or Go zero time 0001-01-01...
fmtInt(n)                   // en-US grouping
fmtFeet(meters)             // meters -> "x.x ft"
fmtMiles(miles)             // "x.xx mi"
fmtTempF(celsius)           // "x.x F"
fmtLatLon(v)                // 5 decimals
fmtPct(n)                   // "x.x%"
fmtDate(iso?)  fmtDateTime  // medium date + short time; '' for zero/invalid
fmtDay(iso?)                // medium date only
fmtRelative(iso?)           // "5 minutes ago" style; >30d falls back to fmtDay
fmtBytes(n)                 // B/KB/MB/GB/TB
shortKey(key, n = 8)        // "first8...last4" for long keys
shortUserId(id)             // "{accountID}:{email}" -> email
```

## Geo helpers

`src/lib/geo.ts`: `haversineMiles(lat1, lon1, lat2, lon2)` and
`pathMiles(points: { lat?: number; lon?: number }[])` (skips incomplete
points). `cn(...)` from `lib/utils` is the usual twMerge(clsx(...)).

## DataTable

Generic client-side table with search, 3-state sort, loading skeletons,
error alert, and empty states. This is the table itself; a list a reader acts
on goes through [ObjectTable](#objecttable), which puts the standard toolbar
over it. The search box is a `ClearableSearchInput`.

```ts
interface Column<T> {
  key: string
  label: string
  class?: string
  sortable?: boolean
  value?: (row: T) => string | number | undefined   // used for search, sort, and default cell text
  title?: string   // the header's tooltip
}
```

Props:

| Prop | Type | Default |
|---|---|---|
| `columns` | `Column<T>[]` | required |
| `rows` | `T[]` | required |
| `rowKey` | `(row: T) => string` | required |
| `loading` | boolean | false |
| `error` | string | '' |
| `emptyText` | string | 'Nothing here yet.' |
| `searchable` | boolean | true |
| `searchPlaceholder` | string | 'Filter...' |
| `clickable` | boolean | false -- adds the pointer cursor and enables the `rowClick` emit |
| `rowClass` | `string \| (row: T) => string` | '' -- extra classes on each data row (e.g. `align-top` for multi-line cells) |
| `expandable` | `(row: T) => boolean` | every row, when the `expanded` slot is given |
| `expandTitle` | `(row: T, expanded: boolean) => string` | 'Expand row' / 'Collapse row' |
| `stickyHeader` | boolean | true -- the header row stays in view while the rows scroll inside the table |
| `maxHeight` | CSS length or `'available'` | `'available'` -- the table's height limit when `stickyHeader` is on: the space left below it in the viewport or the nearest bounded scroll parent; any CSS length (`18rem`, `calc(100dvh - 15rem)`) is used as is. A shorter table is unaffected |
| `batchSize` | number | 100 -- infinite scroll: rows are drawn a batch at a time as the reader nears the end; 0 draws all |
| `hasMore` | boolean | false -- the view loads pages from the server and has more; reaching the end emits `loadMore` |

Emits:
- `rowClick: [row: T]` (fires only when `clickable` is true), from a click
  on the row or from Enter or Space while the row has keyboard focus.
- `expand: [row: T, expanded: boolean]` when a caret is toggled; use it to
  load the detail lazily.
- `loadMore: []` when the reader reaches the end of the loaded rows while
  `hasMore` is true. It fires once per change of `rows` and never while
  `loading`; the view appends the next page to `rows`.

Slots:
- `#toolbar` -- extra controls beside the search input.
- `#cell-<key>` -- scoped `{ row, value }` per-column override
  (e.g. `#cell-name`, `#cell-modTime`).
- `#head-<key>` -- scoped `{ column }`; replaces a header cell's content
  (the label and sort arrows). The cell keeps its sort click. In a
  `sortable` column the slot renders inside the header's sort button, so
  give it no button, link or input of its own.
- `#actions` -- scoped `{ row }`; adds a trailing column whose cell has
  `@click.stop`, so action buttons do not trigger `rowClick`.
- `#expanded` -- scoped `{ row }`; giving it adds a leading caret column, and
  a toggled row renders the slot in a full-width row directly beneath it.
  `expandable` limits the caret to rows that have something to show (a row
  it refuses keeps the empty cell, so the columns stay aligned). Expansion
  state is keyed by `rowKey`, survives a refresh that replaces the row
  objects, and is dropped for rows that disappear. The caret cell stops
  propagation, so it never triggers `rowClick`.

The header is fixed by default. A header cell cannot stay in view while the
whole page scrolls past a table, so with `stickyHeader` the rows scroll
inside one container (both axes) limited to `maxHeight`, and the header
cells stick to its top.

**Available height.** The default `maxHeight`, `'available'`, measures the
space between the table's top and the bottom of the viewport (the visual
viewport when there is one), lowered to the bottom of any ancestor that
scrolls or is itself height-bounded (`overflow-y` auto, scroll, hidden or
clip with overflowing content or a `max-height`), less that ancestor's
bottom padding. The result, minus a 16 px gap, is the container's
`max-height`, never below 160 px so a table that starts near the bottom of a
short dialog stays usable. It is a maximum: a short table shrinks to its
rows. The measurement runs when the table mounts, when the window or visual
viewport resizes, and when the table or any ancestor changes size (one
ResizeObserver, measured on the next animation frame so observers cannot
feed back on themselves); ancestor scroll offsets are added back so
scrolling the page does not change the height. The app still owns the
layout that establishes the space: its toolbar, notices, the flex chain
(`min-h-0 flex-1 overflow-auto` on the content root) and panel boundaries.
Two tables sharing one panel, or a table in a form section, pass an explicit
`max-height` (`18rem`) because the measurement cannot know how the space
should be divided; `:sticky-header="false"` lets a table grow with the page.

**Infinite scroll.** Every table scrolls infinitely. Client-side lists are
drawn `batchSize` rows at a time: a sentinel after the last drawn row is
watched with an IntersectionObserver on the scroll container, and nearing
it draws the next batch (a new filter or sort starts over from the first
batch; `batchSize` 0 draws every row at once). Batching bounds the initial
render, not the DOM: scrolling to the end eventually draws every supplied
row. It is not virtualization, and a bounded DOM window for very large live
lists would be a separate feature.

**Server-paged lists.** The component renders the rows it is given and asks
for more; the view owns fetching, cursors, deduplication and what happens
when the query changes. Set `hasMore` while the server has rows beyond
`rows`; once every supplied row is drawn and the sentinel comes into view
the table emits `loadMore`, and the view appends the next page to `rows`.
The request is latched: `loadMore` is not emitted while `loading` is true,
and after one emit not again until the `rows` reference changes (append by
replacing the array, not by pushing into it, or the next page is never
asked for; a failed fetch re-arms by assigning `rows` again). Keep rows
keyed by an id and drop duplicates on append, because an offset shifts when
new rows arrive at the top (the admin Logs page does this, and its Follow
switch prepends new entries without dropping loaded ones). Local filtering,
sorting and select-all cover the supplied rows, drawn or not, and cannot
cover records the server has not sent; global search, ordering, totals or a
true select-all need their own server contract. Do not add Previous / Next
pagers to new tables.

**Keyboard.** A `clickable` row is in the tab order (`tabindex="0"`, with a
focus ring) and Enter or Space on the row itself activates it. Keys pressed
in a button, link or checkbox inside the row reach that control only, and
Space scrolls the page as usual anywhere a row is not activated.

A `sortable` header is a native `<button type="button">` inside its `<th>`
(`data-slot="sort-button"`, with a focus ring): Tab reaches it, Enter and
Space step the sort as a click does, and a click anywhere in the cell still
sorts. The `<th>` carries `aria-sort`: `ascending`, `descending`, or `none`
while the table is not sorted by that column. A column that is not `sortable`
has neither the button nor `aria-sort`.

```vue
<DataTable :columns="columns" :rows="policies" :row-key="r => r.name"
           :expandable="r => r.rules.length > 1" clickable @row-click="open">
  <template #expanded="{ row }"><RuleList :rules="row.rules" /></template>
</DataTable>
```

## ObjectTable

The standard table of every app: a `DataTable` under one toolbar. Use it for
any list of things a reader selects, inspects, edits or deletes; use a bare
`DataTable` only for a read-only listing that needs no toolbar of its own.

The toolbar has a fixed order, so a table reads the same in every view of
every app:

| Left | Right |
|---|---|
| the filter, then `#filters` and `#toolbar` | the count, inspect / edit / delete for the selection, `#selection-actions`, then `#toolbar-actions` (refresh, create) |

Select-all is not in the toolbar: it heads the checkbox column in the
table's header row, lined up with the row checkboxes, and stays in view with
the sticky header. It selects every row that passes the filter, across
pages; its state is indeterminate when some are selected.

Rows are acted on through the SELECTION rather than a button per row, so one
row and forty are deleted the same way. A delete is confirmed by typing what
is being deleted: the row's label for one row, `DELETE <n>` for several.
Deletion runs a row at a time and continues past a failure; the rows that
failed stay in the dialog with their messages and can be retried, and the
rows that succeeded are not repeated. When the dialog closes on an empty
selection the focus goes to the toolbar, since the delete button is off.

It takes every `DataTable` prop, plus:

| Prop | Type | Default |
|---|---|---|
| `selectable` | boolean | true -- the checkbox column, with select-all in its header |
| `stickyHeader`, `maxHeight` | | as `DataTable`: on, `'available'` |
| `batchSize`, `hasMore` | | as `DataTable`; `loadMore` is forwarded. The filter, the count and the selection cover every supplied row, not only the drawn batch |
| `pageSize` | number | deprecated since 0.18.0 -- read as a fallback batch size; there is no pager |
| `inspect` | boolean | true -- whether `clickable` also adds the inspect action; off for a table whose row click does something other than open the row |
| `selectionScope` | string | none -- when it changes the selection is dropped and a deletion in flight stops before its next row |
| `rowLabel` | `(row: T) => string` | the row's `name`, then `key`, then `rowKey` |
| `rowDescription` | `(row: T) => string` | the row key, when it differs from the label |
| `rowSearchText` | `(row: T) => string` | none -- text to match beyond the columns |
| `fuzzySearch` | boolean | false -- also match a term's characters in order, not adjacent |
| `edit` | `(row: T) => unknown` | none -- giving it adds the edit action |
| `remove` | `(row: T) => Promise<unknown>` | none -- giving it adds the delete action and the confirmation |
| `canEdit` / `canRemove` | `(row: T) => boolean` | every row -- one refused row disables the action for the selection |
| `deleteDescription` | string | 'This action cannot be undone.' |
| `noun` / `nounPlural` | string | 'object' / `noun + 's'` -- what a row is called in labels and the confirmation |
| `accent` | `AccentTone` | none -- frames the table as an accent surface |

The filter matches every whitespace-separated term somewhere in the row, in
any column, so `prod web` finds the row whose zone is prod and whose name is
web. `clickable` adds the inspect action for the one selected row as well as
the row click; both emit `rowClick`.

Emits: `rowClick`, `expand`, `loadMore` (as `DataTable`),
`selectionChange: [rows: T[]]`, and `removed: [rows: T[]]` after a deletion
that removed at least one row.

**Breaking change in 0.18.0.** The Previous / Next pager and the
`displayRows` prop are gone: pass the whole row set as `rows` and let the
table draw it in batches (`batchSize`), or set `hasMore` and append pages on
`loadMore` for a server-paged list. `pageSize` is read as a batch size for
callers that still pass it. The default height of both tables changed from
`70vh` to the measured available space, which changes the layout of pages
that relied on the fixed fraction; pass an explicit `max-height` where the
old value was right.

Slots: `#cell-<key>`, `#actions` and `#expanded` are forwarded to the
`DataTable`. `#filters` and `#toolbar` sit beside the filter;
`#toolbar-actions` (scoped `{ selected, busy }`) and `#selection-actions`
(scoped `{ row }`, rendered while exactly one row is selected) sit on the
right.

The component knows nothing about routing, sessions or toasts, and that is
deliberate. An app that wants the selection cleared on navigation or on an
account change folds those into `selectionScope`, and reports a deletion from
`removed`:

```vue
<ObjectTable
  :columns="columns" :rows="routes" :row-key="r => r.id"
  noun="route" clickable
  :selection-scope="`${route.fullPath}|${session.accountId}`"
  :remove="r => api.remove(r.id)"
  @removed="rows => { toast.success(`Deleted ${rows.length}`); reload() }"
  @row-click="open"
>
  <template #toolbar-actions>
    <ObjectAction action="refresh" :loading="loading" @click="reload" />
    <ObjectAction action="create" label="New route" @click="create" />
  </template>
</ObjectTable>
```

An app with its own table vocabulary (accents named by color, a toast on
every deletion) wraps `ObjectTable` once and forwards the slots,
rather than restating the scope and the toast in every view.

`lib/objectTable` holds the rules behind it -- `objectLabel`,
`selectedVisibleRows`, `retainedSelection`, `removeObjects` -- for a view
that runs the same selection or deletion without the table.

## Page scroll focus (focusPageScroll)

After a reader clicks inside a table (a checkbox, a sortable header), the
keyboard belongs to the table's scroll container, and the arrow keys and
Space no longer scroll the page around it. `focusPageScroll` is a click
handler that gives the keyboard back to the page: after an unmodified
left click on background content it focuses the nearest overflowing scroll
region above the click (falling back to the nearest scrollable ancestor,
then to the element it is attached to) with `preventScroll`, adding a
temporary `tabindex="-1"` that is removed again on blur unless the element
had one of its own.

It is opt-in and never installed by importing the kit or mounting a table.
An app attaches it once to its content root:

```vue
<script setup lang="ts">
import { focusPageScroll } from '@bboxsys/ui'
</script>
<main class="min-h-0 flex-1 overflow-auto" @click="focusPageScroll">
  <RouterView />
</main>
```

It does nothing when the click was already handled (`defaultPrevented`),
carries a modifier key, lands on a control or inside one (links, buttons,
form fields, labels, summaries, media, canvas and SVG, contenteditable, the
Monaco and CodeMirror editors, elements with an interactive ARIA role, and
anything with a non-negative `tabindex` other than a tab panel, region or
document), lands inside a table (the kit's tables carry
`data-slot="table-container"`), lands in a dialog, while a modal is open, or
while text is selected. A custom widget that manages its own focus opts out
with `data-scroll-focus="preserve"` on its root.

## ObjectAction / ClearableSearchInput

The toolbar's parts, for a view that lays out a toolbar without a table.

- `ObjectAction`: props `{ action, label?, disabled?, loading? }`, emits
  `click`. `action` is `'create' | 'inspect' | 'edit' | 'delete' |
  'refresh'` and fixes the icon and the treatment: create is the one filled
  button, delete the one red mark, refresh spins while `loading`. `label` is
  the tooltip, the title and the accessible name. A page-level refresh or
  create button is an `ObjectAction` too, not a text button.
- `ClearableSearchInput`: `v-model` string, props `{ placeholder?,
  ariaLabel?, clearLabel?, disabled?, class?, inputClass? }`. The clear
  button appears once there is text and returns focus to the field. Other
  attributes fall through to the input. `DataTable` and `ObjectTable` use it
  for their own filter.

## ConfirmDialog

```vue
<ConfirmDialog
  v-model:open="confirmOpen"
  title="Delete thing?"
  description="This cannot be undone."
  confirm-text="Delete"
  destructive
  :action="doDelete"       // () => Promise<unknown>
  @done="..."               // after success (dialog closes itself)
  @error="m => toast.error(m)"  // errorMessage(e); dialog stays open
/>
```

While the action runs the confirm button shows "Working" and is disabled.
Cancel stays enabled, so a request that hangs cannot hold the dialog open.

## PageHeader / StatusBadge

- `PageHeader`: props `{ title, description? }`, default slot renders
  right-aligned actions.
- `StatusBadge`: prop `{ status: string }`; tones: emerald for
  valid/accepted/active/healthy/complete, amber for
  pending/expiring/warn/waiting/started, red for
  expired/revoked/locked/error/fatal/cancelled, neutral otherwise.

## PageTabs

The standard tab bar for every app: flat, left-aligned tabs on a bottom
border, the active tab underlined in the brand color (`border-primary`,
which every brand preset maps to `--brand`). Use it for any row of tabs
that switches a page's content; do not hand-roll a tab bar or use the
shadcn pill-style `Tabs` for page sections.

- Props `{ tabs: PageTab[], modelValue?: string, label?: string }`.
  `PageTab` is `{ label, value?, to?, count?, disabled? }`.
- **Value tabs** (`value` on each tab, `v-model` on the bar) switch content
  inside one page. They render as a `role="tablist"` of buttons with
  `aria-selected`, and the arrow keys move between enabled tabs. Keep the
  selection in the route query when it should survive a reload (the admin
  Credentials page uses `?tab=`).
- **Route tabs** (`to` on each tab) link to child routes. The active tab is
  the link the router marks `aria-current="page"`. The kit does not depend
  on vue-router: it uses the app's registered `RouterLink`, or a plain
  anchor in an app without one. A bar does not mix the two kinds.
- `count` shows a small number after the label when it is positive.
- The `actions` slot sits at the right end of the bar.
- Spacing comes from the caller: pass `class="px-6"` for a full-width bar
  under a `PageHeader`, or put the bar inside the page's padded container.

```vue
<PageTabs v-model="tab" :tabs="[{ value: 'tokens', label: 'API tokens' }, { value: 'claude', label: 'Claude', count: 1 }]" />
<PageTabs :tabs="[{ to: '/accounts/a/users', label: 'Users' }, { to: '/accounts/a/agents', label: 'Agents' }]" class="px-6" />
```

## AccentSurface / MetricTile / TermList

- `AccentSurface`: props `{ tone?: AccentTone, as?: string, interactive?:
  boolean }`; a framed surface with a top rail and a wash at one accent.
  `AccentTone` is `'brand' | 'highlight' | 'chart-3' | 'chart-5'` -- named by
  the token, not by a color, because the same token is blue under one brand
  and orange under another. `as` sets the element (default `section`),
  `interactive` adds the hover lift for a surface that is a link or a button.
  The classes are `ACCENT_SURFACE` in `theme/tone.ts`.
- `MetricTile`: props `{ label, value?, caption?, icon?, rail?, meter?, dot?,
  to?, clickable? }`, emits `click`. A label, a headline number, and either a
  caption or a 0-100 `meter` colored by the rail (`RAIL_METER`). `rail` is a
  `Rail` (default `brand`); `dot` puts a status dot beside the value for a
  reading that is a state. `to` makes the tile a link -- the app's registered
  `RouterLink` when it has one, a plain anchor otherwise, so the kit needs no
  router -- and `clickable` makes it a button that emits `click`.
- `TermList`: props `{ terms: string[], limit?: number, empty?: string,
  mono?: boolean }`; a capped row of badges for a table cell, with a `+n`
  badge whose title carries the rest. Scoped slots `#term="{ term }"` and
  `#overflow="{ terms }"` replace a term badge or the overflow badge (a
  link per term, a tone per state); without them the default badges render.

## AppNotice / AppNoticeBand

A page-level notice for an OPERATIONAL condition: something is wrong with the
data on screen or the reach behind it. Explanation belongs in help, not here.

An app mounts `<AppNoticeBand />` once, under its top toolbar and above the
page. A view raises `<AppNotice tone="warn">...</AppNotice>` anywhere in its
template and it teleports into the band, so notices always appear in one
place and leave with the view that raised them.

- `AppNoticeBand`: prop `{ id?: string }`, default `app-notices`.
- `AppNotice`: props `{ tone?: Tone, icon?: Component, to?: string, inline?:
  boolean }`. `tone` defaults to `warn` and picks the mark and the
  `TONE_NOTICE` classes; `to` is the band's selector; `inline` renders the
  notice where it is written, for a surface with no band above it.

## ApiExplorer

Self-contained OpenAPI 3 explorer page with try-it.

```ts
interface ApiService {
  name: string     // display name, e.g. "blackbox_service"
  baseUrl: string  // '' for same-origin
  specUrl: string  // the service's openapi.json URL
}
```

Props: `services: ApiService[]`, `authHeaders?: (url: string) => Record<string, string> | Promise<Record<string, string>>`,
`readOnly?: boolean`, `mayRun?: OperationRule`.
Pass `authHeaders` as a FUNCTION so each request re-reads the current
token; it is given the address the request goes to, for `authForURL`. The wrapper must give it bounded height (`h-full min-h-0`) -- it
scrolls internally. A typical mount
derives `services` from the session endpoint map and returns
`Authorization: Bearer` + `X-Blackbox-AccountID` from `authHeaders`;
a simpler app mounts it with a single same-origin service and no auth.

Every bboxsys service serves its spec at `GET /api/v1/openapi.json`
(unauthenticated).

A call goes to the first `servers` entry of the operation, else of its path
item, else of the document, else the service's `baseUrl`; a relative server
URL resolves against `specUrl` (itself resolved against the page). So one
document that spans several services, each path carrying its service's
server, is browsed and run as one list (`serverFor` in `openapi.ts`). The
address shown above an operation is the one called. The service picker is
hidden when `services` has one entry.

With `readOnly`, only `GET` and `HEAD` run, and not an operation the
document marks `x-ai-read-only: false` (a `GET` with side effects); any
other operation is shown with its parameters and body, and its button is
off (`runnable` in `openapi.ts`).

`mayRun` says which operations the signed-in caller may run. One it may not
is muted and has a lock in the list, its button is off, and the reason
stands beside the button and in the tooltip; nothing is sent. Without it
every operation runs, and `readOnly` holds whatever it answers. A button
that is off is `aria-disabled` and described by the reason, never natively
`disabled`: it keeps its place in the tab order, so the reason is found with
the keyboard. Test for `aria-disabled`, not for `disabled`.

```ts
interface ApiOperation { service: string; method: string; path: string; op: Operation }
type OperationRule = (operation: ApiOperation) => boolean | string  // true, or why not
function sessionOperationRule(session: { readonly canWrite: boolean }): OperationRule
```

`service` is the `ApiService.name` the operation is listed under, `method`
is in capitals and `path` is the template. `false` refuses with a general
reason. The rule is asked while rendering, so one that reads the session
follows it.

`sessionOperationRule` is the rule a session alone gives (the default of
`ServiceApiExplorer`): with `canWrite` everything runs; without it `GET`,
`HEAD` and `OPTIONS`, and any operation the document marks `x-ai-read-only:
true`. A `GET` marked `false` still runs, since the server takes it from a
viewer; the mark keeps it from the assistant and from `readOnly`. A host
that knows more of a service's rules answers for that service itself and
leaves the rest to the default, as the admin console does:

```ts
const ofSession = sessionOperationRule(session)
const mayRun: OperationRule = o =>
  o.service === 'admin_service' && o.path.startsWith('/api/v1/pki')
    ? session.isSuperAdmin || 'Needs a super administrator'
    : ofSession(o)
```

The rule is for the reader; the server decides at each request.

Selecting another operation clears the last answer, its error and the
running state; an answer that arrives after another operation was selected
is dropped.

The result badge and the documented responses show the standard reason
phrase beside each status code (`200 OK`, `412 Precondition Failed`), from
`httpStatusText(code)`, which the kit exports for an app that renders status
codes of its own; it returns `''` for any key that is not a status it
knows, including inherited object keys. A documented
description that merely repeats the phrase is not shown twice.

## Assistant

The AI assistant conversation (platform `docs/AI.md`, sections 12, 13 and
17), for the admin console's Assistant page and for any SPA that wants
the assistant beside its own views. The backend is the admin server's:
the admin's own assistant at `/api/v1/ai`, every other (a product's
service assistants and `all`, the coordinator) relayed at
`/api/v1/ai/services/{id}`. Everything acts as the signed-in user; the
browser holds no model key.

```ts
import { createAssistantClient, ADMIN_ASSISTANT, ALL_ASSISTANT } from '@bboxsys/ui'

const client = createAssistantClient({
  base: () => session.endpoint('admin_service'),  // '' in the admin console
  auth: () => session.auth,
})
const services = await client.services()   // [{id, name}]: admin, the services, all
const api = client.for('kubernetes')       // status, sessions.{list,create,get,update,rename,remove}, sendMessage
```

`services()` answers the admin alone when the server has no gateway (404).
`status().models` lists every model credential the caller may name (in
gateway mode the gateway's aliases), the default first.
`sessions.update(id, {title?, credential?})` (`AISessionUpdate`) patches a
session: a credential switches its model from the next message on and is
answered with the session; 409 while a run is in progress or when the
credential is of another provider kind than a session with messages (a
session with none takes the new kind), 404 for an unknown credential, and
a server older than the switch refuses it.
`rename(id, title)` is `update` with a title alone.
A session may carry a `ref` (at most 200 characters) tying it to
something of the app's, a note for example: `sessions.create({ref})`
sets it, `sessions.list({ref})` lists only the sessions with it
(`?ref=`), and `sessions.update(id, {ref})` moves a session to another.
`sendMessage(id, content, onEvent, signal, {context}?)` streams the run's events
(`AIEvent`) with the kit's own SSE parser (`sseParser`, exported), since
`request` waits for the whole body; aborting the signal ends the run.
`context` (at most 256 KiB) is given to the model before the prompt and
kept with the message; the transcript shows `content` alone.

`AssistantChat` is the conversation with ONE assistant: the sessions, the
transcript of the open one (tool calls and results collapsed inline),
the streamed run, token usage, the model picker and the composer.

The model picker sits in the footer, right of the token usage, whenever
`status().models` has more than one entry (with one, the footer shows
the model as plain text). Each option is the model id, with the
credential name beside it only when the two differ (a vault credential;
a gateway alias is its own name). When the list holds both the model
gateway's aliases (provider `gateway`) and vault credentials, they sit
under the headings Gateway and Credentials, the default's group first
(`modelGroups` and `modelOptionLabel` in `src/lib/assistantModels.ts`). Before
a session exists it sets the credential the next session is created on,
kept in local storage per assistant (`MODEL_STORAGE_PREFIX` plus the
`AssistantApi`'s service), so a new conversation starts on the model chosen
last after a reload too, and one no longer offered falls back to the
server's default;
with a session open it calls `sessions.update(id, {credential})` and
shows the session's credential as the server answered it. A model whose
`kind` (the provider kind a session on it records) differs from the
open session's provider, once that session has messages, cannot continue
it: the picker asks to start a new session on it instead
(`needsNewSession`), and the old one stays in the list. An empty session
switches in place, whatever the kind. A session
whose credential the status does not list (made before the picker, or on
a credential since removed) shows as a disabled entry of its own. The
picker is disabled during a run, while a session loads and while a switch
is in flight; a refused switch goes to `error` and the picker returns to
the session's model.

Props: `api: AssistantApi` (bound to one assistant; key the component by
the assistant id so a switch remounts it and no reply can land in another
store), `layout: 'page' | 'panel'` (`page` lists sessions in a sidebar,
`panel` keeps them in a dropdown above the transcript), `serviceLabel`
(names the assistant in the composer). `v-model:busy` is true while
anything is in flight, for the host to disable its assistant picker.
Emits `error(message)` for the host's toasts. Slot `#unconfigured`
replaces the notice shown when the caller has no model credential (the
console links its Credentials page there). The host gives it bounded
height (`h-full min-h-0`); the transcript scrolls inside.

A conversation tied to one thing of the app's: `sessionRef` makes the
chat hold the one session with that ref. It lists `?ref=` on mount and
whenever the ref changes (a run of the old ref is stopped), opens the
newest match, and with none creates the session at the first message
with the ref and `sessionTitle`. It shows no session list, new, rename or
delete control; the model picker, transcript and composer stay.
`context: () => string` is read at each send and goes as the message's
context when not empty. `toolCall(call)` hands the host each tool call
of a live run, once, as it arrives (never one of a stored session), for
a tool the host carries out itself; `session(id)` names the session
opened or created (also exposed as `sessionId`), so the host can move it
to another ref later. All are off by default.

`AssistantDrawer` is the assistant as a right-side drawer over the
current page: a header with a picker for which assistant answers and
`AssistantChat` in its panel layout, keyed by the choice.

Props: `client: AssistantClient`, `services: AssistantService[]` (what
`client.services()` returned), `v-model:open`, `v-model:service` (the id
in use; the host sets the default, normally the assistant of the module
on screen, and may follow the module as the route changes), `title`,
`description`, and `beside` (stand beside the page instead of over it: no
dimmed layer, the page keeps its clicks, keys and scrolling, and a click on
it does not close the drawer; for a page the conversation is about, such as
a map; the drawer is at most `ASSISTANT_DRAWER_WIDTH` wide, so a host that
does not want the page under it pads the page by that much while the drawer
is open). Emits `error`; forwards `#unconfigured`. The drawer holds
no app knowledge: which assistants exist, which module is on screen and
where credentials live all come from the host. An app shows the toolbar
button that opens it only when the current module has an assistant (the
gateway ids are the registered service ids).

Three more things come from the host and go on to the conversation
unchanged, on the drawer and on `AssistantChat` alike (all off by
default):

- `context: () => string`: what the user is looking at, read at each send
  and given to the model before the question (the server wraps it in
  `<context>` tags; the transcript shows the question alone). A page
  registers what it shows with the app, and the app's drawer passes one
  function that reads it. Keep it short and factual: it is sent with every
  message.
- `blocks: AssistantBlocks` (`Record<string, Component>`): the host's
  components for fenced code blocks of its own languages in a reply, by
  language tag in lower case. `blocks: { map: MyMap }` makes

  ````
  ```map
  {"lake": "Lake Fork", "points": [{"lat": 32.85, "lon": -95.58}]}
  ```
  ````

  mount `MyMap` with the props `source` (the block's body, without the
  fences) and `lang` (`AssistantBlockProps`). The tag is the first word of
  the fence's info string. While the reply is streaming and the block's
  closing fence has not arrived, a placeholder stands in its place and the
  component is not mounted; it is mounted once the block is whole, and for
  a stored reply always. The source is the model's text and untrusted: the
  component reads it as data (`JSON.parse`, never as HTML or code) and
  shows nothing, or a note, when it cannot read it. A component that
  throws while it renders is replaced by the block as code, and the rest
  of the reply stands. A reply that holds such a block takes the
  transcript's width, as one with a chart does. `echarts` stays the kit's
  own. What the block holds, and telling the model to write it, are the
  host's: the kit has no map, and the instructions belong in the host's
  `Instructions`. Without the prop such a block is shown as code, which is
  what a console that does not register the component shows.
- `link(href, event)`: a plain click on a link of a reply (no modifier
  key, the primary button), before the browser follows it. Every link of
  rendered text opens in a new tab (`target="_blank"`); a host that wants
  an address of its own app to go through its router takes the click over:

  ```ts
  function onLink(href: string, event: MouseEvent) {
    const path = appLinkPath(href)   // null for a link that leaves the app
    if (!path) return
    event.preventDefault()
    void router.push(path)
  }
  ```

  `appLinkPath(href)` (`src/lib/appLink.ts`) answers the path, query and
  fragment of an address of the page's own origin and null for any other
  (another origin, a scheme-relative address, another scheme). The drawer
  stays open and the conversation as it is. A link inside a host's block
  is the host's own and is not reported.

`AssistantMarkdown` renders Markdown from a model, a note, a document, an
event or a report: through `marked`, then `sanitizeHTML` (below). Props:
`text`, `streaming` (an unfinished chart or host block shows a
placeholder), `charts` (false by default), `blocks` (the host's block
components, above; none by default). It emits `link(href, event)` as
above. With `charts`, a fenced block tagged
`echarts` is drawn by `AssistantChart` under the kit's chart theme.
Without it, such a block is shown as code. Only `AssistantChat` sets it,
because elsewhere the text can come from anyone who can write a document;
for the same reason `blocks` is passed only where the text is a reply of
the assistant.
`AssistantChart` draws only what `safeChartOption(raw)` returns. That
function keeps the top-level keys `title`, `legend`, `grid`, `tooltip`,
`xAxis`, `yAxis`, `radar`, `polar`, `angleAxis`, `radiusAxis`, `dataset`,
`series`, `visualMap` and `color`. At any depth it drops every string
`formatter`, every `link`, `sublink`, `target`, `subtarget` and `image`
key, every string starting `image://` or `emptyImage://` or holding `url(`
(any case; null inside a list), and anything that is not JSON data. A string
`fontFamily`, `fontStyle`, `fontWeight` or `font` is kept only as plain
words, and a string `fontSize` only as a number or a pixel size. Every
tooltip is drawn as rich text, never as HTML. The renderer and ECharts are
loaded on first use.

### Rendered text (`sanitizeHTML`)

`SANITIZE_CONFIG` and `sanitizeHTML(purify, html)` (`src/lib/sanitize.ts`,
exported from the barrel) are the one sanitizer for any text an app shows
as HTML. Pass the app's DOMPurify instance. The rules:
- DOMPurify's `html` profile;
- no `style`, `form`, `input`, `button`, `select`, `textarea`, `option` or
  `dialog` element; no `style`, `id`, `srcset`, `background`, `open` or
  `popover` attribute;
- a `class` attribute keeps only the classes a renderer adds itself
  (`language-*`, `hljs`, `hljs-*`, `cm-lp-*`) and goes when none is left,
  so a text cannot use the app's style sheet (`fixed`, `inset-0`, `z-50`)
  to lay itself over the page;
- an `img` whose `src` is neither `data:image/` nor of the page's origin
  becomes a link to that address, with the alt text or the address as its
  text; any other element's remote `src` or `poster` is removed;
- an `href` outside `http:`, `https:`, `mailto:`, the app's link schemes
  (below), a same-origin path or a fragment is removed, and every link
  opens with `target="_blank"` and `rel="noopener noreferrer"`.

`setAppLinkSchemes(schemes)` names the schemes of apps the reader has
installed (`webexteams`, `slack`, `sms`) whose links the sanitizer keeps,
and `AssistantMarkdown` then makes their bare addresses links, as GFM
does for `http` (`src/lib/autolink.ts`: never in code, raw HTML or a
link's text; trailing sentence punctuation left out). Names are lower case
without the colon; one that is not a scheme name, or `javascript`, `data`,
`vbscript`, `file`, `blob`, `filesystem`, `about`, `view-source` or a web
scheme, throws and changes nothing. Each call replaces the list; an app
that never calls it keeps the rules above. DOMPurify's own URI filter is
widened for the named schemes alone. An app calls it once at start.

The URL and class rules are a hook added to the DOMPurify instance for
each `sanitizeHTML` call and removed by reference at its end, so another
caller of the instance neither sees them nor can take them away;
`SANITIZE_CONFIG` alone is not the whole rule. Tests that assert what is
removed run under jsdom (`// @vitest-environment jsdom`).

## Text editor

`@bboxsys/ui/editor` has the one text editor of the fleet, on CodeMirror 6:

- `MarkdownEditor` edits Markdown shown formatted while it is written, or
  the source of another language (YAML, JSON, ...);
- `MarkdownCompare` shows an old text beside a new one, the new one
  editable;
- `MarkdownView` shows a Markdown text rendered.

It is an entry of its own, not part of the package root, because an app
resolves everything the root reaches when it type-checks and builds, also
what is imported dynamically. From the root, every app would have to install
CodeMirror and Mermaid. An app that does not import this entry needs none of
the packages below.

### Install

The packages are optional peers, so npm neither installs them nor says that
they are missing. An app that imports the entry installs them all:

```sh
npm install @codemirror/commands @codemirror/lang-markdown @codemirror/language \
  @codemirror/language-data @codemirror/merge @codemirror/search \
  @codemirror/state @codemirror/view @lezer/common @lezer/highlight \
  @lezer/markdown mermaid
```

In `vite.config.ts`, name Mermaid for the dev server. It imports CommonJS
packages, which Vite converts only for a dependency it knows of, and it does
not look for one inside the kit. Without the line a diagram shows as its
source in development; a build is not affected.

```ts
optimizeDeps: { include: ['mermaid'] },
```

There must be one copy of `@codemirror/state` and `@codemirror/view`
(`npm ls @codemirror/state`): CodeMirror refuses extensions made with
another.

`MarkdownEditor` and `MarkdownCompare` are async components. Their code is
loaded when one is first shown, a language's parser when a text first needs
it, and Mermaid with the first diagram. An app imports them statically and
does not wrap them in `defineAsyncComponent`. A template ref is null until
the component has loaded.

### MarkdownEditor

```vue
<script setup lang="ts">
import { ref } from 'vue'
import { MarkdownEditor } from '@bboxsys/ui/editor'

const MAX = 2000
const text = ref('')
const length = ref(0)
const editor = ref<InstanceType<typeof MarkdownEditor> | null>(null)
</script>

<template>
  <div class="h-64 rounded-md border">
    <MarkdownEditor
      ref="editor" v-model="text" label="Entry" placeholder="What did you see?"
      :maxlength="MAX" @length="length = $event"
    />
  </div>
  <p class="text-xs text-muted-foreground">{{ length }} / {{ MAX }}</p>
  <button type="button" @click="editor?.focus()">Write</button>
</template>
```

The editor fills the height of its parent and scrolls inside it: give the
parent a height. In a parent without one it grows with the text.

| Prop | Default | |
|---|---|---|
| `modelValue` (`v-model`) | required | The text. A value set from outside replaces it, as a change that can be undone. |
| `language` | `'markdown'` | `markdown`, or a name or alias `@codemirror/language-data` knows, matched whole: `yaml`, `json`, `go`, `sql`, ... Another language makes it a source editor, with no live preview and none of Markdown's rules. A name not known is plain text. |
| `livePreview` | `true` | Markdown shown formatted, its marks hidden except on the lines the cursor is on. `false` shows the source with its marks colored. |
| `wikiLinks` | `false` | Read `[[Title]]`, `[[Title\|shown]]`, `[[Title#Section]]` and `#tag`. Off, they are text. |
| `maxlength` | none | The most characters, counted as `String.length`. See below. |
| `readonly` | `false` | Not editable; a click on a link then opens it. |
| `placeholder` | `''` | |
| `label` | the language | The editor's name for a screen reader. |
| `autofocus` | `false` | Focus it once it is shown. |
| `selection` | none | `{ anchor, head? }`, the selection it starts with. |

| Event | |
|---|---|
| `update:modelValue(text)` | After every change. |
| `length(n)` | The text's length, once the editor is there and after every change: for a counter. |
| `navigate-wikilink(title)` | A wiki link followed (Cmd or Ctrl+click; a click when read-only), with the title it names. Only with `wikiLinks`. |

Exposed: `focus()` and `select(anchor, head?)`, which also focuses.

`maxlength` refuses input past it as a textarea does: what is typed, pasted
or dropped is cut to what fits. A change in several places at once (replace
all) that does not fit is refused whole. A longer text from the app is shown
whole and can be edited as long as it does not grow, and undo is never
refused. The server still checks the length.

The text is what was typed, byte for byte, but for line breaks: CodeMirror
reads CRLF as LF, so a text with CRLF comes back with LF after the first
change. Undo is Mod-z, search Mod-f. Tab leaves the editor.

In live preview, headings, emphasis, lists, quotes and links are styled,
tables drawn, `[ ]` boxes checked with a click, and fenced code is colored by
its language with a button to copy it. A closed `mermaid` block is drawn as
its diagram in the theme's light or dark colors. Cmd or Ctrl+click opens a
link in a new tab. A diagram is an `<img>` of a `data:` URL, so a Content
Security Policy needs `img-src data:`. The HTML of a table's cells goes
through `sanitizeHTML`, and the editor asks nothing of another host.

### MarkdownCompare

What an approval of a changed text needs: the old text on the left, never
editable, and the new one on the right.

```vue
<div class="h-96 rounded-md border">
  <MarkdownCompare
    v-model="proposed" :original="current"
    original-label="Now" label="Proposed" :maxlength="2000" @length="length = $event"
  />
</div>
```

| Prop | Default | |
|---|---|---|
| `original` | required | The old text. |
| `modelValue` (`v-model`) | required | The new text. |
| `readonly` | `false` | The new text is not editable either. |
| `originalLabel`, `label` | `'Current'`, `'Proposed'` | The names above the two sides, also for a screen reader. |
| `layout` | `'auto'` | `split` (side by side), `unified` (one column, what was removed struck through above what replaces it), or `auto`: side by side from 640 px of the component's own width. |
| `language`, `wikiLinks`, `maxlength` | as `MarkdownEditor` | |

It emits `update:modelValue` and `length` for the new text and exposes
`focus()` and `select(anchor, head?)`, as the editor does. Both sides show
the source, not the live preview, so a changed mark is seen too. When the
layout changes (a phone turned), the text, selection, focus and undo history
stay.

### MarkdownView

`<MarkdownView :text="text" />` is `AssistantMarkdown` with the code of a
fenced block colored as the editor colors it. It is sanitized the same way
and emits the same `link(href, event)`. It draws no diagrams, no check boxes
and no charts, and shows wiki links as they are written. It loads a parser
only for a block whose language it knows.

### Wiki links

For an app whose texts link to each other by title:

```vue
<MarkdownEditor v-model="text" wiki-links @navigate-wikilink="open" />
```

The title is without the section after `#`; `wikiTitle(target)`, from the
same entry, takes it off a target the app reads elsewhere.

## Documentation site and gate

The browser and Starlight half of the platform's embedded documentation
(`docs/DOCSITE.md` in the platform repository has the whole contract; the
Go half is the `docsite` and `ai/docsearch` packages).

`@bboxsys/ui/starlight` (`src/starlight/config.mjs`, plain ESM like
`./vite` because Astro's config is loaded by Node) exports `docsSite`,
`rehypeBaseLinks`, `withBase`, `DEFAULT_DOCS_BASE` and `THEME_CSS`. A
product's `astro.config.mjs`:

```js
import { defineConfig } from 'astro/config'
import starlight from '@astrojs/starlight'
import { docsSite } from '@bboxsys/ui/starlight'

export default defineConfig(docsSite({
  integration: starlight,          // the product's Starlight, never resolved by the kit
  title: 'Acme',
  base: '/docs',                   // the path the Go handler mounts the site at
  description, logo, favicon, social, sidebar,
  brand: '../acmevue/src/brand.css',     // the SPA's brand, mapped onto the site's themes
  customCss: ['./src/styles/custom.css'],   // after the theme and the brand
  starlight: { ... },              // further Starlight options
  markdown, integrations, build, vite, ...  // further Astro options
}))
```

It sets `base`, `trailingSlash: 'ignore'`, directory output, Pagefind,
the kit theme first in `customCss`, and prepends `rehypeBaseLinks` to the
rehype plugins so root-relative `href`/`src` in Markdown and in MDX
component attributes (`LinkCard href`) are prefixed with the base; links
in frontmatter (hero actions) are not content and carry the base
themselves. `@bboxsys/ui/starlight.css` is the theme: surfaces tinted
toward `--brand-hue`, Geist, the kit's chart tokens for builders shared
with the SPA, and the themed ECharts tooltip. `brand` names the SPA's
`src/brand.css` (relative to the Astro root); `docsSite` serves it as the
virtual stylesheet `BRAND_CSS_ID` through `brandCSSPlugin`, with the
file's `:root` tokens as the light theme and `.dark` layered over them as
the dark one, so the hue and the chart slots follow the app with no copy
in the docs tree. A product with no brand file sets `--brand-hue` in its
own `customCss` instead. `@astrojs/starlight` is an optional peer
dependency.

`lib/docsSession.ts`: `openDocsSession(auth, base?)` posts the user's
bearer to `{base}/_session` with `credentials: 'include'` and the server
sets the session cookie; `closeDocsSession(base?)` deletes it quietly
(call it at sign-out); `docsTarget(next, base?)` is the page to continue
to after the gate, accepting only a path under the base so the gate is
never an open redirect; `docsSessionUrl(base?)`.

`DocsGate` is the page the documentation server redirects to when a
browser has no session. Props: `auth: RequestAuth` (normally
`session.auth`), `base` (default `/docs`), `next` (the server's query
parameter, read by the app's router and passed in; the kit does not
depend on vue-router), `title`, `navigate` (replaces
`window.location.replace`, for tests). On mount it opens the session and
continues to `docsTarget(next)`; a refusal shows why (403: not allowed;
401: sign in again; otherwise unavailable) with a retry, and emits
`error`. The app mounts it on a route behind its sign-in guard (an
anonymous visitor signs in first and lands back with `next`), links to
`{base}/` from its shell, and proxies `/docs` in its Vite dev server
beside `/serviceendpoints`.

## Vendored shadcn primitives

`src/ui/*` holds the shadcn-vue primitives (button, dialog, select, table,
badge, input, checkbox, tooltip, progress, ...) used BY the kit's own
components; they are not exported
from the barrel. Apps keep their own copies under `@/components/ui/`.
Inside this repo, components import them relatively (`../ui/button`;
api-explorer files use `../../ui/button`).
