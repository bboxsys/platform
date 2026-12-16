<script setup lang="ts">
// Adds an alias to the model gateway from the console, or edits one added
// here. The fields shown follow the type and the upstream's kind: an
// embedding's fixed size and input type, OpenRouter's data policy where it
// is sent.
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { ChevronRightIcon } from '@lucide/vue'
import { errorMessage } from '@bboxsys/ui'
import { aiApi, type CatalogAlias, type CatalogUpstream } from '@/api/admin'
import {
  ALIAS_TYPES, ANY_INPUT_TYPE, NO_FALLBACK, PRICE_FIELDS, aliasBody, aliasForm, hasPrices, kindServes, policyApplies,
} from '@/lib/gatewayCatalog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'

const props = defineProps<{
  // The console alias to edit; null adds one.
  alias: CatalogAlias | null
  aliases: CatalogAlias[]
  upstreams: CatalogUpstream[]
}>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ changed: [] }>()

const form = ref(aliasForm())
const busy = ref(false)
const pricesOpen = ref(false)
const editing = computed(() => !!props.alias)

watch(open, o => {
  if (!o) return
  form.value = aliasForm(props.alias ?? undefined)
  pricesOpen.value = hasPrices(form.value)
})

const upstreamKind = computed(() => props.upstreams.find(u => u.name === form.value.upstream)?.kind)
const showPolicy = computed(() => policyApplies(form.value.type, upstreamKind.value))

// Fallbacks: the other aliases of the same type.
const fallbacks = computed(() => props.aliases.filter(a => a.type === form.value.type && a.name !== form.value.name.trim()))

// A type change leaves an upstream that cannot serve it, or a fallback of
// another type, unchosen.
watch(() => form.value.type, t => {
  const kind = upstreamKind.value
  if (kind && !kindServes(kind, t)) form.value.upstream = ''
  if (form.value.fallback !== NO_FALLBACK && !fallbacks.value.some(a => a.name === form.value.fallback)) form.value.fallback = NO_FALLBACK
})

function setType(v: unknown) {
  form.value.type = String(v) as typeof form.value.type
}
function setUpstream(v: unknown) {
  form.value.upstream = String(v)
}
function setInputType(v: unknown) {
  form.value.input_type = String(v) as typeof form.value.input_type
}
function setDataCollection(v: unknown) {
  form.value.data_collection = v === 'allow' ? 'allow' : 'deny'
}
function setFallback(v: unknown) {
  form.value.fallback = String(v)
}
function setZDR(v: boolean | 'indeterminate') {
  form.value.zdr = v === true
}
function setFallbackPolicy(v: boolean | 'indeterminate') {
  form.value.fallback_policy = v === true
}
function togglePrices() {
  pricesOpen.value = !pricesOpen.value
}

