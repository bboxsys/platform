<script setup lang="ts">
import { CheckIcon, MonitorIcon, MoonIcon, SunIcon } from '@lucide/vue'
import { useTheme, type ThemeMode } from '@bboxsys/ui'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'

// The appearance follows the system until the reader picks light or dark;
// the pick is remembered in this browser (the kit's useTheme stores it), and
// "System" hands the choice back.
const { mode, isDark } = useTheme()

const OPTIONS: { value: ThemeMode; label: string; icon: typeof SunIcon }[] = [
  { value: 'system', label: 'System', icon: MonitorIcon },
  { value: 'light', label: 'Light', icon: SunIcon },
  { value: 'dark', label: 'Dark', icon: MoonIcon },
]
</script>

<template>
  <DropdownMenu>
    <DropdownMenuTrigger as-child>
      <Button variant="ghost" size="icon-sm" aria-label="Appearance" title="Appearance">
        <MoonIcon v-if="isDark" />
        <SunIcon v-else />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" class="min-w-36">
      <DropdownMenuItem v-for="o in OPTIONS" :key="o.value" @select="mode = o.value">
        <component :is="o.icon" />
        {{ o.label }}
        <CheckIcon v-if="mode === o.value" class="ml-auto" />
      </DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
</template>
