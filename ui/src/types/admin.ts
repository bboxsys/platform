// Wire types of the platform admin server API, transcribed from the Go types
// in github.com/bboxsys/platform (admin/, user/, pki/, logentry/,
// storemetrics/). Shared by every SPA that signs in through the admin server.
// When a Go type changes, update it here and release the kit.

export type Role = 'administrator' | 'user' | 'viewer'
export const ROLES: Role[] = ['administrator', 'user', 'viewer']

// OIDCConnection mirrors the server's public OIDC connection shape (no secret).
export interface OIDCConnection {
  account_id: string
  slug: string
  enabled: boolean
  issuer_url: string
  client_id: string
  redirect_uri: string
  // The callbacks of other consoles of this connection, one per origin.
  additional_redirect_uris?: string[]
  scopes: string[]
  groups_claim: string
  group_role_mappings: Record<string, string>
  auto_provision: boolean
  default_roles: string[]
  created_at?: string
  updated_at?: string
}

// OIDCConnectionInput is the write payload. client_secret is optional: omit it
// to keep the stored secret (the server never returns it).
export interface OIDCConnectionInput {
  slug: string
  enabled: boolean
  issuer_url: string
  client_id: string
  client_secret?: string
  redirect_uri: string
  // The callbacks of other consoles of this connection, one per origin.
  additional_redirect_uris?: string[]
  scopes: string[]
  groups_claim: string
  group_role_mappings: Record<string, string>
  auto_provision: boolean
  default_roles: string[]
}

// An identity as the admin answers it (IdentityView in admin/server.go):
// never its seed and never a stored token. A credentials file comes only
// from its own route (POST users/me/credentials, POST
// services/{id}/credentials), minted at the call.
export interface UserBase {
  id: string
  created_at: string
  roles: string[]
  publicKey: string
  claims: unknown
  account_id: string
  // Unix seconds: a token issued before it is refused. 0 or absent when
  // never set.
  tokens_valid_after?: number
}

// The operator as GET /api/v1/admin answers it (OperatorView): no seed and
// no token.
export interface Operator {
  id: string
  created_at: string
  name: string
  public_key: string
  claims: unknown
}

// The answer of POST users/me/revoke-sessions and
// users/{userID}/revoke-sessions.
export interface RevokeSessionsResponse {
  tokens_valid_after: number
}

export interface User extends UserBase {
  email: string
  // The groups the identity provider named at the user's last sign-in
  // through it, replaced at each; absent without one. Read-only, and they
  // authorize nothing (that is roles).
  groups?: string[]
  firstname: string
  lastname: string
  oauth_provider?: string
  oauth_subject?: string
  picture?: string
  profile_photo?: string
  theme_preference?: 'system' | 'dark' | 'light' | ''
  preferences?: Record<string, string>
}

export interface Service extends UserBase {
  name: string
  // The service process the host named it in and what it may do there
  // (docs/INSTALLATION.md), both absent when there is none. No route sets
  // them.
  process?: string
  capabilities?: string[]
}

export interface Agent extends UserBase {
  host_id: string
  hostname: string
  // Pairing and managed agents (docs/AGENT_PAIRING_AND_SECRETS.md): the
  // agent's name, a DNS label unique in its account; managed_by and kind
  // for an agent defined outside the console, which the console shows
  // read-only; last_seen from pairing, sign-in, renewal and secret reads.
  name?: string
  managed_by?: string
  kind?: AgentKind
  last_seen?: string
}

// One identity as GET /api/v1/identity-names answers it (super admins):
// what a store id {accountID}:{email} or a NATS public key stands for.
// name, account_id and account_name are absent when unknown. Mirrors
// IdentityNameView in admin/identity_names.go.
export type IdentityKind = 'user' | 'agent' | 'service' | 'unknown'

export interface IdentityName {
  identity: string
  kind: IdentityKind
  name?: string
  account_id?: string
  account_name?: string
}

export interface UserConfig {
  email?: string
  firstname?: string
  lastname?: string
  password?: string
  roles?: string[]
  account_id?: string
  name?: string
  host_id?: string
  hostname?: string
}

export interface Activity {
  id: string
  last_ip: string
  last_ipv4: string
  active: boolean
  login_count: number
  failed_login_count: number
  last_failed_login: string
  locked: boolean
  locked_at: string
  loggedin: boolean
  last_login: string
  last_activity: string
}

// The paged form of an admin list route (GET /api/v1/accounts, users,
// activities, services, agents, serviceendpoints, pki/certificates,
// apitokens, accounts/me/apitokens, invitations). A request that names
// limit (1 to 200) or offset gets this instead of the complete array;
// total counts the whole collection and next_offset is present while
// has_more is true.
export interface Page {
  total: number
  limit: number
  offset: number
  has_more: boolean
  next_offset?: number
}

