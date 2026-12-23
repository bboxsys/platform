# Platform architecture views

An interactive viewer of three architectures, switched at the top of the
sidebar:

| Architecture | What it shows | Its code |
|---|---|---|
| Platform | The Go module `github.com/bboxsys/platform`: the admin server, NATS, identity and trust, the model gateway, agents, nodes and jobs | this repository |
| UI kit | `@bboxsys/ui`, the Vue kit every console is built from | `ui/` in this repository |
| Store | `github.com/bboxsys/store`, the document store under every service | the `bboxsys/store` repository |

It is for anyone who builds a product on the platform or changes the
platform itself, and it says nothing about any one installation: ports are
the defaults and hosts are `example.com`.

Diagrams carry as little text as possible. A node shows an icon and a
name; hovering shows one sentence; clicking opens the inspector, which
holds everything else: facts, reasons, connections and where the thing is
defined.

The written references stay the source for detail: `docs/DEVELOPER.md`
(Go), `ui/docs/DEVELOPER.md` (the kit) and the store's
`docs/store-guide.md`.

## Run

```bash
cd architecture
npm install
npm run dev          # http://localhost:4360
npm run build        # vue-tsc type check, vite build into dist/, a page per address
npm test             # the model's cross-references, and that it names no host
npm run preview      # serve the built site
```

The app is static. The model is TypeScript under `src/model/`, so there
is no backend and nothing to configure. To serve the built site under a
path, set `ARCH_BASE` with a trailing slash, for example
`ARCH_BASE=/platform/ npm run build`. The build writes a copy of
`index.html` at every address the app can be opened at, so deep links
work on a static host.

The viewer takes `@bboxsys/ui` from npm, like a product's console, not
from `../ui`: it builds from a checkout of this folder alone.

## Using it

| Do this | To |
|---|---|
| The name at the top of the sidebar | Switch between the three architectures |
| Hover a node, an edge or a message | See what it is, in one sentence |
| Click a node, an edge, a message, a cell or a row | Open it in the inspector |
| Double-click a node | Open that component's own views, in whichever architecture they are |
| Click a row in the inspector's Connections | Follow it to its other end |
| Hover a legend entry | Dim everything that is not of that kind |
| The arrows above a flow or under a sequence, or the left and right arrow keys | Step through it |
| The rows button, top right | Show the same content as a table |
| The info button, top right | Read what the view is for |
| The sun or moon, top right | Choose light, dark or the system's appearance |
| Escape | Clear the selection |

The selection is in the address (`?sel=`), so a view of one component or
one step of a workflow can be linked to. An address is
`/<architecture>/<module>/<view>`. Drag the inspector's left edge to
resize it; the maximize button opens it over the whole window. A web
address in the inspector is a link, and each entry under "Defined in"
opens its file on GitHub (`src/lib/sources.ts`).

## What is in it

**Platform**

| Group | Modules |
|---|---|
| Overview | Context, inside the process, what it is built on, where to look, the packages |
| Foundation | The product process, configuration, servers and requests, the admin API, NATS and accounts, the API over NATS |
| Identity and trust | Identities and accounts, sign-in, roles and access, keys and tokens, service identities, NATS permissions, the secrets vault, certificates |
| AI | Assistant, models and providers, model gateway, grants, budgets and spend, tools and MCP, memory, usage, retrieval, vector index, keyword index |
| Work and reach | Agents, agent secrets, hub and nodes, jobs and approvals, queues, schedules, Telegram, email, the admin client |
| Operations | Admin console, logs and metrics, stores and records, documentation sites, tests and releases |

**UI kit**

| Group | Modules |
|---|---|
| Overview | Context, entry points, peer dependencies |
| Foundations | Consumer contract, theme and brand |
| Session | Session and requests |
| Components | Components and helpers, the assistant in the browser, rendered text |
| Operations | Documentation gate, releases and upgrades |

**Store**

| Group | Modules |
|---|---|
| Overview | Context, inside the package, what it does not have, the source files |
| Data | Keys, reads and writes, transactions and sequences |
| Operations | Options and durability, backup and restore, metrics |
| Reference | Limits, guarantees, sharp edges and benchmarks |

## What a view can be

| Type | Drawn with | Use it for |
|---|---|---|
| `graph` | cytoscape, laid out by ELK | Structure: what exists and what talks to what. With `steps`, a numbered flow |
| `sequence` | SVG in the page | A workflow over time: participants as columns, messages as numbered rows, frames for alternatives and options |
| `matrix` | echarts | Who may do what: rows against columns, each cell in one of a few states |
| `bars` | echarts | A count or an amount per item |
| `reference` | the kit's `DataTable` | Reference material as rows: routes, keys, limits, exported functions |

A graph is laid out one of two ways. `flow`, the default, places nodes in
columns along the direction of the edges and draws right-angled routes;
`direction: 'DOWN'` reads top to bottom. `layout: 'map'` packs zones side
by side for a view that is about what sits where.

## Layout

