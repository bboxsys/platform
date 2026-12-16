import { describe, expect, it } from 'vitest'
import {
  customRangeProblem, dayOf, DEFAULT_TIME_RANGE, localDay, readTimeRange, resolveTimeRange, timeRangeLabel, timeRangePhrase,
} from './timeRange'

const now = new Date(2026, 11, 15, 20, 30) // Dec 15, 2026, local

describe('resolveTimeRange', () => {
  it('reaches a preset back from now, with no end', () => {
    expect(resolveTimeRange({ preset: 'hour' }, now)).toEqual({ since: new Date(now.getTime() - 3600 * 1000) })
    expect(resolveTimeRange({ preset: 'week' }, now).since).toEqual(new Date(now.getTime() - 7 * 86400 * 1000))
    expect(resolveTimeRange({ preset: 'month' }, now).until).toBeUndefined()
  })

  it('covers a custom range of whole local days, the last included', () => {
    const r = resolveTimeRange({ preset: 'custom', from: '2026-12-01', to: '2026-12-10' }, now)
    expect(r.since).toEqual(new Date(2026, 11, 1))
    expect(r.until).toEqual(new Date(2026, 11, 11))
    const one = resolveTimeRange({ preset: 'custom', from: '2026-12-31', to: '2026-12-31' }, now)
    expect(one.until).toEqual(new Date(2027, 0, 1))
  })
})

describe('local days', () => {
  it('reads and writes YYYY-MM-DD, and refuses what is not a day', () => {
    expect(localDay('2026-02-28')).toEqual(new Date(2026, 1, 28))
    expect(localDay('2026-02-30')).toBeNull()
    expect(localDay('12/01/2026')).toBeNull()
    expect(dayOf(new Date(2026, 0, 5, 23, 59))).toBe('2026-01-05')
  })
})

describe('customRangeProblem', () => {
  it('accepts a range within today and the data kept', () => {
    expect(customRangeProblem('2026-12-01', '2026-12-15', now, '2026-11-16')).toBe('')
  })
  it('says what is wrong', () => {
    expect(customRangeProblem('', '2026-12-15', now)).toMatch(/start and an end/)
    expect(customRangeProblem('2026-12-10', '2026-12-01', now)).toMatch(/after the end/)
    expect(customRangeProblem('2026-12-01', '2026-12-16', now)).toMatch(/after today/)
    expect(customRangeProblem('2026-11-01', '2026-12-01', now, '2026-11-16')).toMatch(/kept from 2026-11-16/)
  })
})

describe('labels', () => {
  it('names a preset and a custom range', () => {
    expect(timeRangeLabel({ preset: 'week' })).toBe('Past 7 days')
    expect(timeRangeLabel({ preset: 'custom', from: '2026-12-01', to: '2026-12-10' })).toBe('Dec 1 to Dec 10, 2026')
    expect(timeRangeLabel({ preset: 'custom', from: '2025-12-20', to: '2026-01-05' })).toBe('Dec 20, 2025 to Jan 5, 2026')
    expect(timeRangeLabel({ preset: 'custom', from: '2026-12-03', to: '2026-12-03' })).toBe('Dec 3, 2026')
  })
  it('phrases a range for an empty state', () => {
    expect(timeRangePhrase({ preset: 'month' })).toBe('in the past 30 days')
    expect(timeRangePhrase({ preset: 'custom', from: '2026-12-01', to: '2026-12-10' })).toBe('from Dec 1 to Dec 10, 2026')
    expect(timeRangePhrase({ preset: 'custom', from: '2026-12-03', to: '2026-12-03' })).toBe('on Dec 3, 2026')
  })
})

describe('readTimeRange', () => {
  it('reads back what was stored', () => {
    expect(readTimeRange({ preset: 'quarter' })).toEqual({ preset: 'quarter' })
    expect(readTimeRange({ preset: 'custom', from: '2026-12-01', to: '2026-12-10' })).toEqual({ preset: 'custom', from: '2026-12-01', to: '2026-12-10' })
  })
  it('falls back on what it cannot read', () => {
    for (const bad of [null, 'week', { preset: 'decade' }, { preset: 'custom', from: '2026-12-10', to: '2026-12-01' }, { preset: 'custom', from: 'x', to: 'y' }]) {
      expect(readTimeRange(bad)).toEqual(DEFAULT_TIME_RANGE)
    }
  })
  it('offers 90 days', () => {
    expect(timeRangeLabel({ preset: 'quarter' })).toBe('Past 90 days')
    expect(resolveTimeRange({ preset: 'quarter' }, now).since).toEqual(new Date(now.getTime() - 90 * 86400 * 1000))
  })
})
