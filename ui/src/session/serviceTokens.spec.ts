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
let opened: ReturnType<ReturnType<typeof createSessionStore>>[]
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
  const store = createSessionStore({ storageKey: 't' })()
  opened.push(store)
  return store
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
  opened = []
  signedOut.mockReset()
  setUnauthorizedHandler(signedOut)
})

afterEach(() => {
  for (const store of opened) store.$dispose()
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

// A page stays open while a service moves into a process of its own, at the
// address it had: the map is read again when the page comes back into view and
// every few minutes, and a request made then waits for that read.
describe('a page that stays open', () => {
  const reads = () => calls.filter(c => c.url.endsWith('/serviceendpoints/')).length
  const get = async (s: ReturnType<typeof signedIn>) => request(`${library}/x`, { auth: await s.authFor('library_service') })
  let visibility: DocumentVisibilityState
  // How the map is answered instead, when it is.
  let mapAnswer: ((init: RequestInit) => Promise<Response>) | undefined

  const show = (state: DocumentVisibilityState) => {
    visibility = state
    document.dispatchEvent(new Event('visibilitychange'))
  }

  // open is a page that has sent the library the session's own token, which
  // was right: no service was apart.
  async function open() {
    served = map()
    const s = signedIn()
    await s.bootstrapEndpoints()
    await get(s)
    expect(sentTo(library)).toEqual(['whole'])
    expect(reads()).toBe(1)
    return s
  }

  beforeEach(() => {
    visibility = 'visible'
    mapAnswer = undefined
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
    vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => {
      if (mapAnswer && url.endsWith('/serviceendpoints/')) {
        calls.push({ url, bearer: '' })
        return mapAnswer(init)
      }
      return serve(url, init)
    }))
  })
  afterEach(() => { vi.restoreAllMocks() })

  it('asks for a token for a service that moved before its next request, once it is back in view', async () => {
    const s = await open()
    show('hidden')
    served = map('library')
    show('visible')
    await get(s)
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
    expect((await s.authForURL(`${library}/x`)).token).toBe('library-1')
    expect(reads()).toBe(2)
  })

  it('does so for a request made before the store hears that the page is back', async () => {
    const s = await open()
    show('hidden')
    served = map('library')
    visibility = 'visible'
    const first = get(s)
    show('visible')
    await first
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
    expect(reads()).toBe(2)
  })

  it('does so in a page that was loaded out of view', async () => {
    visibility = 'hidden'
    const s = await open()
    served = map('library')
    visibility = 'visible'
    await get(s)
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
  })

  it('does so in a page that never left the view, after a few minutes', async () => {
    const s = await open()
    served = map('library')
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(reads()).toBe(2)
    expect(s.endpoints.library_service?.audience).toBe('library')
    await get(s)
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
    expect(reads()).toBe(2)
  })

  it('does so when the machine slept and no timer ran', async () => {
    const s = await open()
    served = map('library')
    vi.setSystemTime(Date.now() + 60 * 60_000)
    await get(s)
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
  })

  it('reads nothing while it is out of view, and once for all who ask on the way back', async () => {
    const s = await open()
    show('hidden')
    await vi.advanceTimersByTimeAsync(30 * 60_000)
    expect(reads()).toBe(1)
    show('visible')
    await Promise.all([get(s), get(s), s.authFor('gate_service')])
    expect(reads()).toBe(2)
  })

  it('goes on with the map it has when the read fails, is empty or is not answered', async () => {
    const s = await open()
    const before = s.endpoints
    const failures: ((init: RequestInit) => Promise<Response>)[] = [
      async () => { throw new TypeError('Failed to fetch') },
      async () => answer({}),
      init => new Promise((_, reject) => { init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError'))) }),
    ]
    for (const failure of failures) {
      mapAnswer = failure
      show('hidden')
      show('visible')
      const asked = s.authFor('library_service')
      await vi.advanceTimersByTimeAsync(5000)
      expect((await asked).token).toBe('whole')
      expect(s.endpoints).toBe(before)
    }
    // It does not wait for the next few minutes to ask again.
    mapAnswer = undefined
    served = map('library')
    await vi.advanceTimersByTimeAsync(15_000)
    expect((await s.authFor('library_service')).token).toBe('library-1')
    expect(signedOut).not.toHaveBeenCalled()
  })

  it('takes no answer to an earlier read over that of a later one', async () => {
    const s = await open()
    let late: (r: Response) => void = () => {}
    mapAnswer = () => new Promise(resolve => { late = resolve })
    const old = map()
    show('hidden')
    show('visible')
    s.adopt({ user: { id: 'a:me@example.com', account_id: 'acct', roles: [] }, token: 'whole', service_endpoints: map('library') } as never, admin)
    late(answer(old))
    await vi.advanceTimersByTimeAsync(0)
    expect((await s.authFor('library_service')).token).toBe('library-1')
  })

  it('reads the map again after a read that began before the page went away', async () => {
    const s = await open()
    let late: (r: Response) => void = () => {}
    mapAnswer = () => new Promise(resolve => { late = resolve })
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(reads()).toBe(2)
    const before = answer(map())
    show('hidden')
    mapAnswer = undefined
    served = map('library')
    show('visible')
    const first = get(s)
    late(before)
    await first
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
    expect(reads()).toBe(3)
  })

  it('does so when the machine slept during the read', async () => {
    const s = await open()
    let late: (r: Response) => void = () => {}
    mapAnswer = () => new Promise(resolve => { late = resolve })
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    const before = answer(map())
    mapAnswer = undefined
    served = map('library')
    vi.setSystemTime(Date.now() + 60 * 60_000)
    late(before)
    await vi.advanceTimersByTimeAsync(0)
    await get(s)
    expect(sentTo(library)).toEqual(['whole', 'library-1'])
  })

  it('does so when it comes into view while its first read is on the way', async () => {
    visibility = 'hidden'
    served = map()
    const s = signedIn()
    let late: (r: Response) => void = () => {}
    mapAnswer = () => new Promise(resolve => { late = resolve })
    void s.bootstrapEndpoints()
    const before = answer(map())
    mapAnswer = undefined
    served = map('library')
    visibility = 'visible'
    const first = get(s)
    late(before)
    await first
    expect(sentTo(library)).toEqual(['library-1'])
  })

  it('leaves the map as it is while nothing moved, so that no view is drawn again', async () => {
    const s = await open()
    const before = s.endpoints
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(reads()).toBe(2)
    expect(s.endpoints).toBe(before)
  })

  it('reads no map where the app never asked for one, and none after the store is gone', async () => {
    const s = signedIn()
    show('hidden')
    show('visible')
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(reads()).toBe(0)
    await s.bootstrapEndpoints()
    s.$dispose()
    show('visible')
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(reads()).toBe(1)
  })

  // at is the map with the library at an address.
  const at = (url: string) => ({ ...map(), library_service: { kind: 'library_service', url, health: {} } })

  it('says that a service moved to an origin the page was not loaded with', async () => {
    const s = await open()
    expect(s.movedServices).toEqual([])
    for (const url of ['https://library.example.com:8443', 'https://shelves.example.com', 'wss://library.example.com']) {
      served = at(url)
      await vi.advanceTimersByTimeAsync(5 * 60_000)
      expect(s.movedServices).toEqual(['library_service'])
    }
    // It is where it was again: the page reaches it.
    served = map()
    show('hidden')
    show('visible')
    await vi.advanceTimersByTimeAsync(0)
    expect(s.movedServices).toEqual([])
  })

  it('says so of a service that is new at an origin of its own', async () => {
    const s = await open()
    served = { ...map(), press_service: { kind: 'press_service', url: 'https://press.example.com', health: {} } } as never
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(s.movedServices).toEqual(['press_service'])
  })

  it('says nothing of an address the page may call, or that loading it again would not open', async () => {
    const s = await open()
    for (const url of [`${library}/v2`, `${gate}/library`, `https://${window.location.host}`, 'nats://library.example.com:4222', 'http://library.example.com', '']) {
      served = at(url)
      await vi.advanceTimersByTimeAsync(5 * 60_000)
      expect(s.endpoints.library_service?.url).toBe(url)
      expect(s.movedServices).toEqual([])
    }
  })

  it('holds a map against the first of its own server, not the saved one or that of a sign-in', async () => {
    served = at('https://shelves.example.com')
    const s = signedIn(map())
    await s.bootstrapEndpoints()
    expect(s.movedServices).toEqual([])
    s.adopt({ user: { id: 'a:me@example.com', account_id: 'acct', roles: [] }, token: 'whole', service_endpoints: at('https://attic.example.com') } as never, admin)
    expect(s.movedServices).toEqual([])
    served = map()
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(s.movedServices).toEqual(['library_service'])
  })

  // refuse is the browser's word that the policy kept the page from an address.
  const refuse = (blockedURI: string, over: object = {}) =>
    document.dispatchEvent(Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'connect-src', disposition: 'enforce', originalPolicy: `default-src 'self'; connect-src 'self' ${admin}; object-src 'none'`, blockedURI, ...over }))

  it('believes the browser when the first map it read is from after the move', async () => {
    const s = signedIn()
    // Before the map is read: nobody has said whose address it is.
    refuse(`${library}/x`)
    expect(s.movedServices).toEqual([])
    served = map()
    await s.bootstrapEndpoints()
    expect(s.movedServices).toEqual(['library_service'])
    refuse(`${gate}/x?y=1`)
    expect(s.movedServices).toEqual(['gate_service', 'library_service'])
    // It moved on, to an address the page may call.
    served = at(`${admin}/library`)
    await vi.advanceTimersByTimeAsync(5 * 60_000)
    expect(s.movedServices).toEqual(['gate_service'])
  })

  it('takes no other refusal of the browser for a service that moved', async () => {
    const s = await open()
    refuse('https://elsewhere.example.com/x')
    refuse(`${library}/x.png`, { effectiveDirective: 'img-src' })
    refuse(`${library}/x`, { disposition: 'report' })
    refuse('inline')
    // An address the policy names, that redirects to one it does not.
    refuse(`${library}/x`, { originalPolicy: `connect-src 'self' ${library}; object-src 'none'` })
    // A service only the map of a sign-in names: loading again would not open it.
    s.adopt({ user: { id: 'a:me@example.com', account_id: 'acct', roles: [] }, token: 'whole', service_endpoints: at('https://attic.example.com') } as never, admin)
    refuse('https://attic.example.com/x')
    expect(s.movedServices).toEqual([])
    s.$dispose()
    refuse(`${library}/x`)
    expect(s.movedServices).toEqual([])
  })
})
