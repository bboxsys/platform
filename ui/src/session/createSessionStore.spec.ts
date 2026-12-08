import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { createSessionStore } from './createSessionStore'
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
