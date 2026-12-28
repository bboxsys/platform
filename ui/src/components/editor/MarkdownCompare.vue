<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { defaultKeymap, history, historyField, historyKeymap } from '@codemirror/commands'
import { bracketMatching, indentOnInput, syntaxHighlighting } from '@codemirror/language'
import { getOriginalDoc, MergeView, originalDocChangeEffect, unifiedMergeView } from '@codemirror/merge'
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search'
import { ChangeSet, Compartment, type EditorSelection, type Extension } from '@codemirror/state'
import { drawSelection, dropCursor, EditorView, keymap } from '@codemirror/view'
import { maxLength } from './maxLength'
import { clampPosition, editorHighlight, editorTheme, readOnlyExtension, useLanguage } from './setup'

// An old text and a new one compared (CodeMirror's merge view): the old on
// the left, never editable; the new on the right, editable unless readonly.
// It emits the new text as MarkdownEditor does. Both sides are the source
// with its marks coloured, not the live preview: a change to the markup is
// a change too, and the preview would hide it.
//
// Side by side needs width. In a narrow place (a phone, a drawer) the two
// are one column: the new text, with what was removed shown above the lines
// that replace it. The component measures itself, not the window. Turning a
// phone keeps the text, the selection, the focus and the undo history.
const props = withDefaults(defineProps<{
  // The old text.
  original: string
  // The new one.
  modelValue: string
  language?: string
  readonly?: boolean
  wikiLinks?: boolean
  maxlength?: number
  // What the two sides are called, above them and to a screen reader.
  originalLabel?: string
  label?: string
  // auto: side by side where there is room.
  layout?: 'auto' | 'split' | 'unified'
}>(), {
  language: 'markdown', readonly: false, wikiLinks: false, maxlength: undefined,
  originalLabel: 'Current', label: 'Proposed', layout: 'auto',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  // The new text's length, as MarkdownEditor's.
  length: [length: number]
}>()

// The least width, in CSS pixels, for two readable columns.
const SPLIT_MIN_WIDTH = 640

const root = ref<HTMLDivElement | null>(null)
const host = ref<HTMLDivElement | null>(null)
const width = ref(0)
// A place not laid out yet (a hidden tab) has no width and is no reason to
// choose the narrow form.
const split = computed(() => (props.layout === 'auto' ? width.value === 0 || width.value >= SPLIT_MIN_WIDTH : props.layout === 'split'))

let merge: MergeView | null = null
// The layout that is built, which split may be ahead of.
let built = true
// The editor of the new text, in either layout.
let view: EditorView | null = null
let sizes: ResizeObserver | null = null

const editable = new Compartment()
const languageSlot = new Compartment()
const texts = new Compartment()
const language = useLanguage(() => props.language, () => props.wikiLinks)

const REMOVED = 'var(--status-bad, var(--destructive))'
const ADDED = 'var(--status-good, var(--primary))'
const wash = (color: string, percent: number) => `color-mix(in oklab, ${color} ${percent}%, transparent)`

// The merge view's own colors are fixed values for a light and a dark
// theme; these are the kit's status tokens. Removed text is struck through
// in the unified form too, so that color is not all that tells it apart.
const compareTheme = EditorView.theme({
  '.cm-line': { padding: '0 0.75rem' },
  '.cm-gutters': { backgroundColor: 'transparent', border: 'none' },
  '&.cm-merge-a .cm-changedLine, .cm-deletedChunk': { backgroundColor: wash(REMOVED, 9) },
  '&.cm-merge-b .cm-changedLine': { backgroundColor: wash(ADDED, 11) },
  '&.cm-merge-a .cm-changedText, .cm-deletedChunk .cm-deletedText': { background: wash(REMOVED, 26), borderRadius: '2px' },
  '&.cm-merge-b .cm-changedText': { background: wash(ADDED, 30), borderRadius: '2px' },
  '.cm-deletedChunk': { paddingLeft: '0' },
  '.cm-deletedChunk .cm-deletedLine': { padding: '0 0.75rem' },
  '.cm-deletedChunk .cm-deletedText': { textDecoration: 'line-through' },
  '&.cm-merge-a .cm-changedLineGutter, .cm-deletedLineGutter': { background: REMOVED },
  '&.cm-merge-b .cm-changedLineGutter': { background: ADDED },
})

function labelled(name: string): Extension {
  return EditorView.contentAttributes.of({ 'aria-label': name, 'aria-multiline': 'true' })
}

function shared(): Extension[] {
  return [
    drawSelection(),
    highlightSelectionMatches(),
    EditorView.lineWrapping,
    languageSlot.of(language.value),
    syntaxHighlighting(editorHighlight),
    // First, so that its rules win over the editor's.
    compareTheme,
    editorTheme,
  ]
}

// What a new layout takes over from the one before it.
interface Kept {
  doc: string
  selection?: EditorSelection
  history?: unknown
  focused: boolean
}

function build(kept: Kept) {
  if (!host.value) return
  built = split.value
  const right: Extension[] = [
    history(),
    kept.history ? historyField.init(() => kept.history) : [],
    dropCursor(),
    indentOnInput(),
    bracketMatching(),
    ...shared(),
    keymap.of([...defaultKeymap, ...historyKeymap, ...searchKeymap]),
    editable.of(readOnlyExtension(props.readonly)),
    texts.of(labelled(props.label)),
    maxLength(() => props.maxlength),
    EditorView.updateListener.of(u => {
      if (!u.docChanged) return
      emit('update:modelValue', u.state.doc.toString())
      emit('length', u.state.doc.length)
    }),
  ]
  if (built) {
    merge = new MergeView({
      parent: host.value,
      a: {
        doc: props.original,
        extensions: [...shared(), keymap.of([...defaultKeymap, ...searchKeymap]), readOnlyExtension(true), texts.of(labelled(props.originalLabel))],
      },
      b: { doc: kept.doc, selection: kept.selection, extensions: right },
    })
    view = merge.b
  } else {
    view = new EditorView({
      parent: host.value,
      doc: kept.doc,
      selection: kept.selection,
      extensions: [
        ...right,
        // No accept and reject buttons: the text is edited, and what is
        // approved is the whole of it.
        unifiedMergeView({ original: props.original, mergeControls: false }),
      ],
    })
  }
  if (kept.focused) view.focus()
}

function teardown() {
  if (merge) merge.destroy()
  else view?.destroy()
  merge = null
  view = null
}

onMounted(() => {
  if (root.value) {
    width.value = root.value.clientWidth
    if (typeof ResizeObserver !== 'undefined') {
      sizes = new ResizeObserver(() => {
        // Hidden: keep the layout there was.
        if (root.value?.clientWidth) width.value = root.value.clientWidth
      })
      sizes.observe(root.value)
    }
  }
  build({ doc: props.modelValue, focused: false })
  if (view) emit('length', view.state.doc.length)
})

watch(split, on => {
  if (!view || on === built) return
  const kept: Kept = {
    doc: view.state.doc.toString(),
    selection: view.state.selection,
    history: view.state.field(historyField, false),
    focused: view.hasFocus,
  }
  teardown()
  build(kept)
})

watch(() => props.modelValue, v => {
  if (!view || v === view.state.doc.toString()) return
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: v }, filter: false })
})
watch(() => props.original, v => {
  if (merge) {
    merge.a.dispatch({ changes: { from: 0, to: merge.a.state.doc.length, insert: v } })
    return
  }
  if (!view) return
  const old = getOriginalDoc(view.state)
  const changes = ChangeSet.of({ from: 0, to: old.length, insert: v }, old.length)
  view.dispatch({ effects: originalDocChangeEffect(view.state, changes) })
})
watch(() => props.readonly, ro => {
  view?.dispatch({ effects: editable.reconfigure(readOnlyExtension(ro)) })
})
watch(language, ext => {
  for (const v of [merge?.a, view]) v?.dispatch({ effects: languageSlot.reconfigure(ext) })
})
watch([() => props.originalLabel, () => props.label], ([a, b]) => {
  merge?.a.dispatch({ effects: texts.reconfigure(labelled(a)) })
  view?.dispatch({ effects: texts.reconfigure(labelled(b)) })
})

