<script lang="ts">
import type { ConnTotals as KeptConnTotals, RatePoint as KeptRatePoint, Totals as KeptTotals } from '@/lib/natsRates'

// The readings outlive the page: leaving Services and coming back within
// the tab keeps the line and the last totals, so the rates resume at once.
const kept: {
  points: KeptRatePoint[]
  totals: KeptTotals | null
  conns: { at: number; totals: Map<string, KeptConnTotals> } | null
} = { points: [], totals: null, conns: null }
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { RefreshCwIcon } from '@lucide/vue'
import { accountsApi, opsApi } from '@/api/admin'
import { chartTheme, palette, useAsync } from '@bboxsys/ui'
import type { Account, NatsConnInfo, NatsConnz, NatsVarz } from '@bboxsys/ui'
import { fmtBytes, fmtInt, fmtRelative } from '@bboxsys/ui'
import { DataTable, PageHeader, type Column } from '@bboxsys/ui'
import EChart from '@/components/EChart.vue'
import ServiceProcesses from '@/components/ServiceProcesses.vue'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Switch } from '@/components/ui/switch'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import {
  appendPoint, busiest, busiestOption, connRate, connTotals, fmtRate, gapPoint, MAX_GAP_MS, rateBetween, rateOption,
  type ClientRate, type RatePoint, type Totals,
} from '@/lib/natsRates'

// The NATS server's client connections, from the controller's monitoring
// endpoint: the server's totals, the message rates while the page is open,
// and one row per connection. Read every 10 s while auto refresh is on. Above
// them are the processes of an installation of several.

const ABOUT = "Live NATS connections from the controller's monitoring endpoint. In and Out count messages since each connection opened; Msgs/s and the charts are measured between two refreshes while this page is open."

const connz = useAsync(() => opsApi.connz(), null as NatsConnz | null)
const varz = useAsync(() => opsApi.varz(), null as NatsVarz | null)
// Account names for the Account column; a key with no account on record
// shows shortened.
const accounts = useAsync(() => accountsApi.list(), [] as Account[])
const accountNames = computed(() => new Map(accounts.data.value.map(a => [a.id, a.name])))
function accountOf(c: NatsConnInfo): string {
  const key = c.account ?? ''
  return accountNames.value.get(key) || key.slice(0, 12)
}
const clientOf = (c: NatsConnInfo) => c.name || c.name_tag || `cid ${c.cid}`
const autoRefresh = ref(true)
let timer: number | undefined

// The processes of the installation read themselves with the rest.
const processes = ref<InstanceType<typeof ServiceProcesses> | null>(null)

function load() {
  connz.run()
  varz.run()
  processes.value?.load()
}

// A rate needs two readings: the second comes FIRST_RATE_MS after the
// first, so the charts fill in at once, then every 10 s.
const FIRST_RATE_MS = 2000
let first: number | undefined
onMounted(() => {
  load()
  accounts.run()
  first = window.setTimeout(load, FIRST_RATE_MS)
  timer = window.setInterval(() => { if (autoRefresh.value) load() }, 10_000)
})
onBeforeUnmount(() => {
  window.clearTimeout(first)
  window.clearInterval(timer)
})

// --- rates, measured between refreshes ---

// The server's messages per second, one point per refresh.
const points = shallowRef<RatePoint[]>(kept.points)
watch(() => varz.data.value, v => {
  if (!v) return
  const cur: Totals = { at: Date.parse(v.now) || Date.now(), in: v.in_msgs, out: v.out_msgs }
  const prev = kept.totals
  if (prev && cur.at - prev.at > MAX_GAP_MS) {
    if (points.value.length) points.value = appendPoint(points.value, gapPoint(prev.at + 1))
  } else {
    const p = rateBetween(prev, cur)
    if (p) points.value = appendPoint(points.value, p)
    else if (prev && (cur.in < prev.in || cur.out < prev.out)) points.value = []
  }
  kept.totals = cur
  kept.points = points.value
})

// Each connection's messages per second since the previous refresh.
const rates = shallowRef(new Map<string, number>())
watch(() => connz.data.value, z => {
  if (!z) return
  const at = Date.parse(z.now) || Date.now()
  const conns = z.connections ?? []
  const next = new Map<string, number>()
  const lastConns = kept.conns
  if (lastConns && at - lastConns.at <= MAX_GAP_MS) {
    const seconds = (at - lastConns.at) / 1000
    for (const c of conns) {
      const r = connRate(lastConns.totals, c, seconds)
      if (r !== undefined) next.set(String(c.cid), r)
    }
  }
  rates.value = next
  kept.conns = { at, totals: connTotals(conns) }
})
const rateOf = (c: NatsConnInfo) => rates.value.get(String(c.cid))
const measured = computed(() => rates.value.size > 0)

const top = computed<ClientRate[]>(() => busiest((connz.data.value?.connections ?? []).flatMap(c => {
  const r = rateOf(c)
  if (r === undefined) return []
  const account = accountOf(c)
  return [{ key: String(c.cid), label: account ? `${clientOf(c)} (${account})` : clientOf(c), perSec: r }]
})))

