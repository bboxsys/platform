<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, watch } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import {
  BotIcon, BuildingIcon, CpuIcon, DatabaseIcon, ExternalLinkIcon, GaugeIcon, WaypointsIcon, KeyRoundIcon, ListChecksIcon, LogOutIcon, MonitorOffIcon,
  LockKeyholeIcon, ScrollTextIcon, ServerIcon, ShieldCheckIcon, SquareTerminalIcon, UserIcon, WalletIcon,
} from '@lucide/vue'
import logo from '@/assets/logo.svg'
import { Toaster } from '@/components/ui/sonner'
import { Separator } from '@/components/ui/separator'
import { Avatar, AvatarFallback } from '@/components/ui/avatar'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader,
  SidebarInset, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarRail, SidebarTrigger,
} from '@/components/ui/sidebar'
import { useSessionStore } from '@/stores/session'
import { useBrandingStore } from '@/stores/branding'
import { AppNoticeBand, errorMessage, focusPageScroll, MovedServiceNotice, outstanding, ThemeToggle, TimeRangePicker, useTimeRange, VersionLabel } from '@bboxsys/ui'
import { toast } from 'vue-sonner'

const route = useRoute()
// The console's time range, for the views whose route sets timeRange.
const { range: timeRange } = useTimeRange()
const router = useRouter()
const session = useSessionStore()
const brand = useBrandingStore()

onMounted(() => brand.load())
// The endpoint map as it is when the page is loaded: MovedServiceNotice holds
// every later one against it.
onMounted(() => void session.bootstrapEndpoints())

// The roles of now: once per page load, and again whenever the page comes
// back into view, so a role given or taken since the sign-in shows without
// a new one. The router's guard runs again when the session changes.
function refreshRoles() {
  if (document.visibilityState === 'visible' && session.isAuthenticated) void session.refreshUser()
}
onMounted(() => {
  refreshRoles()
  document.addEventListener('visibilitychange', refreshRoles)
})
onBeforeUnmount(() => document.removeEventListener('visibilitychange', refreshRoles))

// Link back to the main app. Derived from the admin host
// (admin.example.com -> app.example.com); falls back to the same origin.
const appUrl = computed(() => {
  const { protocol, host } = window.location
  if (host.startsWith('admin.')) return `${protocol}//app.${host.slice('admin.'.length)}`
  return `${protocol}//${host}`
})

// A page may need a role the session has just lost (a write refused as a
// viewer's changes the roles): the guard is asked again for the page shown.
watch(() => (session.isSuperAdmin ? 2 : session.canAdminister ? 1 : 0), (now, was) => {
  if (now < was && session.isAuthenticated) router.replace({ path: route.path, query: route.query, force: true })
})

const bare = computed(() => route.meta.layout === 'bare')

const nav = computed(() => {
  const acct = session.accountId
  // The agents and secrets of the signed-in account have entries of their
  // own; the same tabs of another account belong to Accounts.
  const agentsPath = `/accounts/${acct}/agents`
  const secretsPath = `/accounts/${acct}/secrets`
  const own = (p: string) => p.startsWith(agentsPath) || p.startsWith(secretsPath)
  const tenant = [
    {
      label: 'Tenant',
      items: [
        session.isSuperAdmin
          ? { to: '/accounts', label: 'Accounts', icon: BuildingIcon, match: (p: string) => p.startsWith('/accounts') && !own(p) }
          : { to: `/accounts/${acct}`, label: 'My account', icon: BuildingIcon, match: (p: string) => p.startsWith('/accounts') && !own(p) },
        { to: agentsPath, label: 'Agents', icon: CpuIcon, match: (p: string) => p.startsWith(agentsPath) },
        { to: secretsPath, label: 'Secrets', icon: LockKeyholeIcon, match: (p: string) => p.startsWith(secretsPath) },
      ],
    },
  ]
  const groups = session.canAdminister ? tenant : []
  if (session.isSuperAdmin) {
    groups.push({
      label: 'Platform',
      items: [
        { to: '/pki', label: 'PKI', icon: ShieldCheckIcon, match: p => p.startsWith('/pki') },
        { to: '/operations/services', label: 'Services', icon: ServerIcon, match: p => p.startsWith('/operations/services') },
        { to: '/operations/logs', label: 'Logs', icon: ScrollTextIcon, match: p => p.startsWith('/operations/logs') },
        { to: '/operations/stores', label: 'Store metrics', icon: DatabaseIcon, match: p => p.startsWith('/operations/stores') },
        { to: '/operations/queue', label: 'Queue', icon: ListChecksIcon, match: p => p.startsWith('/operations/queue') },
      ],
    })
  }
  groups.push({
    label: 'Utilities',
    items: [
      { to: '/utilities', label: 'API explorer', icon: SquareTerminalIcon, match: p => p.startsWith('/utilities') },
    ],
  })
  groups.push({
    label: 'AI',
    items: [
      { to: '/assistant', label: 'Assistant', icon: BotIcon, match: p => p === '/assistant' },
      ...(session.isSuperAdmin
        ? [
            { to: '/ai/usage', label: 'Usage', icon: GaugeIcon, match: (p: string) => p.startsWith('/ai/usage') },
            { to: '/ai/budgets', label: 'Budgets', icon: WalletIcon, match: (p: string) => p.startsWith('/ai/budgets') },
            { to: '/ai/gateway', label: 'Gateway', icon: WaypointsIcon, match: (p: string) => p.startsWith('/ai/gateway') },
          ]
        : []),
    ],
  })
  return groups
})

