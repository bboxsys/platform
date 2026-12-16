// The pure parts of the Gateway page's upstream and alias forms: the
// request bodies of PUT /api/v1/ai/gateway/upstreams/{name} and
// /aliases/{name} (platform ai/gateway/catalog.go), built from the forms'
// text and checked as ai/gateway/config.go's Validate checks them, so most
// mistakes are told before a request. The gateway checks everything again.

export type UpstreamKind = 'openai_compatible' | 'anthropic' | 'bedrock' | 'vertex'
export type AliasType = 'embedding' | 'rerank' | 'chat' | 'messages'
export type CatalogSource = 'config' | 'console'

export const UPSTREAM_KINDS: UpstreamKind[] = ['openai_compatible', 'anthropic', 'bedrock', 'vertex']
export const ALIAS_TYPES: AliasType[] = ['messages', 'chat', 'embedding', 'rerank']

// An alias's prices as the gateway keeps them (ai/gateway Prices):
// decimal strings, but long_prompt_tokens, a count.
export interface PricesInput {
  input?: string
  output?: string
  cache_read?: string
  cache_write_5m?: string
  cache_write_1h?: string
  long_prompt_tokens?: number
  long_prompt_factor?: string
  fast_factor?: string
  request?: string
  web_search?: string
  us_factor?: string
}

// A console upstream as PUT takes it. api_key is written and never
// answered; left out, the stored key stays.
export interface UpstreamInput {
  kind: UpstreamKind
  base_url?: string
  region?: string
  project?: string
  location?: string
  credential?: string
  api_key?: string
  timeout_seconds?: number
  provider_policy?: boolean
  monthly_limit_usd?: string
  balance_api?: '' | 'openrouter' | 'none'
}

export interface AliasInput {
  type: AliasType
  upstream: string
  model: string
  dimensions?: number
  input_type?: '' | 'query' | 'document'
  data_collection?: 'deny' | 'allow'
  zdr?: boolean
  providers?: string[]
  prices?: PricesInput
  fallback?: string
  fallback_policy?: '' | 'account'
}

// GET /api/v1/ai/gateway/console: console entries that do not apply.
export interface ConsoleCatalog {
  shadowed?: string[]
  problem?: string
}

// The answer of a console write.
export interface CatalogChange {
  name: string
  created?: boolean
  deleted?: boolean
}

