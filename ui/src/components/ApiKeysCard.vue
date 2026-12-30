<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { CheckIcon, CopyIcon } from '@lucide/vue'
import AppNotice from './AppNotice.vue'
import ObjectAction from './ObjectAction.vue'
import ObjectTable from './ObjectTable.vue'
import ToneLabel from './ToneLabel.vue'
import type { Column } from './DataTable.vue'
import { errorMessage, useAsync } from '../composables/useAsync'
import {
  API_KEY_EVERY_SERVICE, apiKeyAccess, apiKeyExpiry, apiKeyInput, apiKeyServiceLabel, apiKeyServices, emptyAPIKeyForm, validateAPIKeyDays, validateAPIKeyName, type APIKeyOwner,
} from '../lib/apiKeys'
import { createAPIKeysClient } from '../lib/apiKeysApi'
import { fmtDateTime, fmtRelative, shortUserId } from '../lib/format'
import type { SessionStore } from '../session/createSessionStore'
import type { APIKeyView } from '../types/admin'
import { Button } from '../ui/button'
import { Checkbox } from '../ui/checkbox'
import { Card, CardContent, CardHeader, CardTitle } from '../ui/card'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../ui/dialog'
import { Input } from '../ui/input'
import { Label } from '../ui/label'
import { Switch } from '../ui/switch'

// The API keys of one owner: the signed-in user (the default), a service, or
// a whole account, whose keys are listed and revoked here but not made.
//
// A new key's secret is in this component's state while its dialog is open
// and nowhere else: no event carries it, and closing the dialog, a change of
// owner or leaving the page drops it.
const props = withDefaults(defineProps<{
  session: SessionStore
  owner?: APIKeyOwner
  // The admin server's base URL. Defaults to the server the session's token
  // came from.
  base?: string
  title?: string
  // Names a key's identity in the account's list, for an app that knows
  // more than the store id a key carries.
  identityLabel?: (key: APIKeyView) => string
  // Any CSS length, or 'available'; as ObjectTable.
  maxHeight?: string
  // A new key starts as read-only; the user can still switch it off. For a
  // console whose keys should read unless someone decides otherwise.
  defaultReadOnly?: boolean
}>(), {
  owner: () => ({ kind: 'me' }),
  base: undefined,
  title: 'API keys',
  identityLabel: undefined,
  maxHeight: '24rem',
  defaultReadOnly: false,
})

const emit = defineEmits<{
  // The key as the list shows it, without its secret.
  created: [key: APIKeyView]
  revoked: [keys: APIKeyView[]]
}>()

const baseURL = computed(() => props.base ?? (props.session.session?.loginService || props.session.loginBase()))
const api = createAPIKeysClient({ base: () => baseURL.value, auth: () => props.session.auth })

const { data: keys, loading, error, run: load } = useAsync<APIKeyView[]>(() => {
  const o = props.owner
  if (o.kind === 'service') return api.ofService(o.id, o)
  if (o.kind === 'account') return api.ofAccount(o)
  return api.mine()
}, [])

// What the list depends on, as text: a parent may pass a new but equal
// owner object at each render.
const scope = computed(() => {
  const o = props.owner
  return JSON.stringify([
    baseURL.value, props.session.accountId, props.session.user?.id ?? '', o.kind,
    o.kind === 'service' ? o.id : '', o.kind === 'me' ? '' : o.accountId ?? '',
  ])
})

const canCreate = computed(() => props.owner.kind !== 'account')
const identityOf = (key: APIKeyView) => props.identityLabel?.(key) || shortUserId(key.identity)

const columns = computed<Column<APIKeyView>[]>(() => [
  { key: 'name', label: 'Name', sortable: true },
  ...(props.owner.kind === 'account'
    ? [
        { key: 'identity', label: 'Identity', sortable: true, value: identityOf },
        { key: 'kind', label: 'Kind', sortable: true, value: (k: APIKeyView) => (k.kind === 'service' ? 'Service' : 'User') },
      ]
    : []),
  { key: 'read_only', label: 'Access', title: 'A key never does more than its identity may', sortable: true, value: k => apiKeyAccess(k).label },
  ...(keys.value.some(k => k.services?.length)
    ? [{ key: 'services', label: 'Services', title: 'Where the key is good: every other service refuses it', sortable: true, value: apiKeyServices }]
    : []),
  { key: 'created_at', label: 'Created', sortable: true },
  { key: 'expires_at', label: 'Expires', sortable: true, value: k => k.expires_at ?? '' },
  { key: 'last_used_at', label: 'Last used', sortable: true, value: k => k.last_used_at ?? '' },
])

