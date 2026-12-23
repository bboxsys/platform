// What the kit is, who uses it, what it ships and what it asks of an app.
import type { Module } from '../types'
import { fact, inZone, nodes, rel } from '../build'

export const overview: Module = {
  id: 'overview',
  title: 'Overview',
  group: 'Overview',
  icon: 'map',
  summary: 'The kit every console is built from: one package of source, compiled by the app that uses it.',
  artifacts: [
    {
      type: 'graph',
      id: 'context',
      title: 'Context',
      summary: 'The kit ships source. Each console compiles it with its own code and runs one copy of every shared library.',
      zones: nodes('z-ui-kit', 'z-clients'),
      nodes: [
        ...inZone('z-ui-kit', 'ui-barrel', 'ui-stylesheets', 'ui-vite', 'ui-starlight'),
        ...inZone('z-clients', 'admin-console', 'ui-product-console'),
        ...nodes('ui-peers', 'ui-docs-project', 'admin', 'product-service', 'assistant'),
      ],
      relations: [
        rel('admin-kit', 'admin-console', 'ui-barrel', 'by path', 'The admin console links the kit from the same repository, so a kit change is in its next build.', { facts: [fact('Dependency', 'file:../../ui', true)] }),
        rel('product-kit', 'ui-product-console', 'ui-barrel', 'npm', 'A product\'s console installs a published release.', { facts: [fact('Package', '@bboxsys/ui', true)] }),
        rel('product-css', 'ui-product-console', 'ui-stylesheets', '@import', 'The console\'s stylesheet imports the theme and then its brand.'),
        rel('product-vite', 'ui-product-console', 'ui-vite', 'vite.config', 'The console\'s Vite configuration uses the kit\'s helpers in development and at build time.'),
        rel('peers', 'ui-barrel', 'ui-peers', 'peers', 'The kit imports Vue, Pinia and the rest from the app\'s own node_modules.'),
        rel('docs-config', 'ui-docs-project', 'ui-starlight', 'docsSite()', 'The documentation site takes its configuration and its theme from the kit.', { status: 'optional' }),
        rel('admin-api', 'admin-console', 'admin', 'HTTPS', 'The admin console calls the server it is served from.'),
        rel('product-signin', 'ui-product-console', 'admin', 'sign-in', 'A product\'s console signs in at the admin server and calls it with the bearer it gets.'),
        rel('product-api', 'ui-product-console', 'product-service', 'HTTPS', 'The same bearer opens the product\'s own services.'),
        rel('assistant', 'admin', 'assistant', 'runs', 'The conversation the kit draws is with an assistant the admin server hosts or relays.', { status: 'optional' }),
      ],
    },
    {
      type: 'reference',
      id: 'entry-points',
      title: 'Entry points',
      summary: 'Everything an app may import. Anything else is inside the kit and can change.',
      columns: [
        { key: 'import', label: 'Import', mono: true },
        { key: 'used', label: 'Used in' },
        { key: 'file', label: 'File', mono: true },
      ],
      rows: [
        { id: 'root', element: 'ui-barrel', cells: { import: '@bboxsys/ui', used: 'Application code', file: 'src/index.ts' }, summary: 'Components, composables, helpers, theme functions, the session store and the wire types.', sources: ['ui/src/index.ts'] },
        { id: 'theme', element: 'ui-theme-css', cells: { import: '@bboxsys/ui/theme.css', used: 'The app\'s stylesheet', file: 'src/theme/theme.css' }, summary: 'Every token for light and dark, the font, and the Tailwind names over them.', sources: ['ui/src/theme/theme.css'] },
        { id: 'blue', element: 'ui-preset', cells: { import: '@bboxsys/ui/brands/blue.css', used: 'The app\'s stylesheet', file: 'src/theme/brands/blue.css' }, summary: 'The blue preset, which is also what the theme alone gives.', sources: ['ui/src/theme/brands/blue.css'] },
        { id: 'orange', element: 'ui-preset', cells: { import: '@bboxsys/ui/brands/orange.css', used: 'The app\'s stylesheet', file: 'src/theme/brands/orange.css' }, summary: 'The orange preset, with a blue highlight.', sources: ['ui/src/theme/brands/orange.css'] },
        { id: 'vite', element: 'ui-vite', cells: { import: '@bboxsys/ui/vite', used: 'vite.config.ts', file: 'src/vite/devProxy.mjs' }, summary: 'The development helpers and the brand token plugin, run by Node.', sources: ['ui/src/vite/devProxy.mjs'] },
        { id: 'starlight', element: 'ui-starlight', cells: { import: '@bboxsys/ui/starlight', used: 'astro.config.mjs', file: 'src/starlight/config.mjs' }, summary: 'docsSite(), the configuration of a product\'s documentation site.', sources: ['ui/src/starlight/config.mjs'] },
        { id: 'starlight-css', element: 'ui-starlight', cells: { import: '@bboxsys/ui/starlight.css', used: 'The documentation site', file: 'src/starlight/theme.css' }, summary: 'The kit\'s palette under Starlight\'s names. docsSite() adds it by itself.', sources: ['ui/src/starlight/theme.css'] },
        { id: 'source', cells: { import: '@bboxsys/ui/src/*', used: 'The @source line of Tailwind', file: 'src/' }, summary: 'The source itself, which Tailwind scans for class names. Application code does not import from it.', sources: ['ui/package.json'] },
      ],
    },
    {
      type: 'reference',
      id: 'peers',
      title: 'Peer dependencies',
      summary: 'What an app installs beside the kit, and what the kit uses each for.',
      columns: [
        { key: 'package', label: 'Package', mono: true },
        { key: 'range', label: 'Range', mono: true },
        { key: 'use', label: 'Used for' },
      ],
      rows: [
        { id: 'vue', cells: { package: 'vue', range: '>=3.5', use: 'Everything' }, summary: 'The framework. Two copies on one page would break shared state, so the app dedupes it.' },
        { id: 'pinia', cells: { package: 'pinia', range: '>=3', use: 'The session store' }, summary: 'createSessionStore defines a Pinia store.', sources: ['ui/src/session/createSessionStore.ts'] },
        { id: 'vueuse', cells: { package: '@vueuse/core', range: '>=13', use: 'Saved state, visibility, sizes' }, summary: 'The appearance, the time range, polling and the assistant\'s last model rest on it.', sources: ['ui/src/theme/useTheme.ts', 'ui/src/composables/usePolling.ts'] },
        { id: 'reka', cells: { package: 'reka-ui', range: '>=2', use: 'Dialogs, menus, selects' }, summary: 'The unstyled parts under the kit\'s primitives.', sources: ['ui/src/ui/'] },
        { id: 'lucide', cells: { package: '@lucide/vue', range: '>=1', use: 'Icons' }, summary: 'The icon set.' },
        { id: 'class-tools', cells: { package: 'clsx, class-variance-authority, tailwind-merge', range: '>=2, >=0.7, >=3', use: 'Class names' }, summary: 'cn() joins class names and lets a later one win.', sources: ['ui/src/lib/utils.ts'] },
        { id: 'markdown', cells: { package: 'marked, dompurify', range: '>=12, >=3', use: 'Rendered text' }, summary: 'Loaded the first time a page renders Markdown, so an app that never does ships neither to its readers.', sources: ['ui/src/components/assistant/AssistantMarkdown.vue'] },
        { id: 'echarts', cells: { package: 'echarts', range: '>=5', use: 'Charts in a reply' }, summary: 'Loaded the first time an assistant\'s reply holds a chart.', sources: ['ui/src/components/assistant/AssistantChart.vue'] },
        { id: 'geist', cells: { package: '@fontsource-variable/geist', range: '>=5', use: 'The font' }, summary: 'theme.css imports it, so the font is served with the app.', sources: ['ui/src/theme/theme.css'] },
        { id: 'starlight', cells: { package: '@astrojs/starlight', range: '>=0.30', use: 'The documentation site' }, summary: 'Optional: only a product with a documentation site installs it.', sources: ['ui/src/starlight/config.mjs'] },
      ],
    },
  ],
}
