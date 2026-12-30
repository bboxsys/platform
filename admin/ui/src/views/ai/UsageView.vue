<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { watchDebounced } from '@vueuse/core'
import { ActivityIcon, AlertTriangleIcon, ArrowDownToLineIcon, ArrowUpFromLineIcon, CircleDollarSignIcon, DatabaseIcon, RefreshCwIcon, XIcon } from '@lucide/vue'
import { aiApi, type UsageGroupField } from '@/api/admin'
import { sumUsageGroups, useAsync, usePolling, useTimeRange, errorMessage } from '@bboxsys/ui'
import type { AIInstanceSummary, AIUsageGroup, AIUsageRecord, AIUsageSession, AIUsageTotals } from '@bboxsys/ui'
import { fmtDateTime, fmtInt, fmtRelative, shortKey } from '@bboxsys/ui'
import { AppNotice, DataTable, MetricTile, PageHeader, PageTabs, StatusBadge, TermList, type Column } from '@bboxsys/ui'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import { NOTIONAL_TITLE, fmtCost, notionalMicros, spentMicros } from '@/lib/spend'
import { useIdentityNames } from '@/lib/identityNames'
import { ON_BEHALF_NONE, foldUsage, onBehalfText } from '@/lib/usageGroups'

const route = useRoute()
const router = useRouter()

const PAGE = 100
const ALL = '__all__'
const EMPTY = 'No AI instance has reported yet. Usage appears here once an assistant runs.'

// The tiles and the Models, Identities, Aliases, On behalf of and Sessions
// tabs cover the console's time range (the toolbar's picker). The store keeps 30
// days, so a longer range shows those. The Runs tab lists every run the
// store keeps, newest first, and the Instances tab each instance's totals
// since it started.
const { since, until, phrase: rangePhrase, key: rangeKey } = useTimeRange()

const instances = useAsync(() => aiApi.usage.instances(), [] as AIInstanceSummary[])
// One summary read grouped by every field a tab shows, folded per field on
// the page: the rows of each tab add up to the same totals as a read
// grouped by that field alone.
const GROUP_FIELDS: UsageGroupField[] = ['instance', 'model', 'identity', 'alias', 'on_behalf_account', 'on_behalf_user']
const grouped = useAsync(() => aiApi.usage.summary(since(), GROUP_FIELDS, until()), [] as AIUsageGroup[])
const byModel = computed(() => foldUsage(grouped.data.value, 'model'))
const byIdentity = computed(() => foldUsage(grouped.data.value, 'identity'))
const byAlias = computed(() => foldUsage(grouped.data.value, 'alias'))
const byOnBehalfAccount = computed(() => foldUsage(grouped.data.value, 'on_behalf_account'))
const byOnBehalfUser = computed(() => foldUsage(grouped.data.value, 'on_behalf_user'))
const groupsLoading = computed(() => grouped.loading.value && !grouped.data.value.length)
// Sessions read the gateway's records of the period one by one: they load
// when their tab is first shown, not with the page.
const sessions = useAsync(() => aiApi.usage.sessions(since(), undefined, until()), [] as AIUsageSession[])
const sessionsLoaded = ref(false)
async function loadSessions() {
  sessionsLoaded.value = true
  await sessions.run()
}

// Runs, identities and sessions name identities as stored. One request
// names every identity on the page once it has loaded; runs loaded later
// ask only for identities not seen before.
const names = useIdentityNames()

function nameIdentities() {
  return names.resolve([
    ...byIdentity.value.map(g => g.key),
    ...sessions.data.value.map(s => s.identity),
    ...runs.value.map(r => r.user_id),
    // The publishing identity of what arrived over NATS (the collector's
    // stamp), on the runs and the instances.
    ...runs.value.map(r => r.sender),
    ...instances.data.value.map(i => i.sender),
  ])
}

// Search and sort on the name and the raw identity both.
function identityText(id?: string): string {
  return id ? `${names.label(id)} ${id}` : ''
}

// ---- Tabs, kept in ?tab= --------------------------------------------------

type Tab = 'instances' | 'runs' | 'models' | 'identities' | 'aliases' | 'on_behalf_account' | 'on_behalf_user' | 'sessions'
const TAB_ORDER: Tab[] = ['instances', 'runs', 'models', 'identities', 'aliases', 'on_behalf_account', 'on_behalf_user', 'sessions']

