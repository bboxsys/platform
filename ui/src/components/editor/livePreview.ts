import { syntaxTree } from '@codemirror/language'
import { type EditorState, type Extension, type Range, StateEffect, StateField } from '@codemirror/state'
import {
  Decoration, type DecorationSet, EditorView, ViewPlugin, type ViewUpdate, WidgetType,
} from '@codemirror/view'
import type { SyntaxNode, SyntaxNodeRef } from '@lezer/common'
import DOMPurify from 'dompurify'
import { marked } from 'marked'
import { sanitizeHTML } from '../../lib/sanitize'
import { darkTheme, isMermaid, renderMermaid } from './mermaid'
import { wikiTitle } from './wikiTitle'

// Live preview for the Markdown editor, as Obsidian and Typora do it: the
// text stays the file's bytes and only its look changes. Markup is hidden
// and the text it marks is styled with decorations; a horizontal rule, a
// list marker, a task box and a table are drawn by widgets. Nothing is
// ever written back, so a text's diff is only what was typed.
//
// The lines the selection touches show their Markdown as written, so
// editing is predictable; every other line shows it formatted. An editor
// without focus (or a read-only one) shows every line formatted.
//
// Inline marks and line styles are computed for the visible part of the
// document only, from the syntax tree. Tables, the fence lines of a code
// block and a Mermaid block's lines are replaced by widgets, which only a
// state field may do; they are found by walking the tree's block
// containers, never the inline content. A ```mermaid block is drawn as
// its diagram (mermaid.ts).

export interface LivePreviewOptions {
  // Whether [[wiki links]] mean something in this app. The editor's parser
  // is given NotesSyntax by the same setting; this one is for the cells of
  // a table, which that parser does not read. Off, [[x]] is text.
  wikiLinks?: boolean
  // A wiki link followed: Cmd/Ctrl+click, or a click in a read-only editor.
  onWikiLink?: (title: string) => void
}

const setFocus = StateEffect.define<boolean>()
const focused = StateField.define<boolean>({
  create: () => false,
  update(v, tr) {
    for (const e of tr.effects) if (e.is(setFocus)) v = e.value
    return v
  },
})

// The ranges, from the start of the first line to the end of the last,
// that the selection touches; none without focus.
function activeRanges(state: EditorState): { from: number; to: number }[] {
  if (state.readOnly || !state.field(focused, false)) return []
  return state.selection.ranges.map(r => ({ from: state.doc.lineAt(r.from).from, to: state.doc.lineAt(r.to).to }))
}
function touches(active: { from: number; to: number }[], from: number, to: number): boolean {
  return active.some(a => from <= a.to && to >= a.from)
}

// --- widgets ---

class BulletWidget extends WidgetType {
  readonly text: string
  readonly ordered: boolean
  readonly width: number
  constructor(text: string, ordered: boolean, width: number) {
    super()
    this.text = text
    this.ordered = ordered
    this.width = width
  }
  eq(o: BulletWidget) { return o.text === this.text && o.ordered === this.ordered && o.width === this.width }
  toDOM() {
    const s = document.createElement('span')
    s.className = this.ordered ? 'cm-lp-bullet cm-lp-bullet-ordered' : 'cm-lp-bullet'
    s.style.width = `${this.width}em`
    s.textContent = this.ordered ? this.text : '•'
    return s
  }
}

class TaskWidget extends WidgetType {
  readonly checked: boolean
  readonly width: number
  readonly editable: boolean
  constructor(checked: boolean, width: number, editable: boolean) {
    super()
    this.checked = checked
    this.width = width
    this.editable = editable
  }
  eq(o: TaskWidget) { return o.checked === this.checked && o.width === this.width && o.editable === this.editable }
  toDOM(view: EditorView) {
    const s = document.createElement('span')
    s.className = 'cm-lp-bullet'
    s.style.width = `${this.width}em`
    const box = document.createElement('input')
    box.type = 'checkbox'
    box.className = 'cm-lp-task'
    box.checked = this.checked
    box.disabled = !this.editable
    box.setAttribute('aria-label', this.checked ? 'Done' : 'Not done')
    box.addEventListener('mousedown', e => e.preventDefault())
    box.addEventListener('click', e => {
      e.preventDefault()
      // The marker is [ ] or [x] at the end of what this widget replaces;
      // only its middle character changes.
      const line = view.state.doc.lineAt(view.posAtDOM(s))
      const m = /\[[ xX]\]/.exec(line.text)
      if (!m) return
      const at = line.from + m.index + 1
      view.dispatch({ changes: { from: at, to: at + 1, insert: this.checked ? ' ' : 'x' } })
    })
    s.appendChild(box)
    return s
  }
  ignoreEvent() { return true }
}

class RuleWidget extends WidgetType {
  eq() { return true }
  toDOM() {
    const s = document.createElement('span')
    s.className = 'cm-lp-hr'
    return s
  }
}
const ruleWidget = new RuleWidget()

// A click on a widget that stands for Markdown puts the cursor at pos,
// which shows that Markdown for editing. A read-only editor does nothing.
function revealAt(view: EditorView, e: MouseEvent, pos: number) {
  if (e.button !== 0 || view.state.readOnly) return
  e.preventDefault()
  view.dispatch({ selection: { anchor: Math.min(pos, view.state.doc.length) }, scrollIntoView: true })
  view.focus()
}

