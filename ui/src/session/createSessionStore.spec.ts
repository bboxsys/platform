import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { useDark } from '@vueuse/core'
import { createSessionStore } from './createSessionStore'
import { request } from '../lib/http'
import type { LoginResponse } from '../types/admin'

const endpoints = {
  admin_service: { kind: 'admin_service', url: 'https://admin.example:8901', health: {} },
  login_service: { kind: 'login_service', url: 'https://admin.example:8901', health: {} },
}

const loginResponse = {
  user: { id: 'acct:me@example.com', account_id: 'acct', email: 'me@example.com', roles: ['administrator'], theme_preference: 'dark' },
  token: 'jwt-token',
  is_super_admin: false,
  service_endpoints: endpoints,
} as unknown as LoginResponse

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

// happy-dom does not expose localStorage as a global; a Map-backed stand-in
// is enough to verify persistence.
function memoryStorage(): Storage {
  const m = new Map<string, string>()
  return {
    get length() { return m.size },
    clear: () => m.clear(),
    getItem: (k: string) => m.get(k) ?? null,
    key: (i: number) => [...m.keys()][i] ?? null,
    removeItem: (k: string) => { m.delete(k) },
    setItem: (k: string, v: string) => { m.set(k, v) },
  }
}

let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  setActivePinia(createPinia())
  vi.stubGlobal('localStorage', memoryStorage())
  document.documentElement.classList.remove('dark')
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('createSessionStore (endpoint discovery)', () => {
  it('discovers the login service, signs in with basic auth, and persists the session', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse(endpoints))
      .mockResolvedValueOnce(jsonResponse(loginResponse))
    const useStore = createSessionStore({ storageKey: 'test.session', serverName: 'test' })
    const s = useStore()

    expect(s.isAuthenticated).toBe(false)
    await s.login('me@example.com', 'pw')

    expect(fetchMock.mock.calls[0][0]).toBe('/serviceendpoints/')
    const [loginUrl, init] = fetchMock.mock.calls[1] as [string, RequestInit]
    expect(loginUrl).toBe('https://admin.example:8901/api/v1/login')
    expect((init.headers as Headers).get('Authorization')).toMatch(/^Basic /)

    expect(s.isAuthenticated).toBe(true)
    expect(s.accountId).toBe('acct')
    expect(s.isTenantAdmin).toBe(true)
    expect(s.canAdminister).toBe(true)
    expect(s.auth).toEqual({ token: 'jwt-token', accountId: 'acct' })
    expect(s.endpoint('admin_service')).toBe('https://admin.example:8901')
    expect(s.session?.loginService).toBe('https://admin.example:8901')
    expect(JSON.parse(localStorage.getItem('test.session') ?? 'null')?.token).toBe('jwt-token')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
  })

  it('fails clearly when no login service is published', async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({}))
    const s = createSessionStore({ storageKey: 'test.session', serverName: 'widget' })()
    await expect(s.login('me@example.com', 'pw')).rejects.toThrow('Is the widget server running?')
  })

  it('restores a saved session and clears it on logout', async () => {
    localStorage.setItem('test.session', JSON.stringify({
      user: loginResponse.user, token: 't', accountId: 'acct', isSuperAdmin: true, loginService: '', serviceEndpoints: endpoints,
    }))
    const s = createSessionStore({ storageKey: 'test.session' })()
    expect(s.isAuthenticated).toBe(true)
    expect(s.isSuperAdmin).toBe(true)
    expect(s.endpoint('login_service')).toBe('https://admin.example:8901')
    s.logout()
    expect(s.isAuthenticated).toBe(false)
    await nextTick() // the storage watcher flushes asynchronously
    expect(localStorage.getItem('test.session')).toBeNull()
  })

  it('patches the user in place', async () => {
    const s = createSessionStore({ storageKey: 'test.session' })()
    s.adopt(loginResponse)
    s.patchUser({ profile_photo: 'p.png' })
    expect(s.user?.profile_photo).toBe('p.png')
    await nextTick()
    expect(JSON.parse(localStorage.getItem('test.session') ?? '{}').user.profile_photo).toBe('p.png')
  })
})

