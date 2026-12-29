import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { createSessionStore, type StoredSession } from './createSessionStore'
import { request, setUnauthorizedHandler } from '../lib/http'

// A session of a product whose library is a process apart and whose gate is
// not, over a fetch that is the admin server and both services.
const admin = 'https://admin.example.com'
const library = 'https://library.example.com'
const gate = 'https://gate.example.com'

const map = (audience?: string) => ({
  admin_service: { kind: 'admin_service', url: admin, health: {} },
  library_service: { kind: 'library_service', url: library, health: {}, ...(audience ? { audience } : {}) },
  gate_service: { kind: 'gate_service', url: gate, health: {} },
})

const answer = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const unauthorized = () => answer({ result: 'error', message: 'unauthorized' }, 401)

let served: ReturnType<typeof map>
let made: number
let adminAnswer: (() => Response) | undefined
let libraryAnswer: ((bearer: string) => Response | undefined) | undefined
let calls: { url: string; bearer: string }[]
const signedOut = vi.fn()

function serve(url: string, init: RequestInit): Response {
  const bearer = (new Headers(init.headers).get('Authorization') ?? '').replace('Bearer ', '')
  calls.push({ url, bearer })
  if (url.endsWith('/serviceendpoints/')) return answer(served)
  if (url === `${admin}/api/v1/service-tokens`) {
    if (adminAnswer) return adminAnswer()
    const { audience } = JSON.parse(init.body as string) as { audience: string }
    return bearer === 'whole' ? answer({ token: `${audience}-${++made}`, audience, expires_in: 600 }) : unauthorized()
  }
  return libraryAnswer?.(bearer) ?? answer({ ok: true })
}

const sentTo = (base: string) => calls.filter(c => c.url.startsWith(base) && !c.url.endsWith('/service-tokens')).map(c => c.bearer)
const exchanges = () => calls.filter(c => c.url.endsWith('/service-tokens')).length

function signedIn(stored = map()) {
  const session: StoredSession = {
    user: { id: 'a:me@example.com', roles: ['administrator'] } as StoredSession['user'],
    token: 'whole', accountId: 'acct', isSuperAdmin: true, loginService: admin, serviceEndpoints: stored,
  }
  localStorage.setItem('t', JSON.stringify(session))
  return createSessionStore({ storageKey: 't' })()
}

beforeEach(() => {
  setActivePinia(createPinia())
  const m = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => { m.set(k, v) }, removeItem: (k: string) => { m.delete(k) },
  })
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => serve(url, init)))
  vi.useFakeTimers()
  served = map('library')
  made = 0
  adminAnswer = libraryAnswer = undefined
  calls = []
  signedOut.mockReset()
  setUnauthorizedHandler(signedOut)
})