const emptyText = computed(() => {
  if (props.owner.kind === 'service') return 'This service has no API keys.'
  if (props.owner.kind === 'account') return 'This account has no API keys.'
  return 'You have no API keys.'
})

// ---- Create ---------------------------------------------------------------

const uid = useId()
const body = ref<HTMLElement | null>(null)
const dialogOpen = ref(false)
const form = ref(emptyAPIKeyForm())
const submitted = ref(false)
const busy = ref(false)
const createError = ref('')
// The services a key may name, read when the dialog opens. No key is made
// until they are known: one without a choice is good everywhere.
const services = ref<string[]>([])
const known = ref(false)
// The key just made, without its secret: the dialog shows the secret step
// while it is set. The secret is a ref of its own, cleared on close.
const made = ref<APIKeyView | null>(null)
const secret = ref('')
const copied = ref<'' | 'yes' | 'failed'>('')
// Raised when the owner changes or the component goes: the answer of a
// create from before is dropped.
let generation = 0

const BEARER_USE = 'Send it as a bearer token: Authorization: Bearer, then the key.'
const purpose = computed(() => (props.owner.kind === 'service' ? 'For a program that calls the API as this service.' : 'For a program that calls the API as you.'))

// A viewer's key reads only whatever is asked, so the switch says so.
const viewerOnly = computed(() => props.owner.kind === 'me' && props.session.isViewer)
const nameError = computed(() => (submitted.value ? validateAPIKeyName(form.value.name) : null))
const daysError = computed(() => (submitted.value ? validateAPIKeyDays(form.value.days) : null))

function dropSecret() {
  secret.value = ''
  copied.value = ''
}

function openCreate() {
  form.value = emptyAPIKeyForm(viewerOnly.value || props.defaultReadOnly)
  submitted.value = false
  createError.value = ''
  made.value = null
  dropSecret()
  dialogOpen.value = true
  void readServices()
}

async function readServices() {
  const g = generation
  const of = form.value
  known.value = false
  try {
    const got = await api.services()
    if (g !== generation || of !== form.value) return
    services.value = got.services
    if (got.proposed && got.services.includes(got.proposed)) of.services = [got.proposed]
    known.value = true
  } catch (e) {
    if (g === generation && of === form.value) createError.value = errorMessage(e)
  }
}

function choose(service: string, on: boolean) {
  const chosen = form.value.services.filter(s => s !== service)
  form.value.services = on ? [...chosen, service] : chosen
}

// A create in flight keeps the dialog open: closing it would leave a key
// whose secret nobody saw.
function setOpen(open: boolean) {
  if (!open && busy.value) return
  dialogOpen.value = open
  if (!open) dropSecret()
}

// Moves the keyboard to a field of the dialog once it is drawn.
async function focusOn(slot: string) {
  await nextTick()
  if (dialogOpen.value) body.value?.querySelector<HTMLElement>(`[data-slot="${slot}"]`)?.focus()
}

async function create() {
  if (busy.value || !known.value) return
  submitted.value = true
  if (nameError.value || daysError.value) {
    void focusOn(nameError.value ? 'api-key-name' : 'api-key-days')
    return
  }
  const g = generation
  const owner = props.owner
  if (owner.kind === 'account') return
  busy.value = true
  createError.value = ''
  try {
    const input = apiKeyInput(form.value)
    const { key, ...view } = owner.kind === 'service'
      ? await api.createForService(owner.id, input, owner)
      : await api.createMine(input)
    if (g !== generation) return
    secret.value = key
    made.value = view
    emit('created', view)
    void load()
  } catch (e) {
    if (g === generation) createError.value = errorMessage(e)
  } finally {
    if (g === generation) {
      busy.value = false
      // What had the focus is gone or was off meanwhile: the secret is next,
      // or the form again.
      void focusOn(made.value ? 'api-key-secret' : 'api-key-name')
    }
  }
}

function selectAll(e: FocusEvent) {
  (e.target as HTMLInputElement).select()
}

