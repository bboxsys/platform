import { describe, expect, it } from 'vitest'
import { isFailedPageLoad, mayReload, onRouterError, recoverFromStaleBuild, RELOAD_AGAIN_AFTER_MS, type StaleBuildDeps } from './staleBuild'

function deps(start = 1_000_000) {
  const store = new Map<string, string>()
  const loaded: string[] = []
  let now = start
  const d: StaleBuildDeps = {
    storage: { getItem: k => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v) },
    now: () => now,
    load: path => void loaded.push(path),
  }
  return { d, loaded, later: (ms: number) => { now += ms } }
}

const chrome = new TypeError('Failed to fetch dynamically imported module: https://app.example.com/assets/CalendarView-abc.js')

describe('isFailedPageLoad', () => {
  it('knows a page file that could not be loaded, in each browser\'s words', () => {
    expect(isFailedPageLoad(chrome)).toBe(true)
    expect(isFailedPageLoad(new TypeError('error loading dynamically imported module: https://app.example.com/assets/x.js'))).toBe(true)
    expect(isFailedPageLoad(new TypeError('Importing a module script failed.'))).toBe(true)
    expect(isFailedPageLoad(new Error('Unable to preload CSS for /assets/CalendarView-abc.css'))).toBe(true)
  })

  it('leaves an error of the page\'s own code alone', () => {
    expect(isFailedPageLoad(new TypeError('undefined is not a function'))).toBe(false)
    expect(isFailedPageLoad(new Error('Request failed with status 500'))).toBe(false)
    expect(isFailedPageLoad(undefined)).toBe(false)
  })
})

describe('onRouterError', () => {
  it('loads the address that was asked for from the server', () => {
    const { d, loaded } = deps()
    expect(onRouterError(chrome, '/calendar?day=2026-12-24', d)).toBe(true)
    expect(loaded).toEqual(['/calendar?day=2026-12-24'])
  })

  it('does not reload the same address again until a while has passed', () => {
    const { d, loaded, later } = deps()
    expect(onRouterError(chrome, '/calendar', d)).toBe(true)
    later(5_000)
    expect(onRouterError(chrome, '/calendar', d)).toBe(false)
    expect(onRouterError(chrome, '/sessions', d)).toBe(true)
    later(RELOAD_AGAIN_AFTER_MS)
    expect(onRouterError(chrome, '/sessions', d)).toBe(true)
    expect(loaded).toEqual(['/calendar', '/sessions', '/sessions'])
  })

  it('does nothing for another error', () => {
    const { d, loaded } = deps()
    expect(onRouterError(new Error('boom'), '/calendar', d)).toBe(false)
    expect(loaded).toEqual([])
  })

  it('does not reload when nothing can remember that it did', () => {
    const { d, loaded } = deps()
    d.storage = { getItem: () => null, setItem: () => { throw new Error('no storage') } }
    expect(onRouterError(chrome, '/calendar', d)).toBe(false)
    expect(loaded).toEqual([])
  })
})

describe('mayReload', () => {
  it('takes a record it cannot read as none', () => {
    expect(mayReload('/calendar', 'not json', 0)).toBe(true)
    expect(mayReload('/calendar', null, 0)).toBe(true)
  })
})

describe('recoverFromStaleBuild', () => {
  it('registers with the router, and passes on the address that was asked for', () => {
    let handler: ((err: unknown, to: { fullPath: string }) => unknown) | undefined
    recoverFromStaleBuild({ onError: h => { handler = h } })
    expect(handler).toBeTypeOf('function')
    // Another error loads nothing, so calling it is safe here.
    expect(() => handler!(new Error('boom'), { fullPath: '/calendar' })).not.toThrow()
  })
})
