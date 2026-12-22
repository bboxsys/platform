// Sign-in through an identity provider: Google (the admin's preconfigured
// connection) or an account's OIDC connection. The console asks the admin
// for the provider's address with a POST, so an invitation token travels in
// a request body and never in a URL, then navigates to the address. The
// provider sends the browser back to the console: Google to its OAuth
// callback page with code and state, OIDC to return_to with the session in
// the fragment.
import { request } from './http'
import type { LoginResponse, OIDCPublicConfig, SignInAuthorizeRequest, SignInAuthorizeResponse } from '../types/admin'

// The sessionStorage key of a sign-in this tab started: the state of the
// provider's address ('' when it names none), the nonce of its return_to
// ('' for Google) and when it started. The callback page checks it.
export const SIGN_IN_STATE_KEY = 'bboxsys.oauth.state'

// SIGN_IN_TTL_MS is how long a sign-in this tab started stays pending: a
// little more than the admin's default state lifetime (10 minutes). A
// sign-in abandoned at the provider is forgotten after it.
export const SIGN_IN_TTL_MS = 15 * 60 * 1000

// The query parameter of return_to that carries the nonce.
const NONCE_PARAM = 'signin'

// A sign-in this tab started.
export interface PendingSignIn {
  state: string
  nonce: string
}

// googleAuthorize asks for Google's address (POST
// /api/v1/oauth/google/authorize). base is the admin's origin, '' when the
// console is served by it.
export function googleAuthorize(base: string, body: SignInAuthorizeRequest = {}): Promise<SignInAuthorizeResponse> {
  return request<SignInAuthorizeResponse>(`${base}/api/v1/oauth/google/authorize`, { method: 'POST', json: body })
}

// oidcAuthorize asks for the address of the OIDC connection named slug
// (POST /api/v1/oidc/{slug}/authorize).
export function oidcAuthorize(base: string, slug: string, body: SignInAuthorizeRequest = {}): Promise<SignInAuthorizeResponse> {
  return request<SignInAuthorizeResponse>(`${base}/api/v1/oidc/${encodeURIComponent(slug)}/authorize`, { method: 'POST', json: body })
}

// ssoLabel answers the label of the button that starts the sign-in of an
// OIDC connection: it names the connection's account and its identity
// provider's host, as GET /api/v1/oidc/config answers them, so that the
// page says whose sign-in a link starts.
export function ssoLabel(cfg: Pick<OIDCPublicConfig, 'account_name' | 'issuer_host'> | null | undefined): string {
  const account = cfg?.account_name?.trim()
  const host = cfg?.issuer_host?.trim()
  let label = 'Continue with single sign-on'
  if (account) label += ` to ${account}`
  if (host) label += ` (${host})`
  return label
}

// The label of the login page's single sign-on button. It is short so
// that it fits; ssoLabel, which names the account and the provider, is the
// button's tooltip.
export const SSO_BUTTON_LABEL = 'Single sign-on'

// Where an OIDC sign-in a login page started returns to: the route of the
// app's callback page (SignInCallback).
export const SSO_CALLBACK_PATH = '/oauth/callback'

// The localStorage key of the connection this browser last signed in
// through, so that the plain login page offers it again.
export const SSO_SLUG_KEY = 'bboxsys.sso'

// oidcConfig answers what GET /api/v1/oidc/config says of the connection
// named slug: whether it is enabled, its account and its provider's host.
export function oidcConfig(base: string, slug: string): Promise<OIDCPublicConfig> {
  return request<OIDCPublicConfig>(`${base}/api/v1/oidc/config`, { query: { slug } })
}

// rememberedSSO answers the slug rememberSSO kept, or ''.
export function rememberedSSO(): string {
  try {
    return localStorage.getItem(SSO_SLUG_KEY) ?? ''
  } catch {
    return ''
  }
}

// rememberSSO keeps slug for the next visit of the login page; '' forgets
// it.
export function rememberSSO(slug: string): void {
  try {
    if (slug) localStorage.setItem(SSO_SLUG_KEY, slug)
    else localStorage.removeItem(SSO_SLUG_KEY)
  } catch {
    // Storage is unavailable: the link still works.
  }
}

// startSSO starts the sign-in of the connection named slug at the admin at
// base and answers the provider's address to navigate to. The sign-in
// returns to callbackPath on the origin of the connection's redirect URI,
// so that URI must be on the origin of the page that calls this: a product
// console served apart from the admin has /api/v1/oidc/ forwarded to the
// admin on its own origin.
export async function startSSO(base: string, slug: string, callbackPath = SSO_CALLBACK_PATH): Promise<string> {
  const nonce = newSignInNonce()
  const res = await oidcAuthorize(base, slug, { return_to: signInReturnTo(callbackPath, nonce) })
  return beginSignIn(res, nonce)
}

