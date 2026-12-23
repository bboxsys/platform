<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useEventListener, useResizeObserver } from '@vueuse/core'
import { MaximizeIcon, MinusIcon, PlusIcon } from '@lucide/vue'
import type { CollectionReturnValue, Core, ElementDefinition, EventObject, NodeSingular, StylesheetJson } from 'cytoscape'
import { palette, themeEpoch, token } from '@bboxsys/ui'
import { cytoscape } from '@/lib/cytoscape'
import { iconMarkup, type IconName } from '@/lib/icons'
import { KIND_TOKEN } from '@/lib/kinds'
import type { Kind, Status } from '@/model/types'
import { Button } from '@/components/ui/button'

// A cytoscape diagram of one view: tile nodes with an icon and a name, zones
// as boxes around them, and edges that show their label only while
// highlighted. Hovering shows a tooltip; clicking selects, and the selection
// is what the inspector shows. The component holds no selection of its own.
export interface CanvasTip {
  title: string
  meta: string
  text: string
}

export interface CanvasNode {
  id: string
  name: string
  kind: Kind
  icon: IconName
  status: Status
  parent?: string
  zone: boolean
  tip: CanvasTip
}

export interface CanvasEdge {
  id: string
  from: string
  to: string
  label: string
  status: Status
  // The numbers of the flow steps that travel this edge, for example "2, 5".
  step?: string
  // Placed against the flow; see Relation.flip.
  flip?: boolean
  tip: CanvasTip
}

const props = defineProps<{
  nodes: CanvasNode[]
  edges: CanvasEdge[]
  // `e:<node id>` or `r:<edge id>`.
  selected: string | null
  direction?: 'RIGHT' | 'DOWN'
  // `flow` (default) or `map`; see GraphArtifact.layout.
  layout?: 'flow' | 'map'
  // Dim every node that is not of this kind (the legend's hover).
  focusKind?: Kind | null
}>()

const emit = defineEmits<{
  select: [key: string | null]
  open: [id: string]
}>()

const FONT = "'Geist Variable', system-ui, sans-serif"
const TILE = 44
// Room around the diagram when it is fitted: enough to clear the legend and
// the controls that float over the canvas.
const FIT_PADDING = 56
// A small diagram is not blown up to fill the canvas.
const FIT_MAX_ZOOM = 1.15
// Below this zoom the labels are too small to read, so a selection is
// brought closer instead of being shown in the whole diagram.
const READABLE_ZOOM = 0.6

const el = ref<HTMLElement | null>(null)
const cy = shallowRef<Core | null>(null)
const hovered = ref<string | null>(null)
const tip = ref<(CanvasTip & { x: number; y: number }) | null>(null)
// Once the reader pans or zooms, a resize keeps their view instead of refitting.
let moved = false
// The diagram is shown once its layout is done. ELK works asynchronously,
// and a canvas drawn before it answers shows its nodes somewhere else for a
// moment: a flicker at every change of view.
const drawn = ref(false)
// The number of the layout last started: an older one that stops later
// neither frames nor shows the diagram.
let latest = 0
// How long the first layout waits for the web font the labels are measured
// with, before it goes on without it.
const FONT_WAIT_MS = 400

const nodeKey = (id: string) => `e:${id}`
const edgeKey = (id: string) => `r:${id}`

// The node's face: its icon in the kind's color, and a ring when it is off
// until configured. One SVG, so the canvas draws it as a single background
// image.
function face(n: CanvasNode): string {
  const p = palette.value
  const stroke = n.status === 'planned' ? p.muted : token(KIND_TOKEN[n.kind])
  const dot = n.status === 'optional'
    ? `<circle cx="37.5" cy="6.5" r="4" fill="${p.card}" stroke="${p.muted}" stroke-width="1.75"/>`
    : ''
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${TILE}" height="${TILE}" viewBox="0 0 ${TILE} ${TILE}">`
    + `<g transform="translate(11 11) scale(0.9167)" fill="none" stroke="${stroke}" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">${iconMarkup(n.icon)}</g>`
    + `${dot}</svg>`
  return `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`
}

function nodeColor(n: CanvasNode): string {
  return n.status === 'planned' ? palette.value.muted : token(KIND_TOKEN[n.kind])
}

