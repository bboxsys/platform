import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createRouter, createWebHistory } from 'vue-router'
import { inviteLink } from '@/lib/invitation'
import InviteAcceptView from './InviteAcceptView.vue'

const api = vi.hoisted(() => ({ lookup: vi.fn(), redeem: vi.fn(), config: vi.fn(), oidcConfig: vi.fn(), google: vi.fn(), oidc: vi.fn() }))
vi.mock('@/api/admin', () => ({
  invitationsApi: { lookup: api.lookup, redeem: api.redeem },
  oauthApi: { config: api.config, oidcConfig: api.oidcConfig, google: api.google, oidc: api.oidc },
}))

const TOKEN = 'made-up+token/with=marks'

let w: VueWrapper | undefined
beforeEach(() => {
  setActivePinia(createPinia())
  window.history.replaceState(null, '', '/')
  for (const f of Object.values(api)) f.mockReset()
  api.lookup.mockResolvedValue({ email: 'ann@example.com', roles: ['user'], status: 'pending', account_id: 'A1', expires_at: '2030-01-01T00:00:00Z' })
  api.config.mockResolvedValue({ enabled: true })
  api.oidcConfig.mockResolvedValue({ enabled: true, slug: 'acme' })
  // Refused before the page leaves: what was sent is what is looked at.
  api.google.mockRejectedValue(new Error('not today'))
  api.oidc.mockRejectedValue(new Error('not today'))
})
afterEach(() => { w?.unmount(); w = undefined })

// open loads the page as the browser does: a router of its own over the
// address and the history entry there are.
async function open(address?: string) {
  w?.unmount()
  if (address) window.history.pushState(null, '', address)
  const router = createRouter({ history: createWebHistory(), routes: [{ path: '/invite/accept', component: InviteAcceptView }] })
  w = mount({ template: '<router-view />' }, { global: { plugins: [router] } })
  await router.isReady()
  await flushPromises()
  return router
}

async function press(label: string) {
  await w!.findAll('button').find(b => b.text().startsWith(label))!.trigger('click')
  await flushPromises()
}

describe('the invitation page', () => {
  it.each([
    ['a link of the console', new URL(inviteLink('http://admin.example', TOKEN)), ''],
    ['an e-mailed link', new URL(`http://admin.example/invite/accept?ref=email&token=${encodeURIComponent(TOKEN)}`), '?ref=email'],
  ])('takes the token of %s and leaves none in the address', async (_, link, search) => {
    await open(link.pathname + link.search + link.hash)
    expect(api.lookup.mock.calls).toEqual([[TOKEN]])
    expect(window.location.pathname + window.location.search + window.location.hash).toBe('/invite/accept' + search)

    await press('Continue with Google')
    expect(api.google.mock.calls).toEqual([[{ invite_token: TOKEN }]])
    await press('Continue with single sign-on')
    expect(api.oidc.mock.calls[0]![0]).toBe('acme')
    expect(api.oidc.mock.calls[0]![1]).toMatchObject({ invite_token: TOKEN })
    expect(api.oidc.mock.calls[0]![1].return_to).not.toContain('made-up')
  })

  it('still has the token after a reload', async () => {
    await open(`/invite/accept#token=${encodeURIComponent(TOKEN)}`)
    await open()
    expect(api.lookup.mock.calls).toEqual([[TOKEN], [TOKEN]])
    expect(w!.text()).toContain('Accept invitation')
  })

  it('takes a second link opened in the same tab', async () => {
    const router = await open('/invite/accept#token=first')
    await router.push('/invite/accept#token=second')
    await flushPromises()
    expect(api.lookup.mock.calls).toEqual([['first'], ['second']])
    expect(window.location.hash).toBe('')
  })

  it('says so when there is no token', async () => {
    await open('/invite/accept')
    expect(api.lookup).not.toHaveBeenCalled()
    expect(w!.text()).toContain('missing its invitation token')
  })
})

describe('inviteLink', () => {
  it('puts the token in the fragment alone', () => {
    const u = new URL(inviteLink('https://admin.example', TOKEN))
    expect(u.search).toBe('')
    expect(u.pathname).toBe('/invite/accept')
    expect(decodeURIComponent(u.hash)).toBe(`#token=${TOKEN}`)
  })
})
