import { EditorState, type Extension, type Text, Transaction, type TransactionSpec } from '@codemirror/state'

// The text cut to at most room UTF-16 units, never between the two halves
// of a character outside the BMP.
function cut(text: Text, room: number): Text {
  if (text.length <= room) return text
  const last = room > 0 ? text.sliceString(room - 1, room).charCodeAt(0) : 0
  return text.slice(0, last >= 0xd800 && last <= 0xdbff ? room - 1 : room)
}

// Refuses input past max characters, as a textarea's maxlength does: the
// text is counted as String.length counts it (UTF-16 units, a line break as
// one), and what is typed, pasted or dropped is cut to what still fits. max
// is asked for at each change; undefined is no limit.
//
// Two rules a textarea has no need of. A change in several places at once
// (replace all, several cursors) that does not fit is refused whole, since
// a part of it would be neither the old text nor the one asked for. And a
// text that is already too long, because the app gave it, can be edited as
// long as it does not grow.
//
// The app's own changes (a value set from outside) are dispatched with
// filter: false and pass, as setting a textarea's value does; so do undo
// and redo, which CodeMirror dispatches the same way.
export function maxLength(max: () => number | undefined): Extension {
  return EditorState.transactionFilter.of((tr): Transaction | TransactionSpec | readonly TransactionSpec[] => {
    const limit = max()
    if (limit === undefined || !tr.docChanged) return tr
    const before = tr.startState.doc.length
    if (tr.newDoc.length <= limit || tr.newDoc.length <= before) return tr

    const changes: { from: number; to: number; insert: Text }[] = []
    tr.changes.iterChanges((from, to, _fromB, _toB, insert) => { changes.push({ from, to, insert }) })
    const only = changes[0]
    if (!only || changes.length > 1) return []
    const insert = cut(only.insert, Math.max(0, limit - (before - (only.to - only.from))))
    // Nothing fits: the selection it would have replaced stays too.
    if (!insert.length) return []
    return {
      changes: { ...only, insert },
      // The cursor stands after what was taken; a change that set no
      // selection moves none.
      selection: tr.selection && { anchor: only.from + insert.length },
      scrollIntoView: tr.scrollIntoView,
      userEvent: tr.annotation(Transaction.userEvent),
    }
  })
}
