import { describe, expect, it } from 'vitest'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { ssoLabel } from './signin'

// A user of an account's OIDC connection signs in again without an
// invitation: the login page starts the connection's sign-in (the POST
// form, through oauthApi.oidc) when its address names the connection
// (/login?sso={slug}), the link the identity provider tab gives.
describe('an OIDC sign-in outside an invitation', () => {
  const root = resolve(import.meta.dirname, '../../../admin/ui/src')

  function sources(dir: string): string[] {
    return readdirSync(dir).flatMap(name => {
      const p = join(dir, name)
      if (statSync(p).isDirectory()) return name === 'ui' ? [] : sources(p)
      return /\.(ts|vue)$/.test(name) ? [p] : []
    })
  }

  it.skipIf(!existsSync(root))('is started by some view besides InviteAcceptView', () => {
    const starters = sources(root)
      .filter(f => /oauthApi\.oidc\(/.test(readFileSync(f, 'utf8')))
      .map(f => relative(root, f))
    expect(starters.filter(f => !f.endsWith('InviteAcceptView.vue'))).not.toEqual([])
  })

  it.skipIf(!existsSync(root))('is offered by the login page for the connection its link names', () => {
    const login = readFileSync(join(root, 'views/LoginView.vue'), 'utf8')
    expect(login).toMatch(/route\.query\.sso/)
    expect(login).toMatch(/oauthApi\.oidcConfigBySlug\(/)
    expect(login).toMatch(/oauthApi\.oidc\(/)
    const tab = readFileSync(join(root, 'views/account/IdentityProviderTab.vue'), 'utf8')
    expect(tab).toMatch(/path: '\/login', query: \{ sso:/)
  })

  it.skipIf(!existsSync(root))('names the account on the buttons that start it', () => {
    for (const view of ['views/LoginView.vue', 'views/InviteAcceptView.vue']) {
      const src = readFileSync(join(root, view), 'utf8')
      expect(src, view).toMatch(/ssoLabel\(/)
      expect(src, view).not.toMatch(/>Continue with single sign-on</)
    }
  })

  it.skipIf(!existsSync(root))('gives the Login URL of the connection as saved, and only while it is enabled', () => {
    const tab = readFileSync(join(root, 'views/account/IdentityProviderTab.vue'), 'utf8')
    const login = tab.slice(tab.indexOf('const loginUrl'), tab.indexOf('\n)', tab.indexOf('const loginUrl')))
    expect(login).toMatch(/saved\.value/)
    expect(login).toMatch(/\.enabled/)
    expect(login).not.toMatch(/form\./)
  })
})

describe('ssoLabel', () => {
  it('names the account and the provider', () => {
    expect(ssoLabel({ account_name: 'Acme', issuer_host: 'idp.example.com' })).toBe('Continue with single sign-on to Acme (idp.example.com)')
    expect(ssoLabel({ account_name: ' Acme ' })).toBe('Continue with single sign-on to Acme')
    expect(ssoLabel({ issuer_host: 'idp.example.com' })).toBe('Continue with single sign-on (idp.example.com)')
  })
  it('falls back to the plain label for an admin before v0.41.0', () => {
    expect(ssoLabel({})).toBe('Continue with single sign-on')
    expect(ssoLabel(null)).toBe('Continue with single sign-on')
  })
})
