// Lookups over the model, and the one function that turns a selection into
// what the inspector shows.
import type {
  Architecture, Artifact, BarsArtifact, Detail, DetailLink, Element, GraphArtifact, MatrixArtifact, Message, Module,
  ReferenceArtifact, Relation, SequenceArtifact,
} from './types'
import { KIND_LABEL, STATUS_LABEL } from '@/lib/kinds'
import { PLATFORM_ELEMENTS } from './platform/catalog'
import { platform } from './platform'
import { UI_ELEMENTS } from './ui/catalog'
import { ui } from './ui'
import { STORE_ELEMENTS } from './store/catalog'
import { store } from './store'

// The switcher lists these in order; the first is the default.
export const ARCHITECTURES: Architecture[] = [platform, ui, store]

// One catalog for every architecture, so a component that appears in two of
// them is the same record in both.
const ELEMENTS: Element[] = [...PLATFORM_ELEMENTS, ...UI_ELEMENTS, ...STORE_ELEMENTS]

const elementById = new Map(ELEMENTS.map(e => [e.id, e]))
const architectureById = new Map(ARCHITECTURES.map(a => [a.id, a]))

export function findArchitecture(id: string): Architecture | undefined {
  return architectureById.get(id)
}

export function findModule(architecture: string, id: string): Module | undefined {
  return architectureById.get(architecture)?.modules.find(m => m.id === id)
}

// Resolve an element's `<architecture>/<module>` reference.
function resolveModule(path: string): { architecture: Architecture; module: Module } | undefined {
  const [a, m] = path.split('/')
  const architecture = architectureById.get(a ?? '')
  const module = architecture?.modules.find(x => x.id === m)
  return architecture && module ? { architecture, module } : undefined
}

// Where an element's own views are, as a route path.
export function modulePath(e: Element): string | undefined {
  return e.module && resolveModule(e.module) ? `/${e.module}` : undefined
}

export function element(id: string): Element {
  const e = elementById.get(id)
  if (!e) throw new Error(`model: no element "${id}"`)
  return e
}

// Selection keys, as they appear in the URL:
//   about            the view itself
//   e:<element>      a node or a zone
//   r:<relation>     an edge
//   s:<n>            step n of a flow or message n of a sequence, from 0
//   c:<row>|<col>    a matrix cell
//   x:<col> y:<row>  a column or a row
//   b:<row>|<series> a bar segment
//   t:<row>          a row of a reference table

// The edge a selection lights up on a diagram.
export function graphSelection(art: GraphArtifact, key: string | null): string | null {
  if (!key) return null
  if (key.startsWith('s:')) {
    const step = art.steps?.[Number(key.slice(2))]
    return step ? `r:${step.relation}` : null
  }
  return key.startsWith('e:') || key.startsWith('r:') ? key : null
}

// The numbers of the steps that travel a relation, for example "2, 5".
export function stepLabel(art: GraphArtifact, relation: string): string | undefined {
  const numbers = (art.steps ?? []).flatMap((s, i) => (s.relation === relation ? [i + 1] : []))
  return numbers.length ? numbers.join(', ') : undefined
}

// How many steps an artifact can be walked through, for the stepper and the
// arrow keys.
export function stepCount(art: Artifact): number {
  if (art.type === 'graph') return art.steps?.length ?? 0
  if (art.type === 'sequence') return art.messages.length
  return 0
}

export function stepTitle(art: Artifact, index: number): string | null {
  if (art.type === 'graph') return art.steps?.[index]?.title ?? null
  if (art.type === 'sequence') return art.messages[index]?.label ?? null
  return null
}

// A link to the element's own views, unless that is where the reader is.
function openLink(e: Element, here: string): Detail['open'] {
  if (!e.module || e.module === here) return undefined
  const target = resolveModule(e.module)
  if (!target) return undefined
  const elsewhere = target.architecture.id !== here.split('/')[0]
  return {
    label: elsewhere ? `${target.architecture.title}: ${target.module.title}` : target.module.title,
    to: `/${e.module}`,
  }
}

