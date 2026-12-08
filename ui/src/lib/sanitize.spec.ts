// @vitest-environment jsdom
// jsdom's DOMParser parses as a browser does, so what DOMPurify removes is
// asserted here (happy-dom's keeps a script element in place).
import { describe, expect, it } from 'vitest'
import DOMPurify from 'dompurify'
import { isAllowedClass, isAllowedHref, isLocalSource, sanitizeHTML, SANITIZE_CONFIG } from './sanitize'

function parse(html: string): HTMLElement {
  const div = document.createElement('div')
  div.innerHTML = html
  return div
}

// Every URL an element of the result would fetch on its own when shown.
function fetchedURLs(root: HTMLElement): string[] {
  const out: string[] = []
  for (const el of root.querySelectorAll('*')) {
    for (const name of ['src', 'srcset', 'poster', 'background', 'style']) {
      const v = el.getAttribute(name)
      if (v !== null) out.push(`${el.tagName.toLowerCase()}[${name}]=${v}`)
    }
  }
  return out
}

describe('sanitizeHTML', () => {
  const remote = 'https://elsewhere.example.com'

  it('removes script, event handlers, javascript: links and frames', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      '<p>text<script>alert(1)</script></p>',
      '<img src="/x.png" onerror="alert(2)">',
      '<a href="javascript:alert(3)">a</a>',
      '<a href=" JAVASCRIPT:alert(4)">b</a>',
      '<iframe src="https://elsewhere.example.com/"></iframe>',
      '<svg><script>alert(5)</script></svg>',
    ].join('')))
    expect(out.querySelector('script, iframe, svg')).toBeNull()
    expect(out.innerHTML).not.toMatch(/onerror|javascript:|alert/i)
    for (const a of out.querySelectorAll('a')) expect(a.hasAttribute('href')).toBe(false)
  })

  it('keeps no style sheet, style attribute, form or form control', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      `<style>#outside{outline:3px solid red} .x{background:url(${remote}/css)}</style>`,
      `<div class="x" style="background-image:url(${remote}/attr)">styled</div>`,
      `<form action="${remote}/form" method="get"><input name="password" type="password"><button type="submit">Sign in</button>`,
      '<select><option>a</option></select><textarea>t</textarea></form>',
      `<table background="${remote}/table.png"><tr><td>cell</td></tr></table>`,
    ].join('')))
    expect(out.querySelector('style, form, input, button, select, option, textarea')).toBeNull()
    expect(out.querySelector('[style]')).toBeNull()
    expect(fetchedURLs(out)).toEqual([])
    expect(out.textContent).toContain('styled')
    expect(out.innerHTML).not.toContain(remote)
  })

  // An open dialog is placed by the browser's own style outside the text's
  // box, over the page: no class is needed to lay it over the console.
  it('keeps no dialog, open or popover', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      '<dialog open class="fixed inset-0"><p>Session expired</p><a href="https://example.com/">sign in</a></dialog>',
      '<details open><summary>s</summary>kept</details>',
      '<div popover>over</div>',
    ].join('')))
    expect(out.querySelector('dialog')).toBeNull()
    expect(out.querySelector('[open], [popover]')).toBeNull()
    expect(out.textContent).toContain('kept')
  })

  it('keeps only the classes a renderer adds', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      '<div class="fixed inset-0 z-50 bg-background">Session expired.</div>',
      '<pre><code class="language-go hljs fixed">package main</code></pre>',
      '<span class="hljs-keyword z-50">func</span>',
      '<span class="cm-lp-wikilink inset-0" data-wikilink="Note">Note</span>',
      '<a class="fixed" href="https://example.com/">a link</a>',
    ].join('')))
    const div = out.querySelector('div')
    expect(div?.hasAttribute('class')).toBe(false)
    expect(out.querySelector('code')?.getAttribute('class')).toBe('language-go hljs')
    expect(out.querySelector('span.hljs-keyword')?.getAttribute('class')).toBe('hljs-keyword')
    const wikilink = out.querySelector('span[data-wikilink]')
    expect(wikilink?.getAttribute('class')).toBe('cm-lp-wikilink')
    expect(out.querySelector('a')?.hasAttribute('class')).toBe(false)
    expect(out.querySelector('.fixed, .inset-0, .z-50, .bg-background')).toBeNull()
  })

  it('shows a remote image as a link to it and fetches nothing', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      `<p><img src="${remote}/img?leak=1" alt="pixel"></p>`,
      `<p><img src="//elsewhere.example.com/raw.png"></p>`,
      `<p><img src="\\\\elsewhere.example.com/slashes.png" alt="slashes"></p>`,
      `<p><img src="/local.png" srcset="${remote}/2x.png 2x" alt="local"></p>`,
      '<p><img src="data:image/png;base64,iVBORw0KGgo=" alt="inline"></p>',
      `<video src="${remote}/v.mp4" poster="${remote}/p.png"></video>`,
      `<audio src="${remote}/a.mp3"></audio>`,
    ].join('')))
    const imgs = [...out.querySelectorAll('img')].map(i => i.getAttribute('src'))
    expect(imgs).toEqual(['/local.png', 'data:image/png;base64,iVBORw0KGgo='])
    expect(out.querySelector('[srcset], video[src], video[poster], audio[src]')).toBeNull()
    const links = [...out.querySelectorAll('a')]
    expect(links.map(a => [a.getAttribute('href'), a.textContent])).toEqual([
      [`${remote}/img?leak=1`, 'pixel'],
      ['//elsewhere.example.com/raw.png', '//elsewhere.example.com/raw.png'],
      ['\\\\elsewhere.example.com/slashes.png', 'slashes'],
    ])
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
  })

  it('keeps http, https, mailto, same-origin and fragment links, each in a new tab', () => {
    const out = parse(sanitizeHTML(DOMPurify, [
      '<a href="https://example.com/a">1</a>',
      '<a href="http://example.com/b">2</a>',
      '<a href="mailto:someone@example.com">3</a>',
      '<a href="/knowledge?doc=1">4</a>',
      '<a href="#section">5</a>',
      '<a href="ftp://example.com/c">6</a>',
      '<a href="tel:+10000000000">7</a>',
      '<a href="data:text/html,hi">8</a>',
      '<a href="https://example.com/d" target="_self" rel="opener">9</a>',
    ].join('')))
    const links = [...out.querySelectorAll('a')]
    expect(links.map(a => a.getAttribute('href'))).toEqual([
      'https://example.com/a', 'http://example.com/b', 'mailto:someone@example.com', '/knowledge?doc=1', '#section',
      null, null, null, 'https://example.com/d',
    ])
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
  })

  it('leaves the DOMPurify instance as it was for other callers', () => {
    sanitizeHTML(DOMPurify, '<p>prime the hooks</p>')
    const plain = DOMPurify.sanitize(`<a href="ftp://example.com/x">x</a><img src="${remote}/y.png">`)
    expect(plain).toContain('ftp://example.com/x')
    expect(plain).toContain(`<img src="${remote}/y.png">`)
    expect(plain).not.toContain('target=')
  })

  it('exports one frozen configuration', () => {
    expect(Object.isFrozen(SANITIZE_CONFIG)).toBe(true)
    expect(SANITIZE_CONFIG.FORBID_TAGS).toEqual(['style', 'form', 'input', 'button', 'select', 'textarea', 'option', 'dialog'])
    expect(SANITIZE_CONFIG.FORBID_ATTR).toContain('style')
  })
})

