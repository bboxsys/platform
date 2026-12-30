<script setup lang="ts">
// The offer to load the page again once a service moved to another host or
// port. The browser holds an open page to the addresses that were good when it
// was loaded and refuses every request to another, so the views of that
// service fail until then. A console mounts it once beside its AppNoticeBand;
// `inline` is for a page without a band (LoginCard has it). Nothing reloads by
// itself: the page may hold a draft.
import type { SessionStore } from '../session/createSessionStore'
import AppNotice from './AppNotice.vue'

defineProps<{
  session: Pick<SessionStore, 'movedServices'>
  inline?: boolean
}>()

function reload() {
  window.location.reload()
}
</script>

<template>
  <AppNotice v-if="session.movedServices?.length" tone="warn" :inline="inline">
    <span :title="session.movedServices.join(', ')">A service moved to another address. This page reaches it once it is loaded again.</span>
    <button
      type="button"
      data-slot="moved-service-reload"
      class="ml-2 rounded-sm font-medium underline outline-none focus-visible:ring-3 focus-visible:ring-ring/50"
      @click="reload"
    >Reload</button>
  </AppNotice>
</template>