// ai/gateway's namePattern.
export const NAME_PATTERN = /^[a-z0-9_.-]{1,64}$/
const PROVIDER_PATTERN = /^[a-z0-9_./-]{1,128}$/
const DECIMAL = /^\d+(\.\d+)?$/
const CREDENTIAL_FORBIDDEN = /[:/\\?#]/
export const MAX_TIMEOUT = 3600

const NAME_RULE = 'is 1 to 64 lower-case letters, digits, \'-\', \'_\' or \'.\''

export function isCloud(kind: string): boolean {
  return kind === 'bedrock' || kind === 'vertex'
}

// Whether an upstream of kind serves aliases of type (config.go kindServes).
export function kindServes(kind: string, type: string): boolean {
  switch (kind) {
    case 'bedrock':
    case 'vertex':
      return true
    case 'anthropic':
      return type === 'messages'
    case 'openai_compatible':
      return type === 'embedding' || type === 'rerank' || type === 'chat'
  }
  return false
}

// Whether an alias's data policy (data_collection, zdr, providers) is sent:
// not for a messages alias, and not to a cloud, whose account sets it.
export function policyApplies(type: string, kind: string | undefined): boolean {
  return type !== 'messages' && !isCloud(kind ?? '') && kind !== 'anthropic'
}

// Either a body or the reason there is none.
export type Built<T> = { body: T; error?: undefined } | { body?: undefined; error: string }

// ---- Upstreams --------------------------------------------------------------

// The select's value for an unset balance_api: Reka's select takes no ''.
export const BALANCE_AUTO = 'auto'

export interface UpstreamForm {
  name: string
  kind: UpstreamKind
  base_url: string
  region: string
  project: string
  location: string
  credential: string
  api_key: string
  timeout: string
  provider_policy: boolean
  monthly_limit: string
  balance_api: typeof BALANCE_AUTO | 'openrouter' | 'none'
}

// The form for a new upstream, or for a console one from its saved
// settings. The key is never among them.
export function upstreamForm(name = '', s?: UpstreamInput): UpstreamForm {
  return {
    name,
    kind: s?.kind ?? 'openai_compatible',
    base_url: s?.base_url ?? '',
    region: s?.region ?? '',
    project: s?.project ?? '',
    location: s?.location ?? '',
    credential: s?.credential ?? '',
    api_key: '',
    timeout: s?.timeout_seconds ? String(s.timeout_seconds) : '',
    provider_policy: s?.provider_policy ?? true,
    monthly_limit: s?.monthly_limit_usd ?? '',
    balance_api: s?.balance_api || BALANCE_AUTO,
  }
}

// upstreamBody is the PUT body of the form; existing are the names already
// taken, checked for a new upstream only (editing keeps the name).
export function upstreamBody(f: UpstreamForm, editing: boolean, existing: string[] = []): Built<UpstreamInput> {
  const name = f.name.trim()
  if (!NAME_PATTERN.test(name)) return { error: `The name ${NAME_RULE}.` }
  if (!editing && existing.includes(name)) return { error: `An upstream named ${name} exists.` }
  if (!UPSTREAM_KINDS.includes(f.kind)) return { error: 'Choose a kind.' }
  const body: UpstreamInput = { kind: f.kind }
  const baseURL = f.base_url.trim()
  if (isCloud(f.kind)) {
    if (baseURL) body.base_url = baseURL
    if (f.kind === 'bedrock') {
      if (!f.region.trim()) return { error: 'A bedrock upstream needs its region.' }
      body.region = f.region.trim()
    } else {
      if (!f.project.trim() || !f.location.trim()) return { error: 'A vertex upstream needs its project and location.' }
      body.project = f.project.trim()
      body.location = f.location.trim()
    }
  } else {
    if (!baseURL) return { error: 'A base URL is required.' }
    body.base_url = baseURL
  }
  const credential = f.credential.trim()
  if (credential) {
    if (credential.length > 128 || CREDENTIAL_FORBIDDEN.test(credential)) {
      return { error: 'A credential name is at most 128 characters, without \':\', \'/\', \'\\\', \'?\' or \'#\'.' }
    }
    body.credential = credential
  }
  // Sent only when typed: on an edit, empty keeps the stored key.
  if (f.api_key.trim()) body.api_key = f.api_key
  if (isCloud(f.kind) && !credential && !body.api_key) {
    return { error: `A ${f.kind} upstream needs a credential: paste it, or name a vault credential that holds it.` }
  }
  const timeout = f.timeout.trim()
  if (timeout) {
    const n = Number(timeout)
    if (!Number.isInteger(n) || n < 1 || n > MAX_TIMEOUT) return { error: `The timeout is a whole number of seconds, 1 to ${MAX_TIMEOUT}.` }
    body.timeout_seconds = n
  }
  if (f.kind === 'openai_compatible') body.provider_policy = f.provider_policy
  const limit = f.monthly_limit.trim()
  if (limit) {
    if (!DECIMAL.test(limit)) return { error: 'The monthly limit is an amount in US dollars, such as 50 or 12.50.' }
    body.monthly_limit_usd = limit
  }
  if (f.balance_api !== BALANCE_AUTO) body.balance_api = f.balance_api
  return { body }
}

// ---- Aliases ----------------------------------------------------------------

export const NO_FALLBACK = 'none'
export const ANY_INPUT_TYPE = 'any'

// The price fields of the form, in its order: label, key, and what the
// value counts.
export const PRICE_FIELDS = [
  { key: 'input', label: 'Input', unit: 'US dollars per million input tokens' },
  { key: 'output', label: 'Output', unit: 'US dollars per million output tokens' },
  { key: 'cache_read', label: 'Cache read', unit: 'US dollars per million tokens read from the cache' },
  { key: 'cache_write_5m', label: 'Cache write, 5 min', unit: 'US dollars per million tokens written to a 5 minute cache' },
  { key: 'cache_write_1h', label: 'Cache write, 1 hour', unit: 'US dollars per million tokens written to a 1 hour cache' },
  { key: 'request', label: 'Per call', unit: 'US dollars per call, added to the token prices' },
  { key: 'web_search', label: 'Per web search', unit: 'US dollars per web search the model runs' },
  { key: 'us_factor', label: 'US inference factor', unit: 'Multiplies every rate of a call that asks for US inference; needs input and output' },
  { key: 'fast_factor', label: 'Fast mode factor', unit: 'Multiplies every rate of a call run in fast mode' },
  { key: 'long_prompt_tokens', label: 'Long prompt above (tokens)', unit: 'A prompt of more tokens than this pays every rate times the long prompt factor' },
  { key: 'long_prompt_factor', label: 'Long prompt factor', unit: 'Multiplies every rate of a long prompt; needs the token count' },
] as const

export type PriceKey = typeof PRICE_FIELDS[number]['key']

export interface AliasForm {
  name: string
  type: AliasType
  upstream: string
  model: string
  dimensions: string
  input_type: typeof ANY_INPUT_TYPE | 'query' | 'document'
  data_collection: 'deny' | 'allow'
  zdr: boolean
  providers: string
  prices: Record<PriceKey, string>
  fallback: string
  fallback_policy: boolean
}

// What the alias form reads of an alias as GET /aliases answers it.
export interface AliasLike {
  name: string
  type: AliasType
  upstream: string
  model: string
  dimensions?: number
  input_type?: string
  data_collection?: string
  zdr?: boolean
  providers?: string[] | null
  prices?: PricesInput
  fallback?: string
  fallback_policy?: string
}

export function aliasForm(a?: AliasLike): AliasForm {
  const p = a?.prices ?? {}
  const prices = Object.fromEntries(PRICE_FIELDS.map(f => {
    const v = p[f.key]
    return [f.key, v === undefined || v === null || v === 0 ? '' : String(v)]
  })) as Record<PriceKey, string>
  return {
    name: a?.name ?? '',
    type: a?.type ?? 'chat',
    upstream: a?.upstream ?? '',
    model: a?.model ?? '',
    dimensions: a?.dimensions ? String(a.dimensions) : '',
    input_type: a?.input_type === 'query' || a?.input_type === 'document' ? a.input_type : ANY_INPUT_TYPE,
    data_collection: a?.data_collection === 'allow' ? 'allow' : 'deny',
    zdr: a?.zdr ?? false,
    providers: (a?.providers ?? []).join(', '),
    prices,
    fallback: a?.fallback || NO_FALLBACK,
    fallback_policy: a?.fallback_policy === 'account',
  }
}

// Whether the form holds any price, so an edit opens with the prices shown.
export function hasPrices(f: AliasForm): boolean {
  return Object.values(f.prices).some(v => v.trim() !== '')
}

// providerList reads "a, b c" as ['a', 'b', 'c'].
export function providerList(text: string): string[] {
  return text.split(/[\s,]+/).map(s => s.trim()).filter(Boolean)
}

function pricesBody(f: AliasForm): Built<PricesInput | undefined> {
  const out: PricesInput = {}
  for (const field of PRICE_FIELDS) {
    const v = f.prices[field.key].trim()
    if (!v) continue
    if (field.key === 'long_prompt_tokens') {
      const n = Number(v)
      if (!Number.isInteger(n) || n < 1) return { error: 'The long prompt threshold is a whole number of tokens.' }
      out.long_prompt_tokens = n
      continue
    }
    if (!DECIMAL.test(v)) return { error: `${field.label} is a decimal number, such as 3 or 0.30.` }
    out[field.key] = v
  }
  if ((out.long_prompt_tokens === undefined) !== (out.long_prompt_factor === undefined)) {
    return { error: 'A long prompt price needs both the token count and the factor.' }
  }
  return { body: Object.keys(out).length ? out : undefined }
}

// aliasBody is the PUT body of the form; upstreams are every upstream's
// name and kind, existing the alias names already taken (checked for a new
// alias only).
export function aliasBody(
  f: AliasForm, editing: boolean, upstreams: { name: string; kind: string }[], existing: string[] = [],
): Built<AliasInput> {
  const name = f.name.trim()
  if (!NAME_PATTERN.test(name)) return { error: `The name ${NAME_RULE}.` }
  if (!editing && existing.includes(name)) return { error: `An alias named ${name} exists.` }
  if (!ALIAS_TYPES.includes(f.type)) return { error: 'Choose a type.' }
  const up = upstreams.find(u => u.name === f.upstream)
  if (!up) return { error: 'Choose an upstream.' }
  if (!kindServes(up.kind, f.type)) return { error: `Upstream ${up.name} (${up.kind}) does not serve ${f.type} aliases.` }
  const model = f.model.trim()
  if (!model) return { error: 'A model is required.' }
  const body: AliasInput = { type: f.type, upstream: up.name, model }
  if (f.type === 'embedding') {
    const d = f.dimensions.trim()
    if (d) {
      const n = Number(d)
      if (!Number.isInteger(n) || n < 1) return { error: 'Dimensions is a whole number, at least 1.' }
      body.dimensions = n
    }
    if (f.input_type !== ANY_INPUT_TYPE) body.input_type = f.input_type
  }
  if (policyApplies(f.type, up.kind)) {
    body.data_collection = f.data_collection
    if (f.zdr) body.zdr = true
    const providers = providerList(f.providers)
    if (providers.some(p => !PROVIDER_PATTERN.test(p))) {
      return { error: 'A provider is 1 to 128 lower-case letters, digits, \'-\', \'_\', \'.\' or \'/\'.' }
    }
    if (new Set(providers).size !== providers.length) return { error: 'A provider is listed twice.' }
    if (providers.length) body.providers = providers
  }
  const prices = pricesBody(f)
  if (prices.error !== undefined) return { error: prices.error }
  if (prices.body) body.prices = prices.body
  if (f.fallback && f.fallback !== NO_FALLBACK) {
    if (f.fallback === name) return { error: 'The fallback must be another alias.' }
    body.fallback = f.fallback
    if (f.fallback_policy) body.fallback_policy = 'account'
  }
  return { body }
}

// ---- The console's entries --------------------------------------------------

// The warning for console entries that do not apply; empty when all do.
export function consoleWarnings(c: ConsoleCatalog | null | undefined): string[] {
  if (!c) return []
  const out: string[] = []
  if (c.problem) out.push(`No upstream or alias added here applies: ${c.problem}`)
  if (c.shadowed?.length) {
    out.push(`The configuration took the name of ${c.shadowed.join(', ')}: kept here, not applied.`)
  }
  return out
}

// How a row's source reads, with its tooltip.
export function sourceLabel(source?: string): { label: string; title: string } {
  return source === 'console'
    ? { label: 'Console', title: 'Added from this console; edit or delete it here' }
    : { label: 'Configuration', title: 'From the configuration file or resource; read-only here' }
}
