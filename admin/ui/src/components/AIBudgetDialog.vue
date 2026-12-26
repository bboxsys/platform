<script setup lang="ts">
// Sets one of the assistant's limits: a default, one account's or user's,
// or (target "pick") that of an account or user chosen here, who may not
// have spent anything yet.
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { AppNotice, errorMessage, type Account, type User } from '@bboxsys/ui'
import { accountsApi, aiApi, usersApi, type AIBudget, type AIBudgetLimit } from '@/api/admin'
import { findLimit, isExempt, limitBody, targetMissing } from '@/lib/budgets'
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
  | { kind: 'pick' }

const props = defineProps<{ target: BudgetTarget; limits: AIBudgetLimit[] }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ changed: [] }>()

const WHOLE_ACCOUNT = '__account__'
const daily = ref('')
const monthly = ref('')
const busy = ref(false)
const error = ref('')
// The server's 404 for the account or user chosen here, shown under it.
const targetError = ref('')
// Stores a limit without an amount: the default does not apply.
const noLimit = ref(false)

const accounts = ref<Account[]>([])
const users = ref<User[]>([])
const accountId = ref('')
const userId = ref(WHOLE_ACCOUNT)

function fill(b?: AIBudget, own?: AIBudgetLimit) {
  noLimit.value = isExempt(own)
  const active = activeBudget(b)
  daily.value = active.daily_usd ?? ''
  monthly.value = active.monthly_usd ?? ''
}

watch(open, async o => {
  if (!o) return
  error.value = ''
  targetError.value = ''
  accountId.value = ''
  userId.value = WHOLE_ACCOUNT
  users.value = []
  const t = props.target
  if (t.kind === 'row') fill(t.budget, findLimit(props.limits, t.accountId, t.userId))
  else fill(t.kind === 'default' ? t.budget : undefined)
  if (t.kind !== 'pick') return
  try {
    accounts.value = await accountsApi.list()
  } catch (e) {
    error.value = errorMessage(e)
  }
}, { immediate: true })

const pickedUser = computed(() => (userId.value === WHOLE_ACCOUNT ? undefined : userId.value))

// A choice that has a limit of its own shows it.
function showPicked() {
  targetError.value = ''
  const own = findLimit(props.limits, accountId.value, pickedUser.value)
  fill(own?.budget, own)
}

async function setAccount(v: unknown) {
  const id = String(v)
  accountId.value = id
  userId.value = WHOLE_ACCOUNT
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
  showPicked()
}

const title = computed(() => {
  const t = props.target
  if (t.kind === 'pick') return 'Set a budget'
  if (t.kind === 'row') return `Budget of ${t.name}`
  return t.of === 'account' ? 'Default budget for accounts' : 'Default budget for users'
})

const description = computed(() => (props.target.kind === 'default'
  ? `Holds every ${props.target.of} without a limit of its own, from the next run. A period left empty has no limit.`
  : 'Applies to the next run, in place of the default. A period left empty has no limit, whatever the default says.'))

const ready = computed(() => props.target.kind !== 'pick' || !!accountId.value)

function put(body: AIBudget) {
  const t = props.target
  if (t.kind === 'default') return aiApi.budgets.putDefault(t.of, body)
  const account = t.kind === 'row' ? t.accountId : accountId.value
  const user = t.kind === 'row' ? t.userId : pickedUser.value
  return user ? aiApi.budgets.putUser(account, user, body) : aiApi.budgets.putAccount(account, body)
}

async function save() {
  if (!ready.value) return
  error.value = ''
  targetError.value = ''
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
            <Label for="ai-budget-user">User</Label>
            <Select :model-value="userId" :disabled="!accountId" @update:model-value="setUser">
              <SelectTrigger id="ai-budget-user" :aria-invalid="!!targetError && !!pickedUser" aria-describedby="ai-budget-user-error" class="w-full min-w-0 [&>span]:truncate"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem :value="WHOLE_ACCOUNT">All users of the account, together</SelectItem>
                <SelectItem v-for="u in users" :key="u.publicKey" :value="u.publicKey">{{ u.email || u.publicKey }}</SelectItem>
              </SelectContent>
            </Select>
            <p v-if="targetError && pickedUser" id="ai-budget-user-error" role="alert" class="text-xs text-destructive">{{ targetError }}</p>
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
          <Switch id="ai-budget-no-limit" v-model="noLimit" /> No limit for this one (the default does not apply)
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
