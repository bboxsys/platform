import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import ApiKeysCard from './ApiKeysCard.vue'
import type { SessionStore } from '../session/createSessionStore'
import type { APIKeyView } from '../types/admin'

const SECRET = 'bbk_' + 's'.repeat(43)

const key = (over: Partial<APIKeyView> = {}): APIKeyView => ({
  id: '00112233445566aa', name: 'ci', account_id: 'acct', identity: 'acct:me@example.com', kind: 'user', read_only: false,
  created_by: 'acct:me@example.com', created_at: '2026-01-02T12:00:00Z', ...over,
})

function fakeSession(over: Record<string, unknown> = {}) {
  return reactive({
    session: { loginService: 'https://admin.example.com' },
    loginBase: () => '',
    accountId: 'acct',
    user: { id: 'acct:me@example.com' },
    isAuthenticated: true,
    isViewer: false,
    auth: { token: 'jwt', accountId: 'acct' },
    ...over,
  }) as unknown as SessionStore
}

// A server that holds rows and answers a create with the secret.
let rows: APIKeyView[]
let calls: string[]
let onCreate: () => Promise<Response>
let onDelete: () => Response
let onServices: () => Response

beforeEach(() => {
  rows = [key()]
  calls = []
  onCreate = async () => new Response(JSON.stringify({ ...key({ id: 'ff', name: 'new' }), key: SECRET }), { status: 201 })
  onDelete = () => new Response(JSON.stringify({ id: rows[0]?.id, deleted: true }))
  onServices = () => new Response('404 page not found', { status: 404 })
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? 'GET'
    calls.push(`${method} ${url.replace('https://admin.example.com', '')} ${init.body ?? ''}`.trim())
    if (method === 'POST') return onCreate()
    if (method === 'DELETE') return onDelete()
    if (url.endsWith('/apikeys/services')) return onServices()
    return new Response(JSON.stringify(rows))
  }))
})
afterEach(() => {
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
})

async function mountCard(props: Record<string, unknown> = {}) {
  const w = mount(ApiKeysCard, { props: { session: fakeSession(), ...props }, attachTo: document.body })
  await flushPromises()
  return w
}
type Wrapper = Awaited<ReturnType<typeof mountCard>>

