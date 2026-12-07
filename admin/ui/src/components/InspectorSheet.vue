<script lang="ts">
// One line of an inspector: a label and its value. mono sets an id or a
// key in the monospace face; title is the hover text.
export interface Fact {
  label: string
  value?: string | number | null
  mono?: boolean
  title?: string
}
</script>

<script setup lang="ts">
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet'

// The detail of a row, opened beside the table: a heading, its facts, and
// anything the view adds in the default slot.
const open = defineModel<boolean>('open', { default: false })
// wide makes room for the tables a view puts in the slot.
defineProps<{ title: string; subtitle?: string; facts: Fact[]; wide?: boolean }>()

function shown(v: Fact['value']): string {
  return v === undefined || v === null || v === '' ? '-' : String(v)
}
</script>

<template>
  <Sheet v-model:open="open">
    <SheetContent class="w-full overflow-y-auto" :class="wide ? 'sm:max-w-2xl' : 'sm:max-w-md'">
      <SheetHeader>
        <SheetTitle class="break-all pr-8">{{ title }}</SheetTitle>
        <SheetDescription v-if="subtitle">{{ subtitle }}</SheetDescription>
      </SheetHeader>
      <dl class="grid grid-cols-[minmax(7rem,auto)_1fr] gap-x-4 gap-y-2 px-4 text-sm">
        <template v-for="f in facts" :key="f.label">
          <dt class="text-muted-foreground">{{ f.label }}</dt>
          <dd class="min-w-0 break-words" :class="f.mono ? 'font-mono text-xs leading-5' : ''" :title="f.title">{{ shown(f.value) }}</dd>
        </template>
      </dl>
      <div v-if="$slots.default" class="px-4 pb-4"><slot /></div>
    </SheetContent>
  </Sheet>
</template>
