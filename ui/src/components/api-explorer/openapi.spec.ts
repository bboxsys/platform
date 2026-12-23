import { describe, it, expect } from 'vitest'
import {
  listEndpoints, resolveParams, resolveSchema, exampleFor, schemaLabel, runnable, ruleRefusal, serverFor, sessionOperationRule,
  type ApiOperation, type EndpointRow, type OpenAPISpec,
} from './openapi'

const spec: OpenAPISpec = {
  openapi: '3.0.0',
  info: { title: 'Test API', version: '1.0.0' },
  paths: {
    '/waypoints': {
      get: {
        operationId: 'listWaypoints',
        summary: 'List waypoints',
        tags: ['Waypoints'],
        parameters: [
          { name: 'limit', in: 'query', schema: { type: 'integer' } },
          { $ref: '#/components/parameters/AccountId' },
        ],
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/json': { schema: { type: 'array', items: { $ref: '#/components/schemas/Waypoint' } } } },
          },
        },
      },
      post: {
        summary: 'Create waypoint',
        // no tags -> should fall into "Other"
        requestBody: {
          content: { 'application/json': { schema: { $ref: '#/components/schemas/Waypoint' } } },
        },
        responses: { '201': { description: 'created' } },
      },
    },
  },
  components: {
    parameters: {
      AccountId: { name: 'accountId', in: 'header', required: true, schema: { type: 'string' } },
    },
    schemas: {
      Waypoint: {
        type: 'object',
        properties: {
          id: { type: 'string', example: 'wp-1' },
          name: { type: 'string' },
          lat: { type: 'number' },
          active: { type: 'boolean' },
          createdAt: { type: 'string', format: 'date-time' },
          kind: { type: 'string', enum: ['buoy', 'dock'] },
        },
      },
    },
  },
}

describe('listEndpoints', () => {
  it('lists every method under every path with an uppercased method and tag', () => {
    const rows = listEndpoints(spec)
    expect(rows).toHaveLength(2)
    const get = rows.find(r => r.method === 'GET')!
    expect(get.path).toBe('/waypoints')
    expect(get.tag).toBe('Waypoints')
    expect(get.id).toBe('get /waypoints')
    const post = rows.find(r => r.method === 'POST')!
    expect(post.tag).toBe('Other') // no tags -> Other
  })
})

describe('resolveParams', () => {
  it('resolves inline params and $ref params', () => {
    const get = spec.paths['/waypoints'].get!
    const params = resolveParams(spec, get)
    expect(params.map(p => p.name)).toEqual(['limit', 'accountId'])
    const accountId = params.find(p => p.name === 'accountId')!
    expect(accountId.in).toBe('header')
    expect(accountId.required).toBe(true)
  })
})

describe('resolveSchema', () => {
  it('follows a $ref to the target schema', () => {
    const resolved = resolveSchema(spec, { $ref: '#/components/schemas/Waypoint' })
    expect(resolved?.type).toBe('object')
    expect(resolved?.properties?.id).toBeDefined()
  })
})

describe('exampleFor', () => {
  it('builds an object example honoring example/enum/format', () => {
    const ex = exampleFor(spec, { $ref: '#/components/schemas/Waypoint' }) as Record<string, unknown>
    expect(ex.id).toBe('wp-1') // uses declared example
    expect(ex.name).toBe('') // string default
    expect(ex.lat).toBe(0) // number default
    expect(ex.active).toBe(false) // boolean default
    expect(ex.kind).toBe('buoy') // first enum value
    expect(typeof ex.createdAt).toBe('string')
    expect((ex.createdAt as string)).toMatch(/T.*Z$/) // ISO date-time
  })

  it('wraps array items', () => {
    const ex = exampleFor(spec, { type: 'array', items: { type: 'integer' } })
    expect(ex).toEqual([0])
  })
})

describe('schemaLabel', () => {
  it('labels refs by their name', () => {
    expect(schemaLabel({ $ref: '#/components/schemas/Waypoint' })).toBe('Waypoint')
  })

  it('labels arrays with a [] suffix', () => {
    expect(schemaLabel({ type: 'array', items: { $ref: '#/components/schemas/Waypoint' } })).toBe('Waypoint[]')
  })

  it('falls back to the type or object', () => {
    expect(schemaLabel({ type: 'string' })).toBe('string')
    expect(schemaLabel({})).toBe('object')
    expect(schemaLabel(undefined)).toBe('')
  })
})

