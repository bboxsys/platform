// The one sanitizer configuration for every text an app renders as HTML:
// Markdown from a model, a note, a document, an event or a report. Showing a
// text asks nothing of another host and changes nothing outside the text:
//
//   - DOMPurify's html profile: no script, no event handler, no javascript:
//     address, no frame;
//   - no style sheet, no style attribute, no form or form control, no
//     dialog (an open one is laid out over the page by the browser's own
//     style), no open or popover attribute, and no id attribute; a class attribute keeps only the classes a renderer
//     adds itself (CLASS_ALLOWED: language-*, hljs, hljs-*, cm-lp-*), and
//     goes when none is left: the app's own style sheet (fixed, inset-0,
//     z-50, ...) would otherwise lay the text over the page;
//   - an image whose source is neither a data:image/ address nor of the
//     page's own origin becomes a link to that address, so nothing is
//     fetched until the reader follows it; srcset and the background
//     attribute go, and any other element's remote src or poster;
//   - a link keeps its href only for http:, https:, mailto:, a scheme the
//     app named with setAppLinkSchemes (an app's own, such as webexteams:),
//     a path of the page's origin or a fragment, and opens in a new tab
//     without its opener or a referrer.
//
// sanitizeHTML takes the app's DOMPurify instance (the kit loads its own on
// first use; an app may pass the one it imports). The URL rules are a hook
// added to that instance at the start of each sanitizeHTML and removed, by
// reference, at its end: another caller of the same instance is not changed
// by them, and nothing it does to the instance's hooks takes them away. The
// class rule is part of that hook, so SANITIZE_CONFIG alone is not the
// whole rule: render through sanitizeHTML.
import type { Config, DOMPurify } from 'dompurify'

export const SANITIZE_CONFIG: Readonly<Config> = Object.freeze({
  USE_PROFILES: { html: true },
  FORBID_TAGS: ['style', 'form', 'input', 'button', 'select', 'textarea', 'option', 'dialog'],
  FORBID_ATTR: ['style', 'id', 'srcset', 'background', 'open', 'popover'],
})

