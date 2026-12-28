// @vitest-environment jsdom
import { undo } from '@codemirror/commands'
import { EditorView } from '@codemirror/view'
import { mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import MarkdownCompare from './MarkdownCompare.vue'

const wrappers: VueWrapper[] = []
afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function show(props: InstanceType<typeof MarkdownCompare>['$props']) {
  const w = mount(MarkdownCompare, { props, attachTo: document.body })
  wrappers.push(w)
  const views = () => w.findAll('.cm-editor').map(e => EditorView.findFromDOM(e.element as HTMLElement)!)
  const right = () => views().at(-1)!
  const type = (text: string) => right().dispatch(right().state.replaceSelection(text), { userEvent: 'input.type' })
  return { w, views, right, type }
}

const OLD = 'Same line\nThe old line\nLast\n'
const NEW = 'Same line\nThe new line\nLast\n'

describe('side by side', () => {
  it('shows the old text read-only on the left and the new one editable on the right', () => {
    const { w, views } = show({ original: OLD, modelValue: NEW, layout: 'split' })
    expect(w.attributes('data-layout')).toBe('split')
    const [a, b] = views()
    expect(a!.state.doc.toString()).toBe(OLD)
    expect(a!.state.readOnly).toBe(true)
    expect(a!.contentDOM.getAttribute('contenteditable')).toBe('false')
    expect(a!.contentDOM.getAttribute('aria-label')).toBe('Current')
    expect(b!.state.doc.toString()).toBe(NEW)
    expect(b!.contentDOM.getAttribute('contenteditable')).toBe('true')
    expect(b!.contentDOM.getAttribute('aria-label')).toBe('Proposed')
    expect(w.findAll('.cm-merge-a .cm-changedLine')).toHaveLength(1)
    expect(w.find('.cm-merge-b .cm-changedLine').text()).toBe('The new line')
  })

  it('emits the new text and its length', () => {
    const { w, type } = show({ original: OLD, modelValue: NEW, layout: 'split' })
    expect(w.emitted('length')).toEqual([[NEW.length]])
    type('X')
    expect(w.emitted('update:modelValue')).toEqual([['X' + NEW]])
    expect(w.emitted('length')!.at(-1)).toEqual([NEW.length + 1])
  })

  it('follows both texts, the names and readonly', async () => {
    const { w, views } = show({ original: OLD, modelValue: NEW, layout: 'split' })
    await w.setProps({ original: 'a', modelValue: 'b', originalLabel: 'Was', label: 'Is', readonly: true })
    expect(views().map(v => v.state.doc.toString())).toEqual(['a', 'b'])
    expect(views().map(v => v.contentDOM.getAttribute('aria-label'))).toEqual(['Was', 'Is'])
    expect(views()[1]!.state.readOnly).toBe(true)
    expect(w.text()).toContain('Was')
  })

  it('refuses input past maxlength, not a value of the app', async () => {
    const { w, right, type } = show({ original: '', modelValue: 'abcd', maxlength: 5, layout: 'split' })
    type('xyz')
    expect(right().state.doc.toString()).toBe('xabcd')
    await w.setProps({ modelValue: 'a longer one' })
    expect(right().state.doc.toString()).toBe('a longer one')
  })
})

describe('one column', () => {
  it('shows what was removed above what replaces it, with no buttons', () => {
    const { w, views } = show({ original: OLD, modelValue: NEW, layout: 'unified' })
    expect(w.attributes('data-layout')).toBe('unified')
    expect(views()).toHaveLength(1)
    expect(w.find('.cm-deletedChunk').text()).toBe('The old line')
    expect(w.find('.cm-changedLine').text()).toBe('The new line')
    expect(w.find('.cm-deletedChunk button').exists()).toBe(false)
  })

  it('emits the new text alone and follows the old one', async () => {
    const { w, type } = show({ original: OLD, modelValue: NEW, layout: 'unified' })
    type('X')
    expect(w.emitted('update:modelValue')).toEqual([['X' + NEW]])
    await w.setProps({ modelValue: 'X' + NEW, original: 'X' + NEW })
    expect(w.find('.cm-deletedChunk').exists()).toBe(false)
    expect(w.find('.cm-changedLine').exists()).toBe(false)
  })
})

describe('the width of the place', () => {
  // jsdom lays nothing out: the width and its observer are stood in for.
  // CodeMirror observes its own elements, which are left alone.
  function place(start: number) {
    let width = start
    let tell = () => {}
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(() => width)
    vi.stubGlobal('ResizeObserver', class {
      cb: () => void
      constructor(cb: () => void) { this.cb = cb }
      observe(el: Element) { if (el.matches('[data-slot=markdown-compare]')) tell = this.cb }
      disconnect() {}
    })
    return async (to: number) => {
      width = to
      tell()
      await nextTick()
    }
  }

  it('chooses the layout, keeping text, selection, focus and undo', async () => {
    const resize = place(1000)
    const { w, right, type } = show({ original: OLD, modelValue: NEW })
    expect(w.attributes('data-layout')).toBe('split')
    type('Typed ')
    right().dispatch({ selection: { anchor: 2, head: 5 } })
    right().focus()
    await resize(390)
    expect(w.attributes('data-layout')).toBe('unified')
    expect(w.findAll('.cm-editor')).toHaveLength(1)
    expect(right().state.doc.toString()).toBe('Typed ' + NEW)
    expect(right().state.selection.main).toMatchObject({ anchor: 2, head: 5 })
    expect(right().hasFocus).toBe(true)
    undo(right())
    expect(right().state.doc.toString()).toBe(NEW)
    await resize(1000)
    expect(w.findAll('.cm-editor')).toHaveLength(2)
  })

  it('starts as one column on a phone and does not change while hidden', async () => {
    const resize = place(390)
    const { w, right } = show({ original: OLD, modelValue: NEW })
    const first = right()
    await nextTick()
    expect(w.attributes('data-layout')).toBe('unified')
    expect(right()).toBe(first)
    await resize(0)
    expect(w.attributes('data-layout')).toBe('unified')
  })
})

describe('language', () => {
  it('colors both sides as the source, with no live preview', async () => {
    const { w, views } = show({ original: 'a: "1"\n', modelValue: 'a: "2"\n', language: 'yaml', layout: 'split' })
    await vi.waitFor(() => {
      for (const v of views()) expect([...v.contentDOM.querySelectorAll('span')].map(s => s.textContent).join(' ')).toContain('"')
    })
    expect(w.find('.cm-live').exists()).toBe(false)
  })

  it('shows Markdown with its marks', () => {
    const { w } = show({ original: '# One', modelValue: '## One', layout: 'split' })
    expect(w.findAll('.cm-line').map(l => l.text())).toEqual(['# One', '## One'])
  })
})
