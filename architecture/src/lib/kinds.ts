// How a kind and a status read on screen: the word for it, the token that
// colors it, and the utility classes for DOM elements. The canvas reads the
// same tokens through token().
import type { Kind, Status } from '@/model/types'

export const KIND_LABEL: Record<Kind, string> = {
  service: 'Service',
  agent: 'Model in the loop',
  store: 'Data store',
  external: 'Outside service',
  person: 'People and clients',
  zone: 'Boundary',
}

export const KIND_TOKEN: Record<Kind, string> = {
  service: '--kind-service',
  agent: '--kind-agent',
  store: '--kind-store',
  external: '--kind-neutral',
  person: '--kind-neutral',
  zone: '--kind-neutral',
}

// Icon color and the wash behind it, for an icon tile in the DOM.
export const KIND_TILE: Record<Kind, string> = {
  service: 'text-kind-service border-kind-service/40 bg-kind-service/10',
  agent: 'text-kind-agent border-kind-agent/40 bg-kind-agent/10',
  store: 'text-kind-store border-kind-store/40 bg-kind-store/10',
  external: 'text-kind-neutral border-kind-neutral/40 bg-kind-neutral/10',
  person: 'text-kind-neutral border-kind-neutral/40 bg-kind-neutral/10',
  zone: 'text-kind-neutral border-kind-neutral/40 bg-kind-neutral/10',
}

export const STATUS_LABEL: Record<Status, string> = {
  on: 'Always on',
  optional: 'Off until configured',
  planned: 'Planned',
}

// The kinds a legend lists, in the order the colors were validated.
export const LEGEND_KINDS: Kind[] = ['service', 'agent', 'store', 'external', 'person']