// A fenced block's opening or closing fence line: the top of the code box,
// with the block's language and a button that copies its code, or its
// bottom.
class FenceWidget extends WidgetType {
  readonly edge: 'top' | 'bottom'
  readonly lang: string
  readonly code: string
  constructor(edge: 'top' | 'bottom', lang: string, code = '') {
    super()
    this.edge = edge
    this.lang = lang
    this.code = code
  }
  eq(o: FenceWidget) { return o.edge === this.edge && o.lang === this.lang && o.code === this.code }
  get estimatedHeight() { return this.edge === 'top' ? 34 : 8 }
  toDOM(view: EditorView) {
    const d = document.createElement('div')
    d.className = `cm-lp-fence cm-lp-fence-${this.edge}`
    if (this.edge === 'top') {
      const label = document.createElement('span')
      label.className = 'cm-lp-fence-lang'
      label.textContent = this.lang
      d.appendChild(label)
      d.appendChild(copyButton(this.code))
    }
    d.addEventListener('mousedown', e => {
      if ((e.target as Element).closest('button')) return
      revealAt(view, e, view.posAtDOM(d))
    })
    return d
  }
  ignoreEvent() { return true }
}

const COPY_RESET_MS = 1600
const SVG_NS = 'http://www.w3.org/2000/svg'

// Icons of the copy button, lucide's copy, check and x, built as elements:
// no markup is parsed.
type IconPart = ['path', { d: string }] | ['rect', Record<'x' | 'y' | 'width' | 'height' | 'rx', string>]
const ICONS: Record<'copy' | 'done' | 'failed', IconPart[]> = {
  copy: [
    ['rect', { x: '8', y: '8', width: '14', height: '14', rx: '2' }],
    ['path', { d: 'M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2' }],
  ],
  done: [['path', { d: 'M20 6 9 17l-5-5' }]],
  failed: [['path', { d: 'M18 6 6 18' }], ['path', { d: 'm6 6 12 12' }]],
}

function icon(name: keyof typeof ICONS): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  for (const [k, v] of Object.entries({
    viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': '2',
    'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true',
  })) svg.setAttribute(k, v)
  for (const [tagName, attrs] of ICONS[name]) {
    const el = document.createElementNS(SVG_NS, tagName)
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
    svg.appendChild(el)
  }
  return svg
}

// The button that puts a code block's text on the clipboard; its icon
// turns to a check (or a cross) for a moment.
function copyButton(code: string): HTMLButtonElement {
  const b = document.createElement('button')
  b.type = 'button'
  b.className = 'cm-lp-copy'
  let timer: ReturnType<typeof setTimeout> | undefined
  const show = (state: 'copy' | 'done' | 'failed') => {
    const label = { copy: 'Copy code', done: 'Copied', failed: 'Copy failed' }[state]
    b.replaceChildren(icon(state))
    b.dataset.state = state
    b.title = label
    b.setAttribute('aria-label', label)
    if (state === 'copy') return
    clearTimeout(timer)
    timer = setTimeout(() => show('copy'), COPY_RESET_MS)
  }
  show('copy')
  // The mousedown would move the editor's selection; the click copies.
  b.addEventListener('mousedown', e => e.preventDefault())
  b.addEventListener('click', e => {
    e.preventDefault()
    e.stopPropagation()
    if (!navigator.clipboard) {
      show('failed')
      return
    }
    navigator.clipboard.writeText(code).then(() => show('done'), () => show('failed'))
  })
  return b
}

// A ```mermaid block, drawn as its diagram (mermaid.ts). One that
// Mermaid cannot draw shows its source.
class MermaidWidget extends WidgetType {
  readonly source: string
  readonly dark: boolean
  constructor(source: string, dark: boolean) {
    super()
    this.source = source
    this.dark = dark
  }
  eq(o: MermaidWidget) { return o.source === this.source && o.dark === this.dark }
  get estimatedHeight() { return 240 }
  toDOM(view: EditorView) {
    const wrap = document.createElement('div')
    wrap.className = 'cm-lp-mermaid'
    wrap.setAttribute('aria-busy', 'true')
    renderMermaid(this.source, this.dark).then(url => {
      const img = document.createElement('img')
      img.alt = 'Mermaid diagram'
      img.src = url
      img.addEventListener('load', () => view.requestMeasure())
      wrap.replaceChildren(img)
    }, () => {
      const pre = document.createElement('pre')
      pre.className = 'cm-lp-mermaid-source'
      pre.textContent = this.source
      pre.title = 'This diagram could not be drawn'
      wrap.replaceChildren(pre)
      view.requestMeasure()
    }).finally(() => wrap.removeAttribute('aria-busy'))
    wrap.addEventListener('mousedown', e => revealAt(view, e, view.posAtDOM(wrap)))
    return wrap
  }
  ignoreEvent() { return true }
}

// A fenced block's parts: its first line, its closing fence line when it
// has one, its language and the code between.
interface Fence {
  first: { from: number; to: number; number: number }
  closing: { from: number; to: number; number: number } | null
  lang: string
  code: string
}

