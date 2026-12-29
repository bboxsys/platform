import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import type { ServiceProcess } from '@/api/admin'
import ServiceProcesses from './ServiceProcesses.vue'

const session = reactive({ canWrite: true, canAdminister: true, isSuperAdmin: true })
vi.mock('@/stores/session', () => ({ useSessionStore: () => session, adminBase: () => '' }))
const api = vi.hoisted(() => ({ list: vi.fn(), tokens: vi.fn(), mint: vi.fn(), revoke: vi.fn() }))
vi.mock('@/api/admin', () => ({ serviceProcessesApi: api }))

const ago = (ms: number) => new Date(Date.now() - ms).toISOString()
const one = (process: string, more: Partial<ServiceProcess> = {}): ServiceProcess => ({
  process, kind: 'host', services: [{ service: `${process}_server`, account_id: 'A1', public_key: `U${process}` }], ...more,
})

beforeEach(() => {
  setActivePinia(createPinia())
  Object.assign(session, { canWrite: true, canAdminister: true, isSuperAdmin: true })
  api.list.mockReset().mockResolvedValue([
    one('library', { reported_at: ago(10_000), version: 'v1.2.3' }),
    one('gate', { reported_at: ago(600_000) }),
    one('pod', { kind: 'kubernetes' }),
  ])
  api.tokens.mockReset().mockResolvedValue([])
  api.mint.mockReset().mockResolvedValue({ id: 'i', process: 'library', token: 'bbs1.shown-once', expires_at: ago(-3_600_000), created_by: 'a', created_at: ago(0) })
})
afterEach(() => { document.body.innerHTML = '' })

async function shown() {
  const w = mount(ServiceProcesses, { attachTo: document.body })
  ;(w.vm as unknown as { load: () => void }).load()
  await flushPromises()
  return w
}
// What is looked for in a dialog, once it is there and a moment later: Vue
// passes over an event of the millisecond its listener was attached in, which
// a person never sends and a test does.
async function there<T>(find: () => T | null | undefined): Promise<T> {
  await vi.waitFor(() => expect(find()).toBeTruthy())
  await new Promise(r => setTimeout(r, 5))
  return find()!
}
const button = (text: string) => [...document.body.querySelectorAll('button')].find(b => b.textContent?.trim() === text)

it('shows each process with its state, and nothing where there is one process', async () => {
  const w = await shown()
  const rows = w.findAll('tbody tr').map(r => r.text())
  expect(rows).toHaveLength(3)
  expect(rows.find(r => r.includes('library'))).toContain('Reporting')
  expect(rows.find(r => r.includes('gate'))).toContain('Silent')
  expect(rows.find(r => r.includes('pod'))).toContain('Not joined')
  expect(w.findAll('tbody button')).toHaveLength(0)
  w.unmount()

  api.list.mockResolvedValue([])
  const none = await shown()
  expect(none.find('section').exists()).toBe(false)
  none.unmount()
})

it('mints a token for a process of a host alone, and forgets it with the dialog', async () => {
  const w = await shown()
  await w.findAll('tbody tr').find(r => r.text().includes('pod'))!.trigger('click')
  await flushPromises()
  expect(button('Pairing token')).toBeUndefined()

  await w.findAll('tbody tr').find(r => r.text().includes('library'))!.trigger('click')
  await flushPromises()
  ;(await there(() => button('Pairing token'))).click()
  ;(await there(() => document.body.querySelector<HTMLFormElement>('#sp-mint-form'))).dispatchEvent(new Event('submit', { cancelable: true }))
  await flushPromises()
  expect(api.mint).toHaveBeenCalledWith({ process: 'library', ttl_minutes: 60 })
  expect((await there(() => document.body.querySelector<HTMLInputElement>('#sptoken'))).value).toBe('bbs1.shown-once')
  expect(document.body.querySelector<HTMLInputElement>('#spcommand')!.value).toMatch(/ service pair bbs1\.shown-once$/)
  ;(await there(() => button('Done'))).click()
  await vi.waitFor(() => expect(document.body.innerHTML).not.toContain('shown-once'))
  w.unmount()
})
