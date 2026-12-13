<script setup lang="ts">
import { computed, ref } from 'vue'
import { ChevronDownIcon, ChevronRightIcon } from '@lucide/vue'
import { Badge } from '@/components/ui/badge'
import { aliasGroups, aliasSummary } from '@/lib/aliasList'

// A list of gateway aliases in a table cell that never makes the table
// scroll sideways: up to `limit` aliases as chips that wrap; more than
// that as a count with the number of each type, which opens into the
// chips grouped by type. "*" is every alias.
const props = withDefaults(defineProps<{
  names: string[]
  // types maps an alias to its type (messages, chat, embedding, rerank).
  types?: Record<string, string>
  // total is the number of aliases the gateway has, so a list of all of
  // them says so.
  total?: number
  limit?: number
}>(), { types: () => ({}), total: 0, limit: 5 })

const open = ref(false)
const every = computed(() => props.names.includes('*'))
const sorted = computed(() => [...props.names].sort())
const long = computed(() => props.names.length > props.limit)
const summary = computed(() => aliasSummary(props.names, props.types, props.total))
const groups = computed(() => aliasGroups(props.names, props.types))
</script>

<template>
  <div class="max-w-2xl min-w-48 whitespace-normal" data-slot="alias-list">
    <Badge v-if="every" variant="secondary">Every alias</Badge>
    <span v-else-if="!names.length" class="text-muted-foreground">none</span>

    <div v-else-if="!long" class="flex flex-wrap gap-1">
      <Badge v-for="n in sorted" :key="n" variant="outline" class="font-mono font-normal">{{ n }}</Badge>
    </div>

    <template v-else>
      <button
        type="button" class="flex items-center gap-1.5 rounded-md text-left hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:outline-none"
        :aria-expanded="open" @click.stop="open = !open"
      >
        <component :is="open ? ChevronDownIcon : ChevronRightIcon" class="size-3.5 shrink-0 text-muted-foreground" />
        <span class="font-medium">{{ summary.label }}</span>
        <span v-if="summary.types" class="text-xs text-muted-foreground">{{ summary.types }}</span>
      </button>
      <div v-if="open" class="mt-2 space-y-1.5 pl-5">
        <div v-for="g in groups" :key="g.type" class="grid grid-cols-[5rem_1fr] items-start gap-2">
          <span class="pt-0.5 text-xs text-muted-foreground">{{ g.type }}</span>
          <div class="flex flex-wrap gap-1">
            <Badge v-for="n in g.names" :key="n" variant="outline" class="font-mono font-normal">{{ n }}</Badge>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