describe('createSessionStore (adminBase)', () => {
  it('talks to the admin server directly and accepts an empty same-origin base', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse(endpoints))
      .mockResolvedValueOnce(jsonResponse(loginResponse))
    const s = createSessionStore({ storageKey: 'admin.session', adminBase: () => '' })()
    await s.login('me@example.com', 'pw')
    expect(fetchMock.mock.calls[0][0]).toBe('/serviceendpoints/')
    expect(fetchMock.mock.calls[1][0]).toBe('/api/v1/login')
    expect(s.session?.loginService).toBe('')
  })

  it('prefixes every URL with a remote admin base', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse(endpoints))
      .mockResolvedValueOnce(jsonResponse(loginResponse))
    const s = createSessionStore({ storageKey: 'admin.session', adminBase: () => 'https://remote:8901' })()
    await s.login('me@example.com', 'pw')
    expect(fetchMock.mock.calls[0][0]).toBe('https://remote:8901/serviceendpoints/')
    expect(fetchMock.mock.calls[1][0]).toBe('https://remote:8901/api/v1/login')
  })
})

describe('createSessionStore (no identity secrets in the browser)', () => {
  const withSecrets = {
    ...loginResponse,
    user: { ...loginResponse.user, seed: 'SUAMADEUPSEEDFORTHISTESTONLY', token: 'made.up.stored-jwt' },
  } as unknown as LoginResponse

  it('adopt stores the user without a seed or a stored token', async () => {
    const s = createSessionStore({ storageKey: 'test.session' })()
    s.adopt(withSecrets)
    expect(s.user).not.toHaveProperty('seed')
    expect(s.user).not.toHaveProperty('token')
    expect(s.user?.email).toBe('me@example.com')
    await nextTick()
    const raw = localStorage.getItem('test.session') ?? ''
    expect(raw).not.toContain('SUAMADEUPSEED')
    expect(raw).not.toContain('made.up.stored-jwt')
    expect(JSON.parse(raw).token).toBe('jwt-token')
  })

  it('login stores neither either', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse(endpoints))
      .mockResolvedValueOnce(jsonResponse(withSecrets))
    const s = createSessionStore({ storageKey: 'test.session' })()
    await s.login('me@example.com', 'pw')
    await nextTick()
    const stored = JSON.parse(localStorage.getItem('test.session') ?? '{}')
    expect(stored.user).not.toHaveProperty('seed')
    expect(stored.user).not.toHaveProperty('token')
  })

  it('load removes both from an old stored session and writes it back at once', () => {
    localStorage.setItem('test.session', JSON.stringify({
      user: withSecrets.user, token: 'session-jwt', accountId: 'acct', isSuperAdmin: false, loginService: '', serviceEndpoints: endpoints,
    }))
    const s = createSessionStore({ storageKey: 'test.session' })()
    // Written back before anything changes the session.
    const stored = JSON.parse(localStorage.getItem('test.session') ?? '{}')
    expect(stored.user).not.toHaveProperty('seed')
    expect(stored.user).not.toHaveProperty('token')
    expect(stored.token).toBe('session-jwt')
    expect(stored.user.email).toBe('me@example.com')
    expect(s.user).not.toHaveProperty('seed')
    expect(s.isAuthenticated).toBe(true)
  })

  it('load leaves a clean stored session as it is', () => {
    const clean = JSON.stringify({
      user: loginResponse.user, token: 'session-jwt', accountId: 'acct', isSuperAdmin: false, loginService: '', serviceEndpoints: endpoints,
    })
    localStorage.setItem('test.session', clean)
    const set = vi.spyOn(localStorage, 'setItem')
    createSessionStore({ storageKey: 'test.session' })()
    expect(set.mock.calls.filter(([k]) => k === 'test.session')).toEqual([])
    expect(localStorage.getItem('test.session')).toBe(clean)
  })
})

