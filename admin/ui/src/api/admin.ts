import { attachmentFilename, createAssistantClient, googleAuthorize, oidcAuthorize, request, requestText, streamEvents, usageGroupParam, type RequestAuth, type RequestOptions } from '@bboxsys/ui'
import { adminBase, useSessionStore } from '@/stores/session'
import type {
  Account, AccountConfig, AccountStats, Activity, Agent, AgentConfiguration, AgentConfigurationOptions, AICredentialCheck, AIModelsInput, AIModelsResult, AICredentialKind, AIDocument, AIEvent,
  AIInstanceSummary, AISearchResult, AISession, AISessionInput, AISessionSummary, AIStatus, AIUsageGroup, AIUsageGroupBy,
  AIUsageRunsPage, AIUsageRunsQuery, AIUsageSession, APIToken, APITokenInput,
  CertificateInfo, GatewayAlias, GatewayBudget, GatewayBudgetOverride, GatewayBudgetSettings, GatewayGrant, GatewayGrantInput, GatewayKey, GatewayKeyCreated, GatewayKeyInput, GatewaySpend, GatewayUpstream, IdentityName, Invitation, InvitationAcceptRequest, InvitationConfig, LogBucket, LoginResponse, LogEntry, NatsConnz,
  NatsVarz, OAuthNewUserResponse, OAuthPublicConfig, OIDCConnection, OIDCConnectionInput, OIDCPublicConfig, PKIStatus, SignInAuthorizeRequest,
  ManagedAgentState, PairingToken, PairingTokenCreated, PairingTokenInput, PublicInvitation, QueueRecord, RevokeSessionsResponse, SecretAuditRecord,
  SecretInput, SecretView, Service, ServiceEndpoint, StoreMetricsEntry, User, UserConfig, UserDetail } from '@bboxsys/ui'
import type { AliasInput, CatalogChange, CatalogSource, ConsoleCatalog, PricesInput, UpstreamInput } from '@/lib/gatewayCatalog'

// An upstream as the gateway answers it now: where it comes from and, for
// one added from the console, its saved settings (never its key).
export type CatalogUpstream = GatewayUpstream & { source?: CatalogSource; settings?: UpstreamInput }

// An alias with where it comes from, and every price key the gateway keeps.
export type CatalogAlias = Omit<GatewayAlias, 'prices'> & { source?: CatalogSource; prices?: PricesInput }

// What the usage summary may be grouped by: the kit's fields, and the
// account and user another deployment's assistant says a gateway call was
// made for (platform ai.RunRecord OnBehalfAccount, OnBehalfUser).
export type UsageGroupField = AIUsageGroupBy | 'on_behalf_account' | 'on_behalf_user'

// The assistant's budgets (platform ai/budget, admin/ai_budget.go). Amounts
// are US dollars as decimal strings; empty or "0" is no limit for that UTC
// day or month. Spend is in millionths of a US dollar.
export interface AIBudget {
  daily_usd?: string
  monthly_usd?: string
}

export type AIBudgetScope = 'default_account' | 'default_user' | 'account' | 'user' | 'group'

// One stored limit. An account's, a user's or a group's with no amount is
// no limit at all, whatever the default says. A group's is an allowance for
// each member, never a sum they share.
export interface AIBudgetLimit {
  scope: AIBudgetScope
  account_id?: string
  user_id?: string
  group?: string
  budget: AIBudget
  set_by?: string
  set_at?: string
}

// One account's (user_id absent) or one user's spend, with the budget that
// holds it now and the scope of the limit it comes from, absent for none.
export interface AIBudgetRow {
  account_id: string
  account_name?: string
  user_id?: string
  user_label?: string
  day_micros: number
  month_micros: number
  budget: AIBudget
  source?: AIBudgetScope
  // A user's groups, and the one whose allowance holds them when source is
  // "group".
  groups?: string[]
  group?: string
}

// One group of an account: a name the sign-in provider gave its users.
// Spend is what the members spent together, which no limit holds; budget is
// the allowance of each, absent when none is set.
export interface AIBudgetGroup {
  account_id: string
  account_name?: string
  group: string
  members: number
  day_micros: number
  month_micros: number
  budget?: AIBudget
  set_by?: string
  set_at?: string
}

