<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import AssistantMarkdown from '../assistant/AssistantMarkdown.vue'

// A Markdown text rendered (AssistantMarkdown, which sanitizes it), with
// the code of a fenced block colored by its language as the editor colors
// it (codeHighlight.ts). AssistantMarkdown renders on its own schedule, so
// every change under the root is watched and each new <pre><code
// class="language-..."> is colored once; a fence with no language, or one
// not known, stays plain. The highlighter and a language's parser load on
// first use.
defineProps<{ text: string }>()
const emit = defineEmits<{
  // A plain click on a link of the text, as AssistantMarkdown reports it.
  link: [href: string, event: MouseEvent]
}>()

const root = ref<HTMLDivElement | null>(null)
const seen = new WeakSet<Element>()
let observer: MutationObserver | null = null
let pending = false

function scan() {
  pending = false
  const el = root.value
  if (!el) return
  for (const code of el.querySelectorAll<HTMLElement>('pre > code[class*="language-"]')) {
    if (seen.has(code)) continue
    seen.add(code)
    const cls = [...code.classList].find(c => c.startsWith('language-'))
    const info = cls ? cls.slice('language-'.length) : ''
    if (!info) continue
    import('./codeHighlight')
      .then(m => m.highlightCodeElement(code, info))
      .catch(() => {})
  }
}

function schedule() {
  if (pending) return
  pending = true
  queueMicrotask(scan)
}

onMounted(() => {
  if (!root.value) return
  observer = new MutationObserver(schedule)
  observer.observe(root.value, { childList: true, subtree: true })
  schedule()
})

onBeforeUnmount(() => {
  observer?.disconnect()
  observer = null
})
</script>

<template>
  <div ref="root" data-slot="markdown-view">
    <AssistantMarkdown :text="text" @link="(href, event) => emit('link', href, event)" />
  </div>
</template>
