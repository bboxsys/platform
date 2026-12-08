import { describe, expect, it } from 'vitest'
import { safeChartOption, TOP_LEVEL_KEYS } from './chartOption'

// Every path in the value where one of the keys holds a string, and every
// string that starts image://.
function findings(v: unknown, path = '$'): string[] {
  if (typeof v === 'string') return /^\s*image:\/\//i.test(v) ? [path] : []
  if (Array.isArray(v)) return v.flatMap((x, i) => findings(x, `${path}[${i}]`))
  if (!v || typeof v !== 'object') return []
  return Object.entries(v).flatMap(([k, x]) => {
    const here = `${path}.${k}`
    const bad = (k === 'formatter' && typeof x === 'string') || ['link', 'sublink', 'target', 'subtarget', 'image'].includes(k)
    return [...(bad ? [here] : []), ...findings(x, here)]
  })
}

// Every tooltip object in the value, with its path.
function tooltips(v: unknown, path = '$'): [string, Record<string, unknown>][] {
  if (Array.isArray(v)) return v.flatMap((x, i) => tooltips(x, `${path}[${i}]`))
  if (!v || typeof v !== 'object') return []
  return Object.entries(v).flatMap(([k, x]) => {
    const here = `${path}.${k}`
    const own: [string, Record<string, unknown>][] = k === 'tooltip'
      ? (Array.isArray(x) ? x : [x]).filter(t => t && typeof t === 'object').map((t, i) => [`${here}#${i}`, t as Record<string, unknown>])
      : []
    return [...own, ...tooltips(x, here)]
  })
}

// The block of issue 0023 (made up), with the variants its second harness
// ran: a series' tooltip, a data item's tooltip, the legend's tooltip and a
// title's sublink.
const hostile = {
  title: [
    { text: 'Totals (click)', link: 'javascript:void 0', target: 'self' },
    { text: 'Two', sublink: 'javascript:void 0', subtarget: 'self', subtext: 'sub' },
  ],
  tooltip: { trigger: 'axis', formatter: '<img src="/x" onerror="void 0">', renderMode: 'html', appendTo: 'body' },
  legend: { tooltip: { show: true, formatter: '<img src="/x" onerror="void 0">' } },
  xAxis: { type: 'category', data: ['a', 'b', 'c'], axisLabel: { formatter: '{value} ms' } },
  yAxis: { type: 'value' },
  series: [{
    type: 'bar',
    tooltip: { formatter: '<b onmouseover="void 0">x</b>' },
    data: [3, { value: 2, tooltip: { formatter: '<i>y</i>' } }, 1],
    symbol: 'image://https://elsewhere.example.com/s.png',
    itemStyle: { color: { image: 'https://elsewhere.example.com/p.png', repeat: 'repeat' } },
  }],
  graphic: [{ type: 'image', style: { image: 'https://elsewhere.example.com/g.png' } }],
  toolbox: { feature: { saveAsImage: {} } },
  dataZoom: [{ type: 'inside' }],
  backgroundColor: { image: 'https://elsewhere.example.com/bg.png' },
}