export interface ListPage<T> extends Page {
  items: T[]
}

export interface Account {
  id: string
  created_at: string
  name: string
  description: string
  owner: string
  public_key: string
  token: string
  claims: unknown
}

export interface AccountConfig {
  name: string
  description: string
  owner: string
  operator_id?: string
}

export interface AccountStats {
  account_id: string
  user_count: number
  active_count: number
}

export type InvitationStatus = 'pending' | 'accepted' | 'expired' | 'revoked'

export interface Invitation {
  id: string
  token: string
  account_id: string
  invited_by: string
  email: string
  roles: string[]
  status: InvitationStatus
  created_at: string
  expires_at: string
  accepted_at?: string
  accepted_by?: string
}

export interface InvitationConfig {
  email: string
  roles: string[]
  ttl_hours?: number
  account_id?: string
}

// What POST /api/v1/invitations/lookup answers: never the token.
export interface PublicInvitation {
  id: string
  account_id: string
  account_name: string
  invited_by_name: string
  email: string
  roles: string[]
  status: InvitationStatus
  expires_at: string
}

export interface InvitationAcceptRequest {
  email?: string
  password: string
  firstname?: string
  lastname?: string
}

export interface ServiceEndpoint {
  kind: string
  url: string
  // Set for a service that is a process apart: it is sent tokens made for it
  // (POST service-tokens) and no others. See authFor of the session store.
  audience?: string
  health: Record<string, never>
  proxy_host?: string
  proxy_port?: number
}

// The answer of POST /api/v1/service-tokens.
export interface ServiceToken {
  token: string
  audience: string
  // Seconds.
  expires_in: number
}

export interface LoginResponse {
  user: User
  token: string
  activity: Activity
  service_endpoints: Record<string, ServiceEndpoint>
  is_super_admin: boolean
  is_new_user?: boolean
  invite_token?: string
}

export interface OAuthNewUserResponse {
  is_new_user: true
  email: string
  name: string
  picture: string
  oauth_subject: string
}

export interface OAuthPublicConfig {
  enabled: boolean
  google?: { client_id: string; redirect_uri: string }
  allow_self_service_accounts?: boolean
}

// GET /api/v1/oidc/config?account_id= (or ?slug=): whether the account has
// an enabled OIDC connection, and its slug. Never a secret.
export interface OIDCPublicConfig {
  enabled: boolean
  slug?: string
  // The name of the connection's account and the host of its identity
  // provider (platform v0.41.0), which the button that starts it names.
  account_name?: string
  issuer_host?: string
}

// The body of POST /api/v1/oauth/google/authorize and POST
// /api/v1/oidc/{slug}/authorize. invite_token is the invitation a new user
// signs in to redeem; return_to the same-origin path the OIDC callback
// sends the browser back to (the admin keeps "/" for anything else).
export interface SignInAuthorizeRequest {
  invite_token?: string
  return_to?: string
}

// The answer of both authorize routes: the identity provider's address,
// which the console navigates to.
export interface SignInAuthorizeResponse {
  url: string
}

export interface UserDetail {
  user: User
  activity?: Activity
}

export interface AgentConfigurationOptions {
  account_id: string
  host_id: string
  hostname: string
}

export interface AgentConfiguration {
  account_id: string
  host_id: string
  jwt: string
  seed: string
  certificate: string
  private_key: string
  ca: string
  controller_url: string
  // Pairing and sign-in. Mirrors user.AgentConfiguration.
  name?: string
  kind?: AgentKind
  admin_url?: string
  transports?: AgentTransport[]
  jwt_expires_at?: string
  secrets?: string[]
}

// Agent pairing, sign-in and secrets: the wire types of
// docs/AGENT_PAIRING_AND_SECRETS.md (admin/managed_agents.go,
// admin/secrets*.go, user/agent.go).

export type AgentKind = 'kubernetes' | 'host'

// One way from an agent to the control plane, in the order it tries them.
export interface AgentTransport {
  kind: 'nats' | 'websocket' | 'https'
  url: string
  server_name?: string
  handshake_first?: boolean
}

// The body of POST /api/v1/pairing-tokens. ttl_minutes defaults to 60, at
// most 1440.
export interface PairingTokenInput {
  agent: string
  ttl_minutes?: number
}

// A pairing token not yet used or expired (GET /api/v1/pairing-tokens).
export interface PairingToken {
  id: string
  agent: string
  expires_at: string
  created_by: string
}

