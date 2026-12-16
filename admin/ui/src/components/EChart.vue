<script lang="ts">
// The ECharts build of the console's charts: the core with the line and
// bar series and the components they use, drawn as SVG (crisp text at a
// small size). Static named imports, so the bundle keeps only these.
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { SVGRenderer } from 'echarts/renderers'

echarts.use([BarChart, LineChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer])
</script>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'

// One chart: the option as given, set again whenever it changes (a theme
// switch rebuilds it upstream), resized with its box.
const props = defineProps<{ option: Record<string, unknown>; label: string }>()

const el = ref<HTMLDivElement | null>(null)
let chart: echarts.ECharts | null = null
let resize: ResizeObserver | null = null

onMounted(() => {
  if (!el.value) return
  chart = echarts.init(el.value, undefined, { renderer: 'svg' })
  chart.setOption(props.option, true)
  resize = new ResizeObserver(() => chart?.resize())
  resize.observe(el.value)
})
watch(() => props.option, o => chart?.setOption(o, true))
onBeforeUnmount(() => {
  resize?.disconnect()
  chart?.dispose()
  chart = null
})
</script>

<template>
  <div ref="el" role="img" :aria-label="label" class="h-full w-full" />
</template>
