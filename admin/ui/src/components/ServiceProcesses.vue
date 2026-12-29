<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { CopyIcon, TicketIcon, Trash2Icon } from '@lucide/vue'
import { serviceProcessesApi, type ServicePairingToken, type ServicePairingTokenCreated, type ServiceProcess } from '@/api/admin'
import { AppNotice, ConfirmDialog, DataTable, errorMessage, fmtDateTime, fmtRelative, isZeroTime, useAsync, type Column } from '@bboxsys/ui'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import WriteGate from '@/components/WriteGate.vue'
import { kindLabel, pairCommand, pairs, processState } from '@/lib/serviceProcesses'
import { useBrandingStore } from '@/stores/branding'

// The processes of the installation beside the one that hosts this admin
// server: what they run, when each was last heard from, and the pairing
// tokens that let a host become one. The product's configuration names them;
// nothing of a process is changed here. An installation of one process has
// none and shows nothing.
const brand = useBrandingStore()

const processes = useAsync(() => serviceProcessesApi.list(), [] as ServiceProcess[])
const tokens = useAsync(() => serviceProcessesApi.tokens(), [] as ServicePairingToken[])
const now = ref(Date.now())

function load() {
  processes.run().then(() => { now.value = Date.now() })
  tokens.run()
}
defineExpose({ load })

const shown = computed(() => processes.data.value.length > 0 || tokens.data.value.length > 0)
const notice = computed(() => processes.error.value || tokens.error.value)

function when(iso?: string): string {
  return iso && !isZeroTime(iso) ? fmtRelative(iso) : ''
}

const names = (p: ServiceProcess) => p.services.map(s => s.service)

const columns: Column<ServiceProcess>[] = [
  { key: 'process', label: 'Process', sortable: true },
  { key: 'state', label: 'State', sortable: true, value: p => processState(p, now.value).label },
  { key: 'reported_at', label: 'Last report', sortable: true, value: p => p.reported_at ?? '' },
  { key: 'kind', label: 'Kind', sortable: true, value: kindLabel },
  { key: 'services', label: 'Services', value: p => names(p).join(', ') },
  { key: 'version', label: 'Version', sortable: true },
  { key: 'joined_at', label: 'Joined', sortable: true, value: p => p.joined_at ?? '' },
]

const tokenColumns: Column<ServicePairingToken>[] = [
  { key: 'process', label: 'Process', sortable: true },
  { key: 'expires_at', label: 'Expires', sortable: true },
  { key: 'created_by', label: 'Created by', sortable: true },
  { key: 'id', label: 'ID' },
]

// --- One process -------------------------------------------------------------

const selectedName = ref('')
const inspectorOpen = ref(false)
const selected = computed(() => processes.data.value.find(p => p.process === selectedName.value))

function open(p: ServiceProcess) {
  selectedName.value = p.process
  inspectorOpen.value = true
}

const facts = computed<Fact[]>(() => {
  const p = selected.value
  if (!p) return []
  const state = processState(p, now.value)
  return [
    { label: 'State', value: state.label, title: state.title },
    { label: 'Kind', value: kindLabel(p) },
    { label: 'Hostname', value: p.hostname },
    { label: 'Version', value: p.version },
    { label: 'Last report', value: when(p.reported_at), title: p.reported_at ? fmtDateTime(p.reported_at) : '' },
    { label: 'Joined', value: when(p.joined_at), title: p.joined_at ? fmtDateTime(p.joined_at) : 'Its last pairing or sign-in' },
  ]
})

// --- Pairing tokens ----------------------------------------------------------

const TTL_DEFAULT = 60
const TTL_MAX = 1440

const mintOpen = ref(false)
const mintProcess = ref('')
const mintTTL = ref<string | number>(TTL_DEFAULT)
const mintBusy = ref(false)
// The new token. It lives only while the dialog is open.
const minted = ref<ServicePairingTokenCreated | null>(null)
watch(mintOpen, o => { if (!o) minted.value = null })

