import { describe, expect, it } from 'vitest'
import { activeBudget, budgetState, budgetText, limitMicros, limitShare, notionalMicros, spentMicros } from './spend'

describe('zero is no limit', () => {
  it('reads an amount as micros, and empty or zero as none', () => {
    expect(limitMicros('12.5')).toBe(12_500_000)
    expect(limitMicros('0.1')).toBe(100_000)
    for (const none of [undefined, '', '0', '0.00', 'five']) expect(limitMicros(none)).toBeNull()
  })

  it('has no share and no state', () => {
    for (const none of ['0', '0.00']) {
      expect(limitShare(5e6, none)).toBeNull()
      expect(budgetState([limitShare(5e6, none), limitShare(5e6, none)]).label).toBe('No budget')
    }
    expect(budgetState([limitShare(5e6, '0'), limitShare(5e6, '10')]).label).toBe('Within budget')
    expect(budgetState([limitShare(5e6, '0'), limitShare(5e6, '5')]).label).toBe('Budget reached')
  })

  it('is left out of the text', () => {
    expect(activeBudget({ daily_usd: '0', monthly_usd: '20' })).toEqual({ monthly_usd: '20' })
    expect(budgetText({ daily_usd: '0.50', monthly_usd: '20' })).toBe('$0.50 a day, $20 a month')
    expect(budgetText({ daily_usd: '0', monthly_usd: '20' })).toBe('$20 a month')
    expect(budgetText({ daily_usd: '0' })).toBe('no limit')
    expect(budgetText()).toBe('no limit')
  })
})

describe('a run has one cost', () => {
  it('spent, or notional', () => {
    const usage = { cost_micros: 70 }
    expect([spentMicros({ usage }), notionalMicros({ usage })]).toEqual([70, undefined])
    expect([spentMicros({ usage, notional: true }), notionalMicros({ usage, notional: true })]).toEqual([undefined, 70])
  })
})
