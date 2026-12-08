import type { APIToken, APITokenInput, APITokenMetadata } from '../types/admin'

// Where a stored credential's secret is sent. The admin refuses an update
// that changes any of these without the secret (400, "the secret is
// required to change where it is sent", with the fields named), so a form
// asks for the secret again before it sends such a change. The fields and
// their order are those of the admin's destinationChanges.

function metadataIsZero(m?: APITokenMetadata): boolean {
  if (!m) return true
  return !m.resource_type && !m.resource_id && !m.resource_name && !m.endpoint && Object.keys(m.tags ?? {}).length === 0
}

// secretDestinationChanges names the fields of the destination that input
// would change on stored, as the admin applies an update: an empty id keeps
// the stored one, and a metadata block is replaced whole unless it is empty.
// Empty when nothing moves, or when stored has no secret to move.
export function secretDestinationChanges(stored: APIToken, input: APITokenInput): string[] {
  if (!stored.has_token) return []
  const id = input.id || stored.id
  const before = stored.metadata ?? {}
  const after = metadataIsZero(input.metadata) ? before : (input.metadata ?? {})
  const out: string[] = []
  if ((id ?? '') !== (stored.id ?? '')) out.push('id')
  if ((after.resource_type ?? '') !== (before.resource_type ?? '')) out.push('metadata.resource_type')
  if ((after.endpoint ?? '') !== (before.endpoint ?? '')) out.push('metadata.endpoint')
  const bt = before.tags ?? {}
  const at = after.tags ?? {}
  if ((at.ai_provider ?? '') !== (bt.ai_provider ?? '')) out.push('metadata.tags.ai_provider')
  const oidc = [...new Set([...Object.keys(bt), ...Object.keys(at)])].filter(k => k.startsWith('oidc_')).sort()
  for (const k of oidc) {
    if (bt[k] !== at[k]) out.push(`metadata.tags.${k}`)
  }
  return out
}
