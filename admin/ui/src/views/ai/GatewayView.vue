<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { PencilIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from '@lucide/vue'
import { aiApi } from '@/api/admin'
import { HttpError, errorMessage, fmtRelative } from '@bboxsys/ui'
import type { GatewayAlias, GatewayGrant, GatewayUpstream } from '@bboxsys/ui'
import { ConfirmDialog, DataTable, PageHeader, PageTabs, StatusBadge, type Column } from '@bboxsys/ui'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'

const route = useRoute()
const router = useRouter()

// The page reads the model gateway through the admin server's proxy. With
// no model_gateway endpoint published the proxy answers 503 "not
// configured": that is an empty state, not an error.
const upstreams = ref<GatewayUpstream[]>([])
const aliases = ref<GatewayAlias[]>([])
const grants = ref<GatewayGrant[]>([])
const loading = ref(false)
const error = ref('')
const notConfigured = ref(false)

function isNotConfigured(e: unknown): boolean {
  return e instanceof HttpError && e.status === 503 && e.body.includes('not configured')
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const [u, a, g] = await Promise.all([aiApi.gateway.upstreams(), aiApi.gateway.aliases(), aiApi.gateway.grants()])
    upstreams.value = u
    aliases.value = a
    grants.value = g
    notConfigured.value = false
  } catch (e) {
    if (isNotConfigured(e)) {
      notConfigured.value = true
      upstreams.value = []
      aliases.value = []
      grants.value = []
    } else {
      error.value = errorMessage(e)
    }
  } finally {
    loading.value = false
  }
}
onMounted(load)

const NOT_CONFIGURED = 'No model gateway is configured. A host publishes one as the model_gateway service endpoint.'

// ---- Tabs, kept in ?tab= --------------------------------------------------

type Tab = 'upstreams' | 'aliases' | 'grants'
const TAB_ORDER: Tab[] = ['upstreams', 'aliases', 'grants']
const tab = computed<Tab>({
  get: () => (TAB_ORDER.includes(route.query.tab as Tab) ? route.query.tab as Tab : 'upstreams'),
  set: v => { router.replace({ query: { ...route.query, tab: v === 'upstreams' ? undefined : v } }) },
})
const tabItems = computed(() => [
  { value: 'upstreams', label: 'Upstreams', count: upstreams.value.length },
  { value: 'aliases', label: 'Aliases', count: aliases.value.length },
  { value: 'grants', label: 'Grants', count: grants.value.length },
])

// ---- Upstreams ------------------------------------------------------------

const KEY_PROBLEMS: Record<string, string> = {
  no_key: 'No key',
  key_type: 'Name taken by another credential',
  no_vault: 'No vault',
  vault_error: 'Vault error',
  credential_file_unreadable: 'Key file unreadable',
  credential_import_failed: 'Key file not imported',
}

function keyStatus(u: GatewayUpstream): { status: string; label: string } {
  if (!u.credential) return { status: '', label: 'Not needed' }
  if (u.key_present) return { status: 'active', label: 'Present' }
  return { status: 'error', label: KEY_PROBLEMS[u.key_problem ?? ''] ?? 'Missing' }
}

const upstreamColumns: Column<GatewayUpstream>[] = [
  { key: 'name', label: 'Upstream', sortable: true },
  { key: 'base_url', label: 'Base URL', sortable: true },
  { key: 'credential', label: 'Credential', value: u => u.credential ?? '' },
  { key: 'key', label: 'Key', value: u => keyStatus(u).label },
  { key: 'policy', label: 'Data policy sent', value: u => (u.provider_policy ? 'yes' : 'no') },
  { key: 'aliases', label: 'Aliases', value: u => u.aliases.join(', ') },
  { key: 'last_error', label: 'Last failure', value: u => u.last_error ?? '' },
  { key: 'last_ok_at', label: 'Last success', value: u => u.last_ok_at ?? '' },
]

// ---- Aliases --------------------------------------------------------------

