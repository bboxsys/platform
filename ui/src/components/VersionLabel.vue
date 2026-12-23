<script setup lang="ts">
// The release a console runs, for its sidebar or footer: the version this
// tab was loaded from, with the commit and the build time as its tooltip.
// After an upgrade a tab left open reads "Reload for vX.Y.Z" instead, a dot
// and a word, and a click loads the new console. It shows nothing until
// the server has answered, and nothing at all against a server without the
// route. Nothing reloads by itself for a version alone.
import { useRunningVersion, versionDetail } from '../lib/buildVersion'

const props = withDefaults(defineProps<{
  // The server to ask; '' is the page's own origin.
  base?: string
}>(), { base: '' })

const { loaded, newer } = useRunningVersion(props.base)

function reload() {
  window.location.reload()
}

defineExpose({ loaded, newer })
</script>

<template>
  <span v-if="loaded" data-slot="version-label" class="text-xs text-muted-foreground">
    <button
      v-if="newer"
      type="button"
      data-slot="version-reload"
      class="inline-flex items-center gap-1.5 rounded-sm text-foreground outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50"
      :title="`This page runs ${loaded.version}. The server now runs ${newer.version}.`"
      @click="reload"
    >
      <span class="size-1.5 shrink-0 rounded-full bg-primary" aria-hidden="true" />
      Reload for {{ newer.version }}
    </button>
    <span v-else :title="versionDetail(loaded) || undefined">{{ loaded.version }}</span>
  </span>
</template>
