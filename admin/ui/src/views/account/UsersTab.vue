<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { DownloadIcon, LockOpenIcon, LogOutIcon, MoreHorizontalIcon, PlusIcon, Trash2Icon } from '@lucide/vue'
import { usersApi } from '@/api/admin'
import { useAsync, errorMessage, saveText } from '@bboxsys/ui'
import { useSessionStore } from '@/stores/session'
import type { Activity, User } from '@bboxsys/ui'
import { fmtRelative } from '@bboxsys/ui'
import { DataTable, type Column } from '@bboxsys/ui'
import { ConfirmDialog } from '@bboxsys/ui'
import { GROUPS_HINT } from '@/lib/budgets'
import { StatusBadge } from '@bboxsys/ui'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import GroupBadges from '@/components/GroupBadges.vue'
import WriteGate from '@/components/WriteGate.vue'

const props = defineProps<{ accountId: string }>()
const router = useRouter()
const session = useSessionStore()

const users = useAsync(() => usersApi.list(props.accountId), [] as User[])
const activities = useAsync(() => usersApi.activities(props.accountId), [] as Activity[])
const activityById = computed(() => new Map(activities.data.value.map(a => [a.id, a])))

function load() {
  users.run()
  activities.run()
}
onMounted(load)
watch(() => props.accountId, load)

const columns: Column<User>[] = [
  { key: 'email', label: 'Email', sortable: true },
  { key: 'name', label: 'Name', sortable: true, value: u => `${u.firstname ?? ''} ${u.lastname ?? ''}`.trim() },
  { key: 'roles', label: 'Roles', value: u => (u.roles ?? []).join(', ') },
  { key: 'groups', label: 'Groups', title: GROUPS_HINT, value: u => (u.groups ?? []).join(', ') },
  { key: 'status', label: 'Status', value: u => activityById.value.get(u.id)?.locked ? 'locked' : 'active' },
  { key: 'last_login', label: 'Last login', sortable: true, value: u => activityById.value.get(u.id)?.last_login ?? '' },
  { key: 'logins', label: 'Logins', class: 'text-right', sortable: true, value: u => activityById.value.get(u.id)?.login_count ?? 0 },
]

// Nobody deletes the user they are signed in as.
function deleteRefusal(row: User): string {
  return row.id === session.user?.id ? 'You cannot delete your own user' : ''
}
const pendingDelete = ref<User | null>(null)
const confirmOpen = ref(false)

async function doDelete() {
  if (!pendingDelete.value) return
  await usersApi.remove(pendingDelete.value.id, props.accountId)
  toast.success(`Deleted ${pendingDelete.value.email}`)
  load()
}

async function unlock(u: User) {
  try {
    await usersApi.unlock(props.accountId, u.id)
    toast.success(`Unlocked ${u.email}`)
    activities.run()
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

// The signed-in user's row: the only one whose credentials file can be
// downloaded, since no route answers another user's.
function isSelf(u: User): boolean {
  return !!u.publicKey && u.publicKey === session.user?.publicKey
}

// The caller's own NATS credentials file (.creds), minted at the call and
// saved as the admin answers it.
async function downloadCreds() {
  try {
    const file = await usersApi.credentials()
    saveText(file.text, file.filename)
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

const pendingRevoke = ref<User | null>(null)
const revokeOpen = ref(false)

const revokeDescription = computed(() => {
  const u = pendingRevoke.value
  if (!u) return ''
  return isSelf(u)
    ? 'Every session you have, this one included, ends now. Sign in again to continue.'
    : `Every session of ${u.email} ends now, in every browser and tool.`
})

// Ends every session of the user: tokens issued before now are refused.
// The caller's own ends this one too.
async function doRevokeSessions() {
  const u = pendingRevoke.value
  if (!u) return
  await usersApi.revokeSessions(u.id, props.accountId)
  if (isSelf(u)) {
    session.logout()
    router.push('/login')
    return
  }
  toast.success(`Ended every session of ${u.email}`)
}
</script>

<template>
  <DataTable
    :columns="columns"
    :rows="users.data.value"
    :row-key="u => u.id"
    :loading="users.loading.value"
    :error="users.error.value"
    empty-text="No users in this account."
    search-placeholder="Filter users..."
    clickable
    @row-click="u => router.push(`/accounts/${accountId}/users/${encodeURIComponent(u.id)}`)"
  >
    <template #toolbar>
      <WriteGate needs="administrator" class="gap-2">
        <Button size="sm" @click="router.push(`/accounts/${accountId}/users/new`)"><PlusIcon /> New user</Button>
        <Button size="sm" variant="outline" @click="router.push(`/accounts/${accountId}/invitations/new`)">Invite</Button>
      </WriteGate>
    </template>
    <template #cell-email="{ row }">
      <span class="font-medium">{{ row.email }}</span>
      <Badge v-if="row.id === session.user?.id" variant="secondary" class="ml-2">you</Badge>
    </template>
    <template #cell-roles="{ row }">
      <Badge v-for="r in row.roles" :key="r" variant="outline" class="mr-1 capitalize">{{ r }}</Badge>
    </template>
    <template #cell-groups="{ row }">
      <GroupBadges v-if="row.groups?.length" :groups="row.groups" />
      <span v-else class="text-muted-foreground">-</span>
    </template>
    <template #cell-status="{ value }">
      <StatusBadge :status="String(value)" />
    </template>
    <template #cell-last_login="{ value }">
      {{ fmtRelative(String(value)) }}
    </template>
    <template #actions="{ row }">
      <DropdownMenu>
        <DropdownMenuTrigger as-child>
          <Button variant="ghost" size="icon-sm" aria-label="Actions"><MoreHorizontalIcon /></Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem @click="router.push(`/accounts/${accountId}/users/${encodeURIComponent(row.id)}`)">Open</DropdownMenuItem>
          <DropdownMenuItem v-if="activityById.get(row.id)?.locked" @click="unlock(row)"><LockOpenIcon /> Unlock</DropdownMenuItem>
          <DropdownMenuItem v-if="isSelf(row)" @click="downloadCreds"><DownloadIcon /> Download credentials</DropdownMenuItem>
          <DropdownMenuItem @click="pendingRevoke = row; revokeOpen = true"><LogOutIcon /> Revoke sessions</DropdownMenuItem>
          <DropdownMenuSeparator />
          <WriteGate needs="administrator" :unavailable="deleteRefusal(row)" class="w-full">
            <DropdownMenuItem variant="destructive" class="w-full" @click="pendingDelete = row; confirmOpen = true">
              <Trash2Icon /> Delete
            </DropdownMenuItem>
          </WriteGate>
        </DropdownMenuContent>
      </DropdownMenu>
    </template>
  </DataTable>

  <ConfirmDialog
    v-model:open="confirmOpen"
    title="Delete user?"
    :description="`${pendingDelete?.email} will lose access immediately.`"
    confirm-text="Delete"
    destructive
    :action="doDelete"
    @error="m => toast.error(m)"
  />

  <ConfirmDialog
    v-model:open="revokeOpen"
    title="Revoke sessions?"
    :description="revokeDescription"
    confirm-text="Revoke sessions"
    destructive
    :action="doRevokeSessions"
    @error="m => toast.error(m)"
  />
</template>
