import { computed, onScopeDispose, ref, watch } from 'vue'
import { defineStore } from 'pinia'
import { useDark } from '@vueuse/core'
import { HttpError, request, type RequestAuth } from '../lib/http'
import { onReadOnlyRefusal } from '../lib/readOnlyRefusal'
import type { LoginResponse, RevokeSessionsResponse, ServiceEndpoint, ServiceToken, User } from '../types/admin'

export interface StoredSession {
  user: User
  token: string
  accountId: string
  isSuperAdmin: boolean
  // Base URL the token was issued by; '' means same-origin.
  loginService: string
  serviceEndpoints: Record<string, ServiceEndpoint>
}

export interface SessionStoreOptions {
  // localStorage key. Each app uses its own so sessions never leak between
  // apps that happen to share an origin during development.
  storageKey: string
  // Base URL of the admin server when the SPA talks to it directly, as the
  // admin console does ('' for same-origin, or VITE_ADMIN_URL in development).
  // Leave unset for SPAs served by another service: the store then discovers
  // the login service from /serviceendpoints/ on its own origin.
  adminBase?: () => string
  // Name used in the error shown when no login service URL can be found.
  serverName?: string
  // Pinia store id. Defaults to 'session'.
  id?: string
}

// How often an open page reads the endpoint map again, beside each time it
// comes back into view: as often as VersionLabel asks for the version.
const MAP_CHECK_MS = 5 * 60_000
// How long requests wait for such a read, and how soon after one that failed
// the next request asks again.
const MAP_WAIT_MS = 5_000
const MAP_RETRY_MS = 15_000

// withoutSecrets is the user without an identity seed or a stored token,
// whatever the answer carried: an admin server before v0.39.0 answered
// both, and neither belongs in the browser's storage. The session's own
// token is StoredSession.token, not a field of the user.
function withoutSecrets(u: User): User {
  const { seed: _seed, token: _token, ...rest } = u as User & { seed?: unknown; token?: unknown }
  return rest as User
}

// policyOrigin is what a console's Content-Security-Policy says of a service's
// address: its origin when it is https or wss (the server's EndpointOrigins),
// and '' for any other, which no policy names, and for one of the page's own
// host, which every policy allows.
function policyOrigin(url: string): string {
  try {
    const u = new URL(url.trim())
    return (u.protocol === 'https:' || u.protocol === 'wss:') && u.host !== window.location.host ? `${u.protocol}//${u.host}` : ''
  } catch {
    return ''
  }
}

