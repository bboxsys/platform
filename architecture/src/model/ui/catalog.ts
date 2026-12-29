// Every element of this architecture, defined once. A view names elements
// by id.
import type { Element } from '../types'
import { fact } from '../build'

export const UI_ELEMENTS: Element[] = [
  // Zones
  { id: 'z-ui-kit', name: '@bboxsys/ui', kind: 'zone', icon: 'package', summary: 'The kit: TypeScript, Vue components and stylesheets, shipped as source.', module: 'ui/overview' },
  { id: 'z-ui-app', name: 'The console', kind: 'zone', icon: 'dashboard', summary: 'A Vue application that depends on the kit, with its own routes, views and brand.', module: 'ui/setup' },
  { id: 'z-ui-page', name: 'The page', kind: 'zone', icon: 'globe', summary: 'What a browser tab holds while a console is open.', module: 'ui/theme' },
  { id: 'z-ui-storage', name: 'Browser storage', kind: 'zone', icon: 'disk', summary: 'What the kit keeps in the browser, per origin or per tab.', module: 'ui/session' },
  { id: 'z-ui-server', name: 'The servers', kind: 'zone', icon: 'server', summary: 'The first-party servers a console calls.', module: 'ui/session' },
  { id: 'z-ui-build', name: 'Build time', kind: 'zone', icon: 'package', summary: 'What runs when a console is built or served by Vite, and never reaches the browser.', module: 'ui/setup' },
  { id: 'z-ui-ci', name: 'GitHub Actions', kind: 'zone', icon: 'workflow', summary: 'The workflows that check and publish the kit.', module: 'ui/releases' },

  // The package
  {
    id: 'ui-barrel', name: 'Package root', kind: 'service', icon: 'boxes', module: 'ui/overview',
    summary: 'The one barrel, src/index.ts: every component, composable, helper and wire type an app may import.',
    facts: [fact('Import', "import { DataTable } from '@bboxsys/ui'", true), fact('File', 'src/index.ts', true)],
    notes: ['The shadcn-vue primitives under src/ui are not exported: an app has its own.', 'Side effects are declared for .vue and .css files alone, so a build drops what an app does not import.'],
    sources: ['ui/src/index.ts', 'ui/package.json'],
  },
  {
    id: 'ui-stylesheets', name: 'Stylesheets', kind: 'service', icon: 'file', module: 'ui/theme',
    summary: 'theme.css, the two brand presets and the Starlight theme, imported from an app\'s own CSS.',
    facts: [fact('Theme', '@bboxsys/ui/theme.css', true), fact('Presets', 'brands/blue.css, brands/orange.css', true), fact('Documentation', '@bboxsys/ui/starlight.css', true)],
    sources: ['ui/src/theme/theme.css', 'ui/src/theme/brands/blue.css', 'ui/src/theme/brands/orange.css', 'ui/src/starlight/theme.css'],
  },
  {
    id: 'ui-vite', name: 'Vite helpers', kind: 'service', icon: 'plug', module: 'ui/setup',
    summary: 'The entry point @bboxsys/ui/vite: the development proxy, the endpoint override, the linked kit watcher and the brand token plugin.',
    notes: ['Plain JavaScript with type declarations beside it: Node loads vite.config.ts, not the app\'s bundler.'],
    sources: ['ui/src/vite/devProxy.mjs', 'ui/src/vite/devProxy.d.mts', 'ui/src/vite/brandTokens.mjs'],
  },
  {
    id: 'ui-starlight', name: 'Docs site config', kind: 'service', icon: 'book', module: 'ui/docs-gate',
    summary: 'The entry point @bboxsys/ui/starlight: docsSite() makes the Astro configuration of a product\'s documentation site.',
    facts: [fact('Required', 'title and integration'), fact('Default base', '/docs', true), fact('Search', 'Pagefind, on')],
    notes: ['The product passes the Starlight integration it installed: a kit linked from a checkout would look for it in the wrong node_modules.'],
    sources: ['ui/src/starlight/config.mjs', 'ui/src/starlight/theme.css'],
  },
  {
    id: 'ui-primitives', name: 'Primitives', kind: 'service', icon: 'layers', module: 'ui/components',
    summary: 'The shadcn-vue primitives the kit\'s own components are built from, kept inside the kit.',
    facts: [fact('Folder', 'ui/src/ui', true), fact('Built on', 'reka-ui')],
    notes: ['They are not in the barrel. A console vendors its own copies for its own views.'],
    sources: ['ui/src/ui/'],
  },
  {
    id: 'ui-peers', name: 'Peer dependencies', kind: 'external', icon: 'layers', module: 'ui/overview',
    summary: 'Every library the kit runs on is the app\'s to install, so a page holds one copy of each.',
    facts: [fact('Runtime', 'vue, pinia, @vueuse/core, reka-ui, @lucide/vue'), fact('Rendering', 'marked, dompurify, echarts'), fact('Styling', 'clsx, class-variance-authority, tailwind-merge, @fontsource-variable/geist'), fact('Optional', '@astrojs/starlight')],
    notes: ['The kit has no vue-router dependency: MetricTile and PageTabs use the RouterLink the app registered, and a plain anchor without one.'],
    sources: ['ui/package.json'],
  },
  {
    id: 'ui-product-console', name: 'Product console', kind: 'person', icon: 'dashboard', module: 'ui/setup',
    summary: 'A product\'s own Vue application, which installs the kit from npm.',
    sources: ['ui/README.md'],
  },
  {
    id: 'ui-docs-project', name: 'Documentation site', kind: 'service', icon: 'book', status: 'optional', module: 'ui/docs-gate',
    needs: 'A docs/ Starlight project in the product, configured with docsSite().',
    summary: 'A product\'s Starlight site, built to static files with the kit\'s theme.',
    sources: ['docs/DOCSITE.md', 'ui/src/starlight/config.mjs'],
  },

  // Setup
  {
    id: 'ui-app-css', name: 'App stylesheet', kind: 'store', icon: 'file', module: 'ui/setup',
    summary: 'The console\'s style.css: Tailwind, the source scan of the kit, the kit\'s theme, then the brand.',
    facts: [fact('From npm', '@source "../node_modules/@bboxsys/ui/src"', true), fact('Admin console', '@source "../../../ui/src"', true)],
    notes: ['Tailwind skips node_modules by itself. Without the @source line the kit\'s utility classes are not generated.'],
    sources: ['admin/ui/src/style.css'],
  },
  {
    id: 'ui-vite-build', name: 'App\'s Vite build', kind: 'service', icon: 'package', module: 'ui/setup',
    summary: 'The console\'s own build, which compiles the kit\'s source with the app\'s.',
    facts: [fact('Dedupe', 'vue, pinia, @vueuse/core, reka-ui, @lucide/vue, class-variance-authority, clsx, tailwind-merge'), fact('Not prebundled', "optimizeDeps.exclude: ['@bboxsys/ui']", true)],
    notes: ['The app\'s vue-tsc type-checks the kit too, so building the admin console is part of checking a kit change.'],
    sources: ['admin/ui/vite.config.ts'],
  },
  {
    id: 'ui-brand-file', name: 'Brand file', kind: 'store', icon: 'file', status: 'optional', module: 'ui/theme',
    needs: 'A product with a brand of its own. One on a preset imports the preset instead.',
    summary: 'src/brand.css: the product\'s brand, written once as token blocks for :root and .dark.',
    facts: [fact('Tokens', '--brand-hue, --brand, --brand-foreground, --brand-highlight, --brand-highlight-ink', true)],
    sources: ['ui/src/vite/brandTokens.mjs', 'ui/src/theme/brands/blue.css'],
  },
  {
    id: 'ui-brand-plugin', name: 'brandTokens()', kind: 'service', icon: 'plug', status: 'optional', module: 'ui/setup',
    needs: 'brandTokens() in the plugins of the app\'s vite.config.ts.',
    summary: 'A build plugin that writes the brand\'s token blocks into the build output.',
    facts: [fact('Reads', 'src/brand.css', true), fact('Writes', 'dist/brand-tokens.css', true)],
    notes: ['It keeps custom properties of :root and .dark alone. Fonts, imports and any url() value stay behind: they would resolve against the wrong origin.', 'It fails the build when :root has no block or sets neither --brand nor --brand-hue: that is a wrong path, not a choice.'],
    sources: ['ui/src/vite/brandTokens.mjs'],
  },
  {
    id: 'ui-brand-out', name: 'brand-tokens.css', kind: 'store', icon: 'file', status: 'optional', module: 'ui/setup',
    needs: 'The brandTokens() plugin.',
    summary: 'The brand as a file in the product\'s built console, embedded in its binary with the rest.',
    sources: ['ui/src/vite/brandTokens.mjs', 'admin/ui_serve.go'],
  },
  {
    id: 'ui-host-branding', name: 'HostBranding', kind: 'service', icon: 'badge', status: 'optional', module: 'ui/setup',
    needs: 'A product that embeds the admin console and gives it admin.HostBranding.',
    summary: 'The Go struct that turns a product\'s name, mark and brand into what the admin server answers at /branding/.',
    facts: [fact('Fields', 'Name, LogoURL, LogoSVG, Brand, UI, CSS', true), fact('Order', 'CSS, then brand-tokens.css in UI, then the preset in Brand')],
    sources: ['admin/ui_serve.go'],
  },
  {
    id: 'ui-dev-proxy', name: 'devProxy()', kind: 'service', icon: 'shuffle', module: 'ui/setup',
    summary: 'Makes the server.proxy entries that forward an app\'s API paths to a running server in development.',
    facts: [fact('Target, in order', 'ADMIN_PROXY_TARGET_DEV, the app\'s variable, the fallback'), fact('Default', 'https://127.0.0.1:8901', true), fact('Certificate', 'not checked (secure: false)')],
    notes: ['The default is the IPv4 loopback address: Node resolves localhost to ::1 first, and the server would log that as the client.'],
    sources: ['ui/src/vite/devProxy.mjs'],
  },
  {
    id: 'ui-dev-endpoints', name: 'devEndpoints()', kind: 'service', icon: 'route', status: 'optional', module: 'ui/setup',
    needs: 'An override in BBOX_DEV_ENDPOINTS or in the project\'s dev-endpoints.json.',
    summary: 'A development plugin that answers the endpoint map with some of its addresses replaced.',
    notes: ['The console signs in where the map says, so moving the proxy alone does not move the sign-in.', 'The variable wins over the file. With no override the plugin stands aside.'],
    sources: ['ui/src/vite/devProxy.mjs'],
  },
  {
    id: 'ui-linked-kit', name: 'watchLinkedKit()', kind: 'service', icon: 'sync', module: 'ui/setup',
    summary: 'A development plugin that reloads the page when a kit linked by path changes.',
    notes: ['Vite does not watch node_modules, where the link is. The plugin watches the real folder and gives the changed modules new addresses.', 'It does nothing for an installed release.'],
    sources: ['ui/src/vite/devProxy.mjs'],
  },

  // Theme
  {
    id: 'ui-theme-css', name: 'theme.css', kind: 'service', icon: 'file', module: 'ui/theme',
    summary: 'The one place a shared color is defined: every token, for light and for dark.',
    facts: [fact('Import', '@bboxsys/ui/theme.css', true), fact('Dark', 'the class dark on <html>'), fact('Font', 'Geist Variable, from the package')],
    notes: ['The font ships with the app: no font host is asked at run time.', 'Tokens are written in oklch, hex or rgb(), the forms the canvas bridge reads.'],
    sources: ['ui/src/theme/theme.css'],
  },
  {
    id: 'ui-preset', name: 'Brand preset', kind: 'service', icon: 'file', status: 'optional', module: 'ui/theme',
    needs: 'An import of a preset after the theme. The theme alone is blue.',
    summary: 'A ready brand, blue or orange, as the five brand tokens.',
    sources: ['ui/src/theme/brands/blue.css', 'ui/src/theme/brands/orange.css', 'ui/src/theme/brands.spec.ts'],
  },
  {
    id: 'ui-html', name: '<html> element', kind: 'store', icon: 'file', module: 'ui/theme',
    summary: 'Where the theme in force is written: the class dark and the attribute data-brand.',
    sources: ['ui/src/theme/useTheme.ts', 'admin/ui/src/stores/branding.ts'],
  },
  {
    id: 'ui-use-theme', name: 'useTheme()', kind: 'service', icon: 'settings', module: 'ui/theme',
    summary: 'One shared state for the appearance: light, dark, or following the system.',
    facts: [fact('Answers', 'mode, isDark, toggle, themeEpoch', true), fact('Saved under', 'vueuse-color-scheme', true)],
    notes: ['Choosing what the system already shows goes back to following the system, so nobody is left with a stale choice.', 'The key is that of useDark in @vueuse/core, so an app that moves over keeps its users\' choice.'],
    sources: ['ui/src/theme/useTheme.ts'],
  },
  {
    id: 'ui-theme-toggle', name: 'ThemeToggle', kind: 'service', icon: 'settings', module: 'ui/theme',
    summary: 'The icon button that switches between light and dark.',
    sources: ['ui/src/components/ThemeToggle.vue'],
  },
  {
    id: 'ui-tokens', name: 'Canvas bridge', kind: 'service', icon: 'cable', module: 'ui/theme',
    summary: 'token() and palette: a CSS token as a hex color, for renderers that paint a bitmap and cannot read CSS.',
    facts: [fact('One token', "token('--brand')", true), fact('All of them', 'palette', true), fact('Changed', 'themeEpoch', true)],
    notes: ['It converts oklch itself, so the color is the same in every browser and can be tested.', 'Its cache is keyed by the class list and data-brand, so a read in the middle of a switch is never of the old theme.'],
    sources: ['ui/src/theme/tokens.ts'],
  },
  {
    id: 'ui-chart-theme', name: 'chartTheme()', kind: 'service', icon: 'chart', module: 'ui/theme',
    summary: 'The palette in the shape a chart takes, with the status colors and the bands of a meter.',
    facts: [fact('Warning', 'from 70 percent'), fact('Critical', 'from 90 percent')],
    sources: ['ui/src/theme/chartTheme.ts'],
  },
  {
    id: 'ui-tone', name: 'Tones', kind: 'service', icon: 'tags', module: 'ui/theme',
    summary: 'The class names of a state: default, muted, good, warn or bad, as a dot, a text, a notice or a rail.',
    notes: ['A state is a dot and a word, never a color alone.'],
    sources: ['ui/src/theme/tone.ts', 'ui/src/components/ToneLabel.vue'],
  },
  {
    id: 'ui-dom', name: 'Elements', kind: 'person', icon: 'layers', module: 'ui/theme',
    summary: 'Everything drawn with HTML, which reads the tokens through Tailwind utilities and var().',
    sources: ['ui/src/theme/theme.css'],
  },
  {
    id: 'ui-canvas', name: 'Charts and graphs', kind: 'person', icon: 'chart', module: 'ui/theme',
    summary: 'What a canvas library draws: it needs a concrete color string, and has to be told when the theme changes.',
    sources: ['ui/src/theme/tokens.ts'],
  },

  // Session
  {
    id: 'ui-session-store', name: 'Session store', kind: 'service', icon: 'user-check', module: 'ui/session',
    summary: 'createSessionStore(): the Pinia store that signs a user in, holds the bearer and says what the user may do.',
    facts: [fact('Option', 'storageKey, required, one per app'), fact('Bearer', 'the NATS user JWT the admin server issued'), fact('Getters', 'auth, isViewer, canWrite, canAdminister, isSuperAdmin', true), fact('For a service', 'authFor(kind)', true)],
    notes: ['auth is for the admin server. A service whose endpoint names an audience is sent a token made for it alone, kept in memory.', 'An identity seed or stored token in a sign-in\'s answer is dropped before it is saved, and removed from a session an older kit saved.', 'The getters shape the page. The server decides at each request.'],
    sources: ['ui/src/session/createSessionStore.ts', 'admin/ui/src/stores/session.ts'],
  },
  {
    id: 'ui-request', name: 'request()', kind: 'service', icon: 'send', module: 'ui/session',
    summary: 'The one HTTP helper: it adds the bearer and the account, reads JSON and throws an HttpError for anything else.',
    facts: [fact('Headers', 'Authorization, X-Blackbox-AccountID', true), fact('In flight', 'outstanding, for the app\'s one progress bar'), fact('Files', 'requestText()', true)],
    notes: ['It sends the bearer to whatever address it is given: call it with first-party addresses only.', 'A 2xx answer that is not JSON is an error too: a proxy\'s HTML page is not data.', 'withQuery leaves out undefined alone. An empty string is a value and is sent.'],
    sources: ['ui/src/lib/http.ts'],
  },
  {
    id: 'ui-refusal', name: 'Read-only refusal', kind: 'service', icon: 'lock', module: 'ui/session',
    summary: 'Recognizes the server\'s 403 "read only" and tells the session store about it.',
    notes: ['The request helper, the assistant\'s stream and the API explorer report to it, since each makes its own calls.', 'It is internal to the kit: the package root does not export it.'],
    sources: ['ui/src/lib/readOnlyRefusal.ts', 'admin/client/auth.go'],
  },
  {
    id: 'ui-login-card', name: 'LoginCard', kind: 'service', icon: 'key', module: 'ui/session',
    summary: 'The sign-in form: email and password, and single sign-on or Google where the app offers them.',
    facts: [fact('Emits', 'success, oauth', true), fact('Refusals', '401, 429 and 403, with the wait of Retry-After')],
    sources: ['ui/src/components/LoginCard.vue'],
  },
  {
    id: 'ui-signin', name: 'Sign-in helpers', kind: 'service', icon: 'fingerprint', module: 'ui/session',
    summary: 'Starts a sign-in at an identity provider and checks that the answer belongs to this tab.',
    facts: [fact('Pending for', '15 minutes'), fact('Nonce', '16 random bytes'), fact('Return path', '/oauth/callback', true)],
    notes: ['An invitation token goes in a request body, never in an address.', 'The 15 minutes are a little more than the admin server\'s default of 10 for the state of a sign-in.'],
    sources: ['ui/src/lib/signin.ts'],
  },
  {
    id: 'ui-callback', name: 'SignInCallback', kind: 'service', icon: 'key', module: 'ui/session',
    summary: 'The page a single sign-on returns to: it takes the session from the address and clears the address at once.',
    sources: ['ui/src/components/SignInCallback.vue'],
  },
  {
    id: 'ui-app-shell', name: 'App shell and router', kind: 'service', icon: 'dashboard', module: 'ui/session',
    summary: 'The console\'s own code: its routes, its guard, its layout and what a click does.',
    facts: [fact('Expired session', 'setUnauthorizedHandler()', true), fact('Roles', 'refreshUser() on load and when the page is seen again')],
    sources: ['admin/ui/src/main.ts', 'admin/ui/src/router.ts', 'admin/ui/src/App.vue'],
  },
  {
    id: 'ui-local-storage', name: 'localStorage', kind: 'store', icon: 'disk', module: 'ui/session',
    summary: 'What outlives a tab: the session, the appearance, the time range and the last choices.',
    sources: ['ui/src/session/createSessionStore.ts', 'ui/src/lib/signin.ts', 'ui/src/composables/useTimeRange.ts', 'ui/src/lib/assistantModels.ts'],
  },
  {
    id: 'ui-session-storage', name: 'sessionStorage', kind: 'store', icon: 'disk', module: 'ui/session',
    summary: 'What belongs to one tab: a sign-in under way, and the last reload for a missing page file.',
    sources: ['ui/src/lib/signin.ts', 'ui/src/lib/staleBuild.ts'],
  },
  {
    id: 'ui-endpoint-map', name: 'Endpoint map', kind: 'service', icon: 'route', module: 'ui/session',
    summary: 'GET /serviceendpoints/: the address of each service by kind, answered without a sign-in.',
    facts: [fact('Read', 'once per page load, by bootstrapEndpoints()'), fact('Signs in at', 'login_service', true)],
    notes: ['A sign-in\'s answer carries the map too, and the session keeps it for a load that cannot read it.'],
    sources: ['ui/src/session/createSessionStore.ts', 'admin/ui_serve.go'],
  },

  // Components
  {
    id: 'ui-data-table', name: 'DataTable', kind: 'service', icon: 'table', module: 'ui/components',
    summary: 'A table with a filter, sorting, a header that stays in view and rows drawn a batch at a time.',
    facts: [fact('Batch', '100 rows'), fact('More from the server', 'hasMore and loadMore', true), fact('Height', "'available': the space left on the page")],
    notes: ['It is not virtualized: rows drawn stay drawn.', 'loadMore is sent once per change of rows, and never while loading.'],
    sources: ['ui/src/components/DataTable.vue'],
  },
  {
    id: 'ui-object-table', name: 'ObjectTable', kind: 'service', icon: 'table', module: 'ui/components',
    summary: 'A DataTable under the standard toolbar, with a selection that is inspected, edited or deleted.',
    notes: ['One row and forty are deleted the same way: selected, then confirmed by typing.', 'It knows no route, session or toast. The app names what the selection belongs to with selectionScope.'],
    sources: ['ui/src/components/ObjectTable.vue', 'ui/src/lib/objectTable.ts'],
  },
  {
    id: 'ui-toolbar-parts', name: 'Toolbar parts', kind: 'service', icon: 'filter', module: 'ui/components',
    summary: 'ObjectAction and ClearableSearchInput, exported for a view that lays out a toolbar without a table.',
    sources: ['ui/src/components/ObjectAction.vue', 'ui/src/components/ClearableSearchInput.vue'],
  },
  {
    id: 'ui-confirm', name: 'ConfirmDialog', kind: 'service', icon: 'message', module: 'ui/components',
    summary: 'Asks, runs an action and stays open when the action fails.',
    notes: ['Cancel stays enabled while the action runs: the action has no timeout, and a request that hangs must not hold the dialog open.'],
    sources: ['ui/src/components/ConfirmDialog.vue'],
  },
  {
    id: 'ui-notice', name: 'AppNotice', kind: 'service', icon: 'siren', module: 'ui/components',
    summary: 'A notice for a condition someone has to act on. A view raises it, and it appears in the band.',
    notes: ['It is for what is wrong, not for explanation.', 'inline draws it in place, for a dialog or a login page, which have no band.'],
    sources: ['ui/src/components/AppNotice.vue'],
  },
  {
    id: 'ui-notice-band', name: 'AppNoticeBand', kind: 'service', icon: 'layers', module: 'ui/components',
    summary: 'The one place above the page where notices appear, mounted once in the app\'s shell.',
    facts: [fact('Target', '#app-notices', true)],
    sources: ['ui/src/components/AppNoticeBand.vue'],
  },
  {
    id: 'ui-api-explorer', name: 'ApiExplorer', kind: 'service', icon: 'send', module: 'ui/components',
    summary: 'Reads OpenAPI documents and runs their operations, those the caller may run.',
    facts: [fact('Rule', 'mayRun: true, or the reason why not'), fact('readOnly', 'GET and HEAD, unless marked x-ai-read-only: false')],
    sources: ['ui/src/components/api-explorer/ApiExplorer.vue', 'ui/src/components/api-explorer/openapi.ts'],
  },
  {
    id: 'ui-service-explorer', name: 'ServiceApiExplorer', kind: 'service', icon: 'waypoints', module: 'ui/components',
    summary: 'The explorer over every service of the session\'s endpoint map.',
    facts: [fact('Document', '/api/v1/openapi.json', true), fact('Left out', 'login_service, controller_service', true), fact('Default rule', 'sessionOperationRule', true)],
    sources: ['ui/src/components/ServiceApiExplorer.vue'],
  },
  {
    id: 'ui-api-keys', name: 'ApiKeysCard', kind: 'service', icon: 'key', module: 'ui/components',
    summary: 'The API keys of the signed-in user, of a service or of an account: listed, made and revoked.',
    notes: ['A new key\'s secret is in this component\'s state while its dialog is open and nowhere else. No event carries it.', 'An account\'s keys are listed and revoked here, not made.'],
    sources: ['ui/src/components/ApiKeysCard.vue', 'ui/src/lib/apiKeysApi.ts', 'ui/src/lib/apiKeys.ts'],
  },
  {
    id: 'ui-token-fields', name: 'ApiTokenAuthFields', kind: 'service', icon: 'key', module: 'ui/components',
    summary: 'The authentication part of a credential form: a fixed token, or what the backend mints one from.',
    facts: [fact('Modes', 'static, client_credentials, password, refresh_token', true)],
    notes: ['The secret fields start blank: the server never returns a stored secret, and a blank one keeps it.', 'It does not validate. The view calls validateAPITokenAuth over the whole form.'],
    sources: ['ui/src/components/ApiTokenAuthFields.vue', 'ui/src/lib/apitokenAuth.ts'],
  },

  // The assistant
  {
    id: 'ui-chat', name: 'AssistantChat', kind: 'service', icon: 'chat', module: 'ui/chat',
    summary: 'A conversation with one assistant: its sessions, the transcript, the run in progress and the model picker.',
    facts: [fact('Layouts', 'page, panel', true), fact('Emits', 'error, toolCall, session', true), fact('Busy', 'v-model:busy, while anything is in flight', true)],
    notes: ['The host keys it by the assistant, so a switch starts clean and no reply lands in another assistant\'s conversation.'],
    sources: ['ui/src/components/assistant/AssistantChat.vue'],
  },
  {
    id: 'ui-drawer', name: 'AssistantDrawer', kind: 'service', icon: 'layers', module: 'ui/chat',
    summary: 'The conversation as a drawer beside an app\'s views, with a picker for which assistant answers.',
    notes: ['Closing it ends a run in progress. The server keeps what the run produced.'],
    sources: ['ui/src/components/assistant/AssistantDrawer.vue'],
  },
  {
    id: 'ui-assistant-client', name: 'Assistant client', kind: 'service', icon: 'send', module: 'ui/chat',
    summary: 'createAssistantClient(): the sessions and runs of any assistant, each client bound to one for its whole life.',
    facts: [fact('Admin\'s own', '/api/v1/ai', true), fact('Any other', '/api/v1/ai/services/{id}', true)],
    sources: ['ui/src/lib/assistantApi.ts'],
  },
  {
    id: 'ui-stream', name: 'Event stream reader', kind: 'service', icon: 'activity', module: 'ui/chat',
    summary: 'streamEvents(): posts a message and hands each server-sent event on as it arrives.',
    notes: ['It makes its own fetch: request() waits for the whole answer.'],
    sources: ['ui/src/lib/assistantApi.ts'],
  },
  {
    id: 'ui-models', name: 'Model rules', kind: 'service', icon: 'split', module: 'ui/chat',
    summary: 'How the picker labels and groups the models, and when a switch needs a new session.',
    sources: ['ui/src/lib/assistantModels.ts'],
  },
  {
    id: 'ui-relay', name: 'Assistant relay', kind: 'service', icon: 'route', module: 'platform/assistant',
    summary: 'The admin server\'s routes under /api/v1/ai: its own assistant, and the service assistants it passes calls on to.',
    sources: ['docs/AI.md', 'ui/src/lib/assistantApi.ts'],
  },

  // Rendered text
  {
    id: 'ui-untrusted', name: 'Untrusted text', kind: 'external', icon: 'file', module: 'ui/rendered-text',
    summary: 'Markdown from a model, a note, a document, an event or a report: anyone may have written it.',
    sources: ['ui/src/lib/sanitize.ts'],
  },
  {
    id: 'ui-markdown', name: 'AssistantMarkdown', kind: 'service', icon: 'note', module: 'ui/rendered-text',
    summary: 'Renders Markdown: it splits the text into blocks, sanitizes the HTML and draws charts where they are allowed.',
    facts: [fact('Loaded on first use', 'marked and DOMPurify'), fact('Charts', 'only with the charts prop')],
    notes: ['Only the assistant\'s conversation passes charts. Elsewhere an echarts block is shown as code.'],
    sources: ['ui/src/components/assistant/AssistantMarkdown.vue'],
  },
  {
    id: 'ui-marked', name: 'marked', kind: 'external', icon: 'package', module: 'ui/rendered-text',
    summary: 'The Markdown library: it makes tokens of the text and HTML of the tokens.',
    sources: ['ui/src/components/assistant/AssistantMarkdown.vue', 'ui/package.json'],
  },
  {
    id: 'ui-autolink', name: 'App links', kind: 'service', icon: 'cable', status: 'optional', module: 'ui/rendered-text',
    needs: 'setAppLinkSchemes() with at least one scheme.',
    summary: 'Makes links of bare addresses in the schemes the app named.',
    notes: ['It looks only at text a reader sees as text: never in code, raw HTML or the text of a link.'],
    sources: ['ui/src/lib/autolink.ts'],
  },
  {
    id: 'ui-sanitize', name: 'sanitizeHTML()', kind: 'service', icon: 'shield-check', module: 'ui/rendered-text',
    summary: 'The one sanitizer for every text an app renders as HTML.',
    facts: [fact('Library', 'DOMPurify, html profile'), fact('Its own rules', 'classes, links, images and media')],
    notes: ['Showing a text asks nothing of another host and changes nothing outside the text.', 'SANITIZE_CONFIG alone is not the whole rule: the class and address rules are a hook that sanitizeHTML adds.', 'The hook is added for each call and removed by reference, so another user of the same DOMPurify is not changed by it.'],
    sources: ['ui/src/lib/sanitize.ts'],
  },
  {
    id: 'ui-chart-option', name: 'safeChartOption()', kind: 'service', icon: 'shield-check', module: 'ui/rendered-text',
    summary: 'Reduces a chart a model wrote to the parts that only draw.',
    facts: [fact('Drops', 'text formatters, links, image addresses, anything not JSON')],
    sources: ['ui/src/components/assistant/chartOption.ts'],
  },
  {
    id: 'ui-chart', name: 'Assistant chart', kind: 'service', icon: 'chart', module: 'ui/rendered-text',
    summary: 'Draws an echarts block of a reply as SVG in the theme\'s colors.',
    notes: ['Its tooltips are drawn as rich text, never as HTML.', 'A block that is not closed yet, while the reply streams in, shows a placeholder.'],
    sources: ['ui/src/components/assistant/AssistantChart.vue'],
  },
  {
    id: 'ui-page-html', name: 'The transcript', kind: 'person', icon: 'message', module: 'ui/rendered-text',
    summary: 'The page the reader sees, where the sanitized HTML and the charts are put.',
    sources: ['ui/src/components/assistant/AssistantMarkdown.vue'],
  },

  // Documentation gate
  {
    id: 'ui-docs-gate', name: 'DocsGate', kind: 'service', icon: 'lock', module: 'ui/docs-gate',
    summary: 'The page that opens a documentation session with the user\'s bearer and goes on to the page asked for.',
    sources: ['ui/src/components/DocsGate.vue'],
  },
  {
    id: 'ui-docs-session', name: 'Docs session helpers', kind: 'service', icon: 'key', module: 'ui/docs-gate',
    summary: 'openDocsSession, closeDocsSession and docsTarget: the browser\'s half of the documentation session.',
    notes: ['docsTarget takes only a path under the base, so the gate cannot send a reader to another site.'],
    sources: ['ui/src/lib/docsSession.ts'],
  },
  {
    id: 'ui-docs-handler', name: 'Docs handler', kind: 'service', icon: 'server', status: 'optional', module: 'platform/docsite',
    needs: 'docsite.Handler mounted on the product\'s UI server.',
    summary: 'The platform\'s Go handler that serves the built site to a browser with a session cookie.',
    facts: [fact('Cookie', 'HttpOnly, SameSite=Lax, for the site\'s path'), fact('Lasts', 'as long as the token, at most 24 hours')],
    sources: ['docsite/handler.go', 'docsite/session.go', 'docs/DOCSITE.md'],
  },
  {
    id: 'ui-docs-dist', name: 'Built site', kind: 'store', icon: 'folder', status: 'optional', module: 'ui/docs-gate',
    needs: 'A docs/ Starlight project in the product.',
    summary: 'docs/dist: the static pages and the search index, embedded in the product\'s binary.',
    sources: ['docs/DOCSITE.md'],
  },

  // Releases
  {
    id: 'ui-tag', name: 'Release tag', kind: 'store', icon: 'tags', module: 'ui/releases',
    summary: 'A tag v0.x.y on main: the release of the Go module and of the kit, under one version.',
    notes: ['The tag decides the version. The one in ui/package.json is informational.'],
    sources: ['.github/workflows/release.yml', 'ui/package.json'],
  },
  {
    id: 'ui-test-job', name: 'Test workflow', kind: 'service', icon: 'checklist', module: 'ui/releases',
    summary: 'On a push to main or a pull request: the kit\'s type check and tests, then the admin console\'s tests and build.',
    sources: ['.github/workflows/test.yml'],
  },
  {
    id: 'ui-release-job', name: 'publish-ui', kind: 'service', icon: 'rocket', module: 'ui/releases',
    summary: 'On a tag: installs, type-checks and tests the kit, takes the version from the tag and publishes.',
    facts: [fact('Trigger', 'a pushed tag v*'), fact('Node', '22')],
    sources: ['.github/workflows/release.yml'],
  },
  {
    id: 'ui-registry', name: 'npm registry', kind: 'external', icon: 'package', module: 'ui/releases',
    summary: 'The public registry the kit is published to and product consoles install it from.',
    sources: ['.github/workflows/release.yml'],
  },
  {
    id: 'ui-version-label', name: 'VersionLabel', kind: 'service', icon: 'milestone', module: 'ui/releases',
    summary: 'Shows the release this tab was loaded from, and offers a reload once the server runs another.',
    notes: ['Nothing reloads by itself for a version alone.', 'Against a server without the route it shows nothing.'],
    sources: ['ui/src/components/VersionLabel.vue', 'ui/src/lib/buildVersion.ts'],
  },
  {
    id: 'ui-stale-build', name: 'recoverFromStaleBuild()', kind: 'service', icon: 'sync', module: 'ui/releases',
    summary: 'Loads an address from the server when the page file it needs is gone since an upgrade.',
    facts: [fact('Again for one address', 'after 60 seconds')],
    notes: ['Without sessionStorage it does not reload: nothing could guard against a loop.', 'An error of the page\'s own code is left alone.'],
    sources: ['ui/src/lib/staleBuild.ts', 'admin/ui/src/router.ts'],
  },
  {
    id: 'ui-console-server', name: 'Console server', kind: 'service', icon: 'server', module: 'platform/console',
    summary: 'The server a console\'s files come from, which also answers the release it runs.',
    facts: [fact('Files', 'server.SPAHandler', true), fact('Version', 'server.VersionHandler', true)],
    notes: ['A missing script or style file is a 404 and never the application\'s page, so the browser sees a failed load it can act on.'],
    sources: ['server/spa.go', 'server/version.go'],
  },
]
