<script setup lang="ts">
import { computed } from 'vue'
import { LEGEND_KINDS, KIND_LABEL, KIND_TILE } from '@/lib/kinds'
import type { Kind } from '@/model/types'

// What the node colors and marks mean. Hovering a kind dims the others on
// the diagram. Only the kinds and states present in the view are listed.
const props = defineProps<{
  kinds: Kind[]
  optional: boolean
  planned: boolean
}>()

const emit = defineEmits<{ focus: [kind: Kind | null] }>()

const shown = computed(() => LEGEND_KINDS.filter(k => props.kinds.includes(k)))
</script>

<template>
  <ul
    class="flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-md border bg-card/90 px-3 py-2 text-[11px] text-muted-foreground backdrop-blur"
    aria-label="Legend"
  >
    <li
      v-for="k in shown"
      :key="k"
      class="flex cursor-default items-center gap-1.5 hover:text-foreground"
      @mouseenter="emit('focus', k)"
      @mouseleave="emit('focus', null)"
    >
      <span class="inline-block size-3 border-[1.5px]" :class="[KIND_TILE[k], k === 'person' ? 'rounded-full' : 'rounded-[3px]']" />
      {{ KIND_LABEL[k] }}
    </li>
    <li v-if="optional" class="flex items-center gap-1.5">
      <span class="inline-block size-2.5 rounded-full border-[1.5px] border-muted-foreground" />
      Off until configured
    </li>
    <li v-if="planned" class="flex items-center gap-1.5">
      <span class="inline-block size-3 rounded-[3px] border-[1.5px] border-dashed border-muted-foreground" />
      Planned
    </li>
  </ul>
</template>
