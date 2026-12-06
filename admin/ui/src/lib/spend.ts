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
