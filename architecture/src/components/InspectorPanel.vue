<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { Maximize2Icon, Minimize2Icon, XIcon } from '@lucide/vue'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'

// A docked, resizable inspector panel with an in-app maximize mode.
// - Drag the left edge to widen it over the view; the width is remembered
//   per view (storageKey).
// - The maximize button opens the same content in a dialog sized to the
//   browser viewport (an in-app overlay, not the browser Fullscreen API).
// The `heading` slot holds the title block; the default slot is the body and
// `footer` an optional bar under it.
const props = withDefaults(defineProps<{
  storageKey: string
  // Names the panel for assistive technology.
  label: string
  minWidth?: number
  maxWidth?: number
  defaultWidth?: number
}>(), {
  minWidth: 320,
  maxWidth: 860,
  defaultWidth: 380,
})

const emit = defineEmits<{ close: [] }>()

const STORAGE = `platform.architecture.inspector.${props.storageKey}`

function loadWidth(): number {
  try {
    const v = Number(localStorage.getItem(STORAGE))
    if (v >= props.minWidth && v <= props.maxWidth) return v
  } catch { /* storage unavailable */ }
  return props.defaultWidth
}

const width = ref(loadWidth())
const maximized = ref(false)
const dragging = ref(false)

function onPointerDown(e: PointerEvent) {
  dragging.value = true
  const startX = e.clientX
  const startW = width.value
  const move = (ev: PointerEvent) => {
    // The panel is on the right, so dragging left (negative dx) widens it.
    const next = startW - (ev.clientX - startX)
    width.value = Math.min(props.maxWidth, Math.max(props.minWidth, next))
  }
  const up = () => {
    dragging.value = false
    try { localStorage.setItem(STORAGE, String(Math.round(width.value))) } catch { /* ignore */ }
    window.removeEventListener('pointermove', move)
    window.removeEventListener('pointerup', up)
  }
  window.addEventListener('pointermove', move)
  window.addEventListener('pointerup', up)
}

onBeforeUnmount(() => { dragging.value = false })
</script>

<template>
  <!-- Docked: resizable aside. Hidden while maximized so the slots render once. -->
  <aside
    v-show="!maximized"
    class="relative flex shrink-0 flex-col border-l bg-background"
    :style="{ width: width + 'px' }"
    :aria-label="label"
  >
    <div
      class="absolute inset-y-0 left-0 z-10 w-1.5 -translate-x-1/2 cursor-col-resize"
      :class="dragging ? 'bg-primary/40' : 'hover:bg-primary/20'"
      title="Drag to resize"
      @pointerdown.prevent="onPointerDown"
    />

    <div class="flex items-start justify-between gap-2 px-4 pt-4 pb-3">
      <div class="min-w-0 flex-1"><slot v-if="!maximized" name="heading" /></div>
      <div class="flex shrink-0 items-center gap-0.5">
        <Button variant="ghost" size="icon-sm" title="Maximize" @click="maximized = true"><Maximize2Icon /></Button>
        <Button variant="ghost" size="icon-sm" title="Close" @click="emit('close')"><XIcon /></Button>
      </div>
    </div>

    <div class="flex min-h-0 flex-1 flex-col">
      <slot v-if="!maximized" />
    </div>
    <div v-if="$slots.footer && !maximized" class="border-t">
      <slot name="footer" />
    </div>
  </aside>

  <!-- Maximized: the same content in a viewport-sized in-app dialog. -->
  <Dialog :open="maximized" @update:open="v => (maximized = v)">
    <DialogContent
      class="flex h-[92vh] w-[96vw] max-w-none flex-col gap-0 p-0 sm:max-w-none"
      :show-close-button="false"
    >
      <DialogTitle class="sr-only">{{ label }}</DialogTitle>
      <DialogDescription class="sr-only">Details of the selected item</DialogDescription>
      <div class="flex items-start justify-between gap-2 border-b px-4 py-3">
        <div class="min-w-0 flex-1"><slot v-if="maximized" name="heading" /></div>
        <Button variant="ghost" size="icon-sm" title="Restore" @click="maximized = false"><Minimize2Icon /></Button>
      </div>
      <div class="flex min-h-0 flex-1 flex-col">
        <slot v-if="maximized" />
      </div>
      <div v-if="$slots.footer && maximized" class="border-t">
        <slot name="footer" />
      </div>
    </DialogContent>
  </Dialog>
</template>