function depth(n: CanvasNode): number {
  let d = 0
  let parent = n.parent
  while (parent) {
    d++
    parent = props.nodes.find(x => x.id === parent)?.parent
  }
  return d
}

function elements(): ElementDefinition[] {
  const nodes = props.nodes.map<ElementDefinition>(n => ({
    group: 'nodes',
    data: {
      id: n.id,
      parent: n.parent,
      name: n.name,
      kind: n.kind,
      color: n.zone ? undefined : nodeColor(n),
      face: n.zone ? undefined : face(n),
      depth: depth(n),
    },
    classes: [n.zone ? 'zone' : 'leaf', n.kind, n.status].join(' '),
  }))
  const edges = props.edges.map<ElementDefinition>(e => ({
    group: 'edges',
    // A flipped edge is handed to the layout backwards and wears its arrow
    // on the source end, so it still points the way the model says.
    data: {
      id: edgeKey(e.id),
      source: e.flip ? e.to : e.from,
      target: e.flip ? e.from : e.to,
      label: e.label,
      step: e.step,
    },
    classes: [e.status, e.step ? 'stepped' : 'plain', e.flip ? 'flip' : ''].join(' '),
  }))
  return [...nodes, ...edges]
}

function stylesheet(): StylesheetJson {
  const p = palette.value
  const line = token('--graph-line')
  const zone = token('--graph-zone')
  const zoneBorder = token('--graph-zone-border')
  return [
    {
      selector: 'node.leaf',
      style: {
        shape: 'round-rectangle',
        width: TILE,
        height: TILE,
        'background-color': p.card,
        'border-width': 1.5,
        'border-color': 'data(color)',
        'background-image': 'data(face)',
        'background-fit': 'contain',
        'background-clip': 'none',
        'background-image-containment': 'over',
        label: 'data(name)',
        'font-family': FONT,
        'font-size': 11,
        'font-weight': 500,
        color: p.ink,
        'text-valign': 'bottom',
        'text-halign': 'center',
        'text-margin-y': 6,
        'text-wrap': 'wrap',
        'text-max-width': '96px',
        'line-height': 1.15,
        'text-background-color': p.card,
        'text-background-opacity': 0.8,
        'text-background-padding': '2px',
        'text-background-shape': 'round-rectangle',
        'z-index': 5,
      },
    },
    { selector: 'node.person', style: { shape: 'ellipse' } },
    { selector: 'node.leaf.planned', style: { 'border-style': 'dashed', color: p.muted } },
    {
      selector: 'node.zone',
      style: {
        shape: 'round-rectangle',
        'background-color': zone,
        'background-opacity': 1,
        'border-width': 1,
        'border-color': zoneBorder,
        padding: '18px',
        label: 'data(name)',
        'font-family': FONT,
        'font-size': 10,
        'font-weight': 600,
        color: p.muted,
        'text-transform': 'uppercase',
        'text-valign': 'top',
        'text-halign': 'center',
        'text-margin-y': -5,
        'z-index': 1,
      },
    },
    // A zone inside a zone sits on the card color, so the nesting reads.
    { selector: 'node.zone[depth > 0]', style: { 'background-color': p.card } },
    { selector: 'node.zone.planned', style: { 'border-style': 'dashed' } },
    {
      selector: 'edge',
      style: {
        width: 1.25,
        'line-color': line,
        'target-arrow-color': line,
        'target-arrow-shape': 'triangle',
        'arrow-scale': 0.85,
        'curve-style': 'bezier',
        'font-family': FONT,
        'font-size': 10,
        'font-weight': 500,
        color: p.ink,
        'text-background-color': p.card,
        'text-background-opacity': 1,
        'text-background-padding': '3px',
        'text-background-shape': 'round-rectangle',
        'text-border-width': 1,
        'text-border-color': zoneBorder,
        'text-border-opacity': 1,
        'z-index': 3,
      },
    },
    {
      selector: 'edge.flip',
      style: { 'target-arrow-shape': 'none', 'source-arrow-shape': 'triangle', 'source-arrow-color': line },
    },
    // On a map the edges are not routed, and a straight one would run through
    // every node that sits between its ends. An arc clears them.
    ...(props.layout === 'map'
      ? [{
          selector: 'edge',
          style: { 'curve-style': 'unbundled-bezier', 'control-point-distances': -72, 'control-point-weights': 0.5 },
        }]
      : []),
    { selector: 'edge.planned', style: { 'line-style': 'dashed' } },
    // A flow shows its step numbers all the time; other edges stay bare.
    { selector: 'edge.stepped', style: { label: 'data(step)', 'font-weight': 600, color: p.muted } },
    { selector: '.dim', style: { opacity: 0.22 } },
    // A highlighted edge shows its label. A flow's edge keeps its step
    // numbers instead: its label is in the stepper, the tooltip and the
    // inspector.
    { selector: 'edge.lit.plain', style: { label: 'data(label)' } },
    {
      selector: 'edge.lit',
      style: {
        width: 2,
        'line-color': p.primary,
        'target-arrow-color': p.primary,
        'source-arrow-color': p.primary,
        'text-border-color': p.primary,
        color: p.ink,
        'z-index': 20,
      },
    },
    { selector: 'node.leaf.lit', style: { 'border-width': 2 } },
    {
      selector: 'node.leaf.picked',
      style: {
        'border-width': 2.5,
        'border-color': p.primary,
        'underlay-color': p.primary,
        'underlay-opacity': 0.14,
        'underlay-padding': 7,
        'underlay-shape': 'round-rectangle',
      },
    },
    { selector: 'node.zone.picked', style: { 'border-width': 2, 'border-color': p.primary, color: p.ink } },
    { selector: 'edge.picked', style: { width: 2.75 } },
  ] as StylesheetJson
}

