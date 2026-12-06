import { shallowRef } from 'vue'
import type { IdentityName } from '@bboxsys/ui'
import { identitiesApi, identityNamesMax } from '@/api/admin'
import { identityLabel } from '@/lib/spend'

// useIdentityNames names the identities a page shows as stored: a user's
// store id {accountID}:{email}, or the public key of an agent or a service,
// which nobody can read. A view collects every identity on the page and
// calls resolve once when its data has loaded: one request for all of them
// (GET /api/v1/identity-names), never one per row, and later calls ask only
// for identities not asked before. label is the name where one is known and
// today's display (identityLabel) otherwise, so a failed request changes
// nothing on the page; the raw identity stays in the tooltip and the
// inspector.
export function useIdentityNames() {
  const names = shallowRef(new Map<string, IdentityName>())
  const asked = new Set<string>()

  async function resolve(ids: Iterable<string | undefined | null>): Promise<void> {
    const fresh: string[] = []
    for (const id of ids) {
      if (id && !asked.has(id)) {
        asked.add(id)
        fresh.push(id)
      }
    }
    if (!fresh.length) return
    try {
      const answers: IdentityName[] = []
      for (let i = 0; i < fresh.length; i += identityNamesMax) {
        answers.push(...await identitiesApi.names(fresh.slice(i, i + identityNamesMax)))
      }
      const next = new Map(names.value)
      for (const a of answers) next.set(a.identity, a)
      names.value = next
    } catch {
      // Silent: the page keeps today's display, and the next resolve asks
      // again.
      for (const id of fresh) asked.delete(id)
    }
  }

  // The identity's entry when it is known to be someone.
  function lookup(id?: string | null): IdentityName | undefined {
    const n = id ? names.value.get(id) : undefined
    return n && n.kind !== 'unknown' && n.name ? n : undefined
  }

  function label(id?: string | null): string {
    return lookup(id)?.name ?? identityLabel(id ?? undefined)
  }

  return { resolve, lookup, label }
}
