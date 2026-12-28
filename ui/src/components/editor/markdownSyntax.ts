import type { InlineContext, MarkdownConfig } from '@lezer/markdown'
import { tags as t } from '@lezer/highlight'

// The inline syntax of a base of linked notes, added to the Markdown parser
// when an app asks for it (the editor's wikiLinks prop). It is off by
// default: elsewhere [[x]] and #x are text. Brian's knowledge service
// records exactly what is read here, so a change is made on both sides:
//
//   [[Target]], [[Target|shown text]], [[Target#Section]] and ![[Target]]
//   are wiki links: a WikiLink node with WikiLinkMark, WikiLinkTarget and
//   WikiLinkLabel children.
//   #tag after a space, the start of a line or one of ( [ , ; is a tag:
//   a Hashtag node. A tag starts with a letter and goes on with letters,
//   digits, _, / and -.
//
// Code is parsed before these, so a link or a tag in code stays code.

const BRACKET_OPEN = 91 // [
const BRACKET_CLOSE = 93 // ]
const BANG = 33 // !
const HASH = 35 // #
const PIPE = 124 // |
const NEWLINE = 10

function wikiLink(cx: InlineContext, start: number, open: number): number {
  // open is the position of the first of the two brackets.
  if (cx.char(open) !== BRACKET_OPEN || cx.char(open + 1) !== BRACKET_OPEN) return -1
  const inner = open + 2
  let pipe = -1
  let pos = inner
  for (; pos < cx.end; pos++) {
    const c = cx.char(pos)
    if (c === NEWLINE || c === BRACKET_OPEN) return -1
    if (c === BRACKET_CLOSE) break
    if (c === PIPE && pipe < 0) pipe = pos
  }
  if (pos + 1 >= cx.end || cx.char(pos) !== BRACKET_CLOSE || cx.char(pos + 1) !== BRACKET_CLOSE) return -1
  const targetEnd = pipe < 0 ? pos : pipe
  if (!cx.slice(inner, targetEnd).trim()) return -1
  const children = [cx.elt('WikiLinkMark', start, inner)]
  children.push(cx.elt('WikiLinkTarget', inner, targetEnd))
  if (pipe >= 0) {
    children.push(cx.elt('WikiLinkMark', pipe, pipe + 1))
    if (pos > pipe + 1) children.push(cx.elt('WikiLinkLabel', pipe + 1, pos))
  }
  children.push(cx.elt('WikiLinkMark', pos, pos + 2))
  return cx.addElement(cx.elt('WikiLink', start, pos + 2, children))
}

const TAG_START = /\p{L}/u
const TAG_CHAR = /[\p{L}\p{N}_/-]/u
// What may stand before a tag: the start of the text, a line break, white
// space, or one of ( [ , ;.
const BEFORE_TAG = new Set([-1, NEWLINE, 9, 32, 40, 91, 44, 59])

function hashtag(cx: InlineContext, pos: number): number {
  if (!BEFORE_TAG.has(cx.char(pos - 1)) && pos !== cx.offset) return -1
  let end = pos + 1
  const first = cx.slice(end, end + 2)
  // A letter outside the BMP takes two code units.
  const ch = String.fromCodePoint(first.codePointAt(0) ?? 0)
  if (!first || !TAG_START.test(ch)) return -1
  end += ch.length
  while (end < cx.end) {
    const c = String.fromCodePoint(cx.slice(end, end + 2).codePointAt(0) ?? 0)
    if (!TAG_CHAR.test(c)) break
    end += c.length
  }
  return cx.addElement(cx.elt('Hashtag', pos, end))
}

// Without wiki links [[x]] is text. CommonMark reads a [x] in it, which may
// be a link to a reference, and the editor would color it as a link that
// leads nowhere: the brackets that open a [[x]] are taken as text, and what
// is in them is read as ever. [[x]](address) and [[x]][ref] stay links.
const DOUBLE_BRACKETS = /^!?\[\[[^[\]\n]*\]\](?![([])/

export const PlainBrackets: MarkdownConfig = {
  parseInline: [
    {
      name: 'PlainBrackets',
      before: 'Link',
      parse: (cx, next, pos) => (next === BRACKET_OPEN && cx.char(pos + 1) === BRACKET_OPEN && DOUBLE_BRACKETS.test(cx.slice(pos, cx.end)) ? pos + 2 : -1),
    },
    {
      name: 'PlainImageBrackets',
      before: 'Image',
      parse: (cx, next, pos) => (next === BANG && cx.char(pos + 1) === BRACKET_OPEN && DOUBLE_BRACKETS.test(cx.slice(pos, cx.end)) ? pos + 3 : -1),
    },
  ],
}

export const NotesSyntax: MarkdownConfig = {
  defineNodes: [
    { name: 'WikiLink', style: t.link },
    { name: 'WikiLinkMark', style: t.processingInstruction },
    { name: 'WikiLinkTarget' },
    { name: 'WikiLinkLabel' },
    { name: 'Hashtag', style: t.labelName },
  ],
  parseInline: [
    {
      name: 'WikiLink',
      before: 'Link',
      parse: (cx, next, pos) => (next === BRACKET_OPEN ? wikiLink(cx, pos, pos) : -1),
    },
    {
      name: 'WikiEmbed',
      before: 'Image',
      parse: (cx, next, pos) => (next === BANG ? wikiLink(cx, pos, pos + 1) : -1),
    },
    {
      name: 'Hashtag',
      before: 'Emphasis',
      parse: (cx, next, pos) => (next === HASH ? hashtag(cx, pos) : -1),
    },
  ],
}
