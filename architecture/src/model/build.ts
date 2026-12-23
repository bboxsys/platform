// Short constructors for the module files, so a view reads as a list.
import type { Fact, GraphNode, Message, MessageKind, Relation, Status } from './types'

// Nodes in a zone: `inZone('z-process', 'admin', 'controller')`.
export function inZone(zone: string, ...ids: string[]): GraphNode[] {
  return ids.map(id => ({ id, zone }))
}

export function nodes(...ids: string[]): GraphNode[] {
  return ids.map(id => ({ id }))
}

export function rel(
  id: string, from: string, to: string, label: string, summary: string,
  extra: { status?: Status; facts?: Fact[]; flip?: boolean } = {},
): Relation {
  return { id, from, to, label, summary, ...extra }
}

function message(kind: MessageKind) {
  return (from: string, to: string, label: string, summary: string, facts?: Fact[]): Message =>
    ({ from, to, label, summary, kind, facts })
}

// The messages of a sequence. `call` asks and waits, `reply` answers,
// `send` does not wait, and `self` is a participant's own work.
export const call = message('call')
export const reply = message('reply')
export const send = message('async')

export function self(who: string, label: string, summary: string, facts?: Fact[]): Message {
  return { from: who, to: who, label, summary, kind: 'call', facts }
}

export function fact(label: string, value: string, mono = false): Fact {
  return mono ? { label, value, mono } : { label, value }
}
