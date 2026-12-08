// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

// ECharts itself is not drawn here: the test reads the option the component
// hands to setOption, which is what ECharts would act on.
const calls = vi.hoisted(() => ({ options: [] as unknown[] }))
vi.mock('./echarts', () => ({
  registerTheme: () => {},
  init: () => ({
    setOption: (o: unknown) => { calls.options.push(o) },
    dispose: () => {},
    resize: () => {},
    getDataURL: () => '',
  }),
}))

import AssistantChart, { applyDefaults } from './AssistantChart.vue'

// The block of issue 0023 (made up): a string tooltip formatter and a title
// link, which ECharts would write as HTML and open.
const block = JSON.stringify({
  title: { text: 'Totals (click)', link: 'javascript:void 0', target: 'self' },
  tooltip: { trigger: 'axis', formatter: '<img src="/no-such-image" onerror="void 0">' },
  legend: { tooltip: { show: true, formatter: '<b onmouseover="void 0">l</b>' } },
  xAxis: { type: 'category', data: ['a', 'b', 'c'] },
  yAxis: { type: 'value' },
  series: [
    { type: 'bar', name: 's1', data: [3, { value: 2, tooltip: { formatter: '<i>y</i>' } }, 1], tooltip: { formatter: '<u>z</u>' } },
    { type: 'line', name: 's2', data: [1, 2, 3], symbol: 'image://https://elsewhere.example.com/s.png' },
  ],
  graphic: [{ type: 'image', style: { image: 'https://elsewhere.example.com/g.png' } }],
})

// Every string formatter, link or image key, and every image:// string, at
// any depth.
function hostile(v: unknown, path = '$'): string[] {
  if (typeof v === 'string') return v.trim().toLowerCase().startsWith('image://') ? [path] : []
  if (Array.isArray(v)) return v.flatMap((x, i) => hostile(x, `${path}[${i}]`))
  if (!v || typeof v !== 'object') return []
  return Object.entries(v).flatMap(([k, x]) => [
    ...((k === 'formatter' && typeof x === 'string') || ['link', 'sublink', 'target', 'subtarget', 'image', 'graphic'].includes(k) ? [`${path}.${k}`] : []),
    ...hostile(x, `${path}.${k}`),
  ])
}

function renderModes(v: unknown): unknown[] {
  if (Array.isArray(v)) return v.flatMap(renderModes)
  if (!v || typeof v !== 'object') return []
  return Object.entries(v).flatMap(([k, x]) => [
    ...(k === 'tooltip' ? [(x as Record<string, unknown>).renderMode] : []),
    ...renderModes(x),
  ])
}

afterEach(() => { calls.options.length = 0 })

describe('AssistantChart', () => {
  it('hands ECharts an option with no string formatter, no link and no image', async () => {
    const w = mount(AssistantChart, { props: { source: block }, attachTo: document.body })
    await flushPromises()
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(calls.options).toHaveLength(1)
    const option = calls.options[0] as Record<string, any>
    expect(hostile(option)).toEqual([])
    const modes = renderModes(option)
    expect(modes).toHaveLength(4)
    for (const m of modes) expect(m).toBe('richText')
    // The tooltip is the app's, drawn as text on the popover's colors.
    expect(option.tooltip).toMatchObject({ trigger: 'axis', renderMode: 'richText', borderWidth: 1 })
    expect(option.tooltip).not.toHaveProperty('className')
    expect(typeof option.tooltip.backgroundColor).toBe('string')
    expect(option.title).toEqual({ text: 'Totals (click)', left: 0 })
    expect(option.series[1]).not.toHaveProperty('symbol')
    w.unmount()
  })

  it('shows a block that is not an option as text, and draws nothing', async () => {
    const w = mount(AssistantChart, { props: { source: '{"title":{"text":"no series"}}' } })
    await flushPromises()
    expect(calls.options).toHaveLength(0)
    expect(w.text()).toContain('Chart not drawn: the option has no series')
    w.unmount()
  })
})

describe('applyDefaults', () => {
  it('keeps the tooltip rich text whatever the option asks', () => {
    const out = applyDefaults({ series: [{ type: 'pie', data: [1] }], tooltip: { renderMode: 'html', trigger: 'item' } })
    expect(out.tooltip).toMatchObject({ renderMode: 'richText', trigger: 'item' })
  })
})
