<script setup lang="ts">
import { TONE_DOT } from '@bboxsys/ui'
import type { Detail, Status } from '@/model/types'
import { KIND_TILE, STATUS_LABEL } from '@/lib/kinds'
import AppIcon from '@/components/AppIcon.vue'

// The inspector's title block: what was selected, what kind of thing it is,
// and its state.
defineProps<{ detail: Detail }>()

// A state is a dot and a word. `on` is the rule, so it says nothing.
const STATUS_DOT: Record<Status, string> = {
  on: TONE_DOT.good,
  optional: 'border-[1.5px] border-muted-foreground',
  planned: TONE_DOT.muted,
}
</script>

<template>
  <div class="flex items-center gap-3">
    <span
      class="flex size-9 shrink-0 items-center justify-center rounded-lg border"
      :class="KIND_TILE[detail.kind ?? 'zone']"
    >
      <AppIcon :name="detail.icon" class="size-[18px]" />
    </span>
    <div class="min-w-0">
      <h2 class="truncate text-base font-semibold leading-tight" :title="detail.title">{{ detail.title }}</h2>
      <p class="mt-0.5 flex items-center gap-1.5 truncate text-xs text-muted-foreground">
        <span class="truncate">{{ detail.eyebrow }}</span>
        <template v-if="detail.status && detail.status !== 'on'">
          <span aria-hidden="true">&middot;</span>
          <span class="inline-block size-2 shrink-0 rounded-full" :class="STATUS_DOT[detail.status]" />
          <span>{{ STATUS_LABEL[detail.status] }}</span>
        </template>
      </p>
    </div>
  </div>
</template>
