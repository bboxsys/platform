<script setup lang="ts">
import { computed, onMounted, ref, shallowRef } from 'vue'
import { toast } from 'vue-sonner'
import { PencilIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from '@lucide/vue'
import { AppNotice, ConfirmDialog, DataTable, PageHeader, PageTabs, errorMessage, fmtDateTime, fmtRelative, useAsync, type Column } from '@bboxsys/ui'
import { aiApi, type AIBudgetGroup, type AIBudgetRow, type AIBudgetSettings } from '@/api/admin'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import InspectorSheet, { type Fact } from '@/components/InspectorSheet.vue'
import GroupBadges from '@/components/GroupBadges.vue'
import ToneLabel from '@/components/ToneLabel.vue'
import AIBudgetDialog, { type BudgetTarget } from '@/components/AIBudgetDialog.vue'
import {
  GROUPS_HINT, accountRows, accountText, allowance, budgetsUnavailable, findLimit, groupKey, groupName, groupNameError, hasOwnLimit, limitReached, periodEnd,
  rowKey, rowName, rowState, shareText, sourceText, userFallback, userSearchText, userText,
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
const groups = computed(() => settings.data.value?.groups ?? [])
const accounts = computed(() => accountRows(rows.value))

// Who set a limit is stored as an identity; one request names them all.
const names = useIdentityNames()

async function refresh() {
  await settings.run()
  const s = settings.data.value
  await names.resolve([s?.default_account, s?.default_user, ...limits.value, ...groups.value].map(l => l?.set_by))
}
onMounted(refresh)

// ---- Defaults -------------------------------------------------------------

const defaults = computed(() => [
  { of: 'account' as const, label: 'Default for accounts', hint: 'Each account without a limit of its own, all its users together', limit: settings.data.value?.default_account },
  { of: 'user' as const, label: 'Default for users', hint: 'Each user without a limit of their own or an allowance from a group', limit: settings.data.value?.default_user },
])

const NO_ROWS = 'No spend recorded this month, and no account or user has a limit of its own.'

// ---- Views ----------------------------------------------------------------

const view = ref('rows')
const views = computed(() => [
  { value: 'rows', label: 'Accounts and users' },
  { value: 'groups', label: 'Groups', count: groups.value.length },
])

// ---- Rows -----------------------------------------------------------------

function state(r: AIBudgetRow) {
  return rowState(r, accounts.value.get(r.account_id))
}

const num = 'text-right tabular-nums'
const columns: Column<AIBudgetRow>[] = [
  { key: 'account', label: 'Account', sortable: true, value: r => `${accountText(r)} ${r.account_id}` },
  { key: 'user', label: 'User', sortable: true, value: userSearchText },
  { key: 'today', label: 'Today', sortable: true, class: num, value: r => r.day_micros },
  { key: 'daily_budget', label: 'Daily budget', sortable: true, class: num, value: r => limitMicros(r.budget?.daily_usd) ?? undefined },
  { key: 'month', label: 'This month', sortable: true, class: num, value: r => r.month_micros },
  { key: 'monthly_budget', label: 'Monthly budget', sortable: true, class: num, value: r => limitMicros(r.budget?.monthly_usd) ?? undefined },
  { key: 'state', label: 'State', sortable: true, value: r => state(r).label },
  { key: 'source', label: 'Budget from', sortable: true, value: r => sourceText(r.source, r.group) },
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
    ...(r.user_id ? [{ label: 'User ID', value: r.user_id, mono: true }, { label: 'Groups', value: r.groups?.join(', ') || 'none', title: GROUPS_HINT }] : []),
    { label: 'State', value: state(r).label },
    { label: 'Spent today', value: fmtSpend(r.day_micros) },
    { label: 'Daily budget', value: fmtUsd(budget.daily_usd) || 'none' },
    { label: 'Spent this month', value: fmtSpend(r.month_micros) },
    { label: 'Monthly budget', value: fmtUsd(budget.monthly_usd) || 'none' },
    { label: 'Budget from', value: sourceText(r.source, r.group) || 'none' },
    ...(account ? [{ label: 'Account budget', value: budgetText(account.budget), title: 'Holds all users of the account together, this one included' }] : []),
    ...(own ? [
      { label: 'Set by', value: names.label(own.set_by), title: own.set_by },
      { label: 'Set', value: fmtDateTime(own.set_at) },
    ] : []),
  ]
})

// ---- Groups ---------------------------------------------------------------

const NO_GROUPS = 'No user is in a group, and no group has an allowance. The sign-in provider names a user\'s groups at each sign-in.'
const SUM_HINT = 'What the members spent together: for information, no limit holds it'

const groupColumns: Column<AIBudgetGroup>[] = [
  { key: 'account', label: 'Account', sortable: true, value: g => `${accountText(g)} ${g.account_id}` },
  { key: 'group', label: 'Group', sortable: true },
  { key: 'members', label: 'Members', sortable: true, class: num },
  { key: 'today', label: 'Today, all members', title: SUM_HINT, sortable: true, class: num, value: g => g.day_micros },
  { key: 'month', label: 'This month, all members', title: SUM_HINT, sortable: true, class: num, value: g => g.month_micros },
  { key: 'allowance', label: 'Allowance per member', sortable: true, value: g => allowance(g).text },
  { key: 'set', label: 'Set', sortable: true, value: g => g.set_at },
]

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

