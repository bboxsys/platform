<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { onKeyStroke, useMediaQuery } from '@vueuse/core'
import { ArrowUpRightIcon, InfoIcon, Rows3Icon, ShapesIcon } from '@lucide/vue'
import { DataTable, PageTabs, type Column } from '@bboxsys/ui'
import {
  detailFor, element, findArchitecture, graphSelection, modulePath, stepCount, stepLabel, stepTitle, tableFor, type TableRow,
} from '@/model'
import type { GraphArtifact, Kind, Status } from '@/model/types'
import { KIND_LABEL, STATUS_LABEL } from '@/lib/kinds'
import GraphCanvas, { type CanvasEdge, type CanvasNode } from '@/components/graph/GraphCanvas.vue'
import GraphLegend from '@/components/graph/GraphLegend.vue'
import FlowStepper from '@/components/graph/FlowStepper.vue'
import SequenceDiagram from '@/components/sequence/SequenceDiagram.vue'
import ReferenceTable from '@/components/ReferenceTable.vue'
import MatrixChart from '@/components/charts/MatrixChart.vue'
import BarsChart from '@/components/charts/BarsChart.vue'
import InspectorPanel from '@/components/InspectorPanel.vue'
import DetailHeading from '@/components/inspector/DetailHeading.vue'
import DetailBody from '@/components/inspector/DetailBody.vue'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '@/components/ui/sheet'

// One module: a tab per artifact, the artifact filling the page, and the
// inspector beside it for whatever is selected. The selection lives in the
// URL (`?sel=`), so a view of one component can be linked to.
const route = useRoute()
const router = useRouter()

const architecture = computed(() => findArchitecture(String(route.params.arch)))
const mod = computed(() => architecture.value?.modules.find(m => m.id === route.params.module))
const artifact = computed(() => {
  const m = mod.value
  if (!m) return undefined
  return m.artifacts.find(a => a.id === route.params.artifact) ?? m.artifacts[0]
})

const selected = computed(() => (typeof route.query.sel === 'string' ? route.query.sel : null))
// A reference view is a table already.
const hasTableForm = computed(() => artifact.value?.type !== 'reference')
const asTable = computed(() => hasTableForm.value && route.query.view === 'table')

const detail = computed(() => {
  const arch = architecture.value
  const m = mod.value
  const a = artifact.value
  return arch && m && a && selected.value ? detailFor(arch, m, a, selected.value) : null
})

const tabs = computed(() => (mod.value?.artifacts ?? []).map(a => ({ label: a.title, value: a.id })))

const tab = computed({
  get: () => artifact.value?.id ?? '',
  set: id => { router.push({ name: 'module', params: { arch: architecture.value?.id, module: mod.value?.id, artifact: id } }) },
})

function select(key: string | null) {
  router.replace({ query: { ...route.query, sel: key ?? undefined } })
}

function toggleTable() {
  router.replace({ query: { ...route.query, view: asTable.value ? undefined : 'table' } })
}

// --- diagram -----------------------------------------------------------

const graph = computed<GraphArtifact | null>(() => (artifact.value?.type === 'graph' ? artifact.value : null))

const canvasNodes = computed<CanvasNode[]>(() => {
  const g = graph.value
  if (!g) return []
  const build = (id: string, parent: string | undefined, zone: boolean): CanvasNode => {
    const e = element(id)
    const status: Status = e.status ?? 'on'
    return {
      id,
      name: e.name,
      kind: e.kind,
      icon: e.icon,
      status,
      parent,
      zone,
      tip: {
        title: e.name,
        meta: zone || status === 'on' ? KIND_LABEL[e.kind] : `${KIND_LABEL[e.kind]} · ${STATUS_LABEL[status]}`,
        text: e.summary,
      },
    }
  }
  return [
    ...(g.zones ?? []).map(z => build(z.id, z.zone, true)),
    ...g.nodes.map(n => build(n.id, n.zone, false)),
  ]
})