// The answer of POST /api/v1/pairing-tokens: the only time token is shown.
export interface PairingTokenCreated extends PairingToken {
  token: string
}

// A managed agent as GET /api/v1/managed-agents lists it. Mirrors
// ManagedAgentState in admin/managed_agents.go.
export interface ManagedAgentState {
  name: string
  account_id: string
  managed_by: string
  kind: AgentKind
  roles?: string[]
  secrets?: string[]
  missing_secrets?: string[]
  public_key: string
  paired: boolean
  last_seen?: string
}

// One version of a secret. readable_until is set on an earlier version
// while its overlap after a rotation lasts.
export interface SecretVersion {
  version: number
  created_at: string
  created_by: string
  readable_until?: string
}

// An identity (a public key) that may read a secret. A managed grant comes
// from a managed agent and is removed only with it.
export interface SecretGrant {
  identity: string
  name: string
  managed_by?: string
}

// A secret as its administrators see it: names of keys, never values.
export interface SecretView {
  name: string
  description: string
  keys: string[]
  version: number
  versions: SecretVersion[]
  grants: SecretGrant[]
  updated_at: string
  updated_by: string
}

// The body of PUT /api/v1/secrets/{name}. values writes a new version.
export interface SecretInput {
  description?: string
  values?: Record<string, string>
}

export type SecretAuditAction = 'read' | 'write' | 'grant' | 'revoke' | 'delete'
export type SecretAuditOutcome = 'ok' | 'denied' | 'not_found'

// One line of GET /api/v1/secrets/{name}/audit, newest first. Never a value.
export interface SecretAuditRecord {
  at: string
  identity: string
  identity_name: string
  action: SecretAuditAction
  secret: string
  version: number
  transport: 'nats' | 'https' | ''
  outcome: SecretAuditOutcome
}

// The keys of a secret value: [a-z0-9][a-z0-9_.-]{0,62}, one to
// SECRET_MAX_KEYS per version, each value at most SECRET_MAX_VALUE_BYTES.
export const SECRET_KEY_PATTERN = /^[a-z0-9][a-z0-9_.-]{0,62}$/
export const SECRET_MAX_KEYS = 16
export const SECRET_MAX_VALUE_BYTES = 64 * 1024
// A secret's name and an agent's name are DNS labels.
export const DNS_LABEL_PATTERN = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

// An API key: a long-lived, revocable bearer for one identity (GET
// /api/v1/apikeys, /api/v1/accounts/me/apikeys and
// /api/v1/services/{id}/apikeys). Not an APIToken, which is a credential
// for another system. The secret is never listed. Mirrors
// admin.APIKeyView.
export interface APIKeyView {
  id: string
  name: string
  account_id: string
  // The store id of the user or service the key acts as, and which it is.
  identity: string
  kind: 'user' | 'service'
  // The key reads and writes nothing.
  read_only: boolean
  // The services the key is good at (APIKeyServices); absent for a key that
  // is good at every service.
  services?: string[]
  // The store id of the user who made the key.
  created_by: string
  created_at: string
  // Absent for no expiry.
  expires_at?: string
  // To the minute; absent until the key is used.
  last_used_at?: string
}

// The body of the two routes that make a key. expires_in_days 0 or absent
// is no expiry.
export interface APIKeyInput {
  name: string
  expires_in_days?: number
  read_only?: boolean
  // Absent or empty is every service.
  services?: string[]
}

// The answer of GET /api/v1/apikeys/services: what a key may name, and the
// one to offer first. None where every key is good at every service.
export interface APIKeyServices {
  services: string[]
  proposed?: string
}

// The answer of the two routes that make a key: the one time key, the
// secret, is shown.
export interface APIKeyCreated extends APIKeyView {
  key: string
}

// The answer of DELETE /api/v1/apikeys/{id}. deleted is false for an
// unknown key and for one that is not the caller's to revoke.
export interface APIKeyDeleted {
  id: string
  deleted: boolean
}

export type APITokenType = 'cloudflare' | 'navionics' | 'thunderforest' | 'openstreetmap' | 'bearer' | 'custom'
export const API_TOKEN_TYPES: APITokenType[] = ['cloudflare', 'navionics', 'thunderforest', 'openstreetmap', 'bearer', 'custom']

// user: only the owner sees and uses it (GET/POST/PUT/DELETE /api/v1/apitokens).
// account: every user in the account sees and uses it; administrators manage
// it (/api/v1/accounts/me/apitokens). The scope is fixed by the route, not
// by the body.
export type APITokenScope = 'user' | 'account'
export const API_TOKEN_SCOPES: APITokenScope[] = ['user', 'account']

