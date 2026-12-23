// A product's documentation: the site's configuration and the page that
// opens it to a signed-in reader.
import type { Module } from '../types'
import { call, fact, inZone, nodes, rel, reply, self } from '../build'

export const docsGate: Module = {
  id: 'docs-gate',
  title: 'Documentation gate',
  group: 'Operations',
  icon: 'book',
  summary: 'How a product\'s documentation site gets the kit\'s look, and how a link to a page opens for a signed-in reader.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'The kit has the site\'s configuration and the browser\'s half of the gate. The platform\'s Go package serves the pages.',
      zones: nodes('z-ui-build', 'z-ui-app', 'z-ui-server'),
      nodes: [
        ...inZone('z-ui-build', 'ui-brand-file', 'ui-starlight', 'ui-docs-project'),
        ...inZone('z-ui-app', 'ui-app-shell', 'ui-docs-gate', 'ui-docs-session'),
        ...inZone('z-ui-server', 'ui-docs-dist', 'ui-docs-handler'),
        ...nodes('browser'),
      ],
      relations: [
        rel('config', 'ui-docs-project', 'ui-starlight', 'docsSite()', 'Base path, search, theme and link rewriting.'),
        rel('brand', 'ui-starlight', 'ui-brand-file', 'brand', 'The console\'s brand file is read in place and mapped to Starlight\'s two themes.', { status: 'optional', facts: [fact('Order', 'the kit\'s theme, the brand, the product\'s own stylesheets')] }),
        rel('build', 'ui-docs-project', 'ui-docs-dist', 'builds', 'Static pages, one directory each.'),
        rel('serve', 'ui-docs-handler', 'ui-docs-dist', 'serves', 'From the binary the product embeds it in.'),
        rel('open', 'browser', 'ui-docs-handler', 'GET a page', 'With the session cookie. Without one the browser is sent to the gate.'),
        rel('route', 'ui-app-shell', 'ui-docs-gate', 'mounts', 'On a route behind the app\'s own sign-in guard.'),
        rel('gate', 'ui-docs-gate', 'ui-docs-session', 'opens', 'openDocsSession, then docsTarget for where to go.'),
        rel('session', 'ui-docs-session', 'ui-docs-handler', 'POST _session', 'With the user\'s bearer.'),
      ],
    },
    {
      type: 'sequence',
      id: 'open',
      title: 'Opening a link to a page',
      summary: 'A link or a bookmark carries no bearer, so the console trades its bearer for a cookie once.',
      participants: ['browser', 'ui-docs-handler', 'ui-app-shell', 'ui-docs-gate'],
      messages: [
        call('browser', 'ui-docs-handler', 'GET /docs/page/', 'From a reply, a bookmark or a tab.'),
        reply('ui-docs-handler', 'browser', '302 to the gate', 'With the page asked for in next. A script or a style file gets a 401 instead, never HTML.'),
        call('browser', 'ui-app-shell', 'the gate\'s route', 'Someone not signed in goes to the login page first and comes back here.'),
        call('ui-app-shell', 'ui-docs-gate', 'auth, next', 'The app reads the address: the kit has no router.'),
        call('ui-docs-gate', 'ui-docs-handler', 'POST /docs/_session', 'With the bearer and the account.'),
        reply('ui-docs-handler', 'ui-docs-gate', '204, cookie', 'The cookie holds a random id, for this path alone, and scripts cannot read it.'),
        self('ui-docs-gate', 'docsTarget(next)', 'A path under the base is taken. Anything else, another site included, opens the site\'s first page.'),
        call('ui-docs-gate', 'browser', 'replace', 'The gate is not left in the history.'),
        reply('ui-docs-handler', 'ui-docs-gate', '403 or 401', 'The account may not read the documentation, or the session has ended.'),
        self('ui-docs-gate', 'say why', 'With a button to try again.'),
      ],
      frames: [
        { tag: 'alt', title: 'allowed', from: 5, to: 7 },
        { tag: 'alt', title: 'refused', from: 8, to: 9 },
      ],
    },
    {
      type: 'reference',
      id: 'functions',
      title: 'Functions',
      summary: 'What the two entry points export for a documentation site.',
      columns: [
        { key: 'name', label: 'Export', mono: true },
        { key: 'from', label: 'From', mono: true },
        { key: 'does', label: 'Does' },
      ],
      rows: [
        { id: 'docs-site', element: 'ui-starlight', cells: { name: 'docsSite(options)', from: '@bboxsys/ui/starlight', does: 'The Astro configuration' }, summary: 'title and integration are required. Any other Astro option passes through.', sources: ['ui/src/starlight/config.mjs'] },
        { id: 'rehype', element: 'ui-starlight', cells: { name: 'rehypeBaseLinks', from: '@bboxsys/ui/starlight', does: 'Puts the base before links in the content' }, summary: 'Authors link from the site\'s root, and the same pages build at any base.', sources: ['ui/src/starlight/config.mjs'] },
        { id: 'brand-css', element: 'ui-starlight', cells: { name: 'brandCSSPlugin', from: '@bboxsys/ui/starlight', does: 'Serves the brand as a stylesheet of the site' }, summary: 'It reads the file at each load, so the development server follows an edit.', sources: ['ui/src/starlight/config.mjs', 'ui/src/vite/brandTokens.mjs'] },
        { id: 'open', element: 'ui-docs-session', cells: { name: 'openDocsSession(auth, base)', from: '@bboxsys/ui', does: 'Bearer to cookie' }, summary: 'A refusal is an HttpError.', sources: ['ui/src/lib/docsSession.ts'] },
        { id: 'close', element: 'ui-docs-session', cells: { name: 'closeDocsSession(base)', from: '@bboxsys/ui', does: 'Ends it at sign-out' }, summary: 'A failure is ignored: the cookie runs out by itself.', sources: ['ui/src/lib/docsSession.ts'] },
        { id: 'target', element: 'ui-docs-session', cells: { name: 'docsTarget(next, base)', from: '@bboxsys/ui', does: 'Where to go after the gate' }, summary: 'Never outside the documentation.', sources: ['ui/src/lib/docsSession.ts'] },
      ],
    },
  ],
}
