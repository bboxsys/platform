// The invitation token in the console's own addresses. A link carries it in
// the fragment, which a browser sends to no server and puts in no Referer.
// The page it opens moves it into the state of the history entry.
import type { LocationQuery, RouteLocationNormalizedLoaded, RouteLocationRaw } from 'vue-router'

// The key of history.state that holds the token of the invitation page.
const STATE_KEY = 'invitation'

// inviteLink answers the address that opens the invitation of token on the
// console at origin.
export function inviteLink(origin: string, token: string): string {
  return `${origin}/invite/accept#token=${encodeURIComponent(token)}`
}

// inviteTokenIn answers the token a location carries, or ''. The query form
// is the one of an e-mailed link.
export function inviteTokenIn(to: Pick<RouteLocationNormalizedLoaded, 'hash' | 'query'>): string {
  // The router hands the fragment over decoded.
  if (to.hash.startsWith('#token=')) return to.hash.slice('#token='.length)
  return typeof to.query.token === 'string' ? to.query.token : ''
}

// withoutInviteToken answers the same location with no token in it, and the
// token in the entry's state.
export function withoutInviteToken(to: Pick<RouteLocationNormalizedLoaded, 'path' | 'query'>, token: string): RouteLocationRaw {
  const query: LocationQuery = { ...to.query }
  delete query.token
  return { path: to.path, query, hash: '', state: { [STATE_KEY]: token } }
}

// heldInviteToken answers the token the current history entry holds, or ''.
export function heldInviteToken(): string {
  const held = (window.history.state as Record<string, unknown> | null)?.[STATE_KEY]
  return typeof held === 'string' ? held : ''
}
