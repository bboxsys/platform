import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import AppNoticeBand from './AppNoticeBand.vue'
import LoginCard from './LoginCard.vue'
import MovedServiceNotice from './MovedServiceNotice.vue'
import type { SessionStore } from '../session/createSessionStore'

const fakeSession = () => reactive({
  movedServices: [] as string[],
  endpoint: () => '',
  bootstrapEndpoints: vi.fn().mockResolvedValue(undefined),
}) as unknown as SessionStore

const offer = () => document.querySelector<HTMLButtonElement>('[data-slot="moved-service-reload"]')

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('MovedServiceNotice', () => {
  it('offers to load the page again in the band while a service is out of its reach', async () => {
    const reload = vi.spyOn(window.location, 'reload').mockImplementation(() => {})
    const session = fakeSession()
    const w = mount({
      components: { AppNoticeBand, MovedServiceNotice },
      setup: () => ({ session }),
      template: '<AppNoticeBand /><MovedServiceNotice :session="session" />',
    }, { attachTo: document.body })
    await flushPromises()
    expect(offer()).toBeNull()

    session.movedServices = ['library_service']
    await flushPromises()
    expect(offer()?.closest('#app-notices')).not.toBeNull()
    expect(offer()?.textContent).toBe('Reload')
    expect(reload).not.toHaveBeenCalled()
    offer()!.click()
    expect(reload).toHaveBeenCalledOnce()

    session.movedServices = []
    await flushPromises()
    expect(offer()).toBeNull()
    w.unmount()
  })

  it('is on the login page, which has no band', async () => {
    const session = fakeSession()
    session.movedServices = ['login_service']
    const w = mount(LoginCard, { props: { session, title: 'My App' }, attachTo: document.body })
    await flushPromises()
    expect(w.find('form [data-slot="moved-service-reload"]').exists()).toBe(true)
    w.unmount()
  })
})