describe('createSessionStore (ending sessions)', () => {
  function signedIn() {
    const loginService = 'https://admin.example:8901'
    localStorage.setItem('test.session', JSON.stringify({
      user: loginResponse.user, token: 'session-jwt', accountId: 'acct', isSuperAdmin: false, loginService, serviceEndpoints: endpoints,
    }))
    return createSessionStore({ storageKey: 'test.session' })()
  }

  it('signOutEverywhere revokes the sessions with the bearer, then signs out', async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ tokens_valid_after: 1767225600 }))
    const s = signedIn()
    const res = await s.signOutEverywhere()
    expect(res.tokens_valid_after).toBe(1767225600)
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('https://admin.example:8901/api/v1/users/me/revoke-sessions')
    expect(init.method).toBe('POST')
    expect((init.headers as Headers).get('Authorization')).toBe('Bearer session-jwt')
    expect(s.isAuthenticated).toBe(false)
  })

  it('signOutEverywhere keeps the session when the revoke fails', async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ error: 'internal' }, 500))
    const s = signedIn()
    await expect(s.signOutEverywhere()).rejects.toThrow()
    expect(s.isAuthenticated).toBe(true)
  })

  it('changePassword signs out after a 200 and not after a refusal', async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ error: 'current password is incorrect' }, 400))
    const s = signedIn()
    await expect(s.changePassword('old', 'new-password')).rejects.toThrow()
    expect(s.isAuthenticated).toBe(true)

    fetchMock.mockResolvedValueOnce(jsonResponse({ status: 'ok' }))
    await s.changePassword('old', 'new-password')
    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit]
    expect(url).toBe('https://admin.example:8901/api/v1/users/me/password')
    expect(init.method).toBe('PUT')
    expect(JSON.parse(String(init.body))).toEqual({ current_password: 'old', new_password: 'new-password' })
    expect(s.isAuthenticated).toBe(false)
  })
})

describe('createSessionStore (a viewer reads only)', () => {
  const withRoles = (roles: string[]) =>
    ({ ...loginResponse, user: { ...(loginResponse as unknown as { user: object }).user, roles } }) as unknown as LoginResponse

  it('follows the server rule: the viewer role and neither user nor administrator', () => {
    const cases: [string[], boolean][] = [
      [['viewer'], true],
      [['viewers'], true],
      [['user'], false],
      [['administrator'], false],
      [['viewer', 'user'], false],
      [['viewer', 'administrators'], false],
      [[], false],
    ]
    for (const [roles, viewer] of cases) {
      setActivePinia(createPinia())
      const s = createSessionStore({ storageKey: 'test.viewer', serverName: 'test', adminBase: () => '' })()
      s.adopt(withRoles(roles))
      expect(s.isViewer, roles.join(',')).toBe(viewer)
      expect(s.canWrite, roles.join(',')).toBe(!viewer)
    }
  })

  const refused = () => jsonResponse({ result: 'error', message: 'read only' }, 403)
  const store = (roles: string[], superAdmin = false) => {
    const s = createSessionStore({ storageKey: 'test.refused', serverName: 'test', adminBase: () => '' })()
    s.adopt({ ...withRoles(roles), is_super_admin: superAdmin })
    return s
  }

  it('takes over the viewer role when a write is refused as a viewer\'s', async () => {
    const s = store(['user', 'administrator'], true)
    fetchMock.mockResolvedValueOnce(refused())
    await expect(request('/api/v1/apitokens', { method: 'POST', auth: s.auth })).rejects.toThrow()
    expect(s.user?.roles).toEqual(['viewer'])
    expect([s.isViewer, s.canWrite, s.canAdminister, s.isSuperAdmin]).toEqual([true, false, false, false])
    expect(s.isAuthenticated).toBe(true)
    await nextTick()
    expect(JSON.parse(localStorage.getItem('test.refused') ?? '{}').user.roles).toEqual(['viewer'])
  })

  it('keeps the roles after another refusal, and after one of an earlier session', async () => {
    const s = store(['user'])
    for (const res of [
      jsonResponse({ result: 'error', message: 'forbidden' }, 403),
      jsonResponse({ message: 'read only' }, 405),
      new Response('read only', { status: 403 }),
    ]) {
      fetchMock.mockResolvedValueOnce(res)
      await expect(request('/x', { method: 'POST', auth: s.auth })).rejects.toThrow()
    }
    fetchMock.mockResolvedValueOnce(refused())
    await expect(request('/x', { method: 'POST', auth: { token: 'an-earlier-jwt' } })).rejects.toThrow()
    expect(s.user?.roles).toEqual(['user'])
    expect(s.canWrite).toBe(true)
  })

  it('lets nobody write who is not signed in', () => {
    const s = createSessionStore({ storageKey: 'test.viewer.out', serverName: 'test', adminBase: () => '' })()
    expect(s.isViewer).toBe(false)
    expect(s.canWrite).toBe(false)
  })
})

