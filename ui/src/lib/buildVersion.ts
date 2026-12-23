import { computed, onBeforeUnmount, onMounted, ref } from 'vue'

// The release the product behind a console runs: GET /api/v1/version on the
// console's own origin (platform server.VersionHandler; the admin answers it
// too), without a sign-in and never cached.
//
// A console is part of the binary it was loaded from, so the version read
// when the page loads is the version of the console in this tab. Read again
// later, it is the version the server runs now: when the two differ, the
// tab was left open across an upgrade and a reload brings the new console.
export interface RunningVersion {
  version: string
  commit?: string
  built?: string
}

export const VERSION_PATH = '/api/v1/version'

// runningVersion reads it from base ('' is the page's own origin), or
// answers null when it cannot be read: a server older than the route, one
// whose host named no version, one on its way up. A console then shows no
// version.
export async function runningVersion(base = ''): Promise<RunningVersion | null> {
  try {
    const res = await fetch(`${base}${VERSION_PATH}`, { cache: 'no-store', headers: { Accept: 'application/json' } })
    if (!res.ok) return null
    const body: unknown = await res.json()
    if (!body || typeof body !== 'object') return null
    const { version, commit, built } = body as Record<string, unknown>
    if (typeof version !== 'string' || !version) return null
    return {
      version,
      commit: typeof commit === 'string' && commit ? commit : undefined,
      built: typeof built === 'string' && built ? built : undefined,
    }
  } catch {
    return null
  }
}

// sameRelease says whether two answers name one build. The commit decides
// when both have one, since a build outside a release keeps its version.
export function sameRelease(a: RunningVersion, b: RunningVersion): boolean {
  if (a.version !== b.version) return false
  return !a.commit || !b.commit || a.commit === b.commit
}

// versionDetail is the tooltip of a version: its commit, shortened, and
// when it was built. Empty when the server said neither.
export function versionDetail(v: RunningVersion): string {
  const parts: string[] = []
  if (v.commit) parts.push(`Commit ${v.commit.slice(0, 12)}`)
  if (v.built) parts.push(`built ${v.built}`)
  return parts.join(', ')
}

// versionWatch keeps the version the page loaded with and the one the
// server runs now. check reads again; a read that fails changes nothing.
export function versionWatch(read: () => Promise<RunningVersion | null> = runningVersion) {
  const loaded = ref<RunningVersion | null>(null)
  const running = ref<RunningVersion | null>(null)
  const newer = computed(() =>
    loaded.value && running.value && !sameRelease(loaded.value, running.value) ? running.value : null)

  async function check() {
    const v = await read()
    if (!v) return
    if (!loaded.value) loaded.value = v
    running.value = v
  }

  return { loaded, running, newer, check }
}

// How often an open page asks, beside each time it comes back into view.
export const VERSION_CHECK_MS = 5 * 60_000

// useRunningVersion is versionWatch for the life of a component: read at
// once, when the page comes back into view, and every few minutes. base is
// the server to ask, '' for the page's own origin.
export function useRunningVersion(base = '') {
  const watch = versionWatch(() => runningVersion(base))
  let timer: ReturnType<typeof setInterval> | undefined

  function whenVisible() {
    if (document.visibilityState === 'visible') void watch.check()
  }

  onMounted(() => {
    void watch.check()
    document.addEventListener('visibilitychange', whenVisible)
    timer = setInterval(whenVisible, VERSION_CHECK_MS)
  })
  onBeforeUnmount(() => {
    document.removeEventListener('visibilitychange', whenVisible)
    if (timer) clearInterval(timer)
  })

  return watch
}
