// A time range a page filters by: a preset that ends now (the past hour,
// day, week, 30 days, 90 days or year) or a custom range of whole local
// days. The pure parts of TimeRangePicker.vue and useTimeRange: the
// presets, what a choice resolves to, its label, and its stored form.

export type TimeRangePreset = 'hour' | 'day' | 'week' | 'month' | 'quarter' | 'year'

export interface TimeRangeOption {
  id: TimeRangePreset
  label: string
  // The span the preset reaches back from now.
  ms: number
}

const HOUR = 3600 * 1000
const DAY = 24 * HOUR

// The presets, shortest first. A page offers those its data covers (a
// store that keeps 30 days offers none past "month").
export const TIME_RANGE_PRESETS: TimeRangeOption[] = [
  { id: 'hour', label: 'Past hour', ms: HOUR },
  { id: 'day', label: 'Past 24 hours', ms: DAY },
  { id: 'week', label: 'Past 7 days', ms: 7 * DAY },
  { id: 'month', label: 'Past 30 days', ms: 30 * DAY },
  { id: 'quarter', label: 'Past 90 days', ms: 90 * DAY },
  { id: 'year', label: 'Past year', ms: 365 * DAY },
]

// A choice: a preset, or a custom range from one local day to another,
// both included, as YYYY-MM-DD.
export type TimeRange =
  | { preset: TimeRangePreset }
  | { preset: 'custom'; from: string; to: string }

// What a range covers: from since, and before until when it has an end
// (a preset ends now, and asks for no end).
export interface ResolvedTimeRange {
  since: Date
  until?: Date
}

const DATE = /^(\d{4})-(\d{2})-(\d{2})$/

// The local midnight that begins day (YYYY-MM-DD); null when it is not a
// date.
export function localDay(day: string): Date | null {
  const m = DATE.exec(day)
  if (!m) return null
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]))
  if (d.getFullYear() !== Number(m[1]) || d.getMonth() !== Number(m[2]) - 1 || d.getDate() !== Number(m[3])) return null
  return d
}

// A local date as YYYY-MM-DD.
export function dayOf(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

export function presetOf(id: string): TimeRangeOption | undefined {
  return TIME_RANGE_PRESETS.find(p => p.id === id)
}

// The times a range covers at now. A custom range runs from the local
// midnight of from to the local midnight after to.
export function resolveTimeRange(r: TimeRange, now: Date = new Date()): ResolvedTimeRange {
  if (r.preset === 'custom') {
    const from = localDay(r.from) ?? now
    const to = localDay(r.to) ?? now
    const until = new Date(to.getFullYear(), to.getMonth(), to.getDate() + 1)
    return { since: from, until }
  }
  return { since: new Date(now.getTime() - (presetOf(r.preset)?.ms ?? 30 * DAY)) }
}

// Why a custom range cannot be applied, or '' when it can: both days
// given, from not after to, neither after today, and from not before the
// earliest day the page keeps (min, YYYY-MM-DD) when it has one.
export function customRangeProblem(from: string, to: string, now: Date = new Date(), min?: string): string {
  const f = localDay(from)
  const t = localDay(to)
  if (!f || !t) return 'Choose a start and an end day.'
  if (f > t) return 'The start is after the end.'
  if (t > localDay(dayOf(now))!) return 'The end is after today.'
  if (min && f < localDay(min)!) return `Data is kept from ${min} on.`
  return ''
}

// The label of a range: the preset's, or the custom days ("Dec 1 to Dec
// 10, 2026"; one day alone when from is to).
export function timeRangeLabel(r: TimeRange): string {
  if (r.preset !== 'custom') return presetOf(r.preset)?.label ?? ''
  const f = localDay(r.from)
  const t = localDay(r.to)
  if (!f || !t) return 'Custom range'
  const sameYear = f.getFullYear() === t.getFullYear()
  const short = (d: Date, year: boolean) => d.toLocaleDateString('en-US', { month: 'short', day: 'numeric', ...(year ? { year: 'numeric' } : {}) })
  if (r.from === r.to) return short(f, true)
  return `${short(f, !sameYear)} to ${short(t, true)}`
}

// The phrase for empty states: "in the past 7 days", "from Dec 1 to Dec
// 10, 2026", "on Dec 3, 2026".
export function timeRangePhrase(r: TimeRange): string {
  if (r.preset !== 'custom') return `in the ${timeRangeLabel(r).toLowerCase()}`
  return r.from === r.to ? `on ${timeRangeLabel(r)}` : `from ${timeRangeLabel(r)}`
}

// The range a console starts with until one is chosen.
export const DEFAULT_TIME_RANGE: TimeRange = { preset: 'month' }

// A stored range read back: a preset the kit knows, or a custom range of
// two days in order; anything else (an older form, a hand-edited value)
// is fallback.
export function readTimeRange(v: unknown, fallback: TimeRange = DEFAULT_TIME_RANGE): TimeRange {
  if (!v || typeof v !== 'object') return fallback
  const r = v as { preset?: unknown; from?: unknown; to?: unknown }
  if (r.preset === 'custom' && typeof r.from === 'string' && typeof r.to === 'string' && localDay(r.from) && localDay(r.to) && r.from <= r.to) {
    return { preset: 'custom', from: r.from, to: r.to }
  }
  if (typeof r.preset === 'string' && presetOf(r.preset)) return { preset: r.preset as TimeRangePreset }
  return fallback
}
