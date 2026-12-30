import { HttpError, request, type RequestAuth, type RequestOptions } from './http'
import type { APIKeyCreated, APIKeyDeleted, APIKeyInput, APIKeyServices, APIKeyView } from '../types/admin'

// The browser half of the admin server's API key routes (platform
// docs/DEVELOPER.md, "API keys"), for any SPA that signs in with the session
// store. Every call needs a sign-in's token: a key never lists, makes or
// revokes keys. The client keeps nothing; the secret is in the answer of a
// create and nowhere else.

export interface APIKeysClientOptions {
  // The admin server's base URL ('' for same-origin).
  base: () => string
  // The session's credentials: bearer and account.
  auth: () => RequestAuth
}

// accountId is for a super administrator: the account to work on instead of
// its own.
export interface APIKeysAccountOptions {
  accountId?: string
}

export interface APIKeysClient {
  // The caller's own keys, oldest first.
  mine: () => Promise<APIKeyView[]>
  // The services a key may be made for; none where the host named none, and
  // from an admin server without the route (405: it has DELETE there).
  services: () => Promise<APIKeyServices>
  // A key for the caller's own identity. 409 when it holds 20 already.
  createMine: (input: APIKeyInput) => Promise<APIKeyCreated>
  // Every key of the account, its services' included (administrators).
  ofAccount: (opts?: APIKeysAccountOptions) => Promise<APIKeyView[]>
  // The keys of one service (administrators).
  ofService: (serviceId: string, opts?: APIKeysAccountOptions) => Promise<APIKeyView[]>
  createForService: (serviceId: string, input: APIKeyInput, opts?: APIKeysAccountOptions) => Promise<APIKeyCreated>
  // Revokes a key: its holder, or an administrator of its account.
  remove: (id: string) => Promise<APIKeyDeleted>
}

export function createAPIKeysClient(opts: APIKeysClientOptions): APIKeysClient {
  function call<T>(path: string, o: RequestOptions = {}): Promise<T> {
    return request<T>(`${opts.base()}${path}`, { auth: opts.auth(), ...o })
  }
  const list = (path: string, o?: APIKeysAccountOptions) =>
    call<APIKeyView[] | null>(path, { query: accountQuery(o) }).then(keys => keys ?? [])
  const servicePath = (id: string) => `/api/v1/services/${encodeURIComponent(id)}/apikeys`
  return {
    mine: () => list('/api/v1/apikeys'),
    services: () => call<APIKeyServices>('/api/v1/apikeys/services').then(
      a => ({ services: Array.isArray(a?.services) ? a.services : [], proposed: a?.proposed }),
      (e) => {
        if (e instanceof HttpError && (e.status === 404 || e.status === 405)) return { services: [] }
        throw e
      }),
    createMine: input => call<APIKeyCreated>('/api/v1/apikeys', { method: 'POST', json: input }),
    ofAccount: o => list('/api/v1/accounts/me/apikeys', o),
    ofService: (id, o) => list(servicePath(id), o),
    createForService: (id, input, o) =>
      call<APIKeyCreated>(servicePath(id), { method: 'POST', json: input, query: accountQuery(o) }),
    remove: id => call<APIKeyDeleted>(`/api/v1/apikeys/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  }
}

function accountQuery(o?: APIKeysAccountOptions): RequestOptions['query'] {
  return { account_id: o?.accountId || undefined }
}