// The chart options read the palette, so a theme switch rebuilds them.
const fontFamily = typeof document === 'undefined' ? 'sans-serif' : getComputedStyle(document.body).fontFamily || 'sans-serif'
const rateChart = computed(() => {
  void palette.value
  return rateOption(points.value, chartTheme(), fontFamily)
})
const busiestChart = computed(() => {
  void palette.value
  return busiestOption(top.value, chartTheme(), fontFamily)
})

const stats = computed(() => {
  const v = varz.data.value
  if (!v) return []
  return [
    { label: 'Connections', value: fmtInt(v.connections), sub: `${fmtInt(v.total_connections)} total` },
    { label: 'Subscriptions', value: fmtInt(v.subscriptions), sub: `${v.slow_consumers} slow consumers` },
    { label: 'Messages in / out', value: `${fmtInt(v.in_msgs)} / ${fmtInt(v.out_msgs)}`, sub: `${fmtBytes(v.in_bytes)} / ${fmtBytes(v.out_bytes)}` },
    { label: 'Server', value: v.server_name, sub: `NATS ${v.version}, up ${v.uptime}` },
    { label: 'Memory', value: fmtBytes(v.mem), sub: `${v.cores} cores, CPU ${v.cpu}%` },
  ]
})

const columns: Column<NatsConnInfo>[] = [
  { key: 'name', label: 'Client', sortable: true, value: clientOf },
  { key: 'account', label: 'Account', class: 'text-xs', sortable: true, value: accountOf },
  { key: 'ip', label: 'Address', value: c => `${c.ip}:${c.port}` },
  { key: 'lang', label: 'Client lib', value: c => [c.lang, c.version].filter(Boolean).join(' ') },
  { key: 'subscriptions', label: 'Subs', class: 'text-right', sortable: true },
  { key: 'in_msgs', label: 'In', class: 'text-right', sortable: true, value: c => c.in_msgs },
  { key: 'out_msgs', label: 'Out', class: 'text-right', sortable: true, value: c => c.out_msgs },
  { key: 'rate', label: 'Msgs/s', class: 'text-right', sortable: true, value: c => rateOf(c) ?? -1 },
  { key: 'rtt', label: 'RTT' },
  { key: 'start', label: 'Connected', sortable: true },
]
</script>

<template>
  <PageHeader :description="ABOUT">
    <label class="flex items-center gap-2 text-sm"><Switch v-model="autoRefresh" /> Auto refresh</label>
    <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="load">
      <RefreshCwIcon :class="{ 'animate-spin': connz.loading.value || varz.loading.value }" />
    </Button>
  </PageHeader>

  <div class="grid gap-4 px-6 pb-6">
    <ServiceProcesses ref="processes" />

    <div v-if="stats.length" class="grid gap-3 sm:grid-cols-2 xl:grid-cols-5">
      <Card v-for="s in stats" :key="s.label" class="gap-1 py-4">
        <CardHeader class="px-4">
          <CardDescription>{{ s.label }}</CardDescription>
          <CardTitle class="truncate text-xl tabular-nums">{{ s.value }}</CardTitle>
        </CardHeader>
        <CardContent class="px-4 text-xs text-muted-foreground">{{ s.sub }}</CardContent>
      </Card>
    </div>

    <div class="grid gap-3 xl:grid-cols-2">
      <Card class="gap-2 py-4">
        <CardHeader class="px-4"><CardTitle class="text-sm">Messages per second</CardTitle></CardHeader>
        <CardContent class="h-56 px-4">
          <EChart v-if="points.length" :option="rateChart" label="Messages per second in and out of the NATS server" />
          <p v-else class="flex h-full items-center justify-center text-sm text-muted-foreground">Measuring</p>
        </CardContent>
      </Card>
      <Card class="gap-2 py-4">
        <CardHeader class="px-4"><CardTitle class="text-sm">Busiest clients</CardTitle></CardHeader>
        <CardContent class="h-56 px-4">
          <EChart v-if="top.length" :option="busiestChart" label="The connections that moved the most messages per second" />
          <p v-else class="flex h-full items-center justify-center text-sm text-muted-foreground">{{ measured ? 'No messages since the last refresh' : 'Measuring' }}</p>
        </CardContent>
      </Card>
    </div>

    <DataTable
      :columns="columns"
      :rows="connz.data.value?.connections ?? []"
      :row-key="c => String(c.cid)"
      :loading="connz.loading.value"
      :error="connz.error.value || varz.error.value"
      empty-text="No client connections."
      search-placeholder="Filter connections..."
    >
      <template #cell-name="{ row, value }">
        <span class="font-medium">{{ value }}</span>
        <Badge v-if="row.kind && row.kind !== 'Client'" variant="outline" class="ml-2">{{ row.kind }}</Badge>
      </template>
      <template #cell-account="{ row, value }"><span :title="row.account">{{ value }}</span></template>
      <template #cell-in_msgs="{ value }">{{ fmtInt(Number(value)) }}</template>
      <template #cell-out_msgs="{ value }">{{ fmtInt(Number(value)) }}</template>
      <template #cell-rate="{ row }">
        <span class="tabular-nums" :class="{ 'text-muted-foreground': rateOf(row) === undefined }">{{ rateOf(row) === undefined ? '-' : fmtRate(rateOf(row)!) }}</span>
      </template>
      <template #cell-start="{ value }">{{ fmtRelative(String(value)) }}</template>
    </DataTable>
  </div>
</template>