const canvasEdges = computed<CanvasEdge[]>(() => {
  const g = graph.value
  if (!g) return []
  return g.relations.map(r => ({
    id: r.id,
    from: r.from,
    to: r.to,
    label: r.label,
    status: r.status ?? 'on',
    step: stepLabel(g, r.id),
    flip: r.flip,
    tip: { title: `${element(r.from).name} to ${element(r.to).name}`, meta: r.label, text: r.summary },
  }))
})

const legendKinds = computed(() => [...new Set(canvasNodes.value.filter(n => !n.zone).map(n => n.kind))])
const hasOptional = computed(() => canvasNodes.value.some(n => !n.zone && n.status === 'optional'))
const hasPlanned = computed(() => canvasNodes.value.some(n => n.status === 'planned'))
const focusKind = ref<Kind | null>(null)

// Steps: a flow's, or a sequence's messages.
const steps = computed(() => (artifact.value ? stepCount(artifact.value) : 0))
const stepIndex = computed(() => (selected.value?.startsWith('s:') ? Number(selected.value.slice(2)) : null))
const stepName = computed(() => (stepIndex.value === null || !artifact.value ? null : stepTitle(artifact.value, stepIndex.value)))

function goStep(index: number) {
  select(`s:${index}`)
}

function openElement(id: string) {
  const path = modulePath(element(id))
  if (path && path !== `/${architecture.value?.id}/${mod.value?.id}`) router.push(path)
}

onKeyStroke('Escape', () => { if (selected.value) select(null) })
onKeyStroke(['ArrowRight', 'ArrowLeft'], e => {
  if (!steps.value || asTable.value) return
  if ((e.target as HTMLElement | null)?.closest('input, textarea, [role=tablist]')) return
  const from = stepIndex.value ?? (e.key === 'ArrowRight' ? -1 : steps.value)
  select(`s:${Math.min(steps.value - 1, Math.max(0, from + (e.key === 'ArrowRight' ? 1 : -1)))}`)
})

// --- table view --------------------------------------------------------

const rows = computed(() => (artifact.value ? tableFor(artifact.value) : []))
// The URL column appears only where something in the view has one.
const columns = computed<Column<TableRow>[]>(() => [
  { key: 'name', label: 'Name', sortable: true },
  { key: 'type', label: 'Type', sortable: true },
  { key: 'state', label: 'State', sortable: true },
  ...(rows.value.some(r => r.url) ? [{ key: 'url', label: 'URL', value: (r: TableRow) => r.url ?? '' }] : []),
])

const isDesktop = useMediaQuery('(min-width: 1024px)')
</script>

