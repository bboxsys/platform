// The platform's landing page: who meets a product built on it, what runs
// in the product's process, what the platform itself is built on, and
// where each part is drawn in detail.
import type { Module, ReferenceRow } from '../types'
import { inZone, nodes, rel } from '../build'
import { PLATFORM_ELEMENTS } from './catalog'
import { FOUNDATION_MODULES } from './foundation'
import { IDENTITY_MODULES } from './identity'
import { AI_MODULES } from './ai'
import { WORK_MODULES } from './work'

const AREA_MODULES: Module[] = [...FOUNDATION_MODULES, ...IDENTITY_MODULES, ...AI_MODULES, ...WORK_MODULES]

// One row per module, so the map cannot fall behind the sidebar. A row opens
// the module through an element whose own views are there.
const moduleRows: ReferenceRow[] = AREA_MODULES.map(m => ({
  id: m.id,
  cells: { module: m.title, area: m.group, views: String(m.artifacts.length) },
  summary: m.summary,
  element: PLATFORM_ELEMENTS.find(e => e.kind !== 'zone' && e.module === `platform/${m.id}`)?.id,
}))

// A Go package, what it is in a few words, and the module that draws it.
function pkg(path: string, what: string, drawn: string, element?: string): ReferenceRow {
  return {
    id: path.replace(/\//g, '-'),
    cells: { package: path, what, drawn },
    summary: what,
    sources: [`${path}/`],
    element,
  }
}

export const overview: Module = {
  id: 'overview',
  title: 'Overview',
  group: 'Overview',
  icon: 'map',
  summary: 'What the platform gives a product: a control plane, a message bus, identities, a model gateway and the packages to build services on them.',
  artifacts: [
    {
      type: 'graph',
      id: 'context',
      title: 'Context',
      summary: 'A product built on the platform is one process. People reach it through a console in a browser; its own programs reach it from other hosts as agents, and whole installations join it as nodes. Everything outside is optional and named in the configuration.',
      zones: [{ id: 'z-clients' }, { id: 'z-product' }, { id: 'z-host' }, { id: 'z-outside' }],
      nodes: [
        ...inZone('z-clients', 'user', 'browser'),
        ...inZone('z-product', 'admin', 'controller', 'product-service', 'gateway'),
        ...inZone('z-host', 'agent'),
        ...nodes('node'),
        ...inZone('z-outside', 'idp', 'model-provider', 'telegram'),
      ],
      relations: [
        rel('uses', 'user', 'browser', 'signs in', 'On the sign-in page of a console.'),
        rel('signin', 'browser', 'admin', 'sign-in, admin console', 'A person signs in at the admin server, which also serves the admin console. The page and the API are one origin.'),
        rel('api', 'browser', 'product-service', 'API calls', 'To the addresses of the endpoint map, with the bearer the sign-in gave.'),
        rel('callers', 'product-service', 'admin', 'checks callers', 'Against the store of users on record, when they share the process.'),
        rel('accounts', 'controller', 'admin', 'operator, accounts', 'The controller takes its operator and system account from the admin server, and each account\'s JWT as accounts are made.'),
        rel('bridge', 'product-service', 'controller', 'API over NATS', 'A service\'s routes are also served over NATS messages, for callers that reach the controller and nothing else.'),
        rel('agent-bus', 'agent', 'controller', 'connects', 'Dialled out from the host, over NATS or a WebSocket.', { status: 'optional' }),
        rel('agent-admin', 'agent', 'admin', 'pairs, renews', 'An agent pairs once, then keeps its credentials current and reads the secrets it is granted.', { status: 'optional' }),
        rel('leaf', 'node', 'controller', 'leaf link', 'Another product process joins one account of this controller, when the leaf port is open.', { status: 'optional' }),
        rel('sso', 'admin', 'idp', 'single sign-on', 'A console can sign people in through an OpenID Connect provider.', { status: 'optional' }),
        rel('models', 'gateway', 'model-provider', 'provider API', 'The gateway holds the provider\'s key; its callers never see it.', { status: 'optional' }),
        rel('bot', 'product-service', 'telegram', 'polls, answers', 'A product that runs a bot polls the Bot API with its own token.', { status: 'optional' }),
      ],
    },
    {
      type: 'graph',
      id: 'system',
      title: 'Inside the process',
      summary: 'What one product process holds. The admin server and the controller are the core: every other part needs one or both. A part with a ring is off until the product wires it or its section is set.',
      zones: [{ id: 'z-product' }, { id: 'z-data' }],
      nodes: [
        ...nodes('config-file'),
        ...inZone('z-product', 'admin', 'controller', 'product-service', 'gateway', 'assistant', 'jobs', 'fd-collectors'),
        ...inZone('z-data', 'admin-store', 'vault', 'jetstream', 'ai-usage-store'),
      ],
      relations: [
        rel('sections', 'config-file', 'admin', 'sections', 'One file with a section per service. A section with a port turns a service on.'),
        rel('admin-db', 'admin', 'admin-store', 'opens', 'Before it listens. An empty store is given its operator and its first accounts.'),
        rel('sealed', 'admin', 'vault', 'seals', 'Secrets and credentials are kept in the admin store, sealed at rest.'),
        rel('nats-admin', 'controller', 'admin', 'needs', 'The operator JWT and the system account in process, and each account JWT over HTTPS.'),
        rel('nats-js', 'controller', 'jetstream', 'keeps', 'Only when JetStream is turned on.', { status: 'optional' }),
        rel('prod-admin', 'product-service', 'admin', 'checks callers', 'Against the store of users on record, when they share the process.'),
        rel('prod-nats', 'product-service', 'controller', 'API over NATS', 'The same routes, served over NATS messages.'),
        rel('gw-admin', 'gateway', 'admin', 'needs', 'The vault for upstream keys, and the identities. It does not need the controller.', { status: 'optional' }),
        rel('hosts', 'admin', 'assistant', 'hosts', 'The admin server hosts an assistant whose tools are its own API, called as the signed-in caller.', { status: 'optional' }),
        rel('aliases', 'assistant', 'gateway', 'aliases', 'A conversation\'s model can be an alias of the model gateway.', { status: 'optional' }),
        rel('spend', 'gateway', 'ai-usage-store', 'tokens, cost', 'Every gateway call leaves a usage record.', { status: 'optional' }),
        rel('submit', 'product-service', 'jobs', 'submits, decides', 'A product asks for work, and a person may have to approve it.', { status: 'optional' }),
        rel('records', 'jobs', 'jetstream', 'records, queue', 'Job records and the run queue live in JetStream.', { status: 'optional' }),
        rel('col-nats', 'fd-collectors', 'controller', 'connects', 'Last of all, one connection in every account but those the host keeps for its own services: logs, metrics and AI usage come in on it.'),
      ],
    },
    {
      type: 'graph',
      id: 'built-on',
      title: 'Built on',
      summary: 'The two things under the platform, each with an architecture of its own in this viewer: the UI kit every console is built from, and the store every record is kept in. Double-click either to open it.',
      direction: 'DOWN',
      nodes: nodes(
        'admin', 'admin-console', 'ui-product-console', 'ui-kit',
        'admin-store', 'ai-usage-store', 'store-engine', 'st-badger',
      ),
      relations: [
        rel('serves', 'admin', 'admin-console', 'serves', 'The Vue application is built into the admin server.'),
        rel('kit-path', 'admin-console', 'ui-kit', 'by path', 'The admin console links the kit from this repository.'),
        rel('kit-npm', 'ui-product-console', 'ui-kit', 'npm', 'A product\'s console installs the kit from npm, at the platform\'s version.'),
        rel('owns', 'admin', 'admin-store', 'owns', 'Other services of the process ask it through the admin server\'s Go API.'),
        rel('store-admin', 'admin-store', 'store-engine', 'built on', 'Every platform store is a store of bboxsys/store.'),
        rel('store-usage', 'ai-usage-store', 'store-engine', 'built on', 'A store of its own beside the admin store.'),
        rel('engine', 'store-engine', 'st-badger', 'wraps', 'A JSON document store over one open BadgerDB.'),
      ],
    },
    {
      type: 'reference',
      id: 'modules',
      title: 'Where to look',
      summary: 'Every module of this architecture, by area, with what it covers. The UI kit and the store have their own architectures: switch at the top of the sidebar.',
      columns: [
        { key: 'module', label: 'Module' },
        { key: 'area', label: 'Area' },
        { key: 'views', label: 'Views' },
      ],
      rows: moduleRows,
    },
    {
      type: 'reference',
      id: 'packages',
      title: 'Packages',
      summary: 'The Go packages of the platform, and the module of this viewer that draws each.',
      columns: [
        { key: 'package', label: 'Package', mono: true },
        { key: 'what', label: 'What it is' },
        { key: 'drawn', label: 'Drawn in' },
      ],
      rows: [
        pkg('admin', 'The admin server: the control plane, its store and its API.', 'Identities and accounts, and most of Identity and trust', 'admin'),
        pkg('admin/client', 'What a service imports to know who sends a request, without hosting the admin server.', 'Admin client'),
        pkg('admin/ui', 'The admin console, a Vue application built into the admin server.', 'Admin console', 'admin-console'),
        pkg('admin/email', 'The one message the admin server mails: an invitation.', 'Email'),
        pkg('user', 'Identities as NATS user JWTs: roles, and the subjects each may use.', 'Identities and accounts, NATS permissions', 'user'),
        pkg('oidctoken', 'Mints short-lived bearer tokens for other services from OAuth 2.0 and OpenID Connect inputs.', 'Keys and tokens'),
        pkg('server', 'The HTTPS server every service is built on.', 'Servers and requests', 'product-service'),
        pkg('config', 'One file with a section per service.', 'Configuration', 'config-file'),
        pkg('supervisor', 'Ready and close barriers for a product\'s routines.', 'The product process', 'supervisor'),
        pkg('cmd/admin', 'The platform\'s own binary: the admin server, the controller and the collectors.', 'The product process'),
        pkg('controller', 'The embedded NATS server: one account per tenant.', 'NATS and accounts', 'controller'),
        pkg('natsapi', 'A service\'s HTTP API over NATS messages.', 'The API over NATS'),
        pkg('messenger', 'The NATS client a service connects with.', 'The API over NATS'),
        pkg('apicontract', 'Describes a query operation once, for the OpenAPI document and for the validation its handler applies.', 'The admin API'),
        pkg('logger', 'Structured logging, published for the admin server to collect.', 'Logs and metrics'),
        pkg('storemetrics', 'The store metrics entry, for central collection.', 'Logs and metrics'),
        pkg('docsite', 'A product\'s documentation site, served behind its sign-in.', 'Documentation sites'),
        pkg('pki', 'The certificate authority, and the certificates issued from it.', 'Certificates', 'pki-ca'),
        pkg('letsencrypt', 'TLS certificates from Let\'s Encrypt over ACME, by a DNS-01 or an HTTP-01 challenge.', 'Certificates'),
        pkg('clientip', 'Whose address a request is taken to have, behind trusted proxies.', 'Certificates'),
        pkg('ai', 'The assistant: a model in a loop with tools.', 'Assistant', 'assistant'),
        pkg('ai/instance', 'Hosts one assistant with defaults: its store, retrieval, memory, tools and usage reporting.', 'Assistant'),
        pkg('ai/anthropic', 'The client for the Anthropic API.', 'Models and providers', 'model-provider'),
        pkg('ai/openai', 'The client for OpenAI-compatible servers.', 'Models and providers'),
        pkg('ai/gateway', 'The model gateway: upstreams behind aliases, with grants, budgets and usage.', 'Model gateway; Grants, budgets and spend', 'gateway'),
        pkg('ai/budget', 'What an account, a user and each member of a group may spend on the assistant\'s models: limits, spend and the check.', 'Assistant budgets', 'ai-budgets'),
        pkg('ai/apitool', 'Tools made from a service\'s OpenAPI document.', 'Tools and MCP'),
        pkg('ai/mcp', 'MCP: tools from a remote server, and a tool set served to MCP clients.', 'Tools and MCP'),
        pkg('ai/memory', 'What an assistant keeps about a user between conversations.', 'Memory'),
        pkg('ai/usage', 'Usage records and their store.', 'Usage', 'ai-usage-store'),
        pkg('ai/rag', 'Retrieval over an embedded vector store, with embeddings from a vault credential.', 'Retrieval'),
        pkg('ai/rank', 'Merges ranked lists by reciprocal rank, and reranks with a cross-encoder model.', 'Retrieval'),
        pkg('ai/docsearch', 'A product\'s documentation as two read-only tools for the assistant.', 'Retrieval'),
        pkg('ai/vector', 'Nearest-neighbour search over vectors held in memory.', 'Vector index', 'ai-vector'),
        pkg('search/bm25', 'An in-memory BM25 keyword index.', 'Keyword index', 'ai-bm25'),
        pkg('agent', 'The agent: a process on another host with an identity of its own.', 'Agents', 'agent'),
        pkg('agent/secrets', 'Granted secrets on an agent\'s host, as files.', 'Agent secrets'),
        pkg('host', 'What a machine is called, which machine it is and what it is made of.', 'Agents'),
        pkg('node', 'Hub and nodes: whole installations joined by a leaf link.', 'Hub and nodes', 'node'),
        pkg('jobs', 'Jobs and approvals, kept in JetStream.', 'Jobs and approvals', 'jobs'),
        pkg('workqueue', 'The durable queue under the jobs service.', 'Queues'),
        pkg('queue', 'The job relay: records every job request and status, and republishes requests to the worker queue.', 'Queues'),
        pkg('job', 'The unit of asynchronous work a service hands to workers over NATS, and its subjects.', 'Queues'),
        pkg('worker', 'Runs job handlers in a NATS queue group, one job at a time per process.', 'Queues'),
        pkg('schedule', 'Cron expressions in a time zone, and a runner.', 'Schedules'),
        pkg('notify/telegram', 'The parts of a Telegram bot: a client and a poller.', 'Telegram', 'telegram'),
        pkg('ui', 'The UI kit, @bboxsys/ui. It has an architecture of its own here.', 'UI kit (the switcher)', 'ui-kit'),
      ],
    },
  ],
}