// Which resource a token authenticates against. Opaque to the platform.
export interface APITokenMetadata {
  resource_type?: string
  resource_id?: string
  resource_name?: string
  endpoint?: string
  tags?: Record<string, string>
}

// What the server returns. There is no secret field: the stored value is
// never sent back at any privilege level; has_token says whether one is set.
export interface APIToken {
  name: string
  type: APITokenType
  scope: APITokenScope
  id: string
  has_token: boolean
  metadata: APITokenMetadata
  user_id: string
  created_at: string
  updated_at: string
}

// Create body. On update every field is optional and an absent or empty
// token leaves the stored secret alone.
export interface APITokenInput {
  name: string
  type: APITokenType
  id?: string
  token?: string
  metadata?: APITokenMetadata
}

// How a stored API token yields the bearer the backend sends. static: the
// stored secret is the bearer. The OIDC modes store durable inputs (issuer,
// client ID, scopes, ... as metadata tags; the client secret, password, or
// refresh token sealed in the secret) and the backend mints short-lived
// tokens from them (admin.APITokenResolver in Go). See lib/apitokenAuth.ts
// for the tag names and the read/write helpers.
export type APITokenAuthMode = 'static' | 'client_credentials' | 'password' | 'refresh_token'
export const API_TOKEN_AUTH_MODES: APITokenAuthMode[] = ['static', 'client_credentials', 'password', 'refresh_token']

// Which token from the provider's response is sent as the bearer.
export type OIDCTokenField = 'access_token' | 'id_token'
export const OIDC_TOKEN_FIELDS: OIDCTokenField[] = ['access_token', 'id_token']

// How the client authenticates to the token endpoint. auto lets the backend
// choose from what discovery advertises; none is a public client.
export type OIDCClientAuthMethod = 'auto' | 'client_secret_basic' | 'client_secret_post' | 'none'
export const OIDC_CLIENT_AUTH_METHODS: OIDCClientAuthMethod[] = ['auto', 'client_secret_basic', 'client_secret_post', 'none']

export interface CertificateInfo {
  id: string
  subject: string
  issuer: string
  serial_number: string
  not_before: string
  not_after: string
  dns_names?: string[]
  ip_addresses?: string[]
  is_ca: boolean
  type: 'server' | 'ca' | 'intermediate' | 'agent' | 'letsencrypt' | string
  status: 'valid' | 'expiring' | 'expired' | string
  days_remaining: number
  file_path?: string
}

export interface PKIStatus {
  enabled: boolean
  lets_encrypt?: {
    enabled: boolean
    provider: string
    domains: string[]
    email: string
    challenge_type: string
    cert_cache_path: string
  }
  internal_pki?: {
    cert_file: string
    key_file: string
    ca_file: string
    has_ca: boolean
    has_cert: boolean
    has_key: boolean
  }
  certificates: CertificateInfo[]
}

export interface LogEntry {
  id: string
  timestamp: number
  service: string
  level: string
  message: string
  component: string
  /** OS hostname of the node that published the entry; absent from entries stored before it was recorded. */
  hostname?: string
  /** The account the entry arrived in, stamped by the collector; absent from entries stored before it was. */
  account?: string
  /** The public key of the identity that published the entry, from its subject; absent when unknown. */
  sender?: string
  /** The collector cut the entry to its size cap. */
  truncated?: boolean
  fields?: Record<string, unknown>
}

/** One group of GET /api/v1/logs/summary: a field value and how many matching entries carry it. */
export interface LogBucket {
  key: string
  count: number
}

// One store's metrics (the store's Metrics). The sizes are bytes allocated
// on disk: size_lsm the table files, size_vlog the value log, size_total
// every file of the store's directory.
export interface StoreMetrics {
  size_lsm: number
  size_vlog: number
  size_total: number
  // An estimate from the store's table index, not a count of live keys:
  // superseded and deleted keys count until compaction drops them, and keys
  // still in memory tables count only after a flush.
  num_keys: number
  num_levels: number
  num_tables: number
  level_sizes: { level: number; num_tables: number; size: number }[] | null
  block_cache_hits: number
  block_cache_misses: number
  disk_total: number
  disk_free: number
  disk_used_pct: number
  put_ops: number
  get_ops: number
  delete_ops: number
}

export interface StoreMetricsEntry {
  id: string
  timestamp: number
  hostname: string
  service: string
  store_name: string
  metrics: StoreMetrics
}

