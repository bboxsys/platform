<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { CopyIcon, DownloadIcon, MoreHorizontalIcon, PlusIcon, RefreshCwIcon, TicketIcon, Trash2Icon } from '@lucide/vue'
import { agentsApi, managedAgentsApi, pairingApi } from '@/api/admin'
import { DNS_LABEL_PATTERN, useAsync, errorMessage, fmtDateTime, fmtDay, fmtRelative, isZeroTime, shortKey } from '@bboxsys/ui'
import type { Agent, ManagedAgentState, PairingToken, PairingTokenCreated, Tone } from '@bboxsys/ui'
import { AppNotice, ConfirmDialog, DataTable, PageTabs, type Column } from '@bboxsys/ui'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import WriteGate from '@/components/WriteGate.vue'
import { useBrandingStore } from '@/stores/branding'

const props = defineProps<{ accountId: string }>()
const route = useRoute()
const router = useRouter()
const brand = useBrandingStore()

// All three are lists for an administrator of the account. A registered
// agent is made and deleted, and its configuration generated, by a super
// administrator alone.
const agents = useAsync(() => agentsApi.list(props.accountId), [] as Agent[])
const managedAll = useAsync(() => managedAgentsApi.list(), [] as ManagedAgentState[])
const tokens = useAsync(() => pairingApi.list(props.accountId), [] as PairingToken[])

function refresh() {
  agents.run()
  managedAll.run()
  tokens.run()
}
onMounted(refresh)
// Another account's rows are never shown, or acted on, under this one.
watch(() => props.accountId, () => {
  agents.data.value = []
  tokens.data.value = []
  managedOpen.value = false
  mintOpen.value = false
  confirmOpen.value = false
  revokeOpen.value = false
  refresh()
})

function when(iso?: string): string {
  return iso && !isZeroTime(iso) ? fmtRelative(iso) : ''
}

// ---- Views, kept in ?view= -----------------------------------------------------

type View = 'agents' | 'managed' | 'pairing'
const VIEWS: View[] = ['agents', 'managed', 'pairing']
const view = computed<View>({
  get: () => (VIEWS.includes(route.query.view as View) ? route.query.view as View : VIEWS[0]),
  set: v => { router.replace({ query: { ...route.query, view: v === VIEWS[0] ? undefined : v } }) },
})

// A super admin is answered every account's managed agents; this tab shows
// the account it is on.
const managed = computed(() => managedAll.data.value.filter(m => m.account_id === props.accountId))
const managedKeys = computed(() => new Set(managedAll.data.value.map(m => m.public_key).filter(Boolean)))

const LABELS: Record<View, string> = { agents: 'Agents', managed: 'Managed', pairing: 'Pairing tokens' }
const tabItems = computed(() => VIEWS.map(v => ({
  value: v,
  label: LABELS[v],
  count: v === 'agents' ? agents.data.value.length : v === 'managed' ? managed.value.length : tokens.data.value.length,
})))

function setView(v: string | number) {
  view.value = v as View
}

const notice = computed(() => {
  if (view.value === 'agents') return agents.error.value
  if (view.value === 'managed') return managedAll.error.value
  return tokens.error.value
})

// ---- Registered agents ---------------------------------------------------------

// A managed agent is defined outside the console: no edit and no delete
// here.
function managedBy(a: Agent): string {
  if (a.managed_by) return a.managed_by
  if (a.publicKey && managedKeys.value.has(a.publicKey)) {
    return managedAll.data.value.find(m => m.public_key === a.publicKey)?.managed_by ?? 'a host'
  }
  return ''
}

const columns: Column<Agent>[] = [
  { key: 'name', label: 'Name', sortable: true, value: a => a.name || a.hostname },
  { key: 'hostname', label: 'Hostname', sortable: true },
  { key: 'host_id', label: 'Host ID', class: 'font-mono text-xs' },
  { key: 'publicKey', label: 'Public key', class: 'font-mono text-xs', value: a => shortKey(a.publicKey ?? '') },
  { key: 'source', label: 'Source', sortable: true, value: a => (managedBy(a) ? 'managed' : 'console') },
  { key: 'last_seen', label: 'Last seen', sortable: true, value: a => a.last_seen ?? '' },
  { key: 'created_at', label: 'Created', sortable: true, value: a => fmtDay(a.created_at) },
]

const pendingDelete = ref<Agent | null>(null)
const confirmOpen = ref(false)

async function doDelete() {
  if (!pendingDelete.value) return
  await agentsApi.remove(pendingDelete.value.id, props.accountId)
  toast.success(`Deleted agent ${pendingDelete.value.name || pendingDelete.value.hostname}`)
  agents.run()
}

