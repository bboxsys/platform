import { type Ref, shallowRef, watch } from 'vue'
import { markdown, markdownLanguage } from '@codemirror/lang-markdown'
import { HighlightStyle, LanguageDescription } from '@codemirror/language'
import { languages } from '@codemirror/language-data'
import { EditorState, type Extension } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { tags as t } from '@lezer/highlight'
import { codeTagStyles } from './codeHighlight'
import { NotesSyntax, PlainBrackets } from './markdownSyntax'

// What the editor (MarkdownEditor.vue) and the comparison
// (MarkdownCompare.vue) share: the look, the colors and the language.

// The colors are the app's CSS variables, so an editor follows the light or
// dark theme without being told.
export const editorTheme = EditorView.theme({
  '&': {
    height: '100%',
    color: 'var(--foreground)',
    backgroundColor: 'transparent',
    fontSize: '0.875rem',
  },
  '&.cm-focused': { outline: 'none' },
  '.cm-scroller': {
    fontFamily: 'var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)',
    lineHeight: '1.6',
  },
  '.cm-content': { padding: '1rem 0', caretColor: 'var(--foreground)' },
  '.cm-line': { padding: '0 1.5rem' },
  '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--foreground)' },
  '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, ::selection': {
    backgroundColor: 'color-mix(in oklab, var(--primary) 22%, transparent)',
  },
  '.cm-selectionMatch': { backgroundColor: 'color-mix(in oklab, var(--primary) 12%, transparent)' },
  '.cm-placeholder': { color: 'var(--muted-foreground)' },
  '.cm-panels': { backgroundColor: 'var(--muted)', color: 'var(--foreground)' },
  '.cm-panels.cm-panels-bottom': { borderTop: '1px solid var(--border)' },
  '.cm-panel.cm-search': { fontFamily: 'var(--font-sans, inherit)', fontSize: '0.8rem', padding: '0.4rem 0.75rem' },
  '.cm-panel.cm-search input, .cm-panel.cm-search button': {
    backgroundColor: 'var(--background)', color: 'var(--foreground)', border: '1px solid var(--border)',
    borderRadius: '0.375rem', padding: '0.1rem 0.4rem', backgroundImage: 'none',
  },
  '.cm-searchMatch': { backgroundColor: 'color-mix(in oklab, var(--chart-3, var(--primary)) 30%, transparent)' },
  '.cm-searchMatch.cm-searchMatch-selected': { backgroundColor: 'color-mix(in oklab, var(--primary) 40%, transparent)' },
  '.cm-matchingBracket': { backgroundColor: 'var(--muted)', outline: 'none' },
})

// Markdown's marks, in the app's colors: structure in the foreground, the
// marks themselves muted, links in the brand.
export const editorHighlight = HighlightStyle.define([
  { tag: t.heading1, fontWeight: '700', fontSize: '1.25em' },
  { tag: t.heading2, fontWeight: '700', fontSize: '1.12em' },
  { tag: [t.heading3, t.heading4, t.heading5, t.heading6], fontWeight: '600' },
  { tag: t.strong, fontWeight: '700' },
  { tag: t.emphasis, fontStyle: 'italic' },
  { tag: t.strikethrough, textDecoration: 'line-through' },
  { tag: [t.link, t.url], color: 'var(--primary)' },
  { tag: [t.processingInstruction, t.meta, t.contentSeparator], color: 'var(--muted-foreground)' },
  { tag: t.quote, color: 'var(--muted-foreground)', fontStyle: 'italic' },
  { tag: t.monospace, color: 'var(--foreground)' },
  { tag: t.labelName, color: 'var(--primary)' },
  // Code in a fenced block, in its language (languageExtension below), in the
  // colors the view shares (codeHighlight.ts).
  ...codeTagStyles,
])

export function readOnlyExtension(ro: boolean): Extension {
  return [EditorView.editable.of(!ro), EditorState.readOnly.of(ro)]
}

export function isMarkdown(language: string): boolean {
  return language.trim().toLowerCase() === 'markdown'
}

// The language named, for the whole document. Markdown is at hand; any
// other is a name or an alias of @codemirror/language-data, whose parser is
// loaded on first use. The name is matched whole, unlike a fence's info
// string: the app writes it, and a loose match would read "text" as LaTeX.
// A name not known, or a parser that fails to load, is plain text.
export function languageExtension(language: string, wikiLinks: boolean): Extension | Promise<Extension> {
  if (isMarkdown(language)) {
    return markdown({
      base: markdownLanguage,
      extensions: [wikiLinks ? NotesSyntax : PlainBrackets],
      // A fence's language (```go, ```yaml, ...) is loaded when a block
      // names it, each in a chunk of its own.
      codeLanguages: languages,
    })
  }
  const desc = LanguageDescription.matchLanguageName(languages, language.trim(), false)
  if (!desc) return []
  return desc.support ?? desc.load().catch(() => [])
}

// The extension of the language a component's props name. While a parser
// loads it is plain text; a language that arrives after another was asked
// for is dropped.
export function useLanguage(language: () => string, wikiLinks: () => boolean): Readonly<Ref<Extension>> {
  const extension = shallowRef<Extension>([])
  let run = 0
  watch([language, wikiLinks], ([name, links]) => {
    const mine = ++run
    const found = languageExtension(name, links)
    if (!(found instanceof Promise)) {
      extension.value = found
      return
    }
    extension.value = []
    void found.then(e => { if (mine === run) extension.value = e })
  }, { immediate: true })
  return extension
}

// The name an editor has for a screen reader when the app gives none.
export function languageLabel(language: string): string {
  return isMarkdown(language) ? 'Markdown' : language.trim() || 'Text'
}

// A position within a text of length len.
export function clampPosition(pos: number, len: number): number {
  return Math.max(0, Math.min(pos, len))
}
