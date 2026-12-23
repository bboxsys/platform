<script setup lang="ts">
import { ChevronLeftIcon, ChevronRightIcon } from '@lucide/vue'
import { Button } from '@/components/ui/button'

// Walks a flow one step at a time. The step's own text is in the inspector;
// this shows only where the reader is.
const props = defineProps<{
  count: number
  // The current step, from 0, or null before the first.
  current: number | null
  title: string | null
}>()

const emit = defineEmits<{ go: [index: number] }>()

function move(by: number) {
  const from = props.current ?? (by > 0 ? -1 : props.count)
  const next = Math.min(props.count - 1, Math.max(0, from + by))
  emit('go', next)
}
</script>

<template>
  <div class="flex items-center gap-1 rounded-md border bg-card/90 p-0.5 text-xs backdrop-blur" role="group" aria-label="Flow steps">
    <Button variant="ghost" size="icon-sm" title="Previous step" :disabled="current === 0" @click="move(-1)"><ChevronLeftIcon /></Button>
    <span class="min-w-28 px-1 text-center">
      <template v-if="current === null">
        <span class="text-muted-foreground">{{ count }} steps</span>
      </template>
      <template v-else>
        <span class="font-semibold tabular-nums">{{ current + 1 }}</span>
        <span class="text-muted-foreground tabular-nums"> / {{ count }}</span>
        <span v-if="title" class="ml-2">{{ title }}</span>
      </template>
    </span>
    <Button variant="ghost" size="icon-sm" title="Next step" :disabled="current === count - 1" @click="move(1)"><ChevronRightIcon /></Button>
  </div>
</template>