async function save() {
  const built = aliasBody(form.value, editing.value, props.upstreams, props.aliases.map(a => a.name))
  if (built.error !== undefined) {
    toast.error(built.error)
    return
  }
  const name = form.value.name.trim()
  busy.value = true
  try {
    const res = await aiApi.gateway.putAlias(name, built.body)
    toast.success(res.created ? `Added alias ${name}` : `Saved alias ${name}`)
    open.value = false
    emit('changed')
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent class="max-h-[90vh] overflow-y-auto sm:max-w-lg">
      <DialogHeader>
        <DialogTitle>{{ editing ? `Edit alias ${alias?.name}` : 'Add alias' }}</DialogTitle>
        <DialogDescription>Applies to the next call.</DialogDescription>
      </DialogHeader>
      <form id="alias-form" class="grid gap-4" @submit.prevent="save">
        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="aname">Name</Label>
            <Input
              id="aname" v-model="form.name" required :disabled="editing" class="font-mono" autocomplete="off"
              title="1 to 64 lower-case letters, digits, '-', '_' or '.'"
            />
          </div>
          <div class="grid gap-1.5">
            <Label>Type</Label>
            <Select :model-value="form.type" @update:model-value="setType">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem v-for="t in ALIAS_TYPES" :key="t" :value="t">{{ t }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label>Upstream</Label>
            <Select :model-value="form.upstream" @update:model-value="setUpstream">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue placeholder="Choose" /></SelectTrigger>
              <SelectContent>
                <SelectItem
                  v-for="u in upstreams" :key="u.name" :value="u.name" :disabled="!kindServes(u.kind, form.type)"
                  :title="kindServes(u.kind, form.type) ? undefined : `A ${u.kind} upstream does not serve ${form.type} aliases`"
                >
                  {{ u.name }} <span class="text-xs text-muted-foreground">{{ u.kind }}</span>
                </SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div class="grid gap-1.5">
            <Label for="amodel" title="The upstream's model id">Model</Label>
            <Input id="amodel" v-model="form.model" required class="font-mono" autocomplete="off" />
          </div>
        </div>

        <div v-if="form.type === 'embedding'" class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="adims" title="The embedding size every call asks for; empty is the model's">Dimensions</Label>
            <Input id="adims" v-model="form.dimensions" inputmode="numeric" placeholder="the model's" autocomplete="off" class="tabular-nums" />
          </div>
          <div class="grid gap-1.5">
            <Label title="The input_type every call sends; any leaves it to the caller">Input type</Label>
            <Select :model-value="form.input_type" @update:model-value="setInputType">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem :value="ANY_INPUT_TYPE">the caller's</SelectItem>
                <SelectItem value="query">query</SelectItem>
                <SelectItem value="document">document</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        <template v-if="showPolicy">
          <div class="grid grid-cols-2 gap-3">
            <div class="grid gap-1.5">
              <Label title="Whether providers that may keep or train on the data are allowed">Data collection</Label>
              <Select :model-value="form.data_collection" @update:model-value="setDataCollection">
                <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="deny">deny</SelectItem>
                  <SelectItem value="allow">allow</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <label class="flex items-center gap-2 self-end pb-2 text-sm" title="Only endpoints with zero data retention">
              <Checkbox :model-value="form.zdr" @update:model-value="setZDR" />
              Zero retention
            </label>
          </div>
          <div class="grid gap-1.5">
            <Label for="aproviders" title="OpenRouter provider slugs a call may go to, in order, separated by commas; empty is any">Providers</Label>
            <Input id="aproviders" v-model="form.providers" class="font-mono" autocomplete="off" placeholder="any" />
          </div>
        </template>

        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label title="Another alias of the same type, tried once when this one fails">Fallback</Label>
            <Select :model-value="form.fallback" @update:model-value="setFallback">
              <SelectTrigger class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem :value="NO_FALLBACK">none</SelectItem>
                <SelectItem v-for="a in fallbacks" :key="a.name" :value="a.name">{{ a.name }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <label
            v-if="form.fallback !== NO_FALLBACK" class="flex items-center gap-2 self-end pb-2 text-sm"
            title="Accepts a fallback that sends a looser data policy than this alias (fallback_policy account)"
          >
            <Checkbox :model-value="form.fallback_policy" @update:model-value="setFallbackPolicy" />
            Looser policy allowed
          </label>
        </div>

        <div class="grid gap-3">
          <button
            type="button" class="flex items-center gap-1 text-sm font-medium" :aria-expanded="pricesOpen"
            title="US dollars per million tokens, for an upstream that reports no cost"
            @click="togglePrices"
          >
            <ChevronRightIcon class="size-4 transition-transform" :class="pricesOpen && 'rotate-90'" />
            Prices
          </button>
          <div v-if="pricesOpen" class="grid grid-cols-2 gap-3">
            <div v-for="p in PRICE_FIELDS" :key="p.key" class="grid gap-1.5">
              <Label :for="`aprice-${p.key}`" :title="p.unit">{{ p.label }}</Label>
              <Input
                :id="`aprice-${p.key}`" v-model="form.prices[p.key]" inputmode="decimal" autocomplete="off"
                class="tabular-nums" placeholder="-"
              />
            </div>
          </div>
        </div>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="open = false">Cancel</Button>
        <Button type="submit" form="alias-form" :disabled="busy">{{ busy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
