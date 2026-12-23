<script setup lang="ts">
import { computed } from 'vue'
import { palette, STATUS, themeEpoch } from '@bboxsys/ui'
import type { BarsArtifact, BarSeries } from '@/model/types'
import { esc } from '@/lib/echarts'
import EChart from './EChart.vue'

// Horizontal bars, one row per item, stacked when the view has several
// series. A series that is a state wears a status color; a plain measure
// wears the first series color. Clicking a segment or a row name selects it.
const props = defineProps<{
  artifact: BarsArtifact
  // `b:<row>|<series>` or `y:<row>`.
  selected: string | null
}>()

const emit = defineEmits<{ select: [key: string] }>()

const stacked = computed(() => props.artifact.series.length > 1)
const height = computed(() => props.artifact.rows.length * 42 + 56)

function fill(s: BarSeries): string {
  const p = palette.value
  if (s.tone === 'good') return STATUS.good
  if (s.tone === 'warn') return STATUS.warning
  if (s.tone === 'muted') return p.series[6]
  return p.series[0]
}

// Text inside a fill: white, except on the amber, which needs dark ink.
const ink = (s: BarSeries) => (s.tone === 'warn' ? '#0b0b0b' : '#ffffff')

const format = (v: number) => `${props.artifact.prefix ?? ''}${v}`

const option = computed(() => {
  void themeEpoch.value
  const p = palette.value
  const a = props.artifact

  return {
    animation: false,
    grid: { left: 8, right: 48, top: 8, bottom: 8, containLabel: true },
    xAxis: {
      type: 'value',
      minInterval: 1,
      axisLabel: { color: p.muted, fontSize: 11, formatter: (v: number) => format(v) },
      splitLine: { lineStyle: { color: p.grid } },
    },
    yAxis: {
      type: 'category',
      inverse: true,
      data: a.rows.map(r => r.label),
      triggerEvent: true,
      axisLine: { lineStyle: { color: p.axis } },
      axisTick: { show: false },
      axisLabel: { color: p.ink, fontSize: 12, margin: 12 },
    },
    tooltip: {
      trigger: 'axis',
      axisPointer: { type: 'shadow' },
      className: 'themed-tooltip',
      textStyle: { color: 'inherit', fontSize: 12 },
      extraCssText: 'border-radius: 6px;',
      formatter: (params: { dataIndex: number }[]) => {
        const row = a.rows[params[0]?.dataIndex ?? -1]
        if (!row) return ''
        const lines = a.series.flatMap(s => {
          const seg = row.segments.find(x => x.series === s.id)
          if (!seg || seg.value <= 0) return []
          return [`<div style="display:flex;align-items:center;gap:8px">`
            + `<span style="width:12px;height:2px;border-radius:1px;background:${fill(s)}"></span>`
            + `<strong>${esc(format(seg.value))}</strong>`
            + `<span style="opacity:.75">${esc(s.label)}</span></div>`]
        })
        return `<div style="font-weight:600;margin-bottom:4px">${esc(row.label)}</div>${lines.join('')}`
      },
    },
    series: a.series.map(s => ({
      name: s.label,
      type: 'bar',
      stack: 'total',
      barWidth: 20,
      itemStyle: { color: fill(s), borderColor: p.card, borderWidth: 1, borderRadius: 4 },
      emphasis: { itemStyle: { opacity: 0.85 } },
      label: {
        show: true,
        position: stacked.value ? 'inside' : 'right',
        color: stacked.value ? ink(s) : p.ink,
        fontSize: 11,
        fontWeight: 600,
        formatter: (v: { value: number | string }) => (Number(v.value) > 0 ? format(Number(v.value)) : ''),
      },
      data: a.rows.map(r => {
        const seg = r.segments.find(x => x.series === s.id)
        const value = seg && seg.value > 0 ? seg.value : '-'
        const picked = props.selected === `b:${r.id}|${s.id}` || props.selected === `y:${r.id}`
        return picked ? { value, itemStyle: { borderColor: p.primary, borderWidth: 2 } } : { value }
      }),
    })),
  }
})

function pick(params: Record<string, unknown>) {
  const a = props.artifact
  if (params.componentType === 'series') {
    const row = a.rows[params.dataIndex as number]
    const series = a.series[params.seriesIndex as number]
    if (row && series) emit('select', `b:${row.id}|${series.id}`)
  } else if (params.componentType === 'yAxis') {
    const row = a.rows.find(r => r.label === params.value)
    if (row) emit('select', `y:${row.id}`)
  }
}

const SWATCH: Record<string, string> = {
  good: 'bg-status-good',
  warn: 'bg-status-warn',
  muted: 'bg-chart-7',
}
</script>

<template>
  <div class="flex size-full min-h-0 flex-col gap-4 overflow-auto p-6">
    <ul v-if="stacked" class="flex flex-wrap items-center gap-x-5 gap-y-2 text-xs text-muted-foreground">
      <li v-for="s in artifact.series" :key="s.id" class="flex items-center gap-2">
        <span class="h-3 w-4 rounded-sm" :class="SWATCH[s.tone ?? ''] ?? 'bg-chart-1'" />
        {{ s.label }}
      </li>
      <li class="ml-auto">{{ artifact.unit }}</li>
    </ul>
    <div class="max-w-4xl shrink-0" :style="{ height: height + 'px' }">
      <EChart :option="option" @pick="pick" />
    </div>
  </div>
</template>
