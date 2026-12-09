import { describe, expect, it } from 'vitest'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'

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
})