```
src/
  model/
    types.ts        the shape of an element, a relation, each view type and an architecture
    build.ts        short constructors used by the module files
    index.ts        the three architectures, lookups, what the inspector shows, the cross-reference check
    model.spec.ts   the model's test
    platform/
      index.ts      the architecture: its sidebar groups and the order of its modules
      overview.ts   the landing page
      catalog/      every element, once: one file per area
      foundation/   the process, servers, NATS, the admin console, operations
      identity/     identities, sign-in, access, keys, the vault, certificates
      ai/           the assistant, the model gateway, tools, usage, retrieval
      work/         agents, nodes, jobs, schedules, notifications
    ui/             catalog.ts, index.ts and one file per module
    store/          catalog.ts, index.ts and one file per module
  components/
    graph/          GraphCanvas (cytoscape), legend, stepper
    sequence/       SequenceDiagram
    charts/         EChart wrapper, MatrixChart, BarsChart
    inspector/      the inspector's heading and body
    ReferenceTable.vue, InspectorPanel.vue, AppIcon.vue, LinkedText.vue, ThemeMenu.vue
    ui/             shadcn-vue primitives
  views/ModuleView.vue   tabs, the view, the inspector
  App.vue           the shell: the architecture switcher and the sidebar
  lib/              icon registry, kind labels and colors, cytoscape and echarts setup, source links
```

## Theme

The look is the kit's, with its blue brand: `src/style.css` imports
`@bboxsys/ui/theme.css` and `@bboxsys/ui/brands/blue.css`. Canvas
renderers read colors through the kit's `token()` and `palette`, so both
themes follow the stylesheet.

A node's color says what kind of thing it is and nothing else: a service
(chart slot 1), a data store (slot 2), a model in the loop (slot 3), and a
neutral for people, clients and outside services, which are told apart by
icon and shape. Do not add a fourth hue: tell new kinds apart by icon.

## Adding to the model

**An element** (a component, a store, an outside service, a zone) goes in
its architecture's catalog, once. A view names elements by id, and ids are
shared by all three architectures, so the same record answers in every
view. Each area's new ids carry its prefix: `fd-`, `id-`, `ai-` and `wk-`
in the platform's four catalog files, `ui-` and `st-` in the other two;
zones add `z-` in front.

```ts
{
  id: 'ai-usage-store', name: 'Usage store', kind: 'store', icon: 'database', status: 'optional',
  summary: 'One sentence: the tooltip, and the first line of the inspector.',
  needs: 'What turns it on.',
  facts: [fact('Kept for', '90 days')],
  notes: ['A design reason, one line.'],
  sources: ['ai/usage/'],
  module: 'platform/usage',
}
```

`status: 'optional'` marks something built that is off until configured
or wired by a product; `status: 'planned'` marks something not built.
`module` names the module that shows the element in detail, as
`<architecture>/<module>`; it may be in another architecture, which is how
the platform's views open the store's or the kit's. `sources` are paths in
this repository, or `store:` paths in `bboxsys/store`. An icon is a name
from `src/lib/icons.ts`.

**A graph** names elements by id, in a module file:

```ts
{
  type: 'graph', id: 'structure', title: 'Structure',
  summary: 'What the view is for. Shown by the info button.',
  zones: [{ id: 'z-product' }],
  nodes: [...nodes('browser'), ...inZone('z-product', 'admin', 'controller')],
  relations: [rel('signin', 'browser', 'admin', 'HTTPS', 'What flows, in one sentence.')],
}
```

A relation's label is drawn only while the edge is highlighted.
`flip: true` lays an edge out against the flow without changing where its
arrow points; use it for a reply or a push that would otherwise drag its
target to the far side. Any element can serve as a zone.

**A sequence** lists participants and messages in order:

```ts
{
  type: 'sequence', id: 'signin', title: 'A sign-in',
  summary: 'What the workflow is for.',
  participants: ['browser', 'admin', 'admin-store'],
  messages: [
    call('browser', 'admin', 'POST login', 'A request: a solid arrow.'),
    self('admin', 'check the password', 'Something a participant does by itself.'),
    reply('admin', 'browser', 'the session', 'An answer: a dashed arrow.'),
    send('admin', 'admin-store', 'audit line', 'Sent without waiting: an open arrow.'),
  ],
  frames: [{ tag: 'opt', title: 'with two-factor on', from: 1, to: 1 }],
}
```

Keep a message's label to a few words; its sentence is the tooltip and
the inspector. A frame names the first and last message it holds, from 0.

**A module** is exported from its file and listed in its area's
`index.ts` (the platform's four areas) or its architecture's `index.ts`
(the kit and the store), which set the order. A module's `group` is one of
its architecture's `groups`.

`npm test` fails for an id that does not resolve, an id defined twice, an
item the inspector cannot open, a module with no view, or a host name
that is not `example.com`. In development the app also logs a `[model]`
warning in the browser console for each unresolved id.

## Rules

- Keep text out of the picture. If a label needs a second line of
  explanation, that line belongs in `summary`, `facts` or `notes`.
- Nothing here names an installation: no real host names, addresses,
  account names or people. Describe what the code does, with defaults.
- State is never color alone: an optional part is a ring plus the words
  in the inspector and the legend; a planned one is a dashed outline.
- Every view has a table form, which is also how to reach every item from
  the keyboard.
- A change to how a part works changes its module here in the same
  change. The store's model lives here too: a change in `bboxsys/store`
  that alters a guarantee, a limit or the key layout is followed by a
  change to `src/model/store/`.