function openMint(process: string) {
  inspectorOpen.value = false
  mintProcess.value = process
  mintTTL.value = TTL_DEFAULT
  minted.value = null
  mintOpen.value = true
}

async function mint() {
  const ttl = Number(String(mintTTL.value ?? '').trim() || TTL_DEFAULT)
  if (!Number.isInteger(ttl) || ttl < 1 || ttl > TTL_MAX) {
    toast.error(`The lifetime is a whole number of minutes, 1 to ${TTL_MAX}.`)
    return
  }
  mintBusy.value = true
  try {
    const created = await serviceProcessesApi.mint({ process: mintProcess.value, ttl_minutes: ttl })
    // A dialog closed meanwhile keeps no token.
    if (mintOpen.value) minted.value = created
    tokens.run()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    mintBusy.value = false
  }
}

const command = computed(() => (minted.value ? pairCommand(brand.agentCommand, minted.value.token) : ''))

function selectAll(e: FocusEvent) {
  (e.target as HTMLInputElement).select()
}

async function copy(text: string, what: string) {
  try {
    await navigator.clipboard.writeText(text)
    toast.success(`Copied the ${what}`)
  } catch {
    toast.error(`Could not copy. Select the ${what} and copy it.`)
  }
}

const pendingRevoke = ref<ServicePairingToken | null>(null)
const revokeOpen = ref(false)

function askRevoke(t: ServicePairingToken) {
  pendingRevoke.value = t
  revokeOpen.value = true
}

async function doRevoke() {
  if (!pendingRevoke.value) return
  await serviceProcessesApi.revoke(pendingRevoke.value.id)
  tokens.run()
}
</script>

