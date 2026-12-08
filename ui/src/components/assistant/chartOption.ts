// An echarts block's option, rebuilt as data before it reaches ECharts. The
// option comes from text anyone who can write a document may have written,
// and ECharts reads some of its strings as HTML or as an address to open: a
// tooltip's string formatter becomes the tooltip's innerHTML, a title's link
// and sublink are opened with window.open, an image:// symbol or an image
// key is fetched. ECharts' symbols strip a leading "empty" before they look
// for image://, so "emptyImage://..." is fetched too. So:
//
//   - only the top-level keys a chart needs are kept (TOP_LEVEL_KEYS);
//   - at any depth, every string formatter, every link, sublink, target,
//     subtarget and image key, and every string starting image:// or
//     emptyimage:// (any case) is dropped (in a list such a string becomes
//     null, so positions hold);
//   - every tooltip, the top-level one and each nested one (series, data
//     item, legend), is drawn as rich text, never as HTML;
//   - anything that is not JSON data (a function, a class instance) is
//     dropped, and so is a __proto__ key.
import type { EChartsOption } from 'echarts'

export const TOP_LEVEL_KEYS: readonly string[] = [
  'title', 'legend', 'grid', 'tooltip', 'xAxis', 'yAxis', 'radar', 'polar', 'angleAxis', 'radiusAxis',
  'dataset', 'series', 'visualMap', 'color',
]

const DROPPED_KEYS = new Set(['link', 'sublink', 'target', 'subtarget', 'image', '__proto__'])

// Deeper than any chart's option; a deeper value is dropped.
const MAX_DEPTH = 32

const DROP = Symbol('drop')

// An image symbol, plain or with ECharts' "empty" prefix (createSymbol strips
// it and lower-cases the next letter before it tests for image://).
const IMAGE_SYMBOL = /^\s*(empty)?image:\/\//i

const isPlainObject = (v: unknown): v is Record<string, unknown> => {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return false
  const proto = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null
}

function richText(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(t => (isPlainObject(t) ? { ...t, renderMode: 'richText' } : t))
  if (isPlainObject(v)) return { ...v, renderMode: 'richText' }
  return DROP
}

function clean(v: unknown, depth: number): unknown {
  if (v === null || typeof v === 'boolean') return v
  if (typeof v === 'number') return Number.isFinite(v) ? v : null
  if (typeof v === 'string') return IMAGE_SYMBOL.test(v) ? DROP : v
  if (depth >= MAX_DEPTH) return DROP
  if (Array.isArray(v)) {
    return v.map(item => {
      const c = clean(item, depth + 1)
      return c === DROP ? null : c
    })
  }
  if (!isPlainObject(v)) return DROP
  const out: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(v)) {
    if (DROPPED_KEYS.has(key)) continue
    if (key === 'formatter' && typeof value === 'string') continue
    let c = clean(value, depth + 1)
    if (c !== DROP && key === 'tooltip') c = richText(c)
    if (c === DROP) continue
    out[key] = c
  }
  return out
}

export function safeChartOption(raw: unknown): EChartsOption {
  const out: Record<string, unknown> = {}
  if (isPlainObject(raw)) {
    for (const key of TOP_LEVEL_KEYS) {
      if (!Object.prototype.hasOwnProperty.call(raw, key)) continue
      const c = clean(raw[key], 1)
      if (c !== DROP) out[key] = c
    }
  }
  // The top-level tooltip is rich text whether or not the option has one.
  const top = richText(out.tooltip ?? {})
  out.tooltip = top === DROP ? { renderMode: 'richText' } : top
  return out as EChartsOption
}