export interface AIBudgetSettings {
  // How many runs one caller that a budget holds may have in flight at once.
  max_in_flight: number
  default_account?: AIBudgetLimit
  default_user?: AIBudgetLimit
  limits: AIBudgetLimit[] | null
  // Every group a user is in, and every one with an allowance.
  groups: AIBudgetGroup[] | null
  rows: AIBudgetRow[] | null
  day_ends: string
  month_ends: string
}

export interface AIBudgetMine {
  user: AIBudgetRow
  account: AIBudgetRow
  day_ends: string
  month_ends: string
}

function accountBudgetPath(accountId: string): string {
  return `/api/v1/ai/budgets/accounts/${encodeURIComponent(accountId)}`
}

function userBudgetPath(accountId: string, userId: string): string {
  return `${accountBudgetPath(accountId)}/users/${encodeURIComponent(userId)}`
}

function groupBudgetPath(accountId: string, group: string): string {
  return `${accountBudgetPath(accountId)}/groups/${encodeURIComponent(group)}`
}

// The SPA is served by the admin server, so the API is always same-origin
// (or VITE_ADMIN_URL in development). The service endpoint map is only
// used to link out to other services.
function base(): string {
  return adminBase()
}

function auth(): RequestAuth {
  return useSessionStore().auth
}

function call<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  return request<T>(`${base()}${path}`, { auth: auth(), ...opts })
}

// A credentials file as the admin answers it: minted at the call, kept by
// nothing, and named by its Content-Disposition.
export interface CredentialsFile {
  text: string
  filename: string
}

async function credentialsFile(path: string, fallback: string, opts: RequestOptions = {}): Promise<CredentialsFile> {
  const res = await requestText(`${base()}${path}`, { auth: auth(), method: 'POST', ...opts })
  return { text: res.text, filename: attachmentFilename(res.headers.get('Content-Disposition'), fallback) }
}

// Super admins may pass account_id to act on another tenant; the server
// ignores it for everyone else.
function scoped(accountId?: string): Record<string, string | undefined> {
  const s = useSessionStore()
  return s.isSuperAdmin && accountId && accountId !== s.accountId ? { account_id: accountId } : {}
}

export const accountsApi = {
  list: () => call<Account[]>('/api/v1/accounts'),
  me: () => call<Account>('/api/v1/accounts/me'),
  stats: () => call<Record<string, AccountStats>>('/api/v1/accounts/stats'),
  create: (cfg: AccountConfig) => call<Account>('/api/v1/accounts', { method: 'POST', json: cfg }),
  remove: (id: string) => call<void>(`/api/v1/accounts/${encodeURIComponent(id)}`, { method: 'DELETE' }),
}

// The user detail with whether the user has a two-factor enrolment
// (platform docs/TELEGRAM.md section 3).
export type UserDetailWithTOTP = UserDetail & { totp_enrolled?: boolean }

export const usersApi = {
  list: (accountId?: string) => call<User[]>('/api/v1/users', { query: scoped(accountId) }),
  get: (userId: string, accountId?: string) =>
    call<UserDetailWithTOTP>(`/api/v1/users/${encodeURIComponent(userId)}`, { query: scoped(accountId) }),
  // Removes another user's two-factor enrolment, for a lost device
  // (account administrators; a super admin for any account).
  resetTOTP: (userId: string, accountId?: string) =>
    call<void>(`/api/v1/users/${encodeURIComponent(userId)}/totp`, { method: 'DELETE', query: scoped(accountId) }),
  create: (cfg: UserConfig) => call<User>('/api/v1/users', { method: 'POST', json: cfg }),
  // accountId names the user's account for a super administrator (the
  // server takes account_id from them alone).
  remove: (id: string, accountId?: string) =>
    call<void>(`/api/v1/users/${encodeURIComponent(id)}`, { method: 'DELETE', query: scoped(accountId) }),
  // The signed-in user's own NATS credentials file. No route answers
  // another user's.
  credentials: () => credentialsFile('/api/v1/users/me/credentials', 'user.creds'),
  // Ends every session of a user: tokens issued before now are refused.
  revokeSessions: (userId: string, accountId?: string) =>
    call<RevokeSessionsResponse>(`/api/v1/users/${encodeURIComponent(userId)}/revoke-sessions`, { method: 'POST', query: scoped(accountId) }),
  unlock: (accountId: string, userId: string) =>
    call<Activity>(`/api/v1/accounts/${encodeURIComponent(accountId)}/users/${encodeURIComponent(userId)}/unlock`, { method: 'POST' }),
  activities: (accountId?: string) => call<Activity[]>('/api/v1/activities', { query: scoped(accountId) }),
  roles: () => call<string[]>('/api/v1/roles'),
}