describe('safeChartOption', () => {
  it('keeps no string formatter, no link and no image, at any depth', () => {
    const out = safeChartOption(structuredClone(hostile))
    expect(findings(out)).toEqual([])
  })

  it('draws every tooltip as rich text', () => {
    const out = safeChartOption(structuredClone(hostile))
    const all = tooltips(out)
    expect(all.map(([p]) => p).sort()).toEqual([
      '$.legend.tooltip#0', '$.series[0].data[1].tooltip#0', '$.series[0].tooltip#0', '$.tooltip#0',
    ])
    for (const [, t] of all) expect(t.renderMode).toBe('richText')
    expect((out.tooltip as Record<string, unknown>).appendTo).toBe('body')
  })

  it('forces a rich-text tooltip at the top when the option has none or a list', () => {
    expect(safeChartOption({ series: [] }).tooltip).toEqual({ renderMode: 'richText' })
    expect(safeChartOption({ series: [], tooltip: 'html' }).tooltip).toEqual({ renderMode: 'richText' })
    expect(safeChartOption({ series: [], tooltip: [{ renderMode: 'html' }, { show: false }] }).tooltip).toEqual([
      { renderMode: 'richText' }, { show: false, renderMode: 'richText' },
    ])
    expect(safeChartOption(null)).toEqual({ tooltip: { renderMode: 'richText' } })
  })

  it('keeps only the top-level keys a chart needs', () => {
    const out = safeChartOption(structuredClone(hostile)) as Record<string, unknown>
    for (const key of Object.keys(out)) expect(TOP_LEVEL_KEYS).toContain(key)
    expect(out).not.toHaveProperty('graphic')
    expect(out).not.toHaveProperty('toolbox')
    expect(out).not.toHaveProperty('dataZoom')
    expect(out).not.toHaveProperty('backgroundColor')
  })

  it('keeps the data and the rest of the option as it was', () => {
    const out = safeChartOption(structuredClone(hostile)) as Record<string, any>
    expect(out.title).toEqual([{ text: 'Totals (click)' }, { text: 'Two', subtext: 'sub' }])
    expect(out.xAxis).toEqual({ type: 'category', data: ['a', 'b', 'c'], axisLabel: {} })
    expect(out.series[0].data).toEqual([3, { value: 2, tooltip: { renderMode: 'richText' } }, 1])
    expect(out.series[0]).not.toHaveProperty('symbol')
    expect(out.series[0].itemStyle).toEqual({ color: { repeat: 'repeat' } })
  })

  it('drops what JSON cannot carry and holds positions in a list', () => {
    const proto = JSON.parse('{"series":[{"type":"line","__proto__":{"polluted":true},"data":[1,"image://x",2]}]}')
    const out = safeChartOption({
      ...proto,
      tooltip: { formatter: () => '<b>x</b>', valueFormatter: () => 'y' },
      yAxis: { min: Infinity, max: new Date() },
    }) as Record<string, any>
    expect(out.series[0].data).toEqual([1, null, 2])
    expect(Object.getPrototypeOf(out.series[0])).toBe(Object.prototype)
    expect(({} as Record<string, unknown>).polluted).toBeUndefined()
    expect(out.tooltip).toEqual({ renderMode: 'richText' })
    expect(out.yAxis).toEqual({ min: null })
  })

  it('stops at a depth no chart reaches', () => {
    let deep: Record<string, unknown> = { leaf: 1 }
    for (let i = 0; i < 100; i++) deep = { n: deep }
    const out = safeChartOption({ series: [{ type: 'bar', data: [1], deep }] }) as Record<string, any>
    expect(out.series[0].data).toEqual([1])
    expect(JSON.stringify(out)).not.toContain('leaf')
  })

  // A font value is written into the SVG text's style attribute as it is,
  // and a color can be an SVG paint: neither may carry a declaration or a
  // url() (contract 8.5; the review's v9 to v11).
  it('keeps fonts to words and drops every url()', () => {
    const callout = 'http://203.0.113.9/css'
    const out = safeChartOption({
      title: {
        text: 'T',
        backgroundColor: `url(${callout}#p)`,
        textStyle: { fontFamily: `x;mask-image:url(${callout});cursor:url(${callout}),auto`, fontSize: 13 },
      },
      xAxis: { type: 'category', data: ['a', 'the URLs'], axisLabel: { fontSize: '12px;mask-image:url(x)', fontWeight: 'bold' } },
      yAxis: { axisLabel: { fontFamily: '"Geist Variable", sans-serif', fontSize: '12.5px', fontStyle: 'italic' } },
      series: [{
        type: 'bar',
        data: [1, 2],
        itemStyle: { color: `URL(${callout}#p)` },
        label: { show: true, fontWeight: 'bold;mask-image:url(x)', font: 'bold 12px x;y:z' },
      }],
    }) as Record<string, any>
    const text = JSON.stringify(out)
    expect(text.toLowerCase()).not.toContain('url(')
    expect(text).not.toContain(';')
    expect(out.title).toEqual({ text: 'T', textStyle: { fontSize: 13 } })
    expect(out.xAxis.axisLabel).toEqual({ fontWeight: 'bold' })
    expect(out.xAxis.data).toEqual(['a', 'the URLs'])
    expect(out.yAxis.axisLabel).toEqual({ fontFamily: '"Geist Variable", sans-serif', fontSize: '12.5px', fontStyle: 'italic' })
    expect(out.series[0].itemStyle).toEqual({})
    expect(out.series[0].label).toEqual({ show: true })
  })
})
