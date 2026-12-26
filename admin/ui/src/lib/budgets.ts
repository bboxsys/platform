// The rules of the Budgets page: the amounts typed in its form, how a row
// stands against the budget that holds it, and when the periods end. The
// server's half is platform ai/budget and admin/ai_budget.go.
import { HttpError, shortKey, type Tone } from '@bboxsys/ui'
import type { AIBudget, AIBudgetLimit, AIBudgetRow } from '@/api/admin'
import { budgetState, isAmount, limitMicros, limitShare } from '@/lib/spend'

export type AmountsResult = { body: AIBudget; error?: undefined } | { body?: undefined; error: string }

// The body of a PUT from the form's text; empty is no limit for that period.
export function budgetBody(daily: string, monthly: string): AmountsResult {
  const body: AIBudget = {}
  for (const [name, key, text] of [['daily', 'daily_usd', daily], ['monthly', 'monthly_usd', monthly]] as const) {
    const v = text.trim()
    if (!v) continue
    if (!isAmount(v)) {
      return { error: `The ${name} budget is an amount in US dollars, such as 5 or 12.50, with at most six decimals.` }
    }
    body[key] = v
  }
  return { body }
}

export const NO_AMOUNT = 'Enter a daily amount, a monthly amount or both.'

// The body of a PUT, refused while it would hold nothing by accident: a
// stored limit without an amount exempts its account or user from the
// default. That takes the form's own choice (noLimit); a default has none,
// since removing it does the same.
export function limitBody(form: { daily: string; monthly: string; noLimit: boolean; isDefault: boolean }): AmountsResult {
  if (form.noLimit && !form.isDefault) return { body: {} }
  const built = budgetBody(form.daily, form.monthly)
  if (built.error !== undefined || limitMicros(built.body.daily_usd) || limitMicros(built.body.monthly_usd)) return built
  return { error: `${NO_AMOUNT} ${form.isDefault ? 'To have no default, remove it.' : 'To set no limit, turn on the switch.'}` }
}

// Whether a stored limit holds nothing: its account or user is exempt from
// the default.
export function isExempt(l?: AIBudgetLimit): boolean {
  return !!l && !limitMicros(l.budget.daily_usd) && !limitMicros(l.budget.monthly_usd)
}

export function limitReached(micros: number, usd?: string): boolean {
  return (limitShare(micros, usd) ?? 0) >= 1
}

// "42%"; rounded down, so 100% is never shown before the limit is reached.
export function shareText(micros: number, usd?: string): string {
  const s = limitShare(micros, usd)
  return s === null ? '' : `${Math.floor(s * 100)}%`
}

function ownState(row: AIBudgetRow): { tone: Tone; label: string } {
  return budgetState([limitShare(row.day_micros, row.budget?.daily_usd), limitShare(row.month_micros, row.budget?.monthly_usd)])
}

// How a row stands. A user is held by the account's budget too, so one
// within their own is refused all the same once the account's is reached.
export function rowState(row: AIBudgetRow, account?: AIBudgetRow): { tone: Tone; label: string } {
  const own = ownState(row)
  if (row.user_id && account && own.tone !== 'bad' && ownState(account).tone === 'bad') {
    return { tone: 'bad', label: 'Account budget reached' }
  }
  return own
}

// The accounts' own rows by account id, for rowState.
export function accountRows(rows: AIBudgetRow[]): Map<string, AIBudgetRow> {
  return new Map(rows.filter(r => !r.user_id).map(r => [r.account_id, r]))
}

export function sourceText(source?: string): string {
  switch (source) {
    case 'account':
    case 'user': return 'own limit'
    case 'default_account': return 'default for accounts'
    case 'default_user': return 'default for users'
    default: return ''
  }
}

export function hasOwnLimit(row: AIBudgetRow): boolean {
  return row.source === 'account' || row.source === 'user'
}

export function accountText(row: AIBudgetRow): string {
  return row.account_name || shortKey(row.account_id)
}

export const ACCOUNT_ROW = 'All users of the account'

export function userText(row: AIBudgetRow): string {
  return row.user_id ? row.user_label || shortKey(row.user_id) : ACCOUNT_ROW
}

// What a limit is of, in a sentence: a user's label, or the account's name.
export function rowName(row: AIBudgetRow): string {
  return row.user_id ? userText(row) : `account ${accountText(row)}`
}

export function rowKey(row: AIBudgetRow): string {
  return `${row.account_id}/${row.user_id ?? ''}`
}

// The stored limit of an account (userId empty) or a user.
export function findLimit(limits: AIBudgetLimit[] | null | undefined, accountId: string, userId?: string): AIBudgetLimit | undefined {
  return limits?.find(l => l.account_id === accountId && (l.user_id ?? '') === (userId ?? ''))
}

// A period's end in the viewer's time zone, with the UTC time the server
// counts by: "Dec 26, 2026, 6:00 PM CST (Dec 27, 2026, 12:00 AM UTC)".
// timeZone is the viewer's own unless given.
export function periodEnd(iso?: string, timeZone?: string): string {
  const at = new Date(iso ?? '')
  if (Number.isNaN(at.getTime())) return ''
  const local = zoned(at, timeZone)
  const utc = zoned(at, 'UTC')
  return local === utc ? utc : `${local} (${utc})`
}

function zoned(at: Date, timeZone?: string): string {
  return new Intl.DateTimeFormat('en-US', {
    year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZoneName: 'short', timeZone,
  }).format(at)
}

// 503: the budgets are not available (their store could not be opened);
// the assistant then refuses runs unless ai.budgets_optional is set.
export function budgetsUnavailable(e: unknown): boolean {
  return e instanceof HttpError && e.status === 503
}

// 404: the server does not know the account, or the user in it.
export function targetMissing(e: unknown): boolean {
  return e instanceof HttpError && e.status === 404
}
