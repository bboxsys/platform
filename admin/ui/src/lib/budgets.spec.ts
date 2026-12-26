import { describe, expect, it } from 'vitest'
import { HttpError } from '@bboxsys/ui'
import type { AIBudgetGroup, AIBudgetRow } from '@/api/admin'
import {
  accountRows, allowance, budgetBody, budgetsUnavailable, findGroup, findLimit, groupName, groupNameError, isExempt, limitBody, limitReached, periodEnd, rowName, rowState, shareText,
  sourceText, targetMissing, userFallback, userSearchText, userText,
} from './budgets'

const row = (r: Partial<AIBudgetRow> = {}): AIBudgetRow =>
  ({ account_id: 'acct', day_micros: 0, month_micros: 0, budget: {}, ...r })

describe('budgetBody', () => {
  it('takes amounts of at most six decimals, and leaves out an empty period', () => {
    expect(budgetBody(' 5 ', '0.000001').body).toEqual({ daily_usd: '5', monthly_usd: '0.000001' })
    expect(budgetBody('', '0').body).toEqual({ monthly_usd: '0' })
    expect(budgetBody('', '').body).toEqual({})
  })

  it.each(['-1', '1.', '.5', '1,5', '$5', '1e3', '0.0000001', 'five'])('refuses %s and names the field', bad => {
    expect(budgetBody(bad, '').error).toContain('daily budget')
    expect(budgetBody('1', bad).error).toContain('monthly budget')
  })
})

describe('limitBody', () => {
  const form = { daily: '', monthly: '', noLimit: false, isDefault: false }

  it('refuses a form without an amount, zero included', () => {
    for (const f of [form, { ...form, daily: '0' }, { ...form, daily: '0.00', monthly: ' ' }]) {
      expect(limitBody(f).error).toContain('turn on the switch')
      expect(limitBody({ ...f, isDefault: true }).error).toContain('remove it')
    }
  })

  it('takes one amount, and says what is wrong with a bad one', () => {
    expect(limitBody({ ...form, daily: '5' }).body).toEqual({ daily_usd: '5' })
    expect(limitBody({ ...form, daily: '0', monthly: '9' }).body).toEqual({ daily_usd: '0', monthly_usd: '9' })
    expect(limitBody({ ...form, daily: 'x' }).error).toContain('daily budget')
  })

  it('sends an empty body for the explicit choice, never for a default', () => {
    expect(limitBody({ ...form, daily: '5', noLimit: true }).body).toEqual({})
    expect(limitBody({ ...form, noLimit: true, isDefault: true }).error).toBeTruthy()
  })

  it('knows a stored limit that exempts', () => {
    const limit = { scope: 'account' as const, account_id: 'acct' }
    expect(isExempt({ ...limit, budget: {} })).toBe(true)
    expect(isExempt({ ...limit, budget: { daily_usd: '0' } })).toBe(true)
    expect(isExempt({ ...limit, budget: { monthly_usd: '1' } })).toBe(false)
    expect(isExempt()).toBe(false)
  })
})

describe('limits', () => {
  it('is reached at the limit and never shows 100% before it', () => {
    expect(limitReached(999_999, '1')).toBe(false)
    expect(shareText(999_999, '1')).toBe('99%')
    expect(limitReached(1_000_000, '1')).toBe(true)
    expect(shareText(1_000_000, '1')).toBe('100%')
    expect(limitReached(5, '0')).toBe(false)
    expect(shareText(5)).toBe('')
  })
})

describe('rowState', () => {
  it('follows the fullest period', () => {
    expect(rowState(row({ day_micros: 9e6 })).label).toBe('No budget')
    expect(rowState(row({ day_micros: 9e6, budget: { daily_usd: '0', monthly_usd: '0.00' } })).label).toBe('No budget')
    expect(rowState(row({ day_micros: 1e6, budget: { daily_usd: '5' } })).label).toBe('Within budget')
    expect(rowState(row({ month_micros: 8e6, budget: { daily_usd: '5', monthly_usd: '10' } })).label).toBe('Near budget')
    expect(rowState(row({ day_micros: 5e6, budget: { daily_usd: '5', monthly_usd: '100' } }))).toEqual({ tone: 'bad', label: 'Budget reached' })
  })

  it("marks a user whose account's budget is reached", () => {
    const account = row({ month_micros: 10e6, budget: { monthly_usd: '10' } })
    const user = row({ user_id: 'U1', day_micros: 1, budget: { daily_usd: '5' } })
    const byId = accountRows([account, user])
    expect(byId.get('acct')).toBe(account)
    expect(rowState(user, account)).toEqual({ tone: 'bad', label: 'Account budget reached' })
    expect(rowState(account, account).label).toBe('Budget reached')
    expect(rowState({ ...user, day_micros: 5e6 }, account).label).toBe('Budget reached')
  })
})

