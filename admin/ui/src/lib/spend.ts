import { shortKey, type Tone } from '@bboxsys/ui'

// Cost is reported in millionths of a US dollar (usage.cost_micros), only
// by providers that say what a call cost (the model gateway). Zero is shown
// as a dash: unknown, not free.
export function fmtCost(micros?: number): string {
  if (!micros) return '-'
  return fmtDollars(micros / 1e6)
}

// A notional cost is what a subscription's tokens would have cost at list
// price: it has a column of its own and is never added to money spent.
export const NOTIONAL_TITLE = 'What the tokens of a subscription would have cost at list price; never money spent'

// The two costs of one run: a notional record's is no money spent.
export function spentMicros(r: { usage: { cost_micros?: number }; notional?: boolean }): number | undefined {
  return r.notional ? undefined : r.usage.cost_micros
}
export function notionalMicros(r: { usage: { cost_micros?: number }; notional?: boolean }): number | undefined {
  return r.notional ? r.usage.cost_micros : undefined
}

// Spend against a budget is a measured amount: zero is zero.
export function fmtSpend(micros: number): string {
  return micros ? fmtDollars(micros / 1e6) : '$0.00'
}

function fmtDollars(usd: number): string {
  return '$' + (usd < 0.01 ? usd.toFixed(4) : usd.toFixed(2))
}

// A decimal US dollar string from the gateway (a price or a budget), as
// written, with the sign in front.
export function fmtUsd(v?: string): string {
  return v ? `$${v}` : ''
}

// A user's identity is {accountID}:{email}; show the email. An agent's or
// a service's is its public key.
export function identityLabel(id?: string): string {
  if (!id) return ''
  const i = id.indexOf(':')
  return i >= 0 ? id.slice(i + 1) : shortKey(id)
}

// Where a budget comes from, as the Spend tab names it: an override set
// from the console, an agent's definition (a managed grant), a grant set
// here, a grant from the host's configuration, or the gateway's default.
export function budgetSourceLabel(source?: string, managedBy?: string): string {
  switch (source) {
    case 'override': return 'override'
    case 'grant': return managedBy ? 'agent definition' : 'grant'
    case 'static': return 'configured grant'
    case 'default': return 'gateway default'
    default: return ''
  }
}

// The rules of a budget amount, the gateway's and the assistant's alike
// (ParseUSD in platform ai/gateway and ai/budget): a decimal of at most six
// decimals, where empty and zero are no limit for the period.
const AMOUNT = /^\d+(\.\d{1,6})?$/

export function isAmount(text: string): boolean {
  return AMOUNT.test(text)
}

// An amount in millionths of a US dollar, or null for no limit: empty,
// zero, or text that is no amount.
export function limitMicros(usd?: string): number | null {
  const v = usd?.trim() ?? ''
  if (!isAmount(v)) return null
  const [whole, frac = ''] = v.split('.')
  return Number(whole) * 1e6 + Number(frac.padEnd(6, '0')) || null
}

// A budget without the periods that are no limit, so "0" reads as none.
export function activeBudget(b?: { daily_usd?: string; monthly_usd?: string }): { daily_usd?: string; monthly_usd?: string } {
  const out: { daily_usd?: string; monthly_usd?: string } = {}
  if (limitMicros(b?.daily_usd)) out.daily_usd = b?.daily_usd
  if (limitMicros(b?.monthly_usd)) out.monthly_usd = b?.monthly_usd
  return out
}

// The part of a limit spent, null without one.
export function limitShare(micros: number, usd?: string): number | null {
  const limit = limitMicros(usd)
  return limit === null ? null : micros / limit
}

// A budget in one line: "$5.00 a day, $250 a month", or "no limit".
export function budgetText(b?: { daily_usd?: string; monthly_usd?: string }): string {
  const { daily_usd, monthly_usd } = activeBudget(b)
  const parts = [daily_usd ? `${fmtUsd(daily_usd)} a day` : '', monthly_usd ? `${fmtUsd(monthly_usd)} a month` : '']
    .filter(Boolean)
  return parts.length ? parts.join(', ') : 'no limit'
}

// How spend stands against its budgets: shares are the parts spent of each
// (null for a period without a budget), and the fullest one decides.
export function budgetState(shares: (number | null)[]): { tone: Tone; label: string } {
  const set = shares.filter((x): x is number => x !== null)
  if (!set.length) return { tone: 'muted', label: 'No budget' }
  const worst = Math.max(...set)
  if (worst >= 1) return { tone: 'bad', label: 'Budget reached' }
  if (worst >= 0.8) return { tone: 'warn', label: 'Near budget' }
  return { tone: 'good', label: 'Within budget' }
}

// A budget amount typed in a form: empty, or a decimal amount of US
// dollars. null for anything else.
const DECIMAL_USD = /^\d+(\.\d+)?$/
export function budgetInput(daily: string, monthly: string): { daily_usd?: string; monthly_usd?: string } | null {
  const d = daily.trim()
  const m = monthly.trim()
  if ((d && !DECIMAL_USD.test(d)) || (m && !DECIMAL_USD.test(m))) return null
  const out: { daily_usd?: string; monthly_usd?: string } = {}
  if (d) out.daily_usd = d
  if (m) out.monthly_usd = m
  return out
}
