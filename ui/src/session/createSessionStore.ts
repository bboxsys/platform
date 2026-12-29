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

// withoutSecrets is the user without an identity seed or a stored token,
// whatever the answer carried: an admin server before v0.39.0 answered
// both, and neither belongs in the browser's storage. The session's own
// token is StoredSession.token, not a field of the user.
function withoutSecrets(u: User): User {
  const { seed: _seed, token: _token, ...rest } = u as User & { seed?: unknown; token?: unknown }
  return rest as User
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

    async function readEndpoints() {
      try {
        endpoints.value = await request<Record<string, ServiceEndpoint>>(`${adminBase?.() ?? ''}/serviceendpoints/`)
        bootstrapped.value = true
      } catch {
        // keep the endpoints saved with the session, if any
      }
    }

    // The first read of the map on this page, which authFor waits for: the
    // map saved with the session may be from before a service was moved.
    let firstRead: Promise<void> | undefined

    async function bootstrapEndpoints() {
      if (bootstrapped.value) return
      const read = readEndpoints()
      firstRead ??= read
      await read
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
    // it; auth is for the admin server alone.
    async function authFor(kind: string): Promise<RequestAuth> {
      if (!session.value?.token) return auth.value
      if (!bootstrapped.value) await (firstRead ?? bootstrapEndpoints())
      return credentials(kind)
    }

    async function credentials(kind: string): Promise<RequestAuth> {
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

    // authForURL is authFor for a caller that has a service's address.
    async function authForURL(url: string): Promise<RequestAuth> {
      if (session.value?.token && !bootstrapped.value) await (firstRead ?? bootstrapEndpoints())
      const at = Object.entries(endpoints.value).find(([, ep]) => {
        const base = ep.url.replace(/^ws/, 'http').replace(/\/+$/, '')
        return !!ep.audience && (url === base || url.startsWith(`${base}/`))
      })
      return at ? authFor(at[0]) : auth.value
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
      if (Object.keys(eps).length) endpoints.value = eps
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
      session, endpoints, user, accountId, isSuperAdmin, isTenantAdmin, canAdminister, isViewer, canWrite, isAuthenticated, auth,
      endpoint, authFor, authForURL, loginBase, bootstrapEndpoints, login, adopt, logout, signOutEverywhere, changePassword, patchUser, refreshUser, applyTheme,
    }
  })
}

// SessionStore is the instance type returned by the store created above, for
// components that receive the store as a prop.
export type SessionStore = ReturnType<ReturnType<typeof createSessionStore>>