// The caller's two-factor (TOTP) state and enrolment. The secret, the
// otpauth URI and the QR image are answered by startTOTP once and never
// again; nothing here keeps them beyond the dialog that shows them.
export interface TOTPState {
  enrolled: boolean
  enrolled_at: string | null
  pending: boolean
}

export interface TOTPEnrolment {
  secret: string
  otpauth_uri: string
  /** The otpauth URI as a PNG QR code, base64. */
  qr_png: string
  expires_at: string
}

export const meApi = {
  totp: () => call<TOTPState>('/api/v1/users/me/totp'),
  startTOTP: () => call<TOTPEnrolment>('/api/v1/users/me/totp', { method: 'POST' }),
  confirmTOTP: (code: string) => call<void>('/api/v1/users/me/totp/confirm', { method: 'POST', json: { code } }),
  removeTOTP: (code: string) => call<void>('/api/v1/users/me/totp/remove', { method: 'POST', json: { code } }),
  setTheme: (theme_preference: 'system' | 'dark' | 'light') =>
    call<{ theme_preference: string }>('/api/v1/users/me/theme', { method: 'PUT', json: { theme_preference } }),
  preferences: () => call<Record<string, string>>('/api/v1/users/me/preferences'),
  setPreference: (key: string, value: string) =>
    call<Record<string, string>>(`/api/v1/users/me/preferences/${encodeURIComponent(key)}`, { method: 'PUT', json: { value } }),
  deletePreference: (key: string) =>
    call<Record<string, string>>(`/api/v1/users/me/preferences/${encodeURIComponent(key)}`, { method: 'DELETE' }),
  uploadPhoto: (file: File) => {
    const body = new FormData()
    body.append('photo', file)
    return call<{ profile_photo: string }>('/api/v1/users/me/photo', { method: 'POST', body })
  },
  deletePhoto: () => call<void>('/api/v1/users/me/photo', { method: 'DELETE' }),
}

export const invitationsApi = {
  list: (accountId?: string) => call<Invitation[]>('/api/v1/invitations', { query: accountId ? { account_id: accountId } : {} }),
  create: (cfg: InvitationConfig) => call<Invitation>('/api/v1/invitations', { method: 'POST', json: cfg }),
  // By the invitation's id, never its token.
  revoke: (id: string, accountId?: string) =>
    call<void>(`/api/v1/invitations/${encodeURIComponent(id)}`, { method: 'DELETE', query: scoped(accountId) }),
  // Public: no session required. The token goes in the body, never in a
  // path or a query, so no request log holds it.
  lookup: (token: string) =>
    request<PublicInvitation>(`${adminBase()}/api/v1/invitations/lookup`, { method: 'POST', json: { token } }),
  redeem: (token: string, req: InvitationAcceptRequest) =>
    request<LoginResponse>(`${adminBase()}/api/v1/invitations/redeem`, { method: 'POST', json: { ...req, token } }),
}

// Per-account OIDC/SSO connection. get() returns 404 when none is configured.
export const oidcApi = {
  get: (accountId?: string) => call<OIDCConnection>('/api/v1/oidc/connection', { query: scoped(accountId) }),
  put: (conn: OIDCConnectionInput, accountId?: string) =>
    call<OIDCConnection>('/api/v1/oidc/connection', { method: 'PUT', json: conn, query: scoped(accountId) }),
  remove: (accountId?: string) =>
    call<{ result: string }>('/api/v1/oidc/connection', { method: 'DELETE', query: scoped(accountId) }),
}

