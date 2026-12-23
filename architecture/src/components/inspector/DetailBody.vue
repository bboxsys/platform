<script setup lang="ts">
import { ArrowLeftIcon, ArrowRightIcon, ChevronRightIcon } from '@lucide/vue'
import { TONE_DOT, TONE_NOTICE } from '@bboxsys/ui'
import type { Detail, Tone } from '@/model/types'
import { ScrollArea } from '@/components/ui/scroll-area'
import LinkedText from '@/components/LinkedText.vue'
import { sourceHref } from '@/lib/sources'

// The inspector's body. Everything a diagram leaves out lives here: the
// facts, the reasons, what the item connects to and where it is defined.
// A web address anywhere in it is a link, and so is each place it is defined.
defineProps<{ detail: Detail }>()

const emit = defineEmits<{ select: [key: string] }>()

const HEADING = 'mb-2 text-[11px] font-medium uppercase tracking-wide text-muted-foreground'

const DOT: Record<Tone, string> = { good: TONE_DOT.good, warn: TONE_DOT.warn, muted: TONE_DOT.muted }
</script>

<template>
  <ScrollArea class="h-full">
    <div class="grid gap-5 px-4 pb-5 text-sm">
      <p class="leading-relaxed"><LinkedText :text="detail.summary" /></p>

      <div v-if="detail.needs" class="rounded-md border px-3 py-2 text-xs leading-relaxed" :class="TONE_NOTICE.muted">
        <div class="font-medium">{{ detail.status === 'planned' ? 'Not built' : 'Turned on by' }}</div>
        <div class="text-foreground"><LinkedText :text="detail.needs" /></div>
      </div>

      <section v-if="detail.facts?.length">
        <h3 :class="HEADING">Details</h3>
        <dl class="grid grid-cols-[minmax(0,7.5rem)_minmax(0,1fr)] gap-x-3 gap-y-2 text-xs">
          <template v-for="(f, i) in detail.facts" :key="i">
            <dt class="text-muted-foreground">{{ f.label }}</dt>
            <dd class="break-words" :class="f.mono && 'font-mono text-[11px]'"><LinkedText :text="f.value" /></dd>
          </template>
        </dl>
      </section>

      <section v-for="group in detail.items" :key="group.heading">
        <h3 :class="HEADING">{{ group.heading }}</h3>
        <ul class="grid gap-1.5 text-xs">
          <li v-for="row in group.rows" :key="row.label" class="flex gap-2">
            <span class="mt-1 inline-block size-2 shrink-0 rounded-full" :class="DOT[group.tone ?? 'muted']" />
            <span class="min-w-0">
              {{ row.label }}
              <span v-if="row.hint" class="block text-muted-foreground"><LinkedText :text="row.hint" /></span>
            </span>
          </li>
        </ul>
      </section>

      <section v-if="detail.notes?.length">
        <h3 :class="HEADING">Why</h3>
        <ul class="grid gap-1.5 text-xs leading-relaxed">
          <li v-for="n in detail.notes" :key="n" class="flex gap-2">
            <span class="mt-[7px] inline-block size-1 shrink-0 rounded-full bg-muted-foreground/60" />
            <span><LinkedText :text="n" /></span>
          </li>
        </ul>
      </section>

      <section v-if="detail.links?.length">
        <h3 :class="HEADING">Connections</h3>
        <ul class="-mx-2 grid text-xs">
          <li v-for="l in detail.links" :key="l.key + l.label">
            <button
              type="button"
              class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:outline-none"
              @click="emit('select', l.key)"
            >
              <ArrowLeftIcon v-if="l.direction === 'in'" class="size-3.5 shrink-0 text-muted-foreground" aria-label="from" />
              <ArrowRightIcon v-else-if="l.direction === 'out'" class="size-3.5 shrink-0 text-muted-foreground" aria-label="to" />
              <ChevronRightIcon v-else class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
              <span class="min-w-0 flex-1 truncate font-medium">{{ l.label }}</span>
              <span v-if="l.hint" class="max-w-[50%] shrink-0 truncate text-muted-foreground">{{ l.hint }}</span>
            </button>
          </li>
        </ul>
      </section>

      <section v-if="detail.sources?.length">
        <h3 :class="HEADING">Defined in</h3>
        <ul class="grid gap-1 font-mono text-[11px] text-muted-foreground">
          <li v-for="s in detail.sources" :key="s" class="break-all">
            <a
              v-if="sourceHref(s)"
              :href="sourceHref(s)"
              target="_blank"
              rel="noopener noreferrer"
              class="underline decoration-muted-foreground/40 underline-offset-2 hover:text-primary hover:decoration-primary"
            >{{ s }}</a>
            <template v-else>{{ s }}</template>
          </li>
        </ul>
      </section>
    </div>
  </ScrollArea>
</template>
