import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createAPIKeysClient } from './apiKeysApi'

const client = createAPIKeysClient({ base: () => 'https://admin.example.com', auth: () => ({ token: 'jwt', accountId: 'acct' }) })
let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  fetchMock = vi.fn(async () => new Response('[]'))
  vi.stubGlobal('fetch', fetchMock)
})
afterEach(() => vi.unstubAllGlobals())

const sent = () => {
  const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
  return `${init.method ?? 'GET'} ${url.replace('https://admin.example.com', '')} ${init.body ?? ''}`.trim()
}

describe('createAPIKeysClient', () => {
  it.each([
    ['mine', () => client.mine(), 'GET /api/v1/apikeys'],
    ['createMine', () => client.createMine({ name: 'ci' }), 'POST /api/v1/apikeys {"name":"ci"}'],
    ['ofAccount', () => client.ofAccount(), 'GET /api/v1/accounts/me/apikeys'],
    ['ofAccount of another', () => client.ofAccount({ accountId: 'b' }), 'GET /api/v1/accounts/me/apikeys?account_id=b'],
    ['ofService', () => client.ofService('a:s/1'), 'GET /api/v1/services/a%3As%2F1/apikeys'],
    ['createForService', () => client.createForService('s', { name: 'ci', read_only: true }, { accountId: 'b' }),
      'POST /api/v1/services/s/apikeys?account_id=b {"name":"ci","read_only":true}'],
    ['remove', () => client.remove('00ff'), 'DELETE /api/v1/apikeys/00ff'],
  ])('%s', async (_name, call, want) => {
    await call()
    expect(sent()).toBe(want)
    const headers = (fetchMock.mock.calls[0]![1] as { headers: Headers }).headers
    expect(headers.get('Authorization')).toBe('Bearer jwt')
    expect(headers.get('X-Blackbox-AccountID')).toBe('acct')
  })

  it('reads the services a key may name, and none from a server without them', async () => {
    fetchMock.mockResolvedValue(new Response('{"services":["knowledge_service"],"proposed":"knowledge_service"}'))
    expect(await client.services()).toEqual({ services: ['knowledge_service'], proposed: 'knowledge_service' })
    expect(sent()).toBe('GET /api/v1/apikeys/services')
    fetchMock.mockResolvedValue(new Response('404 page not found', { status: 404 }))
    expect(await client.services()).toEqual({ services: [] })
    // One from before the route takes the path for a key's, which is deleted alone.
    fetchMock.mockResolvedValue(new Response('', { status: 405 }))
    expect(await client.services()).toEqual({ services: [] })
    fetchMock.mockResolvedValue(new Response('{"error":"x"}', { status: 500 }))
    await expect(client.services()).rejects.toThrow()
  })

  it('reads a null list as none', async () => {
    fetchMock.mockResolvedValue(new Response('null'))
    expect(await client.mine()).toEqual([])
  })
})
