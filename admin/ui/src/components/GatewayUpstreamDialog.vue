<script setup lang="ts">
// Adds an upstream to the model gateway from the console, or edits one
// added here. The key is written and never read back: the form starts
// empty, is sent only when typed, and is cleared when the dialog closes.
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { errorMessage } from '@bboxsys/ui'
import { aiApi, type CatalogUpstream } from '@/api/admin'
import { BALANCE_AUTO, MAX_TIMEOUT, UPSTREAM_KINDS, isCloud, upstreamBody, upstreamForm } from '@/lib/gatewayCatalog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'

const props = defineProps<{
  // The console upstream to edit; null adds one.
  upstream: CatalogUpstream | null
  // Every upstream's name, configured or not: a new one takes none of them.
  names: string[]
}>()
const open = defineModel<boolean>('open', { required: true })
// changed asks the page to read the upstreams again: after a save, and
// after a failure that may have saved the upstream without its key.
const emit = defineEmits<{ changed: [] }>()

const form = ref(upstreamForm())
const busy = ref(false)
const editing = computed(() => !!props.upstream)

watch(open, o => {
  if (o) form.value = upstreamForm(props.upstream?.name ?? '', props.upstream?.settings)
  else form.value.api_key = ''
})

const KIND_LABELS: Record<string, string> = {
  openai_compatible: 'OpenAI compatible',
  anthropic: 'Anthropic',
  bedrock: 'Amazon Bedrock',
  vertex: 'Google Vertex AI',
}

const cloud = computed(() => isCloud(form.value.kind))

const keyPlaceholder = computed(() => {
  if (editing.value) return 'Unchanged'
  if (form.value.kind === 'bedrock') return 'A Bedrock API key, or {"access_key_id": ..., "secret_access_key": ...}'
  if (form.value.kind === 'vertex') return 'A service account key JSON'
  return ''
})

function setKind(v: unknown) {
  form.value.kind = String(v) as typeof form.value.kind
}

function setBalance(v: unknown) {
  form.value.balance_api = String(v) as typeof form.value.balance_api
}

function setPolicy(v: boolean | 'indeterminate') {
  form.value.provider_policy = v === true
}

async function save() {
  const built = upstreamBody(form.value, editing.value, props.names)
  if (built.error !== undefined) {
    toast.error(built.error)
    return
  }
  const name = form.value.name.trim()
  busy.value = true
  try {
    const res = await aiApi.gateway.putUpstream(name, built.body)
    toast.success(res.created ? `Added upstream ${name}` : `Saved upstream ${name}`)
    open.value = false
    emit('changed')
  } catch (e) {
    toast.error(errorMessage(e))
    emit('changed')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent class="max-h-[90vh] overflow-y-auto sm:max-w-lg">
      <DialogHeader>
        <DialogTitle>{{ editing ? `Edit upstream ${upstream?.name}` : 'Add upstream' }}</DialogTitle>
        <DialogDescription>Applies to the next call.</DialogDescription>
      </DialogHeader>
      <form id="upstream-form" class="grid gap-4" @submit.prevent="save">
        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="uname">Name</Label>
            <Input
              id="uname" v-model="form.name" required :disabled="editing" class="font-mono" autocomplete="off"
              title="1 to 64 lower-case letters, digits, '-', '_' or '.'"
            />
          </div>
          <div class="grid gap-1.5">
            <Label>Kind</Label>
            <Select :model-value="form.kind" @update:model-value="setKind">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem v-for="k in UPSTREAM_KINDS" :key="k" :value="k">{{ KIND_LABELS[k] }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        <div v-if="form.kind === 'bedrock'" class="grid gap-1.5">
          <Label for="uregion">Region</Label>
          <Input id="uregion" v-model="form.region" required class="font-mono" autocomplete="off" placeholder="us-east-1" />
        </div>
        <div v-if="form.kind === 'vertex'" class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="uproject">Project</Label>
            <Input id="uproject" v-model="form.project" required class="font-mono" autocomplete="off" />
          </div>
          <div class="grid gap-1.5">
            <Label for="ulocation">Location</Label>
            <Input id="ulocation" v-model="form.location" required class="font-mono" autocomplete="off" placeholder="global" />
          </div>
        </div>

        <div class="grid gap-1.5">
          <Label
            for="ubase"
            :title="cloud ? 'Optional: replaces the host derived from the region or location' : 'The base the routes hang off, or nats://{service}/api/v1'"
          >{{ cloud ? 'Base URL override' : 'Base URL' }}</Label>
          <Input
            id="ubase" v-model="form.base_url" :required="!cloud" class="font-mono" autocomplete="off"
            :placeholder="cloud ? 'Derived from the ' + (form.kind === 'bedrock' ? 'region' : 'location') : 'https://openrouter.ai/api/v1'"
          />
        </div>

        <div class="grid gap-1.5">
          <Label for="ukey" :title="editing ? 'Empty keeps the stored key' : 'Imported into the vault; never shown again'">
            {{ cloud ? 'Credential' : 'API key' }}
          </Label>
          <Textarea
            v-if="cloud" id="ukey" v-model="form.api_key" class="max-h-40 font-mono text-xs"
            autocomplete="off" spellcheck="false" :placeholder="keyPlaceholder"
          />
          <Input
            v-else id="ukey" v-model="form.api_key" type="password" class="font-mono"
            autocomplete="new-password" :placeholder="keyPlaceholder"
          />
        </div>

        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="ucred" title="The vault credential that holds the key. Empty with a key typed: the upstream's name; empty without one: a server that takes no key">
              Vault credential
            </Label>
            <Input id="ucred" v-model="form.credential" class="font-mono" autocomplete="off" :placeholder="form.name.trim() || 'the upstream\'s name'" />
          </div>
          <div class="grid gap-1.5">
            <Label for="utimeout" :title="`Bounds one call, 1 to ${MAX_TIMEOUT} seconds`">Timeout (seconds)</Label>
            <Input id="utimeout" v-model="form.timeout" inputmode="numeric" placeholder="60" autocomplete="off" class="tabular-nums" />
          </div>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="ulimit" title="The spend limit set at the provider for a month; the page shows it less the cost the gateway recorded">Monthly limit (USD)</Label>
            <Input id="ulimit" v-model="form.monthly_limit" inputmode="decimal" placeholder="none" autocomplete="off" class="tabular-nums" />
          </div>
          <div class="grid gap-1.5">
            <Label title="Where the upstream's balance is read">Balance API</Label>
            <Select :model-value="form.balance_api" @update:model-value="setBalance">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem :value="BALANCE_AUTO">OpenRouter's, for openrouter.ai</SelectItem>
                <SelectItem value="openrouter">OpenRouter</SelectItem>
                <SelectItem value="none">None</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        <label
          v-if="form.kind === 'openai_compatible'" class="flex items-center gap-2 text-sm"
          title="Sends each alias's data policy as OpenRouter's provider object; off for a local server that refuses unknown fields"
        >
          <Checkbox :model-value="form.provider_policy" @update:model-value="setPolicy" />
          Send the data policy
        </label>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="open = false">Cancel</Button>
        <Button type="submit" form="upstream-form" :disabled="busy">{{ busy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