export interface NatsConnInfo {
  cid: number
  kind?: string
  type?: string
  ip: string
  port: number
  start: string
  last_activity: string
  rtt?: string
  uptime: string
  idle: string
  pending_bytes: number
  in_msgs: number
  out_msgs: number
  in_bytes: number
  out_bytes: number
  subscriptions: number
  name?: string
  lang?: string
  version?: string
  tls_version?: string
  authorized_user?: string
  account?: string
  subscriptions_list?: string[]
  name_tag?: string
}

export interface NatsConnz {
  server_id: string
  now: string
  num_connections: number
  total: number
  offset: number
  limit: number
  connections: NatsConnInfo[]
}

export interface NatsVarz {
  server_id: string
  server_name: string
  version: string
  go: string
  host: string
  port: number
  max_connections: number
  max_payload: number
  start: string
  now: string
  uptime: string
  mem: number
  cores: number
  cpu: number
  connections: number
  total_connections: number
  routes: number
  leafnodes: number
  in_msgs: number
  out_msgs: number
  in_bytes: number
  out_bytes: number
  slow_consumers: number
  subscriptions: number
  [key: string]: unknown
}

// Job queue (platform/job, served by platform/queue and proxied by the admin
// server at /api/v1/queue)
export type QueueJobState = 'waiting' | 'started' | 'complete' | 'cancelled' | 'error'

export interface QueueJob {
  id: string
  service: string
  name: string
  payload?: unknown
}

export interface QueueJobStatus {
  job_id: string
  service: string
  job_name: string
  timestamp: string
  state: QueueJobState | ''
  running: boolean
  result: string
  errors?: string[]
}

export interface QueueRecord {
  job: QueueJob
  status?: QueueJobStatus | null
}

// AI assistant (platform/ai, served by the admin server at /api/v1/ai).
// These mirror ai/message.go, ai/session.go, and the admin AI routes.
export interface AIUsage {
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  // Cost in millionths of a US dollar, when the provider reports one (the
  // model gateway reads OpenRouter's usage.cost). Absent means unknown.
  cost_micros?: number
  // The thinking or reasoning tokens the model reported: part of
  // output_tokens, never added to it. Absent on older records.
  thinking_tokens?: number
}

export interface AIToolCall {
  id: string
  name: string
  input: unknown
}

// ai.Result as the loop records it: the content handed to the model and
// whether the tool reported a failure.
export interface AIToolResultContent {
  content: string
  is_error?: boolean
}

export interface AIToolResult {
  id: string
  name: string
  result: AIToolResultContent
  // Set when the approval policy refused the call; result then carries
  // the message the model was given.
  denied?: boolean
}

export type AIRole = 'user' | 'assistant'

export interface AIMessage {
  role: AIRole
  // The provider's native content blocks, kept verbatim for the model.
  content: unknown
  // The user's prompt or the assistant's visible text.
  text?: string
  tool_calls?: AIToolCall[]
  tool_results?: AIToolResult[]
  created_at: string
}

export interface AISession {
  id: string
  account_id: string
  user_id: string
  title?: string
  // Ties the session to something of the host's, for example a note
  // ("note:{id}"); absent for an ordinary conversation and from an older
  // server.
  ref?: string
  provider: string
  model: string
  credential?: string
  messages: AIMessage[]
  usage: AIUsage
  created_at: string
  updated_at: string
}

export interface AISessionSummary {
  id: string
  title?: string
  // As AISession.ref.
  ref?: string
  provider: string
  model: string
  // The vault name of the model credential (a gateway alias in gateway
  // mode); absent from an older server.
  credential?: string
  message_count: number
  usage: AIUsage
  created_at: string
  updated_at: string
}

export interface AISessionInput {
  title?: string
  // Ties the new session to something of the host's (at most 200
  // characters); sessions.list({ ref }) finds it again.
  ref?: string
  // The vault name of the model credential; empty picks the first visible.
  credential?: string
}

// A change to a session: any field may be left out. A new credential
// switches the conversation's model from the next message on; once the
// session has messages it must be of the same provider kind as the
// session's (409 otherwise).
export interface AISessionUpdate {
  // An empty title clears it.
  title?: string
  // Moves the session to another of the host's things (a new note's
  // conversation once the note is saved); empty clears it.
  ref?: string
  // The vault name of the model credential, as status lists it.
  credential?: string
}

export type AIEventType = 'text' | 'thinking' | 'tool_use' | 'tool_result' | 'usage' | 'compaction' | 'done' | 'error'