// A service identity with what the product's host says of it: the process it
// runs in and its capabilities (docs/INSTALLATION.md), absent for one of
// none.
export type ServiceRow = Service & { process?: string; capabilities?: string[] }

export const servicesApi = {
  list: (accountId?: string) => call<ServiceRow[]>('/api/v1/services', { query: scoped(accountId) }),
  // In the account cfg.account_id names.
  create: (cfg: UserConfig) => call<Service>('/api/v1/services', { method: 'POST', json: cfg }),
  remove: (id: string, accountId?: string) =>
    call<void>(`/api/v1/services/${encodeURIComponent(id)}`, { method: 'DELETE', query: scoped(accountId) }),
  // A service's NATS credentials file, minted at the call (administrators).
  credentials: (id: string, accountId?: string) =>
    credentialsFile(`/api/v1/services/${encodeURIComponent(id)}/credentials`, 'service.creds', { query: scoped(accountId) }),
}

// What stored identities stand for (super admins): a user's store id or
// the public key of a user, an agent or a service, from any account. At
// most identityNamesMax ids a call; the answer has one entry per distinct
// id, in the order asked.
export const identityNamesMax = 500

export const identitiesApi = {
  names: (ids: string[]) => {
    const q = new URLSearchParams()
    for (const id of ids) q.append('id', id)
    return call<IdentityName[]>(`/api/v1/identity-names?${q}`)
  },
}

export const agentsApi = {
  list: (accountId?: string) => call<Agent[]>('/api/v1/agents', { query: scoped(accountId) }),
  // In the account cfg.account_id names.
  create: (cfg: UserConfig) => call<Agent>('/api/v1/agents', { method: 'POST', json: cfg }),
  remove: (id: string, accountId?: string) =>
    call<void>(`/api/v1/agents/${encodeURIComponent(id)}`, { method: 'DELETE', query: scoped(accountId) }),
  configuration: (opts: AgentConfigurationOptions) =>
    call<AgentConfiguration>('/api/v1/agents/configuration', { method: 'POST', json: opts }),
}

// One process of the installation beside the one that hosts the admin
// server. Mirrors ServiceProcessState in admin/service_processes.go. kind is
// '' for the identities of the hosting process itself.
export interface ServiceProcess {
  process: string
  kind: '' | 'host' | 'kubernetes'
  services: { service: string; account_id: string; public_key: string; capabilities?: string[] }[]
  joined_at?: string
  hostname?: string
  version?: string
  reported_at?: string
}

export interface ServicePairingToken {
  id: string
  process: string
  expires_at: string
  created_by: string
  created_at: string
}

// The answer that makes one: the only time token is shown.
export interface ServicePairingTokenCreated extends ServicePairingToken {
  token: string
}

