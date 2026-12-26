<script setup lang="ts">
// Sets one of the assistant's limits: a default, one account's or user's,
// a group's allowance for each member, or (target "pick") that of an
// account, user or group chosen here, who may not have spent anything yet.
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { AppNotice, errorMessage, type Account, type User } from '@bboxsys/ui'
import { accountsApi, aiApi, usersApi, type AIBudget, type AIBudgetGroup, type AIBudgetLimit } from '@/api/admin'
import { findGroup, findLimit, groupNameError, isExempt, limitBody, targetMissing } from '@/lib/budgets'
import { activeBudget } from '@/lib/spend'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'

export type BudgetTarget =
  | { kind: 'default'; of: 'account' | 'user'; budget?: AIBudget }
  | { kind: 'row'; accountId: string; userId?: string; name: string; budget?: AIBudget }
  | { kind: 'group'; accountId: string; group: string; name: string }
  | { kind: 'pick' }

const props = defineProps<{ target: BudgetTarget; limits: AIBudgetLimit[]; groups: AIBudgetGroup[] }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ changed: [] }>()

const WHOLE_ACCOUNT = '__account__'
const A_GROUP = '__group__'
const daily = ref('')
const monthly = ref('')
const busy = ref(false)
const error = ref('')
// The server's 404 for the account or user chosen here, shown under it.
const targetError = ref('')
const groupError = ref('')
// Stores a limit without an amount: the default does not apply.
const noLimit = ref(false)

const accounts = ref<Account[]>([])
const users = ref<User[]>([])
const accountId = ref('')
const userId = ref(WHOLE_ACCOUNT)
const groupName = ref('')

function fill(b?: AIBudget, own?: { budget?: AIBudget }) {
  noLimit.value = isExempt(own)
  const active = activeBudget(b)
  daily.value = active.daily_usd ?? ''
  monthly.value = active.monthly_usd ?? ''
}

function fillGroup(g?: AIBudgetGroup) {
  fill(g?.budget, g)
}

watch(open, async o => {
  if (!o) return
  error.value = ''
  targetError.value = ''
  groupError.value = ''
  accountId.value = ''
  groupName.value = ''
  userId.value = WHOLE_ACCOUNT
  users.value = []
  const t = props.target
  if (t.kind === 'row') fill(t.budget, findLimit(props.limits, t.accountId, t.userId))
  else if (t.kind === 'group') fillGroup(findGroup(props.groups, t.accountId, t.group))
  else fill(t.kind === 'default' ? t.budget : undefined)
  if (t.kind !== 'pick') return
  try {
    accounts.value = await accountsApi.list()
  } catch (e) {
    error.value = errorMessage(e)
  }
}, { immediate: true })

const pickedGroup = computed(() => props.target.kind === 'pick' && userId.value === A_GROUP)
const pickedUser = computed(() => (userId.value === WHOLE_ACCOUNT || pickedGroup.value ? undefined : userId.value))
const accountGroups = computed(() => props.groups.filter(g => g.account_id === accountId.value))

// A choice that has a limit of its own shows it.
function showPicked() {
  targetError.value = ''
  groupError.value = ''
  if (pickedGroup.value) {
    fillGroup(findGroup(accountGroups.value, accountId.value, groupName.value.trim()))
    return
  }
  const own = findLimit(props.limits, accountId.value, pickedUser.value)
  fill(own?.budget, own)
}

async function setAccount(v: unknown) {
  const id = String(v)
  accountId.value = id
  if (!pickedGroup.value) userId.value = WHOLE_ACCOUNT
  groupName.value = ''
  users.value = []
  error.value = ''
  showPicked()
  try {
    const list = await usersApi.list(id)
    if (accountId.value === id) users.value = list
  } catch (e) {
    if (accountId.value === id) error.value = errorMessage(e)
  }
}

function setUser(v: unknown) {
  userId.value = String(v)
  groupName.value = ''
  showPicked()
}

// A name typed so far shows the allowance the group has; amounts already
// typed for a group without one stay.
function setGroup(v: string | number) {
  const allowanceOf = (name: string) => findGroup(accountGroups.value, accountId.value, name.trim())?.budget
  const before = allowanceOf(groupName.value)
  groupName.value = String(v)
  groupError.value = ''
  if (before || allowanceOf(groupName.value)) showPicked()
}

const title = computed(() => {
  const t = props.target
  if (t.kind === 'pick') return 'Set a budget'
  if (t.kind === 'row') return `Budget of ${t.name}`
  if (t.kind === 'group') return `Allowance for each member of ${t.name}`
  return t.of === 'account' ? 'Default budget for accounts' : 'Default budget for users'
})

// Whether the form sets a group's allowance, and whether a user's limit.
const forGroup = computed(() => props.target.kind === 'group' || pickedGroup.value)
const forUser = computed(() => (props.target.kind === 'row' ? !!props.target.userId : !!pickedUser.value))

const description = computed(() => {
  const t = props.target
  if (t.kind === 'default') {
    return t.of === 'account'
      ? 'Holds every account without a limit of its own, from the next run. A period left empty has no limit.'
      : 'Holds every user without a limit of their own or an allowance from a group, from the next run. A period left empty has no limit.'
  }
  if (forGroup.value) return 'What each member may spend, from the next run, in place of the default for users. It is not shared between them. A period left empty has no limit.'
  return `Applies to the next run, in place of the default${forUser.value ? ' and of any group\'s allowance' : ''}. A period left empty has no limit, whatever the default says.`
})

