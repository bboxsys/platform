<script setup lang="ts">
import { computed } from 'vue'

// Text in which every http(s) address is a link that opens in a new tab.
const props = defineProps<{ text: string }>()

const URL = /https?:\/\/[^\s<>"']+/g
// Punctuation that ends a sentence, not an address.
const TRAILING = /[.,;:!?)\]]+$/

const parts = computed(() => {
  const out: { text: string; href?: string }[] = []
  let at = 0
  for (const match of props.text.matchAll(URL)) {
    const raw = match[0]
    const href = raw.replace(TRAILING, '')
    const start = match.index
    if (start > at) out.push({ text: props.text.slice(at, start) })
    out.push({ text: href, href })
    at = start + href.length
  }
  if (at < props.text.length) out.push({ text: props.text.slice(at) })
  return out
})
</script>

<template>
  <template v-for="(p, i) in parts" :key="i">
    <a
      v-if="p.href"
      :href="p.href"
      target="_blank"
      rel="noopener noreferrer"
      class="text-primary underline decoration-primary/40 underline-offset-2 hover:decoration-primary"
    >{{ p.text }}</a>
    <template v-else>{{ p.text }}</template>
  </template>
</template>
