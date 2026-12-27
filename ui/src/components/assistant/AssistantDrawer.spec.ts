import { describe, expect, it } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantChat from './AssistantChat.vue'
import AssistantDrawer from './AssistantDrawer.vue'
import type { AssistantApi, AssistantClient } from '../../lib/assistantApi'
import type { AIStatus } from '../../types/admin'

const status: AIStatus = {
  enabled: true, model: { name: 'claude', provider: 'anthropic', model: 'claude-test' },
  models: [{ name: 'claude', provider: 'anthropic', model: 'claude-test' }], embedding: null, tools: [], mcp_servers: [], allow_writes: false,
}

function fakeClient(): AssistantClient {
  const api = (service: string): AssistantApi => ({
    service,
    status: async () => status,
    sessions: {
      list: async () => [],
      create: async () => { throw new Error('not in this test') },
      get: async () => { throw new Error('not in this test') },
      update: async () => { throw new Error('not in this test') },
      rename: async () => { throw new Error('not in this test') },
      remove: async () => {},
    },
    sendMessage: async () => {},
  })
  return { services: async () => [{ id: 'admin', name: 'Admin' }], for: api }
}

describe('AssistantDrawer', () => {
  it('hands the host\'s context and blocks to the conversation and its link clicks back', async () => {
    const Place = defineComponent({ props: { source: String, lang: String }, setup: () => () => h('div') })
    const context = () => 'The page shows the lake.'
    const blocks = { place: Place }
    const wrapper = mount(AssistantDrawer, {
      props: { client: fakeClient(), services: [{ id: 'admin', name: 'Admin' }], open: true, context, blocks },
      attachTo: document.body,
    })
    await flushPromises()
    const chat = wrapper.findComponent(AssistantChat)
    expect(chat.exists()).toBe(true)
    expect(chat.props('context')).toBe(context)
    expect(chat.props('blocks')).toEqual(blocks)
    expect(chat.props('layout')).toBe('panel')

    const event = new MouseEvent('click')
    chat.vm.$emit('link', '/map?lake=a', event)
    expect(wrapper.emitted('link')).toEqual([['/map?lake=a', event]])
    wrapper.unmount()
  })

  it('sends no context and draws no host block unless the host gives them', async () => {
    const wrapper = mount(AssistantDrawer, {
      props: { client: fakeClient(), services: [{ id: 'admin', name: 'Admin' }], open: true },
      attachTo: document.body,
    })
    await flushPromises()
    const chat = wrapper.findComponent(AssistantChat)
    expect(chat.props('context')).toBeUndefined()
    expect(chat.props('blocks')).toBeUndefined()
    wrapper.unmount()
  })
  it('dims the page behind it unless it stands beside the page', async () => {
    const props = { client: fakeClient(), services: [{ id: 'admin', name: 'Admin' }], open: true }
    const over = mount(AssistantDrawer, { props, attachTo: document.body })
    await flushPromises()
    expect(document.body.querySelector('[data-slot="sheet-overlay"]')).not.toBeNull()
    expect(document.body.querySelector('[data-slot="assistant-drawer"]')?.hasAttribute('data-beside')).toBe(false)
    over.unmount()

    const beside = mount(AssistantDrawer, { props: { ...props, beside: true }, attachTo: document.body })
    await flushPromises()
    expect(document.body.querySelector('[data-slot="sheet-overlay"]')).toBeNull()
    const drawer = document.body.querySelector('[data-slot="assistant-drawer"]')
    expect(drawer?.hasAttribute('data-beside')).toBe(true)

    // A click on the page is work on the page: the drawer stays open.
    document.body.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    await flushPromises()
    expect(beside.emitted('update:open')).toBeUndefined()
    expect(document.body.querySelector('[data-slot="assistant-drawer"]')).not.toBeNull()
    beside.unmount()
  })
})
