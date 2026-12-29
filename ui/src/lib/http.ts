import { ref } from 'vue'
import { reportReadOnlyRefusal } from './readOnlyRefusal'

// Number of in-flight requests; the app shell renders the global progress
// bar from this. Nothing else should show its own loading bar.
export const outstanding = ref(0)

export class HttpError extends Error {
  status: number
  body: string
  // The answer's headers, when there was an answer.
  headers?: Headers

  constructor(status: number, body: string, message?: string, headers?: Headers) {
    super(message ?? `${status}: ${body || 'request failed'}`)
    this.status = status
    this.body = body
    this.headers = headers
  }

  // The wait the answer's Retry-After asks for, in whole seconds, or
  // undefined when it names none.
  get retryAfter(): number | undefined {
    return retryAfterSeconds(this.headers?.get('Retry-After') ?? null)
  }

  get json(): unknown {
    try {
      return JSON.parse(this.body)
    } catch {
      return undefined
    }
  }
}

// retryAfterSeconds reads a Retry-After value, delay-seconds or an HTTP
// date, as whole seconds from now (never below 0). Anything else is
// undefined.
export function retryAfterSeconds(value: string | null, now: number = Date.now()): number | undefined {
  const v = value?.trim()
  if (!v) return undefined
  if (/^\d+$/.test(v)) return Number(v)
  // An HTTP date names its day and month; Date.parse alone would read
  // "-5" as a year.
  if (!/^[A-Za-z]{3},/.test(v)) return undefined
  const at = Date.parse(v)
  if (Number.isNaN(at)) return undefined
  return Math.max(0, Math.ceil((at - now) / 1000))
}

export interface RequestAuth {
  token?: string
  accountId?: string
  basic?: { email: string; password: string }
  // token was made for the one service it is sent to (authFor of the session
  // store). A 401 to it says nothing of the session, and ends none.
  bound?: boolean
  // Other credentials for the same service, after it refused these; null
  // when there are none. Asked once for a request.
  renew?: () => Promise<RequestAuth | null>
}

// BOUND_REQUIRED is the message of the 403 of a service that takes a user's
// token only when it was made for it.
const BOUND_REQUIRED = 'a token made for this service is required'

// wantsOther reports whether the service refused the token for what it is
// and not for whose it is: nothing ran, and the request may go again.
function wantsOther(status: number, body: string, auth: RequestAuth): boolean {
  if (status === 401) return !!auth.bound
  if (status !== 403 || auth.bound) return false
  try {
    const j = JSON.parse(body) as { message?: unknown } | null
    return typeof j?.message === 'string' && j.message.startsWith(BOUND_REQUIRED)
  } catch {
    return false
  }
}

// A handler apps register to react to an expired/invalid session. It fires when
// a bearer-authenticated request returns 401 (a basic-auth login returning 401
// is a wrong password, not an expired session, so it does not fire). Apps use
// it to clear the session and redirect to the login page.
type UnauthorizedHandler = () => void
let onUnauthorized: UnauthorizedHandler | undefined

export function setUnauthorizedHandler(fn: UnauthorizedHandler | undefined): void {
  onUnauthorized = fn
}

export interface RequestOptions extends RequestInit {
  auth?: RequestAuth
  json?: unknown
  query?: Record<string, string | number | boolean | undefined>
}

// utf8Base64 base64-encodes a string via its UTF-8 bytes. btoa alone only
// accepts Latin-1 and throws on characters like "é" or emoji, which would make
// basic-auth login fail for otherwise valid passwords.
function utf8Base64(s: string): string {
  const bytes = new TextEncoder().encode(s)
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary)
}

// Note: request() attaches the auth token/credentials to whatever URL it is
// given. Only call it with first-party API base URLs, never with a URL that
// originates from server data or user input, or the bearer token would be sent
// to that origin.
function buildHeaders(auth: RequestAuth | undefined, hasJSON: boolean): Headers {
  const h = new Headers()
  if (hasJSON) h.set('Content-Type', 'application/json')
  if (auth?.token) {
    h.set('Authorization', `Bearer ${auth.token}`)
    if (auth.accountId) h.set('X-Blackbox-AccountID', auth.accountId)
  } else if (auth?.basic) {
    h.set('Authorization', `Basic ${utf8Base64(`${auth.basic.email}:${auth.basic.password}`)}`)
  }
  return h
}

export function withQuery(url: string, query?: RequestOptions['query']): string {
  if (!query) return url
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    // Only undefined means "omit"; an empty string is a real value (e.g.
    // clearing a server-side filter) and is sent as k=.
    if (v !== undefined) p.set(k, String(v))
  }
  const qs = p.toString()
  return qs ? `${url}${url.includes('?') ? '&' : '?'}${qs}` : url
}

// send runs the request and answers the response with its body read as
// text. A status outside 2xx is an HttpError carrying the body and the
// headers.
async function send(url: string, opts: RequestOptions): Promise<{ res: Response; text: string }> {
  const { json, query, headers: extraHeaders, ...init } = opts
  let auth = init.auth
  delete init.auth
  const once = async (): Promise<{ res: Response; text: string }> => {
    const headers = buildHeaders(auth, json !== undefined)
    if (extraHeaders) new Headers(extraHeaders).forEach((v, k) => headers.set(k, v))
    const res = await fetch(withQuery(url, query), {
      ...init,
      headers,
      body: json !== undefined ? JSON.stringify(json) : init.body,
    })
    return { res, text: await res.text() }
  }
  outstanding.value++
  try {
    let { res, text } = await once()
    if (!res.ok && auth?.renew && wantsOther(res.status, text, auth)) {
      const other = await auth.renew()
      if (other) {
        auth = other
        ;({ res, text } = await once())
      }
    }
    if (!res.ok) {
      // Only a bearer-authenticated 401 signals an expired session; a basic-auth
      // login 401 is a failed sign-in and must not trigger a logout/redirect.
      // A 429 or a 403 (a sign-in limit, a locked account) never does.
      // Nor does one to a token made for the service: the session is the admin
      // server's to end.
      if (res.status === 401 && auth?.token && !auth.bound) onUnauthorized?.()
      reportReadOnlyRefusal(res.status, text, auth?.token)
      throw new HttpError(res.status, text, undefined, res.headers)
    }
    return { res, text }
  } finally {
    outstanding.value--
  }
}

export async function request<T>(url: string, opts: RequestOptions = {}): Promise<T> {
  const { res, text } = await send(url, opts)
  if (!text) return undefined as T
  try {
    return JSON.parse(text) as T
  } catch {
    // A 2xx response with a non-JSON body (e.g. a proxy returning an HTML
    // error page) should surface as a clear HttpError, not a raw SyntaxError.
    throw new HttpError(res.status, text, 'expected a JSON response but received a non-JSON body', res.headers)
  }
}

// A text answer with its headers, for a route that answers a file.
export interface TextResponse {
  text: string
  headers: Headers
}

// requestText is request for an answer that is not JSON (a credentials
// file): the body as it came, and the headers that name it.
export async function requestText(url: string, opts: RequestOptions = {}): Promise<TextResponse> {
  const { res, text } = await send(url, opts)
  return { text, headers: res.headers }
}