function fenceOf(state: EditorState, node: SyntaxNode): Fence {
  const doc = state.doc
  const first = doc.lineAt(node.from)
  const info = node.getChild('CodeInfo')
  const lang = info ? state.sliceDoc(info.from, info.to).trim().split(/\s+/)[0] ?? '' : ''
  const marks = node.getChildren('CodeMark')
  const close = marks.length > 1 ? marks[marks.length - 1]! : null
  const last = doc.lineAt(node.to)
  const closing = close && last.number > first.number && close.from >= last.from ? last : null
  const codeFrom = Math.min(first.to + 1, doc.length)
  const codeTo = closing ? Math.max(codeFrom, closing.from - 1) : last.to
  return { first, closing, lang, code: state.sliceDoc(codeFrom, codeTo) }
}

type Align = '' | 'left' | 'center' | 'right'

interface TableModel {
  source: string
  header: string[]
  aligns: Align[]
  rows: string[][]
  // Each row's offset from the table's start: the header, then the rows.
  offsets: number[]
}

// A row's cells: split on pipes that are not escaped, without the outer
// pipes. GFM splits on pipes inside code spans too, so does this.
function splitRow(text: string): string[] {
  let s = text.trim()
  if (s.startsWith('|')) s = s.slice(1)
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1)
  const out: string[] = []
  let cur = ''
  for (let i = 0; i < s.length; i++) {
    const c = s[i]!
    if (c === '\\' && s[i + 1] === '|') {
      cur += '|'
      i++
    } else if (c === '|') {
      out.push(cur.trim())
      cur = ''
    } else {
      cur += c
    }
  }
  out.push(cur.trim())
  return out
}

function escapeHTML(s: string): string {
  return s.replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]!)
}

// A cell's inline Markdown as HTML: wiki links, where the app has them,
// become spans the click handler knows; the rest goes through marked and
// the kit's sanitizer (lib/sanitize.ts): nothing in a cell fetches from
// another host. A cell keeps no class but cm-lp-wikilink
// on its wiki-link spans: the kit's allow-list (cm-lp-*, language-*, hljs)
// would let a text take the editor's styles or pass for a wiki link.
export function cellHTML(text: string, wikiLinks = false): string {
  const withLinks = !wikiLinks ? text : text.replace(/!?\[\[([^\]|\n]+)(?:\|([^\]\n]*))?\]\]/g, (_m, target: string, label?: string) =>
    `<span data-wikilink="${escapeHTML(wikiTitle(target))}">${escapeHTML((label || target).trim())}</span>`)
  const html = marked.parseInline(withLinks, { gfm: true, async: false }) as string
  // A template's content is inert: parsing it fetches nothing.
  const tpl = document.createElement('template')
  tpl.innerHTML = sanitizeHTML(DOMPurify, html)
  for (const el of Array.from(tpl.content.querySelectorAll('[class]'))) el.removeAttribute('class')
  // A data-wikilink the text wrote itself names a link only where there
  // are wiki links.
  for (const el of Array.from(tpl.content.querySelectorAll('[data-wikilink]'))) {
    if (!wikiLinks) el.removeAttribute('data-wikilink')
    else if (el.matches('span')) el.className = 'cm-lp-wikilink'
  }
  return tpl.innerHTML
}

class TableWidget extends WidgetType {
  readonly model: TableModel
  readonly options: LivePreviewOptions
  constructor(model: TableModel, options: LivePreviewOptions) {
    super()
    this.model = model
    this.options = options
  }
  eq(o: TableWidget) { return o.model.source === this.model.source && o.options === this.options }
  get estimatedHeight() { return (this.model.rows.length + 1) * 34 + 16 }
  toDOM(view: EditorView) {
    const wrap = document.createElement('div')
    wrap.className = 'cm-lp-table-wrap'
    const table = document.createElement('table')
    table.className = 'cm-lp-table'
    const head = table.createTHead().insertRow()
    head.dataset.row = '0'
    const cols = Math.max(this.model.header.length, ...this.model.rows.map(r => r.length))
    for (let i = 0; i < cols; i++) {
      const th = document.createElement('th')
      th.innerHTML = cellHTML(this.model.header[i] ?? '', this.options.wikiLinks)
      if (this.model.aligns[i]) th.style.textAlign = this.model.aligns[i]!
      head.appendChild(th)
    }
    const body = table.createTBody()
    this.model.rows.forEach((r, ri) => {
      const tr = body.insertRow()
      tr.dataset.row = String(ri + 1)
      for (let i = 0; i < cols; i++) {
        const td = tr.insertCell()
        td.innerHTML = cellHTML(r[i] ?? '', this.options.wikiLinks)
        if (this.model.aligns[i]) td.style.textAlign = this.model.aligns[i]!
      }
    })
    wrap.appendChild(table)
    // A link in a cell is opened by the mousedown below, or not at all:
    // the click that follows never navigates the app's own tab. Only
    // the main button follows a link: a middle click is left to the
    // browser, which opens the anchor in a new tab once, and a right click
    // shows its menu and opens nothing.
    wrap.addEventListener('click', e => {
      if ((e.target as Element).closest('a')) e.preventDefault()
    })
    wrap.addEventListener('mousedown', e => {
      if (e.button !== 0) return
      const target = e.target as HTMLElement
      const follow = e.metaKey || e.ctrlKey || view.state.readOnly
      const anchor = target.closest('a')
      const wiki = target.closest<HTMLElement>('[data-wikilink]')
      if (follow && anchor?.getAttribute('href')) {
        e.preventDefault()
        openURL(anchor.getAttribute('href') ?? '')
        return
      }
      if (follow && wiki?.dataset.wikilink) {
        e.preventDefault()
        this.options.onWikiLink?.(wiki.dataset.wikilink)
        return
      }
      if (view.state.readOnly) return
      // A click puts the cursor at the start of the row clicked, which
      // shows the table's Markdown for editing.
      e.preventDefault()
      const row = Number(target.closest<HTMLElement>('[data-row]')?.dataset.row ?? 0)
      const start = view.posAtDOM(wrap)
      const pos = Math.min(start + (this.model.offsets[row] ?? 0), view.state.doc.length)
      view.dispatch({ selection: { anchor: pos }, scrollIntoView: true })
      view.focus()
    })
    return wrap
  }
  ignoreEvent() { return true }
}

