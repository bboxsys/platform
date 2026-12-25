<script setup lang="ts">
import { onErrorCaptured, ref, watch, type Component } from 'vue'

// One fenced block of a reply drawn by the host's component for its
// language (AssistantBlocks). The component is the host's and its source
// the model's: when it throws while it renders, or there is none, the block
// is shown as the code it is, and the rest of the reply stands.
const props = defineProps<{
  is?: Component
  source: string
  lang: string
}>()

const failed = ref(false)
watch(() => [props.is, props.source], () => { failed.value = false })
onErrorCaptured(() => {
  failed.value = true
  return false
})
</script>

<template>
  <pre
    v-if="failed || !is" class="my-2 overflow-x-auto rounded-md bg-muted px-3 py-2 text-xs" data-slot="assistant-block-failed"
  ><code>{{ source }}</code></pre>
  <div v-else class="my-2" data-slot="assistant-block" :data-lang="lang">
    <component :is="is" :source="source" :lang="lang" />
  </div>
</template>
