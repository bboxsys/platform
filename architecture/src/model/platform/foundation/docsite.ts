import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, reply, self } from '../../build'

export const docsite: Module = {
  id: 'docsite',
  title: 'Documentation sites',
  group: 'Operations',
  icon: 'book',
  summary: 'A product\'s documentation inside its binary: served behind its own sign-in, and searched by its assistant.',
  artifacts: [
    {
      type: 'graph',
      id: 'pieces',
      title: 'One build, two readers',
      summary: 'People read the pages in a browser. The assistant reads the same pages as sections.',
      zones: [{ id: 'z-product' }],
      nodes: [
        ...nodes('browser', 'ui-kit'),
        ...inZone('z-product', 'fd-docs-site', 'fd-docsite-load', 'fd-docsite-handler', 'fd-docs-gate', 'fd-docsearch', 'assistant', 'admin-store'),
      ],
      relations: [
        rel('theme', 'ui-kit', 'fd-docs-site', 'theme and settings', 'The site takes the product\'s brand file, so it looks like the product\'s console.'),
        rel('load', 'fd-docsite-load', 'fd-docs-site', 'parses', 'Once, at the start. Menus, scripts and buttons are left out.'),
        rel('open', 'browser', 'fd-docsite-handler', 'opens a page', 'From a link, a bookmark or an answer of the assistant.'),
        rel('serve', 'fd-docsite-handler', 'fd-docs-site', 'serves', 'To a browser with a session.'),
        rel('gate', 'fd-docsite-handler', 'fd-docs-gate', 'no session', 'A page request is sent there. A request for a script or a picture is answered 401.'),
        rel('session', 'fd-docs-gate', 'fd-docsite-handler', 'POST _session', 'With the bearer of the signed-in user.'),
        rel('users', 'fd-docsite-handler', 'admin-store', 'still valid?', 'With a user lookup, a session ends as soon as its user is gone or revoked.', { status: 'optional' }),
        rel('corpus', 'fd-docsearch', 'fd-docsite-load', 'searches', 'Keywords first, and vectors where there is an embedding credential.'),
        rel('tools', 'assistant', 'fd-docsearch', 'search, read', 'It cites the address of each section it used.'),
      ],
    },
    {
      type: 'sequence',
      id: 'session',
      title: 'A page is opened for the first time',
      summary: 'A link carries no bearer. The gate gets a cookie for the documentation from the sign-in the console already has.',
      participants: ['user', 'browser', 'fd-docsite-handler', 'fd-docs-gate', 'admin-store'],
      frames: [
        { tag: 'alt', title: 'Not allowed', from: 5, to: 5 },
        { tag: 'else', title: 'Allowed', from: 6, to: 8 },
      ],
      messages: [
        call('user', 'browser', 'follow a link', 'To a page under the documentation\'s path.'),
        call('browser', 'fd-docsite-handler', 'GET the page', 'Without a session.'),
        reply('fd-docsite-handler', 'browser', '302 to the gate', 'With the address that was asked for. A visitor who is not signed in signs in first.'),
        call('fd-docs-gate', 'fd-docsite-handler', 'POST _session', 'The console\'s page sends the bearer.'),
        call('fd-docsite-handler', 'admin-store', 'who is this?', 'The signature, a trusted account, an expiry, and a user on record.'),
        reply('fd-docsite-handler', 'fd-docs-gate', '401 or 403', 'The gate says why, and offers to try again.'),
        reply('fd-docsite-handler', 'browser', '204 and a cookie', 'The cookie is a random id. The identity stays in the server\'s memory.', [
          fact('Cookie', 'HttpOnly, SameSite=Lax', true),
          fact('Sent to', 'The documentation\'s path alone'),
        ]),
        call('browser', 'fd-docsite-handler', 'GET the page', 'The gate goes on to the address that was asked for.'),
        reply('fd-docsite-handler', 'browser', 'the page', 'Not cached without asking again. Files whose name has a hash are cached for a year.'),
      ],
    },
    {
      type: 'sequence',
      id: 'question',
      title: 'The assistant looks something up',
      summary: 'Both tools only read. They are offered to other programs over MCP as well.',
      participants: ['user', 'assistant', 'fd-docsearch', 'fd-docsite-load'],
      messages: [
        call('user', 'assistant', 'How do I ...?', 'Its instructions tell it to look in the documentation first when asked how the product works.'),
        call('assistant', 'fd-docsearch', 'docs_search', 'At most 10 sections.'),
        call('fd-docsearch', 'fd-docsite-load', 'keywords', 'A configuration key or a path is matched whole and by its parts.'),
        reply('fd-docsite-load', 'fd-docsearch', 'ranked sections', 'With an excerpt around the first word found.'),
        self('fd-docsearch', 'join the rankings', 'With the vector ranking, when there is one. If that fails the keyword ranking answers.'),
        reply('fd-docsearch', 'assistant', 'sections and addresses', 'Each with its heading path.'),
        call('assistant', 'fd-docsearch', 'docs_read', 'The whole section, or the outline of a page.', [fact('Most', '24,000 characters')]),
        reply('assistant', 'user', 'an answer with links', 'It says so when the documentation does not cover the question.'),
      ],
    },
  ],
}
