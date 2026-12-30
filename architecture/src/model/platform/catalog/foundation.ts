// Foundation and operations: the process, its servers, NATS, the stores,
// the admin console and what is observed.
//
// The records marked SHARED are named by other areas' views. Add to them,
// and never rename or remove their ids.
import type { Element } from '../../types'
import { fact } from '../../build'

export const FOUNDATION_ELEMENTS: Element[] = [
  // SHARED
  {
    id: 'z-clients', name: 'People and clients', kind: 'zone', icon: 'users',
    summary: 'People, and the programs that act for them: a browser, a command line, a program with an API key.',
  },
  // SHARED
  {
    id: 'z-product', name: 'Product process', kind: 'zone', icon: 'boxes',
    summary: 'One binary of a product built on the platform. Its services run in it, each on a port of its own.',
  },
  // SHARED
  {
    id: 'z-data', name: 'Data directory', kind: 'zone', icon: 'disk',
    summary: 'The directory a product keeps its stores, JetStream and keys in.',
    facts: [fact('Key', 'app.root_path', true)],
  },
  // SHARED
  {
    id: 'z-outside', name: 'Outside services', kind: 'zone', icon: 'cloud',
    summary: 'Services the platform calls: each is named in the configuration and reached with a secret from the vault or a file.',
  },
  // SHARED
  {
    id: 'browser', name: 'Browser', kind: 'person', icon: 'dashboard',
    summary: 'A console in a browser: a product\'s own, or the admin console.',
  },
  // SHARED
  {
    id: 'product-service', name: 'Product service', kind: 'service', icon: 'server',
    summary: 'A service a product writes on the platform\'s server package: HTTP routes, the same routes over NATS, bearer authentication.',
    facts: [
      fact('Built with', 'server.NewServer(options)', true),
      fact('Name over NATS', 'NATSAPIService, else Component', true),
    ],
    sources: ['server/server.go', 'server/options.go'],
    module: 'platform/servers',
  },
  // SHARED
  {
    id: 'admin', name: 'Admin server', kind: 'service', icon: 'shield',
    summary: 'The control plane: accounts, users, agents and services, the secrets vault, certificates, the assistant and the admin console.',
    facts: [
      fact('Port in the development profile', '8901', true),
      fact('Name over NATS', 'admin_service', true),
      fact('Kinds in the endpoint map', 'login_service, admin_service', true),
      fact('Stores', 'admin.db, logs.db, metrics.db, ai_usage.db, ai/budget.db', true),
    ],
    notes: [
      'It hosts the admin store, so other services in the process check callers against the same records.',
      'Without the adminui build tag it serves the API alone.',
    ],
    sources: ['admin/server.go', 'cmd/admin/main.go'],
    module: 'platform/api',
  },
  // SHARED
  {
    id: 'controller', name: 'Controller (NATS)', kind: 'service', icon: 'network',
    summary: 'The NATS server a product embeds: one NATS account per tenant, every identity an nkey.',
    facts: [
      fact('Host unset', 'Every interface'),
      fact('Monitoring host unset', '127.0.0.1', true),
      fact('Ready deadline', '10 s, then the process ends'),
      fact('JetStream', 'Off unless configured'),
    ],
    notes: [
      'It trusts one operator. Account JWTs are fetched from the admin server and are never in its configuration.',
      'It installs no signal handler, so the product closes it in its own order.',
    ],
    sources: ['controller/controller.go'],
    module: 'platform/controller',
  },
  // SHARED
  {
    id: 'supervisor', name: 'Supervisor', kind: 'service', icon: 'workflow',
    summary: 'A set of ready and close barriers for a product\'s routines. The product sets the order by waiting on them.',
    facts: [
      fact('Register', 'Register(name)', true),
      fact('Wait', 'WaitReady, WaitAllReady, WaitAllClose', true),
      fact('Close', 'SignalClose, SignalCloseAndWait, SignalAllClose', true),
    ],
    notes: [
      'SignalAllClose goes to every routine in no particular order. A product that needs an order closes routines one by one.',
      'Asking for a routine that was never registered ends the process.',
      'cmd/admin does not use it: its main function starts and closes each part in turn.',
    ],
    sources: ['supervisor/supervisor.go', 'supervisor/routine.go'],
    module: 'platform/process',
  },
  // SHARED
  {
    id: 'config-file', name: 'Configuration', kind: 'store', icon: 'file-cog',
    summary: 'The file a product reads its sections from. A section with a port turns a service on.',
    facts: [
      fact('Default name', 'blackbox-server.toml', true),
      fact('Formats', 'TOML, YAML, JSON'),
      fact('Found by', '--config, then $BBOXSYS_CONFIG, then the profile\'s directory', true),
    ],
    notes: ['A secret can be a value here or in the vault. The keys that end in _file name a file.'],
    sources: ['config/config.go', 'config/template.go', 'config/server.toml.sample'],
    module: 'platform/config',
  },
  // SHARED
  {
    id: 'admin-store', name: 'Admin store', kind: 'store', icon: 'database',
    summary: 'The admin server\'s records: the operator, accounts, identities, the vault, sign-in settings and the endpoint map.',
    facts: [
      fact('File', 'admin.db', true),
      fact('Seal key', 'secrets.key, beside it', true),
      fact('Writes', 'Each commit is synced to disk'),
      fact('Scoped keys', '{accountID}:{kind}:{id}', true),
    ],
    notes: [
      'Seeds, tokens, vault values, two-factor secrets and OIDC client secrets are sealed at rest.',
      'Logs, metrics and AI usage are in stores of their own, so that their volume never touches this one.',
      'It implements the identity lookup the bearer check asks at each request.',
    ],
    sources: ['admin/store.go', 'admin/sealrecords.go', 'admin/secrets.go'],
    module: 'platform/data',
  },
  // SHARED
  {
    id: 'jetstream', name: 'JetStream', kind: 'store', icon: 'layers',
    summary: 'NATS persistence: streams and key-value buckets on the controller\'s disk.',
    status: 'optional',
    needs: 'controller.jetstream',
    facts: [
      fact('Directory', 'controller.store_dir, else {app.root_path}/jetstream', true),
      fact('Limits at 0', 'Three quarters of the memory, and the free disk space'),
      fact('Per account', 'Limits are in each account\'s JWT. The system account has none.'),
    ],
    sources: ['controller/controller.go', 'admin/jetstream.go'],
    module: 'platform/controller',
  },
  // SHARED
  {
    id: 'admin-console', name: 'Admin console', kind: 'person', icon: 'dashboard',
    summary: 'The Vue application the admin server serves: the control plane in a browser.',
    facts: [
      fact('Build tag', 'adminui', true),
      fact('Development port', '4400', true),
      fact('Origin', 'The admin server\'s own, so it needs no CORS'),
    ],
    notes: ['It takes the name, mark and brand of the product that embeds it.'],
    sources: ['admin/ui/src/App.vue', 'admin/ui/src/router.ts', 'admin/ui_serve.go'],
    module: 'platform/console',
  },
  // SHARED
  {
    id: 'store-engine', name: 'Store', kind: 'store', icon: 'database',
    summary: 'bboxsys/store: the JSON document store on BadgerDB that every platform store is built on.',
    module: 'store/overview',
  },
  // SHARED
  {
    id: 'ui-kit', name: 'UI kit', kind: 'service', icon: 'package',
    summary: '@bboxsys/ui: the Vue kit every console is built from, the admin console included.',
    module: 'ui/overview',
  },

  // --- The process ---------------------------------------------------------
  {
    id: 'fd-operator', name: 'Operator', kind: 'person', icon: 'terminal',
    summary: 'The person who installs a product, writes its configuration and starts it.',
  },
  {
    id: 'fd-cmd-admin', name: 'cmd/admin', kind: 'service', icon: 'terminal',
    summary: 'The platform\'s own host process: the reference for how a product puts the services together.',
    facts: [
      fact('Flags', '-config, -init, -port', true),
      fact('Default port', '8901', true),
      fact('Stops on', 'SIGINT or SIGTERM', true),
    ],
    notes: ['-init writes a development profile with a certificate pair, a root and an intermediate authority. Files already there are left alone.'],
    sources: ['cmd/admin/main.go', 'cmd/admin/init.go'],
    module: 'platform/process',
  },
  {
    id: 'fd-routine', name: 'Routine', kind: 'service', icon: 'play',
    summary: 'The goroutine that runs one service of a product: start it, say ready, wait for the close signal, close it.',
    facts: [
      fact('Ready check', 'Polls the server every 10 ms'),
      fact('Usual names', 'admin-server, controller-server, ui-server, queue-server', true),
    ],
    sources: ['supervisor/routine.go', 'docs/DEVELOPER.md'],
    module: 'platform/process',
  },
  {
    id: 'fd-servicecerts', name: 'Service certificates', kind: 'service', icon: 'file-key',
    summary: 'Prepares the certificates of a start: the bundle of trusted authorities, and an issued client pair when asked.',
    facts: [
      fact('External pair', 'controller.external_hosts', true),
      fact('Bundle', 'security.ca_files', true),
      fact('Client pair', 'security.issue_client_certificate', true),
    ],
    notes: ['It runs before any server, since the servers and the NATS clients read what it answers.'],
    sources: ['pki/servicecerts/servicecerts.go'],
    module: 'platform/process',
  },
  {
    id: 'fd-queue-server', name: 'Queue server', kind: 'service', icon: 'checklist',
    summary: 'The job queue\'s HTTP server, connected to NATS in an account of its own.',
    status: 'optional',
    needs: 'queue_server.port',
    facts: [
      fact('NATS account', 'queue', true),
      fact('Ready deadline in cmd/admin', '10 s'),
      fact('Name over NATS', 'queue_server', true),
    ],
    sources: ['cmd/admin/queue.go'],
  },
  {
    id: 'fd-service-session', name: 'Service session', kind: 'service', icon: 'key',
    summary: 'The credentials of one service of the installation, renewed inside the process while it runs.',
    notes: ['Every NATS client of the process takes its JWT from one. All are closed before the admin server, which mints the renewals.'],
    sources: ['admin/sessions.go', 'cmd/admin/main.go'],
  },
  {
    id: 'fd-endpoint-map', name: 'Endpoint map', kind: 'store', icon: 'map',
    summary: 'The kind and URL of every service of the installation. A console reads it before anyone signs in.',
    facts: [
      fact('Public read', 'GET /serviceendpoints/', true),
      fact('URL', 'https://{app.hostname}:{port}', true),
      fact('Override', 'app.{kind}', true),
    ],
    notes: ['Only kinds and URLs are in it.'],
    sources: ['cmd/admin/main.go', 'admin/ui_serve.go', 'admin/client/serviceEndpoint.go'],
    module: 'platform/process',
  },

  // --- Servers -------------------------------------------------------------
  {
    id: 'fd-server', name: 'Server package', kind: 'service', icon: 'server',
    summary: 'What every service is built on: an HTTPS listener, a router, a request log and, on request, a NATS connection.',
    facts: [
      fact('TLS', '1.2 or later'),
      fact('Request headers', 'At most 64 KiB, answered 431 above it'),
      fact('Header read timeout', '10 s'),
      fact('CORS origins', '* unless AllowedOrigins is set', true),
    ],
    notes: ['An empty HTTPHost listens on every interface.'],
    sources: ['server/server.go', 'server/options.go'],
    module: 'platform/servers',
  },
  {
    id: 'fd-ui-server', name: 'UI server', kind: 'service', icon: 'monitor',
    summary: 'The part of a product that serves its built console, with the endpoint map and the version beside it.',
    facts: [
      fact('Console', 'server.SPAHandler', true),
      fact('Headers', 'server.ConsoleHeaders', true),
      fact('Version', 'server.VersionHandler', true),
    ],
    sources: ['server/spa.go', 'server/headers.go', 'server/version.go'],
    module: 'platform/servers',
  },
  {
    id: 'fd-api-headers', name: 'API headers', kind: 'service', icon: 'file',
    summary: 'The outermost layer: marks every API answer as not to be cached and not to be sniffed.',
    facts: [
      fact('Paths', '/api/, /v1/, /mcp', true),
      fact('Headers', 'Cache-Control: no-store, X-Content-Type-Options: nosniff', true),
    ],
    sources: ['server/headers.go', 'server/server.go'],
  },
  {
    id: 'fd-cors', name: 'CORS', kind: 'service', icon: 'globe',
    summary: 'Lets a console on another origin call the service, with the platform\'s own headers allowed.',
    facts: [
      fact('Methods', 'GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS', true),
      fact('Exposed', 'Retry-After', true),
      fact('Own headers', 'X-Blackbox-AccountID, X-Filename, X-Last-Modified, X-Subpath', true),
    ],
    sources: ['server/server.go'],
  },
  {
    id: 'fd-request-log', name: 'Client address and request log', kind: 'service', icon: 'scroll',
    summary: 'Works out the client\'s address, gives the request an id and writes one line for it.',
    facts: [
      fact('Line', 'http request', true),
      fact('Fields', 'method, uri, status, clientIP, latencyMs, requestID', true),
      fact('Request id', 'X-Request-Id, kept when well formed', true),
      fact('Path', 'At most 2,048 bytes, never the query'),
    ],
    notes: ['X-Forwarded-For counts only when the peer is a trusted proxy. None is trusted by default.'],
    sources: ['clientip/clientip.go', 'logger/logger.go'],
  },
  {
    id: 'fd-id', name: 'Identity of the request', kind: 'service', icon: 'fingerprint',
    summary: 'Puts the account and the user a request names into its context. It proves nothing.',
    facts: [
      fact('Account from', 'X-Blackbox-AccountID, else the path, else the query', true),
      fact('Function', 'ID.Middleware', true),
    ],
    notes: [
      'It goes on the router before any bearer route. The bearer check reads the account from the context, and answers 401 without it.',
      'With Basic credentials the user comes from the e-mail address of the pair alone.',
    ],
    sources: ['admin/client/id.go'],
  },
  {
    id: 'fd-auth', name: 'Route wrapper', kind: 'service', icon: 'shield-check',
    summary: 'The check a route is registered with: it proves the caller and decides whether this route is for them.',
    facts: [fact('Wrappers', 'Basic, Bearer, BearerViewer, BearerSession, RequireAdmin, RequireSuperAdmin', true)],
    sources: ['admin/client/auth.go', 'admin/client/apikey.go'],
    module: 'platform/api',
  },
  {
    id: 'fd-handler', name: 'Route handler', kind: 'service', icon: 'route',
    summary: 'The service\'s own code for one route.',
  },
  {
    id: 'fd-cert-files', name: 'Certificate files', kind: 'store', icon: 'file-key',
    summary: 'The certificate and key a server presents, followed while it runs.',
    facts: [
      fact('Keys', 'security.cert_file, security.key_file', true),
      fact('Checked', 'Every 30 s'),
    ],
    notes: ['A pair that does not load is not taken: the server goes on with the one it has.'],
    sources: ['server/server.go', 'server/options.go'],
  },
  {
    id: 'fd-lets-encrypt', name: 'Let\'s Encrypt', kind: 'external', icon: 'badge',
    summary: 'Issues a server\'s certificate, in place of the certificate files.',
    status: 'optional',
    needs: 'lets_encrypt.enabled',
    facts: [fact('Renewal check', 'Every 12 h')],
    sources: ['letsencrypt/', 'server/server.go'],
  },

  // --- NATS ----------------------------------------------------------------
  {
    id: 'z-fd-nats', name: 'NATS accounts', kind: 'zone', icon: 'layers',
    summary: 'The controller\'s accounts. A subject of one account is not heard in another.',
  },
  {
    id: 'fd-acct-sys', name: 'System account', kind: 'service', icon: 'settings',
    summary: 'The account NATS keeps for itself. The admin server uses it to push changed account JWTs.',
    facts: [
      fact('Name', 'SYS', true),
      fact('JetStream', 'None'),
    ],
    sources: ['admin/server.go', 'admin/claimspush.go'],
    module: 'platform/controller',
  },
  {
    id: 'fd-acct-admin', name: 'Admin account', kind: 'service', icon: 'shield',
    summary: 'The account of the installation itself: its administrators are the super administrators.',
    facts: [fact('Name', 'ADMIN', true)],
    notes: ['Made at the first start with the operator, the first administrator and the system account.'],
    sources: ['admin/server.go', 'admin/client/auth.go'],
    module: 'platform/controller',
  },
  {
    id: 'fd-acct-tenant', name: 'Tenant account', kind: 'service', icon: 'users',
    summary: 'One account per tenant. Its users, agents and services are nkeys its key signs.',
    notes: ['A service that is to be reached over NATS in several accounts needs a connection in each.'],
    sources: ['admin/server.go', 'server/accounts.go'],
    module: 'platform/controller',
  },
  {
    id: 'fd-resolver', name: 'Account resolver', kind: 'service', icon: 'search',
    summary: 'The admin server\'s route the controller fetches an account\'s JWT from when it first sees the account.',
    facts: [fact('Route', 'GET /jwt/v1/accounts/{accountID}', true)],
    notes: [
      'It takes no bearer: an account JWT is signed and holds no secret.',
      'The controller does not ask again for an account it knows, so a change is pushed to it.',
    ],
    sources: ['admin/server.go', 'controller/controller.go'],
    module: 'platform/controller',
  },
  {
    id: 'fd-claims-push', name: 'Claims push', kind: 'service', icon: 'send',
    summary: 'Sends a changed account JWT to the controller, and again until the controller has taken it.',
    facts: [
      fact('Subject', '$SYS.REQ.ACCOUNT.{id}.CLAIMS.UPDATE', true),
      fact('Answer awaited', '5 s'),
      fact('Pushed again', 'On a reconnect, and every minute'),
    ],
    sources: ['admin/claimspush.go', 'admin/collectors.go'],
    module: 'platform/controller',
  },
  {
    id: 'fd-nats-client', name: 'NATS client', kind: 'service', icon: 'plug',
    summary: 'A program that connects to the controller: a service of the process, an agent, or a command line.',
    facts: [
      fact('Proves itself with', 'A user JWT, and a signature by its nkey seed'),
      fact('Client certificate', 'Also needed on the client port, unless switched off'),
    ],
    sources: ['messenger/client.go', 'controller/controller.go'],
  },
  {
    id: 'fd-monitoring', name: 'NATS monitoring', kind: 'service', icon: 'gauge',
    summary: 'The controller\'s own status pages. They ask for no credential, so they listen on loopback.',
    status: 'optional',
    needs: 'controller.monitoring_port',
    facts: [fact('Host unset', '127.0.0.1', true)],
    sources: ['controller/controller.go', 'admin/service_status_handlers.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-messenger', name: 'Messenger client', kind: 'service', icon: 'message',
    summary: 'The platform\'s NATS client: connects with a JWT and a seed, and connects again when the connection drops.',
    facts: [
      fact('Reconnect', 'Every second, for up to 600 tries'),
      fact('With ReconnectForever', 'Then every 30 s without end'),
      fact('TLS', '1.2 or later'),
    ],
    notes: ['A renewed JWT is set on the client, which then reconnects with it.'],
    sources: ['messenger/client.go'],
    module: 'platform/natsapi',
  },
  {
    id: 'fd-natsapi-service', name: 'NATS API service', kind: 'service', icon: 'router',
    summary: 'Turns a request message into an HTTP request and gives it to the service\'s own handler.',
    facts: [
      fact('Subject', 'api.{service}.{METHOD}.{resource}', true),
      fact('Queue group', 'api', true),
      fact('Paths', 'Under /api/ alone', true),
      fact('Chunk', '256 KiB, or 16 KiB under the server\'s largest message'),
    ],
    notes: [
      'The account is the connection\'s. A request that names another is answered 403.',
      'Every wrapper runs as it does for HTTPS, so permissions cannot drift between the two.',
    ],
    sources: ['natsapi/service.go', 'natsapi/natsapi.go'],
    module: 'platform/natsapi',
  },
  {
    id: 'fd-natsapi-transport', name: 'NATS API transport', kind: 'service', icon: 'send',
    summary: 'A Go HTTP transport that sends requests over NATS, so a caller keeps its ordinary HTTP client.',
    facts: [
      fact('Address', 'nats://{service}/api/...', true),
      fact('Wait per message', '30 s'),
      fact('Nobody answers', 'natsapi.ErrNoService', true),
    ],
    sources: ['natsapi/transport.go'],
    module: 'platform/natsapi',
  },
  {
    id: 'fd-follow-accounts', name: 'Account follower', kind: 'service', icon: 'waypoints',
    summary: 'Opens one NATS connection per tenant account and serves the API on each, as accounts come and go.',
    facts: [
      fact('Follows', 'tenant.notify.created, tenant.notify.deleted', true),
      fact('Function', 'Server.FollowAccounts', true),
    ],
    notes: ['The admin server needs none: it serves on the connections its collectors hold in every account.'],
    sources: ['server/accounts.go'],
    module: 'platform/natsapi',
  },

  // --- Configuration -------------------------------------------------------
  {
    id: 'fd-config', name: 'Config package', kind: 'service', icon: 'settings',
    summary: 'Finds the configuration file, reads it and hands the values to the services by key.',
    facts: [
      fact('Reader', 'viper', true),
      fact('Kinds', 'user, service, test', true),
    ],
    notes: ['Services read their keys straight from the reader. The template type describes the keys and writes sample files.'],
    sources: ['config/config.go', 'config/template.go'],
    module: 'platform/config',
  },
  {
    id: 'fd-persister', name: 'Setting persister', kind: 'service', icon: 'file-cog',
    summary: 'A function a host may give the admin server, to write a setting changed at run time back to its file.',
    status: 'optional',
    needs: 'SetConfigPersister',
    facts: [fact('Keys', 'logging.level, logging.max_entries', true)],
    notes: ['Without it the change holds until the process ends.'],
    sources: ['admin/server.go', 'admin/log_handlers.go'],
    module: 'platform/config',
  },

  // --- The API's description -----------------------------------------------
  {
    id: 'fd-openapi', name: 'Admin API document', kind: 'store', icon: 'book',
    summary: 'The OpenAPI document of the admin server, written by hand and built into the binary.',
    facts: [
      fact('Served at', 'GET /api/v1/openapi.json', true),
      fact('In Go', 'admin.OpenAPI()', true),
      fact('Version', 'OpenAPI 3.0.3'),
    ],
    notes: [
      'A route without its operation fails a test.',
      'Operation ids name the assistant\'s tools, so they are a contract.',
    ],
    sources: ['admin/openapi.json', 'admin/openapi_embed.go', 'admin/openapi_routes_test.go'],
    module: 'platform/api',
  },
  {
    id: 'fd-apicontract', name: 'API contract', kind: 'service', icon: 'file',
    summary: 'Describes a query operation once, for the document a client reads and the check its request gets.',
    facts: [
      fact('Page size', '100, at most 200'),
      fact('Refusal', '400 application/problem+json', true),
    ],
    notes: ['A filter the operation does not list is refused, so a caller is never answered as if a filter had been applied.'],
    sources: ['apicontract/contract.go', 'apicontract/schema.go'],
    module: 'platform/api',
  },
  {
    id: 'fd-operations-table', name: 'Operations table', kind: 'store', icon: 'table',
    summary: 'Which wrapper each admin operation is registered with, for the console to say who may call it.',
    notes: [
      'It is written by hand from the Go registrations.',
      'A test in Go calls every route as four kinds of user and compares the answers with it.',
    ],
    sources: ['admin/ui/src/lib/adminOperations.json', 'admin/operations_table_test.go', 'admin/ui/src/lib/access.ts'],
    module: 'platform/api',
  },
  {
    id: 'fd-api-explorer', name: 'API explorer', kind: 'service', icon: 'terminal',
    summary: 'The console\'s page for reading the document and calling an operation as the signed-in user.',
    sources: ['admin/ui/src/views/UtilitiesView.vue'],
    module: 'platform/console',
  },
  {
    id: 'fd-api-client', name: 'API client', kind: 'person', icon: 'terminal',
    summary: 'A program that calls the admin API with a bearer: a script, a service or a generated client.',
  },

  // --- The admin console ---------------------------------------------------
  {
    id: 'fd-ui-embed', name: 'Embedded console', kind: 'store', icon: 'package',
    summary: 'The console\'s built files, inside the binary when it is built with the tag for them.',
    status: 'optional',
    needs: 'Build tag adminui',
    facts: [
      fact('From', 'admin/ui/dist', true),
      fact('In Go', 'admin.UIFS()', true),
    ],
    notes: ['The tag differs from a product\'s ui tag because Go build tags hold for every module of a build.'],
    sources: ['admin/ui_embed.go', 'admin/ui_noembed.go'],
    module: 'platform/console',
  },
  {
    id: 'fd-spa-handler', name: 'Console handler', kind: 'service', icon: 'file',
    summary: 'Serves a console\'s files, and its first page for any other address the console itself routes.',
    facts: [
      fact('Under /api', '404 as JSON', true),
      fact('Under assets/', 'Cached for a year'),
      fact('Everything else', 'no-cache', true),
      fact('Compression', '.br and .gz files made by the build', true),
    ],
    notes: [
      'A missing script or style is a 404 and never the first page: a stale tab must fail in a way it can recognize.',
      'In the admin server it is the router\'s not-found handler, so it can never shadow a route.',
    ],
    sources: ['server/spa.go', 'admin/ui_serve.go'],
    module: 'platform/servers',
  },
  {
    id: 'fd-console-headers', name: 'Console headers', kind: 'service', icon: 'shield-check',
    summary: 'The security headers of a console\'s answers, its Content-Security-Policy first.',
    facts: [
      fact('script-src', '\'self\'', true),
      fact('connect-src', '\'self\' and the https and wss origins of the endpoint map', true),
      fact('Framing', 'X-Frame-Options: DENY, frame-ancestors \'none\'', true),
      fact('Over TLS', 'Strict-Transport-Security for a year'),
    ],
    sources: ['server/headers.go'],
    module: 'platform/servers',
  },
  {
    id: 'fd-version', name: 'Version route', kind: 'service', icon: 'badge',
    summary: 'Answers the release the process runs, without a sign-in and never cached.',
    facts: [
      fact('Route', 'GET /api/v1/version', true),
      fact('Answer', 'version, commit, built', true),
      fact('In the admin server', '404 until the host calls SetBuild', true),
    ],
    sources: ['server/version.go', 'admin/build.go'],
    module: 'platform/console',
  },
  {
    id: 'fd-branding', name: 'Host branding', kind: 'service', icon: 'sparkles',
    summary: 'The name, mark and colors a product gives the admin console it embeds.',
    facts: [
      fact('Type', 'admin.HostBranding', true),
      fact('Read at', 'GET /branding/', true),
      fact('Colors from', 'brand-tokens.css in the product\'s console, else a preset', true),
      fact('Presets', 'blue, orange', true),
    ],
    notes: [
      'It is served without a sign-in, since the login page shows it.',
      'The product\'s mark is also the tab\'s icon.',
    ],
    sources: ['admin/ui_serve.go', 'admin/ui/src/stores/branding.ts'],
    module: 'platform/console',
  },
  {
    id: 'fd-product-console', name: 'Product console', kind: 'person', icon: 'dashboard',
    summary: 'A product\'s own Vue application, built on the kit. Its build writes the brand file the admin console takes.',
    facts: [fact('Vite plugin', 'brandTokens()', true)],
    sources: ['ui/src/vite/devProxy.mjs'],
  },
  {
    id: 'fd-router-guard', name: 'Route guard', kind: 'service', icon: 'user-check',
    summary: 'Decides in the browser which pages the signed-in user may open, from the same rules as the server.',
    facts: [
      fact('Needs', 'signedIn, write, administrator, superAdministrator', true),
      fact('Refused', 'Sent to the first page the user may open'),
    ],
    notes: [
      'The server decides at each request. The guard only says it earlier.',
      'The roles are read again at each page load and when the page comes back into view.',
    ],
    sources: ['admin/ui/src/router.ts', 'admin/ui/src/lib/access.ts'],
    module: 'platform/console',
  },

  // --- Observability -------------------------------------------------------
  {
    id: 'z-fd-accounts', name: 'Every NATS account', kind: 'zone', icon: 'users',
    summary: 'The processes that publish: services and agents, each in its own account.',
  },
  {
    id: 'fd-logger', name: 'Logger', kind: 'service', icon: 'scroll',
    summary: 'Writes structured lines to standard error, and to NATS once a publisher is attached.',
    facts: [
      fact('Subject', 'sys.log.{service}.{publicKey}', true),
      fact('Rate', 'At most 100 lines a second per logger'),
    ],
    notes: [
      'API and gateway keys are cut to their prefix in every line, before it is written anywhere.',
      'Publishing does not wait. A line NATS cannot take is still on standard error.',
      'The NATS client signs each line with its key.',
    ],
    sources: ['logger/logger.go', 'logger/capture.go', 'logger/nats_hook.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-metrics-publisher', name: 'Store metrics publisher', kind: 'service', icon: 'gauge',
    summary: 'Reads the size and counters of a process\'s stores and publishes them on an interval.',
    facts: [
      fact('Subject', 'sys.metrics.{service}', true),
      fact('Interval in cmd/admin', 'metrics.collect_interval_seconds, 30 by default', true),
    ],
    sources: ['storemetrics/publisher.go', 'cmd/admin/collectors.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-usage-publisher', name: 'AI usage publisher', kind: 'service', icon: 'dollar',
    summary: 'Publishes what each assistant run used, from the process it ran in.',
    sources: ['ai/usage/'],
  },
  {
    id: 'fd-collectors', name: 'Collectors', kind: 'service', icon: 'inbox',
    summary: 'The admin server\'s connection in every account: takes in logs, metrics and AI usage, and serves the admin API there.',
    facts: [
      fact('Service', 'log_collector', true),
      fact('Log lines', 'A sender 100 a second, an account 1,000'),
      fact('Usage records', 'A sender 50 a second, an account 500'),
    ],
    notes: [
      'What is dropped is counted, and reported in one line a minute per account and kind.',
      'A log line signed by another key than its subject names is dropped. One without a signature is taken until its sender has signed one, so that earlier versions are collected.',
      'The id, the time, the account and the sender of an entry are the collector\'s, never the publisher\'s.',
    ],
    sources: ['admin/collectors.go', 'admin/log_sender.go', 'admin/logstore.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-log-store', name: 'Log store', kind: 'store', icon: 'scroll',
    summary: 'The collected log lines of every account, oldest dropped first.',
    facts: [
      fact('File', 'logs.db', true),
      fact('Entries', '100,000 by default'),
      fact('Size', '256 MiB'),
      fact('Pruned to', '90% of both bounds'),
      fact('One entry', 'At most 16 KiB, marked when it was cut'),
    ],
    sources: ['admin/logstore.go', 'logentry/logentry.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-metrics-store', name: 'Metrics store', kind: 'store', icon: 'chart',
    summary: 'The readings of every store, by service and store name.',
    facts: [
      fact('File', 'metrics.db', true),
      fact('Entries', '100,000 by default'),
    ],
    sources: ['admin/metricsstore.go'],
    module: 'platform/observability',
  },
  {
    id: 'fd-usage-store', name: 'AI usage store', kind: 'store', icon: 'dollar',
    summary: 'What each assistant run and gateway call used, for the usage and spend pages.',
    facts: [
      fact('File', 'ai_usage.db', true),
      fact('Kept', '90 days'),
    ],
    sources: ['admin/ai_usage_store.go'],
    module: 'platform/data',
  },

  // --- The other stores of a process ---------------------------------------
  {
    id: 'fd-secrets-key', name: 'Seal key', kind: 'store', icon: 'key',
    summary: 'The key the admin store\'s secrets are sealed with, in a file beside the store.',
    facts: [
      fact('File', 'secrets.key', true),
      fact('Mode', '0600', true),
    ],
    notes: [
      'It is made only for a store that holds nothing sealed yet. A sealed store without its key does not open.',
      'Losing it makes every seed, token and secret of the store unreadable.',
    ],
    sources: ['admin/secrets.go', 'admin/sealatrest.go'],
    module: 'platform/data',
  },
  {
    id: 'fd-ai-store', name: 'Assistant store', kind: 'store', icon: 'chat',
    summary: 'The assistant\'s conversations.',
    status: 'optional',
    needs: 'ai.enabled, on unless set to false',
    facts: [fact('File', 'ai/ai.db', true)],
    sources: ['cmd/admin/ai.go'],
    module: 'platform/data',
  },
  {
    id: 'fd-queue-store', name: 'Queue store', kind: 'store', icon: 'checklist',
    summary: 'The queue server\'s jobs.',
    status: 'optional',
    needs: 'queue_server.port',
    facts: [fact('File', 'queue.db', true)],
    sources: ['cmd/admin/queue.go'],
    module: 'platform/data',
  },
  {
    id: 'fd-gateway-store', name: 'Gateway store', kind: 'store', icon: 'router',
    summary: 'The model gateway\'s own records.',
    status: 'optional',
    needs: 'gateway_server.port',
    facts: [fact('File', 'gateway.db', true)],
    sources: ['cmd/admin/gateway.go'],
    module: 'platform/data',
  },

  // --- Documentation sites -------------------------------------------------
  {
    id: 'fd-docs-site', name: 'Built documentation', kind: 'store', icon: 'book',
    summary: 'A product\'s documentation site, built to plain files and embedded in its binary.',
    facts: [
      fact('Built with', 'Astro Starlight, configured by the kit\'s docsSite'),
      fact('Default base', '/docs', true),
    ],
    sources: ['docs/DOCSITE.md'],
    module: 'platform/docsite',
  },
  {
    id: 'fd-docsite-load', name: 'Section index', kind: 'service', icon: 'search',
    summary: 'Splits every page at its headings and keeps the sections in memory with a keyword index.',
    facts: [
      fact('Function', 'docsite.Load', true),
      fact('Heading path', 'Counts twice in the ranking'),
      fact('Excerpt', '320 characters'),
    ],
    notes: ['A configuration key or a path is indexed whole and by its parts, so either finds its section.'],
    sources: ['docsite/site.go', 'docsite/search.go', 'docsite/extract.go'],
    module: 'platform/docsite',
  },
  {
    id: 'fd-docsite-handler', name: 'Documentation handler', kind: 'service', icon: 'lock',
    summary: 'Serves the site to browsers that hold a documentation session, and sends the others to the gate.',
    facts: [
      fact('Session route', '{prefix}/_session', true),
      fact('Session lasts', 'As long as the token, at most 24 h'),
      fact('Sessions', 'At most 10,000, in memory'),
    ],
    notes: ['Pages are opened by plain navigation, which carries no bearer. The cookie stands in for it.'],
    sources: ['docsite/handler.go', 'docsite/session.go'],
    module: 'platform/docsite',
  },
  {
    id: 'fd-docs-gate', name: 'Documentation gate', kind: 'service', icon: 'key',
    summary: 'A page of the product\'s console that trades the user\'s bearer for a documentation session.',
    facts: [fact('Component', 'DocsGate', true)],
    sources: ['ui/src/index.ts', 'docs/DOCSITE.md'],
    module: 'platform/docsite',
  },
  {
    id: 'fd-docsearch', name: 'Documentation tools', kind: 'service', icon: 'book',
    summary: 'The two read-only tools an assistant searches and reads the documentation with.',
    facts: [fact('Tools', '{prefix}docs_search, {prefix}docs_read', true)],
    notes: ['Search is by keyword from the start. Vectors are added when there is an embedding credential.'],
    sources: ['ai/docsearch/corpus.go'],
    module: 'platform/docsite',
  },

  // --- Tests and releases --------------------------------------------------
  {
    id: 'z-fd-ci', name: 'Workflows', kind: 'zone', icon: 'workflow',
    summary: 'The repository\'s workflows. They run on hosted machines.',
  },
  {
    id: 'fd-maintainer', name: 'Maintainer', kind: 'person', icon: 'user',
    summary: 'A person who changes the platform and tags its releases.',
  },
  {
    id: 'fd-repo', name: 'Platform repository', kind: 'store', icon: 'repo',
    summary: 'The Go module, the UI kit and the admin console, in one repository under one version.',
    facts: [fact('Release', 'A tag v0.x.y on main', true)],
    sources: ['go.mod', 'ui/package.json', 'AGENTS.md'],
    module: 'platform/release',
  },
  {
    id: 'fd-ci-go', name: 'Go tests', kind: 'service', icon: 'check',
    summary: 'Build, vet and test in three shards side by side, each with the race detector.',
    facts: [
      fact('Shards', 'admin, ai/gateway, rest', true),
      fact('Test limit', '30 minutes a shard'),
    ],
    sources: ['.github/workflows/test.yml'],
    module: 'platform/release',
  },
  {
    id: 'fd-ci-ui', name: 'Kit and console tests', kind: 'service', icon: 'check',
    summary: 'Type-checks and tests the UI kit, then tests and builds the admin console against it.',
    notes: ['The console links the kit by path, so a change to both is tested together.'],
    sources: ['.github/workflows/test.yml'],
    module: 'platform/release',
  },
  {
    id: 'fd-ci-secrets', name: 'Secret scan', kind: 'service', icon: 'search',
    summary: 'Runs gitleaks over the whole history.',
    notes: ['The pre-commit hook runs the same scan over the staged changes. The tool\'s download is checked against a fixed SHA-256.'],
    sources: ['.github/workflows/test.yml', '.githooks/pre-commit'],
    module: 'platform/release',
  },
  {
    id: 'fd-ci-publish', name: 'Release workflow', kind: 'service', icon: 'rocket',
    summary: 'On a version tag, tests the UI kit, gives it the tag\'s version and publishes it.',
    facts: [
      fact('Runs on', 'A pushed tag v*', true),
      fact('Secret', 'NPM_TOKEN', true),
    ],
    notes: ['It runs the kit\'s checks alone. The Go tests run on the push to main.'],
    sources: ['.github/workflows/release.yml'],
    module: 'platform/release',
  },
  {
    id: 'fd-npm', name: 'npm registry', kind: 'external', icon: 'package',
    summary: 'The public registry the UI kit is published to, as source.',
    facts: [fact('Package', '@bboxsys/ui', true)],
    sources: ['ui/package.json'],
    module: 'platform/release',
  },
  {
    id: 'fd-consumer', name: 'Product repository', kind: 'store', icon: 'repo',
    summary: 'A product built on the platform. It takes the Go module by tag and the kit from the registry.',
    facts: [
      fact('Go version', 'go.mod', true),
      fact('Kit version', 'package.json', true),
      fact('Development', 'A local go.work onto a checkout', true),
    ],
    notes: ['Neither the module nor the kit needs a token.'],
    sources: ['AGENTS.md', 'docs/UPGRADING.md'],
    module: 'platform/release',
  },
]
