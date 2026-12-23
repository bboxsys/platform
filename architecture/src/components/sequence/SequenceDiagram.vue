<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useElementSize } from '@vueuse/core'
import { element } from '@/model'
import type { Message, SequenceArtifact } from '@/model/types'
import { KIND_LABEL, KIND_TILE } from '@/lib/kinds'
import AppIcon from '@/components/AppIcon.vue'

// A sequence diagram: participants as columns, each with a lifeline, and the
// messages as rows in the order they happen. A message shows its number and
// a few words; hovering shows its sentence, and clicking selects it for the
// inspector, as a step that the stepper and the arrow keys walk through.
// It is drawn as SVG in the page, so every color is a token and both themes
// follow the stylesheet.
const props = defineProps<{
  artifact: SequenceArtifact
  // `s:<message index>` or `e:<participant>`.
  selected: string | null
}>()

const emit = defineEmits<{ select: [key: string | null] }>()

const COL_MIN = 132
const COL_MAX = 216
const ROW = 46
const ROW_SELF = 56
// Room a frame takes above its first message (its tag) and under its last.
const FRAME_HEAD = 24
const FRAME_FOOT = 10
const TOP = 12
const BOTTOM = 72
const BADGE = 9
const ARROW = 7

const scroller = ref<HTMLElement | null>(null)
const { width } = useElementSize(scroller)

const count = computed(() => props.artifact.participants.length)

const col = computed(() => {
  const available = Math.floor(((width.value || 960) - 24) / Math.max(1, count.value))
  return Math.max(COL_MIN, Math.min(COL_MAX, available))
})
const total = computed(() => col.value * count.value)

const participants = computed(() => props.artifact.participants.map((id, i) => {
  const e = element(id)
  return { id, e, x: col.value * i + col.value / 2 }
}))

const columnOf = computed(() => new Map(props.artifact.participants.map((id, i) => [id, i])))
const x = (id: string) => (columnOf.value.get(id) ?? 0) * col.value + col.value / 2

const selectedStep = computed(() => (props.selected?.startsWith('s:') ? Number(props.selected.slice(2)) : null))
const selectedWho = computed(() => (props.selected?.startsWith('e:') ? props.selected.slice(2) : null))

interface Row {
  index: number
  m: Message
  top: number
  height: number
  // The y of the arrow.
  y: number
  x1: number
  x2: number
  own: boolean
  // An own-work loop opens to the left on the last column, so its label
  // stays inside the diagram.
  left: boolean
}

// Rows are laid out top to bottom; a frame adds room above its first
// message and below its last.
const layout = computed(() => {
  const frames = props.artifact.frames ?? []
  const rows: Row[] = []
  let y = TOP
  props.artifact.messages.forEach((m, index) => {
    y += frames.filter(f => f.from === index).length * FRAME_HEAD
    const own = m.from === m.to
    const height = own ? ROW_SELF : ROW
    rows.push({
      index, m, top: y, height,
      y: y + (own ? 24 : 30),
      x1: x(m.from), x2: x(m.to), own,
      left: own && count.value > 1 && columnOf.value.get(m.from) === count.value - 1,
    })
    y += height
    y += frames.filter(f => f.to === index).length * FRAME_FOOT
  })
  return { rows, height: y + BOTTOM }
})

// A frame covers the columns its messages touch, and sits inside any frame
// that holds it.
const frames = computed(() => (props.artifact.frames ?? []).map((f, i, all) => {
  const inside = layout.value.rows.slice(f.from, f.to + 1)
  const first = inside[0]
  const last = inside[inside.length - 1]
  if (!first || !last) return null
  const xs = inside.flatMap(r => [r.x1, r.x2])
  const depth = all.filter(o => o !== f && o.from <= f.from && o.to >= f.to).length
  const pad = col.value / 2 - 8 - depth * 6
  const left = Math.max(4, Math.min(...xs) - pad)
  const right = Math.min(total.value - 4, Math.max(...xs) + pad)
  // Frames that open on the same message stack their tags.
  const above = all.filter((o, j) => o.from === f.from && (o.to > f.to || (o.to === f.to && j < i))).length
  const opening = all.filter(o => o.from === f.from).length
  // Frames that close on the same message nest: the inner ones end first.
  const within = all.filter((o, j) => o.to === f.to && (o.from > f.from || (o.from === f.from && j > i))).length
  const top = first.top - (opening - above) * FRAME_HEAD + 4
  const bottom = last.top + last.height + within * FRAME_FOOT + FRAME_FOOT - 4
  return { key: `${f.tag}-${f.from}-${f.to}`, f, x: left, y: top, w: right - left, h: bottom - top }
}).filter(f => f !== null))

