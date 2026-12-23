<script setup lang="ts">
import { computed } from 'vue'
import { DataTable, type Column } from '@bboxsys/ui'
import type { ReferenceArtifact, ReferenceRow } from '@/model/types'
import LinkedText from '@/components/LinkedText.vue'

// Reference material as a table: ports, stores, configuration sections,
// commands. The first column names the row; a click opens the row in the
// inspector, which holds what the columns leave out. A web address in a cell
// is a link.
const props = defineProps<{
  artifact: ReferenceArtifact
  // `t:<row id>`.
  selected: string | null
}>()

const emit = defineEmits<{ select: [key: string] }>()

const columns = computed<Column<ReferenceRow>[]>(() => props.artifact.columns.map(c => ({
  key: c.key,
  label: c.label,
  sortable: true,
  value: (r: ReferenceRow) => r.cells[c.key] ?? '',
})))

const mono = computed(() => new Set(props.artifact.columns.filter(c => c.mono).map(c => c.key)))
const first = computed(() => props.artifact.columns[0]?.key)

const rowKey = (r: ReferenceRow) => r.id
const rowClass = (r: ReferenceRow) => (`t:${r.id}` === props.selected ? 'bg-accent' : '')
const pick = (r: ReferenceRow) => emit('select', `t:${r.id}`)

// A web address in a cell opens; it does not also select the row.
function stopOnLink(e: MouseEvent) {
  if ((e.target as HTMLElement | null)?.closest('a')) e.stopPropagation()
}
</script>

<template>
  <div class="h-full overflow-hidden px-6 py-4">
    <DataTable
      :columns="columns"
      :rows="artifact.rows"
      :row-key="rowKey"
      :row-class="rowClass"
      searchable
      search-placeholder="Filter"
      clickable
      @row-click="pick"
    >
      <template v-for="c in artifact.columns" :key="c.key" #[`cell-${c.key}`]="{ row }">
        <span
          :class="[mono.has(c.key) && 'font-mono text-xs', c.key === first && 'font-medium']"
          :title="c.key === first ? row.summary : undefined"
          @click="stopOnLink"
        ><LinkedText :text="row.cells[c.key] ?? ''" /></span>
      </template>
    </DataTable>
  </div>
</template>
