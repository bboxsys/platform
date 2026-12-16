import { beforeAll, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { TIME_RANGE_STORAGE_KEY, useTimeRange } from './useTimeRange'

// happy-dom does not expose localStorage (see useTheme.spec.ts): a Map
// stands in, installed before the shared range is first made.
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
const storage = memoryStorage()

describe('useTimeRange', () => {
  beforeAll(() => {
    // A range kept from an earlier visit is what the console starts with.
    storage.setItem(TIME_RANGE_STORAGE_KEY, JSON.stringify({ preset: 'quarter' }))
    vi.stubGlobal('localStorage', storage)
    Object.defineProperty(window, 'localStorage', { value: storage, configurable: true })
  })

  it('is one range for the console, kept in local storage', async () => {
    const a = useTimeRange()
    const b = useTimeRange()
    expect(a.range.value).toEqual({ preset: 'quarter' })
    a.range.value = { preset: 'custom', from: '2026-12-01', to: '2026-12-10' }
    await nextTick()
    expect(b.range.value).toEqual(a.range.value)
    expect(b.label.value).toBe('Dec 1 to Dec 10, 2026')
    expect(JSON.parse(storage.getItem(TIME_RANGE_STORAGE_KEY)!)).toEqual(a.range.value)
    expect(a.until()).toBe(new Date(2026, 11, 11).toISOString())
    const key = a.key.value
    a.range.value = { preset: 'week' }
    await nextTick()
    expect(a.key.value).not.toBe(key)
    expect(a.until()).toBeUndefined()
  })
})
