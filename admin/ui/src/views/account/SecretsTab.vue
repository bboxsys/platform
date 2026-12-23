<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { PencilIcon, PlusIcon, RefreshCwIcon, RotateCwIcon, Trash2Icon } from '@lucide/vue'
import { agentsApi, managedAgentsApi, secretsApi, servicesApi } from '@/api/admin'
import { DNS_LABEL_PATTERN, errorMessage, fmtDateTime, fmtRelative, isZeroTime, useAsync } from '@bboxsys/ui'
import type { Agent, ManagedAgentState, SecretAuditRecord, SecretGrant, SecretVersion, SecretView, Service, Tone } from '@bboxsys/ui'
import { AppNotice, ConfirmDialog, DataTable, type Column } from '@bboxsys/ui'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import SecretValuesForm, { emptyRows, valuesOf, valuesProblem, type ValueRow } from '@/components/SecretValuesForm.vue'
import WriteGate from '@/components/WriteGate.vue'
import { useSessionStore } from '@/stores/session'

const props = defineProps<{ accountId: string }>()
const session = useSessionStore()

const secrets = useAsync(() => secretsApi.list(props.accountId), [] as SecretView[])
onMounted(() => secrets.run())
watch(() => props.accountId, () => {
  secrets.run()
  candidates.value = []
  candidatesLoaded = ''
})

function when(iso?: string): string {
  return iso && !isZeroTime(iso) ? fmtRelative(iso) : ''
}

const columns: Column<SecretView>[] = [
  { key: 'name', label: 'Name', sortable: true },
  { key: 'description', label: 'Description' },
  { key: 'keys', label: 'Keys', value: s => s.keys.join(', ') },
  { key: 'version', label: 'Version', sortable: true, class: 'text-right tabular-nums' },
  { key: 'updated_at', label: 'Updated', sortable: true, value: s => s.updated_at ?? '' },
  { key: 'grants', label: 'Grants', sortable: true, class: 'text-right tabular-nums', value: s => s.grants.length },
]

// ---- Inspector ---------------------------------------------------------------

const selected = ref<SecretView | null>(null)
const inspectorOpen = ref(false)
const audit = ref<SecretAuditRecord[]>([])
const auditLoading = ref(false)
const auditError = ref('')

async function loadAudit(name: string) {
  auditLoading.value = true
  auditError.value = ''
  try {
    const rows = await secretsApi.audit(name, 100, props.accountId)
    if (selected.value?.name === name) audit.value = rows
  } catch (e) {
    if (selected.value?.name === name) auditError.value = errorMessage(e)
  } finally {
    if (selected.value?.name === name) auditLoading.value = false
  }
}

function open(s: SecretView) {
  selected.value = s
  audit.value = []
  grantIdentity.value = ''
  inspectorOpen.value = true
  loadAudit(s.name)
  loadCandidates()
}

// Reads the secret again after a change, in the inspector and the table.
async function reload(name: string) {
  try {
    const s = await secretsApi.get(name, props.accountId)
    if (selected.value?.name === name) selected.value = s
  } catch (e) {
    toast.error(errorMessage(e))
  }
  secrets.run()
  if (selected.value?.name === name) loadAudit(name)
}

const facts = computed<Fact[]>(() => {
  const s = selected.value
  if (!s) return []
  return [
    { label: 'Description', value: s.description },
    { label: 'Keys', value: s.keys.join(', '), mono: true },
    { label: 'Version', value: s.version },
    { label: 'Updated', value: when(s.updated_at), title: fmtDateTime(s.updated_at) },
    { label: 'Updated by', value: s.updated_by, mono: true },
  ]
})

// A version is current, readable for its overlap after a rotation, or no
// longer readable.
function versionState(v: SecretVersion): { tone: Tone; label: string; title: string } {
  if (v.version === selected.value?.version) return { tone: 'good', label: 'Current', title: '' }
  if (v.readable_until && !isZeroTime(v.readable_until) && new Date(v.readable_until).getTime() > Date.now()) {
    return { tone: 'warn', label: 'Overlap', title: `Still readable until ${fmtDateTime(v.readable_until)}` }
  }
  return { tone: 'muted', label: 'Retired', title: 'No longer readable' }
}

