import { describe, expect, it } from 'vitest'
import type { AIUsageGroup, AIUsageGroupBy } from '../types/admin'
import { addUsageTotals, emptyUsageTotals, foldUsageGroups, sumUsageGroups, usageGroupParam } from './usage'

function group(values: Partial<Record<AIUsageGroupBy, string>>, runs: number, extra: Partial<AIUsageGroup> = {}): AIUsageGroup {
  return {
    key: Object.values(values).join('|'),
    values,
    totals: {
      runs, turns: runs * 2, tool_calls: runs, errors: runs > 2 ? 1 : 0,
      usage: { input_tokens: runs * 100, output_tokens: runs * 10, cache_read_tokens: runs, cache_write_tokens: 0, cost_micros: runs * 1000 },
    },
    ...extra,
  }
}

describe('usageGroupParam', () => {
  it('joins the fields in the order given', () => {
    expect(usageGroupParam('alias')).toBe('alias')
    expect(usageGroupParam(['instance', 'model', 'identity', 'alias'])).toBe('instance,model,identity,alias')
  })

  it('refuses what the admin refuses', () => {
    expect(() => usageGroupParam([])).toThrow()
    expect(() => usageGroupParam(['alias', 'alias'])).toThrow()
    expect(() => usageGroupParam(['instance', 'model', 'account', 'day', 'identity', 'alias', 'operation', 'provider', 'sender'])).toThrow()
  })
})

describe('foldUsageGroups', () => {
  const groups: AIUsageGroup[] = [
    group({ instance: 'brian@h1', model: 'm1', identity: 'U1', alias: 'chat' }, 3, { first_at: '2026-12-01T10:00:00Z', last_at: '2026-12-03T10:00:00Z' }),
    group({ instance: 'brian@h1', model: 'm2', identity: 'U2', alias: '' }, 1, { first_at: '2026-11-30T10:00:00Z', last_at: '2026-12-01T10:00:00Z' }),
    group({ instance: 'gw@h2', model: 'm1', identity: 'U1', alias: 'embed' }, 5, { first_at: '2026-12-02T10:00:00Z', last_at: '2026-12-05T10:00:00Z' }),
    group({ instance: 'gw@h2', model: 'm1', identity: 'U2', alias: 'chat' }, 2),
  ]

  it('adds up, per field, to the whole', () => {
    const whole = sumUsageGroups(groups)
    expect(whole.runs).toBe(11)
    for (const field of ['instance', 'model', 'identity', 'alias'] as AIUsageGroupBy[]) {
      const rows = foldUsageGroups(groups, field)
      expect(sumUsageGroups(rows)).toEqual(whole)
    }
  })

  it('makes one row per value, keyed by the value, most runs first', () => {
    const rows = foldUsageGroups(groups, 'model')
    expect(rows.map(r => [r.key, r.totals.runs])).toEqual([['m1', 10], ['m2', 1]])
    expect(rows[0].values).toEqual({ model: 'm1' })
    expect(rows[0].totals.usage.cost_micros).toBe(10_000)
    expect(rows[0].totals.errors).toBe(2)
  })

  it('keeps the records without a value under the empty key', () => {
    const rows = foldUsageGroups(groups, 'alias')
    expect(rows.map(r => [r.key, r.totals.runs])).toEqual([['chat', 5], ['embed', 5], ['', 1]])
  })

  it('takes the earliest first_at and the latest last_at', () => {
    const [m1] = foldUsageGroups(groups, 'model')
    expect(m1.first_at).toBe('2026-12-01T10:00:00Z')
    expect(m1.last_at).toBe('2026-12-05T10:00:00Z')
  })

  it('sorts days ascending', () => {
    const days = [group({ day: '2026-12-02', alias: 'a' }, 9), group({ day: '2026-12-01', alias: 'a' }, 1), group({ day: '2026-12-02', alias: 'b' }, 1)]
    expect(foldUsageGroups(days, 'day').map(r => [r.key, r.totals.runs])).toEqual([['2026-12-01', 1], ['2026-12-02', 10]])
  })

  it('counts a group without values under its key (an older admin, one field)', () => {
    const old: AIUsageGroup[] = [{ key: 'm1', totals: emptyUsageTotals() }, { key: 'm2', totals: addUsageTotals(emptyUsageTotals(), group({}, 2).totals) }]
    expect(foldUsageGroups(old, 'model').map(r => r.key)).toEqual(['m2', 'm1'])
  })
})

describe('addUsageTotals', () => {
  it('sums thinking tokens only when a row carries them', () => {
    const t = emptyUsageTotals()
    addUsageTotals(t, group({}, 1).totals)
    expect(t.usage.thinking_tokens).toBeUndefined()
    const withThinking = group({}, 1).totals
    withThinking.usage.thinking_tokens = 1800
    addUsageTotals(t, withThinking)
    addUsageTotals(t, withThinking)
    expect(t.usage.thinking_tokens).toBe(3600)
    expect(t.runs).toBe(3)
  })

  it('sums the notional cost apart from the money spent', () => {
    const notional = group({ model: 'm1' }, 1)
    notional.totals.usage.cost_micros = undefined
    notional.totals.notional_micros = 70
    const groups = [group({ model: 'm1' }, 2), notional, notional]
    const whole = sumUsageGroups(groups)
    expect(whole.usage.cost_micros).toBe(2000)
    expect(whole.notional_micros).toBe(140)
    expect(foldUsageGroups(groups, 'model')[0].totals).toEqual(whole)
    expect(sumUsageGroups([group({}, 1)]).notional_micros).toBeUndefined()
  })
})
