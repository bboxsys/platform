// The AI usage summary (GET /api/v1/ai/usage/summary) read once, grouped
// by several fields, and folded on the page into the rows of each field: a
// record falls in exactly one group, so the folded rows add up to the same
// totals as a read grouped by that field alone, for one read in place of
// one per field.
import type { AIUsage, AIUsageGroup, AIUsageGroupBy, AIUsageTotals } from '../types/admin'

// The most fields one summary read may group by.
export const USAGE_GROUP_MAX_FIELDS = 8

// usageGroupParam is the summary's group parameter: the fields in the order
// given, comma-separated. A field named twice, or more than eight, is
// refused here as the admin would refuse it.
export function usageGroupParam(group: AIUsageGroupBy | AIUsageGroupBy[]): string {
  const fields = Array.isArray(group) ? group : [group]
  if (!fields.length) throw new Error('group names no field')
  if (fields.length > USAGE_GROUP_MAX_FIELDS) throw new Error(`group names more than ${USAGE_GROUP_MAX_FIELDS} fields`)
  if (new Set(fields).size !== fields.length) throw new Error('group names a field twice')
  return fields.join(',')
}

export function emptyUsage(): AIUsage {
  return { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, cost_micros: 0 }
}

export function emptyUsageTotals(): AIUsageTotals {
  return { runs: 0, turns: 0, tool_calls: 0, errors: 0, usage: emptyUsage() }
}

// addUsageTotals adds t into sum. Thinking tokens and the notional cost are
// summed only when a row carries them, so totals of records that have none
// stay without. The notional cost is no money spent: it is summed apart.
export function addUsageTotals(sum: AIUsageTotals, t: AIUsageTotals): AIUsageTotals {
  sum.runs += t.runs
  sum.turns += t.turns
  sum.tool_calls += t.tool_calls
  sum.errors += t.errors
  const u = sum.usage
  u.input_tokens += t.usage.input_tokens
  u.output_tokens += t.usage.output_tokens
  u.cache_read_tokens += t.usage.cache_read_tokens
  u.cache_write_tokens += t.usage.cache_write_tokens
  u.cost_micros = (u.cost_micros ?? 0) + (t.usage.cost_micros ?? 0)
  if (t.usage.thinking_tokens !== undefined) u.thinking_tokens = (u.thinking_tokens ?? 0) + t.usage.thinking_tokens
  if (t.notional_micros !== undefined) sum.notional_micros = (sum.notional_micros ?? 0) + t.notional_micros
  return sum
}

// sumUsageGroups is the totals of every group: the whole period.
export function sumUsageGroups(groups: AIUsageGroup[]): AIUsageTotals {
  const sum = emptyUsageTotals()
  for (const g of groups) addUsageTotals(sum, g.totals)
  return sum
}

function earlier(a?: string, b?: string): string | undefined {
  if (!a) return b
  if (!b) return a
  return Date.parse(b) < Date.parse(a) ? b : a
}

function later(a?: string, b?: string): string | undefined {
  if (!a) return b
  if (!b) return a
  return Date.parse(b) > Date.parse(a) ? b : a
}

// foldUsageGroups folds the groups of a read grouped by several fields into
// one row per value of field, as a read grouped by field alone answers
// them: key the value ("" for records without one), totals summed, first_at
// and last_at the earliest and latest. Rows are sorted as the admin sorts
// them: by day ascending for day, by runs (most first) otherwise, ties by
// key. A group without values (an admin before platform v0.40.0) counts
// under its key when it was grouped by field alone, which is the only read
// such an admin answers.
export function foldUsageGroups(groups: AIUsageGroup[], field: AIUsageGroupBy): AIUsageGroup[] {
  const rows = new Map<string, AIUsageGroup>()
  for (const g of groups) {
    const value = g.values ? (g.values[field] ?? '') : g.key
    let row = rows.get(value)
    if (!row) {
      row = { key: value, values: { [field]: value }, totals: emptyUsageTotals() }
      rows.set(value, row)
    }
    addUsageTotals(row.totals, g.totals)
    const first = earlier(row.first_at, g.first_at)
    const last = later(row.last_at, g.last_at)
    if (first) row.first_at = first
    if (last) row.last_at = last
  }
  const out = [...rows.values()]
  if (field === 'day') return out.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
  return out.sort((a, b) => b.totals.runs - a.totals.runs || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
}