function dimmed(r: Row): boolean {
  const who = selectedWho.value
  return who !== null && r.m.from !== who && r.m.to !== who
}

// The arrow's line, short of the sender's badge and of the arrowhead's tip.
function line(r: Row): string {
  const dir = r.x2 > r.x1 ? 1 : -1
  return `M${r.x1 + dir * BADGE} ${r.y}H${r.x2 - dir}`
}

function head(r: Row): string {
  const dir = r.x2 > r.x1 ? 1 : -1
  const tip = r.x2 - dir
  return `M${tip - dir * ARROW} ${r.y - 4}L${tip} ${r.y}L${tip - dir * ARROW} ${r.y + 4}`
}

// Own work: out from the lifeline, down, and back to it.
function loop(r: Row): string {
  const dir = r.left ? -1 : 1
  const out = r.x1 + dir * 30
  return `M${r.x1 + dir * BADGE} ${r.y}H${out - dir * 6}Q${out} ${r.y} ${out} ${r.y + 6}V${r.y + 12}Q${out} ${r.y + 18} ${out - dir * 6} ${r.y + 18}H${r.x1 + dir}`
}

function loopHead(r: Row): string {
  const dir = r.left ? -1 : 1
  const tip = r.x1 + dir
  return `M${tip + dir * ARROW} ${r.y + 14}L${tip} ${r.y + 18}L${tip + dir * ARROW} ${r.y + 22}`
}

function tip(r: Row): string {
  const who = r.own ? element(r.m.from).name : `${element(r.m.from).name} to ${element(r.m.to).name}`
  return `${r.index + 1}. ${who}\n${r.m.summary}`
}

// The selected step is kept in view as the reader steps through.
watch(selectedStep, async index => {
  await nextTick()
  const box = scroller.value
  const r = index === null ? undefined : layout.value.rows[index]
  if (!box || !r) return
  const header = 76
  const top = r.top + header
  if (top < box.scrollTop + header + 8 || top + r.height > box.scrollTop + box.clientHeight - BOTTOM) {
    box.scrollTo({ top: Math.max(0, top - box.clientHeight / 2), behavior: 'smooth' })
  }
})

const hasReply = computed(() => props.artifact.messages.some(m => m.kind === 'reply'))
const hasAsync = computed(() => props.artifact.messages.some(m => m.kind === 'async'))
</script>