function editGroup(g: AIBudgetGroup) {
  edit({ kind: 'group', accountId: g.account_id, group: g.group, name: groupName(g) })
}

const removal = shallowRef<{ description: string; run: () => Promise<unknown> } | null>(null)
const removeOpen = ref(false)

function askRemoveDefault(of: 'account' | 'user') {
  removal.value = {
    description: of === 'account'
      ? 'Accounts without a limit of their own are then held by none.'
      : 'Users without a limit of their own or an allowance from a group are then held by none.',
    run: () => aiApi.budgets.deleteDefault(of),
  }
  removeOpen.value = true
}

function askRemoveRow(r: AIBudgetRow) {
  const s = settings.data.value
  const userId = r.user_id
  removal.value = {
    description: userId
      ? userFallback(r, groups.value, s?.default_user)
      : `The default applies to ${rowName(r)} again: ${budgetText(s?.default_account?.budget)}.`,
    run: () => (userId ? aiApi.budgets.deleteUser(r.account_id, userId) : aiApi.budgets.deleteAccount(r.account_id)),
  }
  removeOpen.value = true
}

function askRemoveGroup(g: AIBudgetGroup) {
  removal.value = {
    description: `Members of ${groupName(g)} without a limit of their own then have the allowance of another of their groups, or the default for users: ${budgetText(settings.data.value?.default_user?.budget)}.`,
    run: () => aiApi.budgets.deleteGroup(g.account_id, g.group),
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

      <PageTabs v-if="settings.data.value" v-model="view" :tabs="views" label="Budget views" />

      <template v-if="view === 'groups' && settings.data.value">
        <div class="max-w-prose text-sm text-muted-foreground" data-group-rules>
          <p>A group is a group of the sign-in provider; its allowance is what each member may spend, a member of several groups gets the most generous one, and a user's own limit comes first.</p>
          <p>What all members spent together is a sum for information; no limit holds it.</p>
        </div>
        <DataTable
          key="groups"
          :columns="groupColumns"
          :rows="groups"
          :row-key="groupKey"
          :empty-text="NO_GROUPS"
          search-placeholder="Filter groups..."
        >
          <template #cell-account="{ row }">
            <span :class="row.account_name ? '' : 'font-mono text-xs'" :title="row.account_id">{{ accountText(row) }}</span>
          </template>
          <template #cell-group="{ row }"><span class="break-all font-medium">{{ row.group }}</span></template>
          <template #cell-today="{ row }">{{ fmtSpend(row.day_micros) }}</template>
          <template #cell-month="{ row }">{{ fmtSpend(row.month_micros) }}</template>
          <template #cell-allowance="{ row }">
            <span v-if="allowance(row).kind === 'none'" class="text-muted-foreground">{{ allowance(row).text }}</span>
            <template v-else>
              <span class="tabular-nums">{{ allowance(row).text }}</span>
              <span v-if="allowance(row).kind === 'exempt'" class="block text-xs text-muted-foreground">exempt from the default for users</span>
            </template>
          </template>
          <template #cell-set="{ row }">
            <span v-if="row.set_at" class="text-muted-foreground" :title="fmtDateTime(row.set_at)">{{ row.set_by ? `by ${names.label(row.set_by)}, ` : '' }}{{ fmtRelative(row.set_at) }}</span>
            <span v-else class="text-muted-foreground">-</span>
          </template>
          <template #actions="{ row }">
            <span class="inline-flex">
              <Button variant="ghost" size="icon-sm" :aria-label="row.budget ? 'Edit allowance' : 'Set allowance'" :title="groupNameError(row.group) || (row.budget ? 'Edit allowance' : 'Set allowance')" :disabled="!!groupNameError(row.group)" @click="editGroup(row)"><PencilIcon /></Button>
              <Button v-if="row.budget" variant="ghost" size="icon-sm" aria-label="Remove allowance" title="Remove allowance" @click="askRemoveGroup(row)"><Trash2Icon /></Button>
            </span>
          </template>
        </DataTable>
      </template>

      <DataTable
        v-else
        key="rows"
        :columns="columns"
        :rows="rows"
        :row-key="rowKey"
        :loading="settings.loading.value && !settings.data.value"
        :empty-text="settings.data.value ? NO_ROWS : 'The budgets could not be read.'"
        search-placeholder="Filter accounts, users and groups..."
        clickable
        @row-click="openRow"
      >
        <template #cell-account="{ row }">
          <span :class="row.account_name ? '' : 'font-mono text-xs'" :title="row.account_id">{{ accountText(row) }}</span>
        </template>
        <template #cell-user="{ row }">
          <span v-if="!row.user_id" class="text-muted-foreground">{{ userText(row) }}</span>
          <span v-else :class="row.user_label ? '' : 'font-mono text-xs'" :title="row.user_id">{{ userText(row) }}</span>
          <span v-if="row.groups?.length" class="mt-1 block"><GroupBadges :groups="row.groups" /></span>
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
          <Badge v-if="hasOwnLimit(row)" variant="secondary">{{ sourceText(row.source, row.group) }}</Badge>
          <span v-else-if="row.source" class="break-words">{{ sourceText(row.source, row.group) }}</span>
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

  <AIBudgetDialog v-model:open="dialogOpen" :target="target" :limits="limits" :groups="groups" @changed="refresh" />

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