// What a key points at on the canvas. A node key carries the `e:` prefix; an
// edge's id is its key.
function find(c: Core, key: string | null): CollectionReturnValue | null {
  if (!key) return null
  const found = c.getElementById(key.startsWith('e:') ? key.slice(2) : key)
  return found.nonempty() ? found : null
}

// The focus plus everything it touches: an edge and its two ends, a node and
// its neighbors, or a zone, what is inside it and what that connects to.
function reach(focus: CollectionReturnValue): CollectionReturnValue {
  if (focus.edges().nonempty()) return focus.union(focus.connectedNodes())
  const from = focus.hasClass('zone') ? focus.descendants() : focus
  const edges = from.connectedEdges()
  return focus.union(from).union(edges).union(edges.connectedNodes())
}

// Light up what the focus touches and dim the rest. Hover wins over the
// selection while the pointer is on something.
function paint() {
  const c = cy.value
  if (!c) return
  c.elements().removeClass('dim lit picked')

  find(c, props.selected)?.addClass('picked')

  const focus = find(c, hovered.value ?? props.selected)
  if (focus) {
    const lit = reach(focus)
    lit.addClass('lit')
    c.elements().not(lit).not('node.zone').addClass('dim')
    return
  }

  if (props.focusKind) {
    const keep = c.nodes(`.leaf.${props.focusKind}`)
    c.elements().not(keep).not('node.zone').addClass('dim')
  }
}

function layout() {
  const c = cy.value
  if (!c) return
  const n = ++latest
  const run = c.layout((props.layout === 'map' ? mapLayout(c) : flowLayout()) as never)
  // ELK works asynchronously, so the view is framed, and shown, when it
  // reports done.
  run.one('layoutstop', () => {
    if (n !== latest || cy.value !== c) return
    frame()
    drawn.value = true
  })
  run.run()
}

const PADDING = '[top=36,left=22,bottom=22,right=22]'

// Columns along the direction of the edges, with ELK's own right-angled
// routes drawn through the zones.
function flowLayout() {
  const spacing = {
    'elk.direction': props.direction ?? 'RIGHT',
    'elk.spacing.nodeNode': 30,
    'elk.layered.spacing.nodeNodeBetweenLayers': 64,
    'elk.spacing.edgeNode': 22,
    'elk.layered.spacing.edgeNodeBetweenLayers': 22,
    'elk.spacing.edgeEdge': 12,
    'elk.padding': PADDING,
  }
  return {
    name: 'elk',
    nodeDimensionsIncludeLabels: true,
    fit: false,
    animate: false,
    useElkEdgeGeometry: true,
    elkEdgeRadius: 10,
    nodeLayoutOptions: (node: NodeSingular) => (node.isParent() ? spacing : undefined),
    elk: {
      algorithm: 'layered',
      'elk.hierarchyHandling': 'INCLUDE_CHILDREN',
      'elk.edgeRouting': 'ORTHOGONAL',
      'elk.layered.nodePlacement.strategy': 'NETWORK_SIMPLEX',
      ...spacing,
    },
  }
}

