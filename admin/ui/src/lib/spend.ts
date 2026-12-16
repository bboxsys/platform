import { shortKey } from '@bboxsys/ui'

// Cost is reported in millionths of a US dollar (usage.cost_micros), only
// by providers that say what a call cost (the model gateway). Zero is shown
// as a dash: unknown, not free.
export function fmtCost(micros?: number): string {
  if (!micros) return '-'
  return fmtDollars(micros / 1e6)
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

// A budget in one line: "$5.00 a day, $250 a month", or "no limit".
export function budgetText(b?: { daily_usd?: string; monthly_usd?: string }): string {
  const parts = [b?.daily_usd ? `${fmtUsd(b.daily_usd)} a day` : '', b?.monthly_usd ? `${fmtUsd(b.monthly_usd)} a month` : '']
    .filter(Boolean)
  return parts.length ? parts.join(', ') : 'no limit'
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