function elementDetail(e: Element, key: string, here: string, links?: DetailLink[]): Detail {
  return {
    key,
    title: e.name,
    eyebrow: KIND_LABEL[e.kind],
    icon: e.icon,
    kind: e.kind,
    status: e.status ?? 'on',
    summary: e.summary,
    needs: e.needs,
    facts: e.facts,
    notes: e.notes,
    links,
    sources: e.sources,
    open: openLink(e, here),
  }
}

function relationLinks(art: GraphArtifact, id: string): DetailLink[] {
  return art.relations.flatMap<DetailLink>(r => {
    if (r.from === id) return [{ key: `r:${r.id}`, label: element(r.to).name, hint: r.label, direction: 'out' }]
    if (r.to === id) return [{ key: `r:${r.id}`, label: element(r.from).name, hint: r.label, direction: 'in' }]
    return []
  })
}

function endpoints(r: Pick<Relation, 'from' | 'to'>): DetailLink[] {
  if (r.from === r.to) return [{ key: `e:${r.from}`, label: element(r.from).name, hint: 'by itself' }]
  return [
    { key: `e:${r.from}`, label: element(r.from).name, hint: 'from', direction: 'in' },
    { key: `e:${r.to}`, label: element(r.to).name, hint: 'to', direction: 'out' },
  ]
}

function graphDetail(here: string, art: GraphArtifact, key: string): Detail | null {
  if (key.startsWith('e:')) {
    const id = key.slice(2)
    if (!elementById.has(id)) return null
    return elementDetail(element(id), key, here, relationLinks(art, id))
  }

  if (key.startsWith('r:')) {
    const r = art.relations.find(x => x.id === key.slice(2))
    if (!r) return null
    const steps = (art.steps ?? []).flatMap((s, i) => (s.relation === r.id ? [{ label: `${i + 1}. ${s.title}`, hint: s.summary }] : []))
    return {
      key,
      title: `${element(r.from).name} to ${element(r.to).name}`,
      eyebrow: `Connection: ${r.label}`,
      icon: 'cable',
      status: r.status,
      summary: r.summary,
      facts: r.facts,
      items: steps.length ? [{ heading: 'Steps on this connection', rows: steps }] : undefined,
      links: endpoints(r),
    }
  }

  if (key.startsWith('s:')) {
    const index = Number(key.slice(2))
    const step = art.steps?.[index]
    const r = step && art.relations.find(x => x.id === step.relation)
    if (!step || !r) return null
    return {
      key,
      title: step.title,
      eyebrow: `Step ${index + 1} of ${art.steps?.length ?? 0}`,
      icon: 'route',
      summary: step.summary,
      facts: step.facts,
      links: endpoints(r),
    }
  }
  return null
}

// What a message is called when it has to stand alone: in a list, a table.
export function messageName(m: Message): string {
  return m.from === m.to
    ? `${element(m.from).name}: ${m.label}`
    : `${element(m.from).name} to ${element(m.to).name}: ${m.label}`
}

const MESSAGE_KIND: Record<NonNullable<Message['kind']>, string> = {
  call: 'Request',
  reply: 'Answer',
  async: 'Sent without waiting',
}

function sequenceDetail(here: string, art: SequenceArtifact, key: string): Detail | null {
  if (key.startsWith('e:')) {
    const id = key.slice(2)
    if (!elementById.has(id) || !art.participants.includes(id)) return null
    // Every message this participant sends or receives, in order.
    const links = art.messages.flatMap<DetailLink>((m, i) => {
      if (m.from !== id && m.to !== id) return []
      const other = m.from === id ? m.to : m.from
      return [{
        key: `s:${i}`,
        label: `${i + 1}. ${m.label}`,
        hint: m.from === m.to ? undefined : element(other).name,
        direction: m.from === m.to ? undefined : m.from === id ? 'out' : 'in',
      }]
    })
    return elementDetail(element(id), key, here, links)
  }

  if (key.startsWith('s:')) {
    const index = Number(key.slice(2))
    const m = art.messages[index]
    if (!m) return null
    const frames = (art.frames ?? [])
      .filter(f => index >= f.from && index <= f.to)
      .map(f => ({ label: `${f.tag}: ${f.title}`, hint: `Steps ${f.from + 1} to ${f.to + 1}` }))
    return {
      key,
      title: m.label,
      eyebrow: `Step ${index + 1} of ${art.messages.length} · ${m.from === m.to ? 'Own work' : MESSAGE_KIND[m.kind ?? 'call']}`,
      icon: 'sequence',
      summary: m.summary,
      facts: m.facts,
      items: frames.length ? [{ heading: 'Inside', rows: frames }] : undefined,
      links: endpoints(m),
    }
  }
  return null
}

