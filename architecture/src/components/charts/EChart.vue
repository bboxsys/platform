<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useResizeObserver } from '@vueuse/core'
import { echarts, type EChartsInstance } from '@/lib/echarts'

// Thin wrapper around an echarts instance: renders `option`, re-renders on
// change, resizes with its container, and passes clicks up. A click's params
// are echarts' own; the chart component that owns the option interprets them.
const props = defineProps<{ option: Record<string, unknown> }>()
const emit = defineEmits<{ pick: [params: Record<string, unknown>] }>()

const el = ref<HTMLElement | null>(null)
const chart = shallowRef<EChartsInstance | null>(null)

function render() {
  if (!el.value) return
  if (!chart.value) {
    chart.value = echarts.init(el.value)
    chart.value.on('click', params => emit('pick', params as unknown as Record<string, unknown>))
  }
  chart.value.setOption(props.option, true)
}

onMounted(render)
watch(() => props.option, render)
useResizeObserver(el, () => chart.value?.resize())
onBeforeUnmount(() => {
  chart.value?.dispose()
  chart.value = null
})
</script>

<template>
  <div ref="el" class="size-full" />
</template>