const versionRows = computed(() => [...(selected.value?.versions ?? [])].sort((a, b) => b.version - a.version))

const versionColumns: Column<SecretVersion>[] = [
  { key: 'version', label: 'Version', class: 'tabular-nums' },
  { key: 'state', label: 'State' },
  { key: 'created_at', label: 'Written' },
  { key: 'created_by', label: 'By' },
]

const grantColumns: Column<SecretGrant>[] = [
  { key: 'name', label: 'Identity', value: g => g.name || g.identity },
  { key: 'source', label: 'Source', value: g => (g.managed_by ? 'managed' : 'console') },
]

const OUTCOME: Record<string, { tone: Tone; label: string }> = {
  ok: { tone: 'good', label: 'OK' },
  denied: { tone: 'bad', label: 'Denied' },
  not_found: { tone: 'warn', label: 'Not found' },
}

function outcome(o: string): { tone: Tone; label: string } {
  return OUTCOME[o] ?? { tone: 'muted', label: o || '-' }
}

const auditColumns: Column<SecretAuditRecord>[] = [
  { key: 'at', label: 'When' },
  { key: 'identity', label: 'Identity', value: a => a.identity_name || a.identity },
  { key: 'action', label: 'Action' },
  { key: 'version', label: 'Version', class: 'tabular-nums' },
  { key: 'transport', label: 'Via' },
  { key: 'outcome', label: 'Outcome' },
]

// ---- Grants ------------------------------------------------------------------

// Who the grant picker offers: the account's agents and services that are
// not managed (a managed agent's grants come from where it is defined).
// The lists answer the caller's own account, so they are offered only
// there; any identity can still be granted by its public key.
interface Candidate {
  identity: string
  label: string
}

const candidates = ref<Candidate[]>([])
let candidatesLoaded = ''

async function loadCandidates() {
  if (candidatesLoaded === props.accountId) return
  candidatesLoaded = props.accountId
  const own = props.accountId === session.accountId
  const [agents, services, managed] = await Promise.all([
    own ? agentsApi.list().catch(() => [] as Agent[]) : Promise.resolve([] as Agent[]),
    own ? servicesApi.list().catch(() => [] as Service[]) : Promise.resolve([] as Service[]),
    managedAgentsApi.list().catch(() => [] as ManagedAgentState[]),
  ])
  const managedKeys = new Set(managed.map(m => m.public_key))
  const list: Candidate[] = []
  for (const a of agents ?? []) {
    if (!a.publicKey || a.managed_by || managedKeys.has(a.publicKey)) continue
    list.push({ identity: a.publicKey, label: `${a.name || a.hostname || a.host_id} (agent)` })
  }
  for (const s of services ?? []) {
    if (s.publicKey) list.push({ identity: s.publicKey, label: `${s.name} (service)` })
  }
  candidates.value = list.sort((a, b) => a.label.localeCompare(b.label))
}

const offered = computed(() => {
  const granted = new Set((selected.value?.grants ?? []).map(g => g.identity))
  return candidates.value.filter(c => !granted.has(c.identity))
})

const grantIdentity = ref('')
const grantBusy = ref(false)

function pickCandidate(v: unknown) {
  grantIdentity.value = String(v ?? '')
}

async function grant() {
  const s = selected.value
  const identity = grantIdentity.value.trim()
  if (!s || !identity) return
  grantBusy.value = true
  try {
    await secretsApi.grant(s.name, identity, props.accountId)
    toast.success(`Granted ${s.name}`)
    grantIdentity.value = ''
    await reload(s.name)
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    grantBusy.value = false
  }
}

const pendingRevoke = ref<SecretGrant | null>(null)
const revokeOpen = ref(false)

function askRevoke(g: SecretGrant) {
  pendingRevoke.value = g
  revokeOpen.value = true
}

async function doRevoke() {
  const s = selected.value
  const g = pendingRevoke.value
  if (!s || !g) return
  await secretsApi.revoke(s.name, g.identity, props.accountId)
  await reload(s.name)
}

