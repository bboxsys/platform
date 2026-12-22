import { describe, it, expect, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { reactive } from 'vue'
import LoginCard from './LoginCard.vue'
import { HttpError } from '../lib/http'
import type { SessionStore } from '../session/createSessionStore'

// A minimal stand-in for the Pinia store: only what LoginCard touches.
function fakeSession(loginImpl: (email: string, password: string) => Promise<void>, loginUrl = 'https://admin.example:8901') {
  return reactive({
    endpoint: (kind: string) => (kind === 'login_service' ? loginUrl : ''),
    bootstrapEndpoints: vi.fn().mockResolvedValue(undefined),
    login: vi.fn(loginImpl),
  }) as unknown as SessionStore
}

async function fillAndSubmit(wrapper: ReturnType<typeof mount>) {
  await wrapper.find('#email').setValue('  me@example.com ')
  await wrapper.find('#password').setValue('pw')
  await wrapper.find('form').trigger('submit')
  await flushPromises()
}

describe('LoginCard', () => {
  it('bootstraps endpoints, signs in with a trimmed email, and emits success', async () => {
    const session = fakeSession(async () => {})
    const wrapper = mount(LoginCard, { props: { session, title: 'My App', description: 'Sign in' } })
    expect(session.bootstrapEndpoints).toHaveBeenCalled()
    expect(wrapper.text()).toContain('My App')
    expect(wrapper.text()).toContain('Sign in')

    await fillAndSubmit(wrapper)
    expect(session.login).toHaveBeenCalledWith('me@example.com', 'pw')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('shows the login service URL under the form', () => {
    const wrapper = mount(LoginCard, { props: { session: fakeSession(async () => {}), title: 'T' } })
    expect(wrapper.find('[data-slot="login-service"]').text()).toBe('https://admin.example:8901')
  })

  it('hides the footer when no login service is known', () => {
    const wrapper = mount(LoginCard, { props: { session: fakeSession(async () => {}, ''), title: 'T' } })
    expect(wrapper.find('[data-slot="login-service"]').exists()).toBe(false)
  })

  it('maps 401 and 403 to friendly messages and passes other errors through', async () => {
    for (const [err, msg] of [
      [new HttpError(401, ''), 'Email or password is incorrect.'],
      [new HttpError(403, ''), 'This account is locked. Ask an administrator to unlock it.'],
      [new Error('Login service URL is not available.'), 'Login service URL is not available.'],
    ] as const) {
      const wrapper = mount(LoginCard, { props: { session: fakeSession(async () => { throw err }), title: 'T' } })
      await fillAndSubmit(wrapper)
      expect(wrapper.find('[data-slot="login-error"]').text()).toBe(msg)
      expect(wrapper.emitted('success')).toBeUndefined()
    }
  })

  it('shows a 429 and a locked 403 with the wait read from Retry-After', async () => {
    const limited = (status: number, retryAfter?: string) =>
      new HttpError(status, '', undefined, new Headers(retryAfter === undefined ? {} : { 'Retry-After': retryAfter }))
    for (const [err, msg] of [
      [limited(429, '30'), 'Too many sign-in attempts. Try again in 30 seconds.'],
      [limited(429, '1'), 'Too many sign-in attempts. Try again in 1 second.'],
      [limited(429, '61'), 'Too many sign-in attempts. Try again in 2 minutes.'],
      [limited(429), 'Too many sign-in attempts. Try again later.'],
      [limited(403, '900'), 'This account is locked after too many failed sign-ins. Try again in 15 minutes.'],
      [limited(403, '60'), 'This account is locked after too many failed sign-ins. Try again in 1 minute.'],
    ] as const) {
      const wrapper = mount(LoginCard, { props: { session: fakeSession(async () => { throw err }), title: 'T' } })
      await fillAndSubmit(wrapper)
      expect(wrapper.find('[data-slot="login-error"]').text()).toBe(msg)
      expect(wrapper.emitted('success')).toBeUndefined()
      // The form stays usable for the next try.
      expect(wrapper.find('button[type="submit"]').attributes('disabled')).toBeUndefined()
    }
  })

  it('offers the OAuth button only when enabled and emits oauth', async () => {
    const session = fakeSession(async () => {})
    const off = mount(LoginCard, { props: { session, title: 'T' } })
    expect(off.text()).not.toContain('Continue with Google')

    const on = mount(LoginCard, { props: { session, title: 'T', oauthEnabled: true, oauthLabel: 'Continue with Acme' } })
    const btn = on.findAll('button').find(b => b.text() === 'Continue with Acme')
    expect(btn).toBeDefined()
    await btn!.trigger('click')
    expect(on.emitted('oauth')).toHaveLength(1)
  })

  it('renders a logo image or the logo slot', () => {
    const session = fakeSession(async () => {})
    const img = mount(LoginCard, { props: { session, title: 'T', logo: '/logo.svg', logoAlt: 'Mark' } })
    expect(img.find('img').attributes('src')).toBe('/logo.svg')
    expect(img.find('img').attributes('alt')).toBe('Mark')

    const slot = mount(LoginCard, { props: { session, title: 'T' }, slots: { logo: '<svg data-test="icon" />' } })
    expect(slot.find('[data-test="icon"]').exists()).toBe(true)
    expect(slot.find('img').exists()).toBe(false)
  })
})

describe('LoginCard single sign-on', () => {
  // happy-dom does not expose localStorage: a Map stands in.
  const kept = new Map<string, string>()
  const storage = {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => { kept.set(k, v) },
    removeItem: (k: string) => { kept.delete(k) },
    clear: () => kept.clear(),
  }

  function stub(fetchMock: unknown) {
    vi.unstubAllGlobals()
    vi.stubGlobal('localStorage', storage)
    vi.stubGlobal('fetch', fetchMock)
  }

  function ssoSession() {
    return reactive({
      endpoint: () => 'https://admin.example',
      loginBase: () => 'https://admin.example',
      bootstrapEndpoints: vi.fn().mockResolvedValue(undefined),
      login: vi.fn(),
    }) as unknown as SessionStore
  }

  function answer(body: unknown) {
    return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }

  async function mounted(search: string, config: unknown, props: Record<string, unknown> = { sso: true }) {
    kept.clear()
    sessionStorage.clear()
    window.history.replaceState(null, '', `/login${search}`)
    const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
      const url = String(input instanceof Request ? input.url : input)
      if (url.includes('/api/v1/oidc/config')) return answer(config)
      if (url.includes('/authorize')) return answer({ url: 'https://idp.example/authorize?state=s1' })
      return new Response('', { status: 404 })
    })
    stub(fetchMock)
    const wrapper = mount(LoginCard, { props: { session: ssoSession(), title: 'T', ...props } })
    await flushPromises()
    return { wrapper, fetchMock }
  }

  it('offers the connection the address names, with a short label and the account in the tooltip', async () => {
    const { wrapper, fetchMock } = await mounted('?sso=lab', { enabled: true, slug: 'lab', account_name: 'Home', issuer_host: 'id.example' })
    const button = wrapper.find('[data-slot="login-sso"]')
    expect(button.exists()).toBe(true)
    expect(button.text()).toBe('Single sign-on')
    expect(button.attributes('title')).toBe('Continue with single sign-on to Home (id.example)')
    expect(String(fetchMock.mock.calls[0][0])).toContain('https://admin.example/api/v1/oidc/config?slug=lab')
  })

  it('offers nothing unless asked to, for a disabled connection, or without a slug', async () => {
    const enabled = { enabled: true, slug: 'lab' }
    expect((await mounted('?sso=lab', enabled, {})).wrapper.find('[data-slot="login-sso"]').exists()).toBe(false)
    expect((await mounted('?sso=lab', { enabled: false })).wrapper.find('[data-slot="login-sso"]').exists()).toBe(false)
    const none = await mounted('', enabled)
    expect(none.wrapper.find('[data-slot="login-sso"]').exists()).toBe(false)
    expect(none.fetchMock).not.toHaveBeenCalled()
  })

  it('starts the sign-in, records it for the callback page, and remembers the connection', async () => {
    const { wrapper, fetchMock } = await mounted('?sso=lab', { enabled: true, slug: 'lab' })
    const assign = vi.spyOn(window.location, 'assign').mockImplementation(() => {})
    await wrapper.find('[data-slot="login-sso"]').trigger('click')
    await flushPromises()
    const post = fetchMock.mock.calls.find(c => String(c[0]).includes('/authorize'))!
    const body = JSON.parse(String((post[1] as RequestInit).body))
    expect(body.return_to).toMatch(/^\/oauth\/callback\?signin=[0-9a-f]{32}$/)
    expect(assign).toHaveBeenCalledWith('https://idp.example/authorize?state=s1')
    expect(JSON.parse(sessionStorage.getItem('bboxsys.oauth.state')!).nonce).toBe(body.return_to.split('signin=')[1])
    expect(kept.get('bboxsys.sso')).toBe('lab')
    assign.mockRestore()
  })

  it('offers a remembered connection on the plain login page, and forgets one that is gone', async () => {
    kept.clear()
    window.history.replaceState(null, '', '/login')
    kept.set('bboxsys.sso', 'lab')
    stub(vi.fn(async () => answer({ enabled: true, slug: 'lab' })))
    let wrapper = mount(LoginCard, { props: { session: ssoSession(), title: 'T', sso: true } })
    await flushPromises()
    expect(wrapper.find('[data-slot="login-sso"]').exists()).toBe(true)

    stub(vi.fn(async () => answer({ enabled: false })))
    wrapper = mount(LoginCard, { props: { session: ssoSession(), title: 'T', sso: true } })
    await flushPromises()
    expect(wrapper.find('[data-slot="login-sso"]').exists()).toBe(false)
    expect(kept.has('bboxsys.sso')).toBe(false)
    vi.unstubAllGlobals()
  })
})