function matrixDetail(here: string, art: MatrixArtifact, key: string): Detail | null {
  const stateLabel = (id: string) => art.states.find(s => s.id === id)?.label ?? id

  if (key.startsWith('c:')) {
    const [rowId, colId] = key.slice(2).split('|')
    const row = art.rows.find(r => r.id === rowId)
    const col = art.cols.find(c => c.id === colId)
    if (!row || !col) return null
    const cell = art.cells.find(c => c.row === rowId && c.col === colId)
    return {
      key,
      title: `${row.label} / ${col.label}`,
      eyebrow: stateLabel(cell?.state ?? art.empty),
      icon: 'grid',
      summary: cell?.summary ?? art.emptySummary,
      facts: cell?.facts,
      links: [
        { key: `y:${row.id}`, label: row.label, hint: art.rowTitle },
        { key: `x:${col.id}`, label: col.label, hint: art.colTitle },
      ],
    }
  }

  const axis = key.startsWith('y:') ? 'row' : key.startsWith('x:') ? 'col' : null
  if (!axis) return null
  const id = key.slice(2)
  const item = (axis === 'row' ? art.rows : art.cols).find(i => i.id === id)
  if (!item) return null

  // Every filled cell on this row or column, grouped by state.
  const others = axis === 'row' ? art.cols : art.rows
  const groups = art.states
    .filter(s => s.id !== art.empty)
    .map(s => ({
      heading: s.label,
      rows: art.cells
        .filter(c => (axis === 'row' ? c.row : c.col) === id && c.state === s.id)
        .map(c => ({ label: others.find(o => o.id === (axis === 'row' ? c.col : c.row))?.label ?? '', hint: c.summary })),
    }))
    .filter(g => g.rows.length > 0)

  const base: Detail = item.element
    ? elementDetail(element(item.element), key, here)
    : {
        key,
        title: item.label,
        eyebrow: axis === 'row' ? art.rowTitle : art.colTitle,
        icon: 'grid',
        summary: item.summary ?? '',
      }
  return { ...base, title: item.label, items: groups }
}

function barsDetail(art: BarsArtifact, key: string): Detail | null {
  if (key.startsWith('b:')) {
    const [rowId, seriesId] = key.slice(2).split('|')
    const row = art.rows.find(r => r.id === rowId)
    const series = art.series.find(s => s.id === seriesId)
    const seg = row?.segments.find(s => s.series === seriesId)
    if (!row || !series || !seg) return null
    return {
      key,
      title: row.label,
      eyebrow: `${series.label}: ${art.prefix ?? ''}${seg.value}`,
      icon: 'chart',
      summary: seg.summary,
      facts: seg.facts,
      items: seg.items?.length ? [{ heading: series.label, rows: seg.items, tone: series.tone }] : undefined,
    }
  }

  if (key.startsWith('y:')) {
    const row = art.rows.find(r => r.id === key.slice(2))
    if (!row) return null
    return {
      key,
      title: row.label,
      eyebrow: art.title,
      icon: 'chart',
      summary: row.summary ?? '',
      items: art.series.flatMap(s => {
        const seg = row.segments.find(x => x.series === s.id)
        return seg?.items?.length ? [{ heading: s.label, rows: seg.items, tone: s.tone }] : []
      }),
    }
  }
  return null
}