function openURL(url: string) {
  if (/^(https?:|mailto:)/i.test(url)) window.open(url, '_blank', 'noopener,noreferrer')
}

// --- tables, code fences and diagrams, from a state field ---

function tableModel(state: EditorState, node: SyntaxNode, start: number): TableModel {
  let header: string[] = []
  let aligns: Align[] = []
  const rows: string[][] = []
  const offsets: number[] = []
  for (let c = node.firstChild; c; c = c.nextSibling) {
    const text = state.sliceDoc(c.from, c.to)
    if (c.name === 'TableHeader') {
      header = splitRow(text)
      offsets.push(state.doc.lineAt(c.from).from - start)
    } else if (c.name === 'TableDelimiter') {
      // The delimiter row; the pipes between cells belong to the rows.
      aligns = splitRow(text).map(d => {
        const l = d.startsWith(':')
        const r = d.endsWith(':')
        return l && r ? 'center' : r ? 'right' : l ? 'left' : ''
      })
    } else if (c.name === 'TableRow') {
      rows.push(splitRow(text))
      offsets.push(state.doc.lineAt(c.from).from - start)
    }
  }
  return { source: state.sliceDoc(start, state.doc.lineAt(node.to).to), header, aligns, rows, offsets }
}

const CONTAINERS = new Set(['Document', 'Blockquote', 'BulletList', 'OrderedList', 'ListItem'])

function blockDecorations(state: EditorState, options: LivePreviewOptions): DecorationSet {
  const active = activeRanges(state)
  const out: Range<Decoration>[] = []
  const dark = darkTheme()
  syntaxTree(state).iterate({
    enter(n) {
      if (n.name === 'FencedCode') {
        const fence = fenceOf(state, n.node)
        const end = fence.closing ?? state.doc.lineAt(n.to)
        if (touches(active, fence.first.from, end.to)) return false
        if (isMermaid(fence.lang) && fence.closing) {
          out.push(Decoration.replace({ widget: new MermaidWidget(fence.code, dark), block: true }).range(fence.first.from, end.to))
          return false
        }
        out.push(Decoration.replace({ widget: new FenceWidget('top', fence.lang, fence.code), block: true }).range(fence.first.from, fence.first.to))
        if (fence.closing) {
          out.push(Decoration.replace({ widget: new FenceWidget('bottom', ''), block: true }).range(fence.closing.from, fence.closing.to))
        }
        return false
      }
      if (n.name === 'Table') {
        const from = state.doc.lineAt(n.from).from
        const to = state.doc.lineAt(n.to).to
        if (!touches(active, from, to)) {
          out.push(Decoration.replace({ widget: new TableWidget(tableModel(state, n.node, from), options), block: true }).range(from, to))
        }
        return false
      }
      return CONTAINERS.has(n.name)
    },
  })
  return Decoration.set(out, true)
}

// The theme changed: diagrams are drawn again in its colors.
const setThemeEpoch = StateEffect.define<null>()

function blocks(options: LivePreviewOptions) {
  return StateField.define<DecorationSet>({
    create: state => blockDecorations(state, options),
    update(deco, tr) {
      const refresh = tr.effects.some(e => e.is(setFocus) || e.is(setThemeEpoch))
      if (tr.docChanged || tr.selection || refresh || syntaxTree(tr.startState) !== syntaxTree(tr.state)) {
        return blockDecorations(tr.state, options)
      }
      return deco
    },
    provide: f => EditorView.decorations.from(f),
  })
}

// --- inline marks and line styles, from a view plugin ---

const hide = Decoration.replace({})
const markClass = (cls: string) => Decoration.mark({ class: cls })
const dim = markClass('cm-lp-markup')
const strong = markClass('cm-lp-strong')
const em = markClass('cm-lp-em')
const strike = markClass('cm-lp-strike')
const inlineCode = markClass('cm-lp-code')
const tag = markClass('cm-lp-tag')
const quoteLine = Decoration.line({ class: 'cm-lp-quote' })
const headingLines = [1, 2, 3, 4, 5, 6].map(n => Decoration.line({ class: `cm-lp-h cm-lp-h${n}` }))