// One item of the stream a run emits; only the fields relevant to type
// are set.
export interface AIEvent {
  type: AIEventType
  // The delta for text and thinking, the summary for compaction.
  text?: string
  call?: AIToolCall
  result?: AIToolResult
  usage?: AIUsage
  // end_turn, max_tokens, refusal, max_turns, a budget_ reason
  // (budget_exceeded: the caller's or the account's assistant budget is
  // spent; budget_uncosted: a budget holds the caller and the model reports
  // no cost; budget_unavailable: the budgets cannot be read), or a
  // provider-specific reason.
  stop_reason?: string
  error?: string
}

export interface AICredentialRef {
  name: string
  provider: string
  model: string
  // The provider kind a session on it records (a session's provider):
  // a gateway alias is anthropic or openai_compat. A session with
  // messages switches only to a model of its own kind. Absent from an
  // older server, or when the provider cannot be built.
  kind?: string
}

export interface AIStatus {
  enabled: boolean
  // The credential a session gets when none is named.
  model: AICredentialRef | null
  // Every model credential the caller may name when creating a session or
  // switching one, the default first.
  models: AICredentialRef[]
  embedding: AICredentialRef | null
  tools: string[]
  mcp_servers: string[]
  allow_writes: boolean
}

export interface AIDocument {
  id: string
  content: string
  metadata?: Record<string, string>
}

export interface AISearchResult {
  id: string
  content: string
  metadata: Record<string, string>
  similarity: number
}

// The kinds of AI credential POST /api/v1/ai/credentials/test accepts.
export type AICredentialKind = 'ai_model' | 'ai_embedding' | 'ai_rerank' | 'mcp_server'

// One selectable assistant from GET /api/v1/ai/services: the admin's own
// ('admin'), a service assistant a product registered with the admin's
// gateway (its id is the service's), or 'all', the coordinator that asks
// the others (admin.AssistantServiceInfo).
export interface AssistantService {
  id: string
  name: string
}

// Why a credential test failed (aiCheckResult.error_kind in admin/ai_check.go).
export type AICredentialCheckErrorKind = 'auth' | 'not_found' | 'unreachable' | 'rejected' | 'unsupported'

// The answer of POST /api/v1/ai/credentials/test. A failed test is a 200
// with ok false; message is safe to show (it never carries the secret).
export interface AICredentialCheck {
  ok: boolean
  name: string
  kind: AICredentialKind
  latency_ms: number
  message: string
  error_kind?: AICredentialCheckErrorKind
  model?: string
  display_name?: string
  context_window?: number
  max_output?: number
  dimensions?: number
  tools?: number
}

// One model a provider's endpoint serves (ai.ModelInfo).
export interface AIModelOption {
  id: string
  display_name?: string
  context_window?: number
}

// The body of POST /api/v1/ai/credentials/models: the form's provider and
// endpoint, with either the key typed into it or the name of a saved
// credential whose stored key (and endpoint, when none is given) is used.
export interface AIModelsInput {
  provider: string
  endpoint?: string
  token?: string
  name?: string
}

// Its answer. A failure is a 200 with ok false; message never carries the
// secret.
export interface AIModelsResult {
  ok: boolean
  provider: string
  models: AIModelOption[]
  message?: string
  error_kind?: AICredentialCheckErrorKind
}

// AI usage (platform/ai/usage, collected by the admin server and served at
// /api/v1/ai/usage). These mirror ai.RunRecord (ai/usage_sink.go), and
// usage.Record, usage.Totals, and usage.Heartbeat (ai/usage/usage.go).

// One run as stored and reported. The ai.RunRecord fields are embedded in
// the Go struct, so they sit flat beside id/instance/host. duration is a Go
// time.Duration: integer nanoseconds.
export interface AIUsageRecord {
  id: string
  instance: string
  service?: string
  host: string
  account_id: string
  user_id: string
  // The assistant session, or for a model gateway call the client's
  // session id (Claude Code's x-claude-code-session-id); empty when none.
  session_id: string
  // The client's agent within the session (x-claude-code-agent-id), for a
  // gateway call that names one.
  agent_id?: string
  provider: string
  model: string
  credential?: string
  // The model gateway alias and operation (embeddings, rerank, chat,
  // messages, count_tokens); absent for an assistant run.
  alias?: string
  operation?: string
  turns: number
  tool_calls: number
  usage: AIUsage
  stop_reason?: string
  error?: string
  started: string
  duration: number
  at: string
  source_account?: string
  // The public key that published the record over NATS; absent for a
  // record written in process.
  sender?: string
  // Set when the counts are the gateway's estimate (a stream the caller
  // left) rather than the upstream's own.
  estimated?: boolean
  // Set when usage.cost_micros is what the tokens would have cost at list
  // price, reported by a tool on a subscription: never money spent.
  notional?: boolean
}