function managedTitle(g: SecretGrant): string {
  return `Managed by ${g.managed_by}. It changes where that agent is defined, not here.`
}

// ---- Create ------------------------------------------------------------------

const createOpen = ref(false)
const createName = ref('')
const createDescription = ref('')
const createRows = ref<ValueRow[]>(emptyRows())
const createBusy = ref(false)

function openCreate() {
  createName.value = ''
  createDescription.value = ''
  createRows.value = emptyRows()
  createOpen.value = true
}

async function create() {
  const name = createName.value.trim()
  if (!DNS_LABEL_PATTERN.test(name)) {
    toast.error('A name is a DNS label: lower-case letters, digits and hyphens, at most 63.')
    return
  }
  if (secrets.data.value.some(s => s.name === name)) {
    toast.error(`A secret named ${name} exists. Replace its values from its inspector.`)
    return
  }
  const problem = valuesProblem(createRows.value)
  if (problem) {
    toast.error(problem)
    return
  }
  createBusy.value = true
  try {
    await secretsApi.put(name, { description: createDescription.value.trim(), values: valuesOf(createRows.value) }, props.accountId)
    createRows.value = emptyRows()
    createOpen.value = false
    toast.success(`Created ${name}`)
    secrets.run()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    createBusy.value = false
  }
}

// ---- Replace values ----------------------------------------------------------

const replaceOpen = ref(false)
const replaceRows = ref<ValueRow[]>(emptyRows())
const replaceConfirmOpen = ref(false)

function openReplace() {
  replaceRows.value = emptyRows(selected.value?.keys ?? [])
  replaceOpen.value = true
}

function askReplace() {
  const problem = valuesProblem(replaceRows.value)
  if (problem) {
    toast.error(problem)
    return
  }
  replaceConfirmOpen.value = true
}

async function doReplace() {
  const s = selected.value
  if (!s) return
  await secretsApi.put(s.name, { values: valuesOf(replaceRows.value) }, props.accountId)
  replaceRows.value = emptyRows()
  replaceOpen.value = false
  toast.success(`Wrote version ${s.version + 1} of ${s.name}`)
  await reload(s.name)
}

// The values leave memory with the dialog.
watch(replaceOpen, o => { if (!o) replaceRows.value = emptyRows() })
watch(createOpen, o => { if (!o) createRows.value = emptyRows() })

// ---- Description -------------------------------------------------------------

const describeOpen = ref(false)
const describeText = ref('')
const describeBusy = ref(false)

function openDescribe() {
  describeText.value = selected.value?.description ?? ''
  describeOpen.value = true
}

async function saveDescription() {
  const s = selected.value
  if (!s) return
  describeBusy.value = true
  try {
    await secretsApi.put(s.name, { description: describeText.value.trim() }, props.accountId)
    describeOpen.value = false
    await reload(s.name)
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    describeBusy.value = false
  }
}

// ---- Delete ------------------------------------------------------------------

const deleteOpen = ref(false)

async function doDelete() {
  const s = selected.value
  if (!s) return
  await secretsApi.remove(s.name, props.accountId)
  inspectorOpen.value = false
  selected.value = null
  toast.success(`Deleted ${s.name}`)
  secrets.run()
}
</script>

