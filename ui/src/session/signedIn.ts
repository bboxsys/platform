import type { StoredSession } from './createSessionStore'

// The sign-ins a browser keeps beside the one in use, for a user of two
// accounts who goes from one to the other (createSessionStore's `several`).
// The one in use is in the list too.

type Kept = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>

// signInOf names a sign-in: a user of an account. '' for none.
export function signInOf(s: StoredSession | null | undefined): string {
  return s?.token && s.accountId && s.user?.id ? `${s.accountId}|${s.user.id}` : ''
}

// signInRanOut says whether a session's token is past its time, by the
// token's own word. One that says nothing has not run out.
export function signInRanOut(s: StoredSession, now = Date.now()): boolean {
  try {
    const body = s.token.split('.')[1]!.replace(/-/g, '+').replace(/_/g, '/')
    const { exp } = JSON.parse(atob(body)) as { exp?: number }
    return typeof exp === 'number' && exp * 1000 <= now + 60_000
  } catch {
    return false
  }
}

export function readSignIns(storage: Kept, key: string): StoredSession[] {
  try {
    const list = JSON.parse(storage.getItem(key) ?? '[]') as unknown
    return Array.isArray(list) ? (list as StoredSession[]).filter(s => signInOf(s)) : []
  } catch {
    return []
  }
}

export function writeSignIns(storage: Kept, key: string, list: readonly StoredSession[]) {
  try {
    if (list.length) storage.setItem(key, JSON.stringify(list))
    else storage.removeItem(key)
  } catch {
    // storage unavailable: the browser keeps the one in use alone
  }
}

// withSignIn is the list with a session in it, in place of an older one of
// the same user of the same account.
export function withSignIn(list: readonly StoredSession[], s: StoredSession): StoredSession[] {
  const who = signInOf(s)
  if (!who) return [...list]
  return list.some(x => signInOf(x) === who) ? list.map(x => (signInOf(x) === who ? s : x)) : [...list, s]
}

export function withoutSignIn(list: readonly StoredSession[], who: string): StoredSession[] {
  return list.filter(x => signInOf(x) !== who)
}