// Cumulative counters (usage.Totals).
export interface AIUsageTotals {
  runs: number
  turns: number
  tool_calls: number
  errors: number
  usage: AIUsage
  // The cost of the notional records, in millionths of a US dollar; never
  // part of usage.cost_micros, and never to be added to it. Absent when
  // there is none.
  notional_micros?: number
}

// What an instance reports every heartbeat interval (usage.Heartbeat).
export interface AIUsageHeartbeat {
  instance: string
  service?: string
  host: string
  version?: string
  provider?: string
  model?: string
  started_at: string
  at: string
  interval_seconds: number
  totals: AIUsageTotals
  source_account?: string
  sender?: string
}

// One running instance as the collector knows it (GET /api/v1/ai/usage/instances).
// id is "{instance}@{host}".
export interface AIInstanceSummary {
  id: string
  instance: string
  service?: string
  host: string
  version?: string
  provider?: string
  model?: string
  source_account?: string
  // The sender of the last message accepted for the instance.
  sender?: string
  // The sender is an agent whose messages over NATS come without its
  // signature.
  unsigned?: boolean
  started_at: string
  last_seen: string
  online: boolean
  interval_seconds: number
  totals: AIUsageTotals
  last_run_at?: string
}

// What GET /api/v1/ai/usage/summary groups by: one field, or a list of up
// to 8, each named once (sent comma-separated). instance is
// "{instance}@{host}"; day the UTC date YYYY-MM-DD; identity the run's
// user_id (a gateway caller's identity); alias, operation and provider the
// model gateway's; sender the public key that published the record;
// on_behalf_account and on_behalf_user the account and the caller another
// deployment's assistant said a gateway call was made for (an admin from
// platform v0.57.0 on; an earlier one answers 400 for them).
export type AIUsageGroupBy =
  | 'instance' | 'model' | 'account' | 'day' | 'identity' | 'alias' | 'operation' | 'provider' | 'sender'
  | 'on_behalf_account' | 'on_behalf_user'

// One row of GET /api/v1/ai/usage/summary. key is the values joined with
// "|" in the order asked (the value itself for one field); values maps each
// field asked to its value, "" when a record has none. first_at and last_at
// are the earliest and latest record of the group. Rows come sorted by
// day, ascending, when day is the only field, and by runs, most first,
// otherwise. values, first_at and last_at are absent from an admin before
// platform v0.40.0.
export interface AIUsageGroup {
  key: string
  values?: Partial<Record<AIUsageGroupBy, string>>
  totals: AIUsageTotals
  first_at?: string
  last_at?: string
}

// One client session's spend through the model gateway (GET
// /api/v1/ai/usage/sessions, admin AISessionSpend): the gateway calls of
// one identity that carry one session id. agents counts the distinct agent
// ids; zero when the client names none.
export interface AIUsageSession {
  session_id: string
  identity: string
  account_id?: string
  aliases: string[]
  agents: number
  calls: number
  errors: number
  usage: AIUsage
  first_seen: string
  last_seen: string
}

// The answer of GET /api/v1/ai/usage/runs: one page, newest first, the
// number of records that match the filters, and whether another match
// follows the page (absent from an admin before platform v0.40.0).
export interface AIUsageRunsPage {
  records: AIUsageRecord[]
  total: number
  more?: boolean
}

// The model gateway (platform/ai/gateway), as the admin's proxy under
// /api/v1/ai/gateway serves it. These mirror ai/gateway/admin.go.

// One upstream (GET /api/v1/ai/gateway/upstreams). Never carries the key.
export interface GatewayBalance {
  source: 'openrouter' | 'estimate'
  limit_usd?: number
  remaining_usd?: number
  used_usd: number
  // daily, weekly, monthly, total (OpenRouter) or month (estimate).
  period: string
  checked_at: string
  error?: string
}

export interface GatewayUpstream {
  name: string
  // openai_compatible, anthropic, bedrock or vertex.
  kind: string
  base_url: string
  // A bedrock upstream's region; a vertex upstream's project and location.
  region?: string
  project?: string
  location?: string
  credential?: string
  credential_file: boolean
  key_present: boolean
  // no_key, key_type, no_vault, vault_error, credential_file_unreadable,
  // credential_import_failed, or credential when a bedrock or vertex value
  // does not parse; absent when there is a usable key or none is needed.
  key_problem?: string
  provider_policy: boolean
  timeout_seconds: number
  last_error?: string
  last_error_at?: string
  last_ok_at?: string
  aliases: string[]
  // Aliases of an upstream that reports no cost and that have no prices:
  // their calls are recorded at 0, the price unknown.
  unpriced_aliases?: string[]
  // What is left of the upstream's budget: OpenRouter's from its API, or
  // monthly_limit_usd less the gateway's recorded cost (an estimate).
  balance?: GatewayBalance
}

