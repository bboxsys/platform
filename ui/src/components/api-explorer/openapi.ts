// Minimal OpenAPI 3 model: only what the explorer renders. Specs are
// authored in-repo, so unsupported constructs are simply not used.

export interface OpenAPISpec {
  openapi: string
  info: { title: string; version: string; description?: string }
  servers?: Server[]
  tags?: { name: string; description?: string }[]
  paths: Record<string, PathItem>
  components?: {
    schemas?: Record<string, Schema>
    securitySchemes?: Record<string, unknown>
    parameters?: Record<string, Parameter>
  }
}

export interface PathItem {
  [method: string]: Operation | undefined
}

export interface Operation {
  operationId?: string
  summary?: string
  description?: string
  tags?: string[]
  deprecated?: boolean
  security?: unknown[]
  parameters?: (Parameter | Ref)[]
  requestBody?: {
    description?: string
    required?: boolean
    content?: Record<string, { schema?: Schema }>
  }
  responses?: Record<string, { description?: string; content?: Record<string, { schema?: Schema }> }>
  servers?: Server[]
  // false marks an operation with side effects whatever its method; true a
  // read whatever its method (a search that takes a body).
  'x-ai-read-only'?: boolean
}

export interface Server {
  url: string
  description?: string
}

export interface Parameter {
  name: string
  in: 'query' | 'path' | 'header' | 'cookie'
  description?: string
  required?: boolean
  schema?: Schema
  example?: unknown
}

export interface Ref {
  $ref: string
}

export interface Schema {
  $ref?: string
  type?: string
  format?: string
  enum?: unknown[]
  items?: Schema
  properties?: Record<string, Schema>
  additionalProperties?: Schema | boolean
  required?: string[]
  description?: string
  example?: unknown
  default?: unknown
  nullable?: boolean
  oneOf?: Schema[]
  allOf?: Schema[]
}

export interface EndpointRow {
  id: string
  method: string
  path: string
  op: Operation
  tag: string
  // The path item's servers, when it has its own.
  pathServers?: Server[]
}

const METHODS = ['get', 'post', 'put', 'patch', 'delete', 'head', 'options']

export function listEndpoints(spec: OpenAPISpec): EndpointRow[] {
  const rows: EndpointRow[] = []
  for (const [path, item] of Object.entries(spec.paths ?? {})) {
    const pathServers = (item as unknown as { servers?: Server[] }).servers
    for (const method of METHODS) {
      const op = item[method]
      if (!op) continue
      const row: EndpointRow = { id: `${method} ${path}`, method: method.toUpperCase(), path, op, tag: op.tags?.[0] ?? 'Other' }
      if (pathServers?.length) row.pathServers = pathServers
      rows.push(row)
    }
  }
  return rows
}

// serverFor is the base URL a call of row goes to: the first server of the
// operation, else of its path item, else of the document, else baseUrl. A
// relative server URL resolves against the document's URL, itself resolved
// against the page. No trailing slash.
export function serverFor(
  spec: OpenAPISpec, row: EndpointRow, specUrl: string, baseUrl: string,
  pageUrl: string = globalThis.location?.href ?? 'http://localhost/',
): string {
  const server = row.op.servers?.[0] ?? row.pathServers?.[0] ?? spec.servers?.[0]
  if (!server?.url) return baseUrl.replace(/\/+$/, '')
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(server.url)) return server.url.replace(/\/+$/, '')
  const resolved = new URL(server.url, new URL(specUrl, pageUrl))
  return `${resolved.origin}${resolved.pathname}`.replace(/\/+$/, '')
}

// runnable says whether the explorer may send row's operation. In
// read-only mode only GET and HEAD run, and not an operation the document
// marks x-ai-read-only: false.
export function runnable(row: Pick<EndpointRow, 'method' | 'op'>, readOnly: boolean): boolean {
  if (!readOnly) return true
  return (row.method === 'GET' || row.method === 'HEAD') && row.op['x-ai-read-only'] !== false
}

// An operation as a host's rule sees it: the service it is listed under
// (ApiService.name), its method in capitals, its path template and the
// document's own entry.
export interface ApiOperation {
  service: string
  method: string
  path: string
  op: Operation
}