const BULLET_WIDTH = 1.4
const INDENT_WIDTH = 1.5

function listDepth(node: SyntaxNode): number {
  let d = 0
  for (let p = node.parent; p; p = p.parent) if (p.name === 'ListItem') d++
  return d
}

function inlineDecorations(view: EditorView): DecorationSet {
  const { state } = view
  const doc = state.doc
  const active = activeRanges(state)
  const editable = !state.readOnly
  const out: Range<Decoration>[] = []
  const ranges = view.visibleRanges
  if (!ranges.length) return Decoration.none
  const from = ranges[0]!.from
  const to = ranges[ranges.length - 1]!.to

  // Hides from..to when it stays on one line; a plugin may not replace a
  // line break.
  const hideRange = (a: number, b: number) => {
    if (b > a && doc.lineAt(a).number === doc.lineAt(b).number) out.push(hide.range(a, b))
  }
  const lineIsActive = (pos: number) => {
    const l = doc.lineAt(pos)
    return touches(active, l.from, l.to)
  }
  // The lines of from..to that are visible.
  const eachLine = (a: number, b: number, f: (line: { from: number; to: number; number: number }) => void) => {
    let pos = Math.max(a, from)
    const end = Math.min(b, to)
    while (pos <= end) {
      const line = doc.lineAt(pos)
      f(line)
      pos = line.to + 1
    }
  }

  syntaxTree(state).iterate({
    from,
    to,
    enter(ref: SyntaxNodeRef) {
      const name = ref.name
      const parent = (): SyntaxNode | null => ref.node.parent
      const parentActive = () => {
        const p = parent()
        return p ? touches(active, p.from, p.to) : false
      }

      if (/^ATXHeading[1-6]$/.test(name)) {
        out.push(headingLines[Number(name.slice(-1)) - 1]!.range(doc.lineAt(ref.from).from))
        return
      }
      if (/^SetextHeading[12]$/.test(name)) {
        eachLine(ref.from, ref.to, l => {
          if (doc.sliceString(l.from, l.to).trim().replace(/[=-]/g, '') !== '') {
            out.push(headingLines[Number(name.slice(-1)) - 1]!.range(l.from))
          }
        })
        return
      }
      switch (name) {
        case 'HeaderMark': {
          const p = parent()
          if (p && /^ATXHeading/.test(p.name) && !lineIsActive(ref.from)) {
            // The opening marks and the space after them; closing marks too.
            const end = doc.sliceString(ref.to, ref.to + 1) === ' ' ? ref.to + 1 : ref.to
            if (ref.from === p.from) hideRange(ref.from, end)
            else hideRange(ref.from - (doc.sliceString(ref.from - 1, ref.from) === ' ' ? 1 : 0), ref.to)
          } else {
            out.push(dim.range(ref.from, ref.to))
          }
          return
        }
        case 'StrongEmphasis':
          out.push(strong.range(ref.from, ref.to))
          return
        case 'Emphasis':
          out.push(em.range(ref.from, ref.to))
          return
        case 'Strikethrough':
          out.push(strike.range(ref.from, ref.to))
          return
        case 'InlineCode':
          out.push(inlineCode.range(ref.from, ref.to))
          return
        case 'EmphasisMark':
        case 'StrikethroughMark':
          if (parentActive()) out.push(dim.range(ref.from, ref.to))
          else hideRange(ref.from, ref.to)
          return
        case 'CodeMark': {
          const p = parent()
          if (p?.name === 'InlineCode' && !parentActive()) hideRange(ref.from, ref.to)
          else out.push(dim.range(ref.from, ref.to))
          return
        }
        case 'CodeInfo':
          out.push(dim.range(ref.from, ref.to))
          return
        case 'FencedCode':
        case 'CodeBlock': {
          let first = doc.lineAt(ref.from).number
          let last = doc.lineAt(ref.to).number
          if (name === 'FencedCode' && !touches(active, doc.lineAt(ref.from).from, doc.lineAt(ref.to).to)) {
            // The fence lines are widgets of the block field, and a
            // diagram is one widget for the whole block.
            const fence = fenceOf(state, ref.node)
            if (isMermaid(fence.lang) && fence.closing) return false
            first = -1
            if (fence.closing) last = -1
          }
          eachLine(ref.from, ref.to, l => {
            let cls = 'cm-lp-codeblock'
            if (l.number === first) cls += ' cm-lp-codeblock-first'
            if (l.number === last) cls += ' cm-lp-codeblock-last'
            out.push(Decoration.line({ class: cls }).range(l.from))
          })
          return false
        }
        case 'Blockquote':
          eachLine(ref.from, ref.to, l => out.push(quoteLine.range(l.from)))
          return
        case 'QuoteMark':
          if (lineIsActive(ref.from)) out.push(dim.range(ref.from, ref.to))
          else hideRange(ref.from, doc.sliceString(ref.to, ref.to + 1) === ' ' ? ref.to + 1 : ref.to)
          return
        case 'HorizontalRule':
          if (lineIsActive(ref.from)) out.push(dim.range(ref.from, ref.to))
          else if (doc.lineAt(ref.from).number === doc.lineAt(ref.to).number) {
            out.push(Decoration.replace({ widget: ruleWidget }).range(ref.from, ref.to))
          }
          return
        case 'ListMark': {
          const item = parent()
          if (!item || item.name !== 'ListItem') return
          const line = doc.lineAt(ref.from)
          if (lineIsActive(ref.from)) {
            out.push(dim.range(ref.from, ref.to))
            return
          }
          const depth = listDepth(item)
          const markText = doc.sliceString(ref.from, ref.to)
          const ordered = item.parent?.name === 'OrderedList'
          const task = item.getChild('Task')?.getChild('TaskMarker')
          const width = ordered && !task ? Math.max(BULLET_WIDTH, markText.length * 0.62 + 0.5) : BULLET_WIDTH
          let end = doc.sliceString(ref.to, ref.to + 1) === ' ' ? ref.to + 1 : ref.to
          let widget: WidgetType = new BulletWidget(markText, ordered, width)
          if (task && doc.lineAt(task.from).number === line.number) {
            const checked = /x/i.test(doc.sliceString(task.from, task.to))
            widget = new TaskWidget(checked, width, editable)
            end = doc.sliceString(task.to, task.to + 1) === ' ' ? task.to + 1 : task.to
          }
          // After any quote marks before the item, which hide themselves.
          const start = line.from + (/^(?:[ \t]*>[ \t]?)*/.exec(doc.sliceString(line.from, ref.from))?.[0].length ?? 0)
          out.push(Decoration.replace({ widget }).range(start, end))
          const left = depth * INDENT_WIDTH + width
          out.push(Decoration.line({
            class: 'cm-lp-li',
            attributes: { style: `padding-left: calc(1.5rem + ${left}em); text-indent: -${width}em` },
          }).range(line.from))
          return
        }
        case 'Link':
        case 'Image': {
          const url = ref.node.getChild('URL')
          const marks = ref.node.getChildren('LinkMark')
          const open = marks[0]
          const close = marks[1]
          if (!open || !close) return
          const href = url ? doc.sliceString(url.from, url.to) : ''
          const textFrom = open.to
          const textTo = close.from
          if (textTo > textFrom) {
            out.push(Decoration.mark({ class: 'cm-lp-link', attributes: href ? { title: href } : {} }).range(textFrom, textTo))
          }
          if (url && !touches(active, ref.from, ref.to)) {
            hideRange(ref.from, open.to)
            hideRange(close.from, ref.to)
          }
          // The text inside may carry emphasis and code; the link's own
          // marks are handled here.
          return
        }
        case 'LinkMark':
        case 'LinkTitle':
        case 'LinkLabel': {
          // A link's own marks are hidden with it (above) until its line is
          // active; an autolink's < and > the same way.
          const p = parent()
          if (parentActive()) out.push(dim.range(ref.from, ref.to))
          else if (p?.name === 'Autolink') hideRange(ref.from, ref.to)
          else if (p?.name !== 'Link' && p?.name !== 'Image') out.push(dim.range(ref.from, ref.to))
          return
        }
        case 'URL': {
          const p = parent()
          if (p?.name === 'Link' || p?.name === 'Image') {
            if (touches(active, p.from, p.to)) out.push(dim.range(ref.from, ref.to))
            return
          }
          out.push(Decoration.mark({ class: 'cm-lp-link' }).range(ref.from, ref.to))
          return
        }
        case 'WikiLink': {
          const target = ref.node.getChild('WikiLinkTarget')
          const label = ref.node.getChild('WikiLinkLabel')
          if (!target) return false
          const shown = label ?? target
          const title = wikiTitle(doc.sliceString(target.from, target.to))
          const linkMark = Decoration.mark({ class: 'cm-lp-wikilink', attributes: { title } })
          if (touches(active, ref.from, ref.to)) {
            for (const m of ref.node.getChildren('WikiLinkMark')) out.push(dim.range(m.from, m.to))
            out.push(linkMark.range(ref.from, ref.to))
          } else {
            hideRange(ref.from, shown.from)
            out.push(linkMark.range(shown.from, shown.to))
            hideRange(shown.to, ref.to)
          }
          return false
        }
        case 'Hashtag':
          out.push(tag.range(ref.from, ref.to))
          return
        case 'Escape':
          if (!lineIsActive(ref.from)) hideRange(ref.from, ref.from + 1)
          return
      }
    },
  })
  return Decoration.set(out, true)
}

