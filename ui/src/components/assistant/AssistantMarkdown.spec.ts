// @vitest-environment jsdom
// jsdom's DOMParser parses as a browser does, so what the sanitizer removes
// is asserted here.
import { describe, expect, it } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantMarkdown, { loadMarkdownEngine, splitSegments } from './AssistantMarkdown.vue'

// A host's block component: it shows what it was given, and throws on a
// body it cannot read, as a careless one would.
const Place = defineComponent({
  props: { source: { type: String, required: true }, lang: { type: String, required: true } },
  setup(props) {
    return () => h('div', { 'data-test': 'place', 'data-lang': props.lang }, String(JSON.parse(props.source).name))
  },
})

async function settled() {
  await flushPromises()
  await new Promise(r => setTimeout(r, 0))
}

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

  it('fetches nothing and keeps no style or form (a made-up text)', async () => {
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

  it('hands a fenced block of a host language to the host component, and only then', async () => {
    const engine = await loadMarkdownEngine()
    const text = 'Here it is.\n\n```place\n{"name":"Caney Creek"}\n```\n\nAnd after.\n\n```Place extra words\n{"name":"Second"}\n```\n'
    expect(splitSegments(engine, text).map(s => s.kind)).toEqual(['html'])
    const segs = splitSegments(engine, text, false, ['place'])
    expect(segs.map(s => s.kind)).toEqual(['html', 'block', 'html', 'block'])
    expect(segs[1]).toMatchObject({ lang: 'place', closed: true, source: '{"name":"Caney Creek"}' })
    expect(segs[3]).toMatchObject({ lang: 'place', closed: true })

    const plain = mount(AssistantMarkdown, { props: { text } })
    await settled()
    expect(plain.find('[data-test="place"]').exists()).toBe(false)
    expect(plain.findAll('pre code')).toHaveLength(2)
    plain.unmount()

    const drawn = mount(AssistantMarkdown, { props: { text, blocks: { Place } } })
    await settled()
    expect(drawn.findAll('[data-test="place"]').map(w => w.text())).toEqual(['Caney Creek', 'Second'])
    expect(drawn.find('[data-test="place"]').attributes('data-lang')).toBe('place')
    expect(drawn.find('pre code').exists()).toBe(false)
    expect(drawn.text()).toContain('And after.')
    drawn.unmount()
  })

  it('keeps echarts the kit\'s own when charts are drawn', async () => {
    const engine = await loadMarkdownEngine()
    const segs = splitSegments(engine, '```echarts\n{"series":[]}\n```\n', true, ['echarts'])
    expect(segs.map(s => s.kind)).toEqual(['chart'])
  })

  it('shows a placeholder for a host block still streaming in, then the component', async () => {
    const wrapper = mount(AssistantMarkdown, { props: { text: 'Look:\n\n```place\n{"name":"Can', streaming: true, blocks: { place: Place } } })
    await settled()
    expect(wrapper.find('[data-slot="assistant-block-pending"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="place"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('Look:')

    await wrapper.setProps({ text: 'Look:\n\n```place\n{"name":"Caney Creek"}\n```\n\nMore' })
    await settled()
    expect(wrapper.find('[data-slot="assistant-block-pending"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="place"]').text()).toBe('Caney Creek')
    expect(wrapper.text()).toContain('More')
    wrapper.unmount()
  })

  it('shows a host block as code when its component throws, and keeps the rest', async () => {
    const wrapper = mount(AssistantMarkdown, { props: { text: 'Before.\n\n```place\nnot json\n```\n\nAfter.', blocks: { place: Place } } })
    await settled()
    expect(wrapper.find('[data-test="place"]').exists()).toBe(false)
    expect(wrapper.find('[data-slot="assistant-block-failed"]').text()).toBe('not json')
    expect(wrapper.text()).toContain('Before.')
    expect(wrapper.text()).toContain('After.')
    // A body that reads again is drawn again.
    await wrapper.setProps({ text: 'Before.\n\n```place\n{"name":"Now"}\n```\n\nAfter.' })
    await settled()
    expect(wrapper.find('[data-test="place"]').text()).toBe('Now')
    wrapper.unmount()
  })

  it('hands a plain click on a link to the host, which may take it over', async () => {
    const wrapper = mount(AssistantMarkdown, { props: { text: 'See [the flat](/map?lake=Lake%20Fork&feature=f1) and `code`.' }, attachTo: document.body })
    await settled()
    const anchor = wrapper.find('a')
    expect(anchor.attributes('href')).toBe('/map?lake=Lake%20Fork&feature=f1')
    expect(anchor.attributes('target')).toBe('_blank')

    await anchor.trigger('click')
    const [href, event] = wrapper.emitted('link')![0] as [string, MouseEvent]
    expect(href).toBe('/map?lake=Lake%20Fork&feature=f1')
    expect(event.defaultPrevented).toBe(false)

    // A click with a modifier key or another button is the browser's.
    await anchor.trigger('click', { ctrlKey: true })
    await anchor.trigger('click', { metaKey: true })
    await anchor.trigger('click', { button: 1 })
    // A click that is not on a link says nothing.
    await wrapper.find('code').trigger('click')
    expect(wrapper.emitted('link')).toHaveLength(1)
    wrapper.unmount()
  })
})
