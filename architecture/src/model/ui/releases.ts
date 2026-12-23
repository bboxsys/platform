// How a kit release is made, and how an open tab learns of a new console.
import type { Module } from '../types'
import { call, fact, inZone, nodes, rel, reply, self, send } from '../build'

export const releases: Module = {
  id: 'releases',
  title: 'Releases and upgrades',
  group: 'Operations',
  icon: 'rocket',
  summary: 'One tag releases the Go module and the kit. A tab left open across an upgrade finds its own way to the new console.',
  artifacts: [
    {
      type: 'graph',
      id: 'release',
      title: 'From a tag to a console',
      summary: 'The kit is checked and published by the platform\'s tag. The admin console needs no release: it is built from the same checkout.',
      zones: nodes('z-ui-ci', 'z-clients'),
      nodes: [
        ...nodes('ui-kit', 'ui-tag', 'ui-registry'),
        ...inZone('z-ui-ci', 'ui-test-job', 'ui-release-job'),
        ...inZone('z-clients', 'admin-console', 'ui-product-console'),
      ],
      relations: [
        rel('test', 'ui-kit', 'ui-test-job', 'push, PR', 'Type check and tests of the kit.'),
        rel('test-admin', 'ui-test-job', 'admin-console', 'builds', 'The console\'s build type-checks the kit as an app sees it.'),
        rel('tag', 'ui-kit', 'ui-tag', 'tagged', 'On main. Go consumers fetch the module by the same tag.'),
        rel('trigger', 'ui-tag', 'ui-release-job', 'starts', 'A pushed tag v*.'),
        rel('publish', 'ui-release-job', 'ui-registry', 'npm publish', 'Public, under the version of the tag.'),
        rel('install', 'ui-registry', 'ui-product-console', 'npm install', 'A product raises its Go module and its kit to the same release.'),
        rel('path', 'ui-kit', 'admin-console', 'by path', 'The console links the folder beside it.'),
      ],
      steps: [
        { relation: 'test', title: 'Checked on main', summary: 'The kit\'s type check and tests, then the admin console\'s tests and build.' },
        { relation: 'tag', title: 'Tagged', summary: 'One tag for the Go module and the kit, so types and routes match by version.' },
        { relation: 'trigger', title: 'Release starts', summary: 'It installs, type-checks and tests the kit again before anything is published.' },
        { relation: 'publish', title: 'Published', summary: 'The version is written from the tag without its v, whatever package.json says.' },
        { relation: 'install', title: 'Taken by a product', summary: 'The product installs the release, builds its console and embeds it in its binary.' },
      ],
    },
    {
      type: 'sequence',
      id: 'new-version',
      title: 'A tab left open across an upgrade',
      summary: 'The first answer is the console in this tab. A later one that differs means the server has a newer console.',
      participants: ['user', 'ui-version-label', 'ui-console-server'],
      messages: [
        call('ui-version-label', 'ui-console-server', 'GET /api/v1/version', 'When the page loads, without a sign-in and never cached.'),
        reply('ui-console-server', 'ui-version-label', 'version, commit, built', 'A console is part of the binary it was loaded from, so this is the tab\'s own release. No answer shows nothing.'),
        call('ui-version-label', 'ui-console-server', 'GET /api/v1/version', 'Every five minutes while the page is seen, and whenever it comes back into view.'),
        reply('ui-console-server', 'ui-version-label', 'another release', 'Another version, or the same version with another commit.'),
        self('ui-version-label', 'offer a reload', 'The label becomes the button "Reload for" and the new version.'),
        call('user', 'ui-version-label', 'click', 'The user chooses the moment: nothing reloads by itself for a version alone.'),
        call('ui-version-label', 'ui-console-server', 'reload', 'The new console.'),
      ],
      frames: [{ tag: 'loop', title: 'while the tab is open', from: 2, to: 3 }],
    },
    {
      type: 'sequence',
      id: 'missing-file',
      title: 'A page file gone since an upgrade',
      summary: 'A page\'s file is loaded on its first visit. After an upgrade the old file is gone, and without help the click does nothing.',
      participants: ['user', 'ui-app-shell', 'ui-console-server', 'ui-stale-build', 'ui-session-storage'],
      messages: [
        call('user', 'ui-app-shell', 'open a page', 'One not opened in this tab before.'),
        call('ui-app-shell', 'ui-console-server', 'import the file', 'By the name the old build gave it.'),
        reply('ui-console-server', 'ui-app-shell', '404', 'Never the application\'s own page, which the browser would try to run as a script.'),
        call('ui-app-shell', 'ui-stale-build', 'router.onError', 'It knows a failed load by the messages of the browsers and of Vite. Any other error is the page\'s own.'),
        call('ui-stale-build', 'ui-session-storage', 'last reload', 'Was this address reloaded in the past 60 seconds?'),
        send('ui-stale-build', 'ui-session-storage', 'remember', 'The address and the time, before the reload.'),
        call('ui-stale-build', 'ui-console-server', 'load the address', 'The page the user asked for, from the new build.'),
        reply('ui-stale-build', 'ui-app-shell', 'leave it', 'The file is missing from the new build too, or the server is down: no loop of reloads.'),
      ],
      frames: [
        { tag: 'alt', title: 'not lately', from: 5, to: 6 },
        { tag: 'alt', title: 'already tried', from: 7, to: 7 },
      ],
    },
    {
      type: 'reference',
      id: 'checks',
      title: 'Checks',
      summary: 'What a change to the kit has to pass, and where each check runs.',
      columns: [
        { key: 'check', label: 'Check' },
        { key: 'command', label: 'Command', mono: true },
        { key: 'runs', label: 'Runs' },
      ],
      rows: [
        { id: 'types', cells: { check: 'Types of the kit', command: 'npm run typecheck', runs: 'Main, pull requests, release' }, summary: 'vue-tsc without output, in ui/.', sources: ['ui/package.json', '.github/workflows/test.yml', '.github/workflows/release.yml'] },
        { id: 'tests', cells: { check: 'Tests of the kit', command: 'npm test', runs: 'Main, pull requests, release' }, summary: 'vitest over the .spec.ts files beside what they test, in ui/.', facts: [fact('Page', 'happy-dom. The sanitizer\'s specs name jsdom')], sources: ['ui/vitest.config.ts', 'ui/src/lib/sanitize.spec.ts'] },
        { id: 'admin-tests', cells: { check: 'Tests of the admin console', command: 'npm test', runs: 'Main, pull requests' }, summary: 'In admin/ui/.', sources: ['.github/workflows/test.yml', 'admin/ui/package.json'] },
        { id: 'admin-build', cells: { check: 'Build of the admin console', command: 'npm run build', runs: 'Main, pull requests' }, summary: 'It compiles the kit as a consumer does, with the consumer\'s compiler settings.', sources: ['.github/workflows/test.yml', 'admin/ui/package.json'] },
      ],
    },
  ],
}