function inline() {
  return ViewPlugin.fromClass(class {
    decorations: DecorationSet
    constructor(view: EditorView) {
      this.decorations = inlineDecorations(view)
    }
    update(u: ViewUpdate) {
      if (u.docChanged || u.viewportChanged || u.selectionSet || u.focusChanged
        || u.startState.field(focused, false) !== u.state.field(focused, false)
        || syntaxTree(u.startState) !== syntaxTree(u.state)) {
        this.decorations = inlineDecorations(u.view)
      }
    }
  }, { decorations: v => v.decorations })
}

// Diagrams follow the theme: the dark class on <html> (the kit's
// useTheme) changing redraws them.
const themeWatch = ViewPlugin.fromClass(class {
  observer: MutationObserver
  constructor(view: EditorView) {
    let dark = darkTheme()
    this.observer = new MutationObserver(() => {
      if (darkTheme() === dark) return
      dark = darkTheme()
      view.dispatch({ effects: setThemeEpoch.of(null) })
    })
    this.observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }
  destroy() { this.observer.disconnect() }
})

// --- following links ---

// The link at a position: a URL to open, or a wiki link's note title.
function linkAt(state: EditorState, pos: number): { url?: string; title?: string } | null {
  const tree = syntaxTree(state)
  for (const side of [1, -1] as const) {
    for (let n: SyntaxNode | null = tree.resolveInner(pos, side); n; n = n.parent) {
      if (n.name === 'WikiLink') {
        const t = n.getChild('WikiLinkTarget')
        return t ? { title: wikiTitle(state.sliceDoc(t.from, t.to)) } : null
      }
      if (n.name === 'Link' || n.name === 'Image' || n.name === 'Autolink') {
        const u = n.getChild('URL')
        return u ? { url: state.sliceDoc(u.from, u.to) } : null
      }
      if (n.name === 'URL') return { url: state.sliceDoc(n.from, n.to) }
      if (n.name === 'Paragraph' || n.name === 'Document') break
    }
  }
  return null
}

