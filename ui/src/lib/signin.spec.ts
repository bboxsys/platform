import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { SIGN_IN_STATE_KEY, SIGN_IN_TTL_MS, beginSignIn, endSignIn, googleAuthorize, oidcAuthorize, pendingSignIn, readSignInFragment } from './signin'

const TOKEN = 'made-up-invitation-token'

function okJSON(body: unknown): Response {
  return { ok: true, status: 200, headers: new Headers(), text: async () => JSON.stringify(body) } as unknown as Response
}

function encodeFragment(v: unknown): string {
  const bytes = new TextEncoder().encode(JSON.stringify(v))
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

describe('the authorize routes', () => {
  let fetchMock: ReturnType<typeof vi.fn>
  beforeEach(() => {
    fetchMock = vi.fn(async () => okJSON({ url: 'https://idp.example.com/auth?state=s1' }))
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => vi.unstubAllGlobals())

  it('sends the invitation token in the body of a POST to Google, never in the URL', async () => {
    const res = await googleAuthorize('', { invite_token: TOKEN })
    expect(res.url).toBe('https://idp.example.com/auth?state=s1')
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/api/v1/oauth/google/authorize')
    expect(init.method).toBe('POST')
    expect(JSON.parse(String(init.body))).toEqual({ invite_token: TOKEN })
    expect((init.headers as Headers).get('Authorization')).toBeNull()
  })

  it('sends an empty body when there is no invitation', async () => {
    await googleAuthorize('https://admin.example.com')
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('https://admin.example.com/api/v1/oauth/google/authorize')
    expect(JSON.parse(String(init.body))).toEqual({})
  })

  it('posts to the OIDC connection by its slug, escaped as one segment', async () => {
    await oidcAuthorize('', 'acme/x?y', { invite_token: TOKEN, return_to: '/oauth/callback' })
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/api/v1/oidc/acme%2Fx%3Fy/authorize')
    expect(url).not.toContain(TOKEN)
    expect(init.method).toBe('POST')
    expect(JSON.parse(String(init.body))).toEqual({ invite_token: TOKEN, return_to: '/oauth/callback' })
  })
})

describe('beginSignIn', () => {
  beforeEach(() => sessionStorage.clear())

  it('records the address state and answers the address', () => {
    expect(beginSignIn({ url: 'https://idp.example.com/auth?client_id=c&state=abc' })).toBe('https://idp.example.com/auth?client_id=c&state=abc')
    expect(pendingSignIn()).toEqual({ state: 'abc', nonce: '' })
    endSignIn()
    expect(pendingSignIn()).toBeNull()
  })

  it('records a sign-in without a state as the empty state, with its nonce', () => {
    beginSignIn({ url: 'https://idp.example.com/auth' }, 'n1')
    expect(pendingSignIn()).toEqual({ state: '', nonce: 'n1' })
  })

  it('forgets a sign-in older than its lifetime', () => {
    beginSignIn({ url: 'https://idp.example.com/auth?state=abc' })
    expect(pendingSignIn(Date.now() + SIGN_IN_TTL_MS - 1000)).toEqual({ state: 'abc', nonce: '' })
    expect(pendingSignIn(Date.now() + SIGN_IN_TTL_MS + 1000)).toBeNull()
  })

  it('treats a record it did not write as no sign-in', () => {
    sessionStorage.setItem(SIGN_IN_STATE_KEY, 'abc')
    expect(pendingSignIn()).toBeNull()
    sessionStorage.setItem(SIGN_IN_STATE_KEY, JSON.stringify({ state: 'abc' }))
    expect(pendingSignIn()).toBeNull()
  })

  it.each([
    ['javascript:alert(1)'],
    ['data:text/html,x'],
    ['/relative/path'],
    [''],
  ])('refuses %j and records nothing', url => {
    expect(() => beginSignIn({ url })).toThrow()
    expect(pendingSignIn()).toBeNull()
  })

  it('refuses an answer without a url', () => {
    expect(() => beginSignIn(undefined)).toThrow()
  })
})

describe('readSignInFragment', () => {
  const session = {
    user: { account_id: 'ACCT', email: 'ana@example.com', firstname: 'Ána' },
    token: 'made-up-jwt',
    activity: {},
    service_endpoints: {},
    is_super_admin: false,
  }

  it('decodes the session the OIDC callback encodes (unpadded base64url JSON)', () => {
    const got = readSignInFragment('#session=' + encodeFragment(session))
    expect(got).toEqual({ session })
  })

  it('reads an error without keeping its text', () => {
    expect(readSignInFragment('#oidc_error=invalid+or+expired+invitation')).toEqual({ error: true })
  })

  it('answers null for any other hash', () => {
    expect(readSignInFragment('')).toBeNull()
    expect(readSignInFragment('#section-2')).toBeNull()
  })

  it.each([
    ['not base64', '#session=%%%'],
    ['not JSON', '#session=' + btoa('nope')],
    ['no token', '#session=' + encodeFragment({ user: { account_id: 'A' } })],
    ['no user', '#session=' + encodeFragment({ token: 't' })],
  ])('treats a session that is %s as an error', (_, hash) => {
    expect(readSignInFragment(hash)).toEqual({ error: true })
  })
})

// No route takes an invitation token in its path or
// query string. The admin console's source names invite_token only as a
// body field of the authorize routes (through this module), never as a
// query parameter or in a URL.
describe('the admin console sends no invitation token in a URL', () => {
  const root = resolve(import.meta.dirname, '../../../admin/ui/src')

  function sources(dir: string): string[] {
    return readdirSync(dir).flatMap(name => {
      const p = join(dir, name)
      if (statSync(p).isDirectory()) return name === 'ui' ? [] : sources(p)
      return /\.(ts|vue)$/.test(name) ? [p] : []
    })
  }

  it.skipIf(!existsSync(root))('names invite_token nowhere but in a POST body', () => {
    const files = sources(root)
    expect(files.length).toBeGreaterThan(10)
    const offending: string[] = []
    for (const f of files) {
      const text = readFileSync(f, 'utf8')
      if (/query\s*:\s*\{[^}]*invite_token/.test(text) || /[?&]invite_token=/.test(text)) offending.push(f)
    }
    expect(offending).toEqual([])
  })

  // The GET authorize forms answer 410 from platform v0.41.0: the console
  // starts a sign-in through googleAuthorize and oidcAuthorize alone, and
  // shows or links no authorize address of its own.
  it.skipIf(!existsSync(root))('names no authorize route of its own', () => {
    const offending = sources(root).filter(f => /\/authorize\b/.test(readFileSync(f, 'utf8')))
    expect(offending).toEqual([])
  })
})
