// The pure parts of AliasList.vue: a long list of gateway aliases as a
// count with the number of each type, and the aliases grouped by type.

// The order types are shown in; any other type follows, by name.
const TYPE_ORDER = ['messages', 'chat', 'embedding', 'rerank']
const UNKNOWN = 'other'

function typeRank(t: string): number {
  const i = TYPE_ORDER.indexOf(t)
  return i < 0 ? TYPE_ORDER.length : i
}

function byType(a: string, b: string): number {
  return typeRank(a) - typeRank(b) || a.localeCompare(b)
}

export interface AliasGroup {
  type: string
  names: string[]
}

// aliasGroups are the aliases by type, in TYPE_ORDER, each sorted; an
// alias with no known type (one since removed from the gateway) is under
// "other", last.
export function aliasGroups(names: string[], types: Record<string, string>): AliasGroup[] {
  const m = new Map<string, string[]>()
  for (const n of names) {
    const t = types[n] || UNKNOWN
    const list = m.get(t) ?? []
    list.push(n)
    m.set(t, list)
  }
  return [...m.entries()]
    .sort(([a], [b]) => (a === UNKNOWN ? 1 : b === UNKNOWN ? -1 : byType(a, b)))
    .map(([type, list]) => ({ type, names: list.sort() }))
}

export interface AliasSummary {
  // label is "19 aliases", or "All 19 aliases" when the list holds every
  // alias the gateway has.
  label: string
  // types is "5 messages, 8 chat, 4 embedding, 2 rerank"; empty when no
  // type is known.
  types: string
}

export function aliasSummary(names: string[], types: Record<string, string>, total = 0): AliasSummary {
  const n = names.length
  const all = total > 0 && n === total && names.every(a => a in types)
  const label = `${all ? 'All ' : ''}${n} ${n === 1 ? 'alias' : 'aliases'}`
  const groups = aliasGroups(names, types)
  const known = groups.some(g => g.type !== UNKNOWN)
  return { label, types: known ? groups.map(g => `${g.names.length} ${g.type}`).join(', ') : '' }
}