function follow(options: LivePreviewOptions) {
  return EditorView.domEventHandlers({
    mousedown(e, view) {
      if (e.button !== 0) return false
      const modified = e.metaKey || e.ctrlKey
      if (!modified && !view.state.readOnly) return false
      const pos = view.posAtCoords({ x: e.clientX, y: e.clientY })
      if (pos == null) return false
      const link = linkAt(view.state, pos)
      if (!link) return false
      e.preventDefault()
      if (link.title) options.onWikiLink?.(link.title)
      else if (link.url) openURL(link.url)
      return true
    },
  })
}

// --- the look ---

const look = EditorView.theme({
  '&.cm-live .cm-scroller': {
    fontFamily: 'var(--font-sans, ui-sans-serif, system-ui, sans-serif)',
    lineHeight: '1.65',
  },
  '.cm-lp-h': { fontWeight: '700', color: 'var(--foreground)' },
  '.cm-lp-h1': { fontSize: '1.6em', lineHeight: '1.3', paddingTop: '0.5em !important' },
  '.cm-lp-h2': { fontSize: '1.35em', lineHeight: '1.35', paddingTop: '0.45em !important' },
  '.cm-lp-h3': { fontSize: '1.17em', paddingTop: '0.35em !important' },
  '.cm-lp-h4': { fontSize: '1.05em', paddingTop: '0.25em !important' },
  '.cm-lp-h5, .cm-lp-h6': { fontSize: '1em', fontWeight: '600' },
  '.cm-lp-markup': { color: 'var(--muted-foreground)', opacity: '0.8' },
  '.cm-lp-strong': { fontWeight: '700' },
  '.cm-lp-em': { fontStyle: 'italic' },
  '.cm-lp-strike': { textDecoration: 'line-through', color: 'var(--muted-foreground)' },
  '.cm-lp-code': {
    fontFamily: 'var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)',
    fontSize: '0.9em',
    backgroundColor: 'var(--muted)',
    borderRadius: '0.3rem',
    padding: '0.1em 0.25em',
  },
  '.cm-lp-link, .cm-lp-wikilink': {
    color: 'var(--primary)',
    textDecoration: 'underline',
    textDecorationColor: 'color-mix(in oklab, var(--primary) 40%, transparent)',
    textUnderlineOffset: '2px',
  },
  '.cm-lp-link .cm-lp-markup, .cm-lp-wikilink .cm-lp-markup': { textDecoration: 'none' },
  '.cm-lp-tag': {
    color: 'var(--primary)',
    backgroundColor: 'color-mix(in oklab, var(--primary) 10%, transparent)',
    borderRadius: '999px',
    padding: '0.05em 0.45em',
    fontSize: '0.9em',
  },
  '.cm-lp-quote': {
    borderLeft: '3px solid var(--border)',
    color: 'var(--muted-foreground)',
    fontStyle: 'italic',
    marginLeft: '1.5rem',
    paddingLeft: '0.9rem !important',
  },
  '.cm-lp-hr': {
    display: 'inline-block',
    width: '100%',
    height: '0',
    verticalAlign: 'middle',
    borderTop: '1px solid var(--border)',
  },
  '.cm-lp-bullet': {
    display: 'inline-block',
    textIndent: '0',
    color: 'var(--muted-foreground)',
  },
  '.cm-lp-bullet-ordered': { fontVariantNumeric: 'tabular-nums' },
  '.cm-lp-task': { margin: '0', verticalAlign: '-0.1em', accentColor: 'var(--primary)', cursor: 'pointer' },
  '.cm-lp-task:disabled': { cursor: 'default' },
  '.cm-lp-codeblock': {
    fontFamily: 'var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)',
    fontSize: '0.9em',
    backgroundColor: 'color-mix(in oklab, var(--muted) 70%, transparent)',
    marginLeft: '1.5rem',
    marginRight: '1.5rem',
    paddingLeft: '0.9rem !important',
    paddingRight: '0.9rem !important',
  },
  '.cm-lp-codeblock-first': { borderTopLeftRadius: '0.4rem', borderTopRightRadius: '0.4rem', paddingTop: '0.25rem !important' },
  '.cm-lp-codeblock-last': { borderBottomLeftRadius: '0.4rem', borderBottomRightRadius: '0.4rem', paddingBottom: '0.25rem !important' },
  '.cm-lp-fence': {
    margin: '0 1.5rem',
    backgroundColor: 'color-mix(in oklab, var(--muted) 70%, transparent)',
    cursor: 'text',
  },
  '.cm-lp-fence-top': {
    borderTopLeftRadius: '0.4rem',
    borderTopRightRadius: '0.4rem',
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: '0.6rem',
    padding: '0.25rem 0.5rem 0',
  },
  '.cm-lp-fence-bottom': { borderBottomLeftRadius: '0.4rem', borderBottomRightRadius: '0.4rem', height: '0.5rem' },
  '.cm-lp-fence-lang': {
    fontFamily: 'var(--font-sans, ui-sans-serif, system-ui, sans-serif)',
    fontSize: '0.72em',
    lineHeight: '1.4',
    color: 'var(--muted-foreground)',
    userSelect: 'none',
  },
  '.cm-lp-copy': {
    display: 'inline-flex',
    alignItems: 'center',
    justifyContent: 'center',
    width: '1.75rem',
    height: '1.75rem',
    padding: '0',
    color: 'var(--muted-foreground)',
    background: 'transparent',
    border: '1px solid transparent',
    borderRadius: '0.45rem',
    cursor: 'pointer',
    opacity: '0.7',
    transition: 'opacity 120ms ease, color 120ms ease, background-color 120ms ease, border-color 120ms ease, box-shadow 160ms ease',
  },
  '.cm-lp-copy svg': { width: '0.95rem', height: '0.95rem', transition: 'transform 140ms cubic-bezier(.3,1.6,.6,1)' },
  '.cm-lp-copy:hover': {
    opacity: '1',
    color: 'var(--foreground)',
    backgroundColor: 'color-mix(in oklab, var(--foreground) 8%, transparent)',
    borderColor: 'color-mix(in oklab, var(--foreground) 12%, transparent)',
  },
  '.cm-lp-copy:hover svg': { transform: 'scale(1.08)' },
  '.cm-lp-copy:active svg': { transform: 'scale(0.86)' },
  '.cm-lp-copy:focus-visible': { opacity: '1', outline: '2px solid var(--ring, var(--primary))', outlineOffset: '1px' },
  '.cm-lp-copy[data-state=done]': {
    opacity: '1',
    color: 'var(--primary)',
    backgroundColor: 'color-mix(in oklab, var(--primary) 14%, transparent)',
    borderColor: 'color-mix(in oklab, var(--primary) 35%, transparent)',
    boxShadow: '0 0 0 3px color-mix(in oklab, var(--primary) 12%, transparent)',
  },
  '.cm-lp-copy[data-state=failed]': {
    opacity: '1',
    color: 'var(--destructive, var(--foreground))',
    backgroundColor: 'color-mix(in oklab, var(--destructive, var(--foreground)) 12%, transparent)',
  },
  '.cm-lp-mermaid': { padding: '0.5rem 1.5rem', overflowX: 'auto', minHeight: '2rem', cursor: 'text' },
  '.cm-lp-mermaid img': { display: 'block', maxWidth: '100%', height: 'auto', margin: '0 auto' },
  '.cm-lp-mermaid-source': {
    margin: '0',
    padding: '0.5rem 0.9rem',
    borderRadius: '0.4rem',
    whiteSpace: 'pre-wrap',
    fontFamily: 'var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)',
    fontSize: '0.9em',
    backgroundColor: 'color-mix(in oklab, var(--muted) 70%, transparent)',
    borderLeft: '3px solid var(--destructive, var(--border))',
  },
  '.cm-lp-table-wrap': { padding: '0.4rem 1.5rem', overflowX: 'auto', cursor: 'text' },
  '.cm-lp-table': { borderCollapse: 'collapse', fontSize: '0.95em' },
  '.cm-lp-table th, .cm-lp-table td': {
    border: '1px solid var(--border)',
    padding: '0.3rem 0.65rem',
    textAlign: 'left',
    verticalAlign: 'top',
  },
  '.cm-lp-table th': { fontWeight: '600', backgroundColor: 'var(--muted)' },
  '.cm-lp-table code': {
    fontFamily: 'var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)',
    fontSize: '0.9em',
    backgroundColor: 'var(--muted)',
    borderRadius: '0.3rem',
    padding: '0.1em 0.25em',
  },
  '.cm-lp-table a, .cm-lp-table .cm-lp-wikilink': { color: 'var(--primary)', textDecoration: 'underline', textUnderlineOffset: '2px' },
})

// The live preview. For wiki links and tags the editor needs the Markdown
// language with NotesSyntax, and wikiLinks set here.
export function livePreview(options: LivePreviewOptions = {}): Extension {
  return [
    focused,
    EditorView.focusChangeEffect.of((_s, focusing) => setFocus.of(focusing)),
    EditorView.editorAttributes.of({ class: 'cm-live' }),
    inline(),
    blocks(options),
    themeWatch,
    follow(options),
    look,
  ]
}