describe('serverFor', () => {
  const doc: OpenAPISpec = {
    openapi: '3.0.3',
    info: { title: 'Brian API', version: '1' },
    servers: [{ url: 'https://doc.example.com/' }],
    paths: {
      '/a': { servers: [{ url: 'https://a.example.com:9920' }], get: { summary: 'A' } } as never,
      '/b': { get: { summary: 'B', servers: [{ url: 'https://op.example.com' }] } },
      '/c': { servers: [{ url: '/' }], get: { summary: 'C' } } as never,
      '/d': { get: { summary: 'D' } },
    },
  }
  const row = (path: string): EndpointRow => listEndpoints(doc).find(r => r.path === path)!
  const page = 'https://brian.example.com/settings/api'

  it('takes the operation, then the path item, then the document', () => {
    expect(serverFor(doc, row('/b'), '/api/v1/openapi.json', '', page)).toBe('https://op.example.com')
    expect(serverFor(doc, row('/a'), '/api/v1/openapi.json', '', page)).toBe('https://a.example.com:9920')
    expect(serverFor(doc, row('/d'), '/api/v1/openapi.json', '', page)).toBe('https://doc.example.com')
  })

  it('resolves a relative server against the document URL', () => {
    expect(serverFor(doc, row('/c'), '/api/v1/openapi.json', '', page)).toBe('https://brian.example.com')
    expect(serverFor(doc, row('/c'), 'https://admin.example.com/api/v1/openapi.json', '', page)).toBe('https://admin.example.com')
  })

  it('falls back to the base URL without servers', () => {
    const bare: OpenAPISpec = { openapi: '3.0.3', info: { title: 't', version: '1' }, paths: { '/x': { get: { summary: 'X' } } } }
    const r = listEndpoints(bare)[0]!
    expect(serverFor(bare, r, '/api/v1/openapi.json', 'https://svc.example.com/', page)).toBe('https://svc.example.com')
    expect(serverFor(bare, r, '/api/v1/openapi.json', '', page)).toBe('')
  })
})

describe('runnable', () => {
  it('runs everything unless read-only', () => {
    expect(runnable({ method: 'DELETE', op: {} }, false)).toBe(true)
  })
  it('runs GET and HEAD only when read-only', () => {
    expect(runnable({ method: 'GET', op: {} }, true)).toBe(true)
    expect(runnable({ method: 'HEAD', op: {} }, true)).toBe(true)
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) expect(runnable({ method, op: {} }, true)).toBe(false)
  })
  it('does not run a GET marked as a write', () => {
    expect(runnable({ method: 'GET', op: { 'x-ai-read-only': false } }, true)).toBe(false)
    expect(runnable({ method: 'GET', op: { 'x-ai-read-only': false } }, false)).toBe(true)
  })
})

describe('sessionOperationRule', () => {
  const operation = (method: string, readOnly?: boolean): ApiOperation => ({
    service: 's', method, path: '/x', op: readOnly === undefined ? {} : { 'x-ai-read-only': readOnly },
  })
  it('runs everything for a caller who can write', () => {
    const rule = sessionOperationRule({ canWrite: true })
    for (const o of [operation('GET'), operation('DELETE'), operation('POST', false)]) expect(ruleRefusal(rule, o)).toBe('')
  })
  it('runs what reads for a viewer and refuses the rest with the reason', () => {
    const rule = sessionOperationRule({ canWrite: false })
    // A GET the document keeps from an assistant is still a viewer's; a
    // search that takes a body is a read when the document says so.
    for (const o of [operation('GET'), operation('HEAD'), operation('GET', false), operation('POST', true)]) expect(ruleRefusal(rule, o)).toBe('')
    for (const o of [operation('POST'), operation('PUT'), operation('PATCH'), operation('DELETE'), operation('POST', false)]) {
      expect(ruleRefusal(rule, o)).toBe('Your account is read-only')
    }
  })
})

describe('ruleRefusal', () => {
  const o: ApiOperation = { service: 's', method: 'GET', path: '/x', op: {} }
  it('is empty without a rule or with true, and always names a reason otherwise', () => {
    expect(ruleRefusal(undefined, o)).toBe('')
    expect(ruleRefusal(() => true, o)).toBe('')
    expect(ruleRefusal(() => 'Needs an administrator', o)).toBe('Needs an administrator')
    expect(ruleRefusal(() => false, o)).not.toBe('')
    expect(ruleRefusal(() => '', o)).not.toBe('')
  })
})