onBeforeUnmount(() => {
  sizes?.disconnect()
  sizes = null
  teardown()
})

defineExpose({
  focus: () => view?.focus(),
  // Selects anchor..head of the new text and focuses it.
  select: (anchor: number, head?: number) => {
    if (!view) return
    const len = view.state.doc.length
    view.dispatch({
      selection: { anchor: clampPosition(anchor, len), head: clampPosition(head ?? anchor, len) },
      scrollIntoView: true,
    })
    view.focus()
  },
})
</script>

<template>
  <div ref="root" class="flex h-full min-h-0 flex-col" data-slot="markdown-compare" :data-layout="split ? 'split' : 'unified'">
    <div
      class="border-b text-xs font-medium text-muted-foreground"
      :class="split ? 'grid grid-cols-2' : 'flex flex-wrap gap-x-4'"
    >
      <span class="flex items-center gap-1.5 px-3 py-1.5">
        <span class="size-2 rounded-full bg-[var(--status-bad)]" aria-hidden="true" />{{ originalLabel }}
      </span>
      <span class="flex items-center gap-1.5 px-3 py-1.5">
        <span class="size-2 rounded-full bg-[var(--status-good)]" aria-hidden="true" />{{ label }}
      </span>
    </div>
    <div
      ref="host"
      class="min-h-0 flex-1 [&>.cm-editor]:h-full [&_.cm-mergeView]:h-full [&_.cm-mergeViewEditors]:min-h-full [&_.cm-mergeViewEditor+.cm-mergeViewEditor]:border-l"
    />
  </div>
</template>
