<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { DownloadIcon, KeyRoundIcon, MoreHorizontalIcon, PlusIcon, Trash2Icon } from '@lucide/vue'
import { servicesApi, type ServiceRow } from '@/api/admin'
import { useAsync, errorMessage, saveText } from '@bboxsys/ui'
import type { Service } from '@bboxsys/ui'
import { fmtDay, shortKey } from '@bboxsys/ui'
import { DataTable, type Column } from '@bboxsys/ui'
import { ConfirmDialog, ApiKeysCard } from '@bboxsys/ui'
import ServiceCapabilities from '@/components/ServiceCapabilities.vue'
import WriteGate from '@/components/WriteGate.vue'
import { useSessionStore } from '@/stores/session'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'

const props = defineProps<{ accountId: string }>()
const router = useRouter()

const services = useAsync(() => servicesApi.list(props.accountId), [] as ServiceRow[])
onMounted(() => services.run())
// Another account's rows are never shown, or acted on, under this one.
watch(() => props.accountId, () => {
  services.data.value = []
  keysOpen.value = false
  confirmOpen.value = false
  services.run()
})

// Process and Capabilities are the product's configuration's, read-only
// here, and shown when a service of the account has one.
const inProcess = computed(() => services.data.value.some(s => s.process || s.capabilities?.length))
const columns = computed<Column<ServiceRow>[]>(() => [
  { key: 'name', label: 'Name', sortable: true },
  { key: 'roles', label: 'Roles', value: s => (s.roles ?? []).join(', ') },
  ...(inProcess.value
    ? [
        { key: 'process', label: 'Process', sortable: true, value: (s: ServiceRow) => s.process ?? '' },
        { key: 'capabilities', label: 'Capabilities', value: (s: ServiceRow) => (s.capabilities ?? []).join(', ') },
      ]
    : []),
  { key: 'publicKey', label: 'Public key', class: 'font-mono text-xs', value: s => shortKey(s.publicKey ?? '') },
  { key: 'created_at', label: 'Created', sortable: true, value: s => fmtDay(s.created_at) },
])

const session = useSessionStore()

// The API keys of one service: a key for a program belongs to a service
// identity and is made here, by an administrator of its account.
const keysOf = ref<Service | null>(null)
const keysOpen = ref(false)
function openKeys(s: Service) {
  keysOf.value = s
  keysOpen.value = true
}

const pendingDelete = ref<Service | null>(null)
const confirmOpen = ref(false)

async function doDelete() {
  if (!pendingDelete.value) return
  await servicesApi.remove(pendingDelete.value.id, props.accountId)
  toast.success(`Deleted service ${pendingDelete.value.name}`)
  services.run()
}

// The service's NATS credentials file (.creds), minted at the call and
// saved as the admin answers it.
async function downloadCreds(s: Service) {
  try {
    const file = await servicesApi.credentials(s.id, props.accountId)
    saveText(file.text, file.filename)
  } catch (e) {
    toast.error(errorMessage(e))
  }
}
</script>

<template>
  <DataTable
    :columns="columns"
    :rows="services.data.value"
    :row-key="s => s.id"
    :loading="services.loading.value"
    :error="services.error.value"
    empty-text="No service identities."
    search-placeholder="Filter services..."
  >
    <template #toolbar>
      <WriteGate needs="superAdministrator">
        <Button size="sm" @click="router.push(`/accounts/${accountId}/services/new`)"><PlusIcon /> New service</Button>
      </WriteGate>
    </template>
    <template #cell-roles="{ row }">
      <Badge v-for="r in row.roles" :key="r" variant="outline" class="mr-1 capitalize">{{ r }}</Badge>
    </template>
    <template #cell-capabilities="{ row }"><ServiceCapabilities :capabilities="row.capabilities" /></template>
    <template #actions="{ row }">
      <DropdownMenu>
        <DropdownMenuTrigger as-child>
          <Button variant="ghost" size="icon-sm" aria-label="Actions"><MoreHorizontalIcon /></Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem @click="downloadCreds(row)"><DownloadIcon /> Download credentials</DropdownMenuItem>
          <DropdownMenuItem @click="openKeys(row)"><KeyRoundIcon /> API keys</DropdownMenuItem>
          <WriteGate needs="superAdministrator" class="flex w-full">
            <DropdownMenuItem class="w-full" variant="destructive" @click="pendingDelete = row; confirmOpen = true"><Trash2Icon /> Delete</DropdownMenuItem>
          </WriteGate>
        </DropdownMenuContent>
      </DropdownMenu>
    </template>
  </DataTable>

  <Dialog v-model:open="keysOpen">
    <DialogContent class="sm:max-w-3xl">
      <DialogHeader>
        <DialogTitle>API keys of {{ keysOf?.name }}</DialogTitle>
        <DialogDescription class="sr-only">The keys a program calls the API with as this service</DialogDescription>
      </DialogHeader>
      <!-- The dialog is the card here: its title stands for the card's. -->
      <ApiKeysCard
        v-if="keysOf && keysOpen"
        class="overflow-visible rounded-none bg-transparent py-0 ring-0 [&>[data-slot=card-content]]:px-0 [&>[data-slot=card-header]]:hidden"
        :key="keysOf.id"
        :session="session"
        :owner="{ kind: 'service', id: keysOf.id, accountId }"
      />
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    v-model:open="confirmOpen"
    title="Delete service?"
    :description="`Anything authenticating as ${pendingDelete?.name} will be rejected.`"
    confirm-text="Delete"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />
</template>