describe('createSessionStore (the roles of now)', () => {
  const signedIn = (roles: string[]) => {
    const s = createSessionStore({ storageKey: 'test.refresh', serverName: 'test', adminBase: () => '' })()
    s.adopt({ ...loginResponse, user: { ...(loginResponse as unknown as { user: object }).user, roles } } as unknown as LoginResponse)
    return s
  }
  const me = (roles: string[], extra: object = {}) =>
    jsonResponse({ user: { id: 'acct:me@example.com', account_id: 'acct', email: 'me@example.com', roles, ...extra }, is_super_admin: false })

  it('takes over a role given since the sign-in', async () => {
    const s = signedIn(['viewer'])
    expect(s.canWrite).toBe(false)
    fetchMock.mockResolvedValueOnce(me(['administrator']))
    expect(await s.refreshUser()).toBe(true)
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/api/v1/users/me')
    expect((init.headers as Headers).get('Authorization')).toBe('Bearer jwt-token')
    expect(s.canWrite).toBe(true)
    expect(s.isTenantAdmin).toBe(true)
    expect(s.session?.token).toBe('jwt-token')
  })

  it('takes over a role taken away, and the super administrator flag', async () => {
    const s = signedIn(['administrator'])
    fetchMock.mockResolvedValueOnce(me(['viewer']))
    expect(await s.refreshUser()).toBe(true)
    expect(s.isViewer).toBe(true)
    expect(s.canAdminister).toBe(false)
    fetchMock.mockResolvedValueOnce(jsonResponse({ user: { id: 'acct:me@example.com', roles: ['administrator'] }, is_super_admin: true }))
    expect(await s.refreshUser()).toBe(true)
    expect(s.isSuperAdmin).toBe(true)
  })

  it('applies the saved theme only when it changed on the record', async () => {
    const html = document.documentElement.classList
    const s = signedIn(['user']) // the record says dark
    await nextTick()
    expect(html.contains('dark')).toBe(true)
    // The user picks light on the page; the record still says dark.
    useDark().value = false
    await nextTick()
    expect(html.contains('dark')).toBe(false)
    fetchMock.mockResolvedValueOnce(me(['user'], { theme_preference: 'dark' }))
    expect(await s.refreshUser()).toBe(true)
    await nextTick()
    expect(html.contains('dark')).toBe(false)
    // A preference changed on the record is taken over.
    fetchMock.mockResolvedValueOnce(me(['user'], { theme_preference: 'light' }))
    expect(await s.refreshUser()).toBe(true)
    fetchMock.mockResolvedValueOnce(me(['user'], { theme_preference: 'dark' }))
    expect(await s.refreshUser()).toBe(true)
    await nextTick()
    expect(html.contains('dark')).toBe(true)
  })

  it('changes nothing for a server without the route, another user, or nobody signed in', async () => {
    const s = signedIn(['user'])
    fetchMock.mockResolvedValueOnce(jsonResponse({ error: 'not found' }, 404))
    expect(await s.refreshUser()).toBe(false)
    fetchMock.mockResolvedValueOnce(jsonResponse({ user: { id: 'acct:someone@example.com', roles: ['administrator'] }, is_super_admin: true }))
    expect(await s.refreshUser()).toBe(false)
    expect(s.user?.roles).toEqual(['user'])
    expect(s.isSuperAdmin).toBe(false)
    s.logout()
    const calls = fetchMock.mock.calls.length
    expect(await s.refreshUser()).toBe(false)
    expect(fetchMock.mock.calls.length).toBe(calls)
  })
})
