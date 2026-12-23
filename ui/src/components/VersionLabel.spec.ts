import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import VersionLabel from './VersionLabel.vue'

afterEach(() => vi.unstubAllGlobals())

function serving(first: unknown, ok = true) {
  const state = { body: first, ok }
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok: state.ok, json: async () => state.body })))
  return state
}

describe('VersionLabel', () => {
  it('shows the version the page was loaded from, with its commit and build time', async () => {
    serving({ version: 'v1.2.3', commit: '0123456789abcdef', built: '2026-12-23T10:00:00Z' })
    const w = mount(VersionLabel, { attachTo: document.body })
    await flushPromises()
    const label = w.find('[data-slot="version-label"]')
    expect(label.text()).toBe('v1.2.3')
    expect(label.find('span[title]').attributes('title')).toBe('Commit 0123456789ab, built 2026-12-23T10:00:00Z')
    expect(w.find('[data-slot="version-reload"]').exists()).toBe(false)
    w.unmount()
  })

  it('offers a reload once the server runs another release', async () => {
    const state = serving({ version: 'v1.2.3', commit: 'aaa' })
    const w = mount(VersionLabel, { attachTo: document.body })
    await flushPromises()
    state.body = { version: 'v1.2.4', commit: 'bbb' }
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    const reload = w.find('[data-slot="version-reload"]')
    expect(reload.exists()).toBe(true)
    expect(reload.element.tagName).toBe('BUTTON')
    expect(reload.text()).toBe('Reload for v1.2.4')
    expect(reload.attributes('title')).toBe('This page runs v1.2.3. The server now runs v1.2.4.')
    w.unmount()
  })

  it('shows nothing against a server without the route', async () => {
    serving({ error: 'not found' }, false)
    const w = mount(VersionLabel, { attachTo: document.body })
    await flushPromises()
    expect(w.find('[data-slot="version-label"]').exists()).toBe(false)
    w.unmount()
  })
})