<template>
  <AppNotice v-if="notice" tone="bad" inline>{{ notice }}</AppNotice>
  <section v-if="shown" class="grid gap-4" aria-label="Service processes">
    <DataTable
      :columns="columns"
      :rows="processes.data.value"
      :row-key="p => p.process"
      :loading="processes.loading.value && !processes.data.value.length"
      empty-text="No service processes."
      search-placeholder="Filter processes..."
      clickable
      @row-click="open"
    >
      <template #cell-process="{ row }"><span class="font-medium">{{ row.process }}</span></template>
      <template #cell-state="{ row }">
        <span :title="processState(row, now).title"><ToneLabel :tone="processState(row, now).tone" :label="processState(row, now).label" /></span>
      </template>
      <template #cell-reported_at="{ row }">
        <span class="text-muted-foreground" :title="row.reported_at ? fmtDateTime(row.reported_at) : ''">{{ when(row.reported_at) || '-' }}</span>
      </template>
      <template #cell-services="{ row }">
        <Badge v-for="s in row.services" :key="s.public_key" variant="outline" class="mr-1">{{ s.service }}</Badge>
      </template>
      <template #cell-version="{ row }">{{ row.version || '-' }}</template>
      <template #cell-joined_at="{ row }">
        <span class="text-muted-foreground" :title="row.joined_at ? fmtDateTime(row.joined_at) : ''">{{ when(row.joined_at) || '-' }}</span>
      </template>
    </DataTable>

    <DataTable
      v-if="tokens.data.value.length"
      :columns="tokenColumns"
      :rows="tokens.data.value"
      :row-key="t => t.id"
      empty-text="No pairing tokens waiting."
      search-placeholder="Filter pairing tokens..."
    >
      <template #cell-process="{ row }"><span class="font-medium">{{ row.process }}</span></template>
      <template #cell-expires_at="{ row }">
        <span class="text-muted-foreground" :title="fmtDateTime(row.expires_at)">{{ when(row.expires_at) }}</span>
      </template>
      <template #cell-created_by="{ row }"><span class="text-muted-foreground">{{ row.created_by }}</span></template>
      <template #cell-id="{ row }"><span class="font-mono text-xs text-muted-foreground">{{ row.id }}</span></template>
      <template #actions="{ row }">
        <WriteGate needs="superAdministrator">
          <Button variant="ghost" size="icon-sm" aria-label="Revoke" title="Revoke" @click="askRevoke(row)"><Trash2Icon /></Button>
        </WriteGate>
      </template>
    </DataTable>
  </section>

  <InspectorSheet v-model:open="inspectorOpen" :title="selected?.process ?? ''" :facts="facts" wide>
    <div v-if="selected" class="grid gap-4 pt-4">
      <dl v-for="s in selected.services" :key="s.public_key" class="grid grid-cols-[minmax(7rem,auto)_1fr] gap-x-4 gap-y-1 border-t pt-3 text-sm">
        <dt class="text-muted-foreground">Service</dt><dd class="font-medium">{{ s.service }}</dd>
        <dt class="text-muted-foreground">Capabilities</dt><dd class="break-words">{{ (s.capabilities ?? []).join(', ') || '-' }}</dd>
        <dt class="text-muted-foreground">Account</dt><dd class="font-mono text-xs leading-5 break-all">{{ s.account_id }}</dd>
        <dt class="text-muted-foreground">Public key</dt><dd class="font-mono text-xs leading-5 break-all">{{ s.public_key }}</dd>
      </dl>
      <WriteGate v-if="pairs(selected)" needs="superAdministrator">
        <Button size="sm" variant="outline" title="A token one host uses once to become this process" @click="openMint(selected.process)"><TicketIcon /> Pairing token</Button>
      </WriteGate>
    </div>
  </InspectorSheet>

  <Dialog v-model:open="mintOpen">
    <DialogContent>
      <template v-if="minted">
        <DialogHeader><DialogTitle>Pairing token for {{ minted.process }}</DialogTitle></DialogHeader>
        <AppNotice tone="warn" inline>Copy the token now. It will not be shown again.</AppNotice>
        <div class="grid gap-1.5">
          <Label for="sptoken">Token</Label>
          <div class="flex items-center gap-2">
            <Input id="sptoken" :model-value="minted.token" readonly class="font-mono text-xs" @focus="selectAll" />
            <Button variant="outline" size="icon" aria-label="Copy the token" title="Copy the token" @click="copy(minted.token, 'token')"><CopyIcon /></Button>
          </div>
        </div>
        <div class="grid gap-1.5">
          <Label for="spcommand" title="Run it on the host; it pairs once">Command</Label>
          <div class="flex items-center gap-2">
            <Input id="spcommand" :model-value="command" readonly class="font-mono text-xs" @focus="selectAll" />
            <Button variant="outline" size="icon" aria-label="Copy the command" title="Copy the command" @click="copy(command, 'command')"><CopyIcon /></Button>
          </div>
        </div>
        <p class="text-xs text-muted-foreground" :title="fmtDateTime(minted.expires_at)">Expires {{ when(minted.expires_at) }}</p>
        <DialogFooter><Button @click="mintOpen = false">Done</Button></DialogFooter>
      </template>
      <template v-else>
        <DialogHeader><DialogTitle>Pairing token for {{ mintProcess }}</DialogTitle></DialogHeader>
        <form id="sp-mint-form" class="grid gap-4" autocomplete="off" @submit.prevent="mint">
          <div class="grid gap-1.5">
            <Label for="spttl" :title="`At most ${TTL_MAX} minutes`">Valid for (minutes)</Label>
            <Input id="spttl" v-model="mintTTL" type="number" min="1" :max="TTL_MAX" step="1" class="tabular-nums" />
          </div>
        </form>
        <DialogFooter>
          <Button variant="outline" @click="mintOpen = false">Cancel</Button>
          <Button type="submit" form="sp-mint-form" :disabled="mintBusy">{{ mintBusy ? 'Creating' : 'Create' }}</Button>
        </DialogFooter>
      </template>
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    v-model:open="revokeOpen"
    title="Revoke pairing token?"
    :description="`No host can pair as ${pendingRevoke?.process} with it.`"
    confirm-text="Revoke"
    destructive
    :action="doRevoke"
    @error="m => toast.error(m)"
  />
</template>