function referenceDetail(here: string, art: ReferenceArtifact, key: string): Detail | null {
  if (!key.startsWith('t:')) return null
  const row = art.rows.find(r => r.id === key.slice(2))
  const first = art.columns[0]
  if (!row || !first) return null
  // The row's own columns come first, then anything only the inspector has.
  const cells = art.columns.slice(1).flatMap(c => {
    const value = row.cells[c.key]
    return value ? [{ label: c.label, value, mono: c.mono }] : []
  })
  const e = row.element ? elementById.get(row.element) : undefined
  return {
    key,
    title: row.cells[first.key] ?? row.id,
    eyebrow: art.title,
    icon: e?.icon ?? 'table',
    kind: e?.kind,
    summary: row.summary,
    facts: [...cells, ...(row.facts ?? [])],
    notes: row.notes,
    sources: row.sources ?? e?.sources,
    open: e ? openLink(e, here) : undefined,
  }
}

export function detailFor(architecture: Architecture, mod: Module, art: Artifact, key: string): Detail | null {
  if (key === 'about') {
    return { key, title: art.title, eyebrow: mod.title, icon: 'info', summary: art.summary }
  }
  const here = `${architecture.id}/${mod.id}`
  switch (art.type) {
    case 'graph': return graphDetail(here, art, key)
    case 'sequence': return sequenceDetail(here, art, key)
    case 'matrix': return matrixDetail(here, art, key)
    case 'bars': return barsDetail(art, key)
    case 'reference': return referenceDetail(here, art, key)
  }
}

// The same content as rows: the table view of an artifact, and the way to
// reach every item without a pointer.
export interface TableRow {
  key: string
  name: string
  type: string
  state: string
  summary: string
  // The element's web address, when it has one.
  url?: string
}

const WEB_ADDRESS = /https?:\/\/[^\s<>"']+/
// The facts that name the address a person opens, as opposed to an address
// the element merely mentions.
const ADDRESS_LABELS = new Set(['URL', 'Console', 'Dashboard'])

function addressOf(e: Element): string | undefined {
  for (const f of e.facts ?? []) {
    if (!ADDRESS_LABELS.has(f.label)) continue
    const found = f.value.match(WEB_ADDRESS)
    if (found) return found[0].replace(/[.,;:)]+$/, '')
  }
  return undefined
}

export function tableFor(art: Artifact): TableRow[] {
  switch (art.type) {
    case 'graph': {
      const nodes = [...(art.zones ?? []), ...art.nodes].map<TableRow>(n => {
        const e = element(n.id)
        return { key: `e:${e.id}`, name: e.name, type: KIND_LABEL[e.kind], state: STATUS_LABEL[e.status ?? 'on'], summary: e.summary, url: addressOf(e) }
      })
      const relations = art.relations.map<TableRow>(r => ({
        key: `r:${r.id}`,
        name: `${element(r.from).name} to ${element(r.to).name}`,
        type: `Connection: ${r.label}`,
        state: STATUS_LABEL[r.status ?? 'on'],
        summary: r.summary,
      }))
      return [...nodes, ...relations]
    }
    case 'sequence':
      return art.messages.map((m, i) => ({
        key: `s:${i}`,
        name: `${i + 1}. ${messageName(m)}`,
        type: m.from === m.to ? 'Own work' : MESSAGE_KIND[m.kind ?? 'call'],
        state: `Step ${i + 1}`,
        summary: m.summary,
      }))
    case 'reference':
      return []
    case 'matrix':
      return art.cells.map(c => ({
        key: `c:${c.row}|${c.col}`,
        name: `${art.rows.find(r => r.id === c.row)?.label ?? c.row} / ${art.cols.find(x => x.id === c.col)?.label ?? c.col}`,
        type: art.title,
        state: art.states.find(s => s.id === c.state)?.label ?? c.state,
        summary: c.summary,
      }))
    case 'bars':
      return art.rows.flatMap(r => r.segments.filter(s => s.value > 0).map(s => ({
        key: `b:${r.id}|${s.series}`,
        name: r.label,
        type: art.series.find(x => x.id === s.series)?.label ?? s.series,
        state: `${art.prefix ?? ''}${s.value}`,
        summary: s.summary,
      })))
  }
}

