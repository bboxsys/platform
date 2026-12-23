import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, reply, self, send } from '../../build'

export const release: Module = {
  id: 'release',
  title: 'Tests and releases',
  group: 'Operations',
  icon: 'rocket',
  summary: 'How a change is tested, how one tag releases the Go module and the UI kit together, and how a product takes them.',
  artifacts: [
    {
      type: 'graph',
      id: 'pipeline',
      title: 'From a change to a product',
      summary: 'A push is tested. A tag is the release: the Go module needs nothing more, and a workflow publishes the kit.',
      zones: [{ id: 'z-fd-ci' }, { id: 'z-outside' }],
      nodes: [
        ...nodes('fd-maintainer', 'fd-repo', 'fd-consumer'),
        ...inZone('z-fd-ci', 'fd-ci-go', 'fd-ci-ui', 'fd-ci-secrets', 'fd-ci-publish'),
        ...inZone('z-outside', 'fd-npm'),
      ],
      relations: [
        rel('push', 'fd-maintainer', 'fd-repo', 'push, then tag', 'The change first. The tag goes on main.'),
        rel('go', 'fd-repo', 'fd-ci-go', 'push or pull request', 'On main and on every pull request.'),
        rel('ui', 'fd-repo', 'fd-ci-ui', 'push or pull request', 'The kit and the console, side by side with the Go tests.'),
        rel('sec', 'fd-repo', 'fd-ci-secrets', 'push or pull request', 'The whole history, each time.'),
        rel('tag', 'fd-repo', 'fd-ci-publish', 'a version tag', 'Only a tag that starts with v runs it.'),
        rel('npm', 'fd-ci-publish', 'fd-npm', 'publishes', 'Under the version of the tag.'),
        rel('module', 'fd-consumer', 'fd-repo', 'go get', 'The Go module, by its tag.'),
        rel('kit', 'fd-consumer', 'fd-npm', 'npm install', 'The kit at the same version. It is source, which the product\'s own build compiles.'),
      ],
    },
    {
      type: 'sequence',
      id: 'tag',
      title: 'A release',
      summary: 'The version is written once, in the tag. The kit\'s package file in the repository is not raised for it.',
      participants: ['fd-maintainer', 'fd-repo', 'fd-ci-publish', 'fd-npm'],
      messages: [
        call('fd-maintainer', 'fd-repo', 'push main', 'The tests run on it.'),
        call('fd-maintainer', 'fd-repo', 'push the tag', 'From this moment the Go module can be fetched at that version.', [fact('Form', 'v0.x.y', true)]),
        send('fd-repo', 'fd-ci-publish', 'tag pushed', 'The workflow checks out the tag.'),
        self('fd-ci-publish', 'type-check and test', 'The kit alone. A failure here leaves the Go module released and the kit not.'),
        self('fd-ci-publish', 'version from the tag', 'Without its first letter, and without a commit.'),
        call('fd-ci-publish', 'fd-npm', 'publish', 'As a public package.'),
      ],
    },
    {
      type: 'sequence',
      id: 'take',
      title: 'A product takes a release',
      summary: 'Two versions to raise, one for each half. The upgrade guide says what else to look at.',
      participants: ['fd-maintainer', 'fd-consumer', 'fd-repo', 'fd-npm'],
      messages: [
        call('fd-maintainer', 'fd-consumer', 'develop against a checkout', 'With a local go.work the product builds with a platform change before it is released.'),
        call('fd-consumer', 'fd-repo', 'go get', 'With GOWORK=off, so that the version in go.mod is the one that counts.'),
        reply('fd-repo', 'fd-consumer', 'the module', 'Its version is in the product\'s go.mod.'),
        call('fd-consumer', 'fd-npm', 'npm install', 'The kit at the same version.'),
        reply('fd-npm', 'fd-consumer', 'the kit', 'Its version is in the product\'s package.json.'),
        self('fd-consumer', 'build', 'The product\'s console, then the binary with both consoles in it.', [fact('Tags', 'ui, adminui', true)]),
      ],
    },
    {
      type: 'reference',
      id: 'jobs',
      title: 'The jobs of the workflows',
      summary: 'What runs, and on what.',
      columns: [
        { key: 'job', label: 'Job', mono: true },
        { key: 'on', label: 'Runs on' },
        { key: 'does', label: 'Does' },
      ],
      rows: [
        { id: 'admin', element: 'fd-ci-go', cells: { job: 'go (admin)', on: 'Push to main, pull request', does: 'The admin package' }, summary: 'Every shard builds the whole module, then vets and tests its own packages.', sources: ['.github/workflows/test.yml'] },
        { id: 'gateway', element: 'fd-ci-go', cells: { job: 'go (ai/gateway)', on: 'Push to main, pull request', does: 'The model gateway' }, summary: 'On its own, beside the others. One shard that fails does not stop the rest.', sources: ['.github/workflows/test.yml'] },
        { id: 'rest', element: 'fd-ci-go', cells: { job: 'go (rest)', on: 'Push to main, pull request', does: 'Every other package' }, summary: 'A new package is in this shard without a change to the workflow.', sources: ['.github/workflows/test.yml'] },
        { id: 'ui', element: 'fd-ci-ui', cells: { job: 'ui', on: 'Push to main, pull request', does: 'The kit, then the admin console' }, summary: 'Neither needs the package registry for the kit: the console links it by path.', sources: ['.github/workflows/test.yml'] },
        { id: 'secrets', element: 'fd-ci-secrets', cells: { job: 'secrets', on: 'Push to main, pull request', does: 'The scan for secrets' }, summary: 'Findings known not to be secrets are listed in a file of the repository.', sources: ['.github/workflows/test.yml'] },
        { id: 'publish', element: 'fd-ci-publish', cells: { job: 'publish-ui', on: 'A version tag', does: 'The kit, to the registry' }, summary: 'The one job that has a secret.', sources: ['.github/workflows/release.yml'] },
      ],
    },
  ],
}
