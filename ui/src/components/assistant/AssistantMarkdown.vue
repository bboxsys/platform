<script lang="ts">
// Markdown from a model, a note, a document, an event or a report. Splitting
// is done on marked's token stream: every top-level token that is not a chart
// block or a host's block is rendered to HTML in order. With `charts`, a
// fenced code block tagged echarts (see ai.ChartGuidance) becomes an
// AssistantChart; without it, such a block is shown as code. Only the
// assistant's conversation draws charts: elsewhere the text may come from
// anyone who can write a document. With `blocks`, a fenced code block whose
// language tag the host named is drawn by the host's own component
// (AssistantBlocks); the kit knows nothing of what such a block holds.
// The HTML passes through the kit's one sanitizer (lib/sanitize.ts) because
// the text is untrusted: scripts, event handlers, javascript: URLs, style,
// forms and remote images are removed or made inert before v-html sees
// them. marked and DOMPurify are loaded on first use, so an app that never
// renders Markdown does not ship them. Bare addresses of the app's link
// schemes (setAppLinkSchemes) become links as GFM's http addresses do
// (lib/autolink.ts). Exported for the unit tests.
import type { Component } from 'vue'
import type { Token, TokensList } from 'marked'
import { linkAppAddresses } from '../../lib/autolink'
import { sanitizeHTML } from '../../lib/sanitize'

export type Segment =
  | { kind: 'html'; key: number; html: string }
  | { kind: 'chart'; key: number; source: string; closed: boolean }
  | { kind: 'block'; key: number; lang: string; source: string; closed: boolean }

// A host's renderers for fenced code blocks, by language tag in lower case
// ("map": the host's map component). The component is mounted once the
// block is whole, with the props of AssistantBlockProps, and never while
// the block is still streaming in: a placeholder stands there until its
// closing fence arrives. The source is the model's text, untrusted: the
// component reads it as data (JSON.parse, never as HTML or code) and shows
// nothing, or a note, when it cannot. A component that throws while it
// renders is replaced by the block as code. echarts stays the kit's own
// when charts are drawn.
export type AssistantBlocks = Record<string, Component>

// What a host's block component is given.
export interface AssistantBlockProps {
  // The body of the fenced block, without the fences.
  source: string
  // The block's language tag, in lower case.
  lang: string
}

export interface MarkdownEngine {
  marked: typeof import('marked').marked
  purify: typeof import('dompurify').default
}

const CHART_LANG = 'echarts'

let enginePromise: Promise<MarkdownEngine> | null = null

// Loads marked and DOMPurify once.
export function loadMarkdownEngine(): Promise<MarkdownEngine> {
  if (!enginePromise) {
    enginePromise = Promise.all([import('marked'), import('dompurify')]).then(([m, d]) => ({ marked: m.marked, purify: d.default }))
  }
  return enginePromise
}

export function renderMarkdown(engine: MarkdownEngine, tokens: Token[], links: TokensList['links']): string {
  const list = Object.assign([] as Token[], { links }) as TokensList
  list.push(...linkAppAddresses(tokens))
  const html = engine.marked.parser(list, { gfm: true, breaks: false, async: false }) as string
  return sanitizeHTML(engine.purify, html)
}

