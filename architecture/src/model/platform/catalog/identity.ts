// Identity and trust: who a caller is, how they sign in, what they may do,
// and the secrets and certificates behind it.
//
// The records marked SHARED are named by other areas' views. Add to them,
// and never rename or remove their ids.
import type { Element } from '../../types'
import { fact } from '../../build'

export const IDENTITY_ELEMENTS: Element[] = [
  // SHARED
  {
    id: 'user', name: 'User', kind: 'person', icon: 'user',
    summary: 'A person on record in an account, with the administrator, user or viewer role.',
    facts: [
      fact('Store id', '{accountID}:{email}', true),
      fact('Key', 'an nkey of its own; the public key is the subject of its tokens'),
      fact('Roles', 'administrator, user, viewer', true),
      fact('Password', 'bcrypt, cost 12'),
      fact('Groups', 'what the identity provider named at the last sign-in through it, at most 64'),
    ],
    notes: [
      'An administrator of the ADMIN account is a super administrator, who may act on any account.',
      'What tells a user from an agent or a service on record is the e-mail address.',
      'The groups authorize nothing and are in no token. The assistant\'s budgets give a group\'s members an allowance by them.',
    ],
    sources: ['user/user.go', 'user/groups.go', 'user/role.go', 'admin/agent_identity.go'],
    module: 'platform/identity',
  },
  // SHARED
  {
    id: 'idp', name: 'Identity provider', kind: 'external', icon: 'fingerprint',
    summary: 'An OpenID Connect provider a console can sign people in through.',
    status: 'optional',
    needs: 'An OIDC connection on the account.',
    facts: [
      fact('Scopes by default', 'openid email profile groups', true),
      fact('Groups claim by default', 'groups', true),
    ],
    notes: ['When the connection maps groups to roles, the provider decides the roles at every sign-in.', 'The groups are kept on the user at every sign-in, mapped or not.'],
    sources: ['admin/oidc.go', 'user/oidc.go'],
    module: 'platform/signin',
  },
  // SHARED
  {
    id: 'vault', name: 'Secrets vault', kind: 'store', icon: 'vault',
    summary: 'Secrets and credentials in the admin store, sealed at rest.',
    facts: [
      fact('A secret', 'a name, a description and versions, in one account'),
      fact('A version', '1 to 16 named values of at most 64 KiB each'),
      fact('Earlier versions', 'readable for 24 h after they are replaced, by default'),
      fact('Audit', 'kept 90 days, never with a value'),
    ],
    notes: [
      'A person writes values and never reads one back.',
      'Only an agent or a service with a grant reads a value.',
    ],
    sources: ['admin/secrets_vault.go', 'docs/AGENT_PAIRING_AND_SECRETS.md'],
    module: 'platform/vault',
  },
  // SHARED
  {
    id: 'pki-ca', name: 'Certificate authority', kind: 'store', icon: 'file-key',
    summary: 'The root and intermediate authority the platform issues certificates from.',
    facts: [
      fact('Root certificate', 'admin_server.intermediate_ca_file', true),
      fact('Intermediate', 'admin_server.intermediate_cert_file, intermediate_key_file', true),
      fact('Valid for', '10 years, root and intermediate'),
      fact('Keys', 'ECDSA P-384'),
    ],
    notes: [
      'The intermediate signs. The root\'s key signs the next intermediate and nothing else, and no process reads it, so it can be taken offline.',
      'An existing authority is never written over: a replaced root orphans every certificate issued under the old one.',
    ],
    sources: ['pki/ca.go', 'pki/intermediate.go', 'pki/servicecerts/authority.go'],
    module: 'platform/pki',
  },

  // Zones
  {
    id: 'z-id-admin', name: 'ADMIN account', kind: 'zone', icon: 'shield-check',
    summary: 'The account whose administrators are super administrators.',
    sources: ['admin/server.go'],
    module: 'platform/identity',
  },
  {
    id: 'z-id-account', name: 'Another account', kind: 'zone', icon: 'users',
    summary: 'A tenant: a NATS account, whose identities, subjects and records are apart from every other account\'s.',
    sources: ['user/account.go'],
    module: 'platform/identity',
  },
  {
    id: 'z-id-admin-server', name: 'Admin server', kind: 'zone', icon: 'shield',
    summary: 'The admin server, which holds the admin store and signs every token.',
    sources: ['admin/server.go'],
  },
  {
    id: 'z-id-check', name: 'Inside a service', kind: 'zone', icon: 'filter',
    summary: 'What a request passes in a platform service before its handler runs.',
    sources: ['admin/client/auth.go', 'admin/client/id.go'],
    module: 'platform/access',
  },

  // Identity
  {
    id: 'id-operator', name: 'Operator', kind: 'store', icon: 'key',
    summary: 'The key at the top: it signs the JWT of every account.',
    facts: [fact('Made', 'on the first start, with the ADMIN and SYS accounts and the first user')],
    notes: ['Its seed is sealed in the admin store and no route answers it.'],
    sources: ['user/operator.go', 'admin/server.go'],
    module: 'platform/identity',
  },
  {
    id: 'id-account', name: 'Account', kind: 'store', icon: 'users',
    summary: 'A tenant: a NATS account with a key that signs the token of each of its identities.',
    facts: [
      fact('Id', 'the account\'s public key'),
      fact('JWT', 'GET /jwt/v1/accounts/{accountID}', true),
    ],
    notes: [
      'The JWT route needs no sign-in: it is where the NATS server resolves an account, and it holds no secret.',
      'The ADMIN, SYS and nodes accounts cannot be deleted.',
      'Names are not unique, but for those the platform or its host finds an account by: which one is meant is on record, and a second is refused.',
    ],
    sources: ['user/account.go', 'admin/server.go'],
    module: 'platform/identity',
  },
  {
    id: 'id-sys', name: 'SYS account', kind: 'store', icon: 'activity',
    summary: 'The NATS system account, over which changed account JWTs are pushed to the controller.',
    notes: ['It is the one account without JetStream.'],
    sources: ['admin/server.go', 'admin/claimspush.go'],
    module: 'platform/identity',
  },
  {
    id: 'id-service', name: 'Service identity', kind: 'service', icon: 'server',
    summary: 'The identity of a program: a name in an account, with a key and no role.',
    facts: [
      fact('Store id', '{accountID}:{name}', true),
      fact('Known to products by', 'its public key'),
    ],
    notes: [
      'A service never administers, whatever its record says.',
      'What it may do in a product is what the product grants its public key.',
      'What it may do on the admin server\'s routes from another process is a capability.',
    ],
    sources: ['user/service.go', 'admin/sessions.go', 'admin/agent_identity.go'],
    module: 'platform/service-identities',
  },
  {
    id: 'id-jwt', name: 'User JWT', kind: 'store', icon: 'fingerprint',
    summary: 'The one credential of every identity: a NATS user JWT that is also the HTTP bearer.',
    facts: [
      fact('Issuer', 'the account\'s key'),
      fact('Subject', 'the identity\'s public key'),
      fact('Carries', 'an expiry, the roles as tags, the NATS permissions'),
    ],
    notes: [
      'No record keeps one: it is minted when it is asked for.',
      'NATS goes by what the JWT says. The HTTP check reads the record again at each request, where the store is in the process.',
    ],
    sources: ['user/user.go', 'admin/client/auth.go'],
    module: 'platform/identity',
  },
  {
    id: 'id-claims-push', name: 'Claims push', kind: 'service', icon: 'send',
    summary: 'Sends an account\'s JWT to the running controller when a revocation or a deletion changed it.',
    facts: [
      fact('Retried', 'when the system connection comes back, and every minute while it is up'),
    ],
    notes: ['The collectors do it on their own connection. A process that runs none calls StartClaimsPush; without either, a revocation reaches a running controller only when it fetches the account again.'],
    sources: ['admin/claimspush.go', 'admin/jetstream.go'],
    module: 'platform/identity',
  },

  // Sign-in
  {
    id: 'id-signin-limit', name: 'Sign-in limits', kind: 'service', icon: 'gauge',
    summary: 'Slows password guessing: a limit per address and a lock per user.',
    facts: [
      fact('Per address', '10 attempts, refilled at 10 a minute'),
      fact('Per user', '5 failures within 15 minutes lock sign-in for 15 minutes'),
      fact('Over the address limit', '429 with Retry-After'),
      fact('Locked', '403 account locked, with Retry-After'),
    ],
    notes: [
      'The address limit is asked before the lock is read or a password is hashed, so a flood costs little.',
      'A lock ends by itself; an administrator can end it earlier.',
    ],
    sources: ['admin/client/signinlimit.go', 'admin/client/auth.go'],
    module: 'platform/signin',
  },
  {
    id: 'id-session', name: 'Session', kind: 'service', icon: 'timer',
    summary: 'The end of every sign-in: a JWT minted for the user and answered with what a console needs.',
    facts: [
      fact('Answer', 'user, token, activity, service_endpoints, is_new_user, is_super_admin', true),
      fact('Lifetime', 'tokenValidMinutes of the host', true),
    ],
    notes: [
      'There is no refresh route for a bearer: when the token expires, the person signs in again.',
      'Password and single sign-on end in the same function, so both answer the same thing.',
    ],
    sources: ['admin/server.go'],
    module: 'platform/signin',
  },
  {
    id: 'id-oidc', name: 'OIDC sign-in', kind: 'service', icon: 'fingerprint',
    summary: 'The authorization code flow of the admin server: it starts a sign-in, checks what comes back and finds or makes the user.',
    status: 'optional',
    needs: 'An OIDC connection on the account.',
    facts: [
      fact('Start', 'POST /api/v1/oidc/{slug}/authorize', true),
      fact('Return', 'GET /api/v1/oidc/{slug}/callback', true),
      fact('State and nonce', '32 random bytes each, used once, 10 minutes'),
    ],
    notes: ['The session comes back in the address\'s fragment, which a browser does not send to a server. A failure is only sign_in_failed there; the reason is in the log.'],
    sources: ['admin/oidc.go', 'admin/server.go'],
    module: 'platform/signin',
  },
  {
    id: 'id-oidc-connection', name: 'OIDC connection', kind: 'store', icon: 'plug',
    summary: 'An account\'s settings for its identity provider, one per account.',
    status: 'optional',
    needs: 'An administrator sets it with PUT /api/v1/oidc/connection.',
    facts: [
      fact('Return addresses', 'redirect_uri and up to 16 additional_redirect_uris, one per origin'),
      fact('New people', 'auto_provision, on by default, with default_roles (user)'),
      fact('Roles', 'group_role_mappings', true),
    ],
    notes: ['The client secret is sealed and never answered. A change of the issuer, the client or a return address must carry it again, so that nobody can point a stored secret somewhere else.'],
    sources: ['user/oidc.go', 'admin/server.go'],
    module: 'platform/signin',
  },
  {
    id: 'id-totp', name: 'Two-factor codes', kind: 'service', icon: 'phone',
    summary: 'A user\'s TOTP enrolment, and the check of a code for a host that asks for one.',
    status: 'optional',
    needs: 'The user enrols from the profile page.',
    facts: [
      fact('Code', 'RFC 6238, 6 digits, 30 s, one step either side'),
      fact('Enrolment', 'confirmed within 10 minutes'),
      fact('Failures', '5 within 15 minutes refuse every code for 15 minutes'),
    ],
    notes: [
      'The password sign-in does not ask for a code. It is a step-up: a host calls VerifyTOTP before an act it wants confirmed.',
      'A code is taken once.',
    ],
    sources: ['admin/totp.go', 'docs/TELEGRAM.md'],
    module: 'platform/signin',
  },
  {
    id: 'id-invitation', name: 'Invitation', kind: 'store', icon: 'mail',
    summary: 'A single offer to join an account with given roles.',
    facts: [fact('Valid for', '72 h by default'), fact('Role', 'user by default')],
    notes: ['The token travels in a request\'s body, never in a path. The older routes with the token in the path answer 410.'],
    sources: ['user/invitation.go', 'admin/server.go'],
    module: 'platform/signin',
  },

  // Access
  {
    id: 'id-middleware', name: 'ID middleware', kind: 'service', icon: 'search',
    summary: 'Names the account and the user a request claims to be, before anything is checked.',
    facts: [
      fact('Account', 'X-Blackbox-AccountID, else the path, else ?accountID=', true),
      fact('User of a bearer', 'the token\'s subject; the wrapper sets it again once it is proved'),
      fact('User of a password', 'the e-mail of the pair, and nothing else'),
    ],
    notes: ['It must be on the router before any route that authenticates.'],
    sources: ['admin/client/id.go'],
    module: 'platform/access',
  },
  {
    id: 'id-auth', name: 'Auth wrappers', kind: 'service', icon: 'shield-check',
    summary: 'The functions a route is wrapped in, each asking one thing of the caller.',
    facts: [
      fact('Refused credential', '401'),
      fact('Refused caller', '403'),
      fact('Cache', 'none: a deletion or a revocation counts at the next request'),
    ],
    notes: ['A service in another process has no store: it checks the signature, the issuer, the lifetime and the trusted account, answers an API key 401, and every Require wrapper 403.'],
    sources: ['admin/client/auth.go', 'docs/DEVELOPER.md'],
    module: 'platform/access',
  },
  {
    id: 'id-handler', name: 'Handler', kind: 'service', icon: 'route',
    summary: 'The code behind a route, which reads the caller from the request\'s context.',
    facts: [
      fact('Reads', 'AccountIDFromContext, UserIDFromContext, ReadOnlyFromContext, APIKeyFromContext', true),
    ],
    sources: ['admin/client/auth.go'],
    module: 'platform/access',
  },

  // Keys and tokens
  {
    id: 'id-program', name: 'Script or system', kind: 'person', icon: 'terminal',
    summary: 'A program outside that calls the API without a person signing in.',
    sources: ['docs/DEVELOPER.md'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-apikey', name: 'API keys', kind: 'store', icon: 'key',
    summary: 'Long-lived, revocable bearers for one identity of the platform, kept as hashes.',
    facts: [
      fact('Form', 'bbk_ and 32 random bytes in base64url', true),
      fact('Kept', 'the SHA-256 alone'),
      fact('At most', '20 per identity'),
      fact('Expiry', 'none, or 1 to 3650 days'),
    ],
    notes: [
      'It opens this platform, which an API token does not.',
      'The secret is answered once, when the key is made.',
    ],
    sources: ['admin/apikeys.go', 'admin/client/apikey.go'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-apitoken', name: 'API tokens', kind: 'store', icon: 'wallet',
    summary: 'Credentials for other services that an account keeps here, sealed, for the backend to use.',
    facts: [
      fact('Scope', 'user (the owner alone) or account (every member)'),
      fact('Answered as', 'APITokenView: has_token, never the secret', true),
      fact('What it is for', 'metadata: resource_type, resource_id, endpoint, tags'),
    ],
    notes: [
      'It opens somebody else\'s service, which an API key does not.',
      'A change of where the credential is sent must carry the secret again.',
      'Members use an account\'s token; administrators write it.',
    ],
    sources: ['admin/apitoken.go', 'docs/DEVELOPER.md'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-resolver', name: 'APITokenResolver', kind: 'service', icon: 'shuffle',
    summary: 'Turns a stored API token into the bearer a backend sends.',
    facts: [
      fact('Static token', 'returned as stored'),
      fact('OIDC token', 'minted, and cached until shortly before it expires'),
    ],
    notes: ['A refresh token the provider replaced is sealed back into the store before the bearer is answered.'],
    sources: ['admin/apitoken_oidc.go', 'docs/OIDC_API_TOKENS.md'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-oidctoken', name: 'oidctoken', kind: 'service', icon: 'timer',
    summary: 'Mints short-lived bearers from durable OAuth 2.0 and OpenID Connect inputs, for any provider.',
    facts: [
      fact('Grants', 'client_credentials, password, refresh_token', true),
      fact('Renewed', '60 s before expiry, or a fifth of the lifetime for a short token'),
      fact('Addresses', 'https only, without credentials in them'),
    ],
    notes: ['Two calls for the same credential at once share one mint.', 'The issuer the provider names must be the one configured.'],
    sources: ['oidctoken/oidctoken.go', 'oidctoken/manager.go'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-token-issuer', name: 'Token issuer', kind: 'external', icon: 'key',
    summary: 'The OpenID Connect issuer in front of another service\'s API.',
    status: 'optional',
    needs: 'An API token with an oidc_auth_mode tag.',
    sources: ['oidctoken/oidctoken.go'],
    module: 'platform/apikeys',
  },
  {
    id: 'id-target-api', name: 'Another service\'s API', kind: 'external', icon: 'globe',
    summary: 'What a backend calls with a credential from the store.',
    sources: ['docs/OIDC_API_TOKENS.md'],
    module: 'platform/apikeys',
  },

  // Service identities
  {
    id: 'id-service-session', name: 'Service session', kind: 'service', icon: 'sync',
    summary: 'Keeps the credentials of one service identity current inside the admin server\'s process.',
    facts: [
      fact('JWT lifetime', '24 h'),
      fact('Renewed', 'at half of it; a failure is tried again every minute'),
      fact('On a renewal', 'SetJWT and Reconnect on every attached client', true),
    ],
    notes: ['A session by account id never makes the account, so one that outlives its account cannot bring it back.'],
    sources: ['admin/sessions.go'],
    module: 'platform/service-identities',
  },
  {
    id: 'z-id-process', name: 'Another process', kind: 'zone', icon: 'boxes',
    summary: 'A process of the product beside the one that hosts the admin server.',
    module: 'platform/service-identities',
  },
  {
    id: 'id-capabilities', name: 'Capabilities', kind: 'service', icon: 'badge',
    summary: 'What each service identity may do on the routes that name a capability, as the host gave it at its start.',
    status: 'optional',
    needs: 'The host calls SetServiceProcesses.',
    facts: [
      fact('The platform\'s', 'identities.resolve, agents.manage, gateway.keys, gateway.read', true),
      fact('Kept', 'in memory, by account and public key'),
      fact('Asked by', 'Auth.RequireCapability, Auth.HasCapability', true),
    ],
    notes: [
      'No route sets one, and no record and no token holds one.',
      'An agent, a person, an API key and a gateway key never have one.',
      'A service made again under the name of a deleted one has none until the host names it again.',
    ],
    sources: ['admin/capabilities.go', 'admin/client/capability.go', 'docs/INSTALLATION.md'],
    module: 'platform/service-identities',
  },
  {
    id: 'id-installation', name: 'installation', kind: 'service', icon: 'plug',
    summary: 'The clients a process beside the admin server works with: its session, the bearer checks, and the routes a capability opens.',
    facts: [
      fact('Every call', 'installation.Send: HTTPS alone, 10 s and 8 MiB by default', true),
      fact('No answer', 'ErrUnavailable, never a no', true),
    ],
    notes: ['It never links the admin server or its store.', 'A redirect is not followed, and no error quotes a URL or a value.', 'NewBinder exchanges a bearer that is sent on for one that is good at the called service alone.'],
    sources: ['installation/client.go', 'installation/binder.go', 'docs/INSTALLATION.md'],
    module: 'platform/service-identities',
  },
  {
    id: 'id-credentials-file', name: 'Credentials file', kind: 'store', icon: 'file-key',
    summary: 'A NATS credentials file for a user or a service, minted when it is asked for and kept nowhere.',
    facts: [
      fact('A user\'s own', 'POST /api/v1/users/me/credentials', true),
      fact('A service\'s', 'POST /api/v1/services/{id}/credentials', true),
      fact('Lifetime', 'that of a session'),
    ],
    notes: [
      'It leaves the process, so a service\'s file always has both allow lists.',
      'The file of a service the host named in a process is for super administrators alone: who holds it has its capabilities.',
    ],
    sources: ['admin/credentials_file.go', 'user/permissions.go'],
    module: 'platform/service-identities',
  },
  {
    id: 'id-nats-client', name: 'NATS client', kind: 'service', icon: 'plug',
    summary: 'A messenger connection of a service, signed in with a JWT and its seed.',
    facts: [fact('Inbox', 'messenger.ClientOptions.InboxPrefix', true)],
    notes: ['An identity that hears its own inbox alone must ask for replies there. Package server reads that from the JWT.'],
    sources: ['messenger/client.go', 'server/server.go'],
    module: 'platform/service-identities',
  },
  {
    id: 'id-permissions', name: 'Session permissions', kind: 'service', icon: 'filter',
    summary: 'The functions that write the publish and subscribe lists into a JWT, by kind of identity.',
    notes: [
      'The NATS server enforces the lists from the JWT; the platform only writes them.',
      'A change on the record counts at the next JWT.',
    ],
    sources: ['user/permissions.go'],
    module: 'platform/permissions',
  },

  // Vault
  {
    id: 'id-secret-version', name: 'Secret versions', kind: 'store', icon: 'layers',
    summary: 'The values of a secret, one sealed document per version.',
    facts: [
      fact('Key of a value', '[a-z0-9][a-z0-9_.-]{0,62}', true),
      fact('Record', 'secretversion', true),
    ],
    notes: ['A version past its overlap answers 404 at once, and its record goes at the next write.'],
    sources: ['admin/secrets_vault.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-secret-grant', name: 'Secret grants', kind: 'store', icon: 'user-check',
    summary: 'Which agents and services may read which secret.',
    facts: [fact('Keyed by', '{secret}:{public key}', true)],
    notes: [
      'A person cannot be granted one: the route answers 400.',
      'A grant that belongs to a managed agent follows its definition, and the route answers 409.',
    ],
    sources: ['admin/secrets_vault.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-secret-audit', name: 'Secret audit', kind: 'store', icon: 'clipboard',
    summary: 'One record per read, write, grant, revoke and delete of a secret, never with a value.',
    facts: [
      fact('Kept', '90 days'),
      fact('Outcome', 'ok, denied, not_found', true),
      fact('Transport', 'nats, https, local', true),
    ],
    notes: ['It outlives the secret: deleting one leaves its audit to age out.'],
    sources: ['admin/secrets_vault.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-secret-import', name: 'Secret import', kind: 'service', icon: 'note',
    summary: 'A call a host makes for values that arrive as files: it writes a version only when the values changed.',
    status: 'optional',
    needs: 'The host calls ImportSecret.',
    facts: [fact('Recorded as', 'import:{source}', true)],
    sources: ['admin/secrets_vault.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-seal', name: 'Sealing', kind: 'service', icon: 'lock',
    summary: 'Encrypts the secret fields of the admin store\'s records when they are written, and opens them when they are read.',
    facts: [
      fact('Cipher', 'AES-256-GCM'),
      fact('Bound to', 'the record\'s key and the field'),
      fact('Form', 'enc2:', true),
    ],
    notes: [
      'A value moved to another record, account or field does not open.',
      'A value in clear where a sealed one belongs is refused when it is read.',
    ],
    sources: ['admin/secrets.go', 'admin/sealrecords.go', 'admin/sealatrest.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-seal-key', name: 'Seal key file', kind: 'store', icon: 'file-key',
    summary: 'The 32-byte key that seals the admin store, in a file beside it.',
    facts: [
      fact('File', 'secrets.key beside the store, or the path the host gives'),
      fact('Mode', '0600', true),
    ],
    notes: ['It is made on the first start alone. A store that holds sealed values and has lost its key does not open: a new key is never made for it.'],
    sources: ['admin/secrets.go', 'admin/store.go'],
    module: 'platform/vault',
  },
  {
    id: 'id-verify-sealed', name: 'VerifySealed', kind: 'service', icon: 'check',
    summary: 'Opens every sealed value of an admin store with a key and reports counts, to show that a restored copy is readable.',
    facts: [fact('Reports', 'sealed, opened, in clear and unreadable, by kind')],
    notes: ['It reads only, and neither its report nor its error holds a name or a value.'],
    sources: ['admin/sealed.go'],
    module: 'platform/vault',
  },

  // PKI
  {
    id: 'id-root-key', name: 'Root key', kind: 'store', icon: 'key',
    summary: 'The private key of the root authority, which signs the next intermediate and nothing else.',
    facts: [fact('File', 'ca.key.pem, mode 0600')],
    notes: ['No process reads it. Move it away to keep it offline.'],
    sources: ['pki/servicecerts/authority.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-servicecerts', name: 'servicecerts', kind: 'service', icon: 'badge',
    summary: 'Prepares the certificates of one start of a process: the bundle, the client pair and the external pair.',
    facts: [
      fact('Prepare', 'once per start; what an earlier start issued is not kept'),
      fact('Check', 'does the same for a validation, and writes nothing'),
    ],
    notes: ['An issued key is in memory alone; no file holds it.'],
    sources: ['pki/servicecerts/servicecerts.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-ca-bundle', name: 'CA bundle', kind: 'store', icon: 'library',
    summary: 'The one file of certificate authorities both sides of a connection verify against.',
    facts: [
      fact('File', 'security.ca_file, or ca-bundle.pem in the data directory'),
      fact('Written when', 'security.ca_files or security.issue_client_certificate is set'),
    ],
    notes: ['It is written beside its place and renamed, so a start cut short leaves the earlier one whole.'],
    sources: ['pki/servicecerts/servicecerts.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-cert-files', name: 'Server certificate files', kind: 'store', icon: 'file-key',
    summary: 'The certificate and key every server of the process presents.',
    facts: [fact('Keys', 'security.cert_file, security.key_file', true)],
    sources: ['pki/servicecerts/servicecerts.go', 'server/options.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-filepair', name: 'FilePair', kind: 'service', icon: 'sync',
    summary: 'Serves a certificate from its files and follows them when they change, without a restart.',
    facts: [fact('Reads the files', 'every 30 s by default')],
    notes: [
      'It compares what the files hold, not their times, so it follows a Kubernetes Secret volume, whose links are swapped as a whole.',
      'A new pair is served only when both files parse and the key belongs to the certificate. Until then the earlier pair stays.',
    ],
    sources: ['pki/filepair.go', 'server/server.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-client-pair', name: 'Issued client pair', kind: 'store', icon: 'badge',
    summary: 'The certificate a process\'s own NATS clients present, issued for one start.',
    status: 'optional',
    needs: 'security.issue_client_certificate, and the intermediate authority.',
    facts: [fact('Use', 'client authentication alone'), fact('Names', 'the host name and localhost')],
    notes: ['A certificate of a public authority may be for servers only, and the NATS server would refuse it from a client. This one is made for clients.'],
    sources: ['pki/servicecerts/servicecerts.go', 'pki/intermediate.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-external-pair', name: 'External pair', kind: 'store', icon: 'globe',
    summary: 'A second certificate of the NATS server, for clients that reach it from outside by another name.',
    status: 'optional',
    needs: 'controller.external_hosts, and the intermediate authority.',
    sources: ['pki/servicecerts/servicecerts.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-letsencrypt', name: 'letsencrypt', kind: 'service', icon: 'badge',
    summary: 'Gets and renews a server certificate from Let\'s Encrypt.',
    status: 'optional',
    needs: 'A Let\'s Encrypt configuration with an e-mail address, a domain and a cache directory.',
    facts: [
      fact('Challenges', 'dns-01, http-01', true),
      fact('DNS providers', 'cloudflare, route53, digitalocean, godaddy, namecheap', true),
      fact('Looks', 'every 12 h; renews 30 days before the expiry by default'),
    ],
    notes: ['When it is on, a server takes its certificate from here and not from its files.'],
    sources: ['letsencrypt/manager.go', 'letsencrypt/dns_providers.go', 'server/server.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-acme', name: 'Let\'s Encrypt', kind: 'external', icon: 'cloud',
    summary: 'The public certificate authority, reached with the ACME protocol.',
    status: 'optional',
    needs: 'The letsencrypt package turned on.',
    sources: ['letsencrypt/manager.go'],
    module: 'platform/pki',
  },
  {
    id: 'id-clientip', name: 'clientip', kind: 'service', icon: 'ethernet',
    summary: 'Decides which address a request came from.',
    facts: [
      fact('By default', 'the connection\'s peer'),
      fact('Behind a proxy', 'X-Forwarded-For, only from SetTrustedProxies'),
    ],
    notes: ['The sign-in limit goes by this address. Behind a proxy that is not listed, every caller shares one limit.'],
    sources: ['clientip/clientip.go', 'admin/client/auth.go'],
    module: 'platform/pki',
  },
]