// createSessionStore builds the Pinia session store every bboxsys SPA uses:
// login against the admin server with basic auth, the resulting NATS user JWT
// and account id as RequestAuth for API calls, the service endpoint map, and
// the user's saved theme preference. Apps wrap it once:
//
//   export const useSessionStore = createSessionStore({ storageKey: 'myapp.session' })
export function createSessionStore(opts: SessionStoreOptions) {
  const { storageKey, adminBase, serverName = 'admin', id = 'session' } = opts

  // load reads the stored session. One stored by an older kit can hold the
  // user's seed and stored token: both are removed and the session is
  // written back at once.
  function load(): StoredSession | null {
    let stored: StoredSession | null
    try {
      const raw = localStorage.getItem(storageKey)
      stored = raw ? (JSON.parse(raw) as StoredSession) : null
    } catch {
      return null
    }
    if (stored?.user && typeof stored.user === 'object' && ('seed' in stored.user || 'token' in stored.user)) {
      stored = { ...stored, user: withoutSecrets(stored.user) }
      try {
        localStorage.setItem(storageKey, JSON.stringify(stored))
      } catch {
        // storage unavailable; the cleaned session lives in memory only
      }
    }
    return stored
  }

  return defineStore(id, () => {
    const session = ref<StoredSession | null>(load())
    const endpoints = ref<Record<string, ServiceEndpoint>>(session.value?.serviceEndpoints ?? {})
    const bootstrapped = ref(false)
    const isDark = useDark()

    const user = computed(() => session.value?.user ?? null)
    const accountId = computed(() => session.value?.accountId ?? '')
    const isSuperAdmin = computed(() => session.value?.isSuperAdmin ?? false)
    const isAuthenticated = computed(() => !!session.value?.token)
    const isTenantAdmin = computed(() =>
      (user.value?.roles ?? []).some(r => r === 'administrator' || r === 'administrators'),
    )
    const canAdminister = computed(() => isSuperAdmin.value || isTenantAdmin.value)
    // A viewer reads only: the viewer role and neither user nor
    // administrator (the server's user.ReadOnly; it refuses the writes
    // itself, by the role on record at each request). A console hides or
    // disables what writes with canWrite.
    const isViewer = computed(() => {
      const roles = user.value?.roles ?? []
      const has = (role: string) => roles.some(r => r === role || r === role + 's')
      return has('viewer') && !has('user') && !has('administrator')
    })
    const canWrite = computed(() => isAuthenticated.value && !isViewer.value)

    const auth = computed<RequestAuth>(() => ({
      token: session.value?.token,
      accountId: session.value?.accountId,
    }))

    watch(session, s => {
      try {
        if (s) localStorage.setItem(storageKey, JSON.stringify(s))
        else localStorage.removeItem(storageKey)
      } catch {
        // storage unavailable; the session lives in memory only
      }
    }, { deep: true })

    function endpoint(kind: string): string {
      return endpoints.value[kind]?.url ?? ''
    }

    // The admin console knows its server; every other SPA finds the login
    // service through the endpoint map.
    function loginBase(): string {
      return adminBase ? adminBase() : endpoint('login_service')
    }

    // confirmed says that the map is this page's: read, or answered with a
    // sign-in, since it was loaded. One saved with the session may be from
    // before a service moved into a process of its own.
    let confirmed = false
    // When the map is to be read again.
    let due = 0
    // The reads of the map and the sign-ins that brought one, counted as they
    // begin, and the last of them whose map was taken.
    let begun = 0
    let taken = 0

    // take makes a map this page's, unless a later one is already. One that
    // says what is known changes nothing, so no view is drawn again for it.
    // It is as old as the moment it was asked for: the machine may have slept
    // before the answer was read.
    function take(map: Record<string, ServiceEndpoint>, turn: number, asked: number) {
      if (turn < taken) return
      taken = turn
      if (JSON.stringify(map) !== JSON.stringify(endpoints.value)) endpoints.value = map
      confirmed = true
      due = asked + MAP_CHECK_MS
    }

    // The kinds of the services this page cannot reach until it is loaded
    // again. The browser holds a page to the origins its
    // Content-Security-Policy named when it was loaded: those of the first map
    // read from the page's own server, which writes both. MovedServiceNotice
    // offers the reload. The map of a sign-in is another server's and can name
    // services the page's own never did, so it says nothing here, and neither
    // does the one saved with the session.
    //
    // The first map can be from after a move: the read at the page load failed,
    // or the browser opened the page from its own store, as it does with a tab
    // it brings back. Then the browser's word counts, that it refused the page
    // an origin (refused), for a service that the page's own server names there.
    const movedServices = ref<string[]>([])
    let policy: Set<string> | undefined
    let compared = 0
    let own: Record<string, ServiceEndpoint> = {}
    const refused = new Set<string>()

    function compare(map: Record<string, ServiceEndpoint>, turn: number) {
      if (turn < compared) return
      compared = turn
      policy ??= new Set(Object.values(map).map(ep => policyOrigin(ep.url)))
      own = map
      findMoved()
    }

    function findMoved() {
      const moved = Object.keys(own).filter(kind => {
        const origin = policyOrigin(own[kind].url)
        return origin && (!policy?.has(origin) || refused.has(origin))
      }).sort()
      if (moved.join() !== movedServices.value.join()) movedServices.value = moved
    }

    async function readEndpoints(signal?: AbortSignal) {
      const turn = ++begun
      const asked = Date.now()
      try {
        const map = await request<Record<string, ServiceEndpoint>>(`${adminBase?.() ?? ''}/serviceendpoints/`, { signal })
        // The admin server answers an empty map when it cannot read its
        // store: that is no news of the services this page knows.
        if (confirmed && !Object.keys(map).length && Object.keys(endpoints.value).length) throw new Error('empty')
        take(map, turn, asked)
        compare(map, turn)
        bootstrapped.value = true
      } catch {
        // keep the endpoints there are, of this page or saved with the session
        due = Date.now() + MAP_RETRY_MS
      }
    }

    // The first read of the map on this page, which authFor waits for.
    let firstRead: Promise<void> | undefined

    async function bootstrapEndpoints() {
      if (bootstrapped.value) return
      const read = readEndpoints()
      firstRead ??= read
      await read
    }

    // readAgain reads the map again after a read that failed, twice at most
    // and once for all who wait. The next request to a service tries again.
    let again: Promise<void> | undefined
    function readAgain(): Promise<void> {
      again ??= (async () => {
        for (const wait of [250, 1000]) {
          await new Promise(done => setTimeout(done, wait))
          if (!confirmed) await readEndpoints()
          if (confirmed) return
        }
      })().finally(() => { again = undefined })
      return again
    }

    // A service may move while the page is open. So the map is read again when
    // the page comes back into view and every few minutes, and a request made
    // meanwhile waits for that read (confirm). A request that comes first, as
    // it can on the way back into view or after the machine slept, begins the
    // read itself (old). A read that fails leaves the map as it is.
    const page = typeof document === 'undefined' ? undefined : document
    const outOfView = () => page?.visibilityState === 'hidden'
    // The page was out of view at the last read, or has been since.
    let wasAway = outOfView()
    const old = () => (wasAway && !outOfView()) || Date.now() >= due

    let refreshing: Promise<void> | undefined
    function refresh(): Promise<void> {
      refreshing ??= (async () => {
        wasAway = outOfView()
        const wait = new AbortController()
        const timer = setTimeout(() => wait.abort(), MAP_WAIT_MS)
        await readEndpoints(wait.signal)
        clearTimeout(timer)
      })().finally(() => { refreshing = undefined })
      return refreshing
    }

    if (page) {
      const look = () => {
        if (outOfView()) wasAway = true
        else if (firstRead || confirmed) void refresh() // an app that uses no map reads none
      }
      const onRefusal = (e: SecurityPolicyViolationEvent) => {
        const origin = e.effectiveDirective === 'connect-src' && e.disposition === 'enforce' && policyOrigin(e.blockedURI)
        if (!origin || refused.has(origin)) return
        // One the policy names was refused for where it redirects to.
        if (e.originalPolicy.split(/[\s;]+/).includes(origin)) return
        refused.add(origin)
        findMoved()
      }
      page.addEventListener('visibilitychange', look)
      page.addEventListener('securitypolicyviolation', onRefusal)
      const timer = setInterval(look, MAP_CHECK_MS)
      onScopeDispose(() => {
        page.removeEventListener('visibilitychange', look)
        page.removeEventListener('securitypolicyviolation', onRefusal)
        clearInterval(timer)
      })
    }

    // confirm waits for the map of this page, unless what is known without
    // it is enough once the first read has failed, and for one that is not
    // old. A read that was on its way when the page went out of view may
    // bring a map from before that, so what it brought is looked at again.
    // This ends: a read begun in view leaves nothing old, and neither does one
    // that failed.
    async function confirm(enough: () => boolean) {
      if (!confirmed) {
        await (firstRead ?? bootstrapEndpoints())
        if (!confirmed && !enough()) await readAgain()
      }
      while (confirmed && (refreshing || old())) await refresh()
    }

    const httpBase = (url: string) => url.replace(/^ws/, 'http').replace(/\/+$/, '')
    const under = (url: string, base: string) => url === base || url.startsWith(`${base}/`)

    // The base of the server that made the session's token; '' when the page
    // is that server's own.
    const issuer = () => httpBase(session.value?.loginService || adminBase?.() || '')

    // ofThePage reports whether an address is of the origin this page came
    // from, whose script holds the session as it is.
    function ofThePage(url: string): boolean {
      try {
        return new URL(httpBase(url), window.location.href).origin === window.location.origin
      } catch {
        return false
      }
    }

    // settled reports whether it is known what to send the service of a kind:
    // a token made for it, or the session's own to an address that is the
    // admin server's process: by the map of this page, or without one since
    // the token was made there or the page came from there.
    function settled(kind: string): boolean {
      const ep = endpoints.value[kind]
      return !!ep && (!!ep.audience || confirmed || ofThePage(ep.url) || httpBase(ep.url) === issuer())
    }

    // ours is that for an address that is none of the map's.
    function ours(url: string): boolean {
      const made = issuer()
      return ofThePage(url) || (!!made && under(httpBase(url), made))
    }

    function unsettled(what: string): Error {
      return new Error(confirmed
        ? `The list of services has no ${what}.`
        : 'The list of services could not be read. Try again in a moment.')
    }

    // The tokens made for a service apart, by audience, of the session's
    // token they were made with. In memory alone.
    interface Bound { of: string; token: string; fresh: number; last: number }
    const bound = new Map<string, Bound>()
    const making = new Map<string, Promise<string>>()

    // boundToken answers a token for the audience, made with the session's
    // own at the admin server when there is none, or half of its life is
    // over. While the admin server does not answer, the one in hand is used
    // until shortly before its end.
    function boundToken(audience: string): Promise<string> {
      const own = session.value?.token ?? ''
      const have = bound.get(audience)
      const now = Date.now()
      if (have?.of === own && now < have.fresh) return Promise.resolve(have.token)
      const key = `${audience} ${own}`
      const already = making.get(key)
      if (already) return already
      const made = (async () => {
        try {
          const res = await request<ServiceToken>(`${sessionBase()}/api/v1/service-tokens`, {
            method: 'POST', auth: auth.value, json: { audience },
          })
          const life = res.expires_in * 1000
          bound.set(audience, { of: own, token: res.token, fresh: now + life / 2, last: now + life - Math.min(30_000, life / 2) })
          return res.token
        } catch (e) {
          const refused = e instanceof HttpError && e.status >= 400 && e.status < 500 && e.status !== 429
          if (!refused && have?.of === own && Date.now() < have.last) return have.token
          bound.delete(audience)
          throw e
        } finally {
          making.delete(key)
        }
      })()
      making.set(key, made)
      return made
    }

    // authFor answers the credentials to send the service of an endpoint
    // kind: the session's own, or for a service that is a process apart (an
    // endpoint with an audience) a token made for it, which no other service
    // and not the admin server take. Every request to a service goes through
    // it; auth is for the admin server alone. The session's own goes to no
    // address that a map read on this page does not give (settled): it
    // rejects while the map cannot be read, and for a kind that is not in
    // it. A map that is old is read again first (confirm).
    async function authFor(kind: string): Promise<RequestAuth> {
      if (!session.value?.token) return auth.value
      await confirm(() => settled(kind))
      return credentials(kind)
    }

    async function credentials(kind: string): Promise<RequestAuth> {
      if (!settled(kind)) throw unsettled(kind)
      const audience = endpoints.value[kind]?.audience
      if (!audience) return { ...auth.value, renew: () => other(kind) }
      return { token: await boundToken(audience), accountId: accountId.value, bound: true, renew: () => other(kind) }
    }

    // other answers what to send instead of what the service refused: the
    // map is read again, since the service may have moved, and a token is
    // made anew. Null when that is the session's own token still.
    async function other(kind: string): Promise<RequestAuth | null> {
      const audience = endpoints.value[kind]?.audience
      if (audience) bound.delete(audience)
      await readEndpoints()
      if (!session.value?.token) return null
      const next = await credentials(kind)
      return next.bound || audience ? next : null
    }

    // kindAt is the kind of the service an address is of: the one with the
    // longest base above it, and of two with one base the one with an
    // audience.
    function kindAt(url: string): string | undefined {
      let at: { kind: string; base: string; audience: boolean } | undefined
      for (const [kind, ep] of Object.entries(endpoints.value)) {
        const base = httpBase(ep.url)
        if (!base || !under(httpBase(url), base)) continue
        const audience = !!ep.audience
        if (!at || base.length > at.base.length || (base === at.base && audience && !at.audience)) at = { kind, base, audience }
      }
      return at?.kind
    }

    // authForURL is authFor for a caller that has a service's address. An
    // address that is none of the map's gets the session's own only where it
    // is ours, or where no service is apart: then a host lists it itself.
    async function authForURL(url: string): Promise<RequestAuth> {
      if (!session.value?.token) return auth.value
      const known = () => {
        const kind = kindAt(url)
        return kind ? settled(kind) : ours(url)
      }
      await confirm(known)
      const kind = kindAt(url)
      if (kind) return credentials(kind)
      if (ours(url) || (confirmed && !Object.values(endpoints.value).some(ep => ep.audience))) return auth.value
      throw unsettled('service at this address')
    }

    async function login(email: string, password: string) {
      await bootstrapEndpoints()
      const base = loginBase()
      if (!adminBase && !base) {
        throw new Error(`Login service URL is not available. Is the ${serverName} server running?`)
      }
      const res = await request<LoginResponse>(`${base}/api/v1/login`, { auth: { basic: { email, password } } })
      adopt(res, base)
    }

    // adopt installs a login response obtained elsewhere (OAuth callback,
    // invitation acceptance) as the current session.
    function adopt(res: LoginResponse, loginService: string = loginBase()) {
      const eps = res.service_endpoints ?? {}
      if (Object.keys(eps).length) {
        take(eps, ++begun, Date.now())
      }
      session.value = {
        user: withoutSecrets(res.user),
        token: res.token,
        accountId: res.user.account_id,
        isSuperAdmin: !!res.is_super_admin,
        loginService,
        serviceEndpoints: endpoints.value,
      }
      applyTheme()
    }

    function logout() {
      session.value = null
    }

    // The base the session's token came from; '' is same-origin.
    function sessionBase(): string {
      return session.value?.loginService || loginBase()
    }

    // signOutEverywhere ends every session of the signed-in user (POST
    // users/me/revoke-sessions: tokens issued before now are refused, in
    // every browser and tool), then this one. On a failure the session is
    // kept and the error thrown, so the user can try again.
    async function signOutEverywhere(): Promise<RevokeSessionsResponse> {
      const res = await request<RevokeSessionsResponse>(`${sessionBase()}/api/v1/users/me/revoke-sessions`, {
        method: 'POST',
        auth: auth.value,
      })
      logout()
      return res
    }

    // changePassword changes the signed-in user's password. The admin ends
    // every session of the user on a change, this one included, so a
    // success signs out here too: the app shows its login card.
    async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
      await request<unknown>(`${sessionBase()}/api/v1/users/me/password`, {
        method: 'PUT',
        auth: auth.value,
        json: { current_password: currentPassword, new_password: newPassword },
      })
      logout()
    }

    function patchUser(patch: Partial<User>) {
      if (session.value) session.value.user = { ...session.value.user, ...patch }
    }

    // refreshUser reads the signed-in user's own record as it is now (GET
    // users/me) and takes its roles and its super administrator flag over,
    // so a role given or taken since the sign-in shows without a new one. A
    // console calls it once per page load, and may call it again when the
    // page comes back into view. It resolves false, changing nothing, when
    // nobody is signed in, the answer is not the session's own user, the
    // token changed meanwhile, or the server does not have the route (one
    // older than v0.54.0).
    async function refreshUser(): Promise<boolean> {
      const s = session.value
      if (!s?.token) return false
      try {
        const res = await request<{ user?: User; is_super_admin?: boolean }>(`${sessionBase()}/api/v1/users/me`, { auth: auth.value })
        const cur = session.value
        if (!cur || cur.token !== s.token || !res?.user || res.user.id !== cur.user.id) return false
        const themeBefore = cur.user.theme_preference ?? ''
        session.value = { ...cur, isSuperAdmin: !!res.is_super_admin, user: { ...cur.user, ...res.user } }
        // The saved theme is applied only when it changed on the record: a
        // refresh must not undo a theme the user picked on this page since.
        if ((res.user.theme_preference ?? '') !== themeBefore) applyTheme()
        return true
      } catch {
        return false
      }
    }

    // Between two refreshes the roles are those last read. A write refused
    // as a viewer's says them too: the caller holds viewer and neither user
    // nor administrator now, so the session takes that over and the controls
    // that write go at once. Only the refusal of this session's own token
    // counts.
    onScopeDispose(onReadOnlyRefusal(token => {
      const own = session.value?.token
      const mine = token === own || [...bound.values()].some(b => b.of === own && b.token === token)
      if (!session.value || !mine || (isViewer.value && !isSuperAdmin.value)) return
      session.value = { ...session.value, isSuperAdmin: false, user: { ...session.value.user, roles: ['viewer'] } }
    }))

    // The theme preference lives on the user record in the admin service.
    // 'system' and '' leave the browser preference alone.
    function applyTheme() {
      const t = user.value?.theme_preference
      if (t === 'dark') isDark.value = true
      else if (t === 'light') isDark.value = false
    }

    applyTheme()

    return {
      session, endpoints, user, accountId, isSuperAdmin, isTenantAdmin, canAdminister, isViewer, canWrite, isAuthenticated, auth, movedServices,
      endpoint, authFor, authForURL, loginBase, bootstrapEndpoints, login, adopt, logout, signOutEverywhere, changePassword, patchUser, refreshUser, applyTheme,
    }
  })
}

// SessionStore is the instance type returned by the store created above, for
// components that receive the store as a prop.
export type SessionStore = ReturnType<ReturnType<typeof createSessionStore>>