const tab = computed<Tab>({
  get: () => (TAB_ORDER.includes(route.query.tab as Tab) ? route.query.tab as Tab : 'instances'),
  set: v => { router.replace({ query: { ...route.query, tab: v === 'instances' ? undefined : v } }) },
})
const tabItems = computed(() => [
  { value: 'instances', label: 'Instances', count: instances.data.value.length },
  { value: 'runs', label: 'Runs' },
  { value: 'models', label: 'Models', count: byModel.value.length },
  { value: 'identities', label: 'Identities', count: byIdentity.value.length },
  { value: 'aliases', label: 'Gateway aliases', count: aliasRows.value.length },
  // Counted without the empty group: the calls that name nobody.
  { value: 'on_behalf_account', label: 'On behalf of (account)', count: byOnBehalfAccount.value.filter(g => g.key).length },
  { value: 'on_behalf_user', label: 'On behalf of (user)', count: byOnBehalfUser.value.filter(g => g.key).length },
  { value: 'sessions', label: 'Gateway sessions', count: sessionsLoaded.value ? sessions.data.value.length : undefined },
])

// ---- Tiles ----------------------------------------------------------------

const totals = computed<AIUsageTotals>(() => sumUsageGroups(grouped.data.value))

// ---- Instances ------------------------------------------------------------

// An instance's numbers are its own totals since it started, from its
// heartbeat: the time range does not apply to them.
const SINCE_STARTED = 'Since the instance started; the time range does not apply'
const instanceColumns: Column<AIInstanceSummary>[] = [
  { key: 'instance', label: 'Instance', sortable: true, value: i => `${i.instance} ${i.service ?? ''}` },
  { key: 'host', label: 'Host', sortable: true },
  { key: 'model', label: 'Model', sortable: true, value: i => i.model ?? '' },
  { key: 'online', label: 'Status', sortable: true, value: i => (i.online ? 'online' : 'offline') },
  { key: 'runs', title: SINCE_STARTED, label: 'Runs', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.runs },
  { key: 'input', title: SINCE_STARTED, label: 'Input', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.usage.input_tokens },
  { key: 'output', title: SINCE_STARTED, label: 'Output', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.usage.output_tokens },
  { key: 'cache_read', title: SINCE_STARTED, label: 'Cache read', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.usage.cache_read_tokens },
  { key: 'cost', title: SINCE_STARTED, label: 'Cost', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.usage.cost_micros ?? 0 },
  { key: 'notional', title: NOTIONAL_TITLE, label: 'Notional', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.notional_micros ?? 0 },
  { key: 'errors', title: SINCE_STARTED, label: 'Errors', sortable: true, class: 'text-right tabular-nums', value: i => i.totals.errors },
  { key: 'last_seen', label: 'Last seen', sortable: true, value: i => i.last_seen },
  { key: 'started_at', label: 'Started', sortable: true, value: i => i.started_at },
]

function showRuns(i: AIInstanceSummary) {
  router.replace({ query: { ...route.query, tab: 'runs', instance: i.instance, host: i.host } })
}

// ---- Runs (server-paged) --------------------------------------------------

// The instance filter lives in the query beside the tab, so a reload or a
// link keeps it; the model filter is typed and stays local.
const runInstance = computed(() => (typeof route.query.instance === 'string' ? route.query.instance : ''))
const runHost = computed(() => (typeof route.query.host === 'string' ? route.query.host : ''))
const modelInput = ref('')
const runModel = ref('')
watchDebounced(modelInput, v => { runModel.value = v.trim() }, { debounce: 300 })

const instanceSelect = computed<string>({
  get: () => (runInstance.value ? `${runInstance.value}@${runHost.value}` : ALL),
  set: v => {
    const i = instances.data.value.find(x => x.id === v)
    router.replace({ query: { ...route.query, instance: i?.instance, host: i?.host } })
  },
})

function clearInstance() {
  router.replace({ query: { ...route.query, instance: undefined, host: undefined } })
}

const runQuery = computed(() => ({
  instance: runInstance.value || undefined,
  host: runHost.value || undefined,
  model: runModel.value || undefined,
}))

// Pages are appended as the reader nears the end and keyed by id, so an
// offset that shifted because new runs arrived in between never shows a run
// twice. Each reload bumps the generation; a page for an older generation
// (the filters changed while it was in flight) is dropped.
const runs = ref<AIUsageRecord[]>([])
const runTotal = ref(0)
const runsLoading = ref(false)
const runsError = ref('')
const runsLoaded = ref(false)
const hasMore = computed(() => runs.value.length < runTotal.value)
let generation = 0

