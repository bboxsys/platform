<script setup lang="ts">
import { computed, onMounted, ref, shallowRef } from 'vue'
import { toast } from 'vue-sonner'
import { PencilIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from '@lucide/vue'
import { AppNotice, ConfirmDialog, DataTable, PageHeader, errorMessage, fmtDateTime, fmtRelative, useAsync, type Column } from '@bboxsys/ui'
import { aiApi, type AIBudgetRow, type AIBudgetSettings } from '@/api/admin'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import AIBudgetDialog, { type BudgetTarget } from '@/components/AIBudgetDialog.vue'
import {
  accountRows, accountText, budgetsUnavailable, findLimit, hasOwnLimit, limitReached, periodEnd,
  rowKey, rowName, rowState, shareText, sourceText, userText,
} from '@/lib/budgets'
import { activeBudget, budgetText, fmtSpend, fmtUsd, limitMicros } from '@/lib/spend'
import { useIdentityNames } from '@/lib/identityNames'

// Without budgets on the server every route answers 503: an empty state,
// not an error, with the server's reason.
const unavailable = ref('')
const settings = useAsync<AIBudgetSettings | null>(async () => {
  try {
    const s = await aiApi.budgets.get()
    unavailable.value = ''
    return s
  } catch (e) {
    if (!budgetsUnavailable(e)) throw e
    unavailable.value = errorMessage(e)
    return null
  }
}, null)

const rows = computed(() => settings.data.value?.rows ?? [])
const limits = computed(() => settings.data.value?.limits ?? [])
const accounts = computed(() => accountRows(rows.value))

// Who set a limit is stored as an identity; one request names them all.
const names = useIdentityNames()

async function refresh() {
  await settings.run()
  const s = settings.data.value
  await names.resolve([s?.default_account, s?.default_user, ...limits.value].map(l => l?.set_by))
}
onMounted(refresh)

// ---- Defaults -------------------------------------------------------------

const defaults = computed(() => [
  { of: 'account' as const, label: 'Default for accounts', hint: 'Each account without a limit of its own, all its users together', limit: settings.data.value?.default_account },
  { of: 'user' as const, label: 'Default for users', hint: 'Each user without a limit of their own', limit: settings.data.value?.default_user },
])

const NO_ROWS = 'No spend recorded this month, and no account or user has a limit of its own.'

// ---- Rows -----------------------------------------------------------------

function state(r: AIBudgetRow) {
  return rowState(r, accounts.value.get(r.account_id))
}

const num = 'text-right tabular-nums'
const columns: Column<AIBudgetRow>[] = [
  { key: 'account', label: 'Account', sortable: true, value: r => `${accountText(r)} ${r.account_id}` },
  { key: 'user', label: 'User', sortable: true, value: r => `${userText(r)} ${r.user_id ?? ''}` },
  { key: 'today', label: 'Today', sortable: true, class: num, value: r => r.day_micros },
  { key: 'daily_budget', label: 'Daily budget', sortable: true, class: num, value: r => limitMicros(r.budget?.daily_usd) ?? undefined },
  { key: 'month', label: 'This month', sortable: true, class: num, value: r => r.month_micros },
  { key: 'monthly_budget', label: 'Monthly budget', sortable: true, class: num, value: r => limitMicros(r.budget?.monthly_usd) ?? undefined },
  { key: 'state', label: 'State', sortable: true, value: r => state(r).label },
  { key: 'source', label: 'Budget from', sortable: true, value: r => sourceText(r.source) },
]

// A spend cell: the amount, and under it the part of its limit.
function period(r: AIBudgetRow, key: 'today' | 'month') {
  const [micros, usd] = key === 'today' ? [r.day_micros, r.budget?.daily_usd] : [r.month_micros, r.budget?.monthly_usd]
  return { spent: fmtSpend(micros), share: shareText(micros, usd), reached: limitReached(micros, usd) }
}

const selected = shallowRef<AIBudgetRow | null>(null)
const inspectorOpen = ref(false)

function openRow(r: AIBudgetRow) {
  selected.value = r
  inspectorOpen.value = true
}

const facts = computed<Fact[]>(() => {
  const r = selected.value
  if (!r) return []
  const budget = activeBudget(r.budget)
  const own = findLimit(limits.value, r.account_id, r.user_id)
  const account = r.user_id ? accounts.value.get(r.account_id) : undefined
  return [
    { label: 'Account', value: accountText(r) },
    { label: 'Account ID', value: r.account_id, mono: true },
    { label: 'User', value: userText(r) },
    ...(r.user_id ? [{ label: 'User ID', value: r.user_id, mono: true }] : []),
    { label: 'State', value: state(r).label },
    { label: 'Spent today', value: fmtSpend(r.day_micros) },
    { label: 'Daily budget', value: fmtUsd(budget.daily_usd) || 'none' },
    { label: 'Spent this month', value: fmtSpend(r.month_micros) },
    { label: 'Monthly budget', value: fmtUsd(budget.monthly_usd) || 'none' },
    { label: 'Budget from', value: sourceText(r.source) || 'none' },
    ...(account ? [{ label: 'Account budget', value: budgetText(account.budget), title: 'Holds all users of the account together, this one included' }] : []),
    ...(own ? [
      { label: 'Set by', value: names.label(own.set_by), title: own.set_by },
      { label: 'Set', value: fmtDateTime(own.set_at) },
    ] : []),
  ]
})

// ---- Set and remove -------------------------------------------------------

const target = shallowRef<BudgetTarget>({ kind: 'pick' })
const dialogOpen = ref(false)

function edit(t: BudgetTarget) {
  target.value = t
  dialogOpen.value = true
}

function editRow(r: AIBudgetRow) {
  edit({ kind: 'row', accountId: r.account_id, userId: r.user_id, name: rowName(r), budget: r.budget })
}

const removal = shallowRef<{ description: string; run: () => Promise<unknown> } | null>(null)
const removeOpen = ref(false)

function askRemoveDefault(of: 'account' | 'user') {
  removal.value = {
    description: `${of === 'account' ? 'Accounts' : 'Users'} without a limit of their own are then held by none.`,
    run: () => aiApi.budgets.deleteDefault(of),
  }
  removeOpen.value = true
}

function askRemoveRow(r: AIBudgetRow) {
  const s = settings.data.value
  const fallback = budgetText((r.user_id ? s?.default_user : s?.default_account)?.budget)
  const userId = r.user_id
  removal.value = {
    description: `The default applies to ${rowName(r)} again: ${fallback}.`,
    run: () => (userId ? aiApi.budgets.deleteUser(r.account_id, userId) : aiApi.budgets.deleteAccount(r.account_id)),
  }
  removeOpen.value = true
}

async function remove() {
  await removal.value?.run()
  await refresh()
}
</script>

<template>
  <PageHeader>
    <Button v-if="settings.data.value" size="sm" @click="edit({ kind: 'pick' })"><PlusIcon /> Set a budget</Button>
    <Button variant="outline" size="icon-sm" aria-label="Refresh" title="Refresh" @click="refresh"><RefreshCwIcon /></Button>
  </PageHeader>

  <AppNotice v-if="settings.error.value" tone="bad">{{ settings.error.value }}</AppNotice>

  <div class="flex flex-col gap-4 px-6 pb-6">
    <p v-if="settings.data.value" class="max-w-prose text-sm text-muted-foreground" data-rules>
      A budget holds an account or a user for the UTC day and month.
      Someone a budget holds can use only models whose cost is counted (models of the model gateway that have a price) and is refused on any other.
      They can have at most {{ settings.data.value.max_in_flight }} {{ settings.data.value.max_in_flight === 1 ? 'run' : 'runs' }} in progress at once.
    </p>

    <div v-if="unavailable" class="rounded-lg border border-dashed px-6 py-12 text-center text-sm text-muted-foreground">
      <p class="font-medium text-foreground">Budgets are not available</p>
      <p>Unless this installation runs with <code>ai.budgets_optional</code>, the assistant refuses runs until they are.</p>
      <p>The server says: {{ unavailable }}</p>
    </div>

    <template v-else>
      <div v-if="settings.data.value" class="grid gap-3 lg:grid-cols-2">
        <div
          v-for="d in defaults" :key="d.of" :data-default="d.of"
          class="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border bg-card px-4 py-3 text-sm"
        >
          <span class="font-medium" :title="d.hint">{{ d.label }}</span>
          <span class="tabular-nums">{{ budgetText(d.limit?.budget) }}</span>
          <span v-if="d.limit?.set_at" class="text-muted-foreground" :title="fmtDateTime(d.limit.set_at)">
            set{{ d.limit.set_by ? ` by ${names.label(d.limit.set_by)}` : '' }}, {{ fmtRelative(d.limit.set_at) }}
          </span>
          <span class="ml-auto flex items-center gap-2">
            <Button variant="outline" size="sm" @click="edit({ kind: 'default', of: d.of, budget: d.limit?.budget })"><PencilIcon /> {{ d.limit ? 'Edit' : 'Set' }}</Button>
            <Button v-if="d.limit" variant="ghost" size="icon-sm" :aria-label="`Remove the ${d.label.toLowerCase()}`" title="Remove" @click="askRemoveDefault(d.of)"><Trash2Icon /></Button>
          </span>
        </div>
      </div>

      <p v-if="settings.data.value" class="flex flex-wrap gap-x-6 gap-y-1 text-xs text-muted-foreground">
        <span>Today ends {{ periodEnd(settings.data.value.day_ends) }}</span>
        <span>This month ends {{ periodEnd(settings.data.value.month_ends) }}</span>
      </p>

      <DataTable
        :columns="columns"
        :rows="rows"
        :row-key="rowKey"
        :loading="settings.loading.value && !settings.data.value"
        :empty-text="settings.data.value ? NO_ROWS : 'The budgets could not be read.'"
        search-placeholder="Filter accounts and users..."
        clickable
        @row-click="openRow"
      >
        <template #cell-account="{ row }">
          <span :class="row.account_name ? '' : 'font-mono text-xs'" :title="row.account_id">{{ accountText(row) }}</span>
        </template>
        <template #cell-user="{ row }">
          <span v-if="!row.user_id" class="text-muted-foreground">{{ userText(row) }}</span>
          <span v-else :class="row.user_label ? '' : 'font-mono text-xs'" :title="row.user_id">{{ userText(row) }}</span>
        </template>
        <template v-for="key in (['today', 'month'] as const)" #[`cell-${key}`]="{ row }">
          {{ period(row, key).spent }}
          <span
            v-if="period(row, key).share" class="block text-xs"
            :class="period(row, key).reached ? 'font-medium text-destructive' : 'text-muted-foreground'"
          >{{ period(row, key).share }}{{ period(row, key).reached ? ', limit reached' : '' }}</span>
        </template>
        <template #cell-daily_budget="{ row }">
          <span v-if="activeBudget(row.budget).daily_usd">{{ fmtUsd(row.budget.daily_usd) }}</span>
          <span v-else class="text-muted-foreground">-</span>
        </template>
        <template #cell-monthly_budget="{ row }">
          <span v-if="activeBudget(row.budget).monthly_usd">{{ fmtUsd(row.budget.monthly_usd) }}</span>
          <span v-else class="text-muted-foreground">-</span>
        </template>
        <template #cell-state="{ row }"><ToneLabel :tone="state(row).tone" :label="state(row).label" /></template>
        <template #cell-source="{ row }">
          <Badge v-if="hasOwnLimit(row)" variant="secondary">{{ sourceText(row.source) }}</Badge>
          <span v-else-if="row.source">{{ sourceText(row.source) }}</span>
          <span v-else class="text-muted-foreground">-</span>
        </template>
        <template #actions="{ row }">
          <Button variant="ghost" size="icon-sm" :aria-label="hasOwnLimit(row) ? 'Edit limit' : 'Set limit'" :title="hasOwnLimit(row) ? 'Edit limit' : 'Set limit'" @click="editRow(row)"><PencilIcon /></Button>
          <Button v-if="hasOwnLimit(row)" variant="ghost" size="icon-sm" aria-label="Remove limit" title="Remove limit" @click="askRemoveRow(row)"><Trash2Icon /></Button>
        </template>
      </DataTable>
    </template>
  </div>

  <InspectorSheet v-model:open="inspectorOpen" :title="selected ? rowName(selected) : ''" :facts="facts" />

  <AIBudgetDialog v-model:open="dialogOpen" :target="target" :limits="limits" @changed="refresh" />

  <ConfirmDialog
    v-model:open="removeOpen"
    title="Remove limit?"
    :description="removal?.description"
    confirm-text="Remove"
    destructive
    :action="remove"
    @error="m => toast.error(m)"
  />
</template>
