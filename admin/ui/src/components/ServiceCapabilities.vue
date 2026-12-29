<script setup lang="ts">
import { Badge } from '@/components/ui/badge'
import { capabilityHint } from '@/lib/capabilities'

// What a service may do on the admin's routes and the gateway's, as badges
// whose hover text says what each opens. Read-only: the host's
// configuration gives a capability, and no route does.
defineProps<{ capabilities?: string[] | null }>()
</script>

<template>
  <span v-if="capabilities?.length" class="inline-flex flex-wrap gap-1" data-capabilities>
    <Badge v-for="c in capabilities" :key="c" variant="outline" class="font-mono font-normal" :title="capabilityHint(c)">{{ c }}</Badge>
  </span>
</template>
