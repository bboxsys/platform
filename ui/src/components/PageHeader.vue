<script setup lang="ts">
import { InfoIcon } from '@lucide/vue'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '../ui/tooltip'

// A page's header row under the app's toolbar, which already names the
// page: so title is for a page about one thing (an account, a user), whose
// name the toolbar does not carry, and is left out otherwise. detail is a
// line of that thing's data under its title. description says what the
// page is: it is not written on the page but behind an info mark at the
// upper right, after the actions (the default slot). A header with none of
// these draws nothing.
defineProps<{ title?: string; detail?: string; description?: string }>()
</script>

<template>
  <div
    v-if="title || detail || description || $slots.default"
    class="flex flex-wrap items-start gap-3 px-6 pt-4 pb-4"
    :class="title || detail ? 'justify-between' : 'justify-end'"
  >
    <div v-if="title || detail" class="min-w-0">
      <h2 v-if="title" class="text-lg font-semibold tracking-tight">{{ title }}</h2>
      <p v-if="detail" class="mt-0.5 text-sm text-muted-foreground">{{ detail }}</p>
    </div>
    <div class="flex flex-wrap items-center justify-end gap-2">
      <slot />
      <TooltipProvider v-if="description" :delay-duration="150">
        <Tooltip>
          <TooltipTrigger as-child>
            <button
              type="button" aria-label="About this page"
              class="inline-flex size-7 items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <InfoIcon class="size-4" aria-hidden="true" />
            </button>
          </TooltipTrigger>
          <TooltipContent side="bottom" align="end" class="max-w-xs text-left leading-relaxed">{{ description }}</TooltipContent>
        </Tooltip>
      </TooltipProvider>
    </div>
  </div>
</template>
