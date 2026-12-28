// @vitest-environment jsdom
import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import MarkdownView from './MarkdownView.vue'

const REMOTE = 'https://elsewhere.example.com'

async function show(text: string) {
  const w = mount(MarkdownView, { props: { text }, attachTo: document.body })
  await vi.waitFor(() => expect(w.find('.prose').exists()).toBe(true))
  return w
}

describe('MarkdownView', () => {
  it('colors a fence by its language and leaves an unknown one plain', async () => {
    const w = await show('```yaml\nname: "work" # why\n```\n\n```nosuch\nname: "work"\n```\n')
    const [yaml, unknown] = w.findAll('pre > code')
    await vi.waitFor(() => expect(yaml!.findAll('span').length).toBeGreaterThan(1))
    expect(yaml!.text()).toBe('name: "work" # why')
    const comment = yaml!.findAll('span').find(s => s.text() === '# why')!
    expect((comment.element as HTMLElement).style.fontStyle).toBe('italic')
    expect(unknown!.find('span').exists()).toBe(false)
    w.unmount()
  })

  it('writes code as text, never as markup', async () => {
    const w = await show('```html\n<img src="/x.png" onerror="window.mark=1">\n```\n')
    await vi.waitFor(() => expect(w.findAll('pre span').length).toBeGreaterThan(1))
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('pre').text()).toBe('<img src="/x.png" onerror="window.mark=1">')
    w.unmount()
  })

  it('fetches nothing from another host and keeps no class of the app', async () => {
    const w = await show(`![p](${REMOTE}/p.png)\n\n<div class="fixed inset-0" style="color:red">x</div>\n`)
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('a').attributes('href')).toBe(`${REMOTE}/p.png`)
    expect(w.find('.fixed, .prose [style]').exists()).toBe(false)
    w.unmount()
  })

  it('reports a click on a link', async () => {
    const w = await show('[there](/there)')
    w.element.addEventListener('click', (e: Event) => e.preventDefault())
    await w.find('a').trigger('click')
    expect(w.emitted('link')?.[0]?.[0]).toBe('/there')
    w.unmount()
  })
})