// Whether a code token's raw text ends with its closing fence: an
// unterminated fence (text still streaming in) lexes as a code token
// without one.
function fenceClosed(raw: string): boolean {
  return /\n[ \t]*(`{3,}|~{3,})[ \t]*\n?$/.test(raw)
}

// charts: whether an echarts block becomes a chart segment (else it stays
// a code block of the HTML). blocks: the language tags, in lower case, whose
// fenced blocks become block segments for a host's component.
export function splitSegments(engine: MarkdownEngine, text: string, charts = false, blocks: readonly string[] = []): Segment[] {
  const tokens = engine.marked.lexer(text, { gfm: true })
  const out: Segment[] = []
  let pending: Token[] = []
  let key = 0
  const flush = () => {
    if (pending.length === 0) return
    out.push({ kind: 'html', key: key++, html: renderMarkdown(engine, pending, tokens.links) })
    pending = []
  }
  for (const t of tokens) {
    if (t.type === 'code') {
      // The tag is the first word of the fence's info string.
      const lang = ((t.lang ?? '').trim().split(/\s+/)[0] ?? '').toLowerCase()
      if (charts && lang === CHART_LANG) {
        flush()
        out.push({ kind: 'chart', key: key++, source: t.text, closed: fenceClosed(t.raw) })
        continue
      }
      if (lang && blocks.includes(lang)) {
        flush()
        out.push({ kind: 'block', key: key++, lang, source: t.text, closed: fenceClosed(t.raw) })
        continue
      }
    }
    pending.push(t)
  }
  flush()
  return out
}
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import AssistantBlock from './AssistantBlock.vue'
import AssistantChart from './AssistantChart.vue'

const props = defineProps<{
  text: string
  // The text is still arriving: an unfinished chart block shows a
  // placeholder instead of a parse error.
  streaming?: boolean
  // Draw echarts blocks as charts. Off by default: only the assistant's
  // conversation sets it.
  charts?: boolean
  // The host's components for fenced blocks of its own languages.
  blocks?: AssistantBlocks
}>()

const emit = defineEmits<{
  // A plain click on a link of the text, before the browser follows it. A
  // host that takes the link over (an address of its own app, for its
  // router) calls event.preventDefault(); left alone, the link opens in a
  // new tab as the sanitizer set it up. href is the address as written.
  link: [href: string, event: MouseEvent]
}>()

// The host's language tags, in lower case; a text that changes when they do.
const blockLangs = computed(() => Object.keys(props.blocks ?? {}).map(k => k.toLowerCase()).sort())
function blockOf(lang: string): Component | undefined {
  const blocks = props.blocks ?? {}
  return blocks[lang] ?? Object.entries(blocks).find(([k]) => k.toLowerCase() === lang)?.[1]
}

// Clicks on the rendered text are heard here, on the element that holds
// it: v-html has no listeners of its own. A click with a modifier key or
// another button is the browser's (a new tab, a new window).
function onClick(event: MouseEvent) {
  if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  const target = event.target as Element | null
  const anchor = target?.closest?.('a[href]')
  // A link inside a host's block is the host's own.
  if (!anchor || !anchor.closest('.prose')) return
  const href = anchor.getAttribute('href')
  if (href) emit('link', href, event)
}

// The rendered segments; until the engine has loaded (the first render
// only) the raw text is shown so nothing flashes empty.
const segments = ref<Segment[] | null>(null)
let engine: MarkdownEngine | null = null
let gone = false

function render(text: string) {
  if (!engine) return
  segments.value = splitSegments(engine, text, props.charts, blockLangs.value)
}

watch([() => props.text, () => props.charts, () => blockLangs.value.join(' ')], ([text]) => {
  if (engine) {
    render(text)
    return
  }
  loadMarkdownEngine().then(e => {
    if (gone) return
    engine = e
    render(props.text)
  }).catch(() => { segments.value = null })
}, { immediate: true })

onBeforeUnmount(() => { gone = true })
</script>

<template>
  <div class="assistant-markdown" data-slot="assistant-markdown" @click="onClick">
    <div v-if="segments === null" class="whitespace-pre-wrap">{{ text }}</div>
    <template v-for="seg in segments ?? []" v-else :key="seg.key">
      <div v-if="seg.kind === 'html'" class="prose" v-html="seg.html" />
      <div
        v-else-if="!seg.closed && streaming" class="my-2 rounded-md border border-dashed px-3 py-6 text-center text-xs text-muted-foreground"
        data-slot="assistant-block-pending"
      >{{ seg.kind === 'chart' ? 'Drawing chart...' : 'Drawing...' }}</div>
      <AssistantChart v-else-if="seg.kind === 'chart'" :source="seg.source" />
      <AssistantBlock v-else :is="blockOf(seg.lang)" :source="seg.source" :lang="seg.lang" />
    </template>
  </div>
</template>

<style scoped>
/* Markdown from the model, styled against the shared tokens. Tailwind's
   preflight resets every element, so the prose rules restore the few
   things a reply needs: spacing, lists, code, tables, and quotes. */
.prose :deep(> :first-child) { margin-top: 0; }
.prose :deep(> :last-child) { margin-bottom: 0; }
.prose :deep(p) { margin: 0.5rem 0; line-height: 1.55; }
.prose :deep(h1), .prose :deep(h2), .prose :deep(h3), .prose :deep(h4) {
  margin: 0.9rem 0 0.4rem;
  font-weight: 600;
  line-height: 1.3;
}
.prose :deep(h1) { font-size: 1.15em; }
.prose :deep(h2) { font-size: 1.08em; }
.prose :deep(h3), .prose :deep(h4) { font-size: 1em; }
.prose :deep(ul), .prose :deep(ol) { margin: 0.4rem 0; padding-left: 1.4rem; }
.prose :deep(ul) { list-style: disc; }
.prose :deep(ol) { list-style: decimal; }
.prose :deep(li) { margin: 0.15rem 0; }
.prose :deep(li > p) { margin: 0.15rem 0; }
.prose :deep(a) { color: var(--primary); text-decoration: underline; text-underline-offset: 2px; }
.prose :deep(strong) { font-weight: 600; }
.prose :deep(code) {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.875em;
  background: var(--muted);
  border-radius: 4px;
  padding: 0.1em 0.35em;
}
.prose :deep(pre) {
  margin: 0.6rem 0;
  padding: 0.6rem 0.75rem;
  background: var(--muted);
  border-radius: 6px;
  overflow-x: auto;
  font-size: 0.8rem;
  line-height: 1.45;
}
.prose :deep(pre code) { background: none; padding: 0; font-size: inherit; }
.prose :deep(blockquote) {
  margin: 0.6rem 0;
  padding-left: 0.75rem;
  border-left: 3px solid var(--border);
  color: var(--muted-foreground);
}
.prose :deep(hr) { margin: 0.8rem 0; border: 0; border-top: 1px solid var(--border); }
.prose :deep(table) { margin: 0.6rem 0; border-collapse: collapse; font-size: 0.85em; width: 100%; }
.prose :deep(th), .prose :deep(td) { padding: 0.3rem 0.6rem; border: 1px solid var(--border); text-align: left; vertical-align: top; }
.prose :deep(th) { background: var(--muted); font-weight: 600; }
.prose :deep(td.right), .prose :deep(th[align='right']), .prose :deep(td[align='right']) { text-align: right; font-variant-numeric: tabular-nums; }
.prose :deep(img) { max-width: 100%; border-radius: 6px; }
</style>
