// The architecture model. Everything on screen is rendered from these
// records: a diagram shows a name and an icon, a tooltip shows the summary,
// and the inspector shows the rest. Adding to a view is adding data here.
import type { IconName } from '@/lib/icons'

// What a node is. It picks the node's color and legend entry.
//   service   code that runs: a server, a package at work, a process
//   agent     a model is in the loop
//   store     state: a database, a directory, a repository, a file
//   external  someone else's service
//   person    people and the programs they hold: a browser, a chat app, a CLI
//   zone      a boundary other nodes sit in
export type Kind = 'service' | 'agent' | 'store' | 'external' | 'person' | 'zone'

//   on        always part of the thing shown
//   optional  built, and off until its configuration turns it on
//   planned   not built
export type Status = 'on' | 'optional' | 'planned'

export interface Fact {
  label: string
  value: string
  mono?: boolean
}

export interface Element {
  id: string
  name: string
  kind: Kind
  icon: IconName
  status?: Status
  // One sentence. Shown in the tooltip and at the top of the inspector.
  summary: string
  // What turns it on, for status optional; what it waits on, for planned.
  needs?: string
  facts?: Fact[]
  // Design reasons and constraints, one short line each.
  notes?: string[]
  // Paths in bboxsys/platform, or `store:` paths in bboxsys/store.
  sources?: string[]
  // The module whose views show this element in detail, as
  // `<architecture>/<module>`. It may be in another architecture.
  module?: string
}

export interface Relation {
  id: string
  from: string
  to: string
  // A word or two, drawn on the edge only while it is highlighted.
  label: string
  summary: string
  status?: Status
  facts?: Fact[]
  // Lay this edge out against the direction of flow. The arrow still points
  // at `to`; only the placement changes. Use it for a reply or a push that
  // would otherwise drag its target to the far side of the diagram.
  flip?: boolean
}

// One step of a flow, shown as a number on its edge.
export interface Step {
  relation: string
  title: string
  summary: string
  facts?: Fact[]
}

export interface GraphNode {
  id: string
  // The zone element this node sits in.
  zone?: string
}

export interface GraphArtifact {
  type: 'graph'
  id: string
  title: string
  summary: string
  nodes: GraphNode[]
  // Zones in this view, each optionally nested in another.
  zones?: GraphNode[]
  relations: Relation[]
  steps?: Step[]
  direction?: 'RIGHT' | 'DOWN'
  // How the view is laid out.
  //   flow  in columns along the direction of the edges (the default)
  //   map   zones packed side by side like regions on a map: for a view that
  //         is about what sits where, with few edges between zones
  layout?: 'flow' | 'map'
}

// How a message of a sequence is drawn.
//   call   a request: a solid line with a filled arrow (the default)
//   reply  an answer: a dashed line with an open arrow
//   async  something sent without waiting: a solid line with an open arrow
export type MessageKind = 'call' | 'reply' | 'async'

// One message of a sequence, from one participant to another at one moment.
// `from` equal to `to` is something a participant does by itself.
export interface Message {
  from: string
  to: string
  // A few words, drawn on the arrow.
  label: string
  summary: string
  kind?: MessageKind
  facts?: Fact[]
}

// A frame around a run of messages: an alternative, an option, a loop.
export interface Frame {
  // The word in the frame's corner: alt, opt, loop, par, or a phase's name.
  tag: string
  // What the frame is about, beside the tag.
  title: string
  // The first and last message it holds, by index from 0.
  from: number
  to: number
}

// A workflow over time: participants as columns, messages as rows in the
// order they happen. A message is a step, selected and stepped like a
// flow's.
export interface SequenceArtifact {
  type: 'sequence'
  id: string
  title: string
  summary: string
  // Element ids, in column order.
  participants: string[]
  messages: Message[]
  frames?: Frame[]
}

export type CellTone = 'on' | 'gated' | 'planned' | 'off'

export interface MatrixState {
  id: string
  label: string
  tone: CellTone
}

export interface MatrixCell {
  row: string
  col: string
  state: string
  summary: string
  facts?: Fact[]
}

export interface MatrixAxisItem {
  id: string
  label: string
  // The catalog element this row or column stands for, if any.
  element?: string
  summary?: string
}

export interface MatrixArtifact {
  type: 'matrix'
  id: string
  title: string
  summary: string
  rowTitle: string
  colTitle: string
  rows: MatrixAxisItem[]
  cols: MatrixAxisItem[]
  states: MatrixState[]
  // Cells not listed take the state `empty`.
  cells: MatrixCell[]
  empty: string
  emptySummary: string
}

export type Tone = 'good' | 'warn' | 'muted'

export interface BarItem {
  label: string
  hint?: string
}

export interface BarSegment {
  series: string
  value: number
  summary: string
  items?: BarItem[]
  facts?: Fact[]
}

export interface BarRow {
  id: string
  label: string
  summary?: string
  segments: BarSegment[]
}

export interface BarSeries {
  id: string
  label: string
  // A state takes a tone; a plain measure takes none and wears the first
  // series color.
  tone?: Tone
}

export interface BarsArtifact {
  type: 'bars'
  id: string
  title: string
  summary: string
  unit: string
  // Format a value for a label, for example as dollars.
  prefix?: string
  series: BarSeries[]
  rows: BarRow[]
}

export interface ReferenceColumn {
  key: string
  label: string
  mono?: boolean
}

export interface ReferenceRow {
  id: string
  // One value per column key.
  cells: Record<string, string>
  summary: string
  facts?: Fact[]
  notes?: string[]
  sources?: string[]
  // The catalog element this row stands for, if any: the inspector then
  // links to its views.
  element?: string
}

// Reference material as rows: ports, stores, configuration sections,
// commands. The first column names the row.
export interface ReferenceArtifact {
  type: 'reference'
  id: string
  title: string
  summary: string
  columns: ReferenceColumn[]
  rows: ReferenceRow[]
}

export type Artifact = GraphArtifact | SequenceArtifact | MatrixArtifact | BarsArtifact | ReferenceArtifact

export interface Module {
  id: string
  title: string
  // The sidebar heading this module sits under; one of its architecture's groups.
  group: string
  icon: IconName
  summary: string
  artifacts: Artifact[]
}

// One architecture: a subject with its own overview and modules. The
// switcher at the top of the sidebar moves between them.
export interface Architecture {
  id: string
  title: string
  // A few words, shown under the title in the switcher.
  tagline: string
  icon: IconName
  // Sidebar headings, in order.
  groups: string[]
  // In sidebar order within each group. The first is the landing page.
  modules: Module[]
}

// What the inspector renders, whatever was selected.
export interface DetailLink {
  key: string
  label: string
  hint?: string
  direction?: 'in' | 'out'
}

export interface Detail {
  key: string
  title: string
  // The kind of thing this is, in a word or two.
  eyebrow: string
  icon: IconName
  kind?: Kind
  status?: Status
  summary: string
  needs?: string
  facts?: Fact[]
  notes?: string[]
  items?: { heading: string; rows: BarItem[]; tone?: Tone }[]
  links?: DetailLink[]
  sources?: string[]
  open?: { label: string; to: string }
}