const aliasColumns: Column<GatewayAlias>[] = [
  { key: 'name', label: 'Alias', sortable: true },
  { key: 'type', label: 'Type', sortable: true },
  { key: 'upstream', label: 'Upstream', sortable: true },
  { key: 'model', label: 'Model', sortable: true },
  { key: 'fixed', label: 'Fixed', value: a => [a.dimensions ? `${a.dimensions} dimensions` : '', a.input_type ?? ''].filter(Boolean).join(', ') },
  { key: 'data_collection', label: 'Data collection', sortable: true },
  { key: 'zdr', label: 'Zero retention', value: a => (a.zdr ? 'yes' : 'no') },
  { key: 'providers', label: 'Providers', value: a => a.providers.join(', ') },
]

// ---- Grants ---------------------------------------------------------------

const grantColumns: Column<GatewayGrant>[] = [
  { key: 'identity', label: 'Identity', sortable: true },
  { key: 'aliases', label: 'Aliases', value: g => g.aliases.join(', ') },
  { key: 'source', label: 'Source', sortable: true, value: g => (g.static ? 'static' : 'stored') },
  { key: 'updated', label: 'Changed', value: g => g.updated_at ?? '' },
]

const ALL = '*'
const dialogOpen = ref(false)
const editing = ref<GatewayGrant | null>(null)
const formIdentity = ref('')
const formAliases = ref<string[]>([])
const busy = ref(false)

function openCreate() {
  editing.value = null
  formIdentity.value = ''
  formAliases.value = []
  dialogOpen.value = true
}

function openEdit(g: GatewayGrant) {
  editing.value = g
  formIdentity.value = g.identity
  formAliases.value = [...g.aliases]
  dialogOpen.value = true
}

function toggleAlias(name: string, on: boolean) {
  const set = new Set(formAliases.value)
  if (on) set.add(name)
  else set.delete(name)
  formAliases.value = [...set].sort()
}

async function saveGrant() {
  const identity = formIdentity.value.trim()
  if (!identity) {
    toast.error('An identity is required.')
    return
  }
  busy.value = true
  try {
    await aiApi.gateway.putGrant(identity, formAliases.value)
    toast.success(`Saved the grant of ${identity}`)
    dialogOpen.value = false
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    busy.value = false
  }
}

const pendingDelete = ref<GatewayGrant | null>(null)
const confirmOpen = ref(false)

async function doDelete() {
  if (!pendingDelete.value) return
  await aiApi.gateway.deleteGrant(pendingDelete.value.identity)
  await load()
}

function setTab(v: string | number) {
  tab.value = v as Tab
}
</script>

