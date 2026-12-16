<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { CalendarIcon, CheckIcon, ChevronDownIcon } from '@lucide/vue'
import { PopoverContent, PopoverPortal, PopoverRoot, PopoverTrigger } from 'reka-ui'
import { Button } from '../ui/button'
import { Input } from '../ui/input'
import {
  customRangeProblem, dayOf, TIME_RANGE_PRESETS, timeRangeLabel, type TimeRange, type TimeRangePreset,
} from '../lib/timeRange'

// A time range: a preset that ends now, or a custom range of whole days.
// The button names the range (icon: a calendar icon alone, the range in
// its tooltip, for a toolbar); its panel lists the presets offered
// (presets, all by default) and a custom range, whose days are held
// between min (the earliest day the data reaches, YYYY-MM-DD) and today.
// A console's toolbar binds it to useTimeRange's range, which every view
// that filters by time reads. The pure parts are lib/timeRange.ts.
const props = withDefaults(defineProps<{
  modelValue: TimeRange
  presets?: TimeRangePreset[]
  min?: string
  icon?: boolean
}>(), { presets: undefined, min: undefined, icon: false })
const emit = defineEmits<{ 'update:modelValue': [value: TimeRange] }>()

const open = ref(false)
const options = computed(() => TIME_RANGE_PRESETS.filter(p => !props.presets || props.presets.includes(p.id)))
const label = computed(() => timeRangeLabel(props.modelValue))
const today = () => dayOf(new Date())

// The custom form starts from the range in effect: its days, or the
// preset's span ending today.
const from = ref('')
const to = ref('')
const problem = ref('')
watch(open, o => {
  if (!o) return
  problem.value = ''
  const r = props.modelValue
  if (r.preset === 'custom') {
    from.value = r.from
    to.value = r.to
    return
  }
  const span = options.value.find(p => p.id === r.preset)?.ms ?? 7 * 86400 * 1000
  const start = new Date(Date.now() - span)
  from.value = props.min && dayOf(start) < props.min ? props.min : dayOf(start)
  to.value = today()
})

function choose(id: TimeRangePreset) {
  emit('update:modelValue', { preset: id })
  open.value = false
}

function apply() {
  problem.value = customRangeProblem(from.value, to.value, new Date(), props.min)
  if (problem.value) return
  emit('update:modelValue', { preset: 'custom', from: from.value, to: to.value })
  open.value = false
}
</script>

<template>
  <PopoverRoot v-model:open="open">
    <PopoverTrigger as-child>
      <Button
        v-if="icon" variant="ghost" size="icon-sm" :aria-label="`Time range: ${label}`" :title="`Time range: ${label}`"
      >
        <CalendarIcon aria-hidden="true" />
      </Button>
      <Button v-else variant="outline" size="sm" :aria-label="`Time range: ${label}`">
        <CalendarIcon aria-hidden="true" />
        <span class="tabular-nums">{{ label }}</span>
        <ChevronDownIcon class="opacity-60" aria-hidden="true" />
      </Button>
    </PopoverTrigger>
    <PopoverPortal>
      <PopoverContent
        align="end" :side-offset="6"
        class="z-50 w-64 rounded-lg bg-popover p-1 text-sm text-popover-foreground shadow-md ring-1 ring-foreground/10"
      >
        <p v-if="icon" class="px-2 pt-1.5 pb-1 text-xs font-medium text-muted-foreground">{{ label }}</p>
        <div role="radiogroup" aria-label="Time range">
          <button
            v-for="p in options" :key="p.id" type="button" role="radio" :aria-checked="modelValue.preset === p.id"
            class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-accent hover:text-accent-foreground focus-visible:bg-accent focus-visible:outline-none"
            @click="choose(p.id)"
          >
            <CheckIcon class="size-4" :class="modelValue.preset === p.id ? '' : 'invisible'" aria-hidden="true" />
            {{ p.label }}
          </button>
        </div>
        <div class="my-1 h-px bg-border" />
        <form class="grid gap-2 px-2 pt-1 pb-2" @submit.prevent="apply">
          <div class="flex items-center gap-2 text-xs font-medium">
            <CheckIcon class="size-4" :class="modelValue.preset === 'custom' ? '' : 'invisible'" aria-hidden="true" />
            Custom range
          </div>
          <label class="grid gap-1 text-xs text-muted-foreground">
            From
            <Input v-model="from" type="date" :min="min" :max="today()" class="h-8" />
          </label>
          <label class="grid gap-1 text-xs text-muted-foreground">
            To
            <Input v-model="to" type="date" :min="min" :max="today()" class="h-8" />
          </label>
          <p v-if="problem" class="text-xs text-destructive" role="alert">{{ problem }}</p>
          <Button type="submit" size="sm">Apply</Button>
        </form>
      </PopoverContent>
    </PopoverPortal>
  </PopoverRoot>
</template>