// Whether the signed-in caller may run an operation: true, or the reason
// why not in a few words. false is a refusal without a reason of its own.
export type OperationRule = (operation: ApiOperation) => boolean | string

// sessionOperationRule is the rule a session alone gives, the server's for a
// viewer: a caller who can write runs everything, any other the operations
// that read. Those are GET, HEAD and OPTIONS (also marked x-ai-read-only:
// false, since the server takes them from a viewer) and an operation the
// document marks x-ai-read-only: true. The getters are read at each call, so
// a rule made once follows the session.
export function sessionOperationRule(session: { readonly canWrite: boolean }): OperationRule {
  return ({ method, op }) =>
    session.canWrite || ['GET', 'HEAD', 'OPTIONS'].includes(method) || op['x-ai-read-only'] === true || 'Your account is read-only'
}

// ruleRefusal is why rule keeps the caller from an operation, or ''.
export function ruleRefusal(rule: OperationRule | undefined, operation: ApiOperation): string {
  const answer = rule ? rule(operation) : true
  if (answer === true) return ''
  return answer || 'You may not run this operation'
}

export function resolveRef<T>(spec: OpenAPISpec, ref: string): T | undefined {
  const parts = ref.replace(/^#\//, '').split('/')
  let cur: unknown = spec
  for (const p of parts) {
    if (cur && typeof cur === 'object') cur = (cur as Record<string, unknown>)[p]
    else return undefined
  }
  return cur as T
}

export function resolveSchema(spec: OpenAPISpec, schema?: Schema, depth = 0): Schema | undefined {
  if (!schema || depth > 12) return schema
  if (schema.$ref) {
    const target = resolveRef<Schema>(spec, schema.$ref)
    return resolveSchema(spec, target, depth + 1)
  }
  return schema
}

export function resolveParams(spec: OpenAPISpec, op: Operation): Parameter[] {
  return (op.parameters ?? []).map(p => ('$ref' in p ? resolveRef<Parameter>(spec, (p as Ref).$ref) : (p as Parameter)))
    .filter((p): p is Parameter => !!p)
}

// Builds an example value for a schema, honoring example/default/enum.
export function exampleFor(spec: OpenAPISpec, schema?: Schema, depth = 0): unknown {
  const s = resolveSchema(spec, schema, depth)
  if (!s || depth > 8) return null
  if (s.example !== undefined) return s.example
  if (s.default !== undefined) return s.default
  if (s.enum?.length) return s.enum[0]
  if (s.oneOf?.length) return exampleFor(spec, s.oneOf[0], depth + 1)
  if (s.allOf?.length) {
    const merged: Record<string, unknown> = {}
    for (const part of s.allOf) {
      const v = exampleFor(spec, part, depth + 1)
      if (v && typeof v === 'object') Object.assign(merged, v)
    }
    return merged
  }
  switch (s.type) {
    case 'string':
      if (s.format === 'date-time') return new Date().toISOString()
      if (s.format === 'date') return new Date().toISOString().slice(0, 10)
      return ''
    case 'integer':
    case 'number':
      return 0
    case 'boolean':
      return false
    case 'array':
      return [exampleFor(spec, s.items, depth + 1)]
    case 'object':
    default: {
      if (!s.properties) return {}
      const obj: Record<string, unknown> = {}
      for (const [k, v] of Object.entries(s.properties)) obj[k] = exampleFor(spec, v, depth + 1)
      return obj
    }
  }
}

// Short human label for a schema, e.g. "Waypoint[]" or "object".
export function schemaLabel(schema?: Schema): string {
  if (!schema) return ''
  if (schema.$ref) return schema.$ref.split('/').pop() ?? ''
  if (schema.type === 'array') return `${schemaLabel(schema.items)}[]`
  return schema.type ?? 'object'
}

export const METHOD_TONES: Record<string, string> = {
  GET: 'bg-sky-500/15 text-sky-700 dark:text-sky-400 border-sky-500/30',
  POST: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-400 border-emerald-500/30',
  PUT: 'bg-amber-500/15 text-amber-700 dark:text-amber-400 border-amber-500/30',
  PATCH: 'bg-amber-500/15 text-amber-700 dark:text-amber-400 border-amber-500/30',
  DELETE: 'bg-red-500/15 text-red-700 dark:text-red-400 border-red-500/30',
}