<template>
  <div class="relative size-full min-h-0">
    <div ref="scroller" class="size-full overflow-auto" @click.self="emit('select', null)">
      <div class="mx-auto" :style="{ width: total + 'px' }">
        <!-- The participants, kept in view while the messages scroll. -->
        <div class="sticky top-0 z-10 flex border-b bg-background/95 backdrop-blur">
          <button
            v-for="p in participants"
            :key="p.id"
            type="button"
            class="flex flex-col items-center gap-1.5 px-1 pt-3 pb-2 text-center focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:outline-none"
            :class="selectedWho === p.id ? 'bg-accent' : 'hover:bg-accent/60'"
            :style="{ width: col + 'px' }"
            :title="`${KIND_LABEL[p.e.kind]}\n${p.e.summary}`"
            @click="emit('select', `e:${p.id}`)"
          >
            <span
              class="flex size-8 items-center justify-center rounded-lg border"
              :class="[KIND_TILE[p.e.kind], selectedWho === p.id && 'ring-2 ring-primary']"
            >
              <AppIcon :name="p.e.icon" />
            </span>
            <span class="line-clamp-2 text-[11px] leading-tight font-medium">{{ p.e.name }}</span>
          </button>
        </div>

        <svg
          :width="total"
          :height="layout.height"
          :viewBox="`0 0 ${total} ${layout.height}`"
          class="block font-sans"
          role="list"
          :aria-label="`${artifact.title}: ${artifact.messages.length} steps`"
        >
          <!-- Frames sit under the lifelines. -->
          <g v-for="f in frames" :key="f.key">
            <rect :x="f.x" :y="f.y" :width="f.w" :height="f.h" rx="6" class="fill-graph-zone stroke-graph-zone-border" />
            <text :x="f.x + 8" :y="f.y + 13" class="text-[10px]">
              <tspan class="fill-foreground font-semibold uppercase">{{ f.f.tag }}</tspan>
              <tspan dx="6" class="fill-muted-foreground">{{ f.f.title }}</tspan>
            </text>
          </g>

          <line
            v-for="p in participants"
            :key="p.id"
            :x1="p.x" :x2="p.x" y1="0" :y2="layout.height"
            class="stroke-graph-line"
            :class="selectedWho === p.id && 'stroke-primary'"
            stroke-width="1"
            stroke-dasharray="3 4"
          />

          <g
            v-for="r in layout.rows"
            :key="r.index"
            role="listitem"
            class="group cursor-pointer"
            :class="dimmed(r) && 'opacity-30'"
            @click="emit('select', `s:${r.index}`)"
          >
            <title>{{ tip(r) }}</title>
            <rect
              x="0" :y="r.top + 3" :width="total" :height="r.height - 6" rx="6"
              :class="selectedStep === r.index ? 'fill-primary/10' : 'fill-transparent group-hover:fill-accent/70'"
            />

            <template v-if="r.own">
              <path
                :d="loop(r)" fill="none" stroke-width="1.5"
                :class="selectedStep === r.index ? 'stroke-primary' : 'stroke-graph-line group-hover:stroke-foreground'"
              />
              <path
                :d="loopHead(r)" fill="none" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"
                :class="selectedStep === r.index ? 'stroke-primary' : 'stroke-graph-line group-hover:stroke-foreground'"
              />
              <text
                :x="r.x1 + (r.left ? -40 : 40)" :y="r.y + 13"
                :text-anchor="r.left ? 'end' : 'start'"
                class="halo text-[11px] font-medium"
                :class="selectedStep === r.index ? 'fill-primary' : 'fill-foreground'"
              >{{ r.m.label }}</text>
            </template>

            <template v-else>
              <path
                :d="line(r)" fill="none" stroke-width="1.5"
                :stroke-dasharray="r.m.kind === 'reply' ? '5 4' : undefined"
                :class="selectedStep === r.index ? 'stroke-primary' : 'stroke-graph-line group-hover:stroke-foreground'"
              />
              <path
                :d="head(r) + ((r.m.kind ?? 'call') === 'call' ? 'Z' : '')"
                stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"
                :class="[
                  selectedStep === r.index ? 'stroke-primary' : 'stroke-graph-line group-hover:stroke-foreground',
                  (r.m.kind ?? 'call') !== 'call'
                    ? 'fill-none'
                    : selectedStep === r.index ? 'fill-primary' : 'fill-graph-line group-hover:fill-foreground',
                ]"
              />
              <text
                :x="(r.x1 + r.x2) / 2" :y="r.y - 8" text-anchor="middle"
                class="halo text-[11px] font-medium"
                :class="selectedStep === r.index ? 'fill-primary' : 'fill-foreground'"
              >{{ r.m.label }}</text>
            </template>

            <!-- The step's number, on the sender's lifeline. -->
            <circle
              :cx="r.x1" :cy="r.y" :r="BADGE" stroke-width="1.25"
              :class="selectedStep === r.index ? 'fill-primary stroke-primary' : 'fill-card stroke-graph-line'"
            />
            <text
              :x="r.x1" :y="r.y + 3.5" text-anchor="middle"
              class="text-[10px] font-semibold tabular-nums"
              :class="selectedStep === r.index ? 'fill-primary-foreground' : 'fill-muted-foreground'"
            >{{ r.index + 1 }}</text>
          </g>
        </svg>
      </div>
    </div>

    <ul
      class="pointer-events-none absolute bottom-3 left-3 z-10 flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-md border bg-card/90 px-3 py-2 text-[11px] text-muted-foreground backdrop-blur"
      aria-label="Legend"
    >
      <li class="flex items-center gap-1.5">
        <svg width="26" height="8" aria-hidden="true"><path d="M0 4H20" class="stroke-graph-line" stroke-width="1.5" /><path d="M19 0.5L26 4L19 7.5Z" class="fill-graph-line" /></svg>
        Request
      </li>
      <li v-if="hasReply" class="flex items-center gap-1.5">
        <svg width="26" height="8" aria-hidden="true"><path d="M0 4H25" class="stroke-graph-line" stroke-width="1.5" stroke-dasharray="4 3" /><path d="M19 0.5L25.5 4L19 7.5" fill="none" class="stroke-graph-line" stroke-width="1.5" /></svg>
        Answer
      </li>
      <li v-if="hasAsync" class="flex items-center gap-1.5">
        <svg width="26" height="8" aria-hidden="true"><path d="M0 4H25" class="stroke-graph-line" stroke-width="1.5" /><path d="M19 0.5L25.5 4L19 7.5" fill="none" class="stroke-graph-line" stroke-width="1.5" /></svg>
        Sent without waiting
      </li>
    </ul>
  </div>
</template>

<style scoped>
/* A label crosses lifelines: a halo in the page's color keeps it readable. */
.halo {
  paint-order: stroke;
  stroke: var(--background);
  stroke-width: 4px;
  stroke-linejoin: round;
}
</style>