// Zones packed to the shape of the canvas, and the nodes in each zone packed
// into a block. Edges are plain curves: a map has few of them.
function mapLayout(c: Core) {
  const ratio = Math.max(1, Math.min(2.4, c.width() / Math.max(1, c.height())))
  const pack = (aspect: number) => ({
    'elk.algorithm': 'rectpacking',
    'elk.aspectRatio': aspect,
    'elk.spacing.nodeNode': 26,
    'elk.padding': PADDING,
  })
  return {
    name: 'elk',
    nodeDimensionsIncludeLabels: true,
    fit: false,
    animate: false,
    nodeLayoutOptions: (node: NodeSingular) => (node.isParent() ? pack(2.2) : undefined),
    elk: { ...pack(ratio), algorithm: 'rectpacking', 'elk.spacing.nodeNode': 44 },
  }
}

// Fit the whole diagram in view, without magnifying a small one. When that
// leaves it too small to read and something is selected, show the selection
// and what it touches instead.
function frame() {
  const c = cy.value
  if (!c) return
  c.fit(undefined, FIT_PADDING)
  const picked = c.zoom() < READABLE_ZOOM ? find(c, props.selected) : null
  if (picked) c.fit(reach(picked), FIT_PADDING + 24)
  const limit = picked ? 1 : FIT_MAX_ZOOM
  if (c.zoom() > limit) {
    c.zoom(limit)
    c.center(picked ? reach(picked) : undefined)
  }
}

function fit() {
  moved = false
  frame()
}

function zoom(factor: number) {
  const c = cy.value
  if (!c) return
  moved = true
  c.zoom({ level: c.zoom() * factor, renderedPosition: { x: c.width() / 2, y: c.height() / 2 } })
}

function keyOf(e: EventObject): string {
  return e.target.isEdge() ? e.target.id() : nodeKey(e.target.id())
}

const TIP_WIDTH = 278

// A node's tooltip sits under the node (or above it near the bottom edge), so
// it does not cover the edges it has just lit up. An edge's follows the
// pointer.
function showTip(e: EventObject) {
  const id = e.target.id()
  const edge = e.target.isEdge()
  const source = edge
    ? props.edges.find(x => edgeKey(x.id) === id)?.tip
    : props.nodes.find(x => x.id === id)?.tip
  if (!source || !el.value) return
  const box = el.value.getBoundingClientRect()
  const clampX = (x: number) => Math.max(8, Math.min(box.width - TIP_WIDTH - 8, x))

  if (edge || e.target.hasClass('zone')) {
    const { x, y } = e.renderedPosition
    tip.value = { ...source, x: clampX(x + 14), y: y > box.height - 130 ? y - 100 : y + 16 }
    return
  }
  const bb = e.target.renderedBoundingBox({ includeLabels: true, includeOverlays: false })
  const below = bb.y2 + 8
  tip.value = {
    ...source,
    x: clampX((bb.x1 + bb.x2) / 2 - TIP_WIDTH / 2),
    y: below > box.height - 130 ? Math.max(8, bb.y1 - 104) : below,
  }
}

