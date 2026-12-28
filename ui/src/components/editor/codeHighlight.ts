import { LanguageDescription, type TagStyle } from '@codemirror/language'
import { languages } from '@codemirror/language-data'
import { highlightCode, tagHighlighter, tags as t } from '@lezer/highlight'

// The colors of code in a fenced block, by its language: the one mapping
// of syntax tags to colors, used by the editor (MarkdownEditor.vue, in its
// HighlightStyle) and by the view (MarkdownView.vue, through
// highlightCodeElement below). The colors are the chart slots and the
// muted ink, which follow light and dark.
export const codeTagStyles: readonly TagStyle[] = [
  { tag: [t.keyword, t.controlKeyword, t.moduleKeyword, t.operatorKeyword, t.definitionKeyword, t.modifier, t.self], color: 'var(--chart-1)' },
  { tag: [t.string, t.special(t.string), t.regexp, t.character, t.escape], color: 'var(--chart-2)' },
  { tag: [t.number, t.bool, t.null, t.atom, t.constant(t.name), t.unit], color: 'var(--chart-3)' },
  { tag: [t.function(t.variableName), t.function(t.propertyName), t.definition(t.function(t.variableName)), t.typeName, t.className, t.namespace, t.propertyName, t.attributeName], color: 'var(--chart-6)' },
  { tag: [t.tagName, t.macroName], color: 'var(--chart-1)' },
  { tag: [t.comment, t.lineComment, t.blockComment, t.docComment], color: 'var(--muted-foreground)', fontStyle: 'italic' },
  { tag: t.invalid, color: 'var(--destructive)' },
]

// The language a fence's info string names (its first word), as the
// editor's Markdown matches it; null for none or one it does not know.
export function codeLanguage(info: string): LanguageDescription | null {
  const name = /\S*/.exec(info.trim())?.[0] ?? ''
  if (!name) return null
  return LanguageDescription.matchLanguageName(languages, name, true)
}

// Each rule of codeTagStyles as a class h{index}, so a token's classes
// name the rules that style it.
const highlighter = tagHighlighter(codeTagStyles.map((s, i) => ({ tag: s.tag, class: `h${i}` })))

function kebab(prop: string): string {
  return prop.replace(/[A-Z]/g, c => `-${c.toLowerCase()}`)
}

function styled(text: string, classes: string): Node {
  if (!classes) return document.createTextNode(text)
  const span = document.createElement('span')
  for (const cls of classes.split(' ')) {
    const rule = codeTagStyles[Number(cls.slice(1))]
    if (!rule) continue
    for (const [prop, value] of Object.entries(rule)) {
      if (prop === 'tag' || prop === 'class' || typeof value !== 'string') continue
      span.style.setProperty(kebab(prop), value)
    }
  }
  span.textContent = text
  return span
}

// Colors the text of a rendered code element (a <code> in a <pre>) in the
// language its info string names, loading the language's parser once and
// on first use. Only text nodes and spans this function creates go in;
// nothing is parsed as HTML. A language not known, a parser that fails to
// load, or text changed while it loaded leaves the element as it was.
export async function highlightCodeElement(code: HTMLElement, info: string): Promise<void> {
  const desc = codeLanguage(info)
  if (!desc) return
  const text = code.textContent ?? ''
  let support
  try {
    support = desc.support ?? (await desc.load())
  } catch {
    return
  }
  if (!code.isConnected || code.textContent !== text) return
  const tree = support.language.parser.parse(text)
  const out = document.createDocumentFragment()
  highlightCode(text, tree, highlighter,
    (chunk, classes) => out.appendChild(styled(chunk, classes)),
    () => out.appendChild(document.createTextNode('\n')))
  code.replaceChildren(out)
}