afterEach(() => {
  setUnauthorizedHandler(undefined)
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('authFor', () => {
  it('sends a service apart a token made for it, and never the session\'s own', async () => {
    // The map saved with the session is from before the library moved.
    const s = signedIn(map())
    const get = async (kind: string, base: string) => request(`${base}/x`, { auth: await s.authFor(kind) })
    await Promise.all([get('library_service', library), get('library_service', library), get('gate_service', gate)])
    expect(sentTo(library)).toEqual(['library-1', 'library-1'])
    expect(sentTo(gate)).toEqual(['whole'])
    expect(exchanges()).toBe(1)
    expect(s.auth.token).toBe('whole')
    expect(JSON.stringify(s.session)).not.toContain('library-1')

    vi.advanceTimersByTime(4 * 60_000)
    await get('library_service', library)
    expect(exchanges()).toBe(1)
    vi.advanceTimersByTime(2 * 60_000)
    await get('library_service', library)
    expect(sentTo(library).at(-1)).toBe('library-2')
  })

  it('asks for none and changes nothing where no service is apart', async () => {
    served = map()
    const s = signedIn()
    await request(`${library}/x`, { auth: await s.authFor('library_service') })
    expect(sentTo(library)).toEqual(['whole'])
    expect(exchanges()).toBe(0)
  })

  it('makes another when the service refuses one, and ends no session for it', async () => {
    const s = signedIn()
    libraryAnswer = bearer => (bearer === 'library-1' ? unauthorized() : undefined)
    await request(`${library}/x`, { method: 'POST', json: {}, auth: await s.authFor('library_service') })
    expect(sentTo(library)).toEqual(['library-1', 'library-2'])
    libraryAnswer = unauthorized
    await expect(request(`${library}/x`, { auth: await s.authFor('library_service') })).rejects.toMatchObject({ status: 401 })
    expect(sentTo(library)).toHaveLength(4)
    expect(signedOut).not.toHaveBeenCalled()
  })

  it('ends the session when the admin server says it is over', async () => {
    const s = signedIn()
    adminAnswer = unauthorized
    await expect(s.authFor('library_service')).rejects.toMatchObject({ status: 401 })
    expect(signedOut).toHaveBeenCalledOnce()
    expect(sentTo(library)).toEqual([])
  })

  it('takes a service that moved meanwhile', async () => {
    served = map()
    const s = signedIn()
    await s.bootstrapEndpoints()
    served = map('library')
    libraryAnswer = bearer => (bearer === 'whole'
      ? answer({ result: 'error', message: 'a token made for this service is required: reload the page' }, 403) : undefined)
    await request(`${library}/x`, { auth: await s.authFor('library_service') })
    expect(sentTo(library)).toEqual(['whole', 'library-1'])

    // Any other 403 is the caller's answer.
    libraryAnswer = () => answer({ error: 'forbidden' }, 403)
    await expect(request(`${gate}/x`, { auth: await s.authFor('gate_service') })).rejects.toMatchObject({ status: 403 })
    expect(sentTo(gate)).toHaveLength(1)
  })

  it('goes on with the token in hand while the admin server does not answer', async () => {
    const s = signedIn()
    await s.authFor('library_service')
    adminAnswer = () => answer({ error: 'away' }, 503)
    vi.advanceTimersByTime(6 * 60_000)
    expect((await s.authFor('library_service')).token).toBe('library-1')
    vi.advanceTimersByTime(4 * 60_000)
    await expect(s.authFor('library_service')).rejects.toMatchObject({ status: 503 })
    expect(signedOut).not.toHaveBeenCalled()
  })

  it('knows a service by its address', async () => {
    const s = signedIn()
    expect((await s.authForURL(`${library}/api/v1/x`)).token).toBe('library-1')
    expect((await s.authForURL(library)).token).toBe('library-1')
    // An address of nobody's is sent nothing where a service is apart: it
    // may be one that moved. It was sent the session's own.
    await expect(s.authForURL(`${library}.example.org/x`)).rejects.toThrow(/no service at this address/)
    expect((await s.authForURL(`${admin}/api/v1/x`)).token).toBe('whole')
  })

  it('takes a viewer\'s refusal of a token made for a service for the session\'s', async () => {
    const s = signedIn()
    expect(s.isViewer).toBe(false)
    libraryAnswer = () => answer({ result: 'error', message: 'read only' }, 403)
    await expect(request(`${library}/x`, { method: 'POST', auth: await s.authFor('library_service') })).rejects.toMatchObject({ status: 403 })
    expect(s.isViewer).toBe(true)
  })
})

// The map saved with the session may be from before a service moved into a
// process of its own, so an address of it is confirmed by a read of the map
// on this page before the session's own token goes there.
describe('while the endpoint map cannot be read', () => {
  const reads = () => calls.filter(c => c.url.endsWith('/serviceendpoints/')).length
  let mapAway: boolean
  beforeEach(() => {
    mapAway = true
    vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => {
      if (mapAway && url.endsWith('/serviceendpoints/')) {
        calls.push({ url, bearer: '' })
        throw new TypeError('Failed to fetch')
      }
      return serve(url, init)
    }))
  })
  const settle = <T>(p: Promise<T>) => {
    const out = p.then(value => ({ value, error: undefined }), (error: Error) => ({ value: undefined, error }))
    return vi.advanceTimersByTimeAsync(5000).then(() => out)
  }

  it('sends the session\'s own token to no service, by its kind or its address', async () => {
    const s = signedIn(map())
    await s.bootstrapEndpoints()
    for (const ask of [() => s.authFor('library_service'), () => s.authFor('gate_service'), () => s.authForURL(`${library}/x`), () => s.authForURL('https://elsewhere.example.com/x')]) {
      const { error } = await settle(ask())
      expect(error?.message).toMatch(/list of services/)
    }
    expect(signedOut).not.toHaveBeenCalled()
    expect(s.isAuthenticated).toBe(true)
  })

  it('reads the map again, once for all who wait, and goes on with what it says', async () => {
    const s = signedIn(map())
    await s.bootstrapEndpoints()
    expect(reads()).toBe(1)
    const asked = Promise.all([s.authFor('library_service'), s.authFor('gate_service'), s.authForURL(`${library}/x`)])
    await vi.advanceTimersByTimeAsync(300)
    expect(reads()).toBe(2)
    mapAway = false
    const { value } = await settle(asked)
    expect(reads()).toBe(3)
    expect(value?.map(a => a.token)).toEqual(['library-1', 'whole', 'library-1'])
    // Known now: nothing is read again.
    await s.authFor('gate_service')
    expect(reads()).toBe(3)
  })

  it('still sends a service that was apart a token made for it, and the server the session came from its own', async () => {
    const s = signedIn(map('library'))
    await s.bootstrapEndpoints()
    expect((await s.authFor('library_service')).token).toBe('library-1')
    expect((await s.authForURL(`${library}/x`)).token).toBe('library-1')
    expect((await s.authFor('admin_service')).token).toBe('whole')
    expect((await s.authForURL(`${admin}/api/v1/x`)).token).toBe('whole')
    expect(reads()).toBe(1)
  })

  it('sends nothing to a service under the address of the server the session came from', async () => {
    const s = signedIn({ ...map(), library_service: { kind: 'library_service', url: `${admin}/library`, health: {} } })
    await s.bootstrapEndpoints()
    const { error } = await settle(s.authForURL(`${admin}/library/x`))
    expect(error?.message).toMatch(/list of services/)
    expect((await s.authForURL(`${admin}/api/v1/x`)).token).toBe('whole')
  })

  it('still sends the origin of the page the session\'s own', async () => {
    const own = { ...map(), page_service: { kind: 'page_service', url: window.location.origin, health: {} } }
    const s = signedIn(own)
    await s.bootstrapEndpoints()
    expect((await s.authFor('page_service')).token).toBe('whole')
    expect((await s.authForURL('/api/v1/x')).token).toBe('whole')
  })

  it('takes the map of a sign-in on this page for a read of it', async () => {
    const s = signedIn(map())
    await s.bootstrapEndpoints()
    s.adopt({ user: { id: 'a:me@example.com', account_id: 'acct', roles: [] }, token: 'whole', service_endpoints: map('library') } as never, admin)
    expect((await s.authFor('library_service')).token).toBe('library-1')
    expect((await s.authFor('gate_service')).token).toBe('whole')
    expect(reads()).toBe(1)
  })

  it('sends nothing to a service the map does not have', async () => {
    mapAway = false
    const s = signedIn(map())
    const { error } = await settle(s.authFor('attic_service'))
    expect(error?.message).toMatch(/attic_service/)
  })
})
