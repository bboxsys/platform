import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { createSessionStore, type StoredSession } from './createSessionStore'
import { signInOf, signInRanOut } from './signedIn'

const token = (exp: number) => `h.${btoa(JSON.stringify({ exp }))}.s`
const good = Math.floor(Date.now() / 1000) + 86_400
const sign = (account: string, user: string, exp = good) => ({
  user: { id: user, email: `${user}@example.com`, roles: ['user'] }, token: token(exp), accountId: account, isSuperAdmin: false, loginService: '', serviceEndpoints: {},
}) as unknown as StoredSession

const KEY = 't', LIST = 't.signedin'
const inUse = () => signInOf(JSON.parse(localStorage.getItem(KEY) ?? 'null') as StoredSession)
const kept = () => (JSON.parse(localStorage.getItem(LIST) ?? '[]') as StoredSession[]).map(signInOf)
const assign = vi.fn()
let opened: { $dispose: () => void }[] = []

// A page of its own: another tab of the same browser has another Pinia.
function page(several = true) {
  setActivePinia(createPinia())
  const store = createSessionStore({ storageKey: KEY, several })()
  opened.push(store)
  return store
}
const signInTo = (s: StoredSession) => ({ user: { ...s.user, account_id: s.accountId }, token: s.token, is_super_admin: false }) as never

beforeEach(() => {
  const m = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => { m.set(k, v) }, removeItem: (k: string) => { m.delete(k) },
  })
  vi.spyOn(window.location, 'assign').mockImplementation(assign)
  localStorage.setItem(KEY, JSON.stringify(sign('admin', 'a')))
})
afterEach(() => {
  for (const s of opened) s.$dispose()
  opened = []
  assign.mockReset()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('several sign-ins', () => {
  it('keeps the one in use when another is added, and changes back', async () => {
    const store = page()
    expect(kept()).toEqual(['admin|a'])
    store.adopt(signInTo(sign('tenant', 'd')))
    await nextTick()
    expect(inUse()).toBe('tenant|d')
    expect(store.otherSignIns.map(signInOf)).toEqual(['admin|a'])

    expect(store.switchTo(store.otherSignIns[0]!, '/home')).toBe(true)
    expect(assign).toHaveBeenCalledWith('/home')
    expect(inUse()).toBe('admin|a')
    // What the page still learns on its way out is of the other.
    store.patchUser({ firstname: 'D' })
    await nextTick()
    expect(inUse()).toBe('admin|a')
  })

  it('has one entry for a user of an account, the latest', () => {
    const store = page()
    store.adopt(signInTo(sign('admin', 'a', good + 5)))
    store.adopt(signInTo(sign('tenant', 'a')))
    expect(kept()).toEqual(['admin|a', 'tenant|a'])
    expect(store.otherSignIns[0]!.token).toBe(token(good + 5))
  })

  it('signs out of the one in use and goes on with the next', async () => {
    const store = page()
    store.adopt(signInTo(sign('tenant', 'd')))
    expect(store.signOut()).toBe(true)
    expect([inUse(), kept()]).toEqual(['admin|a', ['admin|a']])

    const next = page()
    expect(next.signOut()).toBe(false)
    await nextTick()
    expect([next.isAuthenticated, localStorage.getItem(KEY), localStorage.getItem(LIST)]).toEqual([false, null, null])
  })

  it('signs out of all', async () => {
    const store = page()
    store.adopt(signInTo(sign('tenant', 'd')))
    store.signOutOfAll()
    await nextTick()
    expect([localStorage.getItem(KEY), localStorage.getItem(LIST), store.otherSignIns]).toEqual([null, null, []])
  })

  it('does not change to one whose token has run out, nor goes on with it', () => {
    localStorage.setItem(LIST, JSON.stringify([sign('old', 'o', 1000)]))
    const store = page()
    const old = store.otherSignIns[0]!
    expect(signInRanOut(old)).toBe(true)
    expect(store.switchTo(old)).toBe(false)
    expect([inUse(), kept()]).toEqual(['admin|a', ['admin|a']])
    localStorage.setItem(LIST, JSON.stringify([sign('old', 'o', 1000), sign('admin', 'a')]))
    expect(page().signOut()).toBe(false)
    expect(assign).not.toHaveBeenCalled()
  })

  it('leaves the account another tab has changed to', async () => {
    const mine = page()
    localStorage.setItem(KEY, JSON.stringify(sign('tenant', 'd')))
    mine.patchUser({ firstname: 'A' })
    await nextTick()
    expect(inUse()).toBe('tenant|d')
    mine.logout()
    await nextTick()
    expect(inUse()).toBe('tenant|d')
    mine.adopt(signInTo(sign('third', 't')))
    await nextTick()
    expect(inUse(), 'a sign-in here is this browser\'s').toBe('third|t')
  })

  it('keeps one alone unless the app asks for more', async () => {
    const store = page(false)
    store.adopt(signInTo(sign('tenant', 'd')))
    await nextTick()
    expect([store.otherSignIns, localStorage.getItem(LIST), inUse()]).toEqual([[], null, 'tenant|d'])
    expect(store.signOut()).toBe(false)
    await nextTick()
    expect(localStorage.getItem(KEY)).toBeNull()
  })

  it('hears of what another tab adds, and is made without a window', () => {
    const store = page()
    localStorage.setItem(LIST, JSON.stringify([sign('admin', 'a'), sign('tenant', 'd')]))
    window.dispatchEvent(new StorageEvent('storage', { key: LIST }))
    expect(store.otherSignIns.map(signInOf)).toEqual(['tenant|d'])
    store.$dispose()
    vi.stubGlobal('window', undefined)
    const bare = page()
    expect(bare.otherSignIns.map(signInOf)).toEqual(['tenant|d'])
    bare.$dispose()
  })

  it('reads what is no list as none', () => {
    for (const text of ['{', 'null', '[1, {"token": "x"}]']) {
      localStorage.setItem(LIST, text)
      expect(page().otherSignIns).toEqual([])
    }
  })
})
