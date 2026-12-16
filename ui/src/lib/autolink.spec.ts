// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest'
import DOMPurify from 'dompurify'
import { loadMarkdownEngine, splitSegments } from '../components/assistant/AssistantMarkdown.vue'
import { trimAddress } from './autolink'
import { isAllowedHref, sanitizeHTML, setAppLinkSchemes } from './sanitize'

function parse(html: string): HTMLElement {
  const div = document.createElement('div')
  div.innerHTML = html
  return div
}

async function render(text: string): Promise<HTMLElement> {
  const engine = await loadMarkdownEngine()
  return parse(splitSegments(engine, text).map(s => (s as { html: string }).html).join(''))
}

function links(root: HTMLElement): [string, string][] {
  return [...root.querySelectorAll('a')].map(a => [a.textContent ?? '', a.getAttribute('href') ?? ''])
}

const space = 'webexteams://im?space=0f6b2d1c-1111-4222-8333-944445555666'

afterEach(() => setAppLinkSchemes([]))

describe('setAppLinkSchemes', () => {
  it('keeps the app scheme links only once named', () => {
    const html = `<a href="${space}">s</a><a href="slack://channel?team=T1&amp;id=C1">c</a>`
    expect(parse(sanitizeHTML(DOMPurify, html)).querySelectorAll('a[href]')).toHaveLength(0)
    setAppLinkSchemes(['WebexTeams', 'slack'])
    const out = parse(sanitizeHTML(DOMPurify, html))
    expect(links(out)).toEqual([['s', space], ['c', 'slack://channel?team=T1&id=C1']])
    for (const a of out.querySelectorAll('a')) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
  })

  it('refuses schemes that run script or carry content, and changes nothing then', () => {
    setAppLinkSchemes(['sms'])
    for (const bad of ['javascript', 'JavaScript', 'data', 'vbscript', 'file', 'blob', 'about', 'http', 'sms:', '1x', '']) {
      expect(() => setAppLinkSchemes(['webexteams', bad])).toThrow()
    }
    expect(isAllowedHref('sms:+15550100')).toBe(true)
    expect(isAllowedHref(space)).toBe(false)
    expect(isAllowedHref('javascript:alert(1)')).toBe(false)
  })
})

describe('bare app addresses in Markdown', () => {
  it('stay text without app schemes', async () => {
    const out = await render(`The space: ${space}`)
    expect(links(out)).toEqual([])
    expect(out.textContent).toContain(space)
  })

  it('become links in prose, lists, tables, emphasis and quotes', async () => {
    setAppLinkSchemes(['webexteams', 'slack', 'sms'])
    const out = await render([
      `Open ${space}.`,
      '',
      `- item (${space})`,
      `- **${space}**`,
      '',
      '| a | b |',
      '|---|---|',
      `| ${space} | sms:+15550100 |`,
      '',
      `> slack://channel?team=T1&id=C1, then https://example.com/x`,
    ].join('\n'))
    expect(links(out)).toEqual([
      [space, space],
      [space, space],
      [space, space],
      [space, space],
      ['sms:+15550100', 'sms:+15550100'],
      ['slack://channel?team=T1&id=C1', 'slack://channel?team=T1&id=C1'],
      ['https://example.com/x', 'https://example.com/x'],
    ])
  })

  it('leave code, links and other schemes alone', async () => {
    setAppLinkSchemes(['webexteams'])
    const out = await render([
      `\`${space}\``,
      '',
      '```',
      space,
      '```',
      '',
      `[the space](${space}) and <${space}>`,
      '',
      'xwebexteams://im?space=1 and javascript:alert(1) and webexteams: alone',
    ].join('\n'))
    expect(out.querySelectorAll('code a, pre a')).toHaveLength(0)
    expect(links(out)).toEqual([['the space', space], [space, space]])
  })

  it('trims the punctuation of the sentence, not of the address', () => {
    expect(trimAddress('webexteams://im?space=a.')).toBe('webexteams://im?space=a')
    expect(trimAddress('webexteams://im?space=a),')).toBe('webexteams://im?space=a')
    expect(trimAddress('slack://x?q=(a)')).toBe('slack://x?q=(a)')
    expect(trimAddress('sms:+1555;')).toBe('sms:+1555')
  })
})
