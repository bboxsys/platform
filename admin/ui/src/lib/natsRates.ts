import { token, type ChartTheme, type NatsConnInfo } from '@bboxsys/ui'

// The Services view's live rates. NATS reports messages in and out as
// totals since the server or a connection started; the view samples them
// at each refresh and charts the difference per second. Nothing here
// touches the page: the view keeps the samples, these functions fold them.

// A server's totals at one moment (varz: in_msgs, out_msgs, now).
export interface Totals {
  at: number
  in: number
  out: number
}

// One point of the rate chart.
export interface RatePoint {
  at: number
  in: number
  out: number
}

// The points kept: an hour of 10-second refreshes is 360; ten minutes is
// enough to see a burst and keeps the line readable.
export const MAX_POINTS = 60

// The span the rate chart shows: MAX_POINTS refreshes of 10 s.
export const WINDOW_MS = MAX_POINTS * 10_000

// The rate between two totals, per second; null when there is no earlier
// sample, no time between them, or a total went down (the server restarted).
export function rateBetween(prev: Totals | null, cur: Totals): RatePoint | null {
  if (!prev) return null
  const dt = (cur.at - prev.at) / 1000
  if (dt <= 0 || cur.in < prev.in || cur.out < prev.out) return null
  return { at: cur.at, in: (cur.in - prev.in) / dt, out: (cur.out - prev.out) / dt }
}

// Two readings further apart than this are not averaged into one rate:
// the page was left, or the tab slept. The line breaks there instead.
export const MAX_GAP_MS = 60_000

// The point that breaks the line between two readings MAX_GAP_MS apart.
export function gapPoint(at: number): RatePoint {
  return { at, in: Number.NaN, out: Number.NaN }
}

// points with p added, the oldest dropped past max.
export function appendPoint(points: RatePoint[], p: RatePoint, max = MAX_POINTS): RatePoint[] {
  const out = [...points, p]
  return out.length > max ? out.slice(out.length - max) : out
}

// A connection across refreshes: its cid and its start, since NATS may
// give a cid again to a later connection.
export function connKey(c: Pick<NatsConnInfo, 'cid' | 'start'>): string {
  return `${c.cid}@${c.start}`
}

export interface ConnTotals {
  in: number
  out: number
}

// Each connection's totals, by connKey, to compare with the next refresh.
export function connTotals(conns: NatsConnInfo[]): Map<string, ConnTotals> {
  return new Map(conns.map(c => [connKey(c), { in: c.in_msgs, out: c.out_msgs }]))
}

// A connection's messages per second, in and out together, since the
// previous refresh; undefined for a connection that was not there then.
export function connRate(prev: Map<string, ConnTotals>, c: NatsConnInfo, seconds: number): number | undefined {
  const p = prev.get(connKey(c))
  if (!p || seconds <= 0 || c.in_msgs < p.in || c.out_msgs < p.out) return undefined
  return (c.in_msgs - p.in + c.out_msgs - p.out) / seconds
}

export interface ClientRate {
  key: string
  label: string
  perSec: number
}

// The connections that moved the most messages since the previous
// refresh, at most n, busiest first; a quiet one (0) is left out.
export function busiest(rates: ClientRate[], n = 8): ClientRate[] {
  return rates.filter(r => r.perSec > 0).sort((a, b) => b.perSec - a.perSec || a.label.localeCompare(b.label)).slice(0, n)
}

// A rate as the charts and the table write it.
export function fmtRate(perSec: number): string {
  if (perSec >= 100) return Math.round(perSec).toLocaleString()
  if (perSec >= 10) return perSec.toFixed(1)
  return perSec.toFixed(2)
}

// A tick of a value axis: no trailing zeros (1, 2.5, 0.25).
export function fmtTick(v: number): string {
  return String(Number(v.toFixed(2)))
}

// ---- chart options -----------------------------------------------------------

type Option = Record<string, unknown>

function axisStyle(t: ChartTheme) {
  return {
    axisLine: { lineStyle: { color: t.axis } },
    axisTick: { show: false },
    axisLabel: { color: t.muted, fontSize: 11 },
    splitLine: { lineStyle: { color: t.grid } },
  }
}

// The tooltip in the popover's colors, so it follows the light and dark
// themes (the options are rebuilt on a theme change).
function tooltip(t: ChartTheme) {
  return {
    trigger: 'axis',
    backgroundColor: token('--popover', '#ffffff'),
    borderColor: token('--border', t.grid),
    textStyle: { fontSize: 12, color: token('--popover-foreground', t.ink) },
    valueFormatter: (v: unknown) => (typeof v === 'number' ? `${fmtRate(v)}/s` : String(v ?? '')),
  }
}

// Messages per second in and out of the server: two lines on one value
// axis, chart slots 1 and 2, with a legend.
export function rateOption(points: RatePoint[], t: ChartTheme, fontFamily: string): Option {
  const axis = axisStyle(t)
  // A gap point is drawn as a break; the first points are drawn as dots,
  // which a line of one or two points needs to be seen.
  const value = (v: number) => (Number.isFinite(v) ? v : null)
  const few = points.filter(p => Number.isFinite(p.in)).length < 3
  const end = points.length ? points[points.length - 1]!.at : Date.now()
  return {
    color: [t.series[0], t.series[1]],
    textStyle: { color: t.ink, fontFamily },
    animation: false,
    grid: { left: 8, right: 16, top: 28, bottom: 8, containLabel: true },
    legend: { top: 0, right: 0, textStyle: { color: t.muted, fontSize: 11 }, itemWidth: 10, itemHeight: 10, icon: 'roundRect' },
    tooltip: tooltip(t),
    // A rolling window of WINDOW_MS ending at the last reading, so the
    // axis holds still as points arrive and one point is not a span of days.
    xAxis: {
      type: 'time', splitNumber: 4, ...axis, splitLine: { show: false }, axisLabel: { ...axis.axisLabel, hideOverlap: true },
      min: end - WINDOW_MS, max: end,
    },
    yAxis: { type: 'value', ...axis, axisLabel: { ...axis.axisLabel, formatter: fmtTick } },
    series: [
      { name: 'In', type: 'line', showSymbol: few, lineStyle: { width: 2 }, data: points.map(p => [p.at, value(p.in)]) },
      { name: 'Out', type: 'line', showSymbol: few, lineStyle: { width: 2 }, data: points.map(p => [p.at, value(p.out)]) },
    ],
  }
}

// The busiest connections: one series of horizontal bars, chart slot 1,
// at most 24px thick with the data end rounded, no legend.
export function busiestOption(rates: ClientRate[], t: ChartTheme, fontFamily: string): Option {
  const axis = axisStyle(t)
  const rows = [...rates].reverse() // ECharts draws a category axis bottom up
  return {
    color: [t.series[0]],
    textStyle: { color: t.ink, fontFamily },
    animation: false,
    grid: { left: 8, right: 24, top: 8, bottom: 8, containLabel: true },
    tooltip: { ...tooltip(t), axisPointer: { type: 'shadow' } },
    xAxis: { type: 'value', ...axis, axisLabel: { ...axis.axisLabel, formatter: fmtTick } },
    yAxis: {
      type: 'category', ...axis, splitLine: { show: false },
      axisLabel: { ...axis.axisLabel, color: t.ink, width: 200, overflow: 'truncate' },
      data: rows.map(r => r.label),
    },
    series: [{
      name: 'Messages', type: 'bar', barMaxWidth: 24, itemStyle: { borderRadius: [0, 4, 4, 0] },
      data: rows.map(r => r.perSec),
    }],
  }
}
