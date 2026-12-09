// Sign-in through an identity provider: Google (the admin's preconfigured
// connection) or an account's OIDC connection. The console asks the admin
// for the provider's address with a POST, so an invitation token travels in
// a request body and never in a URL, then navigates to the address. The
// provider sends the browser back to the console: Google to its OAuth
// callback page with code and state, OIDC to return_to with the session in
// the fragment.
import { request } from './http'
import type { LoginResponse, SignInAuthorizeRequest, SignInAuthorizeResponse } from '../types/admin'

// The sessionStorage key of a sign-in this tab started: the state of the
// provider's address, '' when it names none. The callback page checks it.
export const SIGN_IN_STATE_KEY = 'bboxsys.oauth.state'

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

// beginSignIn checks the address an authorize route answered, records in
// this tab that a sign-in is under way (with the address's state, which
// the Google callback compares), and answers the address to navigate to.
// Anything but an absolute http or https address is refused.
export function beginSignIn(res: SignInAuthorizeResponse | undefined): string {
  let u: URL
  try {
    u = new URL(res?.url ?? '')
  } catch {
    throw new Error('The sign-in address is not valid.')
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') throw new Error('The sign-in address is not valid.')
  sessionStorage.setItem(SIGN_IN_STATE_KEY, u.searchParams.get('state') ?? '')
  return u.href
}

// pendingSignIn answers the state this tab recorded when it started a
// sign-in, or null when it started none.
export function pendingSignIn(): string | null {
  return sessionStorage.getItem(SIGN_IN_STATE_KEY)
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

// decodeBase64URL decodes unpadded base64url (Go's RawURLEncoding) to a
// UTF-8 string.
function decodeBase64URL(s: string): string {
  const b64 = s.replace(/-/g, '+').replace(/_/g, '/')
  const binary = atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4))
  const bytes = Uint8Array.from(binary, c => c.charCodeAt(0))
  return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
}