function fetchRuns(offset: number) {
  return aiApi.usage.runs({ ...runQuery.value, limit: PAGE, offset })
}

async function reloadRuns() {
  const gen = ++generation
  runsLoading.value = true
  runsError.value = ''
  try {
    const page = await fetchRuns(0)
    if (gen !== generation) return
    runs.value = page.records ?? []
    runTotal.value = page.total
    runsLoaded.value = true
  } catch (e) {
    if (gen === generation) runsError.value = errorMessage(e)
  } finally {
    if (gen === generation) runsLoading.value = false
  }
}

async function loadMoreRuns() {
  if (runsLoading.value || !hasMore.value) return
  const gen = generation
  runsLoading.value = true
  try {
    const page = await fetchRuns(runs.value.length)
    if (gen !== generation) return
    const seen = new Set(runs.value.map(r => r.id))
    runs.value = [...runs.value, ...(page.records ?? []).filter(r => !seen.has(r.id))]
    runTotal.value = page.total
    nameIdentities()
  } catch (e) {
    if (gen === generation) runsError.value = errorMessage(e)
  } finally {
    if (gen === generation) runsLoading.value = false
  }
}

// Runs load when their tab is first shown and again whenever a filter changes.
watch(runQuery, () => { if (tab.value === 'runs' || runsLoaded.value) reloadRuns().then(nameIdentities) })
watch(tab, t => { if (t === 'runs' && !runsLoaded.value) reloadRuns().then(nameIdentities) })
watch(tab, t => { if (t === 'sessions' && !sessionsLoaded.value) loadSessions().then(nameIdentities) })

const runColumns: Column<AIUsageRecord>[] = [
  { key: 'at', label: 'Time', class: 'w-44 text-muted-foreground tabular-nums' },
  { key: 'instance', label: 'Instance', value: r => `${r.instance}@${r.host}` },
  { key: 'account', label: 'Account', value: r => r.source_account || r.account_id },
  { key: 'identity', label: 'Identity', value: r => r.user_id },
  { key: 'model', label: 'Model' },
  { key: 'turns', label: 'Turns', class: 'text-right tabular-nums' },
  { key: 'tool_calls', label: 'Tools', class: 'text-right tabular-nums' },
  { key: 'input', label: 'Input', class: 'text-right tabular-nums', value: r => r.usage.input_tokens },
  { key: 'output', label: 'Output', class: 'text-right tabular-nums', value: r => r.usage.output_tokens },
  { key: 'cache_read', label: 'Cache read', class: 'text-right tabular-nums', value: r => r.usage.cache_read_tokens },
  { key: 'cost', label: 'Cost', class: 'text-right tabular-nums', value: r => spentMicros(r) ?? 0 },
  { key: 'notional', label: 'Notional', title: NOTIONAL_TITLE, class: 'text-right tabular-nums', value: r => notionalMicros(r) ?? 0 },
  { key: 'duration', label: 'Duration', class: 'text-right tabular-nums' },
  { key: 'result', label: 'Result' },
]

