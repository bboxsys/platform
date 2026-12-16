<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { CopyIcon, PencilIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from '@lucide/vue'
import { aiApi, type CatalogAlias, type CatalogUpstream } from '@/api/admin'
import { HttpError, errorMessage, fmtDateTime, fmtInt, fmtRelative, isZeroTime, useTimeRange } from '@bboxsys/ui'
import type {
  AIUsageSession, GatewayBudget, GatewayBudgetSettings, GatewayGrant, GatewayKey, GatewayKeyCreated, GatewayPrices, GatewaySpend,
  GatewayUpstream, Tone,
} from '@bboxsys/ui'
import { AppNotice, ConfirmDialog, DataTable, PageHeader, PageTabs, StatusBadge, type Column } from '@bboxsys/ui'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import AliasList from '@/components/AliasList.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import GatewayUpstreamDialog from '@/components/GatewayUpstreamDialog.vue'
import GatewayAliasDialog from '@/components/GatewayAliasDialog.vue'
import { consoleWarnings, sourceLabel, type ConsoleCatalog } from '@/lib/gatewayCatalog'
import { budgetInput, budgetSourceLabel, budgetText, fmtCost, fmtSpend, fmtUsd } from '@/lib/spend'
import { useIdentityNames } from '@/lib/identityNames'

const route = useRoute()
const router = useRouter()

// The page reads the model gateway through the admin server's proxy. With
// no model_gateway endpoint published the proxy answers 503 "not
// configured": that is an empty state, not an error.
const upstreams = ref<CatalogUpstream[]>([])
const aliases = ref<CatalogAlias[]>([])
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

// Keys and spend load on their own, so a gateway that fails one of them
// still shows the rest.
const keys = ref<GatewayKey[]>([])
const keysLoading = ref(false)
const keysError = ref('')
const spend = ref<GatewaySpend[]>([])
const spendLoading = ref(false)
const spendError = ref('')

async function loadKeys() {
  keysLoading.value = true
  keysError.value = ''
  try {
    keys.value = await aiApi.gateway.keys()
  } catch (e) {
    keys.value = []
    if (!isNotConfigured(e)) keysError.value = errorMessage(e)
  } finally {
    keysLoading.value = false
  }
}

// The budget settings (the default, configured and overridden, and
// whether overrides apply) load with the spend.
const budgets = ref<GatewayBudgetSettings | null>(null)

async function loadSpend() {
  spendLoading.value = true
  spendError.value = ''
  try {
    const [sp, b] = await Promise.all([aiApi.gateway.spend(), aiApi.gateway.budgets()])
    spend.value = sp
    budgets.value = b
  } catch (e) {
    spend.value = []
    budgets.value = null
    if (!isNotConfigured(e)) spendError.value = errorMessage(e)
  } finally {
    spendLoading.value = false
  }
}

// Grants, keys and spend name identities as stored. Once all three have
// loaded, one request names every identity on the page; a reload asks
// only for identities not seen before.
const names = useIdentityNames()

function nameIdentities() {
  return names.resolve([
    ...grants.value.flatMap(g => [g.identity, g.updated_by]),
    ...keys.value.map(k => k.identity),
    ...spend.value.map(s => s.identity),
  ])
}

// A grant's identity reads as its name when known, else as stored.
function grantLabel(id?: string): string {
  return names.lookup(id)?.name ?? id ?? ''
}

// Hover text for an identity: its name, when known, and the raw identity.
function identityTitle(id?: string): string {
  if (!id) return ''
  const name = names.lookup(id)?.name
  return name ? `${name}\n${id}` : id
}

// What of the upstreams and aliases added here does not apply. The read
// only adds a warning: a gateway from before console entries answers 404,
// and any other failure leaves the page as it is.
const consoleCatalog = ref<ConsoleCatalog | null>(null)

async function loadConsole() {
  try {
    consoleCatalog.value = await aiApi.gateway.console()
  } catch {
    consoleCatalog.value = null
  }
}

const consoleNotices = computed(() => (notConfigured.value ? [] : consoleWarnings(consoleCatalog.value)))

async function refresh() {
  await Promise.all([load(), loadKeys(), loadSpend(), loadConsole()])
  await nameIdentities()
}
onMounted(refresh)

const NOT_CONFIGURED = 'No model gateway is configured. A host publishes one as the model_gateway service endpoint.'

// ---- Tabs, kept in ?tab= --------------------------------------------------

type Tab = 'upstreams' | 'aliases' | 'grants' | 'keys' | 'spend'
const TAB_ORDER: Tab[] = ['upstreams', 'aliases', 'grants', 'keys', 'spend']
const tab = computed<Tab>({
  get: () => (TAB_ORDER.includes(route.query.tab as Tab) ? route.query.tab as Tab : 'upstreams'),
  set: v => { router.replace({ query: { ...route.query, tab: v === 'upstreams' ? undefined : v } }) },
})
const tabItems = computed(() => [
  { value: 'upstreams', label: 'Upstreams', count: upstreams.value.length },
  { value: 'aliases', label: 'Aliases', count: aliases.value.length },
  { value: 'grants', label: 'Grants', count: grants.value.length },
  { value: 'keys', label: 'Keys', count: keys.value.length },
  { value: 'spend', label: 'Spend', count: spend.value.length },
])

// The failure of what the current tab shows, for the notice band.
const notice = computed(() => {
  if (tab.value === 'keys') return keysError.value
  if (tab.value === 'spend') return spendError.value
  return error.value
})

// ---- Upstreams ------------------------------------------------------------

const KEY_PROBLEMS: Record<string, string> = {
  no_key: 'No key',
  key_type: 'Name taken by another credential',
  no_vault: 'No vault',
  vault_error: 'Vault error',
  credential_file_unreadable: 'Key file unreadable',
  credential_import_failed: 'Key file not imported',
  credential: 'Credential does not parse',
}

function keyStatus(u: GatewayUpstream): { status: string; label: string } {
  if (!u.credential) return { status: '', label: 'Not needed' }
  if (u.key_present && !u.key_problem) return { status: 'active', label: 'Present' }
  return { status: 'error', label: KEY_PROBLEMS[u.key_problem ?? ''] ?? 'Missing' }
}

const upstreamColumns: Column<CatalogUpstream>[] = [
  { key: 'name', label: 'Upstream', sortable: true },
  { key: 'source', label: 'Source', sortable: true, value: u => sourceLabel(u.source).label },
  { key: 'base_url', label: 'Base URL', sortable: true },
  { key: 'credential', label: 'Credential', value: u => u.credential ?? '' },
  { key: 'key', label: 'Key', value: u => keyStatus(u).label },
  { key: 'policy', label: 'Data policy sent', value: u => (u.provider_policy ? 'yes' : 'no') },
  { key: 'aliases', label: 'Aliases', value: u => u.aliases.join(', '), class: 'whitespace-normal' },
  { key: 'last_error', label: 'Last failure', value: u => u.last_error ?? '' },
  { key: 'last_ok_at', label: 'Last success', value: u => u.last_ok_at ?? '' },
  { key: 'balance', label: 'Budget left', value: u => u.balance?.remaining_usd ?? -1 },
]

// balanceText says what is left of an upstream's budget: "$42.50 of $50.00",
// "$7.50 used" without a limit, "-" when it cannot be known.
function balanceText(b?: GatewayUpstream['balance']): string {
  if (!b) return '-'
  const usd = (v: number) => '$' + v.toFixed(2)
  if (b.remaining_usd != null && b.limit_usd != null) return usd(b.remaining_usd) + ' of ' + usd(b.limit_usd)
  return usd(b.used_usd) + ' used'
}

function balanceTitle(b?: GatewayUpstream['balance']): string {
  if (!b) return 'No balance: OpenRouter reports one; set monthly_limit_usd for others'
  const how = b.source === 'estimate'
    ? 'Estimate: the monthly limit less the cost this gateway recorded this ' + b.period
    : 'From OpenRouter, for the key (' + b.period + ')'
  return b.error ? how + '. Last check failed: ' + b.error : how
}

// Upstreams added from the console are edited and deleted here; the
// configuration's are read-only.
const upstreamDialogOpen = ref(false)
const upstreamNames = computed(() => upstreams.value.map(u => u.name))
const editingUpstream = ref<CatalogUpstream | null>(null)

function openAddUpstream() {
  editingUpstream.value = null
  upstreamDialogOpen.value = true
}

function openEditUpstream(u: CatalogUpstream) {
  editingUpstream.value = u
  upstreamDialogOpen.value = true
}

const pendingUpstreamDelete = ref<CatalogUpstream | null>(null)
const upstreamDeleteOpen = ref(false)

function askDeleteUpstream(u: CatalogUpstream) {
  pendingUpstreamDelete.value = u
  upstreamDeleteOpen.value = true
}

async function doDeleteUpstream() {
  if (!pendingUpstreamDelete.value) return
  await aiApi.gateway.deleteUpstream(pendingUpstreamDelete.value.name)
  await reloadCatalog()
}

// After a console write: the upstreams, the aliases (and with them the
// grant form's choices) and what of the console's entries applies.
async function reloadCatalog() {
  await Promise.all([load(), loadConsole()])
}

// ---- Aliases --------------------------------------------------------------

// Prices are US dollars per million tokens; the table shows input and
// output, the inspector every price.
function priceSummary(p?: GatewayPrices): string {
  if (!p) return ''
  const parts = [
    p.input && `in ${fmtUsd(p.input)}`, p.output && `out ${fmtUsd(p.output)}`,
    p.request && `${fmtUsd(p.request)} a call`, p.web_search && `${fmtUsd(p.web_search)} a search`,
  ].filter(Boolean)
  return parts.length ? parts.join(', ') : 'cache only'
}

const aliasColumns: Column<CatalogAlias>[] = [
  { key: 'name', label: 'Alias', sortable: true },
  { key: 'source', label: 'Source', sortable: true, value: a => sourceLabel(a.source).label },
  { key: 'type', label: 'Type', sortable: true },
  { key: 'upstream', label: 'Upstream', sortable: true },
  { key: 'model', label: 'Model', sortable: true },
  { key: 'fixed', label: 'Fixed', value: a => [a.dimensions ? `${a.dimensions} dimensions` : '', a.input_type ?? ''].filter(Boolean).join(', ') },
  { key: 'prices', label: 'Prices', value: a => priceSummary(a.prices) },
  { key: 'fallback', label: 'Fallback', sortable: true, value: a => a.fallback ?? '' },
  { key: 'data_collection', label: 'Data collection', sortable: true },
  { key: 'zdr', label: 'Zero retention', value: a => (a.zdr ? 'yes' : 'no') },
  { key: 'providers', label: 'Providers', value: a => a.providers.join(', ') },
]

// aliasTypes is each alias's type, for the alias lists of the upstreams
// and the grants.
const aliasTypes = computed<Record<string, string>>(() => Object.fromEntries(aliases.value.map(a => [a.name, a.type])))

const selectedAlias = ref<CatalogAlias | null>(null)
const aliasOpen = ref(false)

function openAlias(a: CatalogAlias) {
  selectedAlias.value = a
  aliasOpen.value = true
}

const aliasDialogOpen = ref(false)
const editingAlias = ref<CatalogAlias | null>(null)

function openAddAlias() {
  editingAlias.value = null
  aliasDialogOpen.value = true
}

function openEditAlias(a: CatalogAlias) {
  editingAlias.value = a
  aliasDialogOpen.value = true
}

const pendingAliasDelete = ref<CatalogAlias | null>(null)
const aliasDeleteOpen = ref(false)

function askDeleteAlias(a: CatalogAlias) {
  pendingAliasDelete.value = a
  aliasDeleteOpen.value = true
}

async function doDeleteAlias() {
  if (!pendingAliasDelete.value) return
  await aiApi.gateway.deleteAlias(pendingAliasDelete.value.name)
  await reloadCatalog()
}

const PER_M = 'US dollars per million tokens'
const UNPRICED = 'No price is set and the upstream reports no cost: the calls are recorded at $0 and count nothing against a budget'

const aliasFacts = computed<Fact[]>(() => {
  const a = selectedAlias.value
  if (!a) return []
  const p = a.prices ?? {}
  return [
    { label: 'Source', value: sourceLabel(a.source).label, title: sourceLabel(a.source).title },
    { label: 'Type', value: a.type },
    { label: 'Upstream', value: a.upstream },
    { label: 'Model', value: a.model, mono: true },
    { label: 'Dimensions', value: a.dimensions },
    { label: 'Input type', value: a.input_type },
    { label: 'Fallback', value: a.fallback },
    { label: 'Fallback policy', value: a.fallback_policy, title: 'account: the fallback may send under a looser data policy than the alias' },
    { label: 'Data collection', value: a.data_collection },
    { label: 'Zero retention', value: a.zdr ? 'yes' : 'no' },
    { label: 'Providers', value: a.providers.length ? a.providers.join(', ') : 'any', mono: a.providers.length > 0 },
    { label: 'Input price', value: fmtUsd(p.input), title: PER_M },
    { label: 'Output price', value: fmtUsd(p.output), title: PER_M },
    { label: 'Cache read price', value: fmtUsd(p.cache_read), title: PER_M },
    { label: 'Cache write, 5 min', value: fmtUsd(p.cache_write_5m), title: PER_M },
    { label: 'Cache write, 1 hour', value: fmtUsd(p.cache_write_1h), title: PER_M },
    { label: 'Price per call', value: fmtUsd(p.request), title: 'US dollars per call' },
    { label: 'Price per web search', value: fmtUsd(p.web_search), title: 'US dollars per web search the model runs' },
    { label: 'US inference factor', value: p.us_factor, title: 'Multiplies every token price of a call that asks for US inference' },
    { label: 'Fast mode factor', value: p.fast_factor, title: 'Multiplies every rate of a call run in fast mode' },
    { label: 'Long prompt above', value: p.long_prompt_tokens ? `${fmtInt(p.long_prompt_tokens)} tokens` : undefined },
    { label: 'Long prompt factor', value: p.long_prompt_factor, title: 'Multiplies every rate of a prompt above the long prompt tokens' },
    ...(a.unpriced ? [{ label: 'Priced', value: 'no', title: UNPRICED }] : []),
  ]
})

// ---- Grants ---------------------------------------------------------------

function budgetSummary(b?: GatewayBudget): string {
  if (!b) return ''
  return [b.daily_usd && `${fmtUsd(b.daily_usd)} a day`, b.monthly_usd && `${fmtUsd(b.monthly_usd)} a month`].filter(Boolean).join(', ')
}

// A static grant comes from the host configuration, a managed one from a
// managed agent; neither is changed here.
function grantSource(g: GatewayGrant): string {
  return g.static ? 'static' : g.managed_by ? 'managed' : 'stored'
}

function grantSourceTitle(g: GatewayGrant): string {
  if (g.static) return 'From the host configuration; read-only'
  if (g.managed_by) return `Managed by ${g.managed_by}; read-only`
  return ''
}

const grantColumns: Column<GatewayGrant>[] = [
  { key: 'identity', label: 'Identity', sortable: true, value: g => `${grantLabel(g.identity)} ${g.identity}` },
  { key: 'aliases', label: 'Aliases', value: g => g.aliases.join(', '), class: 'whitespace-normal' },
  { key: 'budget', label: 'Budget', value: g => budgetSummary(g.budget) },
  { key: 'source', label: 'Source', sortable: true, value: g => grantSource(g) },
  { key: 'updated', label: 'Changed', value: g => g.updated_at ?? '' },
]

const ALL = '*'
const dialogOpen = ref(false)
const editing = ref<GatewayGrant | null>(null)
const formIdentity = ref('')
const formAliases = ref<string[]>([])
const formDaily = ref('')
const formMonthly = ref('')
const busy = ref(false)

function openCreate() {
  editing.value = null
  formIdentity.value = ''
  formAliases.value = []
  formDaily.value = ''
  formMonthly.value = ''
  dialogOpen.value = true
}

function openEdit(g: GatewayGrant) {
  editing.value = g
  formIdentity.value = g.identity
  formAliases.value = [...g.aliases]
  formDaily.value = g.budget?.daily_usd ?? ''
  formMonthly.value = g.budget?.monthly_usd ?? ''
  dialogOpen.value = true
}

function toggleAlias(name: string, on: boolean) {
  const set = new Set(formAliases.value)
  if (on) set.add(name)
  else set.delete(name)
  formAliases.value = [...set].sort()
}

// A budget is a decimal amount of US dollars, sent as written.
const DECIMAL = /^\d+(\.\d+)?$/

function formBudget(): GatewayBudget | undefined | null {
  const daily = formDaily.value.trim()
  const monthly = formMonthly.value.trim()
  if ((daily && !DECIMAL.test(daily)) || (monthly && !DECIMAL.test(monthly))) return null
  if (!daily && !monthly) return undefined
  const b: GatewayBudget = {}
  if (daily) b.daily_usd = daily
  if (monthly) b.monthly_usd = monthly
  return b
}

async function saveGrant() {
  const identity = formIdentity.value.trim()
  if (!identity) {
    toast.error('An identity is required.')
    return
  }
  const budget = formBudget()
  if (budget === null) {
    toast.error('A budget is an amount in US dollars, such as 5 or 12.50.')
    return
  }
  busy.value = true
  try {
    await aiApi.gateway.putGrant(identity, { aliases: formAliases.value, budget })
    toast.success(`Saved the grant of ${identity}`)
    dialogOpen.value = false
    await Promise.all([load(), loadSpend()])
    await nameIdentities()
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

// ---- Keys -----------------------------------------------------------------

function expired(k: GatewayKey): boolean {
  return !!k.expires_at && !isZeroTime(k.expires_at) && new Date(k.expires_at).getTime() <= Date.now()
}

function keyState(k: GatewayKey): { tone: Tone; label: string } {
  return expired(k) ? { tone: 'bad', label: 'Expired' } : { tone: 'good', label: 'Active' }
}

const keyColumns: Column<GatewayKey>[] = [
  { key: 'name', label: 'Name', sortable: true },
  { key: 'id', label: 'ID' },
  { key: 'state', label: 'State', sortable: true, value: k => keyState(k).label },
  { key: 'created_at', label: 'Created', sortable: true },
  { key: 'expires_at', label: 'Expires', sortable: true, value: k => k.expires_at ?? '' },
  { key: 'last_used_at', label: 'Last used', sortable: true, value: k => k.last_used_at ?? '' },
]

function when(iso?: string): string {
  return iso && !isZeroTime(iso) ? fmtRelative(iso) : ''
}

const keyDialogOpen = ref(false)
const keyName = ref('')
const keyDays = ref<string | number>('')
const keyBusy = ref(false)
// The new key with its secret. It lives only while the dialog is open.
const created = ref<GatewayKeyCreated | null>(null)

watch(keyDialogOpen, open => { if (!open) created.value = null })

function openCreateKey() {
  keyName.value = ''
  keyDays.value = ''
  created.value = null
  keyDialogOpen.value = true
}

async function createKey() {
  const name = keyName.value.trim()
  if (!name) {
    toast.error('A name is required.')
    return
  }
  const daysText = String(keyDays.value ?? '').trim()
  const days = daysText ? Number(daysText) : undefined
  if (days !== undefined && (!Number.isInteger(days) || days < 1)) {
    toast.error('The expiry is a whole number of days, at least 1.')
    return
  }
  keyBusy.value = true
  try {
    created.value = await aiApi.gateway.createKey({ name, expires_in_days: days })
    await loadKeys()
    await nameIdentities()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    keyBusy.value = false
  }
}

function selectAll(e: FocusEvent) {
  (e.target as HTMLInputElement).select()
}

async function copyKey() {
  if (!created.value) return
  try {
    await navigator.clipboard.writeText(created.value.key)
    toast.success('Copied the key')
  } catch {
    toast.error('Could not copy. Select the key and copy it.')
  }
}

const pendingRevoke = ref<GatewayKey | null>(null)
const revokeOpen = ref(false)

function askRevoke(k: GatewayKey) {
  pendingRevoke.value = k
  revokeOpen.value = true
}

async function doRevoke() {
  if (!pendingRevoke.value) return
  await aiApi.gateway.deleteKey(pendingRevoke.value.id)
  await loadKeys()
}

// ---- Spend ----------------------------------------------------------------

// The share of a budget spent; null without that budget. A zero budget
// allows nothing, so it is reached at once.
function share(micros: number, usd?: string): number | null {
  if (!usd) return null
  const limit = Number(usd) * 1e6
  if (!Number.isFinite(limit)) return null
  return limit > 0 ? micros / limit : 1
}

function spendState(s: GatewaySpend): { tone: Tone; label: string } {
  const shares = [share(s.daily_micros, s.budget?.daily_usd), share(s.monthly_micros, s.budget?.monthly_usd)]
    .filter((x): x is number => x !== null)
  if (!shares.length) return { tone: 'muted', label: 'No budget' }
  const worst = Math.max(...shares)
  if (worst >= 1) return { tone: 'bad', label: 'Budget reached' }
  if (worst >= 0.8) return { tone: 'warn', label: 'Near budget' }
  return { tone: 'good', label: 'Within budget' }
}


const spendColumns: Column<GatewaySpend>[] = [
  { key: 'identity', label: 'Identity', sortable: true, value: s => `${names.label(s.identity)} ${s.identity}` },
  { key: 'today', label: 'Today', sortable: true, class: 'text-right tabular-nums', value: s => s.daily_micros },
  { key: 'daily_budget', label: 'Daily budget', class: 'text-right tabular-nums', value: s => s.budget?.daily_usd ?? '' },
  { key: 'month', label: 'This month', sortable: true, class: 'text-right tabular-nums', value: s => s.monthly_micros },
  { key: 'monthly_budget', label: 'Monthly budget', class: 'text-right tabular-nums', value: s => s.budget?.monthly_usd ?? '' },
  { key: 'state', label: 'State', sortable: true, value: s => spendState(s).label },
  { key: 'source', label: 'Budget from', sortable: true, value: s => budgetSourceLabel(s.budget_source, s.managed_by) },
]

function pct(micros: number, usd?: string): string {
  const r = share(micros, usd)
  return r === null ? '' : `${Math.round(r * 100)}%`
}

const selectedSpend = ref<GatewaySpend | null>(null)
const spendOpen = ref(false)
const sessions = ref<AIUsageSession[]>([])
const sessionsLoading = ref(false)
const sessionsError = ref('')
// The inspector's sessions cover the console's time range, read again
// when it changes while the inspector is open.
const sessionRange = useTimeRange()
watch(sessionRange.key, () => {
  if (spendOpen.value && selectedSpend.value) void openSpend(selectedSpend.value)
})

async function openSpend(s: GatewaySpend) {
  selectedSpend.value = s
  spendOpen.value = true
  sessions.value = []
  sessionsError.value = ''
  sessionsLoading.value = true
  try {
    const rows = await aiApi.usage.sessions(sessionRange.since(), s.identity, sessionRange.until())
    if (selectedSpend.value === s) sessions.value = rows
  } catch (e) {
    if (selectedSpend.value === s) sessionsError.value = errorMessage(e)
  } finally {
    if (selectedSpend.value === s) sessionsLoading.value = false
  }
}

const spendFacts = computed<Fact[]>(() => {
  const s = selectedSpend.value
  if (!s) return []
  const who = names.lookup(s.identity)
  return [
    { label: 'Identity', value: s.identity, mono: true },
    ...(who ? [
      { label: 'Kind', value: who.kind },
      { label: 'Account', value: who.account_name, title: who.account_id },
    ] : []),
    { label: 'State', value: spendState(s).label },
    { label: 'Day', value: s.day },
    { label: 'Spent today', value: fmtSpend(s.daily_micros) },
    { label: 'Daily budget', value: fmtUsd(s.budget?.daily_usd) || 'none' },
    { label: 'Month', value: s.month },
    { label: 'Spent this month', value: fmtSpend(s.monthly_micros) },
    { label: 'Monthly budget', value: fmtUsd(s.budget?.monthly_usd) || 'none' },
    { label: 'Budget from', value: budgetSourceLabel(s.budget_source, s.managed_by) || 'none' },
    ...(s.override ? [
      { label: 'Override set by', value: names.label(s.override.set_by), title: s.override.set_by },
      { label: 'Override set', value: fmtDateTime(s.override.set_at) },
      { label: 'Configured budget', value: budgetText(s.configured) },
      { label: 'Configured in', value: budgetSourceLabel(s.configured_source, s.managed_by) || 'none' },
    ] : []),
    ...(s.managed_by ? [{ label: 'Agent definition', value: s.managed_by, mono: true }] : []),
  ]
})

// ---- Budget overrides ---------------------------------------------------------

// One dialog sets a budget over the configured one: the default's
// (identity empty) or one identity's. Saving applies at once; "Return to
// configured" removes the override.
const overridesOn = computed(() => budgets.value?.overrides_enabled ?? false)
const budgetOpen = ref(false)
const budgetIdentity = ref('')
const budgetForDefault = ref(false)
const budgetIdentityFixed = ref(false)
const budgetDaily = ref('')
const budgetMonthly = ref('')
const budgetBusy = ref(false)
// What the dialog's target has now: its override, and the configured
// budget the override replaces.
const budgetHasOverride = ref(false)
const budgetConfigured = ref('')

// Identities the dialog offers: every grant's and every spending one's.
const knownIdentities = computed(() => [...new Set([...grants.value.map(g => g.identity), ...spend.value.map(s => s.identity)])].sort())

function openDefaultBudget() {
  const b = budgets.value
  budgetForDefault.value = true
  budgetIdentityFixed.value = true
  budgetIdentity.value = ''
  budgetDaily.value = b?.effective.daily_usd ?? ''
  budgetMonthly.value = b?.effective.monthly_usd ?? ''
  budgetHasOverride.value = !!b?.default
  budgetConfigured.value = `${budgetText(b?.configured)} (the gateway's configuration)`
  budgetOpen.value = true
}

function openIdentityBudget(s?: GatewaySpend) {
  budgetForDefault.value = false
  budgetIdentityFixed.value = !!s
  budgetIdentity.value = s?.identity ?? ''
  budgetDaily.value = s?.budget.daily_usd ?? ''
  budgetMonthly.value = s?.budget.monthly_usd ?? ''
  budgetHasOverride.value = !!s?.override
  budgetConfigured.value = s ? `${budgetText(s.configured)}${s.configured_source ? ` (${budgetSourceLabel(s.configured_source, s.managed_by)})` : ''}` : ''
  budgetOpen.value = true
}

// Spend rows hand openIdentityBudget the row; the header button none.
function editRowBudget(s: GatewaySpend) {
  openIdentityBudget(s)
}
function addIdentityBudget() {
  openIdentityBudget()
}

const budgetTitle = computed(() => (budgetForDefault.value ? 'Default budget' : budgetIdentityFixed.value ? `Budget of ${names.label(budgetIdentity.value)}` : 'Set a budget'))

async function saveBudget() {
  const input = budgetInput(budgetDaily.value, budgetMonthly.value)
  if (input === null) {
    toast.error('A budget is an amount in US dollars, such as 5 or 12.50.')
    return
  }
  const identity = budgetIdentity.value.trim()
  if (!budgetForDefault.value && !identity) {
    toast.error('An identity is required.')
    return
  }
  budgetBusy.value = true
  try {
    if (budgetForDefault.value) await aiApi.gateway.putDefaultBudget(input)
    else await aiApi.gateway.putIdentityBudget(identity, input)
    toast.success(budgetForDefault.value ? 'The default budget applies now' : `The budget of ${names.label(identity)} applies now`)
    budgetOpen.value = false
    await loadSpend()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    budgetBusy.value = false
  }
}

async function returnToConfigured() {
  budgetBusy.value = true
  try {
    if (budgetForDefault.value) await aiApi.gateway.deleteDefaultBudget()
    else await aiApi.gateway.deleteIdentityBudget(budgetIdentity.value.trim())
    toast.success('Back to the configured budget')
    budgetOpen.value = false
    await loadSpend()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    budgetBusy.value = false
  }
}

const sessionColumns: Column<AIUsageSession>[] = [
  { key: 'session_id', label: 'Session' },
  { key: 'last_seen', label: 'Last call' },
  { key: 'calls', label: 'Calls', class: 'text-right tabular-nums' },
  { key: 'cost', label: 'Cost', class: 'text-right tabular-nums', value: s => s.usage.cost_micros ?? 0 },
]

function setTab(v: string | number) {
  tab.value = v as Tab
}
</script>

<template>
  <PageHeader>
    <Button v-if="tab === 'upstreams' && !notConfigured" size="sm" @click="openAddUpstream"><PlusIcon /> Add upstream</Button>
    <Button v-if="tab === 'aliases' && !notConfigured" size="sm" @click="openAddAlias"><PlusIcon /> Add alias</Button>
    <Button v-if="tab === 'grants' && !notConfigured" size="sm" @click="openCreate"><PlusIcon /> Add grant</Button>
    <Button v-if="tab === 'keys' && !notConfigured" size="sm" @click="openCreateKey"><PlusIcon /> Create key</Button>
    <Button v-if="tab === 'spend' && !notConfigured && overridesOn" size="sm" @click="addIdentityBudget"><PlusIcon /> Set a budget</Button>
    <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
  </PageHeader>

  <AppNotice v-if="notice" tone="bad">{{ notice }}</AppNotice>
  <AppNotice v-if="consoleNotices.length && (tab === 'upstreams' || tab === 'aliases')" tone="warn">
    <p v-for="m in consoleNotices" :key="m" class="whitespace-pre-line">{{ m }}</p>
  </AppNotice>

  <div class="flex flex-col gap-4 px-6 pb-6">
    <PageTabs :tabs="tabItems" :model-value="tab" label="Gateway views" @update:model-value="setTab" />

    <DataTable
      v-if="tab === 'upstreams'"
      :columns="upstreamColumns"
      :rows="upstreams"
      :row-key="u => u.name"
      :loading="loading && !upstreams.length"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'The gateway has no upstreams configured.'"
      :searchable="false"
    >
      <template #cell-name="{ row }">
        <div class="flex flex-col">
          <span class="font-medium">{{ row.name }}</span>
          <span class="text-xs text-muted-foreground">{{ row.kind }}, {{ row.timeout_seconds }} s timeout</span>
        </div>
      </template>
      <template #cell-source="{ row }">
        <Badge :variant="row.source === 'console' ? 'outline' : 'secondary'" :title="sourceLabel(row.source).title">{{ sourceLabel(row.source).label }}</Badge>
      </template>
      <template #cell-base_url="{ row }"><span class="font-mono text-xs text-muted-foreground">{{ row.base_url }}</span></template>
      <template #cell-credential="{ row }">
        <span class="font-mono text-xs">{{ row.credential || '-' }}</span>
        <span v-if="row.credential_file" class="block text-xs text-muted-foreground">from a file</span>
      </template>
      <template #cell-aliases="{ row }">
        <AliasList :names="row.aliases" :types="aliasTypes" />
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
      <template #cell-balance="{ row }">
        <span :class="row.balance ? '' : 'text-muted-foreground'" :title="balanceTitle(row.balance)">{{ balanceText(row.balance) }}</span>
      </template>
      <template #actions="{ row }">
        <template v-if="row.source === 'console'">
          <Button variant="ghost" size="icon-sm" aria-label="Edit" title="Edit" @click="openEditUpstream(row)"><PencilIcon /></Button>
          <Button variant="ghost" size="icon-sm" aria-label="Delete" title="Delete" @click="askDeleteUpstream(row)"><Trash2Icon /></Button>
        </template>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'aliases'"
      :columns="aliasColumns"
      :rows="aliases"
      :row-key="a => a.name"
      :loading="loading && !aliases.length"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'The gateway has no aliases configured.'"
      :searchable="false"
      clickable
      @row-click="openAlias"
    >
      <template #cell-name="{ row }"><span class="font-medium">{{ row.name }}</span></template>
      <template #cell-source="{ row }">
        <Badge :variant="row.source === 'console' ? 'outline' : 'secondary'" :title="sourceLabel(row.source).title">{{ sourceLabel(row.source).label }}</Badge>
      </template>
      <template #cell-type="{ row }"><Badge variant="outline">{{ row.type }}</Badge></template>
      <template #cell-model="{ row }"><span class="font-mono text-xs">{{ row.model }}</span></template>
      <template #cell-prices="{ row }">
        <span v-if="row.unpriced" :title="UNPRICED"><ToneLabel tone="warn" label="Not priced" /></span>
        <span v-else-if="row.prices" class="whitespace-nowrap tabular-nums" :title="PER_M">{{ priceSummary(row.prices) }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-fallback="{ row }">
        <span v-if="row.fallback">{{ row.fallback }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-providers="{ row }">
        <span v-if="row.providers.length" class="font-mono text-xs">{{ row.providers.join(', ') }}</span>
        <span v-else class="text-muted-foreground">any</span>
      </template>
      <template #actions="{ row }">
        <template v-if="row.source === 'console'">
          <Button variant="ghost" size="icon-sm" aria-label="Edit" title="Edit" @click.stop="openEditAlias(row)"><PencilIcon /></Button>
          <Button variant="ghost" size="icon-sm" aria-label="Delete" title="Delete" @click.stop="askDeleteAlias(row)"><Trash2Icon /></Button>
        </template>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'grants'"
      :columns="grantColumns"
      :rows="grants"
      :row-key="g => `${g.static ? 'static' : 'stored'}:${g.identity}`"
      :loading="loading && !grants.length"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'No grants. Account administrators may call every alias; everyone else needs a grant.'"
      search-placeholder="Filter grants..."
    >
      <template #cell-identity="{ row }">
        <span v-if="names.lookup(row.identity)" :title="row.identity">{{ grantLabel(row.identity) }}</span>
        <span v-else class="font-mono text-xs">{{ row.identity }}</span>
      </template>
      <template #cell-aliases="{ row }">
        <AliasList :names="row.aliases" :types="aliasTypes" :total="aliases.length" />
      </template>
      <template #cell-budget="{ row }">
        <span v-if="budgetSummary(row.budget)" class="whitespace-nowrap">{{ budgetSummary(row.budget) }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-source="{ row }">
        <Badge :variant="row.static || row.managed_by ? 'secondary' : 'outline'" :title="grantSourceTitle(row)">{{ grantSource(row) }}</Badge>
      </template>
      <template #cell-updated="{ row }">
        <span v-if="row.updated_at" class="text-muted-foreground" :title="identityTitle(row.updated_by)">{{ fmtRelative(row.updated_at) }}</span>
      </template>
      <template #actions="{ row }">
        <template v-if="!row.static && !row.managed_by">
          <Button variant="ghost" size="icon-sm" aria-label="Edit" @click="openEdit(row)"><PencilIcon /></Button>
          <Button variant="ghost" size="icon-sm" aria-label="Delete" @click="pendingDelete = row; confirmOpen = true"><Trash2Icon /></Button>
        </template>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'keys'"
      :columns="keyColumns"
      :rows="keys"
      :row-key="k => k.id"
      :loading="keysLoading && !keys.length"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'You have no gateway keys.'"
      search-placeholder="Filter keys..."
    >
      <template #cell-name="{ row }"><span class="font-medium" :title="identityTitle(row.identity)">{{ row.name }}</span></template>
      <template #cell-id="{ row }"><span class="font-mono text-xs text-muted-foreground">{{ row.id }}</span></template>
      <template #cell-state="{ row }"><ToneLabel :tone="keyState(row).tone" :label="keyState(row).label" /></template>
      <template #cell-created_at="{ row }">
        <span class="text-muted-foreground" :title="fmtDateTime(row.created_at)">{{ when(row.created_at) }}</span>
      </template>
      <template #cell-expires_at="{ row }">
        <span v-if="when(row.expires_at)" class="text-muted-foreground" :title="fmtDateTime(row.expires_at)">{{ when(row.expires_at) }}</span>
        <span v-else class="text-muted-foreground">never</span>
      </template>
      <template #cell-last_used_at="{ row }">
        <span v-if="when(row.last_used_at)" class="text-muted-foreground" :title="fmtDateTime(row.last_used_at)">{{ when(row.last_used_at) }}</span>
        <span v-else class="text-muted-foreground">never</span>
      </template>
      <template #actions="{ row }">
        <Button variant="ghost" size="icon-sm" aria-label="Revoke" @click="askRevoke(row)"><Trash2Icon /></Button>
      </template>
    </DataTable>

    <div v-else class="grid gap-3">
    <div
      v-if="budgets && !notConfigured"
      class="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border bg-card px-4 py-3 text-sm"
    >
      <span class="font-medium">Default budget</span>
      <span class="tabular-nums">{{ budgetText(budgets.effective) }}</span>
      <span v-if="budgets.default" class="text-muted-foreground" :title="fmtDateTime(budgets.default.set_at)">
        override by {{ names.label(budgets.default.set_by) }}, {{ fmtRelative(budgets.default.set_at) }}; configured {{ budgetText(budgets.configured) }}
      </span>
      <span v-else class="text-muted-foreground">configured</span>
      <span class="ml-auto flex items-center gap-2">
        <Button v-if="overridesOn" variant="outline" size="sm" @click="openDefaultBudget"><PencilIcon /> Edit</Button>
        <span v-else class="text-xs text-muted-foreground" title="The gateway's budget_overrides is false: budgets are set in its configuration alone">Set in the configuration</span>
      </span>
    </div>
    <DataTable
      :columns="spendColumns"
      :rows="spend"
      :row-key="s => s.identity"
      :loading="spendLoading && !spend.length"
      :empty-text="notConfigured ? NOT_CONFIGURED : 'No spend recorded this month.'"
      search-placeholder="Filter identities..."
      clickable
      @row-click="openSpend"
    >
      <template #cell-identity="{ row }">
        <span :class="names.lookup(row.identity) ? '' : 'font-mono text-xs'" :title="row.identity">{{ names.label(row.identity) }}</span>
      </template>
      <template #cell-today="{ row }">
        {{ fmtSpend(row.daily_micros) }}
        <span v-if="pct(row.daily_micros, row.budget?.daily_usd)" class="block text-xs text-muted-foreground">{{ pct(row.daily_micros, row.budget?.daily_usd) }}</span>
      </template>
      <template #cell-daily_budget="{ row }">
        <span v-if="row.budget?.daily_usd">{{ fmtUsd(row.budget.daily_usd) }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-month="{ row }">
        {{ fmtSpend(row.monthly_micros) }}
        <span v-if="pct(row.monthly_micros, row.budget?.monthly_usd)" class="block text-xs text-muted-foreground">{{ pct(row.monthly_micros, row.budget?.monthly_usd) }}</span>
      </template>
      <template #cell-monthly_budget="{ row }">
        <span v-if="row.budget?.monthly_usd">{{ fmtUsd(row.budget.monthly_usd) }}</span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template #cell-state="{ row }"><ToneLabel :tone="spendState(row).tone" :label="spendState(row).label" /></template>
      <template #cell-source="{ row }">
        <span v-if="budgetSourceLabel(row.budget_source, row.managed_by)" :title="row.managed_by || undefined">
          <Badge v-if="row.budget_source === 'override'" variant="secondary">override</Badge>
          <template v-else>{{ budgetSourceLabel(row.budget_source, row.managed_by) }}</template>
        </span>
        <span v-else class="text-muted-foreground">-</span>
      </template>
      <template v-if="overridesOn" #actions="{ row }">
        <Button variant="ghost" size="icon-sm" aria-label="Edit budget" title="Edit budget" @click.stop="editRowBudget(row)"><PencilIcon /></Button>
      </template>
    </DataTable>
    </div>
  </div>

  <InspectorSheet v-model:open="aliasOpen" :title="selectedAlias?.name ?? ''" :facts="aliasFacts" />

  <InspectorSheet v-model:open="spendOpen" :title="names.label(selectedSpend?.identity)" :facts="spendFacts">
    <div class="flex flex-col gap-2">
      <h3 class="text-sm font-medium">Sessions {{ sessionRange.phrase.value }}</h3>
      <AppNotice v-if="sessionsError" tone="bad" inline>{{ sessionsError }}</AppNotice>
      <DataTable
        class="text-xs"
        :columns="sessionColumns"
        :rows="sessions"
        :row-key="s => s.session_id"
        :loading="sessionsLoading"
        empty-text="No calls with a session id."
        :searchable="false"
        max-height="20rem"
      >
        <template #cell-session_id="{ row }"><span class="font-mono" :title="row.session_id">{{ row.session_id.slice(0, 8) }}</span></template>
        <template #cell-last_seen="{ row }">
          <span class="text-muted-foreground" :title="fmtDateTime(row.last_seen)">{{ fmtRelative(row.last_seen) }}</span>
        </template>
        <template #cell-calls="{ row }">{{ fmtInt(row.calls) }}</template>
        <template #cell-cost="{ row }">{{ fmtCost(row.usage.cost_micros) }}</template>
      </DataTable>
    </div>
  </InspectorSheet>

  <Dialog v-model:open="budgetOpen">
    <DialogContent>
      <DialogHeader>
        <DialogTitle>{{ budgetTitle }}</DialogTitle>
        <DialogDescription>
          Applies to the next call and is kept until you return to the configured budget. Empty is no limit.
        </DialogDescription>
      </DialogHeader>
      <form id="budget-form" class="grid gap-4" @submit.prevent="saveBudget">
        <div v-if="!budgetForDefault" class="grid gap-1.5">
          <Label for="bidentity">Identity</Label>
          <Input
            id="bidentity" v-model="budgetIdentity" list="budget-identities" required :disabled="budgetIdentityFixed"
            class="font-mono" autocomplete="off" placeholder="A user's {account}:{email} or a public key"
          />
          <datalist id="budget-identities">
            <option v-for="id in knownIdentities" :key="id" :value="id">{{ names.label(id) }}</option>
          </datalist>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="bdaily">Daily (USD)</Label>
            <Input id="bdaily" v-model="budgetDaily" inputmode="decimal" placeholder="No limit" />
          </div>
          <div class="grid gap-1.5">
            <Label for="bmonthly">Monthly (USD)</Label>
            <Input id="bmonthly" v-model="budgetMonthly" inputmode="decimal" placeholder="No limit" />
          </div>
        </div>
        <p v-if="budgetConfigured" class="text-xs text-muted-foreground">Configured: {{ budgetConfigured }}</p>
      </form>
      <DialogFooter class="gap-2">
        <Button v-if="budgetHasOverride" variant="outline" :disabled="budgetBusy" @click="returnToConfigured">Return to configured</Button>
        <Button type="submit" form="budget-form" :disabled="budgetBusy">Save</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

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
        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="gdaily" title="US dollars; empty is the gateway's default">Daily budget (USD)</Label>
            <Input id="gdaily" v-model="formDaily" inputmode="decimal" placeholder="default" autocomplete="off" class="tabular-nums" />
          </div>
          <div class="grid gap-1.5">
            <Label for="gmonthly" title="US dollars; empty is the gateway's default">Monthly budget (USD)</Label>
            <Input id="gmonthly" v-model="formMonthly" inputmode="decimal" placeholder="default" autocomplete="off" class="tabular-nums" />
          </div>
        </div>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="dialogOpen = false">Cancel</Button>
        <Button type="submit" form="grant-form" :disabled="busy">{{ busy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>

  <Dialog v-model:open="keyDialogOpen">
    <DialogContent>
      <template v-if="created">
        <DialogHeader>
          <DialogTitle>Key {{ created.name }} created</DialogTitle>
          <DialogDescription>It calls the gateway as {{ names.label(created.identity) }}.</DialogDescription>
        </DialogHeader>
        <AppNotice tone="warn" inline>Copy the key now. It will not be shown again.</AppNotice>
        <div class="flex items-center gap-2">
          <Input :model-value="created.key" readonly class="font-mono text-xs" aria-label="Key" @focus="selectAll" />
          <Button variant="outline" size="icon" aria-label="Copy the key" @click="copyKey"><CopyIcon /></Button>
        </div>
        <DialogFooter>
          <Button @click="keyDialogOpen = false">Done</Button>
        </DialogFooter>
      </template>
      <template v-else>
        <DialogHeader>
          <DialogTitle>Create key</DialogTitle>
          <DialogDescription>A key for your own identity, for a client that cannot send a platform token.</DialogDescription>
        </DialogHeader>
        <form id="key-form" class="grid gap-4" @submit.prevent="createKey">
          <div class="grid gap-1.5">
            <Label for="kname">Name</Label>
            <Input id="kname" v-model="keyName" required autocomplete="off" />
          </div>
          <div class="grid gap-1.5">
            <Label for="kdays">Expires after (days)</Label>
            <Input id="kdays" v-model="keyDays" type="number" min="1" step="1" placeholder="never" class="tabular-nums" />
          </div>
        </form>
        <DialogFooter>
          <Button variant="outline" @click="keyDialogOpen = false">Cancel</Button>
          <Button type="submit" form="key-form" :disabled="keyBusy">{{ keyBusy ? 'Creating' : 'Create' }}</Button>
        </DialogFooter>
      </template>
    </DialogContent>
  </Dialog>

  <GatewayUpstreamDialog
    v-model:open="upstreamDialogOpen"
    :upstream="editingUpstream"
    :names="upstreamNames"
    @changed="reloadCatalog"
  />

  <GatewayAliasDialog
    v-model:open="aliasDialogOpen"
    :alias="editingAlias"
    :aliases="aliases"
    :upstreams="upstreams"
    @changed="reloadCatalog"
  />

  <ConfirmDialog
    v-model:open="upstreamDeleteOpen"
    title="Delete upstream?"
    :description="`Upstream ${pendingUpstreamDelete?.name} is removed from the gateway. Its key stays in the vault.`"
    confirm-text="Delete"
    destructive
    :action="doDeleteUpstream"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="aliasDeleteOpen"
    title="Delete alias?"
    :description="`Alias ${pendingAliasDelete?.name} is removed from the gateway; a call that names it is refused.`"
    confirm-text="Delete"
    destructive
    :action="doDeleteAlias"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="confirmOpen"
    title="Remove grant?"
    :description="`${grantLabel(pendingDelete?.identity)} will no longer be able to call the gateway's aliases.`"
    confirm-text="Remove"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="revokeOpen"
    title="Revoke key?"
    :description="`${pendingRevoke?.name} stops working at once; a client that uses it is refused.`"
    confirm-text="Revoke"
    destructive
    :action="doRevoke"
    @error="m => toast.error(m)"
  />
</template>
