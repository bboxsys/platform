<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import { CheckIcon, ChevronsUpDownIcon } from '@lucide/vue'
import { ARCHITECTURES, findArchitecture } from '@/model'
import type { Architecture } from '@/model/types'
import AppIcon from '@/components/AppIcon.vue'
import ThemeMenu from '@/components/ThemeMenu.vue'
import { Separator } from '@/components/ui/separator'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import {
  Sidebar, SidebarContent, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader,
  SidebarInset, SidebarMenu, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarRail, SidebarTrigger,
} from '@/components/ui/sidebar'

const route = useRoute()
const router = useRouter()

const architecture = computed(() => findArchitecture(String(route.params.arch ?? '')) ?? ARCHITECTURES[0])
const current = computed(() => architecture.value?.modules.find(m => m.id === route.params.module))

// The sidebar lists the current architecture's modules under its groups.
const nav = computed(() => {
  const a = architecture.value
  if (!a) return []
  return a.groups
    .map(group => ({ group, modules: a.modules.filter(m => m.group === group) }))
    .filter(g => g.modules.length > 0)
})

function open(a: Architecture) {
  if (a.id !== architecture.value?.id) router.push(`/${a.id}`)
}
</script>

<template>
  <SidebarProvider>
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <DropdownMenu>
              <DropdownMenuTrigger as-child>
                <SidebarMenuButton
                  size="lg"
                  class="data-[state=open]:bg-sidebar-accent"
                  :tooltip="architecture?.title"
                  aria-label="Switch architecture"
                >
                  <span class="flex aspect-square size-8 items-center justify-center rounded-lg bg-primary text-primary-foreground">
                    <AppIcon v-if="architecture" :name="architecture.icon" />
                  </span>
                  <span class="grid flex-1 text-left leading-tight">
                    <span class="truncate text-sm font-semibold">{{ architecture?.title }}</span>
                    <span class="truncate text-xs text-muted-foreground">Architecture</span>
                  </span>
                  <ChevronsUpDownIcon class="ml-auto size-4 text-muted-foreground" />
                </SidebarMenuButton>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start" side="bottom" :side-offset="4" class="w-(--reka-dropdown-menu-trigger-width) min-w-60">
                <DropdownMenuLabel class="text-xs text-muted-foreground">Architectures</DropdownMenuLabel>
                <DropdownMenuItem v-for="a in ARCHITECTURES" :key="a.id" class="gap-2 p-2" @select="open(a)">
                  <span class="flex size-7 shrink-0 items-center justify-center rounded-md border">
                    <AppIcon :name="a.icon" class="size-3.5" />
                  </span>
                  <span class="grid min-w-0 flex-1 leading-tight">
                    <span class="truncate font-medium">{{ a.title }}</span>
                    <span class="truncate text-xs text-muted-foreground">{{ a.tagline }}</span>
                  </span>
                  <CheckIcon v-if="a.id === architecture?.id" class="ml-auto" />
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup v-for="g in nav" :key="g.group">
          <SidebarGroupLabel>{{ g.group }}</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem v-for="m in g.modules" :key="m.id">
                <SidebarMenuButton as-child :is-active="current?.id === m.id" :tooltip="m.title">
                  <RouterLink :to="`/${architecture?.id}/${m.id}`">
                    <AppIcon :name="m.icon" />
                    <span>{{ m.title }}</span>
                  </RouterLink>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarRail />
    </Sidebar>

    <SidebarInset class="h-svh overflow-hidden">
      <header class="flex h-12 shrink-0 items-center gap-2 border-b px-3">
        <SidebarTrigger />
        <Separator orientation="vertical" class="mr-1 h-4! data-[orientation=vertical]:self-center" />
        <h1 class="truncate text-sm font-medium" :title="current?.summary">{{ current?.title }}</h1>
        <div class="ml-auto flex items-center gap-1">
          <ThemeMenu />
        </div>
      </header>
      <main class="min-h-0 flex-1 overflow-hidden">
        <RouterView />
      </main>
    </SidebarInset>
  </SidebarProvider>
</template>
