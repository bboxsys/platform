// @vitest-environment jsdom
import { markdown, markdownLanguage } from '@codemirror/lang-markdown'
import { EditorState } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cellHTML, livePreview } from './livePreview'
import { NotesSyntax } from './markdownSyntax'

const REMOTE = 'https://elsewhere.example.com'

function cell(text: string): HTMLElement {
  const td = document.createElement('td')
  td.innerHTML = cellHTML(text, true)
  return td
}

describe('cellHTML', () => {
  it('shows a remote image as a link, never as an image', () => {
    for (const text of [`![pixel](${REMOTE}/img?from=cell)`, `<img src="${REMOTE}/img?from=raw">`]) {
      const td = cell(text)
      expect(td.querySelector('img'), text).toBeNull()
      const a = td.querySelector('a')!
      expect(a.getAttribute('href')).toMatch(/^https:\/\/elsewhere\.example\.com\/img/)
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
  })

  it('keeps no style element, style attribute or form', () => {
    const td = cell(
      `<span style="background:url(${REMOTE}/css)">styled</span> <style>*{outline:3px solid red}</style>`
      + ` <form action="${REMOTE}/form"><input type="password"><button>Go</button></form>`,
    )
    expect(td.querySelector('style, form, input, button, [style]')).toBeNull()
    expect(td.innerHTML).not.toContain('elsewhere.example.com')
  })

  it('keeps no event handler or javascript: address', () => {
    const td = cell('<img src="/x.png" onerror="window.mark=1"> [j](javascript:window.mark=1) <a href="javascript:1">raw</a>')
    expect(td.innerHTML).not.toMatch(/onerror|javascript/i)
  })

  it('opens every link in a new tab', () => {
    const td = cell(`[a](${REMOTE}/a) <${REMOTE}/b> <a href="${REMOTE}/c">c</a>`)
    const links = Array.from(td.querySelectorAll('a'))
    expect(links).toHaveLength(3)
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
  })

  it('turns wiki links into spans the click handler knows', () => {
    const td = cell('see [[Some note|the note]] and **bold**')
    const span = td.querySelector<HTMLElement>('[data-wikilink]')!
    expect(span.dataset.wikilink).toBe('Some note')
    expect(span.textContent).toBe('the note')
    expect(td.querySelector('strong')?.textContent).toBe('bold')
  })

  it('keeps no class but cm-lp-wikilink, and that only on wiki-link spans', () => {
    const td = cell(`<div class="fixed inset-0 z-50 bg-background">Session expired. <a class="fixed" href="${REMOTE}/login">Sign in</a></div>`
      + ' <span class="fixed" data-wikilink="x">x</span> [[Some note]]'
      + ' <span class="cm-lp-h1 cm-lp-codeblock">big</span>'
      + ` <a class="cm-lp-wikilink" href="${REMOTE}/x">looks internal</a>`
      + ' <span class="cm-lp-wikilink">not a wiki link</span>'
      + ' <code class="language-ts hljs">x</code>')
    for (const el of Array.from(td.querySelectorAll('[class]'))) {
      expect(el.getAttribute('class'), el.outerHTML).toBe('cm-lp-wikilink')
      expect(el.matches('span[data-wikilink]'), el.outerHTML).toBe(true)
    }
    expect(td.querySelectorAll('.cm-lp-wikilink')).toHaveLength(2)
  })

  it('sanitizes what follows a remote image that the hook replaced', () => {
    const td = cell(`<img src="${REMOTE}/a.png" alt="a"><img src="/x.png" onerror="window.mark=1">`
      + `<a href="javascript:window.mark=1">j</a><span onclick="window.mark=1" style="color:red">s</span>`
      + `<img src="${REMOTE}/b.png"><video src="${REMOTE}/v.mp4" poster="${REMOTE}/p.png"><source src="${REMOTE}/s.mp4"></video>`)
    expect(td.innerHTML).not.toMatch(/onerror|onclick|javascript|style=/i)
    expect(td.querySelector('img[src^="http"], video[src], video[poster], source[src]')).toBeNull()
  })

  it('fetches no image whose address only looks like a path', () => {
    for (const src of ['/\\elsewhere.example.com/a.png', '/\t/elsewhere.example.com/a.png', ' //elsewhere.example.com/a.png', 'HTTPS://elsewhere.example.com/a.png']) {
      const td = cell(`<img src="${src}" alt="a">`)
      expect(td.querySelector('img'), src).toBeNull()
    }
  })

  it('escapes a wiki link that tries to close its attribute', () => {
    const td = cell('[[x" onmouseover="window.mark=1]]')
    const span = td.querySelector<HTMLElement>('[data-wikilink]')!
    expect(span.getAttributeNames().sort()).toEqual(['class', 'data-wikilink'])
    expect(td.querySelector('[onmouseover]')).toBeNull()
  })
})

describe('cellHTML without wiki links', () => {
  it('leaves [[x]] as text', () => {
    const td = document.createElement('td')
    td.innerHTML = cellHTML('see [[Some note|the note]] and **bold**')
    expect(td.textContent).toBe('see [[Some note|the note]] and bold')
    expect(td.querySelector('[data-wikilink]')).toBeNull()
  })

  it('takes a wiki link the text wrote as HTML for nothing', () => {
    const td = document.createElement('td')
    td.innerHTML = cellHTML('<span class="cm-lp-wikilink fixed" data-wikilink="x">x</span>')
    expect(td.querySelector('[data-wikilink], [class]')).toBeNull()
    expect(td.textContent).toBe('x')
  })
})

describe('the table widget', () => {
  let view: EditorView | null = null
  afterEach(() => {
    view?.destroy()
    view = null
    vi.restoreAllMocks()
  })

  function readOnlyTable(): HTMLElement {
    const doc = `| Name | Link |\n| --- | --- |\n| a | [site](${REMOTE}/a) ![p](${REMOTE}/p) |\n`
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    view = new EditorView({
      parent,
      state: EditorState.create({
        doc,
        extensions: [
          markdown({ base: markdownLanguage, extensions: [NotesSyntax] }),
          livePreview({ wikiLinks: true }),
          EditorState.readOnly.of(true),
        ],
      }),
    })
    const wrap = parent.querySelector<HTMLElement>('.cm-lp-table-wrap')
    expect(wrap).not.toBeNull()
    return wrap!
  }

  it('draws no remote image', () => {
    const wrap = readOnlyTable()
    expect(wrap.querySelector('img')).toBeNull()
    expect(wrap.querySelectorAll('a')).toHaveLength(2)
  })

  it('opens a link once, on the mousedown, and cancels the click that follows', () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const wrap = readOnlyTable()
    const a = wrap.querySelector('a')!
    const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 0 })
    a.dispatchEvent(down)
    expect(down.defaultPrevented).toBe(true)
    expect(open).toHaveBeenCalledTimes(1)
    expect(open).toHaveBeenCalledWith(`${REMOTE}/a`, '_blank', 'noopener,noreferrer')
    const click = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 })
    a.dispatchEvent(click)
    expect(click.defaultPrevented).toBe(true)
  })

  // A middle click is a mousedown with button 1 and then an auxclick: the
  // browser opens the anchor in a new tab, so the mousedown opens nothing.
  it('opens a link once on a middle click', () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const a = readOnlyTable().querySelector('a')!
    a.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 1 }))
    const aux = new MouseEvent('auxclick', { bubbles: true, cancelable: true, button: 1 })
    a.dispatchEvent(aux)
    const opened = open.mock.calls.length + (aux.defaultPrevented ? 0 : 1)
    expect(opened, 'window.open calls plus the auxclick default').toBe(1)
  })

  it('opens nothing on a right click', () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const a = readOnlyTable().querySelector('a')!
    a.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 2 }))
    expect(open).not.toHaveBeenCalled()
  })
})