describe('the URL rules', () => {
  it('allows the renderers\' classes alone', () => {
    for (const name of ['language-go', 'language-c++', 'hljs', 'hljs-string', 'cm-lp-wikilink']) {
      expect(isAllowedClass(name)).toBe(true)
    }
    for (const name of ['fixed', 'inset-0', 'z-50', 'bg-background', 'language-', 'hljs-', 'cm-lp-', 'xhljs', 'cm-lp']) {
      expect(isAllowedClass(name)).toBe(false)
    }
  })

  it('tells local image sources from remote ones', () => {
    expect(isLocalSource('/a.png')).toBe(true)
    expect(isLocalSource('a.png')).toBe(true)
    expect(isLocalSource(`${location.origin}/a.png`)).toBe(true)
    expect(isLocalSource('data:image/svg+xml;base64,AAAA')).toBe(true)
    expect(isLocalSource('data:text/html,hi')).toBe(false)
    expect(isLocalSource('https://elsewhere.example.com/a.png')).toBe(false)
    expect(isLocalSource('//elsewhere.example.com/a.png')).toBe(false)
    expect(isLocalSource('/\\elsewhere.example.com/a.png')).toBe(false)
  })

  it('allows the link schemes alone', () => {
    expect(isAllowedHref('https://example.com')).toBe(true)
    expect(isAllowedHref('#top')).toBe(true)
    expect(isAllowedHref('mailto:a@example.com')).toBe(true)
    expect(isAllowedHref('javascript:alert(1)')).toBe(false)
    expect(isAllowedHref('java\tscript:alert(1)')).toBe(false)
    expect(isAllowedHref('vbscript:x')).toBe(false)
  })
})
