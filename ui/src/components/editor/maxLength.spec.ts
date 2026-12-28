// @vitest-environment jsdom
import { history, undo } from '@codemirror/commands'
import { EditorSelection, EditorState } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { afterEach, describe, expect, it } from 'vitest'
import { maxLength } from './maxLength'

let view: EditorView | null = null
afterEach(() => {
  view?.destroy()
  view = null
})

function editor(doc: string, max: number | undefined, anchor = doc.length, head = anchor): EditorView {
  view = new EditorView({
    state: EditorState.create({ doc, selection: { anchor, head }, extensions: [history(), maxLength(() => max), EditorState.allowMultipleSelections.of(true)] }),
  })
  return view
}

function type(v: EditorView, text: string) {
  v.dispatch(v.state.replaceSelection(text), { userEvent: 'input.type' })
}
const text = (v: EditorView) => v.state.doc.toString()

describe('maxLength', () => {
  it('takes what fits and refuses what does not', () => {
    const v = editor('abc', 5)
    type(v, 'd')
    type(v, 'e')
    type(v, 'f')
    expect(text(v)).toBe('abcde')
  })

  it('cuts a paste to the room there is, the cursor after it', () => {
    const v = editor('ab-yz', 8, 2, 3)
    type(v, '12345678')
    expect(text(v)).toBe('ab1234yz')
    expect(v.state.selection.main.head).toBe(6)
    expect(v.state.selection.main.empty).toBe(true)
  })

  it('lets a full text have its selection replaced, a break counted as one', () => {
    const v = editor('ab\ncd', 5, 2, 3)
    type(v, '-')
    expect(text(v)).toBe('ab-cd')
    type(v, '\n')
    expect(text(v)).toBe('ab-cd')
  })

  it('counts and never halves a character outside the BMP', () => {
    const v = editor('abc', 4)
    type(v, '\u{1D11E}')
    expect(text(v)).toBe('abc')
    const w = editor('abc', 6)
    type(w, 'd\u{1D11E}\u{1D11E}')
    expect(text(w)).toBe('abcd\u{1D11E}')
    expect(text(w)).toHaveLength(6)
  })

  it('lets a text that came too long shrink but not grow', () => {
    const v = editor('abcdefgh', 5)
    type(v, 'x')
    expect(text(v)).toBe('abcdefgh')
    v.dispatch({ changes: { from: 0, to: 1 }, userEvent: 'delete.backward' })
    expect(text(v)).toBe('bcdefgh')
    v.dispatch({ changes: { from: 0, to: 3, insert: 'X' }, userEvent: 'input.type' })
    expect(text(v)).toBe('Xefgh')
  })

  it('refuses a change in several places whole', () => {
    const v = editor('a a a', 7)
    v.dispatch({ changes: [0, 2, 4].map(from => ({ from, to: from + 1, insert: 'long' })), userEvent: 'input.replace.all' })
    expect(text(v)).toBe('a a a')
    v.dispatch({ selection: EditorSelection.create([EditorSelection.cursor(0), EditorSelection.cursor(5)]) })
    type(v, '!')
    expect(text(v)).toBe('!a a a!')
  })

  it('lets undo and the app put back what is longer', () => {
    const v = editor('abcdefgh', 5)
    v.dispatch({ changes: { from: 0, to: 6 }, userEvent: 'delete' })
    expect(text(v)).toBe('gh')
    undo(v)
    expect(text(v)).toBe('abcdefgh')
    v.dispatch({ changes: { from: 0, to: 8, insert: 'from the app' }, filter: false })
    expect(text(v)).toBe('from the app')
  })

  it('does nothing without a limit', () => {
    const v = editor('abc', undefined)
    type(v, 'd'.repeat(1000))
    expect(text(v)).toHaveLength(1003)
  })
})
