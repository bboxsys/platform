<script setup lang="ts">
// The items of an account menu that change between the accounts a browser is
// signed in to, and sign out: inside the app's own DropdownMenuContent. The
// session store keeps them (createSessionStore's `several`). The kit knows no
// routes: `add` asks the app for its login card, beside the session in use, and
// `signedOut` says that nobody is signed in any more.
import { LogOutIcon, UserPlusIcon } from '@lucide/vue'
import { DropdownMenuItem, DropdownMenuSeparator } from '../ui/dropdown-menu'
import type { SessionStore, StoredSession } from '../session/createSessionStore'

const props = defineProps<{
  session: SessionStore
  // Where the page is loaded anew after a change.
  home?: string
}>()
const emit = defineEmits<{ add: []; signedOut: [] }>()
// The app's own items, between the accounts and the signing out.
defineSlots<{ default?: () => unknown }>()

function initials(u: StoredSession['user']): string {
  return ((u.firstname?.[0] ?? '') + (u.lastname?.[0] ?? '') || u.email?.[0] || '?').toUpperCase()
}
const photo = (u: StoredSession['user']) => u.profile_photo || u.picture

function change(to: StoredSession) {
  if (!props.session.switchTo(to, props.home)) emit('add')
}
function signOut() {
  if (!props.session.signOut(props.home)) emit('signedOut')
}
function signOutOfAll() {
  props.session.signOutOfAll()
  emit('signedOut')
}
</script>

<template>
  <DropdownMenuItem
    v-for="s in session.otherSignIns" :key="`${s.accountId}|${s.user.id}`" data-slot="sign-in"
    :title="`Switch to ${s.user.email}`" @select="change(s)"
  >
    <img v-if="photo(s.user)" :src="photo(s.user)" alt="" class="size-5 shrink-0 rounded-md object-cover">
    <span v-else class="grid size-5 shrink-0 place-items-center rounded-md bg-muted text-[10px]" aria-hidden="true">{{ initials(s.user) }}</span>
    <span class="min-w-0 truncate">{{ s.user.email }}</span>
  </DropdownMenuItem>
  <DropdownMenuItem data-slot="sign-in-add" @select="emit('add')"><UserPlusIcon /> Add another account</DropdownMenuItem>
  <DropdownMenuSeparator />
  <slot />
  <DropdownMenuItem data-slot="sign-out" @select="signOut"><LogOutIcon /> Sign out</DropdownMenuItem>
  <DropdownMenuItem v-if="session.otherSignIns.length" data-slot="sign-out-all" @select="signOutOfAll">
    <LogOutIcon /> Sign out of all accounts
  </DropdownMenuItem>
</template>
