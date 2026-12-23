<script setup lang="ts">
import { computed } from 'vue'
import { ApiKeysCard, type APIKeyOwner } from '@bboxsys/ui'
import { useSessionStore } from '@/stores/session'

// Every API key of the account, its users' and its services': an
// administrator lists and revokes them here. A key is made by its holder
// (Profile) or, for a service, on the Services tab.
const props = defineProps<{ accountId: string }>()
const session = useSessionStore()

// Only a super administrator may name an account other than its own.
const owner = computed<APIKeyOwner>(() =>
  session.isSuperAdmin ? { kind: 'account', accountId: props.accountId } : { kind: 'account' },
)
</script>

<template>
  <ApiKeysCard :key="accountId" :session="session" :owner="owner" title="Account API keys" max-height="60vh" />
</template>
