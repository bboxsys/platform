// Mermaid diagrams of the live preview (livePreview.ts). Mermaid
// is loaded on the first diagram, in a chunk of its own.
//
// A diagram is shown as an <img> of its SVG, from a data: URL: an image
// runs no script and fetches nothing, whatever the SVG holds, and the
// console's policy allows data: images. Mermaid runs with securityLevel
// strict and SVG text labels (no foreignObject), in a system font that
// the image can draw without loading one.

const FONT = 'ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif'
const CACHE_SIZE = 64

let loaded: Promise<typeof import('mermaid').default> | null = null
let configured = ''
let counter = 0
const cache = new Map<string, Promise<string>>()

export function isMermaid(info: string): boolean {
  return info.trim().split(/\s+/)[0]?.toLowerCase() === 'mermaid'
}

export function darkTheme(): boolean {
  return typeof document !== 'undefined' && document.documentElement.classList.contains('dark')
}

// The SVG with its size fixed to its viewBox, so the image has an
// intrinsic size: Mermaid writes width="100%" and a max-width style.
export function sizedSVG(svg: string): string {
  const doc = new DOMParser().parseFromString(svg, 'image/svg+xml')
  const root = doc.documentElement
  if (root.nodeName !== 'svg') throw new Error('not an SVG')
  const box = (root.getAttribute('viewBox') ?? '').trim().split(/[\s,]+/).map(Number)
  if (box.length === 4 && box.every(n => Number.isFinite(n)) && box[2]! > 0 && box[3]! > 0) {
    root.setAttribute('width', String(Math.ceil(box[2]!)))
    root.setAttribute('height', String(Math.ceil(box[3]!)))
    root.style.removeProperty('max-width')
  }
  return new XMLSerializer().serializeToString(root)
}

export function svgDataURL(svg: string): string {
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
}

// The diagram's image URL. Results are kept by source and theme.
export function renderMermaid(source: string, dark: boolean): Promise<string> {
  const key = `${dark ? 'd' : 'l'}\n${source}`
  const hit = cache.get(key)
  if (hit) return hit
  const out = draw(source, dark)
  cache.set(key, out)
  out.catch(() => cache.delete(key))
  if (cache.size > CACHE_SIZE) cache.delete(cache.keys().next().value!)
  return out
}

async function draw(source: string, dark: boolean): Promise<string> {
  loaded ??= import('mermaid').then(m => m.default)
  const mermaid = await loaded
  const theme = dark ? 'dark' : 'default'
  if (configured !== theme) {
    // Mermaid 11 reads flowchart.htmlLabels, which 13 no longer declares:
    // typed loosely, so that the kit compiles with either.
    const config: object = {
      startOnLoad: false,
      securityLevel: 'strict',
      theme,
      fontFamily: FONT,
      htmlLabels: false,
      flowchart: { htmlLabels: false },
    }
    mermaid.initialize(config)
    configured = theme
  }
  const { svg } = await mermaid.render(`lp-mermaid-${++counter}`, source)
  return svgDataURL(sizedSVG(svg))
}