<template>
  <AppNotice v-if="secrets.error.value" tone="bad">{{ secrets.error.value }}</AppNotice>

  <DataTable
    :columns="columns"
    :rows="secrets.data.value"
    :row-key="s => s.name"
    :loading="secrets.loading.value && !secrets.data.value.length"
    empty-text="No secrets."
    search-placeholder="Filter secrets..."
    clickable
    @row-click="open"
  >
    <template #toolbar>
      <WriteGate needs="administrator">
        <Button size="sm" @click="openCreate"><PlusIcon /> New secret</Button>
      </WriteGate>
      <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="secrets.run()"><RefreshCwIcon /></Button>
    </template>
    <template #cell-name="{ row }"><span class="font-medium">{{ row.name }}</span></template>
    <template #cell-description="{ row }">
      <span v-if="row.description" class="line-clamp-1 text-muted-foreground" :title="row.description">{{ row.description }}</span>
      <span v-else class="text-muted-foreground">-</span>
    </template>
    <template #cell-keys="{ row }"><span class="font-mono text-xs">{{ row.keys.join(', ') }}</span></template>
    <template #cell-updated_at="{ row }">
      <span class="text-muted-foreground" :title="`${fmtDateTime(row.updated_at)}\n${row.updated_by}`">{{ when(row.updated_at) || '-' }}</span>
    </template>
  </DataTable>

  <InspectorSheet v-model:open="inspectorOpen" :title="selected?.name ?? ''" :facts="facts" wide>
    <div v-if="selected" class="flex flex-col gap-5">
      <div class="flex flex-wrap gap-2">
        <Button size="sm" title="Write a new version; the current one stays readable for its overlap" @click="openReplace"><RotateCwIcon /> Replace values</Button>
        <Button size="sm" variant="outline" @click="openDescribe"><PencilIcon /> Description</Button>
        <Button size="sm" variant="outline" class="text-destructive" @click="deleteOpen = true"><Trash2Icon /> Delete</Button>
      </div>

      <section class="flex flex-col gap-2">
        <h3 class="text-sm font-medium">Versions</h3>
        <DataTable
          class="text-xs"
          :columns="versionColumns"
          :rows="versionRows"
          :row-key="v => String(v.version)"
          empty-text="No versions."
          :searchable="false"
          :sticky-header="false"
        >
          <template #cell-state="{ row }">
            <span :title="versionState(row).title"><ToneLabel :tone="versionState(row).tone" :label="versionState(row).label" /></span>
          </template>
          <template #cell-created_at="{ row }"><span :title="fmtDateTime(row.created_at)">{{ when(row.created_at) }}</span></template>
          <template #cell-created_by="{ row }"><span class="font-mono" :title="row.created_by">{{ row.created_by }}</span></template>
        </DataTable>
      </section>

      <section class="flex flex-col gap-2">
        <h3 class="text-sm font-medium" title="The identities that may read the values">Grants</h3>
        <DataTable
          class="text-xs"
          :columns="grantColumns"
          :rows="selected.grants"
          :row-key="g => g.identity"
          empty-text="No identity may read it."
          :searchable="false"
          :sticky-header="false"
        >
          <template #cell-name="{ row }">
            <span :class="row.name ? '' : 'font-mono'" :title="row.identity">{{ row.name || row.identity }}</span>
          </template>
          <template #cell-source="{ row }">
            <span v-if="row.managed_by" :title="managedTitle(row)"><ToneLabel tone="muted" label="Managed" /></span>
            <ToneLabel v-else tone="default" label="Console" />
          </template>
          <template #actions="{ row }">
            <Button v-if="!row.managed_by" variant="ghost" size="icon-sm" aria-label="Revoke" title="Revoke" @click="askRevoke(row)"><Trash2Icon /></Button>
          </template>
        </DataTable>
        <form class="flex flex-wrap items-end gap-2" @submit.prevent="grant">
          <div v-if="offered.length" class="grid gap-1.5">
            <Label class="text-xs">Agent or service</Label>
            <Select :model-value="grantIdentity" @update:model-value="pickCandidate">
              <SelectTrigger class="h-8 w-56 text-xs"><SelectValue placeholder="Choose" /></SelectTrigger>
              <SelectContent>
                <SelectItem v-for="c in offered" :key="c.identity" :value="c.identity">{{ c.label }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div class="grid min-w-48 flex-1 gap-1.5">
            <Label for="grant-identity" class="text-xs" title="The public key of an agent or a service of this account">Identity</Label>
            <Input id="grant-identity" v-model="grantIdentity" class="h-8 font-mono text-xs" placeholder="public key" autocomplete="off" spellcheck="false" />
          </div>
          <Button type="submit" size="sm" :disabled="grantBusy || !grantIdentity.trim()">{{ grantBusy ? 'Granting' : 'Grant' }}</Button>
        </form>
      </section>

      <section class="flex flex-col gap-2">
        <h3 class="text-sm font-medium" title="Reads, writes, grants and revocations, newest first; kept 90 days">Audit</h3>
        <AppNotice v-if="auditError" tone="bad" inline>{{ auditError }}</AppNotice>
        <DataTable
          class="text-xs"
          :columns="auditColumns"
          :rows="audit"
          :row-key="a => `${a.at}:${a.identity}:${a.action}:${a.version}`"
          :loading="auditLoading"
          empty-text="Nothing recorded."
          :searchable="false"
          max-height="24rem"
        >
          <template #cell-at="{ row }"><span class="whitespace-nowrap" :title="fmtDateTime(row.at)">{{ when(row.at) }}</span></template>
          <template #cell-identity="{ row }">
            <span :class="row.identity_name ? '' : 'font-mono'" :title="row.identity">{{ row.identity_name || row.identity }}</span>
          </template>
          <template #cell-version="{ row }">{{ row.version || '-' }}</template>
          <template #cell-transport="{ row }">{{ row.transport || '-' }}</template>
          <template #cell-outcome="{ row }"><ToneLabel :tone="outcome(row.outcome).tone" :label="outcome(row.outcome).label" /></template>
        </DataTable>
      </section>
    </div>
  </InspectorSheet>

  <Dialog v-model:open="createOpen">
    <DialogContent class="sm:max-w-lg">
      <DialogHeader>
        <DialogTitle>New secret</DialogTitle>
      </DialogHeader>
      <form id="secret-create" class="grid gap-4" autocomplete="off" @submit.prevent="create">
        <div class="grid gap-1.5">
          <Label for="sname" title="A DNS label, unique in the account">Name</Label>
          <Input id="sname" v-model="createName" required autofocus class="font-mono" spellcheck="false" />
        </div>
        <div class="grid gap-1.5">
          <Label for="sdesc">Description</Label>
          <Input id="sdesc" v-model="createDescription" />
        </div>
        <div class="grid gap-1.5">
          <Label title="Written once and never shown again">Values</Label>
          <SecretValuesForm v-model="createRows" />
        </div>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="createOpen = false">Cancel</Button>
        <Button type="submit" form="secret-create" :disabled="createBusy">{{ createBusy ? 'Creating' : 'Create' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

  <Dialog v-model:open="replaceOpen">
    <DialogContent class="sm:max-w-lg">
      <DialogHeader>
        <DialogTitle>Replace the values of {{ selected?.name }}</DialogTitle>
      </DialogHeader>
      <AppNotice tone="muted" inline>
        Every value of the new version is written here; a key left out is not in it.
      </AppNotice>
      <form id="secret-replace" class="grid gap-4" autocomplete="off" @submit.prevent="askReplace">
        <SecretValuesForm v-model="replaceRows" />
      </form>
      <DialogFooter>
        <Button variant="outline" @click="replaceOpen = false">Cancel</Button>
        <Button type="submit" form="secret-replace">Write version {{ (selected?.version ?? 0) + 1 }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

  <Dialog v-model:open="describeOpen">
    <DialogContent>
      <DialogHeader>
        <DialogTitle>Description of {{ selected?.name }}</DialogTitle>
      </DialogHeader>
      <form id="secret-describe" class="grid gap-1.5" @submit.prevent="saveDescription">
        <Label for="sdescribe" class="sr-only">Description</Label>
        <Textarea id="sdescribe" v-model="describeText" />
      </form>
      <DialogFooter>
        <Button variant="outline" @click="describeOpen = false">Cancel</Button>
        <Button type="submit" form="secret-describe" :disabled="describeBusy">{{ describeBusy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    v-model:open="replaceConfirmOpen"
    :title="`Write version ${(selected?.version ?? 0) + 1} of ${selected?.name}?`"
    description="Granted agents are told of the rotation and read the new values. The current version stays readable for the overlap, then no longer."
    confirm-text="Write"
    :action="doReplace"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="revokeOpen"
    title="Revoke grant?"
    :description="`${pendingRevoke?.name || pendingRevoke?.identity} will no longer be able to read ${selected?.name}.`"
    confirm-text="Revoke"
    destructive
    :action="doRevoke"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="deleteOpen"
    :title="`Delete ${selected?.name}?`"
    description="Its versions and grants go; no identity can read it again. Its audit stays until it ages out."
    confirm-text="Delete"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />
</template>
