<script setup lang="ts">
import { computed, ref } from 'vue'
import { useElementSize } from '@vueuse/core'
import { palette, themeEpoch, token } from '@bboxsys/ui'
import type { CellTone, MatrixArtifact, MatrixCell } from '@/model/types'
import type { IconName } from '@/lib/icons'
import { esc } from '@/lib/echarts'
import { iconGraphic } from '@/lib/echartsIcon'
import AppIcon from '@/components/AppIcon.vue'
import EChart from './EChart.vue'

// A who-may-do-what grid: rows against columns, each cell in one of a few
// states. A state is a fill plus a glyph, so it never rests on color alone.
// Clicking a cell or a row or column name selects it for the inspector.
const props = defineProps<{
  artifact: MatrixArtifact
  // `c:<row>|<col>`, `y:<row>` or `x:<col>`.
  selected: string | null
}>()

const emit = defineEmits<{ select: [key: string] }>()

const LEFT = 148
const TOP = 46
const ROW = 44

const wrap = ref<HTMLElement | null>(null)
const { width } = useElementSize(wrap)

const GLYPH: Record<CellTone, IconName | null> = { on: 'check', gated: 'user-check', planned: 'clock', off: null }

const cellWidth = computed(() => {
  const available = (width.value || 900) - LEFT - 8
  return Math.max(58, Math.min(104, Math.floor(available / props.artifact.cols.length)))
})
const chartWidth = computed(() => LEFT + cellWidth.value * props.artifact.cols.length + 8)
const chartHeight = computed(() => TOP + ROW * props.artifact.rows.length + 8)

const cellByKey = computed(() => {
  const map = new Map<string, MatrixCell>()
  for (const c of props.artifact.cells) map.set(`${c.row}|${c.col}`, c)
  return map
})

const stateById = computed(() => new Map(props.artifact.states.map(s => [s.id, s])))

// The states a legend lists: every one a cell can take, in the declared order.
const legend = computed(() => props.artifact.states)

function look(tone: CellTone) {
  const p = palette.value
  switch (tone) {
    case 'on': return { fill: p.series[0], stroke: p.series[0], dash: null, ink: '#ffffff' }
    case 'gated': return { fill: p.series[2], stroke: p.series[2], dash: null, ink: '#ffffff' }
    case 'planned': return { fill: p.card, stroke: p.muted, dash: [4, 3], ink: p.muted }
    case 'off': return { fill: token('--graph-zone'), stroke: token('--graph-zone'), dash: null, ink: p.muted }
  }
}

interface Item {
  value: [number, number]
  row: string
  col: string
  tone: CellTone
}

const items = computed<Item[]>(() =>
  props.artifact.rows.flatMap((r, ri) =>
    props.artifact.cols.map((c, ci) => {
      const cell = cellByKey.value.get(`${r.id}|${c.id}`)
      const tone = stateById.value.get(cell?.state ?? props.artifact.empty)?.tone ?? 'off'
      return { value: [ci, ri] as [number, number], row: r.id, col: c.id, tone }
    }),
  ),
)

function isPicked(item: Item): boolean {
  const s = props.selected
  if (!s) return false
  return s === `c:${item.row}|${item.col}` || s === `y:${item.row}` || s === `x:${item.col}`
}

