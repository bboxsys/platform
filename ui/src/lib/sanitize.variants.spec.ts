// @vitest-environment jsdom
// Variants of what a rendered text might still do outside itself.
import { describe, expect, it } from 'vitest'
import DOMPurify from 'dompurify'
import { sanitizeHTML } from './sanitize'

function parse(html: string): HTMLElement {
  const div = document.createElement('div')
  div.innerHTML = html
  return div
}

const remote = 'https://elsewhere.example.com'

describe('sanitizeHTML, variants', () => {
  it('keeps no element or attribute that fetches on its own', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      `<link rel="stylesheet" href="${remote}/s.css">`,
      `<meta http-equiv="refresh" content="0;url=${remote}/">`,
      `<object data="${remote}/o"></object><embed src="${remote}/e">`,
      `<svg><image href="${remote}/i.png"></image></svg>`,
      `<image src="${remote}/image-tag.png">`,
      `<video><source src="${remote}/v.mp4"><track src="${remote}/t.vtt"></video>`,
      `<picture><source srcset="${remote}/p.png"><img src="/local.png"></picture>`,
      `<table background="${remote}/b.png"><tr><td background="${remote}/c.png">x</td></tr></table>`,
      `<a href="${remote}/" ping="${remote}/ping">p</a>`,
    ].join('')))
    for (const el of out.querySelectorAll('*')) {
      for (const a of el.getAttributeNames()) {
        if (a === 'href' && el.tagName === 'A') continue
        expect(`${el.tagName}[${a}]=${el.getAttribute(a)}`).not.toContain('elsewhere.example.com')
      }
    }
  })

  // The app's own style sheet (Tailwind) has fixed, inset-0 and z-50 for its
  // dialogs: with a class, a text could lay a full-page layer over the
  // console. An id could match the app's own selectors the same way.
  it('does not let a text position itself over the page through the app classes', () => {
    const out = parse(sanitizeHTML(DOMPurify,
      `<div class="fixed inset-0 z-50 bg-background" id="app">Session expired. <a href="${remote}/login">Sign in again</a></div>`))
    const div = out.querySelector('div')
    expect(div).not.toBeNull()
    expect(div?.hasAttribute('class')).toBe(false)
    expect(div?.hasAttribute('id')).toBe(false)
  })

  // The URL rules are a hook on the instance. Another caller of the same
  // DOMPurify instance that clears its hooks (removeAllHooks, or
  // removeHook('afterSanitizeAttributes'), which pops the last hook added)
  // must not take them away from the next sanitizeHTML.
  it('keeps its URL rules after another caller of the instance clears its hooks', () => {
    const purify = DOMPurify(window)
    sanitizeHTML(purify, '<p>first</p>')
    purify.removeAllHooks()
    const out = parse(sanitizeHTML(purify, `<img src="${remote}/pixel.png?leak=what-the-text-chose" alt="p">`))
    expect(out.querySelector('img')).toBeNull()
  })

  it('keeps its URL rules after another caller adds a hook, sanitizes and pops it', () => {
    const purify = DOMPurify(window)
    // A caller's own add, sanitize, remove, around the kit's first call.
    purify.addHook('afterSanitizeAttributes', () => {})
    sanitizeHTML(purify, '<p>first</p>')
    purify.removeHook('afterSanitizeAttributes')
    const out = parse(sanitizeHTML(purify, `<img src="${remote}/pixel.png" alt="p">`))
    expect(out.querySelector('img')).toBeNull()
  })

  it('leaves no hook of its own on the instance', () => {
    const purify = DOMPurify(window)
    sanitizeHTML(purify, `<img src="${remote}/pixel.png" alt="p">`)
    const out = parse(purify.sanitize(`<a href="${remote}/">x</a>`, { USE_PROFILES: { html: true } }) as string)
    expect(out.querySelector('a')?.hasAttribute('target')).toBe(false)
  })
})