<template>
  <div v-if="mod && artifact" class="flex h-full min-h-0">
    <div class="flex min-w-0 flex-1 flex-col">
      <PageTabs v-model="tab" :tabs="tabs" :label="`${mod.title} views`" class="px-4">
        <template #actions>
          <Button
            v-if="hasTableForm"
            variant="ghost"
            size="icon-sm"
            :title="asTable ? 'Show the visual' : 'Show as a table'"
            :aria-pressed="asTable"
            @click="toggleTable"
          >
            <ShapesIcon v-if="asTable" />
            <Rows3Icon v-else />
          </Button>
          <Button variant="ghost" size="icon-sm" title="About this view" @click="select('about')"><InfoIcon /></Button>
        </template>
      </PageTabs>

      <div class="relative min-h-0 flex-1">
        <div v-if="asTable" class="h-full max-w-5xl overflow-auto px-6 py-4">
          <DataTable
            :columns="columns"
            :rows="rows"
            :row-key="r => r.key"
            :row-class="r => (r.key === selected ? 'bg-accent' : '')"
            clickable
            @row-click="r => select(r.key)"
          >
            <template #cell-name="{ row }"><span class="font-medium" :title="row.summary">{{ row.name }}</span></template>
            <template #cell-url="{ row }">
              <a
                v-if="row.url"
                :href="row.url"
                target="_blank"
                rel="noopener noreferrer"
                class="font-mono text-xs text-primary underline decoration-primary/40 underline-offset-2 hover:decoration-primary"
                @click.stop
              >{{ row.url }}</a>
            </template>
          </DataTable>
        </div>

        <template v-else-if="graph">
          <GraphCanvas
            :key="`${architecture?.id}/${mod.id}/${graph.id}`"
            :nodes="canvasNodes"
            :edges="canvasEdges"
            :selected="graphSelection(graph, selected)"
            :direction="graph.direction"
            :layout="graph.layout"
            :focus-kind="focusKind"
            @select="select"
            @open="openElement"
          />
          <GraphLegend
            class="absolute bottom-3 left-3 z-10 max-w-[calc(100%-11rem)]"
            :kinds="legendKinds"
            :optional="hasOptional"
            :planned="hasPlanned"
            @focus="k => (focusKind = k)"
          />
          <FlowStepper
            v-if="steps"
            class="absolute top-3 left-1/2 z-10 -translate-x-1/2"
            :count="steps"
            :current="stepIndex"
            :title="stepName"
            @go="goStep"
          />
        </template>

        <template v-else-if="artifact.type === 'sequence'">
          <SequenceDiagram
            :key="`${architecture?.id}/${mod.id}/${artifact.id}`"
            :artifact="artifact"
            :selected="selected"
            @select="select"
          />
          <FlowStepper
            class="absolute right-3 bottom-3 z-10"
            :count="steps"
            :current="stepIndex"
            :title="null"
            @go="goStep"
          />
        </template>

        <ReferenceTable
          v-else-if="artifact.type === 'reference'"
          :key="`${architecture?.id}/${mod.id}/${artifact.id}`"
          :artifact="artifact"
          :selected="selected"
          @select="select"
        />

        <MatrixChart
          v-else-if="artifact.type === 'matrix'"
          :key="`${architecture?.id}/${mod.id}/${artifact.id}`"
          :artifact="artifact"
          :selected="selected"
          @select="select"
        />

        <BarsChart
          v-else-if="artifact.type === 'bars'"
          :key="`${architecture?.id}/${mod.id}/${artifact.id}`"
          :artifact="artifact"
          :selected="selected"
          @select="select"
        />
      </div>
    </div>

    <InspectorPanel
      v-if="isDesktop && detail"
      :storage-key="'module'"
      :label="`Inspector: ${detail.title}`"
      @close="select(null)"
    >
      <template #heading><DetailHeading :detail="detail" /></template>
      <DetailBody :detail="detail" @select="select" />
      <template v-if="detail.open" #footer>
        <div class="flex justify-end p-3">
          <Button size="sm" variant="outline" as-child>
            <RouterLink :to="detail.open.to">{{ detail.open.label }} <ArrowUpRightIcon /></RouterLink>
          </Button>
        </div>
      </template>
    </InspectorPanel>

    <Sheet v-if="!isDesktop" :open="!!detail" @update:open="v => !v && select(null)">
      <!-- Focus stays where it was: moving it into the sheet would land on the
           scroll area and draw its focus ring around the whole body. -->
      <SheetContent side="right" class="flex w-full flex-col gap-0 p-0 sm:max-w-md" @open-auto-focus.prevent>
        <template v-if="detail">
          <SheetTitle class="sr-only">{{ detail.title }}</SheetTitle>
          <SheetDescription class="sr-only">{{ detail.eyebrow }}</SheetDescription>
          <div class="px-4 pt-4 pr-12 pb-3"><DetailHeading :detail="detail" /></div>
          <div class="min-h-0 flex-1"><DetailBody :detail="detail" @select="select" /></div>
          <div v-if="detail.open" class="flex justify-end border-t p-3">
            <Button size="sm" variant="outline" as-child>
              <RouterLink :to="detail.open.to">{{ detail.open.label }} <ArrowUpRightIcon /></RouterLink>
            </Button>
          </div>
        </template>
      </SheetContent>
    </Sheet>
  </div>
</template>