// The classes a text may keep: those a renderer adds after Markdown is
// turned into HTML (a code block's language-*, highlight.js's hljs and
// hljs-*, a console's live preview cm-lp-*). No utility class of an app's
// style sheet matches.
const CLASS_ALLOWED = /^(?:language-[A-Za-z0-9_+#.-]+|hljs|hljs-[A-Za-z0-9_-]+|cm-lp-[A-Za-z0-9_-]+)$/

export function isAllowedClass(name: string): boolean {
  return CLASS_ALLOWED.test(name)
}

function filterClass(el: Element) {
  const value = el.getAttribute('class')
  if (value === null) return
  const kept = value.split(/\s+/).filter((name) => name && isAllowedClass(name))
  if (kept.length) el.setAttribute('class', kept.join(' '))
  else el.removeAttribute('class')
}

const LINK_SCHEMES = new Set(['http:', 'https:', 'mailto:'])

// Schemes no app may add: they run script, carry content of their own or
// reach the reader's files.
const NEVER_SCHEMES = new Set(['javascript', 'vbscript', 'data', 'file', 'blob', 'filesystem', 'about', 'view-source'])

const SCHEME_NAME = /^[a-z][a-z0-9+.-]{0,31}$/

let appSchemes: readonly string[] = []

// The schemes, besides http, https and mailto, whose links an app's
// rendered text keeps and whose bare addresses its Markdown makes links:
// those of apps the reader has installed, such as webexteams, slack or sms.
// Names are lower case without the colon. A name that is not a scheme or
// that NEVER_SCHEMES holds throws, and nothing changes. Each call replaces
// the list; [] goes back to none.
export function setAppLinkSchemes(schemes: readonly string[]): void {
  const out: string[] = []
  for (const raw of schemes) {
    const name = raw.toLowerCase()
    if (!SCHEME_NAME.test(name)) throw new Error(`not a scheme name: ${raw}`)
    if (NEVER_SCHEMES.has(name) || LINK_SCHEMES.has(name + ':')) throw new Error(`scheme not allowed: ${raw}`)
    if (!out.includes(name)) out.push(name)
  }
  appSchemes = Object.freeze(out)
}

// The schemes setAppLinkSchemes set, without the colon.
export function appLinkSchemes(): readonly string[] {
  return appSchemes
}

function pageOrigin(): string | null {
  const loc = (globalThis as { location?: Location }).location
  return loc && loc.origin && loc.origin !== 'null' ? loc.origin : null
}

function resolve(value: string): URL | null {
  const loc = (globalThis as { location?: Location }).location
  try {
    return new URL(value, loc?.href || 'https://invalid.invalid/')
  } catch {
    return null
  }
}

// Whether a link may keep this href: http:, https:, mailto: and the app's
// schemes, and a relative address or fragment, which resolves to the page's
// own scheme.
export function isAllowedHref(value: string): boolean {
  const url = resolve(value)
  return !!url && (LINK_SCHEMES.has(url.protocol) || appSchemes.includes(url.protocol.slice(0, -1)))
}

// Whether an image may be fetched from this source: a data:image/ address,
// or an address of the page's own origin.
export function isLocalSource(value: string): boolean {
  if (/^\s*data:image\//i.test(value)) return true
  const origin = pageOrigin()
  const url = resolve(value)
  return !!origin && !!url && url.origin === origin
}

function fixLink(el: Element) {
  const href = el.getAttribute('href')
  if (href !== null && !isAllowedHref(href)) el.removeAttribute('href')
  el.setAttribute('target', '_blank')
  el.setAttribute('rel', 'noopener noreferrer')
}

function afterSanitizeAttributes(node: Element) {
  if (typeof node.getAttribute !== 'function') return
  filterClass(node)
  const tag = node.tagName
  if (tag === 'A' || tag === 'AREA') {
    fixLink(node)
    return
  }
  if (tag === 'IMG') {
    const src = node.getAttribute('src')
    if (src === null || isLocalSource(src)) return
    // A remote image is shown as a link to it. The anchor is visited by the
    // sanitizer like any other element; fixLink here as well, so it holds
    // whatever the walk does with a replaced node.
    const a = node.ownerDocument.createElement('a')
    a.setAttribute('href', src)
    a.textContent = node.getAttribute('alt') || src
    fixLink(a)
    node.replaceWith(a)
    return
  }
  for (const name of ['src', 'poster']) {
    const value = node.getAttribute(name)
    if (value !== null && !isLocalSource(value)) node.removeAttribute(name)
  }
}

// DOMPurify drops an href of a scheme its own list lacks before the hook
// sees it: with app schemes, its default list (DOMPurify 3's
// ALLOWED_URI_REGEXP) with them added. The hook still decides every link.
function uriConfig(): Pick<Config, 'ALLOWED_URI_REGEXP'> {
  if (appSchemes.length === 0) return {}
  const named = ['(?:f|ht)tps?', 'mailto', 'tel', 'callto', 'sms', 'cid', 'xmpp', 'matrix', ...appSchemes.map(s => s.replace(/[+.-]/g, '\\$&'))]
  return { ALLOWED_URI_REGEXP: new RegExp(`^(?:(?:${named.join('|')}):|[^a-z]|[a-z+.\\-]+(?:[^a-z+.\\-:]|$))`, 'i') }
}

// The text's HTML, sanitized with SANITIZE_CONFIG and the URL rules above.
// The hook is added last, so it runs after any hook another caller keeps on
// the instance and has the last word on every URL.
export function sanitizeHTML(purify: DOMPurify, html: string): string {
  purify.addHook('afterSanitizeAttributes', afterSanitizeAttributes)
  try {
    return String(purify.sanitize(html, { ...SANITIZE_CONFIG, ...uriConfig() }))
  } finally {
    purify.removeHook('afterSanitizeAttributes', afterSanitizeAttributes)
  }
}
