import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, self } from '../../build'

export const serviceIdentitiesModule: Module = {
  id: 'service-identities',
  title: 'Service identities',
  group: 'Identity and trust',
  icon: 'server',
  summary: 'How a program gets an identity, and how its credentials stay current without anyone\'s help.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'A service inside the admin server\'s process holds a session that renews itself. One outside gets a credentials file or an API key, with less in it, since what leaves the process can be copied.',
      zones: [{ id: 'z-product' }],
      nodes: [
        ...inZone('z-product', 'admin', 'id-service-session', 'id-nats-client', 'product-service', 'controller'),
        ...nodes('id-credentials-file', 'id-apikey', 'id-program'),
      ],
      relations: [
        rel('mint', 'admin', 'id-service-session', 'mints', 'NewServiceSession makes the account and the service on first use. NewServiceSessionByID makes the service and never the account.'),
        rel('attach', 'id-service-session', 'id-nats-client', 'keeps current', 'Attach: at each renewal the client gets the new JWT and reconnects.'),
        rel('connect', 'id-nats-client', 'controller', 'connects', 'With the JWT and the seed.'),
        rel('token', 'id-service-session', 'product-service', 'Token()', 'The current JWT, for a service that calls another one over HTTP. It fails once it has expired and could not be renewed.'),
        rel('file', 'admin', 'id-credentials-file', 'mints', 'When an administrator downloads it. Nothing keeps a copy.'),
        rel('key', 'admin', 'id-apikey', 'makes', 'For a service that only calls the API.'),
        rel('p-file', 'id-credentials-file', 'id-program', 'NATS', 'The file holds the JWT and the seed.'),
        rel('p-key', 'id-apikey', 'id-program', 'HTTP', 'The key is the whole credential.'),
      ],
    },
    {
      type: 'graph',
      id: 'processes',
      title: 'A service in a process of its own',
      summary: 'A product may run a service beside the process that hosts the admin server. The host says at its start which processes there are and what each of their identities may do; nothing a process sends adds to it.',
      zones: [{ id: 'z-product' }, { id: 'z-id-process' }],
      nodes: [
        ...inZone('z-product', 'admin', 'id-capabilities'),
        ...inZone('z-id-process', 'id-installation', 'id-auth'),
        ...nodes('user'),
      ],
      relations: [
        rel('named', 'admin', 'id-capabilities', 'SetServiceProcesses', 'The host\'s method and no route: the processes, their service identities, and the capabilities of each. The next call replaces them whole.'),
        rel('asks', 'id-installation', 'admin', 'its own bearer', 'Over HTTPS. A route that names a capability asks whether the identity of the bearer holds it, and answers everybody else 403.'),
        rel('held', 'id-capabilities', 'admin', 'held or not', 'By the account that signed the token and the key it names. The service must be on record at the request.'),
        rel('request', 'user', 'id-auth', 'JWT', 'A person calls the service directly. The service checks the signature itself.'),
        rel('whose', 'id-auth', 'id-installation', 'whose is it?', 'By the public key; the token stays where it is. When the admin server does not answer, the request is a 503 and never a 401.'),
      ],
    },
    {
      type: 'sequence',
      id: 'renewal',
      title: 'A session renews itself',
      summary: 'The JWT lasts a day and is replaced at half of it, so half a day of trouble passes before anything stops.',
      participants: ['product-service', 'id-service-session', 'admin', 'id-nats-client', 'controller'],
      messages: [
        call('product-service', 'id-service-session', 'NewServiceSession', 'With the names of the account and the service.'),
        call('id-service-session', 'admin', 'mint', 'A JWT for 24 h, and the seed.'),
        call('product-service', 'id-nats-client', 'connect', 'With the session\'s credentials.'),
        call('product-service', 'id-service-session', 'Attach', 'The client, once it is connected.'),
        self('id-service-session', 'wait half the lifetime', 'Twelve hours.'),
        call('id-service-session', 'admin', 'mint again', 'A failure is logged and tried again every minute. A session whose account was deleted fails for good.'),
        call('id-service-session', 'id-nats-client', 'SetJWT, Reconnect', 'On every attached client. One line is logged: the account, the service and the outcome, never the JWT.'),
        call('id-nats-client', 'controller', 'connect again', 'On the new JWT.'),
        call('product-service', 'id-service-session', 'Close', 'Ends the renewal.'),
      ],
      frames: [{ tag: 'loop', title: 'for as long as the session is open', from: 4, to: 7 }],
    },
    {
      type: 'reference',
      id: 'ways',
      title: 'Ways to get credentials',
      summary: 'Each way out of the process is a separate route, with its own answer to who may ask and what they get.',
      columns: [
        { key: 'way', label: 'Way', mono: true },
        { key: 'who', label: 'Who' },
        { key: 'gets', label: 'Gets' },
      ],
      rows: [
        { id: 'session', element: 'id-service-session', cells: { way: 'NewServiceSession', who: 'code in the admin server\'s process', gets: 'a renewing JWT with the service\'s permissions as written' }, summary: 'With no permissions on record it is not restricted within its account.', sources: ['admin/sessions.go', 'user/permissions.go'] },
        { id: 'route', element: 'id-service', cells: { way: 'GET /api/v1/servicecredentials/{accountName}/{serviceName}', who: 'a super administrator', gets: 'the same, for a service in another process' }, summary: 'It never makes an account: an unknown name is 404. An API key is refused.', facts: [fact('Marked', 'x-ai-read-only: false', true)], notes: ['It is a GET that hands out a credential, so a read-only browser of the API does not run it.'], sources: ['admin/server.go'] },
        { id: 'file', element: 'id-credentials-file', cells: { way: 'POST /api/v1/services/{id}/credentials', who: 'an administrator of the account', gets: 'a file with both allow lists' }, summary: 'For a program elsewhere that needs NATS. For a service the host named in a process, a super administrator alone.', sources: ['admin/credentials_file.go'] },
        { id: 'own', element: 'id-credentials-file', cells: { way: 'POST /api/v1/users/me/credentials', who: 'a signed-in user', gets: 'their own file' }, summary: 'For a person who uses NATS from a terminal. It has what their session has.', sources: ['admin/credentials_file.go'] },
        { id: 'key', element: 'id-apikey', cells: { way: 'POST /api/v1/services/{id}/apikeys', who: 'an administrator of the account', gets: 'an API key, once' }, summary: 'For a program that only calls the API.', sources: ['admin/apikeys.go'] },
      ],
    },
  ],
}
