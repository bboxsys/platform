// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { isMermaid, sizedSVG, svgDataURL } from './mermaid'

describe('isMermaid', () => {
  it('reads the first word of the info string', () => {
    expect(isMermaid('mermaid')).toBe(true)
    expect(isMermaid(' Mermaid title="x"')).toBe(true)
    expect(isMermaid('mermaidx')).toBe(false)
    expect(isMermaid('')).toBe(false)
  })
})

describe('sizedSVG', () => {
  it('sizes the image to its viewBox', () => {
    const out = sizedSVG('<svg xmlns="http://www.w3.org/2000/svg" width="100%" style="max-width: 120.5px;" viewBox="0 0 120.5 80"><g/></svg>')
    const root = new DOMParser().parseFromString(out, 'image/svg+xml').documentElement
    expect(root.getAttribute('width')).toBe('121')
    expect(root.getAttribute('height')).toBe('80')
    expect(root.getAttribute('style') ?? '').not.toContain('max-width')
  })

  it('refuses what is not an SVG', () => {
    expect(() => sizedSVG('<html/>')).toThrow()
  })
})

describe('svgDataURL', () => {
  it('is a data: image, never a script', () => {
    expect(svgDataURL('<svg/>')).toBe('data:image/svg+xml;charset=utf-8,%3Csvg%2F%3E')
  })
})