const noLimitText = computed(() => {
  if (forGroup.value) return 'No limit for this group (its members are exempt from the default for users)'
  return forUser.value
    ? 'No limit for this one (neither a group\'s allowance nor the default applies)'
    : 'No limit for this one (the default does not apply)'
})

const ready = computed(() => props.target.kind !== 'pick' || !!accountId.value)

function put(body: AIBudget) {
  const t = props.target
  if (t.kind === 'default') return aiApi.budgets.putDefault(t.of, body)
  if (t.kind === 'group') return aiApi.budgets.putGroup(t.accountId, t.group, body)
  if (pickedGroup.value) return aiApi.budgets.putGroup(accountId.value, groupName.value.trim(), body)
  const account = t.kind === 'row' ? t.accountId : accountId.value
  const user = t.kind === 'row' ? t.userId : pickedUser.value
  return user ? aiApi.budgets.putUser(account, user, body) : aiApi.budgets.putAccount(account, body)
}

async function save() {
  if (!ready.value) return
  error.value = ''
  targetError.value = ''
  groupError.value = pickedGroup.value ? groupNameError(groupName.value) : ''
  if (groupError.value) return
  const built = limitBody({
    daily: daily.value, monthly: monthly.value, noLimit: noLimit.value, isDefault: props.target.kind === 'default',
  })
  if (built.error !== undefined) {
    error.value = built.error
    return
  }
  busy.value = true
  try {
    await put(built.body)
    toast.success('The budget applies now')
    open.value = false
    emit('changed')
  } catch (e) {
    const shown = props.target.kind === 'pick' && targetMissing(e) ? targetError : error
    shown.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent>
      <DialogHeader>
        <DialogTitle class="break-words pr-6">{{ title }}</DialogTitle>
        <DialogDescription>{{ description }}</DialogDescription>
      </DialogHeader>
      <form id="ai-budget-form" class="grid gap-4" @submit.prevent="save">
        <template v-if="target.kind === 'pick'">
          <div class="grid gap-1.5">
            <Label for="ai-budget-account">Account</Label>
            <Select :model-value="accountId" @update:model-value="setAccount">
              <SelectTrigger id="ai-budget-account" :aria-invalid="!!targetError && !pickedUser" aria-describedby="ai-budget-account-error" class="w-full min-w-0 [&>span]:truncate"><SelectValue placeholder="Choose" /></SelectTrigger>
              <SelectContent>
                <SelectItem v-for="a in accounts" :key="a.id" :value="a.id">{{ a.name || a.id }}</SelectItem>
              </SelectContent>
            </Select>
            <p v-if="targetError && !pickedUser" id="ai-budget-account-error" role="alert" class="text-xs text-destructive">{{ targetError }}</p>
          </div>
          <div class="grid gap-1.5">
            <Label for="ai-budget-user">User or group</Label>
            <Select :model-value="userId" :disabled="!accountId" @update:model-value="setUser">
              <SelectTrigger id="ai-budget-user" :aria-invalid="!!targetError && !!pickedUser" aria-describedby="ai-budget-user-error" class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem :value="WHOLE_ACCOUNT">All users of the account, together</SelectItem>
                <SelectItem :value="A_GROUP">Each member of a group</SelectItem>
                <SelectItem v-for="u in users" :key="u.publicKey" :value="u.publicKey">{{ u.email || u.publicKey }}</SelectItem>
              </SelectContent>
            </Select>
            <p v-if="targetError && pickedUser" id="ai-budget-user-error" role="alert" class="text-xs text-destructive">{{ targetError }}</p>
          </div>
          <div v-if="pickedGroup" class="grid gap-1.5">
            <Label for="ai-budget-group">Group</Label>
            <Input
              id="ai-budget-group" :model-value="groupName" :disabled="!accountId" list="ai-budget-groups" autocomplete="off" placeholder="Choose or type a name"
              :aria-invalid="!!groupError" aria-describedby="ai-budget-group-hint ai-budget-group-error" @update:model-value="setGroup"
            />
            <datalist id="ai-budget-groups">
              <option v-for="g in accountGroups" :key="g.group" :value="g.group" />
            </datalist>
            <p id="ai-budget-group-hint" class="text-xs text-muted-foreground">As the sign-in provider writes it. It may have no members yet.</p>
            <p v-if="groupError" id="ai-budget-group-error" role="alert" class="text-xs text-destructive">{{ groupError }}</p>
          </div>
        </template>
        <div class="grid grid-cols-2 gap-3">
          <div class="grid gap-1.5">
            <Label for="ai-budget-daily">Daily (USD)</Label>
            <Input id="ai-budget-daily" v-model="daily" :disabled="noLimit" inputmode="decimal" autocomplete="off" placeholder="No limit" />
          </div>
          <div class="grid gap-1.5">
            <Label for="ai-budget-monthly">Monthly (USD)</Label>
            <Input id="ai-budget-monthly" v-model="monthly" :disabled="noLimit" inputmode="decimal" autocomplete="off" placeholder="No limit" />
          </div>
        </div>
        <label v-if="target.kind !== 'default'" class="flex items-center gap-2 text-sm">
          <Switch id="ai-budget-no-limit" v-model="noLimit" /> {{ noLimitText }}
        </label>
        <AppNotice v-if="error" tone="bad" inline>{{ error }}</AppNotice>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="open = false">Cancel</Button>
        <Button type="submit" form="ai-budget-form" :disabled="busy || !ready">{{ busy ? 'Saving' : 'Save' }}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
