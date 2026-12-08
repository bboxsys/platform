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
//   - a link keeps its href only for http:, https:, mailto:, a path of the
//     page's origin or a fragment, and opens in a new tab without its opener
//     or a referrer.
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

// Whether a link may keep this href: http:, https: and mailto:, and a
// relative address or fragment, which resolves to the page's own scheme.
export function isAllowedHref(value: string): boolean {
  const url = resolve(value)
  return !!url && LINK_SCHEMES.has(url.protocol)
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

// The text's HTML, sanitized with SANITIZE_CONFIG and the URL rules above.
// The hook is added last, so it runs after any hook another caller keeps on
// the instance and has the last word on every URL.
export function sanitizeHTML(purify: DOMPurify, html: string): string {
  purify.addHook('afterSanitizeAttributes', afterSanitizeAttributes)
  try {
    return String(purify.sanitize(html, { ...SANITIZE_CONFIG }))
  } finally {
    purify.removeHook('afterSanitizeAttributes', afterSanitizeAttributes)
  }
}
