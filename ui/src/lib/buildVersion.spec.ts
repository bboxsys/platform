import { afterEach, describe, expect, it, vi } from 'vitest'
import { runningVersion, sameRelease, versionDetail, versionWatch, VERSION_PATH, type RunningVersion } from './buildVersion'

const v = (version: string, commit?: string, built?: string): RunningVersion => ({ version, commit, built })

describe('sameRelease', () => {
  it('goes by the version, and by the commit when both have one', () => {
    expect(sameRelease(v('v0.44.0', 'aaa'), v('v0.44.0', 'aaa'))).toBe(true)
    expect(sameRelease(v('v0.44.0', 'aaa'), v('v0.44.1', 'bbb'))).toBe(false)
    expect(sameRelease(v('dev', 'aaa'), v('dev', 'bbb'))).toBe(false)
    expect(sameRelease(v('v0.44.0'), v('v0.44.0', 'bbb'))).toBe(true)
  })
})

describe('versionDetail', () => {
  it('names the commit, shortened, and the build time', () => {
    expect(versionDetail(v('v0.44.0', 'de09b984c9f7ce3b14fc1bc82724b8c659af30c2', '2026-12-23T10:12:54Z')))
      .toBe('Commit de09b984c9f7, built 2026-12-23T10:12:54Z')
    expect(versionDetail(v('v0.44.0'))).toBe('')
  })
})

describe('versionWatch', () => {
  it('keeps the version the page loaded with, and says when the server runs another', async () => {
    let answer: RunningVersion | null = v('v0.44.0', 'aaa')
    const w = versionWatch(async () => answer)
    await w.check()
    expect(w.loaded.value?.version).toBe('v0.44.0')
    expect(w.newer.value).toBeNull()

    answer = v('v0.44.1', 'bbb')
    await w.check()
    expect(w.loaded.value?.version).toBe('v0.44.0')
    expect(w.running.value?.version).toBe('v0.44.1')
    expect(w.newer.value?.version).toBe('v0.44.1')
  })

  it('changes nothing for a read that fails', async () => {
    let answer: RunningVersion | null = null
    const w = versionWatch(async () => answer)
    await w.check()
    expect(w.loaded.value).toBeNull()
    answer = v('v0.44.0')
    await w.check()
    answer = null
    await w.check()
    expect(w.running.value?.version).toBe('v0.44.0')
    expect(w.newer.value).toBeNull()
  })
})

afterEach(() => vi.unstubAllGlobals())

const answering = (body: unknown, ok = true) =>
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok, json: async () => body })))

describe('runningVersion', () => {
  it('reads the version from the page\'s own origin, uncached and without a token', async () => {
    answering({ version: 'v0.44.0', commit: 'abc', built: '2026-12-23T10:12:54Z' })
    expect(await runningVersion()).toEqual({ version: 'v0.44.0', commit: 'abc', built: '2026-12-23T10:12:54Z' })
    const [url, init] = (fetch as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls[0]
    expect(url).toBe(VERSION_PATH)
    await runningVersion('https://admin.example.com')
    expect((fetch as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls[1][0]).toBe('https://admin.example.com' + VERSION_PATH)
    expect(init.cache).toBe('no-store')
    expect(new Headers(init.headers).has('Authorization')).toBe(false)
  })

  it('answers null for a server without the route, or an answer that names no version', async () => {
    answering({ error: 'not found' }, false)
    expect(await runningVersion()).toBeNull()
    answering({ commit: 'abc' })
    expect(await runningVersion()).toBeNull()
    answering('<!doctype html>')
    expect(await runningVersion()).toBeNull()
    vi.stubGlobal('fetch', vi.fn(async () => { throw new Error('offline') }))
    expect(await runningVersion()).toBeNull()
  })
})
