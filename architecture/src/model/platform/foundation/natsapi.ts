import type { Module } from '../../types'
import { call, fact, inZone, rel, reply, self, send } from '../../build'

export const natsapi: Module = {
  id: 'natsapi',
  title: 'The API over NATS',
  group: 'Foundation',
  icon: 'router',
  summary: 'A service\'s HTTP API over NATS messages, for callers that can reach the controller and nothing else.',
  artifacts: [
    {
      type: 'graph',
      id: 'bridge',
      title: 'The bridge',
      summary: 'A caller keeps its HTTP client and a service keeps its router. In between are messages in one NATS account.',
      zones: [{ id: 'z-host' }, { id: 'z-product' }],
      nodes: [
        ...inZone('z-host', 'agent', 'fd-natsapi-transport'),
        ...inZone('z-product', 'controller', 'fd-natsapi-service', 'fd-server', 'fd-auth', 'admin', 'fd-collectors', 'product-service', 'fd-follow-accounts'),
      ],
      relations: [
        rel('uses', 'agent', 'fd-natsapi-transport', 'HTTP client', 'An agent knows the controller\'s address and has credentials of its own. It needs no address of any service.'),
        rel('publish', 'fd-natsapi-transport', 'controller', 'request', 'One message, with the method and the resource in its subject.', { facts: [fact('Subject', 'api.{service}.{METHOD}.{resource}', true)] }),
        rel('deliver', 'controller', 'fd-natsapi-service', 'to one instance', 'Instances of a service share a queue group, so one of them gets it.'),
        rel('dispatch', 'fd-natsapi-service', 'fd-server', 'HTTP request', 'To the whole handler of the service, with X-Transport set.'),
        rel('check', 'fd-server', 'fd-auth', 'the same check', 'The bearer in the message is checked as over HTTPS.'),
        rel('admin-col', 'admin', 'fd-collectors', 'serves through', 'The admin server is served on the collectors\' connection in every account.'),
        rel('col-svc', 'fd-collectors', 'fd-natsapi-service', 'admin_service', 'So any identity of any account can reach it.'),
        rel('prod-follow', 'product-service', 'fd-follow-accounts', 'uses', 'When it serves more than one tenant.', { status: 'optional' }),
        rel('follow-svc', 'fd-follow-accounts', 'fd-natsapi-service', 'one per account', 'Accounts are apart from one another, so each needs a connection.', { status: 'optional' }),
      ],
    },
    {
      type: 'sequence',
      id: 'request',
      title: 'One request',
      summary: 'Every message of the exchange carries a token only the two sides know. Neither takes a message without it.',
      participants: ['agent', 'fd-natsapi-transport', 'fd-natsapi-service', 'fd-server'],
      frames: [
        { tag: 'opt', title: 'A body larger than one message', from: 3, to: 4 },
        { tag: 'loop', title: 'Until the answer is whole', from: 6, to: 6 },
      ],
      messages: [
        call('agent', 'fd-natsapi-transport', 'Do(request)', 'An ordinary request to a nats address.', [fact('Address', 'nats://admin_service/api/v1/users', true)]),
        self('fd-natsapi-transport', 'inbox and token', 'Both random, both for this request alone.', [fact('Token', '22 characters')]),
        call('fd-natsapi-transport', 'fd-natsapi-service', 'the request', 'Headers, the whole path and as much of the body as fits.', [
          fact('Headers', 'X-Path, X-Reply-Token', true),
        ]),
        call('fd-natsapi-service', 'fd-natsapi-transport', 'next piece?', 'The service pulls the rest at its own pace.', [fact('Header', 'X-Body-Stream', true)]),
        reply('fd-natsapi-transport', 'fd-natsapi-service', 'a piece', 'Into an inbox of the service\'s.'),
        call('fd-natsapi-service', 'fd-server', 'ServeHTTP', 'After the path was checked against the subject, and the account against the connection.'),
        send('fd-natsapi-service', 'fd-natsapi-transport', 'part of the answer', 'As the handler writes it. The first has the status, each has its number.', [
          fact('Headers', 'X-Status, X-Seq', true),
          fact('Wait for each', '30 s'),
        ]),
        send('fd-natsapi-service', 'fd-natsapi-transport', 'the end', 'A missing number ends the body with an error, never with a gap.', [fact('Header', 'X-End', true)]),
        reply('fd-natsapi-transport', 'agent', 'the response', 'It can be read while it still arrives.'),
      ],
    },
    {
      type: 'sequence',
      id: 'trouble',
      title: 'A caller leaves, a connection drops',
      summary: 'NATS does not tell a service that its caller is gone, and an answer sent while the caller is away is lost. The bridge deals with both.',
      participants: ['agent', 'fd-natsapi-transport', 'controller', 'fd-natsapi-service'],
      frames: [
        { tag: 'alt', title: 'The caller stops', from: 0, to: 3 },
        { tag: 'else', title: 'The connection dropped during a read', from: 4, to: 6 },
      ],
      messages: [
        call('agent', 'fd-natsapi-transport', 'cancel', 'Its context ends, or it closes the body early.'),
        send('fd-natsapi-transport', 'controller', 'the token', 'One empty message.', [fact('Subject', 'api.{service}.CANCEL', true)]),
        send('controller', 'fd-natsapi-service', 'to every instance', 'No queue group: the publisher cannot know which instance has the request.'),
        self('fd-natsapi-service', 'end the handler', 'Its context ends and nothing more is published. A cancel that comes first is kept for 10 s.'),
        send('controller', 'fd-natsapi-transport', 'connected again', 'After a drop. The answer may have been sent in between.'),
        self('fd-natsapi-transport', 'wait 250 ms', 'For an answer that is still on its way.'),
        call('fd-natsapi-transport', 'fd-natsapi-service', 'the read again', 'Once, for a GET or HEAD alone, with a new inbox and token. A write is never sent twice.'),
      ],
    },
    {
      type: 'reference',
      id: 'refusals',
      title: 'What the bridge refuses',
      summary: 'Before the service\'s handler runs. Everything else is answered by the service.',
      columns: [
        { key: 'case', label: 'Case' },
        { key: 'answer', label: 'Answer', mono: true },
      ],
      rows: [
        { id: 'inbox', element: 'fd-natsapi-service', cells: { case: 'The reply address is not an inbox', answer: 'none' }, summary: 'Otherwise a caller could have the service publish on any subject. The request line has the reason.' },
        { id: 'token', element: 'fd-natsapi-service', cells: { case: 'No reply token', answer: '400' }, summary: 'The token binds the answer to the caller.' },
        { id: 'subject', element: 'fd-natsapi-service', cells: { case: 'The path is not the subject\'s resource', answer: '400' }, summary: 'A JWT can limit a caller to some subjects, and the path must not get around that.' },
        { id: 'account', element: 'fd-natsapi-service', cells: { case: 'Another account is named', answer: '403' }, summary: 'The connection\'s account is the only one. The header is filled in when it is missing.' },
        { id: 'stream', element: 'fd-natsapi-service', cells: { case: 'The body\'s address is not an inbox', answer: '400' }, summary: 'For the same reason as the reply address.' },
        { id: 'none', element: 'fd-natsapi-transport', cells: { case: 'Nobody serves the name in this account', answer: 'natsapi.ErrNoService' }, summary: 'Said at once by the controller, without a wait.' },
      ],
    },
    {
      type: 'reference',
      id: 'subjects',
      title: 'The platform\'s subjects',
      summary: 'The subjects of the foundation. Each is inside one account.',
      columns: [
        { key: 'subject', label: 'Subject', mono: true },
        { key: 'who', label: 'Published by' },
        { key: 'for', label: 'For' },
      ],
      rows: [
        { id: 'api', element: 'fd-natsapi-service', cells: { subject: 'api.{service}.{METHOD}.{resource}', who: 'A caller', for: 'A request' }, summary: 'The resource is the first part of the path after /api/v1/.' },
        { id: 'cancel', element: 'fd-natsapi-service', cells: { subject: 'api.{service}.CANCEL', who: 'A caller', for: 'The end of a request' }, summary: 'It carries the request\'s token.' },
        { id: 'srv', element: 'fd-natsapi-service', cells: { subject: '$SRV.PING, $SRV.INFO, $SRV.STATS', who: 'A caller', for: 'Finding services' }, summary: 'The discovery subjects of NATS micro services, answered by the bridge itself.', sources: ['natsapi/discovery.go'] },
        { id: 'log', element: 'fd-logger', cells: { subject: 'sys.log.{service}.{publicKey}', who: 'A logger', for: 'Log lines' }, summary: 'The key is the publisher\'s, which signs the line with it, so nobody can write a line of their own under the name of one that signs.', sources: ['logentry/logentry.go'] },
        { id: 'metrics', element: 'fd-metrics-publisher', cells: { subject: 'sys.metrics.{service}', who: 'A process with stores', for: 'Store metrics' }, summary: 'One message for each store and reading.', sources: ['storemetrics/storemetrics.go'] },
        { id: 'tenant', element: 'fd-follow-accounts', cells: { subject: 'tenant.notify.created, .updated, .deleted', who: 'The admin server', for: 'Changes of accounts' }, summary: 'Services in other processes follow them to trust a new account and drop a deleted one.', sources: ['admin/client/messages.go'] },
        { id: 'claims', element: 'fd-claims-push', cells: { subject: '$SYS.REQ.ACCOUNT.{id}.CLAIMS.UPDATE', who: 'The admin server', for: 'A changed account JWT' }, summary: 'In the system account.', sources: ['admin/jetstream.go'] },
      ],
    },
  ],
}
