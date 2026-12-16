// Bare addresses of the app's link schemes (setAppLinkSchemes) made links in
// marked's tokens. GFM already links bare http, https, www. and email
// addresses; an app's scheme (webexteams://im?space=..., slack://...,
// sms:...) stays text without this. Only text a reader sees as text is
// looked at: never a code span, a code block, raw HTML, an escape or the
// text of a link. Each link is checked by isAllowedHref again, and the
// sanitizer checks the rendered HTML as it does every link.
import type { Token } from 'marked'
import { appLinkSchemes, isAllowedHref } from './sanitize'

type AnyToken = Token & { tokens?: Token[]; escaped?: boolean; text?: string; items?: AnyToken[]; header?: { tokens: Token[] }[]; rows?: { tokens: Token[] }[][] }

// Characters that end an address: white space, controls, and the marks
// that delimit one in prose or markup.
const ADDRESS_BODY = '[^\\s\\u0000-\\u001f\\u007f<>"\'`]+'

// Trailing marks that end a sentence rather than the address, as GFM's
// backpedal does for http addresses.
const TRAILING = /[.,;:!?*_'"~]$/

function escapeScheme(s: string): string {
  return s.replace(/[+.-]/g, '\\$&')
}

function addressPattern(schemes: readonly string[]): RegExp {
  const alt = schemes.map(escapeScheme).join('|')
  return new RegExp(`(?<![A-Za-z0-9+.-])(?:${alt}):${ADDRESS_BODY}`, 'gi')
}

// The address without the punctuation that follows it in a sentence: a
// trailing mark, or a closing bracket the address does not open.
export function trimAddress(s: string): string {
  for (;;) {
    if (TRAILING.test(s)) {
      s = s.slice(0, -1)
      continue
    }
    const last = s.at(-1)
    const open = last === ')' ? '(' : last === ']' ? '[' : null
    if (open && s.split(open).length <= s.split(last as string).length - 1) {
      s = s.slice(0, -1)
      continue
    }
    return s
  }
}

function textToken(text: string): Token {
  return { type: 'text', raw: text, text, escaped: false } as Token
}

function linkToken(text: string, href: string): Token {
  return { type: 'link', raw: text, href, title: null, text, autolink: true, tokens: [textToken(text)] } as Token
}

// The text token split around the addresses it holds; the token itself
// when it holds none.
function splitText(t: AnyToken, pattern: RegExp): Token[] {
  const text = t.text ?? ''
  const out: Token[] = []
  let at = 0
  pattern.lastIndex = 0
  for (let m = pattern.exec(text); m; m = pattern.exec(text)) {
    const addr = trimAddress(m[0])
    const colon = addr.indexOf(':')
    // marked may have written a bare & as &amp; in a text token.
    const href = addr.replace(/&amp;/g, '&')
    if (colon < 0 || colon === addr.length - 1 || !isAllowedHref(href)) continue
    if (m.index > at) out.push(textToken(text.slice(at, m.index)))
    out.push(linkToken(addr, href))
    at = m.index + addr.length
    pattern.lastIndex = at
  }
  if (out.length === 0) return [t]
  if (at < text.length) out.push(textToken(text.slice(at)))
  return out
}

function walk(list: Token[], pattern: RegExp): Token[] {
  const out: Token[] = []
  for (const tok of list) {
    const t = tok as AnyToken
    switch (t.type) {
      case 'link':
      case 'image':
      case 'code':
      case 'codespan':
      case 'html':
      case 'escape':
        out.push(t)
        continue
      case 'text':
        if (!t.tokens) {
          if (t.escaped) out.push(t)
          else out.push(...splitText(t, pattern))
          continue
        }
        break
      case 'table':
        for (const cell of t.header ?? []) cell.tokens = walk(cell.tokens, pattern)
        for (const row of t.rows ?? []) for (const cell of row) cell.tokens = walk(cell.tokens, pattern)
        out.push(t)
        continue
      case 'list':
        for (const item of t.items ?? []) if (item.tokens) item.tokens = walk(item.tokens, pattern)
        out.push(t)
        continue
    }
    if (Array.isArray(t.tokens)) t.tokens = walk(t.tokens, pattern)
    out.push(t)
  }
  return out
}

// tokens with every bare address of the app's schemes made a link; the
// tokens as they are when the app named no scheme. Nested tokens are
// changed in place.
export function linkAppAddresses(tokens: Token[]): Token[] {
  const schemes = appLinkSchemes()
  if (schemes.length === 0) return tokens
  return walk(tokens, addressPattern(schemes))
}
