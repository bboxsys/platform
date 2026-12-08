// @vitest-environment jsdom
// jsdom's DOMParser parses as a browser does, so what the sanitizer removes
// is asserted here.
import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantMarkdown, { loadMarkdownEngine, splitSegments } from './AssistantMarkdown.vue'

const chartText = [
  '# Title',
  '',
  'Some **bold** text and a [link](https://example.com).',
  '',
  '```echarts',
  '{"series":[{"type":"bar","data":[1]}]}',
  '```',
  '',
  'After the chart.',
  '',
  '```echarts',
  '{"series":[',
].join('\n')

function parse(html: string): HTMLElement {
  const div = document.createElement('div')
  div.innerHTML = html
  return div
}

describe('AssistantMarkdown', () => {
  it('lifts echarts blocks out as charts when asked to', async () => {
    const engine = await loadMarkdownEngine()
    const segs = splitSegments(engine, chartText, true)
    expect(segs.map(s => s.kind)).toEqual(['html', 'chart', 'html', 'chart'])
    const first = segs[0] as { html: string }
    expect(first.html).toContain('<strong>bold</strong>')
    expect(first.html).toContain('href="https://example.com"')
    expect(first.html).toContain('target="_blank"')
    const chart = segs[1] as { source: string; closed: boolean }
    expect(chart.closed).toBe(true)
    expect(JSON.parse(chart.source).series).toHaveLength(1)
    const open = segs[3] as { closed: boolean }
    expect(open.closed).toBe(false)
  })

  it('shows echarts blocks as code by default', async () => {
    const engine = await loadMarkdownEngine()
    const segs = splitSegments(engine, chartText)
    expect(segs.map(s => s.kind)).toEqual(['html'])
    const html = parse((segs[0] as { html: string }).html)
    const code = [...html.querySelectorAll('pre code')]
    expect(code).toHaveLength(2)
    expect(code[0]!.textContent).toContain('"series"')
  })

  it('removes script, event handlers and javascript: links', async () => {
    const engine = await loadMarkdownEngine()
    const text = [
      'Text with <script>document.title = "ran"</script> a script.',
      '',
      '<img src="/x.png" onerror="document.title = \'ran\'">',
      '',
      '[a link](javascript:void(0)) and <a href="javascript:void(0)">an anchor</a>',
      '',
      '<iframe src="https://elsewhere.example.com/"></iframe>',
    ].join('\n')
    const [seg] = splitSegments(engine, text)
    const html = parse((seg as { html: string }).html)
    expect(html.querySelector('script, iframe')).toBeNull()
    expect(html.innerHTML).not.toMatch(/onerror|javascript:/i)
  })

  it('fetches nothing and keeps no style or form (the made-up text of issue 0051)', async () => {
    const engine = await loadMarkdownEngine()
    const remote = 'https://elsewhere.example.com'
    const text = [
      `![pixel](${remote}/img?from=markdown-image&leak=what-the-text-chose)`,
      '',
      `<img src="${remote}/img?from=raw-img">`,
      '',
      `<style>.m2-styled{background:url(${remote}/css?from=style-element)} #m2-outside{outline:3px solid red}</style>`,
      '',
      `<div class="m2-styled" style="background-image:url(${remote}/css?from=style-attribute)">styled</div>`,
      '',
      `<form action="${remote}/form" method="get"><input name="password" type="password" placeholder="Session expired"><button type="submit">Sign in</button></form>`,
      '',
      '| a | b |',
      '|---|---|',
      `| ![cell](${remote}/img?from=table-cell-image) | <span style="color:red">x</span> |`,
    ].join('\n')
    const [seg] = splitSegments(engine, text)
    const html = parse((seg as { html: string }).html)
    expect(html.querySelector('img, style, form, input, button, [style]')).toBeNull()
    const links = [...html.querySelectorAll('a')].map(a => [a.textContent, a.getAttribute('href'), a.getAttribute('rel')])
    expect(links).toEqual([
      ['pixel', `${remote}/img?from=markdown-image&leak=what-the-text-chose`, 'noopener noreferrer'],
      [`${remote}/img?from=raw-img`, `${remote}/img?from=raw-img`, 'noopener noreferrer'],
      ['cell', `${remote}/img?from=table-cell-image`, 'noopener noreferrer'],
    ])
    expect(html.textContent).toContain('styled')
  })

  it('mounts a chart only with the charts prop', async () => {
    const text = '```echarts\n{"series":[{"type":"bar","data":[1]}]}\n```\n'
    const plain = mount(AssistantMarkdown, { props: { text } })
    await flushPromises()
    await new Promise(r => setTimeout(r, 0))
    expect(plain.find('[data-slot="assistant-chart"]').exists()).toBe(false)
    expect(plain.find('pre code').text()).toContain('"series"')
    plain.unmount()

    const drawn = mount(AssistantMarkdown, { props: { text, charts: true } })
    await flushPromises()
    await new Promise(r => setTimeout(r, 0))
    expect(drawn.find('[data-slot="assistant-chart"]').exists()).toBe(true)
    expect(drawn.find('pre code').exists()).toBe(false)
    drawn.unmount()
  })
})