// An alias's prices: decimal US dollars per million tokens, as strings so
// no precision is lost. Any may be absent.
export interface GatewayPrices {
  input?: string
  output?: string
  cache_read?: string
  cache_write_5m?: string
  cache_write_1h?: string
  // US dollars per call, added to the token prices.
  request?: string
  // US dollars per web search the model ran.
  web_search?: string
  // A decimal factor on every token price for a call that asks for US
  // inference (inference_geo "us").
  us_factor?: string
}

// One alias (GET /api/v1/ai/gateway/aliases).
export interface GatewayAlias {
  name: string
  type: 'embedding' | 'rerank' | 'chat' | 'messages'
  upstream: string
  model: string
  dimensions?: number
  input_type?: string
  data_collection: string
  zdr: boolean
  // OpenRouter providers a call may be routed to, in order; empty is any.
  providers: string[]
  // Absent when the alias has no price table.
  prices?: GatewayPrices
  // The alias a call goes to when this one's upstream fails.
  fallback?: string
  // "account" when the fallback may send under a looser data policy than
  // the alias; absent when it may not.
  fallback_policy?: 'account'
  // No price is set and the upstream reports no cost: the alias's calls
  // are recorded at 0 and count nothing against a budget.
  unpriced?: boolean
}

// A spend limit: decimal US dollars as strings. Either may be absent.
export interface GatewayBudget {
  daily_usd?: string
  monthly_usd?: string
}

// One grant (GET /api/v1/ai/gateway/grants). A static grant comes from the
// host's configuration and is read-only.
export interface GatewayGrant {
  identity: string
  aliases: string[]
  static: boolean
  // Set on a grant a managed agent carries: read-only, like a static one.
  managed_by?: string
  budget?: GatewayBudget
  updated_by?: string
  updated_at?: string
}

// The body of PUT /api/v1/ai/gateway/grants/{identity}.
export interface GatewayGrantInput {
  aliases: string[]
  budget?: GatewayBudget
}

// A gateway key of the caller's own identity (GET /api/v1/ai/gateway/keys).
// The secret is never listed.
export interface GatewayKey {
  id: string
  name: string
  identity: string
  account: string
  created_at: string
  expires_at?: string
  last_used_at?: string
}

// The body of POST /api/v1/ai/gateway/keys.
export interface GatewayKeyInput {
  name: string
  expires_in_days?: number
}

// The answer of POST /api/v1/ai/gateway/keys: the key with its secret,
// which is shown once and cannot be read again.
export interface GatewayKeyCreated extends Omit<GatewayKey, 'last_used_at'> {
  key: string
}

// Today's and this month's spend of one identity against its budget (GET
// /api/v1/ai/gateway/spend). day is YYYY-MM-DD and month YYYY-MM (UTC);
// the spend is in millionths of a US dollar. budget_source says where the
// budget comes from: the identity's stored grant, its static grant's
// configured budget, the gateway's default, or none.
export type GatewayBudgetSource = 'override' | 'grant' | 'static' | 'default' | ''

export interface GatewaySpend {
  identity: string
  day: string
  month: string
  daily_micros: number
  monthly_micros: number
  // The budget in effect and where it comes from.
  budget: GatewayBudget
  budget_source: GatewayBudgetSource
  // The identity's override, when one applies.
  override?: GatewayBudgetOverride
  // The budget without the override: what removing it returns to.
  configured?: GatewayBudget
  configured_source?: GatewayBudgetSource
  // The agent definition a managed grant comes from.
  managed_by?: string
}

// A budget set from the console over the configured one (GET, PUT and
// DELETE /api/v1/ai/gateway/budgets...). No limit set exempts.
export interface GatewayBudgetOverride {
  scope: 'default' | 'identity'
  identity?: string
  budget: GatewayBudget
  set_by: string
  set_at: string
}

// GET /api/v1/ai/gateway/budgets.
export interface GatewayBudgetSettings {
  // false: the configuration is the only source; writes answer 409.
  overrides_enabled: boolean
  configured: GatewayBudget
  default?: GatewayBudgetOverride
  effective: GatewayBudget
  identities: GatewayBudgetOverride[]
}

// The filters and page of GET /api/v1/ai/usage/runs.
export interface AIUsageRunsQuery {
  instance?: string
  host?: string
  account_id?: string
  model?: string
  limit?: number
  offset?: number
}
