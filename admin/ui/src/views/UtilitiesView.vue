<script setup lang="ts">
import { ServiceApiExplorer, sessionOperationRule, type ApiOperation, type ApiService } from '@bboxsys/ui'
import { operationNeed, refusal } from '@/lib/access'
import { adminBase, useSessionStore } from '@/stores/session'

const session = useSessionStore()

// The admin service is same-origin and always listed first; the endpoint map
// already contains it, so it is excluded there to avoid a duplicate entry.
const ADMIN = 'admin_service'
const adminService: ApiService[] = [
  { name: ADMIN, baseUrl: adminBase(), specUrl: `${adminBase()}/api/v1/openapi.json` },
]

// The admin's own operations by what each asks for; another service's by the
// session alone, since only that service knows its rules.
const ofSession = sessionOperationRule(session)
function mayRun(o: ApiOperation): boolean | string {
  return o.service === ADMIN ? refusal(session, operationNeed(o.method, o.path)) || true : ofSession(o)
}
</script>

<template>
  <ServiceApiExplorer
    :session="session"
    :include="adminService"
    :exclude="[ADMIN, 'login_service', 'controller_service']"
    :may-run="mayRun"
  />
</template>
