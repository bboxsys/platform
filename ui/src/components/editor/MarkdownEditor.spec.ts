// @vitest-environment jsdom
import { undo } from '@codemirror/commands'
import { EditorView } from '@codemirror/view'
import { mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import MarkdownEditor from './MarkdownEditor.vue'

const wrappers: VueWrapper[] = []
afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
})

function show(props: InstanceType<typeof MarkdownEditor>['$props']) {
  const w = mount(MarkdownEditor, { props, attachTo: document.body })
  wrappers.push(w)
  const view = EditorView.findFromDOM(w.element as HTMLElement)!
  const type = (text: string) => view.dispatch(view.state.replaceSelection(text), { userEvent: 'input.type' })
  return { w, view, type }
}

const content = (w: VueWrapper) => w.find('.cm-content')

describe('the text', () => {
  it('is emitted as it is typed, with its length', () => {
    const { w, type } = show({ modelValue: 'ab', selection: { anchor: 2 } })
    expect(w.emitted('length')).toEqual([[2]])
    expect(w.emitted('update:modelValue')).toBeUndefined()
    type('c\n')
    expect(w.emitted('update:modelValue')).toEqual([['abc\n']])
    expect(w.emitted('length')).toEqual([[2], [4]])
  })

  it('is replaced by a value from outside, and undo brings it back', async () => {
    const { w, view } = show({ modelValue: 'one' })
    await w.setProps({ modelValue: 'two' })
    expect(view.state.doc.toString()).toBe('two')
    undo(view)
    expect(view.state.doc.toString()).toBe('one')
  })

  it('is not editable when read-only', async () => {
    const { w, view } = show({ modelValue: 'x', readonly: true, autofocus: true })
    expect(content(w).attributes('contenteditable')).toBe('false')
    expect(view.state.readOnly).toBe(true)
    await w.setProps({ readonly: false })
    expect(content(w).attributes('contenteditable')).toBe('true')
  })
})

describe('focus and selection', () => {
  it('starts where it is told, within the text', () => {
    const { view } = show({ modelValue: 'abc', autofocus: true, selection: { anchor: 1, head: 99 } })
    expect(view.hasFocus).toBe(true)
    expect(view.state.selection.main).toMatchObject({ anchor: 1, head: 3 })
  })

  it('is moved by the exposed focus and select', () => {
    const { w, view } = show({ modelValue: 'abcdef' })
    expect(view.hasFocus).toBe(false)
    const api = w.vm as unknown as { focus: () => void; select: (a: number, h?: number) => void }
    api.focus()
    expect(view.hasFocus).toBe(true)
    api.select(2, 4)
    expect(view.state.selection.main).toMatchObject({ anchor: 2, head: 4 })
    api.select(-5)
    expect(view.state.selection.main).toMatchObject({ anchor: 0, head: 0 })
  })

  it('has a name and a placeholder, which may change', async () => {
    const { w } = show({ modelValue: '', placeholder: 'Write here' })
    expect(content(w).attributes('aria-label')).toBe('Markdown')
    expect(w.find('.cm-placeholder').text()).toBe('Write here')
    await w.setProps({ label: 'Note text', placeholder: 'Or here' })
    expect(content(w).attributes('aria-label')).toBe('Note text')
    expect(w.find('.cm-placeholder').text()).toBe('Or here')
  })
})

