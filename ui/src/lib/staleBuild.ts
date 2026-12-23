// A page of a console is loaded the first time it is opened. After an
// upgrade the files of the build before are gone from the server, so a tab
// opened before it cannot load a page it has not visited yet: the import
// fails, the router drops the navigation, and the click does nothing. The
// way out is the new build: load the address that was asked for from the
// server, once.

// What browsers say when a module, or the style sheet Vite loads with it,
// cannot be fetched: Chrome, Firefox, Safari, and Vite's own preload.
const FAILED_LOADS = [
  'Failed to fetch dynamically imported module',
  'error loading dynamically imported module',
  'Importing a module script failed',
  'Unable to preload CSS',
]

// isFailedPageLoad says whether err is a page's file that could not be
// loaded, and not an error of the page's own code.
export function isFailedPageLoad(err: unknown): boolean {
  const message = err instanceof Error ? err.message : typeof err === 'string' ? err : ''
  return FAILED_LOADS.some(text => message.includes(text))
}

// The reload is tried once for an address within this time: a file that is
// missing from the new build too, or a server that is down, must not turn
// into a loop of reloads.
export const RELOAD_AGAIN_AFTER_MS = 60_000
const STORAGE_KEY = 'bboxsys.staleBuildReload'

interface Reloaded { path: string; at: number }

// mayReload says whether path may be loaded from the server now, given the
// last reload on record (the stored JSON, or null).
export function mayReload(path: string, stored: string | null, now: number): boolean {
  if (!stored) return true
  try {
    const last = JSON.parse(stored) as Reloaded
    return last.path !== path || now - last.at >= RELOAD_AGAIN_AFTER_MS
  } catch {
    return true
  }
}

export interface StaleBuildDeps {
  storage: Pick<Storage, 'getItem' | 'setItem'>
  now: () => number
  load: (path: string) => void
}

// onRouterError is what the router calls when a navigation failed: for a
// page file that could not be loaded it loads the address from the server,
// which answers the build it runs now. It returns whether it did.
export function onRouterError(err: unknown, fullPath: string, deps: StaleBuildDeps): boolean {
  if (!isFailedPageLoad(err)) return false
  let stored: string | null = null
  try {
    stored = deps.storage.getItem(STORAGE_KEY)
  } catch {
    // Storage that cannot be read counts as no reload on record.
  }
  if (!mayReload(fullPath, stored, deps.now())) return false
  try {
    deps.storage.setItem(STORAGE_KEY, JSON.stringify({ path: fullPath, at: deps.now() } satisfies Reloaded))
  } catch {
    // Without storage nothing can remember the reload, so nothing guards
    // against a loop: leave the page as it is.
    return false
  }
  deps.load(fullPath)
  return true
}

// The part of a vue-router Router this needs.
export interface ErrorRouter {
  onError(handler: (err: unknown, to: { fullPath: string }) => unknown): unknown
}

// recoverFromStaleBuild has router load an address from the server when
// the page file it needs is gone. A console calls it once, where it makes
// its router:
//
//	export const router = createRouter({ history: createWebHistory(), routes })
//	recoverFromStaleBuild(router)
export function recoverFromStaleBuild(router: ErrorRouter): void {
  router.onError((err, to) => {
    onRouterError(err, to.fullPath, {
      storage: window.sessionStorage,
      now: () => Date.now(),
      load: path => window.location.assign(path),
    })
  })
}
