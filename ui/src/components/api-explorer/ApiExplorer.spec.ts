import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ApiExplorer from './ApiExplorer.vue'

const spec = {
  openapi: '3.1.0',
  info: { title: 'Things', version: '1' },
  paths: {
    '/api/v1/things': { get: { operationId: 'list', tags: ['Things'], responses: { 200: { description: 'OK' } } } },
    '/api/v1/settings': { put: { operationId: 'put', tags: ['Things'], responses: { 200: { description: 'OK' } } } },
    '/api/v1/status': { get: { operationId: 'status', tags: ['Things'], responses: { 200: { description: 'OK' } } } },
  },
}

// A fetch that serves the document and holds each call until released.
function fakeFetch() {
  const pending: ((body: string) => void)[] = []
  const calls: string[] = []
  const fn = vi.fn(async (url: string) => {
    if (url === '/spec.json') return new Response(JSON.stringify(spec), { status: 200 })
    calls.push(url)
    const body = await new Promise<string>(resolve => pending.push(resolve))
    return new Response(body, { status: 200, headers: { 'content-type': 'application/json' } })
  })
  return { fn, calls, release: (body: string) => pending.shift()!(body) }
}

async function select(w: VueWrapper, path: string) {
  const row = w.findAll('button').find(b => b.text().includes(path))
  if (!row) throw new Error(`no row for ${path}`)
  await row.trigger('click')
  await flushPromises()
}

async function send(w: VueWrapper) {
  const button = w.findAll('button').find(b => /Send request|Running/.test(b.text()))!
  await button.trigger('click')
  await flushPromises()
}

afterEach(() => { vi.unstubAllGlobals() })

describe('ApiExplorer', () => {
  it('clears the last answer when another operation is selected', async () => {
    const f = fakeFetch()
    vi.stubGlobal('fetch', f.fn)
    const w = mount(ApiExplorer, { props: { services: [{ name: 'things', baseUrl: '', specUrl: '/spec.json' }], readOnly: true } })
    await flushPromises()

    await select(w, '/api/v1/things')
    await send(w)
    f.release('{"answer":"from-the-read"}')
    await flushPromises()
    expect(w.text()).toContain('from-the-read')
    expect(w.text()).toContain('200')

    await select(w, '/api/v1/settings')
    expect(w.text()).not.toContain('from-the-read')
    expect(w.find('pre').exists()).toBe(false)
    expect(f.calls).toHaveLength(1)
    w.unmount()
  })

  it('drops an answer that arrives after another operation was selected', async () => {
    const f = fakeFetch()
    vi.stubGlobal('fetch', f.fn)
    const w = mount(ApiExplorer, { props: { services: [{ name: 'things', baseUrl: '', specUrl: '/spec.json' }], readOnly: true } })
    await flushPromises()

    await select(w, '/api/v1/things')
    await send(w)
    expect(w.text()).toContain('Running')
    await select(w, '/api/v1/status')
    expect(w.text()).not.toContain('Running')
    f.release('{"answer":"late"}')
    await flushPromises()
    expect(w.text()).not.toContain('late')
    expect(w.find('pre').exists()).toBe(false)

    await send(w)
    f.release('{"answer":"status"}')
    await flushPromises()
    expect(w.find('pre').text()).toContain('"answer": "status"')
    expect(f.calls).toEqual(['/api/v1/things', '/api/v1/status'])
    w.unmount()
  })
})