// The dialogs render in a portal on the body.
const inBody = <T extends HTMLElement>(selector: string) => document.body.querySelector(selector) as T | null
const slot = <T extends HTMLElement>(name: string) => inBody<T>(`[data-slot="${name}"]`)
async function type(name: string, text: string) {
  const input = slot<HTMLInputElement>(name)!
  input.value = text
  input.dispatchEvent(new Event('input', { bubbles: true }))
  await flushPromises()
}
async function openCreate(w: Wrapper) {
  await w.find('button[data-action="create"]').trigger('click')
  await flushPromises()
}
async function submit() {
  inBody<HTMLFormElement>('[role="dialog"] form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await flushPromises()
}

describe('ApiKeysCard', () => {
  it('lists the keys of each owner from its own route', async () => {
    const me = await mountCard()
    expect(calls).toEqual(['GET /api/v1/apikeys'])
    expect(me.text()).toContain('Read and write')
    expect(me.text()).not.toContain('Identity')
    me.unmount()

    calls = []
    const service = await mountCard({ owner: { kind: 'service', id: 'svc', accountId: 'b' } })
    expect(calls).toEqual(['GET /api/v1/services/svc/apikeys?account_id=b'])
    expect(service.find('button[data-action="create"]').exists()).toBe(true)
    service.unmount()

    calls = []
    const account = await mountCard({ owner: { kind: 'account' } })
    expect(calls).toEqual(['GET /api/v1/accounts/me/apikeys'])
    expect(account.text()).toContain('Identity')
    expect(account.text()).toContain('me@example.com')
    expect(account.find('button[data-action="create"]').exists()).toBe(false)
    account.unmount()
  })

  it('reads the list again for another owner, not for an equal one', async () => {
    const w = await mountCard({ owner: { kind: 'service', id: 'a' } })
    await w.setProps({ owner: { kind: 'service', id: 'a' } })
    await flushPromises()
    expect(calls).toHaveLength(1)
    await w.setProps({ owner: { kind: 'service', id: 'b' } })
    await flushPromises()
    expect(calls[1]).toBe('GET /api/v1/services/b/apikeys')
    w.unmount()
  })

  it('shows the secret once and drops it when the dialog closes', async () => {
    const setItem = vi.fn()
    vi.stubGlobal('localStorage', { getItem: () => null, setItem, removeItem: vi.fn() })
    const w = await mountCard()
    await openCreate(w)
    await type('api-key-name', ' new ')
    await type('api-key-days', '30')
    slot<HTMLButtonElement>('api-key-read-only')!.click()
    await flushPromises()
    await submit()
    expect(calls).toContain('POST /api/v1/apikeys {"name":"new","expires_in_days":30,"read_only":true}')
    expect(slot<HTMLInputElement>('api-key-secret')!.value).toBe(SECRET)
    // The keyboard is on it, all of it selected, and the warning describes it.
    const field = slot<HTMLInputElement>('api-key-secret')!
    expect(document.activeElement).toBe(field)
    expect([field.selectionStart, field.selectionEnd]).toEqual([0, SECRET.length])
    expect(document.getElementById(field.getAttribute('aria-describedby')!)!.textContent).toContain('It cannot be shown again.')

    // No event carries it, and nothing stores it.
    expect(w.emitted('created')).toHaveLength(1)
    expect(JSON.stringify(w.emitted())).not.toContain(SECRET)
    expect(JSON.stringify(setItem.mock.calls)).not.toContain(SECRET)
    expect(location.href).not.toContain(SECRET)

    slot<HTMLButtonElement>('api-key-done')!.click()
    await flushPromises()
    expect((w.vm as unknown as { secret: string }).secret).toBe('')
    await openCreate(w)
    expect(slot('api-key-secret')).toBeNull()
    expect(slot<HTMLInputElement>('api-key-name')!.value).toBe('')
    w.unmount()
  })

  it('copies the secret, and says so when it cannot', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal('navigator', { ...navigator, userAgent: 'test', clipboard: { writeText } })
    const w = await mountCard()
    await openCreate(w)
    await type('api-key-name', 'new')
    await submit()
    slot<HTMLButtonElement>('api-key-copy')!.click()
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith(SECRET)
    // Said in a live region; the button keeps saying what it does.
    expect(slot('api-key-copied')!.textContent).toBe('Copied')
    expect(slot('api-key-copy')!.getAttribute('aria-label')).toBe('Copy the key')

    writeText.mockRejectedValue(new Error('denied'))
    slot<HTMLButtonElement>('api-key-copy')!.click()
    await flushPromises()
    expect(document.body.textContent).toContain('Could not copy.')
    expect(slot('api-key-copied')!.textContent).toBe('')
    w.unmount()
  })

  it('sends nothing for a name or an expiry the server would refuse', async () => {
    const w = await mountCard()
    await openCreate(w)
    await type('api-key-days', 'soon')
    await submit()
    expect(calls.filter(c => c.startsWith('POST'))).toEqual([])
    expect(document.body.textContent).toContain('A name is required.')
    expect(document.body.textContent).toContain('The expiry is a whole number of days')
    expect(document.activeElement).toBe(slot('api-key-name'))
    await type('api-key-name', 'new')
    await submit()
    expect(document.activeElement).toBe(slot('api-key-days'))
    w.unmount()
  })

  it('keeps the form and shows the reason of a refused create', async () => {
    onCreate = async () => new Response('{"error":"this identity already holds the most API keys allowed (20); revoke one first"}', { status: 409 })
    const w = await mountCard()
    await openCreate(w)
    await type('api-key-name', 'new')
    await submit()
    expect(slot('app-notice')!.textContent).toContain('already holds the most API keys')
    expect(slot<HTMLInputElement>('api-key-name')!.value).toBe('new')
    expect(document.activeElement).toBe(slot('api-key-name'))
    expect(w.emitted('created')).toBeUndefined()
    w.unmount()
  })

  it('drops the answer of a create whose owner is gone', async () => {
    let answer!: (r: Response) => void
    onCreate = () => new Promise(resolve => { answer = resolve })
    const w = await mountCard({ owner: { kind: 'service', id: 'a' } })
    await openCreate(w)
    await type('api-key-name', 'new')
    await submit()
    await w.setProps({ owner: { kind: 'service', id: 'b' } })
    answer(new Response(JSON.stringify({ ...key(), key: SECRET }), { status: 201 }))
    await flushPromises()
    expect((w.vm as unknown as { secret: string }).secret).toBe('')
    expect(w.emitted('created')).toBeUndefined()
    w.unmount()
  })

  it('makes a viewer only keys that read', async () => {
    const w = await mountCard({ session: fakeSession({ isViewer: true }) })
    await openCreate(w)
    const readOnly = slot<HTMLButtonElement>('api-key-read-only')!
    expect(readOnly.getAttribute('aria-checked')).toBe('true')
    expect(readOnly.disabled).toBe(true)
    w.unmount()
  })

  it('starts a new key as read-only where the console asks, and lets the user decide', async () => {
    const w = await mountCard({ defaultReadOnly: true })
    await openCreate(w)
    const readOnly = slot<HTMLButtonElement>('api-key-read-only')!
    expect(readOnly.getAttribute('aria-checked')).toBe('true')
    expect(readOnly.disabled).toBe(false)
    w.unmount()
  })

  it('makes a key for the services chosen, the proposed one first', async () => {
    onServices = () => new Response('{"services":["admin_service","knowledge_service","model_gateway"],"proposed":"knowledge_service"}')
    const w = await mountCard()
    await openCreate(w)
    const box = (name: string) => inBody<HTMLButtonElement>(`[data-service="${name}"]`)!
    expect(box('knowledge_service').getAttribute('aria-checked')).toBe('true')
    expect(box('admin_service').getAttribute('aria-checked')).toBe('false')
    expect(slot('api-key-services')!.textContent).toContain('Model gateway')
    expect(slot('api-key-services')!.textContent).not.toContain('Every service')
    box('model_gateway').click()
    await flushPromises()
    await type('api-key-name', 'new')
    await submit()
    expect(calls).toContain('POST /api/v1/apikeys {"name":"new","services":["knowledge_service","model_gateway"]}')
    slot<HTMLButtonElement>('api-key-done')!.click()
    await flushPromises()

    // None chosen is every service, and the dialog says so.
    await openCreate(w)
    box('knowledge_service').click()
    await flushPromises()
    expect(slot('api-key-services')!.textContent).toContain('Every service')
    await type('api-key-name', 'all')
    await submit()
    expect(calls).toContain('POST /api/v1/apikeys {"name":"all"}')
    w.unmount()
  })

  it('offers no choice where there is none, and makes no key while that is not known', async () => {
    const w = await mountCard()
    await openCreate(w)
    expect(slot('api-key-services')).toBeNull()
    expect(slot<HTMLButtonElement>('api-key-create')!.disabled).toBe(false)
    w.unmount()

    onServices = () => new Response('{"error":"the services could not be read"}', { status: 500 })
    const failed = await mountCard()
    await openCreate(failed)
    await type('api-key-name', 'new')
    await submit()
    expect(calls.filter(c => c.startsWith('POST'))).toEqual([])
    expect(slot('app-notice')!.textContent).toContain('the services could not be read')
    failed.unmount()
  })

  it('shows where a key is good once one names a service', async () => {
    const plain = await mountCard()
    expect(plain.text()).not.toContain('Every service')
    plain.unmount()
    rows = [key(), key({ id: '2', services: ['knowledge_service'] })]
    const w = await mountCard()
    expect(w.text()).toContain('Every service')
    expect(w.findAll('td').some(c => c.text() === 'Knowledge')).toBe(true)
    w.unmount()
  })

  async function confirmRevoke(w: Wrapper) {
    await w.find('[data-slot="select-row"]').trigger('click')
    await w.find('button[data-action="delete"]').trigger('click')
    await flushPromises()
    const input = inBody<HTMLInputElement>('input[aria-label="Confirm deletion"]')!
    input.value = 'ci'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    expect(calls.some(c => c.startsWith('DELETE'))).toBe(false)
    slot<HTMLButtonElement>('confirm-delete')!.click()
    await flushPromises()
  }

  it('revokes a key after a confirmation', async () => {
    const w = await mountCard()
    await confirmRevoke(w)
    expect(calls).toContain('DELETE /api/v1/apikeys/00112233445566aa')
    expect(w.emitted('revoked')![0]![0]).toMatchObject([{ id: '00112233445566aa' }])
    expect(calls.at(-1)).toBe('GET /api/v1/apikeys')
    // The delete button is off now: the keyboard stays with the table.
    await vi.waitFor(() => expect(document.activeElement).toBe(w.get('[role="toolbar"]').element))
    w.unmount()
  })

  it('shows why a key was not revoked', async () => {
    onDelete = () => new Response('{"error":"the key could not be deleted"}', { status: 500 })
    const w = await mountCard()
    await confirmRevoke(w)
    expect(document.body.textContent).toContain('ci: the key could not be deleted')
    expect(w.emitted('revoked')).toBeUndefined()
    w.unmount()
  })

  it('shows a list that could not be read as an error', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{"error":"a sign-in is required"}', { status: 403 })))
    const w = await mountCard()
    expect(w.text()).toContain('a sign-in is required')
    expect(w.text()).not.toContain('You have no API keys.')
    w.unmount()
  })
})