describe('names', () => {
  it('falls back to short ids and says which row is the account', () => {
    expect(userText(row())).toBe('All users of the account')
    expect(userText(row({ user_id: 'UABCDEFGHIJKLMNOPQRSTUVWXYZ' }))).toBe('UABCDEFG...WXYZ')
    expect(rowName(row({ account_name: 'Acme' }))).toBe('account Acme')
    expect(rowName(row({ user_id: 'U1', user_label: 'a@example.com' }))).toBe('a@example.com')
  })

  it('says where a budget comes from', () => {
    expect(['account', 'user', 'default_account', 'default_user', undefined].map(s => sourceText(s)))
      .toEqual(['own limit', 'own limit', 'default for accounts', 'default for users', ''])
  })

  it("tells an account's limit from its users'", () => {
    const limits = [
      { scope: 'account' as const, account_id: 'acct', budget: {} },
      { scope: 'user' as const, account_id: 'acct', user_id: 'U1', budget: {} },
    ]
    expect(findLimit(limits, 'acct')).toBe(limits[0])
    expect(findLimit(limits, 'acct', 'U1')).toBe(limits[1])
    expect(findLimit(limits, 'acct', 'U2')).toBeUndefined()
    expect(findLimit(null, 'acct')).toBeUndefined()
  })
})

describe('groups', () => {
  const group = (g: Partial<AIBudgetGroup> = {}): AIBudgetGroup =>
    ({ account_id: 'acct', account_name: 'Acme', group: 'family', members: 1, day_micros: 0, month_micros: 0, ...g })

  it('tells no allowance from one that exempts', () => {
    expect(allowance(group())).toEqual({ kind: 'none', text: 'none set' })
    expect(allowance(group({ budget: {} }))).toEqual({ kind: 'exempt', text: 'no limit' })
    expect(allowance(group({ budget: { daily_usd: '0' } })).kind).toBe('exempt')
    expect(allowance(group({ budget: { daily_usd: '5', monthly_usd: '50' } }))).toEqual({ kind: 'amount', text: '$5 a day, $50 a month' })
  })

  it('names a group with its account and finds it there alone', () => {
    const g = group()
    expect(groupName(g)).toBe('group family of Acme')
    expect(findGroup([g], 'acct', 'family')).toBe(g)
    expect(findGroup([g], 'other', 'family')).toBeUndefined()
    expect(findGroup([g], 'acct', 'Family')).toBeUndefined()
  })

  it("keeps a group's limit apart from the account's", () => {
    expect(findLimit([{ scope: 'group', account_id: 'acct', group: 'family', budget: {} }], 'acct')).toBeUndefined()
  })

  it('names the group a budget comes from', () => {
    expect(sourceText('group', 'family')).toBe('group family')
  })

  it('searches a user by label, id and groups', () => {
    expect(userSearchText(row({ user_id: 'U1', user_label: 'a@example.com', groups: ['family', 'chess'] }))).toBe('a@example.com U1 family chess')
    expect(userSearchText(row())).toBe('All users of the account')
  })

  it('says what holds a user without their own limit', () => {
    const ann = row({ user_id: 'U1', user_label: 'ann', groups: ['family', 'admins', 'guests'] })
    const byDefault = { scope: 'default_user' as const, budget: { daily_usd: '1' } }
    expect(userFallback(ann, [group()], byDefault)).toBe('The default applies to ann again: $1 a day.')
    const family = group({ budget: { daily_usd: '5' } })
    expect(userFallback(ann, [family], byDefault)).toBe('The allowance of a group applies to ann again: family ($5 a day).')
    expect(userFallback(ann, [family, group({ group: 'admins', budget: {} })], byDefault))
      .toBe('The most generous allowance of these groups applies to ann again: family ($5 a day), admins (no limit).')
  })

  it.each(['', '  ', '.', '..', '/admins', 'a\nb', 'a\u0000', 'x'.repeat(129), 'é'.repeat(65)])('refuses the name %j', name => {
    expect(groupNameError(name)).not.toBe('')
  })

  it.each(['family', ' family ', 'Lab users', 'x'.repeat(128), 'é'.repeat(64)])('takes the name %j', name => {
    expect(groupNameError(name)).toBe('')
  })
})

describe('periodEnd', () => {
  it("shows the viewer's time and names UTC", () => {
    const s = periodEnd('2026-12-27T00:00:00Z', 'America/Chicago').replace(/\u202f/g, ' ')
    expect(s).toBe('Dec 26, 2026, 6:00 PM CST (Dec 27, 2026, 12:00 AM UTC)')
    expect(periodEnd('2026-12-27T00:00:00Z', 'UTC').replace(/\u202f/g, ' ')).toBe('Dec 27, 2026, 12:00 AM UTC')
    expect(periodEnd('')).toBe('')
  })
})

it('takes a 503 alone as budgets that are not available', () => {
  expect(budgetsUnavailable(new HttpError(503, '{}'))).toBe(true)
  expect(budgetsUnavailable(new HttpError(500, '{}'))).toBe(false)
  expect(budgetsUnavailable(new Error('network'))).toBe(false)
})

it('takes a 404 alone as a target that does not exist', () => {
  expect(targetMissing(new HttpError(404, '{}'))).toBe(true)
  expect(targetMissing(new HttpError(400, '{}'))).toBe(false)
})
