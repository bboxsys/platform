<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import { bracketMatching, indentOnInput, syntaxHighlighting } from '@codemirror/language'
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search'
import { Compartment, EditorState } from '@codemirror/state'
import { drawSelection, dropCursor, EditorView, keymap, placeholder as placeholderExt } from '@codemirror/view'
import { livePreview as livePreviewExt } from './livePreview'
import { maxLength } from './maxLength'
import {
  clampPosition, editorHighlight, editorTheme, isMarkdown, languageLabel, readOnlyExtension, useLanguage,
} from './setup'

// A Markdown editor (CodeMirror 6): line wrapping, undo history and the
// search panel (Mod-f). Its colors are the app's CSS variables, so it
// follows the light or dark theme without being told. Tab is left to the
// browser so the keyboard can leave the editor.
//
// With livePreview (the default) the Markdown is shown formatted, its
// markup hidden, except on the lines the cursor is on (livePreview.ts);
// without it, the source with its marks coloured. Either way the text is
// the file's bytes. Cmd/Ctrl+click on a link opens it in a new tab; on a
// wiki link it emits navigate-wikilink with the note title it names.
//
// With another language it is the source editor of that language: its
// colors, no live preview and none of Markdown's rules.
const props = withDefaults(defineProps<{
  modelValue: string
  // markdown, or a name @codemirror/language-data knows (yaml, json, go,
  // ...). One it does not know is plain text.
  language?: string
  readonly?: boolean
  placeholder?: string
  // The editor's name for a screen reader; the language's by default.
  label?: string
  livePreview?: boolean
  // Read [[wiki links]] and #tags in Markdown. Off by default: they mean
  // something only in an app whose texts link to each other by title.
  wikiLinks?: boolean
  // The most characters the text may have, counted as String.length does.
  // Input past it is refused (maxLength.ts); a longer value from the app is
  // shown whole.
  maxlength?: number
  // Focus the editor once it is shown.
  autofocus?: boolean
  // The selection the editor starts with.
  selection?: { anchor: number; head?: number }
}>(), {
  language: 'markdown', readonly: false, placeholder: '', label: undefined, livePreview: true, wikiLinks: false,
  maxlength: undefined, autofocus: false, selection: undefined,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  // The text's length, once the editor is there and after each change: what
  // maxlength counts, for a host that shows a counter.
  length: [length: number]
  'navigate-wikilink': [title: string]
}>()

const host = ref<HTMLDivElement | null>(null)
let view: EditorView | null = null
const editable = new Compartment()
const live = new Compartment()
const languageSlot = new Compartment()
const texts = new Compartment()

const language = useLanguage(() => props.language, () => props.wikiLinks)
const liveExt = computed(() => (props.livePreview && isMarkdown(props.language)
  ? livePreviewExt({ wikiLinks: props.wikiLinks, onWikiLink: title => emit('navigate-wikilink', title) })
  : []))
const textsExt = computed(() => [
  placeholderExt(props.placeholder),
  EditorView.contentAttributes.of({ 'aria-label': props.label ?? languageLabel(props.language), 'aria-multiline': 'true' }),
])

function clampedSelection(doc: string) {
  const s = props.selection
  if (!s) return undefined
  return { anchor: clampPosition(s.anchor, doc.length), head: clampPosition(s.head ?? s.anchor, doc.length) }
}

onMounted(() => {
  if (!host.value) return
  view = new EditorView({
    parent: host.value,
    state: EditorState.create({
      doc: props.modelValue,
      selection: clampedSelection(props.modelValue),
      extensions: [
        history(),
        drawSelection(),
        dropCursor(),
        indentOnInput(),
        bracketMatching(),
        highlightSelectionMatches(),
        EditorView.lineWrapping,
        languageSlot.of(language.value),
        syntaxHighlighting(editorHighlight),
        editorTheme,
        keymap.of([...defaultKeymap, ...historyKeymap, ...searchKeymap]),
        editable.of(readOnlyExtension(props.readonly)),
        live.of(liveExt.value),
        texts.of(textsExt.value),
        maxLength(() => props.maxlength),
        EditorView.updateListener.of(u => {
          if (!u.docChanged) return
          emit('update:modelValue', u.state.doc.toString())
          emit('length', u.state.doc.length)
        }),
      ],
    }),
  })
  emit('length', view.state.doc.length)
  if (props.autofocus && !props.readonly) {
    view.focus()
    const sel = view.state.selection.main
    view.dispatch({ effects: EditorView.scrollIntoView(sel.head, { y: 'center' }) })
  }
})

// A value set from outside (a text loaded or reloaded) replaces the text,
// whatever its length (filter: false, see maxLength.ts).
watch(() => props.modelValue, v => {
  if (!view || v === view.state.doc.toString()) return
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: v }, filter: false })
})
watch(() => props.readonly, ro => {
  view?.dispatch({ effects: editable.reconfigure(readOnlyExtension(ro)) })
})
watch([language, liveExt, textsExt], ([lang, preview, text]) => {
  view?.dispatch({ effects: [languageSlot.reconfigure(lang), live.reconfigure(preview), texts.reconfigure(text)] })
})

onBeforeUnmount(() => {
  view?.destroy()
  view = null
})

defineExpose({
  focus: () => view?.focus(),
  // Selects anchor..head (a cursor without head) and focuses the editor.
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
  <div ref="host" class="h-full min-h-0 [&_.cm-editor]:h-full" data-slot="markdown-editor" />
</template>