async function copySecret() {
  try {
    await navigator.clipboard.writeText(secret.value)
    // The dialog may have closed meanwhile.
    if (secret.value) copied.value = 'yes'
  } catch {
    if (secret.value) copied.value = 'failed'
  }
}

// A click outside the dialog must not lose a secret that cannot be shown
// again.
function keepSecret(e: Event) {
  if (secret.value) e.preventDefault()
}

// ---- Revoke ---------------------------------------------------------------

// An answer of deleted: false is a key that is gone already, which is what
// was asked for.
async function revoke(key: APIKeyView) {
  try {
    await api.remove(key.id)
  } catch (e) {
    throw new Error(errorMessage(e))
  }
}

function onRevoked(rows: APIKeyView[]) {
  emit('revoked', rows)
  void load()
}

// ---- Lifetime -------------------------------------------------------------

function reset() {
  generation++
  busy.value = false
  dialogOpen.value = false
  made.value = null
  dropSecret()
}

watch(scope, () => {
  reset()
  keys.value = []
  if (props.session.isAuthenticated) void load()
}, { immediate: true })
onBeforeUnmount(reset)

defineExpose({ reload: load })
</script>

<template>
  <Card data-slot="api-keys">
    <CardHeader>
      <CardTitle class="text-base">{{ title }}</CardTitle>
    </CardHeader>
    <CardContent>
      <ObjectTable
        :columns="columns"
        :rows="keys"
        :row-key="k => k.id"
        :row-label="k => k.name"
        :row-search-text="k => k.identity"
        :loading="loading"
        :error="error"
        :empty-text="error ? 'The keys could not be read.' : emptyText"
        :selection-scope="scope"
        :max-height="maxHeight"
        :remove="revoke"
        noun="API key"
        delete-description="A deleted key is revoked: whatever uses it is refused from its next request. This cannot be undone."
        search-placeholder="Filter keys..."
        @removed="onRevoked"
      >
        <template #toolbar-actions>
          <ObjectAction action="refresh" :loading="loading" @click="load()" />
          <ObjectAction v-if="canCreate" action="create" label="New API key" @click="openCreate" />
        </template>
        <template #cell-name="{ row }"><span class="font-medium" :title="row.id">{{ row.name }}</span></template>
        <template #cell-identity="{ row }"><span :title="row.identity">{{ identityOf(row) }}</span></template>
        <template #cell-read_only="{ row }"><ToneLabel v-bind="apiKeyAccess(row)" /></template>
        <template #cell-services="{ row }"><span class="text-muted-foreground">{{ apiKeyServices(row) }}</span></template>
        <template #cell-created_at="{ row }">
          <span class="text-muted-foreground" :title="`${fmtDateTime(row.created_at)} by ${shortUserId(row.created_by)}`">{{ fmtRelative(row.created_at) }}</span>
        </template>
        <template #cell-expires_at="{ row }">
          <span class="inline-flex items-center gap-2 whitespace-nowrap" :title="fmtDateTime(row.expires_at)">
            <span class="text-muted-foreground">{{ apiKeyExpiry(row).day }}</span>
            <ToneLabel v-if="apiKeyExpiry(row).label" :tone="apiKeyExpiry(row).tone" :label="apiKeyExpiry(row).label" />
          </span>
        </template>
        <template #cell-last_used_at="{ row }">
          <span class="text-muted-foreground" :title="fmtDateTime(row.last_used_at)">{{ fmtRelative(row.last_used_at) || 'Never' }}</span>
        </template>
      </ObjectTable>
    </CardContent>

    <Dialog :open="dialogOpen" @update:open="setOpen">
      <DialogContent class="sm:max-w-md" @interact-outside="keepSecret">
        <div v-if="made" ref="body" class="grid gap-4">
          <DialogHeader>
            <DialogTitle class="break-words pr-6">Key {{ made.name }} created</DialogTitle>
            <DialogDescription class="sr-only">{{ BEARER_USE }}</DialogDescription>
          </DialogHeader>
          <div :id="`${uid}-once`"><AppNotice tone="warn" inline>Copy the key now. It cannot be shown again.</AppNotice></div>
          <div class="flex items-center gap-2">
            <Input
              :model-value="secret"
              readonly
              autocomplete="off"
              spellcheck="false"
              class="font-mono text-xs"
              aria-label="API key"
              :aria-describedby="`${uid}-once`"
              :title="BEARER_USE"
              data-slot="api-key-secret"
              @focus="selectAll"
            />
            <Button
              type="button"
              variant="outline"
              size="icon"
              title="Copy the key"
              aria-label="Copy the key"
              data-slot="api-key-copy"
              @click="copySecret"
            >
              <CheckIcon v-if="copied === 'yes'" />
              <CopyIcon v-else />
            </Button>
          </div>
          <!-- There before it speaks: a live region added with its text may
               not be read. -->
          <span role="status" class="sr-only" data-slot="api-key-copied">{{ copied === 'yes' ? 'Copied' : '' }}</span>
          <p v-if="copied === 'failed'" role="alert" class="text-xs text-destructive">Could not copy. Select the key and copy it.</p>
          <DialogFooter>
            <Button type="button" data-slot="api-key-done" @click="setOpen(false)">Done</Button>
          </DialogFooter>
        </div>
        <div v-else ref="body" class="grid gap-4">
          <DialogHeader>
            <DialogTitle :title="purpose">New API key</DialogTitle>
            <DialogDescription class="sr-only">{{ purpose }}</DialogDescription>
          </DialogHeader>
          <form :id="`${uid}-form`" class="grid gap-4" novalidate @submit.prevent="create">
            <div class="grid gap-1.5">
              <Label :for="`${uid}-name`">Name</Label>
              <Input
                :id="`${uid}-name`"
                v-model="form.name"
                autocomplete="off"
                :disabled="busy"
                :aria-invalid="!!nameError"
                :aria-describedby="nameError ? `${uid}-name-error` : undefined"
                data-slot="api-key-name"
              />
              <p v-if="nameError" :id="`${uid}-name-error`" class="text-xs text-destructive">{{ nameError }}</p>
            </div>
            <div class="grid gap-1.5">
              <Label :for="`${uid}-days`">Expires after (days)</Label>
              <!-- A text field: a number field answers '' for what is not a
                   number, which would read as no expiry. -->
              <Input
                :id="`${uid}-days`"
                v-model="form.days"
                inputmode="numeric"
                autocomplete="off"
                placeholder="No expiry"
                class="tabular-nums"
                :disabled="busy"
                :aria-invalid="!!daysError"
                :aria-describedby="daysError ? `${uid}-days-error` : undefined"
                data-slot="api-key-days"
              />
              <p v-if="daysError" :id="`${uid}-days-error`" class="text-xs text-destructive">{{ daysError }}</p>
            </div>
            <div class="flex items-center justify-between gap-4" :title="viewerOnly ? 'Your role reads only, so your keys do too' : 'The key can read and never write'">
              <Label :for="`${uid}-read-only`">Read only</Label>
              <Switch :id="`${uid}-read-only`" v-model="form.readOnly" :disabled="busy || viewerOnly" data-slot="api-key-read-only" />
            </div>
            <fieldset v-if="services.length" class="grid gap-2" :disabled="busy" data-slot="api-key-services" title="The key is refused at every service that is not chosen">
              <legend class="flex w-full items-center justify-between gap-4 text-sm font-medium">
                Services
                <span v-if="!form.services.length" class="font-normal text-muted-foreground">{{ API_KEY_EVERY_SERVICE }}</span>
              </legend>
              <div v-for="s in services" :key="s" class="flex items-center gap-2">
                <Checkbox
                  :id="`${uid}-service-${s}`"
                  :model-value="form.services.includes(s)"
                  :disabled="busy"
                  :data-service="s"
                  @update:model-value="v => choose(s, v === true)"
                />
                <Label :for="`${uid}-service-${s}`" class="font-normal">{{ apiKeyServiceLabel(s) }}</Label>
              </div>
            </fieldset>
          </form>
          <div role="alert"><AppNotice v-if="createError" tone="bad" inline>{{ createError }}</AppNotice></div>
          <DialogFooter>
            <Button type="button" variant="outline" :disabled="busy" @click="setOpen(false)">Cancel</Button>
            <Button type="submit" :form="`${uid}-form`" :disabled="busy || !known" data-slot="api-key-create">{{ busy ? 'Creating' : 'Create' }}</Button>
          </DialogFooter>
        </div>
      </DialogContent>
    </Dialog>
  </Card>
</template>
