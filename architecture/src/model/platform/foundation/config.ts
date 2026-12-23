import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, reply, self } from '../../build'

export const config: Module = {
  id: 'config',
  title: 'Configuration',
  group: 'Foundation',
  icon: 'file-cog',
  summary: 'One file with a section per service: where it is found, how it is read, and what each section is for.',
  artifacts: [
    {
      type: 'graph',
      id: 'reading',
      title: 'From file to service',
      summary: 'The file is read once into one reader. Each service then takes its keys from it by name.',
      zones: [{ id: 'z-product' }],
      nodes: [
        ...nodes('fd-operator', 'config-file'),
        ...inZone('z-product', 'fd-config', 'fd-servicecerts', 'admin', 'controller', 'fd-endpoint-map', 'fd-persister'),
      ],
      relations: [
        rel('write', 'fd-operator', 'config-file', 'writes', 'By hand from a sample, or with -init for a development profile.'),
        rel('find', 'fd-config', 'config-file', 'finds, reads', 'The --config flag wins, then $BBOXSYS_CONFIG, then the default of the profile.'),
        rel('certs', 'fd-config', 'fd-servicecerts', 'security', 'The certificate files and authorities, before any service.'),
        rel('admin', 'fd-config', 'admin', 'admin_server', 'Also the logging, metrics and ai sections.'),
        rel('nats', 'fd-config', 'controller', 'controller', 'Host, port, JetStream and monitoring.'),
        rel('map', 'fd-config', 'fd-endpoint-map', 'app, ports', 'The host name and the ports of the sections become the endpoint map.'),
        rel('change', 'admin', 'fd-persister', 'a changed setting', 'The log level and the number of kept lines can be changed in the console.', { status: 'optional' }),
        rel('back', 'fd-persister', 'config-file', 'writes back', 'So that the change outlives a restart. The host decides whether there is one.', { status: 'optional' }),
      ],
    },
    {
      type: 'sequence',
      id: 'found',
      title: 'Which file is read',
      summary: 'The first answer wins. The directory of the profile is made when it is missing.',
      participants: ['fd-operator', 'fd-config', 'config-file'],
      frames: [
        { tag: 'alt', title: 'A flag', from: 1, to: 1 },
        { tag: 'else', title: 'The environment', from: 2, to: 2 },
        { tag: 'else', title: 'Neither', from: 3, to: 3 },
      ],
      messages: [
        call('fd-operator', 'fd-config', 'start', 'A product asks for a profile of one kind: user, service or test.'),
        self('fd-config', 'the named path', 'A leading ~ is the home directory.', [fact('Flag', '--config', true)]),
        self('fd-config', 'the named path', 'Used when no flag is given.', [fact('Variable', 'BBOXSYS_CONFIG', true)]),
        self('fd-config', 'the profile\'s default', 'A user\'s profile is in the home directory, a service\'s under /etc.', [
          fact('User', '~/.config/blackbox', true),
          fact('Service', '/etc/blackbox', true),
        ]),
        call('fd-config', 'config-file', 'read', 'The extension gives the format: toml, yaml, yml or json.'),
        reply('config-file', 'fd-config', 'keys and values', 'Kept in one reader. No type is filled from them.'),
      ],
    },
    {
      type: 'reference',
      id: 'sections',
      title: 'The sections',
      summary: 'What each section configures. The template type in the config package has every key but those marked as read elsewhere.',
      columns: [
        { key: 'section', label: 'Section', mono: true },
        { key: 'for', label: 'For' },
        { key: 'keys', label: 'Keys to know', mono: true },
      ],
      rows: [
        { id: 'app', cells: { section: 'app', for: 'The installation', keys: 'hostname, root_path, {kind}' }, summary: 'The name the endpoint map is built from and the data directory. A key named after an endpoint kind replaces that service\'s URL.' },
        { id: 'admin', element: 'admin', cells: { section: 'admin_server', for: 'Admin server', keys: 'port, admin_email, messenger, nats_api' }, summary: 'Also the first administrator, e-mail, sign-in providers, invitations and the intermediate authority.', sources: ['config/template.go'] },
        { id: 'controller', element: 'controller', cells: { section: 'controller', for: 'NATS', keys: 'embedded, port, url, jetstream, external_hosts' }, summary: 'An embedded server, or the address of one that runs elsewhere.', sources: ['config/template.go', 'cmd/admin/main.go'] },
        { id: 'security', element: 'fd-servicecerts', cells: { section: 'security', for: 'Certificates', keys: 'cert_file, key_file, ca_file, ca_files' }, summary: 'The pair the servers present and the authorities both sides trust.', notes: ['ca_files and issue_client_certificate are read by the service certificates package and are not in the template.'], sources: ['pki/servicecerts/servicecerts.go'] },
        { id: 'le', element: 'fd-lets-encrypt', cells: { section: 'lets_encrypt', for: 'Issued certificates', keys: 'enabled, domains, challenge_type, apply_to' }, summary: 'Used in place of the certificate files when it is enabled.', sources: ['config/template.go'] },
        { id: 'messenger', element: 'fd-messenger', cells: { section: 'messenger', for: 'NATS client', keys: '' }, summary: 'How the services of the process reach NATS.', sources: ['config/template.go'] },
        { id: 'queue', element: 'fd-queue-server', cells: { section: 'queue_server', for: 'Job queue', keys: 'port, nats_api' }, summary: 'A port turns the queue server on.', sources: ['cmd/admin/queue.go'] },
        { id: 'gateway', element: 'gateway', cells: { section: 'gateway_server', for: 'Model gateway', keys: 'port, nats_api' }, summary: 'A port turns the gateway on. Its section is read by the gateway and is not in the template.', sources: ['cmd/admin/gateway.go'] },
        { id: 'ai', element: 'assistant', cells: { section: 'ai', for: 'Assistant', keys: 'enabled, effort, allow_writes, max_turns' }, summary: 'On unless enabled is false. Not in the template.', sources: ['cmd/admin/ai.go'] },
        { id: 'logging', element: 'fd-logger', cells: { section: 'logging', for: 'Log lines', keys: 'level, max_entries' }, summary: 'The level of every logger, info in the default profile, and how many collected lines are kept, 100,000 by default.', sources: ['config/template.go', 'admin/log_handlers.go'] },
        { id: 'metrics', element: 'fd-metrics-publisher', cells: { section: 'metrics', for: 'Store metrics', keys: 'max_entries, collect_interval_seconds' }, summary: 'How many readings are kept, 100,000 by default, and how often they are taken, every 30 s by default.', sources: ['config/template.go', 'cmd/admin/collectors.go'] },
        { id: 'product', element: 'product-service', cells: { section: 'ui, proxy, media_server, ...', for: 'A product\'s services', keys: 'port' }, summary: 'The template also describes sections that a product\'s own services read: ui, proxy, proxy_server, host_server, blackbox_server and media_server.', sources: ['config/template.go'] },
      ],
    },
  ],
}
