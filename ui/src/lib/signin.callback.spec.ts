// Brian's issue 0120: the OIDC callback's fragment on the admin console's
// OAuth callback page. A session is taken only when this tab started the
// sign-in that the nonce in return_to names.
import { beforeEach, describe, expect, it } from 'vitest'
import { SIGN_IN_TTL_MS, beginSignIn, newSignInNonce, pendingSignIn, signInReturnTo, takeSignInFragment } from './signin'

function encodeFragment(v: unknown): string {
  const bytes = new TextEncoder().encode(JSON.stringify(v))
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

const session = {
  user: { account_id: 'ACCT', email: 'ana@example.com' },
  token: 'made-up-session-token',
  is_super_admin: false,
  service_endpoints: {},
}

// A session made for an account of someone else's, carried by a link.
const planted = {
  user: { account_id: 'OTHER-ACCOUNT', email: 'other@example.com' },
  token: 'made-up-other-token',
  is_super_admin: true,
  service_endpoints: {},
}

const hashOf = (v: unknown) => '#session=' + encodeFragment(v)

// startOIDC does what the invitation page does: a nonce, return_to with
// it, and the pending record. It answers the query return_to carries.
function startOIDC(): string {
  const nonce = newSignInNonce()
  const returnTo = signInReturnTo('/oauth/callback', nonce)
  beginSignIn({ url: 'https://idp.example.com/auth?client_id=c&state=s1' }, nonce)
  return returnTo.slice(returnTo.indexOf('?'))
}

describe('takeSignInFragment', () => {
  beforeEach(() => sessionStorage.clear())

  it('takes the session of the sign-in this tab started, once', () => {
    const search = startOIDC()
    expect(takeSignInFragment(hashOf(session), search)).toEqual({ session })
    expect(pendingSignIn()).toBeNull()
    expect(takeSignInFragment(hashOf(session), search)).toEqual({ error: 'not-started' })
  })

  it('answers null and keeps the pending sign-in when there is no fragment', () => {
    startOIDC()
    expect(takeSignInFragment('', '')).toBeNull()
    expect(pendingSignIn()).not.toBeNull()
  })

  it('reads an error fragment and ends the sign-in', () => {
    const search = startOIDC()
    expect(takeSignInFragment('#oidc_error=x', search)).toEqual({ error: 'failed' })
    expect(pendingSignIn()).toBeNull()
  })

  it('refuses a planted fragment in a tab that started no sign-in', () => {
    expect(takeSignInFragment(hashOf(planted), '')).toEqual({ error: 'not-started' })
    expect(takeSignInFragment(hashOf(planted), '?signin=guess')).toEqual({ error: 'not-started' })
  })

  // A sign-in the user abandoned (Back from the identity provider) stays
  // pending: a link to /oauth/callback#session=... opened later in that tab
  // cannot carry its nonce.
  it('refuses a planted fragment after a sign-in the tab abandoned', () => {
    startOIDC()
    expect(takeSignInFragment(hashOf(planted), '')).toEqual({ error: 'not-started' })
    startOIDC()
    expect(takeSignInFragment(hashOf(planted), '?signin=guess')).toEqual({ error: 'not-started' })
  })

  // A pending Google sign-in has no nonce: an OIDC fragment never matches it.
  it('refuses an OIDC fragment while the pending sign-in is a Google one', () => {
    beginSignIn({ url: 'https://accounts.example.com/o/oauth2/auth?state=google-state' })
    expect(takeSignInFragment(hashOf(planted), '')).toEqual({ error: 'not-started' })
    beginSignIn({ url: 'https://accounts.example.com/o/oauth2/auth?state=google-state' })
    expect(takeSignInFragment(hashOf(planted), '?signin=')).toEqual({ error: 'not-started' })
  })

  it('refuses the session of a sign-in older than its lifetime', () => {
    const search = startOIDC()
    expect(takeSignInFragment(hashOf(session), search, Date.now() + SIGN_IN_TTL_MS + 1000)).toEqual({ error: 'not-started' })
  })
})

describe('the nonce', () => {
  it('is 128 random bits, new each time', () => {
    const a = newSignInNonce()
    expect(a).toMatch(/^[0-9a-f]{32}$/)
    expect(newSignInNonce()).not.toBe(a)
  })

  it('goes into return_to as its query, a same-origin path still', () => {
    expect(signInReturnTo('/oauth/callback', 'n1')).toBe('/oauth/callback?signin=n1')
    expect(signInReturnTo('/x?a=1', 'n1')).toBe('/x?a=1&signin=n1')
  })
})