<template>
  <PageHeader title="Model gateway" description="The upstreams the gateway calls, the aliases callers name, and which identities may call them. Spend per identity is on the Usage page.">
    <Button v-if="tab === 'grants' && !notConfigured" size="sm" @click="openCreate"><PlusIcon /> Add grant</Button>
    <Button variant="outline" size="sm" @click="load"><RefreshCwIcon /> Refresh</Button>
  </PageHeader>

  <div class="flex flex-col gap-4 px-6 pb-6">
    <PageTabs :tabs="tabItems" :model-value="tab" label="Gateway views" @update:model-value="setTab" />

    <DataTable
      v-if="tab === 'upstreams'"
      :columns="upstreamColumns"
      :rows="upstreams"
      :row-key="u => u.name"
      :loading="loading && !upstreams.length"
      :error="error"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'The gateway has no upstreams configured.'"
      :searchable="false"
    >
      <template #cell-name="{ row }">
        <div class="flex flex-col">
          <span class="font-medium">{{ row.name }}</span>
          <span class="text-xs text-muted-foreground">{{ row.kind }}, {{ row.timeout_seconds }} s timeout</span>
        </div>
      </template>
      <template #cell-base_url="{ row }"><span class="font-mono text-xs text-muted-foreground">{{ row.base_url }}</span></template>
      <template #cell-credential="{ row }">
        <span class="font-mono text-xs">{{ row.credential || '-' }}</span>
        <span v-if="row.credential_file" class="block text-xs text-muted-foreground">from a file</span>
      </template>
      <template #cell-key="{ row }">
        <StatusBadge v-if="keyStatus(row).status" :status="keyStatus(row).status" />
        <span class="ml-1 text-xs text-muted-foreground">{{ keyStatus(row).label }}</span>
      </template>
      <template #cell-last_error="{ row }">
        <span v-if="row.last_error" class="text-destructive" :title="row.last_error_at">{{ row.last_error }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-last_ok_at="{ row }">
        <span class="text-muted-foreground">{{ row.last_ok_at ? fmtRelative(row.last_ok_at) : '-' }}</span>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'aliases'"
      :columns="aliasColumns"
      :rows="aliases"
      :row-key="a => a.name"
      :loading="loading && !aliases.length"
      :error="error"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'The gateway has no aliases configured.'"
      :searchable="false"
    >
      <template #cell-name="{ row }"><span class="font-medium">{{ row.name }}</span></template>
      <template #cell-type="{ row }"><Badge variant="outline">{{ row.type }}</Badge></template>
      <template #cell-model="{ row }"><span class="font-mono text-xs">{{ row.model }}</span></template>
      <template #cell-providers="{ row }">
        <span v-if="row.providers.length" class="font-mono text-xs">{{ row.providers.join(', ') }}</span>
        <span v-else class="text-muted-foreground">any</span>
      </template>
    </DataTable>

    <DataTable
      v-else
      :columns="grantColumns"
      :rows="grants"
      :row-key="g => `${g.static ? 'static' : 'stored'}:${g.identity}`"
      :loading="loading && !grants.length"
      :error="error"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'No grants. Account administrators may call every alias; everyone else needs a grant.'"
      search-placeholder="Filter grants..."
    >
      <template #cell-identity="{ row }"><span class="font-mono text-xs">{{ row.identity }}</span></template>
      <template #cell-aliases="{ row }">
        <span v-if="row.aliases.includes(ALL)">every alias</span>
        <span v-else-if="row.aliases.length">{{ row.aliases.join(', ') }}</span>
        <span v-else class="text-muted-foreground">none</span>
      </template>
      <template #cell-source="{ row }">
        <Badge :variant="row.static ? 'secondary' : 'outline'" :title="row.static ? 'From the host configuration; read-only' : ''">{{ row.static ? 'static' : 'stored' }}</Badge>
      </template>
      <template #cell-updated="{ row }">
        <span v-if="row.updated_at" class="text-muted-foreground" :title="row.updated_by">{{ fmtRelative(row.updated_at) }}</span>
      </template>
      <template #actions="{ row }">
        <template v-if="!row.static">
          <Button variant="ghost" size="icon-sm" aria-label="Edit" @click="openEdit(row)"><PencilIcon /></Button>
          <Button variant="ghost" size="icon-sm" aria-label="Delete" @click="pendingDelete = row; confirmOpen = true"><Trash2Icon /></Button>
        </template>
      </template>
    </DataTable>
  </div>

  <Dialog v-model:open="dialogOpen">
    <DialogContent>
      <DialogHeader>
        <DialogTitle>{{ editing ? 'Edit grant' : 'Add grant' }}</DialogTitle>
        <DialogDescription>
          The aliases one identity may call: a user's store id ({account}:{email}) or the public key of an agent or a service.
        </DialogDescription>
      </DialogHeader>
      <form id="grant-form" class="grid gap-4" @submit.prevent="saveGrant">
        <div class="grid gap-1.5">
          <Label for="gidentity">Identity</Label>
          <Input id="gidentity" v-model="formIdentity" required :disabled="!!editing" class="font-mono" autocomplete="off" />
        </div>
        <div class="grid gap-2">
          <Label>Aliases</Label>
          <label class="flex items-center gap-2 text-sm">
            <Checkbox :model-value="formAliases.includes(ALL)" @update:model-value="v => toggleAlias(ALL, v === true)" />
            Every alias, including ones added later
          </label>
          <label v-for="a in aliases" :key="a.name" class="flex items-center gap-2 text-sm">
            <Checkbox :model-value="formAliases.includes(a.name)" @update:model-value="v => toggleAlias(a.name, v === true)" />
            <span class="font-medium">{{ a.name }}</span>
            <span class="font-mono text-xs text-muted-foreground">{{ a.type }}, {{ a.model }}</span>
          </label>
        </div>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="dialogOpen = false">Cancel</Button>
        <Button type="submit" form="grant-form" :disabled="busy">{{ busy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    v-model:open="confirmOpen"
    title="Remove grant?"
    :description="`${pendingDelete?.identity} will no longer be able to call the gateway's aliases.`"
    confirm-text="Remove"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />
</template>