const roleLabel = computed(() => {
  if (session.isSuperAdmin) return 'Super admin'
  if (session.canAdminister) return 'Account admin'
  return session.isViewer ? 'Viewer' : 'User'
})

const initials = computed(() => {
  const u = session.user
  if (!u) return '?'
  const a = (u.firstname?.[0] ?? '') + (u.lastname?.[0] ?? '')
  return (a || u.email?.[0] || '?').toUpperCase()
})

function logout() {
  session.logout()
  router.push('/login')
}

// Ends every session of the signed-in user, in every browser and tool,
// then this one. On a failure the session stays and says why.
async function signOutEverywhere() {
  try {
    await session.signOutEverywhere()
    router.push('/login')
  } catch (e) {
    toast.error(errorMessage(e))
  }
}
</script>

<template>
  <Teleport to="body">
    <Toaster position="bottom-right" rich-colors />
  </Teleport>

  <template v-if="bare">
    <RouterView />
  </template>

  <SidebarProvider v-else>
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <div class="flex items-center gap-2 px-1 py-1">
          <img v-if="brand.logoUrl" :src="brand.logoUrl" :alt="brand.name" class="size-8 shrink-0 rounded-md" />
          <img v-else-if="brand.isDefault" :src="logo" alt="Black Box" class="size-8 shrink-0" />
          <div v-else class="flex size-8 shrink-0 items-center justify-center rounded-md bg-primary text-xs font-bold text-primary-foreground">{{ brand.monogram }}</div>
          <div class="min-w-0 group-data-[collapsible=icon]:hidden">
            <div class="truncate text-sm font-semibold">{{ brand.name }} Admin</div>
            <div class="truncate text-xs text-muted-foreground">{{ roleLabel }}</div>
          </div>
        </div>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton as-child :tooltip="`${brand.name} App`">
                  <a :href="appUrl">
                    <ExternalLinkIcon />
                    <span>{{ brand.name }} App</span>
                  </a>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
        <SidebarGroup v-for="g in nav" :key="g.label">
          <SidebarGroupLabel>{{ g.label }}</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem v-for="item in g.items" :key="item.to">
                <SidebarMenuButton as-child :is-active="item.match(route.path)" :tooltip="item.label">
                  <RouterLink :to="item.to">
                    <component :is="item.icon" />
                    <span>{{ item.label }}</span>
                  </RouterLink>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter>
        <!-- The product's release, as its host told the admin server. -->
        <div class="px-2 group-data-[collapsible=icon]:hidden"><VersionLabel /></div>
        <DropdownMenu>
          <DropdownMenuTrigger as-child>
            <SidebarMenuButton size="lg" class="data-[state=open]:bg-sidebar-accent">
              <Avatar class="size-8 rounded-lg">
                <AvatarFallback class="rounded-lg text-xs">{{ initials }}</AvatarFallback>
              </Avatar>
              <div class="grid flex-1 text-left text-sm leading-tight">
                <span class="truncate font-medium">{{ session.user?.firstname }} {{ session.user?.lastname }}</span>
                <span class="truncate text-xs text-muted-foreground">{{ session.user?.email }}</span>
              </div>
            </SidebarMenuButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent side="top" align="start" class="w-56">
            <DropdownMenuLabel class="truncate">{{ session.user?.email }}</DropdownMenuLabel>
            <DropdownMenuSeparator />
            <DropdownMenuItem as-child><RouterLink to="/profile"><UserIcon /> Profile</RouterLink></DropdownMenuItem>
            <DropdownMenuItem as-child><RouterLink to="/credentials"><KeyRoundIcon /> Credentials</RouterLink></DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem @click="logout"><LogOutIcon /> Sign out</DropdownMenuItem>
            <DropdownMenuItem @click="signOutEverywhere"><MonitorOffIcon /> Sign out everywhere</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>

    <SidebarInset class="h-svh overflow-hidden">
      <header class="relative flex h-12 shrink-0 items-center gap-2 border-b px-3">
        <SidebarTrigger />
        <Separator orientation="vertical" class="mr-1 h-4! data-[orientation=vertical]:self-center" />
        <h1 class="text-sm font-medium">{{ route.meta.title }}</h1>
        <div class="ml-auto flex items-center gap-1">
          <TimeRangePicker v-if="route.meta.timeRange" v-model="timeRange" icon />
          <ThemeToggle />
        </div>
        <div v-if="outstanding > 0" class="absolute inset-x-0 bottom-0 h-0.5 overflow-hidden">
          <div class="h-full w-1/3 animate-[progress_1.2s_ease-in-out_infinite] bg-primary" />
        </div>
      </header>
      <AppNoticeBand />
      <MovedServiceNotice :session="session" />
      <main class="min-h-0 flex-1 overflow-auto" @click="focusPageScroll">
        <RouterView />
      </main>
    </SidebarInset>
  </SidebarProvider>
</template>

<style>
@keyframes progress {
  0% { transform: translateX(-100%); }
  100% { transform: translateX(300%); }
}
</style>