// Generates a full agent configuration (NATS creds + TLS material) and
// downloads it as JSON for installation on the host.
async function downloadConfig(a: Agent) {
  try {
    const cfg = await agentsApi.configuration({ account_id: props.accountId, host_id: a.host_id, hostname: a.hostname })
    const el = document.createElement('a')
    el.href = URL.createObjectURL(new Blob([JSON.stringify(cfg, null, 2)], { type: 'application/json' }))
    el.download = `${a.hostname || a.host_id}-agent.json`
    el.click()
    URL.revokeObjectURL(el.href)
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

// ---- Managed agents ------------------------------------------------------------

function pairState(m: ManagedAgentState): { tone: Tone; label: string } {
  return m.paired ? { tone: 'good', label: 'Paired' } : { tone: 'muted', label: 'Not paired' }
}

function secretsState(m: ManagedAgentState): { tone: Tone; label: string; title: string } {
  const missing = m.missing_secrets ?? []
  if (missing.length) return { tone: 'warn', label: `${missing.length} missing`, title: `Not in the account: ${missing.join(', ')}` }
  const n = (m.secrets ?? []).length
  return n ? { tone: 'good', label: 'All present', title: (m.secrets ?? []).join(', ') } : { tone: 'muted', label: 'None', title: 'It reads no secret' }
}

const managedColumns: Column<ManagedAgentState>[] = [
  { key: 'name', label: 'Name', sortable: true },
  { key: 'kind', label: 'Kind', sortable: true },
  { key: 'managed_by', label: 'Managed by', sortable: true },
  { key: 'paired', label: 'State', sortable: true, value: m => pairState(m).label },
  { key: 'last_seen', label: 'Last seen', sortable: true, value: m => m.last_seen ?? '' },
  { key: 'secrets', label: 'Secrets', value: m => secretsState(m).label },
]

const selectedManaged = ref<ManagedAgentState | null>(null)
const managedOpen = ref(false)

function openManaged(m: ManagedAgentState) {
  selectedManaged.value = m
  managedOpen.value = true
}

const managedFacts = computed<Fact[]>(() => {
  const m = selectedManaged.value
  if (!m) return []
  return [
    { label: 'Kind', value: m.kind },
    { label: 'Managed by', value: m.managed_by },
    { label: 'State', value: pairState(m).label },
    { label: 'Last seen', value: when(m.last_seen), title: m.last_seen ? fmtDateTime(m.last_seen) : '' },
    { label: 'Roles', value: (m.roles ?? []).join(', ') },
    { label: 'Secrets', value: (m.secrets ?? []).join(', '), mono: true },
    { label: 'Missing secrets', value: (m.missing_secrets ?? []).join(', '), mono: true },
    { label: 'Public key', value: m.public_key, mono: true },
    { label: 'Account', value: m.account_id, mono: true },
  ]
})

// ---- Pairing tokens ------------------------------------------------------------

const TTL_DEFAULT = 60
const TTL_MAX = 1440

const tokenColumns: Column<PairingToken>[] = [
  { key: 'agent', label: 'Agent', sortable: true },
  { key: 'expires_at', label: 'Expires', sortable: true },
  { key: 'created_by', label: 'Created by', sortable: true },
  { key: 'id', label: 'ID' },
]

// Names a token can be minted for: the account's host agents, managed or
// not. A managed agent of kind kubernetes signs in instead.
const agentNames = computed(() => {
  const names = new Set<string>()
  for (const m of managed.value) if (m.kind !== 'kubernetes') names.add(m.name)
  for (const a of agents.data.value) if (a.name && !managedBy(a)) names.add(a.name)
  return [...names].sort()
})

const mintOpen = ref(false)
const mintAgent = ref('')
const mintTTL = ref<string | number>(TTL_DEFAULT)
const mintBusy = ref(false)
// The new token. It lives only while the dialog is open.
const minted = ref<PairingTokenCreated | null>(null)

watch(mintOpen, o => { if (!o) minted.value = null })

function openMint(agent = '') {
  mintAgent.value = agent
  mintTTL.value = TTL_DEFAULT
  minted.value = null
  mintOpen.value = true
}

function openMintFor(m: ManagedAgentState) {
  managedOpen.value = false
  openMint(m.name)
}

async function mint() {
  const agent = mintAgent.value.trim()
  if (!DNS_LABEL_PATTERN.test(agent)) {
    toast.error('An agent name is a DNS label: lower-case letters, digits and hyphens, at most 63.')
    return
  }
  if (managed.value.some(m => m.name === agent && m.kind === 'kubernetes')) {
    toast.error(`${agent} runs on Kubernetes and signs in with its service account; it does not pair.`)
    return
  }
  const ttl = Number(String(mintTTL.value ?? '').trim() || TTL_DEFAULT)
  if (!Number.isInteger(ttl) || ttl < 1 || ttl > TTL_MAX) {
    toast.error(`The lifetime is a whole number of minutes, 1 to ${TTL_MAX}.`)
    return
  }
  mintBusy.value = true
  try {
    minted.value = await pairingApi.create({ agent, ttl_minutes: ttl }, props.accountId)
    tokens.run()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    mintBusy.value = false
  }
}

const pairCommand = computed(() => (minted.value ? `${brand.agentCommand} pair ${minted.value.token}` : ''))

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

function copyToken() {
  if (minted.value) copy(minted.value.token, 'token')
}

function copyCommand() {
  copy(pairCommand.value, 'command')
}

const pendingRevoke = ref<PairingToken | null>(null)
const revokeOpen = ref(false)

function askRevoke(t: PairingToken) {
  pendingRevoke.value = t
  revokeOpen.value = true
}

async function doRevoke() {
  if (!pendingRevoke.value) return
  await pairingApi.revoke(pendingRevoke.value.id, props.accountId)
  tokens.run()
}
</script>

<template>
  <AppNotice v-if="notice" tone="bad">{{ notice }}</AppNotice>

  <div class="flex flex-col gap-4">
    <PageTabs :tabs="tabItems" :model-value="view" label="Agent views" @update:model-value="setView" />

    <DataTable
      v-if="view === 'agents'"
      :columns="columns"
      :rows="agents.data.value"
      :row-key="a => a.id"
      :loading="agents.loading.value && !agents.data.value.length"
      empty-text="No agents registered."
      search-placeholder="Filter agents..."
    >
      <template #toolbar>
        <WriteGate needs="superAdministrator">
          <Button size="sm" @click="router.push(`/accounts/${accountId}/agents/new`)"><PlusIcon /> New agent</Button>
        </WriteGate>
        <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
      </template>
      <template #cell-name="{ row }"><span class="font-medium">{{ row.name || row.hostname || '-' }}</span></template>
      <template #cell-source="{ row }">
        <span v-if="managedBy(row)" :title="`Managed by ${managedBy(row)}; read-only here`"><ToneLabel tone="muted" label="Managed" /></span>
        <ToneLabel v-else tone="default" label="Console" />
      </template>
      <template #cell-last_seen="{ row }">
        <span class="text-muted-foreground" :title="row.last_seen ? fmtDateTime(row.last_seen) : ''">{{ when(row.last_seen) || 'never' }}</span>
      </template>
      <template #actions="{ row }">
        <DropdownMenu v-if="!managedBy(row)">
          <DropdownMenuTrigger as-child>
            <Button variant="ghost" size="icon-sm" aria-label="Actions"><MoreHorizontalIcon /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <WriteGate needs="superAdministrator" class="flex w-full flex-col">
              <DropdownMenuItem @click="downloadConfig(row)"><DownloadIcon /> Download configuration</DropdownMenuItem>
              <DropdownMenuItem variant="destructive" @click="pendingDelete = row; confirmOpen = true"><Trash2Icon /> Delete</DropdownMenuItem>
            </WriteGate>
          </DropdownMenuContent>
        </DropdownMenu>
      </template>
    </DataTable>

    <DataTable
      v-else-if="view === 'managed'"
      :columns="managedColumns"
      :rows="managed"
      :row-key="m => m.name"
      :loading="managedAll.loading.value && !managed.length"
      empty-text="No managed agents. A host defines them; they are read-only here."
      search-placeholder="Filter agents..."
      clickable
      @row-click="openManaged"
    >
      <template #toolbar>
        <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
      </template>
      <template #cell-name="{ row }"><span class="font-medium">{{ row.name }}</span></template>
      <template #cell-managed_by="{ row }"><span class="text-muted-foreground">{{ row.managed_by }}</span></template>
      <template #cell-paired="{ row }"><ToneLabel :tone="pairState(row).tone" :label="pairState(row).label" /></template>
      <template #cell-last_seen="{ row }">
        <span class="text-muted-foreground" :title="row.last_seen ? fmtDateTime(row.last_seen) : ''">{{ when(row.last_seen) || 'never' }}</span>
      </template>
      <template #cell-secrets="{ row }">
        <span :title="secretsState(row).title"><ToneLabel :tone="secretsState(row).tone" :label="secretsState(row).label" /></span>
      </template>
    </DataTable>

    <DataTable
      v-else
      :columns="tokenColumns"
      :rows="tokens.data.value"
      :row-key="t => t.id"
      :loading="tokens.loading.value && !tokens.data.value.length"
      empty-text="No pairing tokens waiting."
      search-placeholder="Filter tokens..."
    >
      <template #toolbar>
        <WriteGate needs="administrator">
          <Button size="sm" title="A token one host uses once to become the agent" @click="openMint()"><TicketIcon /> New pairing token</Button>
        </WriteGate>
        <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
      </template>
      <template #cell-agent="{ row }"><span class="font-medium">{{ row.agent }}</span></template>
      <template #cell-expires_at="{ row }">
        <span class="text-muted-foreground" :title="fmtDateTime(row.expires_at)">{{ when(row.expires_at) }}</span>
      </template>
      <template #cell-created_by="{ row }"><span class="text-muted-foreground">{{ row.created_by }}</span></template>
      <template #cell-id="{ row }"><span class="font-mono text-xs text-muted-foreground">{{ row.id }}</span></template>
      <template #actions="{ row }">
        <Button variant="ghost" size="icon-sm" aria-label="Revoke" title="Revoke" @click="askRevoke(row)"><Trash2Icon /></Button>
      </template>
    </DataTable>
  </div>

  <InspectorSheet v-model:open="managedOpen" :title="selectedManaged?.name ?? ''" :facts="managedFacts">
    <div v-if="selectedManaged && selectedManaged.kind !== 'kubernetes'" class="pt-2">
      <Button size="sm" variant="outline" title="A token its host uses once to pair" @click="openMintFor(selectedManaged)"><TicketIcon /> Pairing token</Button>
    </div>
  </InspectorSheet>

  <Dialog v-model:open="mintOpen">
    <DialogContent>
      <template v-if="minted">
        <DialogHeader>
          <DialogTitle>Pairing token for {{ minted.agent }}</DialogTitle>
        </DialogHeader>
        <AppNotice tone="warn" inline>Copy the token now. It will not be shown again.</AppNotice>
        <div class="grid gap-1.5">
          <Label for="ptoken">Token</Label>
          <div class="flex items-center gap-2">
            <Input id="ptoken" :model-value="minted.token" readonly class="font-mono text-xs" @focus="selectAll" />
            <Button variant="outline" size="icon" aria-label="Copy the token" title="Copy the token" @click="copyToken"><CopyIcon /></Button>
          </div>
        </div>
        <div class="grid gap-1.5">
          <Label for="pcommand" title="Run it on the host; it pairs once">Command</Label>
          <div class="flex items-center gap-2">
            <Input id="pcommand" :model-value="pairCommand" readonly class="font-mono text-xs" @focus="selectAll" />
            <Button variant="outline" size="icon" aria-label="Copy the command" title="Copy the command" @click="copyCommand"><CopyIcon /></Button>
          </div>
        </div>
        <p class="text-xs text-muted-foreground" :title="fmtDateTime(minted.expires_at)">Expires {{ when(minted.expires_at) }}</p>
        <DialogFooter>
          <Button @click="mintOpen = false">Done</Button>
        </DialogFooter>
      </template>
      <template v-else>
        <DialogHeader>
          <DialogTitle>Pairing token</DialogTitle>
        </DialogHeader>
        <form id="mint-form" class="grid gap-4" autocomplete="off" @submit.prevent="mint">
          <div class="grid gap-1.5">
            <Label for="pagent" title="A DNS label. A name no agent has yet becomes a new agent when the host pairs.">Agent name</Label>
            <Input id="pagent" v-model="mintAgent" required autofocus list="pairing-agent-names" class="font-mono" spellcheck="false" />
            <datalist id="pairing-agent-names">
              <option v-for="n in agentNames" :key="n" :value="n" />
            </datalist>
          </div>
          <div class="grid gap-1.5">
            <Label for="pttl" :title="`At most ${TTL_MAX} minutes`">Valid for (minutes)</Label>
            <Input id="pttl" v-model="mintTTL" type="number" min="1" :max="TTL_MAX" step="1" class="tabular-nums" />
          </div>
        </form>
        <DialogFooter>
          <Button variant="outline" @click="mintOpen = false">Cancel</Button>
          <Button type="submit" form="mint-form" :disabled="mintBusy">{{ mintBusy ? 'Creating' : 'Create' }}</Button>
        </DialogFooter>
      </template>
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    v-model:open="confirmOpen"
    title="Delete agent?"
    :description="`${pendingDelete?.name || pendingDelete?.hostname || pendingDelete?.host_id} will no longer be able to connect.`"
    confirm-text="Delete"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="revokeOpen"
    title="Revoke pairing token?"
    :description="`No host can pair as ${pendingRevoke?.agent} with it.`"
    confirm-text="Revoke"
    destructive
    :action="doRevoke"
    @error="m => toast.error(m)"
  />
</template>