const option = computed(() => {
  void themeEpoch.value
  const p = palette.value
  const a = props.artifact
  const data = items.value

  return {
    animation: false,
    grid: { left: LEFT, right: 8, top: TOP, bottom: 8 },
    xAxis: {
      type: 'category',
      position: 'top',
      data: a.cols.map(c => c.label),
      triggerEvent: true,
      axisLine: { show: false },
      axisTick: { show: false },
      splitLine: { show: false },
      axisLabel: { color: p.ink, fontSize: 11, interval: 0, width: cellWidth.value - 8, overflow: 'break', lineHeight: 13 },
    },
    yAxis: {
      type: 'category',
      inverse: true,
      data: a.rows.map(r => r.label),
      triggerEvent: true,
      axisLine: { show: false },
      axisTick: { show: false },
      splitLine: { show: false },
      axisLabel: { color: p.ink, fontSize: 12, width: LEFT - 16, overflow: 'truncate' },
    },
    tooltip: {
      trigger: 'item',
      className: 'themed-tooltip',
      textStyle: { color: 'inherit', fontSize: 12 },
      extraCssText: 'border-radius: 6px; max-width: 300px; white-space: normal;',
      formatter: (params: { dataIndex: number }) => {
        const item = data[params.dataIndex]
        if (!item) return ''
        const row = a.rows.find(r => r.id === item.row)
        const col = a.cols.find(c => c.id === item.col)
        const cell = cellByKey.value.get(`${item.row}|${item.col}`)
        const state = stateById.value.get(cell?.state ?? a.empty)
        return `<strong>${esc(state?.label ?? '')}</strong>`
          + `<div style="opacity:.7;font-size:11px">${esc(row?.label ?? '')} / ${esc(col?.label ?? '')}</div>`
          + `<div style="margin-top:4px;line-height:1.35">${esc(cell?.summary ?? a.emptySummary)}</div>`
      },
    },
    series: [{
      type: 'custom',
      data,
      encode: { x: 0, y: 1 },
      renderItem: (params: { dataIndex: number }, api: { coord: (v: number[]) => number[]; size: (v: number[]) => number[] }) => {
        const item = data[params.dataIndex]
        if (!item) return null
        const [cx, cy] = api.coord(item.value) as [number, number]
        const [w, h] = api.size([1, 1]) as [number, number]
        const style = look(item.tone)
        const picked = isPicked(item)
        const glyph = GLYPH[item.tone]
        // A 2px surface gap on every side separates the cells.
        const children: unknown[] = [{
          type: 'rect',
          shape: { x: cx - w / 2 + 2, y: cy - h / 2 + 2, width: w - 4, height: h - 4, r: 5 },
          style: {
            fill: style.fill,
            stroke: picked ? p.primary : style.stroke,
            lineWidth: picked ? 2.5 : 1,
            lineDash: picked ? null : style.dash,
          },
          emphasis: { style: { stroke: p.primary, lineWidth: 2 } },
        }]
        if (glyph) children.push(iconGraphic(glyph, cx, cy, 16, style.ink))
        return { type: 'group', children }
      },
    }],
  }
})

function pick(params: Record<string, unknown>) {
  const a = props.artifact
  if (params.componentType === 'series') {
    const item = items.value[params.dataIndex as number]
    if (item) emit('select', `c:${item.row}|${item.col}`)
  } else if (params.componentType === 'xAxis') {
    const col = a.cols.find(c => c.label === params.value)
    if (col) emit('select', `x:${col.id}`)
  } else if (params.componentType === 'yAxis') {
    const row = a.rows.find(r => r.label === params.value)
    if (row) emit('select', `y:${row.id}`)
  }
}

const SWATCH: Record<CellTone, string> = {
  on: 'bg-chart-1 text-white border-chart-1',
  gated: 'bg-chart-3 text-white border-chart-3',
  planned: 'bg-card text-muted-foreground border-dashed border-muted-foreground',
  off: 'bg-graph-zone text-muted-foreground border-graph-zone-border',
}
</script>

<template>
  <div ref="wrap" class="flex size-full min-h-0 flex-col gap-4 overflow-auto p-6">
    <ul class="flex flex-wrap items-center gap-x-5 gap-y-2 text-xs text-muted-foreground">
      <li v-for="s in legend" :key="s.id" class="flex items-center gap-2">
        <span class="flex size-5 items-center justify-center rounded border" :class="SWATCH[s.tone]">
          <AppIcon v-if="GLYPH[s.tone]" :name="GLYPH[s.tone]!" class="size-3" />
        </span>
        {{ s.label }}
      </li>
    </ul>
    <div class="shrink-0" :style="{ width: chartWidth + 'px', height: chartHeight + 'px' }">
      <EChart :option="option" @pick="pick" />
    </div>
  </div>
</template>