onMounted(() => {
  if (!el.value) return
  const c = cytoscape({
    container: el.value,
    elements: elements(),
    style: stylesheet(),
    // No layout of cytoscape's own: without this it lays the nodes out in a
    // grid at once, which ELK then replaces.
    layout: { name: 'null' },
    minZoom: 0.25,
    maxZoom: 2.5,
    autoungrabify: true,
    boxSelectionEnabled: false,
    selectionType: 'single',
  })
  cy.value = c

  // The first click of a double-click selects, which can open the inspector
  // and move the diagram under the pointer. So the second click is matched to
  // the first by time, not by what it lands on.
  let lastTap: { id: string; at: number } | null = null
  const DOUBLE_CLICK_MS = 450
  const recent = () => lastTap !== null && Date.now() - lastTap.at < DOUBLE_CLICK_MS

  c.on('tap', 'node, edge', e => {
    if (recent()) return
    lastTap = e.target.isNode() && e.target.hasClass('leaf') ? { id: e.target.id(), at: Date.now() } : null
    emit('select', keyOf(e))
  })
  c.on('tap', e => { if (e.target === c && !recent()) emit('select', null) })
  // Listened for on the window: the second click may land on the inspector
  // that the first one opened.
  useEventListener(window, 'dblclick', () => {
    if (lastTap && recent()) emit('open', lastTap.id)
    lastTap = null
  })
  c.on('mouseover', 'node, edge', e => {
    // A zone under the pointer does not take the highlight from the diagram:
    // most of the canvas is inside one.
    if (!e.target.hasClass('zone')) hovered.value = keyOf(e)
    showTip(e)
    el.value?.classList.add('cursor-pointer')
  })
  c.on('mousemove', 'node, edge', showTip)
  c.on('mouseout', 'node, edge', () => {
    hovered.value = null
    tip.value = null
    el.value?.classList.remove('cursor-pointer')
  })
  c.on('scrollzoom dragpan pinchzoom', () => { moved = true })
  c.on('viewport', () => { tip.value = null })

  paint()
  // The layout measures the labels, so it waits for the web font: at once
  // when the font is there, as on every view after the first, and otherwise
  // when it arrives or after a moment, whichever is first. A font that
  // arrives later lays the diagram out once more.
  const begin = () => {
    if (cy.value !== c) return
    c.style().update()
    layout()
  }
  const fonts = document.fonts
  if (!fonts || fonts.status === 'loaded') {
    begin()
  } else {
    const timer = window.setTimeout(begin, FONT_WAIT_MS)
    fonts.ready.then(() => {
      window.clearTimeout(timer)
      begin()
    })
  }
})

watch(() => [props.selected, hovered.value, props.focusKind], paint)

// A new selection reframes the view, unless the reader has taken control of it.
watch(() => props.selected, () => { if (!moved) frame() })

watch(themeEpoch, () => {
  const c = cy.value
  if (!c) return
  for (const n of props.nodes) {
    if (n.zone) continue
    c.getElementById(n.id).data({ color: nodeColor(n), face: face(n) })
  }
  c.style(stylesheet())
  paint()
})

useResizeObserver(el, () => {
  const c = cy.value
  if (!c) return
  c.resize()
  if (!moved) frame()
})

onBeforeUnmount(() => {
  cy.value?.destroy()
  cy.value = null
})

defineExpose({ fit })
</script>

<template>
  <div class="relative size-full min-h-0 overflow-hidden">
    <!-- Sized by width and height, not by inset: cytoscape makes its
         container position: relative. -->
    <div ref="el" class="size-full transition-opacity duration-150" :class="drawn ? 'opacity-100' : 'opacity-0'" />

    <div
      v-if="tip"
      class="themed-tooltip pointer-events-none absolute z-20 w-[278px] rounded-md px-3 py-2 text-xs"
      :style="{ left: tip.x + 'px', top: tip.y + 'px' }"
      role="tooltip"
    >
      <div class="font-semibold">{{ tip.title }}</div>
      <div class="text-[11px] text-muted-foreground">{{ tip.meta }}</div>
      <div class="mt-1 leading-snug">{{ tip.text }}</div>
    </div>

    <div class="absolute right-3 bottom-3 z-10 flex items-center gap-0.5 rounded-md border bg-card/90 p-0.5 backdrop-blur">
      <Button variant="ghost" size="icon-sm" title="Zoom out" @click="zoom(1 / 1.25)"><MinusIcon /></Button>
      <Button variant="ghost" size="icon-sm" title="Zoom in" @click="zoom(1.25)"><PlusIcon /></Button>
      <Button variant="ghost" size="icon-sm" title="Fit to view" @click="fit"><MaximizeIcon /></Button>
    </div>
  </div>
</template>
