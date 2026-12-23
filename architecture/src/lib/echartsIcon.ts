// A registry icon as echarts graphic elements, for drawing a glyph inside a
// custom series item. The icon's 24-unit box is centered on (cx, cy).
import { iconNode, type IconName } from '@/lib/icons'

type Shape = Record<string, unknown>

const num = (v: unknown) => Number(v ?? 0)

function child(tag: string, a: Record<string, unknown>): { type: string; shape: Shape } | null {
  switch (tag) {
    case 'path': return { type: 'path', shape: { pathData: String(a.d) } }
    case 'circle': return { type: 'circle', shape: { cx: num(a.cx), cy: num(a.cy), r: num(a.r) } }
    case 'line': return { type: 'line', shape: { x1: num(a.x1), y1: num(a.y1), x2: num(a.x2), y2: num(a.y2) } }
    case 'rect': return { type: 'rect', shape: { x: num(a.x), y: num(a.y), width: num(a.width), height: num(a.height), r: num(a.rx) } }
    case 'polyline': return {
      type: 'polyline',
      shape: { points: String(a.points).trim().split(/\s+/).map(pair => pair.split(',').map(Number)) },
    }
    default: return null
  }
}

export function iconGraphic(name: IconName, cx: number, cy: number, size: number, stroke: string) {
  const scale = size / 24
  return {
    type: 'group',
    x: cx - size / 2,
    y: cy - size / 2,
    scaleX: scale,
    scaleY: scale,
    silent: true,
    children: iconNode(name)
      .map(([tag, attrs]) => child(tag, attrs as Record<string, unknown>))
      .filter(c => c !== null)
      .map(c => ({
        ...c,
        silent: true,
        style: { fill: 'none', stroke, lineWidth: 2, lineCap: 'round', lineJoin: 'round', strokeNoScale: true },
      })),
  }
}