describe('fenced code and diagrams', () => {
  let view: EditorView | null = null
  afterEach(() => {
    view?.destroy()
    view = null
    vi.restoreAllMocks()
  })

  function readOnly(doc: string): HTMLElement {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    view = new EditorView({
      parent,
      state: EditorState.create({
        doc,
        extensions: [
          markdown({ base: markdownLanguage, extensions: [NotesSyntax] }),
          livePreview({ wikiLinks: true }),
          EditorState.readOnly.of(true),
        ],
      }),
    })
    return parent
  }

  it('hides the fences and labels the language', () => {
    const parent = readOnly('Intro\n\n```toml\n[node]\nname = "work"\n```\n\nAfter\n')
    expect(parent.querySelector('.cm-content')!.textContent).not.toContain('```')
    expect(parent.querySelector('.cm-lp-fence-top .cm-lp-fence-lang')?.textContent).toBe('toml')
    expect(parent.querySelector('.cm-lp-fence-bottom')).not.toBeNull()
    expect(parent.querySelectorAll('.cm-lp-codeblock')).toHaveLength(2)
  })

  it('copies the code, without its fences, from the button', async () => {
    const writeText = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    const parent = readOnly('```toml\n[node]\nname = "work"\n```\n')
    const button = parent.querySelector<HTMLButtonElement>('.cm-lp-fence-top .cm-lp-copy')!
    button.click()
    await Promise.resolve()
    await Promise.resolve()
    expect(writeText).toHaveBeenCalledWith('[node]\nname = "work"')
    expect(button.dataset.state).toBe('done')
    expect(button.getAttribute('aria-label')).toBe('Copied')
    expect(button.querySelector('svg')).not.toBeNull()
  })

  it('keeps a block with no closing fence open to the end', () => {
    const parent = readOnly('```\ncode\nmore')
    expect(parent.querySelector('.cm-lp-fence-top')).not.toBeNull()
    expect(parent.querySelector('.cm-lp-fence-bottom')).toBeNull()
    expect(parent.querySelector('.cm-lp-codeblock-last')?.textContent).toBe('more')
  })

  it('replaces a mermaid block with its diagram', () => {
    const parent = readOnly('```mermaid\ngraph TD\n  A --> B\n```\n')
    expect(parent.querySelector('.cm-lp-mermaid')).not.toBeNull()
    expect(parent.querySelector('.cm-content')!.textContent).not.toContain('graph TD')
  })
})
