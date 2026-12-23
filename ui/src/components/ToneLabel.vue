<script setup lang="ts">
import { TONE_DOT, TONE_TEXT, type Tone } from '../theme/tone'

// A state as a dot and a word, never color alone. The kit's own, not in the
// barrel.
defineProps<{ tone: Tone; label: string }>()
</script>

<template>
  <span class="inline-flex items-center gap-1.5 whitespace-nowrap" :class="TONE_TEXT[tone]">
    <span class="size-2 shrink-0 rounded-full" :class="TONE_DOT[tone]" aria-hidden="true" />{{ label }}
  </span>
</template>