// newSignInNonce answers a random value that binds an OIDC sign-in to this
// tab: it goes into return_to (signInReturnTo) and into the pending record
// (beginSignIn), and the callback page takes a session only when the two
// match. A link planted with a session of its own cannot know it.
export function newSignInNonce(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
}

// signInReturnTo answers the same-origin path with the nonce as its query.
export function signInReturnTo(path: string, nonce: string): string {
  return `${path}${path.includes('?') ? '&' : '?'}${NONCE_PARAM}=${encodeURIComponent(nonce)}`
}

// beginSignIn checks the address an authorize route answered, records in
// this tab that a sign-in is under way (with the address's state, which
// the Google callback compares, and the nonce of an OIDC return_to), and
// answers the address to navigate to. Anything but an absolute http or
// https address is refused.
export function beginSignIn(res: SignInAuthorizeResponse | undefined, nonce = ''): string {
  let u: URL
  try {
    u = new URL(res?.url ?? '')
  } catch {
    throw new Error('The sign-in address is not valid.')
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') throw new Error('The sign-in address is not valid.')
  const record = { state: u.searchParams.get('state') ?? '', nonce, at: Date.now() }
  sessionStorage.setItem(SIGN_IN_STATE_KEY, JSON.stringify(record))
  return u.href
}

// pendingSignIn answers the sign-in this tab started, or null when it
// started none, or one older than SIGN_IN_TTL_MS.
export function pendingSignIn(now = Date.now()): PendingSignIn | null {
  const raw = sessionStorage.getItem(SIGN_IN_STATE_KEY)
  if (raw === null) return null
  try {
    const r = JSON.parse(raw) as { state?: unknown; nonce?: unknown; at?: unknown }
    if (typeof r.state !== 'string' || typeof r.nonce !== 'string' || typeof r.at !== 'number') return null
    if (now < r.at || now - r.at > SIGN_IN_TTL_MS) return null
    return { state: r.state, nonce: r.nonce }
  } catch {
    return null
  }
}

// endSignIn forgets the sign-in this tab started.
export function endSignIn(): void {
  sessionStorage.removeItem(SIGN_IN_STATE_KEY)
}

// What the OIDC callback put in the fragment of return_to: a session, or
// an error. The error's text is the admin's and is not shown as it is: a
// link can carry any fragment.
export type SignInFragment = { session: LoginResponse } | { error: true }

// readSignInFragment reads a location hash ("#session=..." or
// "#oidc_error=..."). It answers null for any other hash. A session that
// does not decode, or that carries no token or user, is an error.
export function readSignInFragment(hash: string): SignInFragment | null {
  const params = new URLSearchParams(hash.startsWith('#') ? hash.slice(1) : hash)
  if (params.has('oidc_error')) return { error: true }
  const encoded = params.get('session')
  if (encoded === null) return null
  try {
    const session = JSON.parse(decodeBase64URL(encoded)) as LoginResponse
    if (!session || typeof session.token !== 'string' || !session.token || !session.user) return { error: true }
    return { session }
  } catch {
    return { error: true }
  }
}

// What the callback page does with a location: nothing (no sign-in
// fragment), take the session, or show that the sign-in failed or was not
// started in this tab.
export type SignInCallback = { session: LoginResponse } | { error: 'failed' | 'not-started' }

// takeSignInFragment reads the fragment of the callback page's location
// (hash and search) and ends the pending sign-in whenever there is one. A
// session is taken only when this tab has a pending sign-in whose nonce is
// the one in the location's query: a link can carry any fragment.
export function takeSignInFragment(hash: string, search: string, now = Date.now()): SignInCallback | null {
  const fragment = readSignInFragment(hash)
  if (!fragment) return null
  const pending = pendingSignIn(now)
  endSignIn()
  if ('error' in fragment) return { error: 'failed' }
  const nonce = new URLSearchParams(search).get(NONCE_PARAM)
  if (!pending || !pending.nonce || nonce !== pending.nonce) return { error: 'not-started' }
  return fragment
}

// decodeBase64URL decodes unpadded base64url (Go's RawURLEncoding) to a
// UTF-8 string.
function decodeBase64URL(s: string): string {
  const b64 = s.replace(/-/g, '+').replace(/_/g, '/')
  const binary = atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4))
  const bytes = Uint8Array.from(binary, c => c.charCodeAt(0))
  return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
}