export const serviceProcessesApi = {
  list: () => call<ServiceProcess[] | null>('/api/v1/services/processes').then(l => l ?? []),
  tokens: () => call<ServicePairingToken[] | null>('/api/v1/services/pairing-tokens').then(l => l ?? []),
  mint: (input: { process: string; ttl_minutes?: number }) =>
    call<ServicePairingTokenCreated>('/api/v1/services/pairing-tokens', { method: 'POST', json: input }),
  revoke: (id: string) =>
    call<{ id: string; deleted: boolean }>(`/api/v1/services/pairing-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),
}

// Pairing tokens (account administrators): one token lets one host become
// the named agent, once. The token itself is in the create answer only.
export const pairingApi = {
  list: (accountId?: string) =>
    call<PairingToken[] | null>('/api/v1/pairing-tokens', { query: scoped(accountId) }).then(l => l ?? []),
  create: (input: PairingTokenInput, accountId?: string) =>
    call<PairingTokenCreated>('/api/v1/pairing-tokens', { method: 'POST', json: input, query: scoped(accountId) }),
  revoke: (id: string, accountId?: string) =>
    call<{ id: string; deleted: boolean }>(`/api/v1/pairing-tokens/${encodeURIComponent(id)}`, { method: 'DELETE', query: scoped(accountId) }),
}

// Agents defined outside the console (a host's resources). A super admin
// is answered every account's; the console filters to the one it shows.
export const managedAgentsApi = {
  list: () => call<ManagedAgentState[] | null>('/api/v1/managed-agents').then(l => l ?? []),
}

// Go answers a nil slice as null; the console reads empty lists.
function secretView(s: SecretView): SecretView {
  return { ...s, keys: s.keys ?? [], versions: s.versions ?? [], grants: s.grants ?? [] }
}

function secretPath(name: string): string {
  return `/api/v1/secrets/${encodeURIComponent(name)}`
}

// Secrets of an account (its administrators; a super admin for any).
// Values are written and never read back here.
export const secretsApi = {
  list: (accountId?: string) =>
    call<SecretView[] | null>('/api/v1/secrets', { query: scoped(accountId) }).then(l => (l ?? []).map(secretView)),
  get: (name: string, accountId?: string) =>
    call<SecretView>(secretPath(name), { query: scoped(accountId) }).then(secretView),
  // Creates the secret, changes its description, or with values writes a
  // new version.
  put: (name: string, input: SecretInput, accountId?: string) =>
    call<SecretView>(secretPath(name), { method: 'PUT', json: input, query: scoped(accountId) }).then(secretView),
  remove: (name: string, accountId?: string) =>
    call<{ name: string; deleted: boolean }>(secretPath(name), { method: 'DELETE', query: scoped(accountId) }),
  grant: (name: string, identity: string, accountId?: string) =>
    call<unknown>(`${secretPath(name)}/grants/${encodeURIComponent(identity)}`, { method: 'PUT', json: {}, query: scoped(accountId) }),
  revoke: (name: string, identity: string, accountId?: string) =>
    call<unknown>(`${secretPath(name)}/grants/${encodeURIComponent(identity)}`, { method: 'DELETE', query: scoped(accountId) }),
  audit: (name: string, limit = 100, accountId?: string) =>
    call<SecretAuditRecord[] | null>(`${secretPath(name)}/audit`, { query: { limit, ...scoped(accountId) } }).then(l => l ?? []),
}

export const endpointsApi = {
  list: () => call<Record<string, ServiceEndpoint>>('/api/v1/serviceendpoints'),
}

export const pkiApi = {
  status: () => call<PKIStatus>('/api/v1/pki/status'),
  certificates: () => call<CertificateInfo[]>('/api/v1/pki/certificates'),
}

export const tokensApi = {
  // Lists the caller's user-scoped tokens plus the account-scoped ones they
  // can use; create/update/remove here act on the caller's own tokens.
  list: () => call<APIToken[]>('/api/v1/apitokens'),
  create: (t: APITokenInput) => call<APIToken>('/api/v1/apitokens', { method: 'POST', json: t }),
  update: (name: string, t: Partial<APITokenInput>) => call<APIToken>(`/api/v1/apitokens/${encodeURIComponent(name)}`, { method: 'PUT', json: t }),
  remove: (name: string) => call<void>(`/api/v1/apitokens/${encodeURIComponent(name)}`, { method: 'DELETE' }),
}

// Account-scoped tokens: readable by everyone in the account, managed by
// administrators (the server returns 403 otherwise).
export const accountTokensApi = {
  list: () => call<APIToken[]>('/api/v1/accounts/me/apitokens'),
  create: (t: APITokenInput) => call<APIToken>('/api/v1/accounts/me/apitokens', { method: 'POST', json: t }),
  update: (name: string, t: Partial<APITokenInput>) => call<APIToken>(`/api/v1/accounts/me/apitokens/${encodeURIComponent(name)}`, { method: 'PUT', json: t }),
  remove: (name: string) => call<void>(`/api/v1/accounts/me/apitokens/${encodeURIComponent(name)}`, { method: 'DELETE' }),
}

// Sign-in through Google or an account's OIDC connection. The authorize
// routes take the invitation token in a POST body and answer the
// provider's address, which the page navigates to (beginSignIn).
export const oauthApi = {
  config: () => request<OAuthPublicConfig>(`${adminBase()}/api/v1/oauth/config`),
  google: (body: SignInAuthorizeRequest = {}) => googleAuthorize(adminBase(), body),
  // Whether the account has an enabled OIDC connection, and its slug.
  oidcConfig: (accountId: string) =>
    request<OIDCPublicConfig>(`${adminBase()}/api/v1/oidc/config`, { query: { account_id: accountId } }),
  // Whether the connection named by its login slug is enabled.
  oidcConfigBySlug: (slug: string) =>
    request<OIDCPublicConfig>(`${adminBase()}/api/v1/oidc/config`, { query: { slug } }),
  oidc: (slug: string, body: SignInAuthorizeRequest = {}) => oidcAuthorize(adminBase(), slug, body),
  callback: (code: string, state: string) =>
    request<LoginResponse | OAuthNewUserResponse>(`${adminBase()}/api/v1/oauth/google/callback`, { method: 'POST', json: { code, state } }),
  createAccount: (account_name: string, description: string, oauth_subject: string) =>
    call<LoginResponse>('/api/v1/oauth/accounts', { method: 'POST', json: { account_name, description, oauth_subject } }),
}

// A type alias (not an interface) so it satisfies the query Record type.
export type LogSummaryField = 'service' | 'host' | 'level' | 'component' | 'message' | 'account'

export type LogQuery = {
  /** Page size; the server defaults to 200 when absent. */
  limit?: number
  offset?: number
  service?: string
  host?: string
  level?: string
  /** The account an entry arrived in. */
  account?: string
  search?: string
  /** RFC 3339, Unix seconds or milliseconds, or a duration such as "15m" meaning that long before now. */
  since?: string
  until?: string
  sort?: 'asc' | 'desc'
}

export const opsApi = {
  logs: (q: LogQuery) => call<LogEntry[]>('/api/v1/logs', { query: q }),
  logsCount: (q: LogQuery) => call<{ count: number }>('/api/v1/logs/count', { query: { service: q.service, host: q.host, level: q.level, account: q.account, search: q.search, since: q.since, until: q.until } }),
  logsSummary: (q: LogQuery & { by?: LogSummaryField; limit?: number }) =>
    call<{ by: LogSummaryField; buckets: LogBucket[] }>('/api/v1/logs/summary', { query: { by: q.by, limit: q.limit, service: q.service, host: q.host, level: q.level, account: q.account, search: q.search, since: q.since, until: q.until } }),
  logLevel: () => call<{ level: string }>('/api/v1/config/loglevel'),
  setLogLevel: (level: string) => call<{ level: string }>('/api/v1/config/loglevel', { method: 'PUT', json: { level } }),
  logMaxEntries: () => call<{ max_entries: number }>('/api/v1/config/logmaxentries'),
  setLogMaxEntries: (max_entries: number) => call<{ max_entries: number }>('/api/v1/config/logmaxentries', { method: 'PUT', json: { max_entries } }),
  storeMetrics: () => call<StoreMetricsEntry[]>('/api/v1/metrics/stores'),
  storeMetricsHistory: (q: { limit?: number; offset?: number; service?: string; store_name?: string; sort?: 'asc' | 'desc' }) =>
    call<StoreMetricsEntry[]>('/api/v1/metrics/stores/history', { query: q }),
  connz: () => call<NatsConnz>('/api/v1/services/status'),
  varz: () => call<NatsVarz>('/api/v1/services/varz'),
  queueJobs: () => call<QueueRecord[]>('/api/v1/queue'),
  queueJob: (id: string) => call<QueueRecord>(`/api/v1/queue/${encodeURIComponent(id)}`),
}

// The AI assistant hosted by the admin server. Sessions belong to the
// caller; sendMessage streams the run as server-sent events because the
// kit's request helper waits for the whole body.
export const aiApi = {
  status: () => call<AIStatus>('/api/v1/ai/status'),
  sessions: {
    list: () => call<AISessionSummary[]>('/api/v1/ai/sessions'),
    create: (input: AISessionInput = {}) => call<AISession>('/api/v1/ai/sessions', { method: 'POST', json: input }),
    get: (id: string) => call<AISession>(`/api/v1/ai/sessions/${encodeURIComponent(id)}`),
    // Renames a session; an empty title clears it. 409 while a run is in progress.
    rename: (id: string, title: string) =>
      call<AISessionSummary>(`/api/v1/ai/sessions/${encodeURIComponent(id)}`, { method: 'PATCH', json: { title } }),
    remove: (id: string) => call<void>(`/api/v1/ai/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  },
  documents: {
    add: (documents: AIDocument[]) => call<{ added: number }>('/api/v1/ai/documents', { method: 'POST', json: { documents } }),
    search: (q: string, n?: number) => call<AISearchResult[]>('/api/v1/ai/documents/search', { query: { q, n } }),
  },
  // Checks a stored AI credential against its provider without running the
  // assistant. Resolves the same name the assistant would: the caller's own
  // credential first, then the account's.
  testCredential: (name: string, kind: AICredentialKind) =>
    call<AICredentialCheck>('/api/v1/ai/credentials/test', { method: 'POST', json: { name, kind } }),
  // Lists the models a provider's endpoint serves, for the credential form.
  // The backend makes the call, so a remote endpoint's key never has to be
  // reachable from the browser, and a saved credential's key is used when
  // none is typed.
  listModels: (input: AIModelsInput) =>
    call<AIModelsResult>('/api/v1/ai/credentials/models', { method: 'POST', json: input }),
  // Usage reported by every AI instance on the platform (super admins).
  usage: {
    instances: () => call<AIInstanceSummary[]>('/api/v1/ai/usage/instances'),
    runs: (q: AIUsageRunsQuery = {}) => call<AIUsageRunsPage>('/api/v1/ai/usage/runs', { query: { ...q } }),
    // group is one field or up to eight, each once; foldUsageGroups turns
    // a read grouped by several into the rows of each.
    // until (after since) ends the period; absent is now.
    summary: (since?: string, group?: UsageGroupField | UsageGroupField[], until?: string) =>
      call<AIUsageGroup[]>('/api/v1/ai/usage/summary', { query: { since, until, group: group === undefined ? undefined : usageGroupParam(group as AIUsageGroupBy | AIUsageGroupBy[]) } }),
    // Model gateway spend per client session, newest last call first, at
    // most 200.
    sessions: (since?: string, identity?: string, until?: string) =>
      call<AIUsageSession[]>('/api/v1/ai/usage/sessions', { query: { since, until, identity } }),
  },
  // What accounts and users may spend on the assistant (super admins; mine
  // is any caller's own). Without budgets every call answers 503, which the
  // Budgets page shows as an empty state. A put replaces the limit.
  budgets: {
    get: () => call<AIBudgetSettings>('/api/v1/ai/budgets'),
    putDefault: (kind: 'account' | 'user', b: AIBudget) =>
      call<AIBudgetLimit>(`/api/v1/ai/budgets/default/${kind}`, { method: 'PUT', json: b }),
    deleteDefault: (kind: 'account' | 'user') =>
      call<{ deleted: boolean }>(`/api/v1/ai/budgets/default/${kind}`, { method: 'DELETE' }),
    putAccount: (accountId: string, b: AIBudget) =>
      call<AIBudgetLimit>(accountBudgetPath(accountId), { method: 'PUT', json: b }),
    deleteAccount: (accountId: string) =>
      call<{ deleted: boolean }>(accountBudgetPath(accountId), { method: 'DELETE' }),
    // userId is the user's public key.
    putUser: (accountId: string, userId: string, b: AIBudget) =>
      call<AIBudgetLimit>(userBudgetPath(accountId, userId), { method: 'PUT', json: b }),
    deleteUser: (accountId: string, userId: string) =>
      call<{ deleted: boolean }>(userBudgetPath(accountId, userId), { method: 'DELETE' }),
    // The allowance of each member of a group; the group may have none yet.
    putGroup: (accountId: string, group: string, b: AIBudget) =>
      call<AIBudgetLimit>(groupBudgetPath(accountId, group), { method: 'PUT', json: b }),
    deleteGroup: (accountId: string, group: string) =>
      call<{ deleted: boolean }>(groupBudgetPath(accountId, group), { method: 'DELETE' }),
    mine: () => call<AIBudgetMine>('/api/v1/ai/budgets/me'),
  },
  // The model gateway (platform ai/gateway), proxied by the admin server to
  // the model_gateway endpoint (super admins). Without that endpoint every
  // call answers 503, which the Gateway page shows as an empty state.
  gateway: {
    upstreams: () => call<CatalogUpstream[]>('/api/v1/ai/gateway/upstreams'),
    aliases: () => call<CatalogAlias[]>('/api/v1/ai/gateway/aliases'),
    // Upstreams and aliases added from the console: what of them does not
    // apply, and the writes. A configured name answers 409; so does an
    // upstream an alias still calls.
    console: () => call<ConsoleCatalog>('/api/v1/ai/gateway/console'),
    putUpstream: (name: string, input: UpstreamInput) =>
      call<CatalogChange>('/api/v1/ai/gateway/upstreams/' + encodeURIComponent(name), { method: 'PUT', json: input }),
    deleteUpstream: (name: string) =>
      call<CatalogChange>('/api/v1/ai/gateway/upstreams/' + encodeURIComponent(name), { method: 'DELETE' }),
    putAlias: (name: string, input: AliasInput) =>
      call<CatalogChange>('/api/v1/ai/gateway/aliases/' + encodeURIComponent(name), { method: 'PUT', json: input }),
    deleteAlias: (name: string) =>
      call<CatalogChange>('/api/v1/ai/gateway/aliases/' + encodeURIComponent(name), { method: 'DELETE' }),
    grants: () => call<GatewayGrant[]>('/api/v1/ai/gateway/grants'),
    // Replaces the grant: a budget left out is no budget.
    putGrant: (identity: string, input: GatewayGrantInput) =>
      call<GatewayGrant>('/api/v1/ai/gateway/grants/' + encodeURIComponent(identity), { method: 'PUT', json: input }),
    deleteGrant: (identity: string) =>
      call<{ identity: string; deleted: boolean }>('/api/v1/ai/gateway/grants/' + encodeURIComponent(identity), { method: 'DELETE' }),
    // The caller's own gateway keys. create answers the secret once.
    keys: () => call<GatewayKey[]>('/api/v1/ai/gateway/keys'),
    createKey: (input: GatewayKeyInput) =>
      call<GatewayKeyCreated>('/api/v1/ai/gateway/keys', { method: 'POST', json: input }),
    deleteKey: (id: string) =>
      call<{ id: string; deleted: boolean }>('/api/v1/ai/gateway/keys/' + encodeURIComponent(id), { method: 'DELETE' }),
    spend: () => call<GatewaySpend[]>('/api/v1/ai/gateway/spend'),
    // Budget overrides: set from here, they win over the configured budget
    // until removed. Empty limits are none.
    budgets: () => call<GatewayBudgetSettings>('/api/v1/ai/gateway/budgets'),
    putDefaultBudget: (b: GatewayBudget) =>
      call<GatewayBudgetOverride>('/api/v1/ai/gateway/budgets/default', { method: 'PUT', json: b }),
    deleteDefaultBudget: () =>
      call<{ deleted: boolean }>('/api/v1/ai/gateway/budgets/default', { method: 'DELETE' }),
    putIdentityBudget: (identity: string, b: GatewayBudget) =>
      call<GatewayBudgetOverride>('/api/v1/ai/gateway/budgets/identities/' + encodeURIComponent(identity), { method: 'PUT', json: b }),
    deleteIdentityBudget: (identity: string) =>
      call<{ deleted: boolean }>('/api/v1/ai/gateway/budgets/identities/' + encodeURIComponent(identity), { method: 'DELETE' }),
  },
  sendMessage: (id: string, content: string, onEvent: (e: AIEvent) => void, signal?: AbortSignal) =>
    streamEvents(`${base()}/api/v1/ai/sessions/${encodeURIComponent(id)}/messages`, auth(), { content }, onEvent, signal),
}

// The assistants the console can talk to and the client for each: the
// kit's (platform docs/AI.md sections 12 and 17), bound to the admin
// server same-origin with the session's credentials.
export const assistantClient = createAssistantClient({ base, auth })
