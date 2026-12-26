<script setup lang="ts">
import { computed } from 'vue'
import { Badge } from '@/components/ui/badge'
import { GROUPS_HINT } from '@/lib/budgets'

// A user's groups at the sign-in provider, as compact badges: the first
// few, and how many more, which the hover text names. Read-only.
const props = withDefaults(defineProps<{ groups?: string[] | null; max?: number }>(), { max: 3 })

const all = computed(() => props.groups ?? [])
const shown = computed(() => all.value.slice(0, props.max))
const more = computed(() => all.value.slice(props.max))
</script>

<template>
  <span v-if="all.length" class="inline-flex flex-wrap gap-1" data-groups :title="GROUPS_HINT">
    <Badge v-for="g in shown" :key="g" variant="outline" class="max-w-48 font-normal"><span class="truncate" :title="g">{{ g }}</span></Badge>
    <Badge v-if="more.length" variant="outline" class="font-normal" :title="more.join(', ')">+{{ more.length }}</Badge>
  </span>
</template>
