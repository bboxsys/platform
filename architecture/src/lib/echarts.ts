// Modular echarts build: only the renderers, charts and components the app
// uses. Importing the full 'echarts' package costs about 1 MB in the bundle.
import * as echarts from 'echarts/core'
import { BarChart, CustomChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'

echarts.use([BarChart, CustomChart, GridComponent, TooltipComponent, CanvasRenderer])

export { echarts }
export type EChartsInstance = ReturnType<typeof echarts.init>

const ESCAPES: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }

// Tooltip formatters return HTML, so every label that goes into one is
// escaped first.
export function esc(text: string): string {
  return text.replace(/[&<>"']/g, c => ESCAPES[c] ?? c)
}