// Duration is a Go time.Duration: nanoseconds.
function fmtDuration(ns: number): string {
  const ms = ns / 1e6
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`
  return `${Math.floor(ms / 60_000)} m ${Math.round((ms % 60_000) / 1000)} s`
}

const runsEmpty = computed(() =>
  runInstance.value || runModel.value ? 'No runs match.' : instances.data.value.length ? 'No runs in the last 30 days.' : EMPTY)

// ---- Models ---------------------------------------------------------------

function groupColumns(label: string): Column<AIUsageGroup>[] {
  return [
    { key: 'key', label, sortable: true, value: g => g.key || '(none)' },
    { key: 'runs', label: 'Runs', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.runs },
    { key: 'input', label: 'Input', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.input_tokens },
    { key: 'output', label: 'Output', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.output_tokens },
    { key: 'cost', label: 'Cost', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.cost_micros ?? 0 },
    { key: 'notional', label: 'Notional', title: NOTIONAL_TITLE, sortable: true, class: 'text-right tabular-nums', value: g => g.totals.notional_micros ?? 0 },
    { key: 'errors', label: 'Errors', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.errors },
  ]
}
const identityColumns = groupColumns('Identity').map(c =>
  c.key === 'key' ? { ...c, value: (g: AIUsageGroup) => (g.key ? identityText(g.key) : '(none)') } : c)
const aliasColumns = groupColumns('Alias')
// Assistant runs have no alias; the aliases tab shows gateway calls only.
const aliasRows = computed(() => byAlias.value.filter(g => g.key))

// The account and user another deployment's assistant says a gateway call
// was made for: that deployment's own ids, so nothing here names them.
function onBehalfColumns(label: string): Column<AIUsageGroup>[] {
  return groupColumns(label).map(c => (c.key === 'key' ? { ...c, value: (g: AIUsageGroup) => onBehalfText(g.key) } : c))
}
const onBehalfAccountColumns = onBehalfColumns('On behalf of (account)')
const onBehalfUserColumns = onBehalfColumns('On behalf of (user)')
const onBehalf = computed(() => (tab.value === 'on_behalf_account'
  ? { columns: onBehalfAccountColumns, rows: byOnBehalfAccount.value, search: 'Filter accounts...' }
  : { columns: onBehalfUserColumns, rows: byOnBehalfUser.value, search: 'Filter users...' }))

const modelColumns: Column<AIUsageGroup>[] = [
  { key: 'key', label: 'Model', sortable: true, value: g => g.key || '(none)' },
  { key: 'runs', label: 'Runs', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.runs },
  { key: 'turns', label: 'Turns', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.turns },
  { key: 'tools', label: 'Tools', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.tool_calls },
  { key: 'input', label: 'Input', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.input_tokens },
  { key: 'output', label: 'Output', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.output_tokens },
  { key: 'cache_read', label: 'Cache read', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.cache_read_tokens },
  { key: 'cache_write', label: 'Cache write', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.cache_write_tokens },
  { key: 'cost', label: 'Cost', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.usage.cost_micros ?? 0 },
  { key: 'notional', label: 'Notional', title: NOTIONAL_TITLE, sortable: true, class: 'text-right tabular-nums', value: g => g.totals.notional_micros ?? 0 },
  { key: 'errors', label: 'Errors', sortable: true, class: 'text-right tabular-nums', value: g => g.totals.errors },
]

// ---- Gateway sessions -----------------------------------------------------

// The gateway's calls that name a client session (Claude Code sends one),
// per identity and session, newest first; the server keeps the 200 newest.
const sessionColumns: Column<AIUsageSession>[] = [
  { key: 'last_seen', label: 'Last call', sortable: true, class: 'w-44 text-muted-foreground tabular-nums' },
  { key: 'session_id', label: 'Session', sortable: true },
  { key: 'identity', label: 'Identity', sortable: true, value: s => identityText(s.identity) },
  { key: 'aliases', label: 'Aliases', value: s => s.aliases.join(', ') },
  { key: 'calls', label: 'Calls', sortable: true, class: 'text-right tabular-nums' },
  { key: 'input', label: 'Input', sortable: true, class: 'text-right tabular-nums', value: s => s.usage.input_tokens },
  { key: 'output', label: 'Output', sortable: true, class: 'text-right tabular-nums', value: s => s.usage.output_tokens },
  { key: 'cache_read', label: 'Cache read', sortable: true, class: 'text-right tabular-nums', value: s => s.usage.cache_read_tokens },
  { key: 'cache_write', label: 'Cache write', sortable: true, class: 'text-right tabular-nums', value: s => s.usage.cache_write_tokens },
  { key: 'cost', label: 'Cost', sortable: true, class: 'text-right tabular-nums', value: s => s.usage.cost_micros ?? 0 },
  { key: 'errors', label: 'Errors', sortable: true, class: 'text-right tabular-nums' },
]

const selectedSession = ref<AIUsageSession | null>(null)
const sessionOpen = ref(false)

function openSession(s: AIUsageSession) {
  selectedSession.value = s
  sessionOpen.value = true
}

// Duration between two times, for the inspector.
function span(from: string, to: string): string {
  const ms = new Date(to).getTime() - new Date(from).getTime()
  if (!(ms > 0)) return ''
  return fmtDuration(ms * 1e6)
}

const sessionFacts = computed<Fact[]>(() => {
  const s = selectedSession.value
  if (!s) return []
  const who = names.lookup(s.identity)
  return [
    { label: 'Session', value: s.session_id, mono: true },
    { label: 'Identity', value: s.identity, mono: true },
    ...(who ? [{ label: 'Name', value: who.name }, { label: 'Kind', value: who.kind }] : []),
    { label: 'Account', value: s.account_id, mono: true },
    { label: 'Aliases', value: s.aliases.join(', ') },
    { label: 'Agents', value: s.agents ? fmtInt(s.agents) : 'not named' },
    { label: 'Calls', value: fmtInt(s.calls) },
    { label: 'Errors', value: fmtInt(s.errors) },
    { label: 'Input tokens', value: fmtInt(s.usage.input_tokens) },
    { label: 'Output tokens', value: fmtInt(s.usage.output_tokens) },
    { label: 'Cache read tokens', value: fmtInt(s.usage.cache_read_tokens) },
    { label: 'Cache write tokens', value: fmtInt(s.usage.cache_write_tokens) },
    { label: 'Cost', value: fmtCost(s.usage.cost_micros) },
    { label: 'First call', value: fmtDateTime(s.first_seen) },
    { label: 'Last call', value: fmtDateTime(s.last_seen) },
    { label: 'Span', value: span(s.first_seen, s.last_seen) },
  ]
})

// ---- Loading --------------------------------------------------------------

// A new range reads the period's totals again, and the sessions once
// their tab has been shown; the runs do not follow the range.
watch(rangeKey, async () => {
  const work: Promise<unknown>[] = [grouped.run()]
  if (tab.value === 'sessions' || sessionsLoaded.value) work.push(loadSessions())
  await Promise.all(work)
  await nameIdentities()
})

async function refresh() {
  const work: Promise<unknown>[] = [
    instances.run(), grouped.run(),
  ]
  if (tab.value === 'sessions' || sessionsLoaded.value) work.push(loadSessions())
  if (tab.value === 'runs' || runsLoaded.value) work.push(reloadRuns())
  await Promise.all(work)
  await nameIdentities()
}

onMounted(refresh)

// Instances go online and offline by heartbeat; keep that current while the
// page is visible.
usePolling(() => { instances.run() }, 30_000, false)
</script>

<template>
  <PageHeader description="Runs, tokens, and errors reported by every AI instance on the platform.">
    <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
  </PageHeader>

  <div class="flex flex-col gap-4 px-6 pb-6">
    <div class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
      <MetricTile label="Runs" :value="fmtInt(totals.runs)" :icon="ActivityIcon" :caption="`${fmtInt(totals.turns)} turns, ${fmtInt(totals.tool_calls)} tool calls`" />
      <MetricTile label="Input tokens" :value="fmtInt(totals.usage.input_tokens)" :icon="ArrowUpFromLineIcon" />
      <MetricTile label="Output tokens" :value="fmtInt(totals.usage.output_tokens)" :icon="ArrowDownToLineIcon" />
      <MetricTile label="Cache read tokens" :value="fmtInt(totals.usage.cache_read_tokens)" :icon="DatabaseIcon" rail="highlight" />
      <MetricTile label="Cost" :value="fmtCost(totals.usage.cost_micros)" :icon="CircleDollarSignIcon" :caption="totals.notional_micros ? `and ${fmtCost(totals.notional_micros)} notional, not spent` : undefined" />
      <MetricTile label="Errors" :value="fmtInt(totals.errors)" :icon="AlertTriangleIcon" :rail="totals.errors ? 'bad' : 'default'" />
    </div>
    <p v-if="grouped.error.value" class="text-sm text-destructive">{{ grouped.error.value }}</p>

    <PageTabs
      :tabs="tabItems" :model-value="tab" label="Usage views"
      @update:model-value="v => (tab = v as Tab)"
    />

    <DataTable
      v-if="tab === 'instances'"
      :columns="instanceColumns"
      :rows="instances.data.value"
      :row-key="i => i.id"
      :loading="instances.loading.value && !instances.data.value.length"
      :error="instances.error.value"
      :empty-text="EMPTY"
      search-placeholder="Filter instances..."
      clickable
      max-height="calc(100dvh - 22rem)"
      @row-click="showRuns"
    >
      <template #cell-instance="{ row }">
        <div class="flex flex-col">
          <span class="font-medium">{{ row.instance }}</span>
          <span v-if="row.service" class="text-xs text-muted-foreground">{{ row.service }}</span>
          <span v-if="row.source_account || row.sender" class="text-xs text-muted-foreground" :title="[row.source_account, row.sender].filter(Boolean).join(' ')">
            <span v-if="row.source_account" class="font-mono">{{ shortKey(row.source_account) }}</span>
            <span v-if="row.sender"> from {{ names.label(row.sender) }}</span>
            <span v-if="row.unsigned" title="This agent does not sign its usage: raise its version. A host that asks for signatures does not count it."> (unsigned)</span>
          </span>
        </div>
      </template>
      <template #cell-host="{ row }"><span class="text-muted-foreground">{{ row.host }}</span></template>
      <template #cell-model="{ row }">
        <span :title="row.provider">{{ row.model ?? '' }}</span>
      </template>
      <template #cell-online="{ row }">
        <StatusBadge :status="row.online ? 'active' : 'offline'" />
      </template>
      <template #cell-runs="{ row }">{{ fmtInt(row.totals.runs) }}</template>
      <template #cell-input="{ row }">{{ fmtInt(row.totals.usage.input_tokens) }}</template>
      <template #cell-output="{ row }">{{ fmtInt(row.totals.usage.output_tokens) }}</template>
      <template #cell-cache_read="{ row }">{{ fmtInt(row.totals.usage.cache_read_tokens) }}</template>
      <template #cell-cost="{ row }">{{ fmtCost(row.totals.usage.cost_micros) }}</template>
      <template #cell-notional="{ row }">{{ fmtCost(row.totals.notional_micros) }}</template>
      <template #cell-errors="{ row }">
        <span :class="row.totals.errors ? 'text-destructive' : ''">{{ fmtInt(row.totals.errors) }}</span>
      </template>
      <template #cell-last_seen="{ row }">
        <span class="text-muted-foreground" :title="fmtDateTime(row.last_seen)">{{ fmtRelative(row.last_seen) }}</span>
      </template>
      <template #cell-started_at="{ row }">
        <span class="text-muted-foreground">{{ fmtDateTime(row.started_at) }}</span>
      </template>
    </DataTable>

    <template v-else-if="tab === 'runs'">
      <div class="flex flex-wrap items-center gap-2">
        <Select v-model="instanceSelect">
          <SelectTrigger class="w-64"><SelectValue placeholder="Instance" /></SelectTrigger>
          <SelectContent>
            <SelectItem :value="ALL">All instances</SelectItem>
            <SelectItem v-for="i in instances.data.value" :key="i.id" :value="i.id">{{ i.id }}</SelectItem>
          </SelectContent>
        </Select>
        <Input v-model="modelInput" placeholder="Model" class="w-52" />
        <Badge v-if="runInstance" variant="secondary" class="gap-1 pr-1">
          {{ runInstance }}@{{ runHost }}
          <button type="button" class="rounded-sm p-0.5 hover:bg-muted" title="Show every instance" @click="clearInstance">
            <XIcon class="size-3" />
          </button>
        </Badge>
        <span class="ml-auto text-xs tabular-nums text-muted-foreground">
          {{ fmtInt(runs.length) }} of {{ fmtInt(runTotal) }} runs loaded
        </span>
      </div>

      <DataTable
        class="text-xs"
        :columns="runColumns"
        :rows="runs"
        :row-key="r => r.id"
        :loading="runsLoading"
        :error="runsError"
        :has-more="hasMore"
        :empty-text="runsEmpty"
        :searchable="false"
        max-height="calc(100dvh - 25rem)"
        @load-more="loadMoreRuns"
      >
        <template #cell-at="{ row }">{{ fmtDateTime(row.at) }}</template>
        <template #cell-instance="{ row }">
          <span>{{ row.instance }}</span><span class="text-muted-foreground">@{{ row.host }}</span>
          <span v-if="row.alias" class="block text-muted-foreground">{{ row.operation }} via {{ row.alias }}</span>
        </template>
        <template #cell-account="{ row }">
          <span class="font-mono text-muted-foreground" :title="row.source_account || row.account_id">
            {{ shortKey(row.source_account || row.account_id) }}
          </span>
          <span v-if="row.sender" class="block text-muted-foreground" :title="row.sender">from {{ names.label(row.sender) }}</span>
        </template>
        <template #cell-turns="{ row }">{{ fmtInt(row.turns) }}</template>
        <template #cell-tool_calls="{ row }">{{ fmtInt(row.tool_calls) }}</template>
        <template #cell-input="{ row }">{{ fmtInt(row.usage.input_tokens) }}</template>
        <template #cell-output="{ row }">{{ fmtInt(row.usage.output_tokens) }}</template>
        <template #cell-cache_read="{ row }">{{ fmtInt(row.usage.cache_read_tokens) }}</template>
        <template #cell-cost="{ row }">{{ fmtCost(spentMicros(row)) }}</template>
        <template #cell-notional="{ row }">{{ fmtCost(notionalMicros(row)) }}</template>
        <template #cell-identity="{ row }">
          <span class="text-muted-foreground" :class="names.lookup(row.user_id) ? '' : 'font-mono'" :title="row.user_id">{{ names.label(row.user_id) }}</span>
        </template>
        <template #cell-duration="{ row }">{{ fmtDuration(row.duration) }}</template>
        <template #cell-result="{ row }">
          <Badge v-if="row.error" variant="destructive" class="max-w-48 truncate" :title="row.error">error</Badge>
          <span v-else class="text-muted-foreground">{{ row.stop_reason ?? '' }}</span>
        </template>
      </DataTable>
    </template>

    <DataTable
      v-else-if="tab === 'identities'"
      :columns="identityColumns"
      :rows="byIdentity"
      :row-key="g => g.key"
      :loading="groupsLoading"
      :error="grouped.error.value"
      :empty-text="EMPTY"
      search-placeholder="Filter identities..."
      max-height="calc(100dvh - 22rem)"
    >
      <template #cell-key="{ row }">
        <span v-if="names.lookup(row.key)" :title="row.key">{{ names.label(row.key) }}</span>
        <span v-else class="font-mono text-xs" :title="row.key">{{ row.key || '(none)' }}</span>
      </template>
      <template #cell-runs="{ row }">{{ fmtInt(row.totals.runs) }}</template>
      <template #cell-input="{ row }">{{ fmtInt(row.totals.usage.input_tokens) }}</template>
      <template #cell-output="{ row }">{{ fmtInt(row.totals.usage.output_tokens) }}</template>
      <template #cell-cost="{ row }">{{ fmtCost(row.totals.usage.cost_micros) }}</template>
      <template #cell-notional="{ row }">{{ fmtCost(row.totals.notional_micros) }}</template>
      <template #cell-errors="{ row }">
        <span :class="row.totals.errors ? 'text-destructive' : ''">{{ fmtInt(row.totals.errors) }}</span>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'aliases'"
      :columns="aliasColumns"
      :rows="aliasRows"
      :row-key="g => g.key"
      :loading="groupsLoading"
      :error="grouped.error.value"
      :empty-text="`No model gateway call ${rangePhrase}.`"
      search-placeholder="Filter aliases..."
      max-height="calc(100dvh - 22rem)"
    >
      <template #cell-runs="{ row }">{{ fmtInt(row.totals.runs) }}</template>
      <template #cell-input="{ row }">{{ fmtInt(row.totals.usage.input_tokens) }}</template>
      <template #cell-output="{ row }">{{ fmtInt(row.totals.usage.output_tokens) }}</template>
      <template #cell-cost="{ row }">{{ fmtCost(row.totals.usage.cost_micros) }}</template>
      <template #cell-notional="{ row }">{{ fmtCost(row.totals.notional_micros) }}</template>
      <template #cell-errors="{ row }">
        <span :class="row.totals.errors ? 'text-destructive' : ''">{{ fmtInt(row.totals.errors) }}</span>
      </template>
    </DataTable>

    <DataTable
      v-else-if="tab === 'on_behalf_account' || tab === 'on_behalf_user'"
      :key="tab"
      :columns="onBehalf.columns"
      :rows="onBehalf.rows"
      :row-key="g => g.key"
      :loading="groupsLoading"
      :error="grouped.error.value"
      :empty-text="EMPTY"
      :search-placeholder="onBehalf.search"
      max-height="calc(100dvh - 22rem)"
    >
      <template #cell-key="{ row }">
        <span v-if="row.key" class="font-mono text-xs" title="As the calling deployment reports it">{{ row.key }}</span>
        <span v-else class="text-muted-foreground" title="Runs and calls that name nobody">{{ ON_BEHALF_NONE }}</span>
      </template>
      <template #cell-runs="{ row }">{{ fmtInt(row.totals.runs) }}</template>
      <template #cell-input="{ row }">{{ fmtInt(row.totals.usage.input_tokens) }}</template>
      <template #cell-output="{ row }">{{ fmtInt(row.totals.usage.output_tokens) }}</template>
      <template #cell-cost="{ row }">{{ fmtCost(row.totals.usage.cost_micros) }}</template>
      <template #cell-notional="{ row }">{{ fmtCost(row.totals.notional_micros) }}</template>
      <template #cell-errors="{ row }">
        <span :class="row.totals.errors ? 'text-destructive' : ''">{{ fmtInt(row.totals.errors) }}</span>
      </template>
    </DataTable>

    <template v-else-if="tab === 'sessions'">
      <AppNotice v-if="sessions.error.value" tone="bad">{{ sessions.error.value }}</AppNotice>
      <DataTable
        class="text-xs"
        :columns="sessionColumns"
        :rows="sessions.data.value"
        :row-key="s => `${s.identity}:${s.session_id}`"
        :loading="sessions.loading.value && !sessions.data.value.length"
        :empty-text="`No model gateway call with a session id ${rangePhrase}.`"
        search-placeholder="Filter sessions..."
        clickable
        max-height="calc(100dvh - 22rem)"
        @row-click="openSession"
      >
        <template #cell-last_seen="{ row }">
          <span :title="fmtDateTime(row.last_seen)">{{ fmtRelative(row.last_seen) }}</span>
        </template>
        <template #cell-session_id="{ row }"><span class="font-mono" :title="row.session_id">{{ shortKey(row.session_id) }}</span></template>
        <template #cell-identity="{ row }">
          <span class="text-muted-foreground" :class="names.lookup(row.identity) ? '' : 'font-mono'" :title="row.identity">{{ names.label(row.identity) }}</span>
        </template>
        <template #cell-aliases="{ row }"><TermList :terms="row.aliases" :limit="3" /></template>
        <template #cell-calls="{ row }">{{ fmtInt(row.calls) }}</template>
        <template #cell-input="{ row }">{{ fmtInt(row.usage.input_tokens) }}</template>
        <template #cell-output="{ row }">{{ fmtInt(row.usage.output_tokens) }}</template>
        <template #cell-cache_read="{ row }">{{ fmtInt(row.usage.cache_read_tokens) }}</template>
        <template #cell-cache_write="{ row }">{{ fmtInt(row.usage.cache_write_tokens) }}</template>
        <template #cell-cost="{ row }">{{ fmtCost(row.usage.cost_micros) }}</template>
        <template #cell-errors="{ row }">
          <span :class="row.errors ? 'text-destructive' : ''">{{ fmtInt(row.errors) }}</span>
        </template>
      </DataTable>
      <InspectorSheet v-model:open="sessionOpen" :title="shortKey(selectedSession?.session_id ?? '')" :facts="sessionFacts" />
    </template>

    <DataTable
      v-else
      :columns="modelColumns"
      :rows="byModel"
      :row-key="g => g.key"
      :loading="groupsLoading"
      :error="grouped.error.value"
      :empty-text="EMPTY"
      search-placeholder="Filter models..."
      max-height="calc(100dvh - 22rem)"
    >
      <template #cell-runs="{ row }">{{ fmtInt(row.totals.runs) }}</template>
      <template #cell-turns="{ row }">{{ fmtInt(row.totals.turns) }}</template>
      <template #cell-tools="{ row }">{{ fmtInt(row.totals.tool_calls) }}</template>
      <template #cell-input="{ row }">{{ fmtInt(row.totals.usage.input_tokens) }}</template>
      <template #cell-output="{ row }">{{ fmtInt(row.totals.usage.output_tokens) }}</template>
      <template #cell-cache_read="{ row }">{{ fmtInt(row.totals.usage.cache_read_tokens) }}</template>
      <template #cell-cache_write="{ row }">{{ fmtInt(row.totals.usage.cache_write_tokens) }}</template>
      <template #cell-cost="{ row }">{{ fmtCost(row.totals.usage.cost_micros) }}</template>
      <template #cell-notional="{ row }">{{ fmtCost(row.totals.notional_micros) }}</template>
      <template #cell-errors="{ row }">
        <span :class="row.totals.errors ? 'text-destructive' : ''">{{ fmtInt(row.totals.errors) }}</span>
      </template>
    </DataTable>
  </div>
</template>
