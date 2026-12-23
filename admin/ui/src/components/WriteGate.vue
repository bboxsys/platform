<script setup lang="ts">
import { computed, onMounted, onUpdated, ref, useId } from 'vue'
import { refusal, type Need } from '@/lib/access'
import { useSessionStore } from '@/stores/session'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

// Around the buttons and menu items the server may refuse to the caller.
// needs is what their route asks for: a write is refused to a viewer (403
// "read only", the default), an administrator's route to everyone else (403
// "forbidden"). What every signed-in user may do (its own sign-in and
// profile, the assistant's conversation) is not wrapped.
//
// A refused control stays in the tab order, so that the reason is found with
// the keyboard and read by a screen reader: it is aria-disabled and described
// by the reason, never natively disabled, and nothing it is asked to do gets
// past this element. The reason is a tooltip on hover, on focus and on a
// press. A control's own state (:disabled="busy") is the control's.
defineOptions({ inheritAttrs: false })
const props = withDefaults(defineProps<{
  needs?: Need
  // Why not, for a reason other than who the caller is: something the server
  // does not do. The caller's own refusal comes first.
  unavailable?: string
}>(), { needs: 'write', unavailable: '' })
const session = useSessionStore()
const reason = computed(() => refusal(session, props.needs) || props.unavailable)

const id = useId()
const root = ref<HTMLElement | null>(null)
const shown = ref(false)
// In a menu the tooltip stands beside it, not over the item above.
const inMenu = ref(false)

// The attributes are set on the elements themselves: a menu item takes its
// aria-disabled from its own disabled prop alone, which also takes it out of
// the arrow keys' reach.
function mark() {
  for (const el of root.value?.querySelectorAll('button, [role="menuitem"]') ?? []) {
    if (reason.value) {
      el.setAttribute('aria-disabled', 'true')
      el.setAttribute('aria-describedby', id)
    } else if (el.getAttribute('aria-describedby') === id) {
      el.removeAttribute('aria-disabled')
      el.removeAttribute('aria-describedby')
    }
  }
  if (!reason.value) shown.value = false
}
onMounted(() => {
  inMenu.value = !!root.value?.closest('[role="menu"]')
  mark()
})
onUpdated(mark)

// Enter and Space arrive as a click too, and so does Enter in a field of the
// form whose submit button this is.
function hold(e: Event) {
  if (!reason.value) return
  e.preventDefault()
  e.stopPropagation()
  shown.value = true
}

// A press on the control itself does not take the reason away.
function stay(e: Event) {
  if (root.value?.contains(e.target as Node)) e.preventDefault()
}

function show(on: boolean) {
  shown.value = on && !!reason.value
}
</script>

<template>
  <span
    ref="root"
    v-bind="$attrs"
    class="inline-flex"
    :class="reason ? '[&_[aria-disabled=true]]:cursor-not-allowed [&_[aria-disabled=true]]:opacity-50' : ''"
    :data-refused="reason ? '' : undefined"
    @click.capture="hold"
    @mouseenter="show(true)"
    @mouseleave="show(false)"
    @focusin="show(true)"
    @focusout="show(false)"
  >
    <slot />
    <TooltipProvider v-if="reason">
      <Tooltip v-model:open="shown">
        <TooltipTrigger as-child :reference="root ?? undefined"><span :id="id" hidden>{{ reason }}</span></TooltipTrigger>
        <TooltipContent :side="inMenu ? 'left' : 'top'" @pointer-down-outside="stay">{{ reason }}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  </span>
</template>