// Checks the model's cross-references. Returns one message per problem; the
// app logs them at start in development, where a typo in an id should be
// loud.
export function problems(): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const e of ELEMENTS) {
    if (seen.has(e.id)) out.push(`element id "${e.id}" is defined twice`)
    seen.add(e.id)
    if (e.module && !resolveModule(e.module)) out.push(`element ${e.id}: no module "${e.module}"`)
  }
  for (const arch of ARCHITECTURES) {
    for (const m of arch.modules) {
      if (!arch.groups.includes(m.group)) out.push(`${arch.id}/${m.id}: no group "${m.group}"`)
      for (const a of m.artifacts) {
        const where = `${arch.id}/${m.id}/${a.id}`
        if (a.type === 'graph') {
          const zones = new Set((a.zones ?? []).map(z => z.id))
          const members = new Set(a.nodes.map(n => n.id))
          for (const n of [...a.nodes, ...(a.zones ?? [])]) {
            if (!elementById.has(n.id)) out.push(`${where}: no element "${n.id}"`)
            if (n.zone && !zones.has(n.zone)) out.push(`${where}: ${n.id} is in "${n.zone}", which is not a zone of this view`)
          }
          const ids = new Set<string>()
          for (const r of a.relations) {
            if (ids.has(r.id)) out.push(`${where}: relation id "${r.id}" is used twice`)
            ids.add(r.id)
            for (const end of [r.from, r.to]) if (!members.has(end)) out.push(`${where}: relation ${r.id} touches "${end}", which is not a node of this view`)
          }
          for (const s of a.steps ?? []) if (!ids.has(s.relation)) out.push(`${where}: step "${s.title}" names relation "${s.relation}"`)
        } else if (a.type === 'sequence') {
          const members = new Set(a.participants)
          if (members.size !== a.participants.length) out.push(`${where}: a participant is listed twice`)
          for (const p of a.participants) if (!elementById.has(p)) out.push(`${where}: no element "${p}"`)
          a.messages.forEach((msg, i) => {
            for (const end of [msg.from, msg.to]) if (!members.has(end)) out.push(`${where}: message ${i + 1} touches "${end}", which is not a participant`)
          })
          for (const f of a.frames ?? []) {
            if (f.from < 0 || f.to >= a.messages.length || f.from > f.to) out.push(`${where}: frame "${f.title}" spans ${f.from} to ${f.to}`)
          }
        } else if (a.type === 'matrix') {
          const rows = new Set(a.rows.map(r => r.id))
          const cols = new Set(a.cols.map(c => c.id))
          const states = new Set(a.states.map(s => s.id))
          for (const i of [...a.rows, ...a.cols]) if (i.element && !elementById.has(i.element)) out.push(`${where}: no element "${i.element}"`)
          for (const c of a.cells) {
            if (!rows.has(c.row) || !cols.has(c.col)) out.push(`${where}: cell ${c.row}|${c.col} is off the grid`)
            if (!states.has(c.state)) out.push(`${where}: cell ${c.row}|${c.col} has no state "${c.state}"`)
          }
          if (!states.has(a.empty)) out.push(`${where}: no state "${a.empty}"`)
        } else if (a.type === 'bars') {
          const series = new Set(a.series.map(s => s.id))
          for (const r of a.rows) for (const s of r.segments) if (!series.has(s.series)) out.push(`${where}: row ${r.id} has no series "${s.series}"`)
        } else {
          const keys = new Set(a.columns.map(c => c.key))
          const ids = new Set<string>()
          for (const r of a.rows) {
            if (ids.has(r.id)) out.push(`${where}: row id "${r.id}" is used twice`)
            ids.add(r.id)
            if (r.element && !elementById.has(r.element)) out.push(`${where}: no element "${r.element}"`)
            for (const k of Object.keys(r.cells)) if (!keys.has(k)) out.push(`${where}: row ${r.id} has no column "${k}"`)
          }
        }
      }
    }
  }
  return out
}