describe('wiki links and tags', () => {
  const text = '# Heading\n\n#text and [[Lab network|the lab]]\n'

  it('are text by default', () => {
    const { w } = show({ modelValue: text })
    expect(w.find('.cm-lp-tag').exists()).toBe(false)
    expect(w.find('.cm-lp-wikilink, .cm-lp-link').exists()).toBe(false)
    expect(content(w).text()).toContain('#text and [[Lab network|the lab]]')
    // A heading stays one, its mark hidden.
    expect(w.find('.cm-lp-h1').text()).toBe('Heading')
  })

  it('are read when asked for, and again not', async () => {
    const { w } = show({ modelValue: text, wikiLinks: true })
    expect(w.find('.cm-lp-tag').text()).toBe('#text')
    expect(w.find('.cm-lp-wikilink').text()).toBe('the lab')
    expect(w.find('.cm-lp-wikilink').attributes('title')).toBe('Lab network')
    await w.setProps({ wikiLinks: false })
    expect(w.find('.cm-lp-tag').exists()).toBe(false)
    expect(w.find('.cm-lp-wikilink').exists()).toBe(false)
  })

  const table = '| Note |\n| --- |\n| [[Backups#Restore]] |\n'
  const down = () => new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 0 })

  it('name the note when followed', () => {
    const { w } = show({ modelValue: table, wikiLinks: true, readonly: true })
    w.find('[data-wikilink]').element.dispatchEvent(down())
    expect(w.emitted('navigate-wikilink')).toEqual([['Backups']])
  })

  it('are followed nowhere when they are text', () => {
    const { w } = show({ modelValue: table + '| <span data-wikilink="x">y</span> |\n', readonly: true })
    expect(w.find('[data-wikilink]').exists()).toBe(false)
    for (const td of w.findAll('td')) td.element.dispatchEvent(down())
    expect(w.emitted('navigate-wikilink')).toBeUndefined()
  })
})

describe('live preview', () => {
  it('can be turned off, which shows the source', async () => {
    const { w } = show({ modelValue: '# One\n\n**two**' })
    expect(content(w).text()).not.toContain('#')
    await w.setProps({ livePreview: false })
    expect(w.find('.cm-live').exists()).toBe(false)
    expect(content(w).text()).toContain('# One')
    expect(content(w).text()).toContain('**two**')
  })
})

describe('language', () => {
  const yaml = '# comment\nname: "work"\nitems:\n  - **a**\n'

  it('makes it a source editor with that language\'s colors', async () => {
    const { w } = show({ modelValue: yaml, language: 'yaml' })
    expect(content(w).attributes('aria-label')).toBe('yaml')
    expect(w.find('.cm-live').exists()).toBe(false)
    expect(content(w).text()).toContain('# comment')
    expect(content(w).text()).toContain('- **a**')
    expect(w.find('[class*="cm-lp-"]').exists()).toBe(false)
    // The parser is loaded on first use; its tokens are then spans.
    await vi.waitFor(() => expect(w.findAll('.cm-line')[1]!.findAll('span').map(s => s.text())).toContain('"work"'))
  })

  it('is plain text for a name nobody knows, and matches names whole', async () => {
    const { w } = show({ modelValue: '\\section{x} # y', language: 'text' })
    await new Promise(r => setTimeout(r, 20))
    expect(content(w).text()).toBe('\\section{x} # y')
    expect(w.find('.cm-line span').exists()).toBe(false)
  })

  it('can change', async () => {
    const { w } = show({ modelValue: '# One', language: 'json' })
    expect(content(w).text()).toBe('# One')
    await w.setProps({ language: 'markdown' })
    await nextTick()
    expect(w.find('.cm-lp-h1').text()).toBe('One')
    // The JSON parser, still loading, does not come back over Markdown.
    await new Promise(r => setTimeout(r, 20))
    expect(w.find('.cm-lp-h1').exists()).toBe(true)
  })
})

describe('maxlength', () => {
  it('refuses input past it and follows a change of it', async () => {
    const { w, view, type } = show({ modelValue: 'abc', maxlength: 5, selection: { anchor: 3 } })
    type('defgh')
    expect(view.state.doc.toString()).toBe('abcde')
    expect(w.emitted('update:modelValue')).toEqual([['abcde']])
    await w.setProps({ modelValue: 'abcde', maxlength: 6 })
    type('fgh')
    expect(view.state.doc.toString()).toBe('abcdef')
    expect(w.emitted('length')!.at(-1)).toEqual([6])
  })

  it('shows a longer value from the app whole', async () => {
    const { w, view } = show({ modelValue: '0123456789', maxlength: 5 })
    expect(view.state.doc.length).toBe(10)
    await w.setProps({ modelValue: 'another long one' })
    expect(view.state.doc.toString()).toBe('another long one')
  })
})
