// The server's answer to a viewer's write: 403 with {"result": "error",
// "message": "read only"}. The rule is the role on record at the request, so
// the answer says what the caller's roles are now. Not in the barrel: the
// session store listens, and what sends a bearer (http.ts, the assistant's
// stream, the API explorer) reports.

export function isReadOnlyRefusal(status: number, body: string): boolean {
  if (status !== 403) return false
  try {
    const j = JSON.parse(body) as { result?: unknown; message?: unknown } | null
    return j?.result === 'error' && j.message === 'read only'
  } catch {
    return false
  }
}

type Listener = (token: string) => void
const listeners = new Set<Listener>()

// onReadOnlyRefusal calls fn with the bearer of each write refused so, and
// answers the function that stops it.
export function onReadOnlyRefusal(fn: Listener): () => void {
  listeners.add(fn)
  return () => { listeners.delete(fn) }
}

export function reportReadOnlyRefusal(status: number, body: string, token?: string): void {
  if (token && isReadOnlyRefusal(status, body)) listeners.forEach(fn => fn(token))
}
