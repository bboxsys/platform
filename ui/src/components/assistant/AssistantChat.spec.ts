import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantChat from './AssistantChat.vue'
import { Select } from '../../ui/select'
import type { AssistantApi } from '../../lib/assistantApi'
import type { AIEvent, AISession, AISessionInput, AISessionSummary, AISessionUpdate, AIStatus } from '../../types/admin'

const usage = { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 }

interface Fake {
  api: AssistantApi
  sent: string[]
  created: AISessionInput[]
  updates: [string, AISessionUpdate][]
  // The next update fails with this message.
  failUpdate?: string
}

function fakeApi(status: AIStatus, sessions: AISessionSummary[] = []): Fake {
  const sent: string[] = []
  const created: AISessionInput[] = []
  const updates: [string, AISessionUpdate][] = []
  const store = new Map<string, AISession>()
  for (const s of sessions) {
    store.set(s.id, { ...s, account_id: 'A', user_id: 'U', messages: [], usage })
  }
  const api: AssistantApi = {
    service: 'things',
    status: async () => status,
    sessions: {
      list: async () => [...store.values()].map(s => ({ id: s.id, title: s.title, provider: s.provider, model: s.model, message_count: s.messages.length, usage: s.usage, created_at: s.created_at, updated_at: s.updated_at })),
      create: async input => {
        created.push({ ...input })
        const s: AISession = { id: `s${store.size + 1}`, account_id: 'A', user_id: 'U', title: input?.title, provider: 'fake', model: 'fake-1', credential: input?.credential, messages: [], usage, created_at: 'now', updated_at: 'now' }
        store.set(s.id, s)
        return s
      },
      // Fresh objects, as a JSON response is: the component must not rely
      // on the store's identity.
      get: async id => {
        const s = store.get(id)
        if (!s) throw new Error('missing')
        return structuredClone(s)
      },
      update: async (id, input) => {
        updates.push([id, input])
        if (fake.failUpdate) {
          const msg = fake.failUpdate
          fake.failUpdate = undefined
          throw new Error(msg)
        }
        const s = store.get(id)!
        if (input.credential) {
          s.credential = input.credential
          s.model = input.credential
          s.provider = 'gateway'
        }
        if (input.title !== undefined) s.title = input.title
        return structuredClone(s)
      },
      rename: async (id, title) => {
        const s = store.get(id)!
        s.title = title
        return { id, title, provider: s.provider, model: s.model, message_count: s.messages.length, usage, created_at: 'now', updated_at: 'now' }
      },
      remove: async id => { store.delete(id) },
    },
    sendMessage: async (id, content, onEvent: (e: AIEvent) => void) => {
      sent.push(content)
      onEvent({ type: 'tool_use', call: { id: 'c1', name: 'things_list', input: { q: 1 } } })
      onEvent({ type: 'tool_result', result: { id: 'c1', name: 'things_list', result: { content: '[]' } } })
      onEvent({ type: 'text', text: 'Three ' })
      onEvent({ type: 'text', text: 'things.' })
      onEvent({ type: 'usage', usage: { input_tokens: 10, output_tokens: 5, cache_read_tokens: 0, cache_write_tokens: 0 } })
      onEvent({ type: 'done', stop_reason: 'end_turn' })
      const s = store.get(id)!
      s.messages = [
        { role: 'user', content: null, text: content, created_at: 'now' },
        { role: 'assistant', content: null, text: 'Three things.', tool_calls: [{ id: 'c1', name: 'things_list', input: { q: 1 } }], created_at: 'now' },
      ]
      s.usage = { input_tokens: 10, output_tokens: 5, cache_read_tokens: 0, cache_write_tokens: 0 }
    },
  }
  const fake: Fake = { api, sent, created, updates }
  return fake
}

const enabled: AIStatus = {
  enabled: true, model: { name: 'claude', provider: 'anthropic', model: 'claude-test' },
  models: [{ name: 'claude', provider: 'anthropic', model: 'claude-test' }], embedding: null, tools: ['things_list'], mcp_servers: [], allow_writes: false,
}

describe('AssistantChat', () => {
  it('points at the credentials when no model is configured', async () => {
    const { api } = fakeApi({ ...enabled, enabled: false, model: null, models: [] })
    const wrapper = mount(AssistantChat, { props: { api, layout: 'panel' }, slots: { unconfigured: 'Add a key first.' } })
    await flushPromises()
    expect(wrapper.text()).toContain('Add a key first.')
    expect(wrapper.find('textarea').attributes('disabled')).toBeDefined()
  })

  it('opens the newest session, sends a message and shows the streamed run', async () => {
    const { api, sent } = fakeApi(enabled, [
      { id: 'old', title: 'Older', provider: 'fake', model: 'fake-1', message_count: 0, usage, created_at: 'a', updated_at: 'a' },
    ])
    const busy: boolean[] = []
    const wrapper = mount(AssistantChat, {
      props: { api, layout: 'page', 'onUpdate:busy': (v: boolean) => busy.push(v) },
    })
    await flushPromises()
    expect(wrapper.find('[data-slot="assistant-sessions"]').text()).toContain('Older')
    expect(busy.at(-1)).toBe(false)

    await wrapper.find('textarea').setValue('How many things?')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    expect(sent).toEqual(['How many things?'])
    const transcript = wrapper.find('[data-slot="assistant-transcript"]').text()
    expect(transcript).toContain('How many things?')
    expect(transcript).toContain('Three things.')
    expect(transcript).toContain('Called things_list')
    expect(wrapper.find('[data-slot="assistant-composer"]').text()).toContain('10 in')
    // The session without a title was named after the first message.
    expect(wrapper.find('[data-slot="assistant-sessions"]').text()).toContain('Older')
    expect(busy).toContain(true)
    expect(busy.at(-1)).toBe(false)
  })

  it('keeps the sessions in a dropdown in the panel layout', async () => {
    const { api } = fakeApi(enabled, [
      { id: 'one', title: 'First', provider: 'fake', model: 'fake-1', message_count: 2, usage, created_at: 'a', updated_at: 'a' },
    ])
    const wrapper = mount(AssistantChat, { props: { api, layout: 'panel', serviceLabel: 'Things' } })
    await flushPromises()
    expect(wrapper.find('[data-slot="assistant-sessions"]').exists()).toBe(false)
    expect(wrapper.find('[data-slot="assistant-sessions-bar"]').exists()).toBe(true)
    expect(wrapper.find('textarea').attributes('placeholder')).toContain('Things assistant')
  })
})

vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })

const gateway: AIStatus = {
  enabled: true, model: { name: 'claude-opus-5-5', provider: 'gateway', model: 'claude-opus-5-5' },
  models: ['claude-opus-5-5', 'claude-sonnet-5-5', 'claude-haiku-5-5'].map(m => ({ name: m, provider: 'gateway', model: m })),
  embedding: null, tools: [], mcp_servers: [], allow_writes: false,
}

function summary(id: string, credential?: string, model = credential ?? 'old-model'): AISessionSummary {
  return { id, title: id, provider: 'gateway', model, credential, message_count: 0, usage, created_at: 'a', updated_at: 'a' }
}

// The footer's model picker: the page layout has no other select.
function picker(wrapper: ReturnType<typeof mount>) {
  return wrapper.findComponent(Select)
}

function pick(wrapper: ReturnType<typeof mount>, value: string) {
  picker(wrapper).vm.$emit('update:modelValue', value)
  return flushPromises()
}

describe('AssistantChat model picker', () => {
  it('is a plain label with one model', async () => {
    const { api } = fakeApi(enabled)
    const wrapper = mount(AssistantChat, { props: { api, layout: 'page' } })
    await flushPromises()
    expect(wrapper.find('[data-slot="assistant-model"]').exists()).toBe(false)
    expect(wrapper.find('[data-slot="assistant-composer"]').text()).toContain('claude-test (claude)')
  })

  it('shows every model in the footer, labelled by model id', async () => {
    const { api } = fakeApi({
      ...gateway,
      models: [...gateway.models, { name: 'team-key', provider: 'anthropic', model: 'claude-opus-5-5' }],
    })
    const wrapper = mount(AssistantChat, { props: { api, layout: 'panel' } })
    await flushPromises()
    const trigger = wrapper.find('[data-slot="assistant-model"]')
    expect(trigger.exists()).toBe(true)
    expect(trigger.attributes('aria-label')).toBe('Model')
    expect(trigger.attributes('title')).toBe('Model for a new conversation')
    expect(trigger.text()).toBe('claude-opus-5-5')
    expect(wrapper.find('[data-slot="assistant-composer"]').text()).not.toContain('(gateway)')
    await trigger.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    const options = [...document.body.querySelectorAll('[data-slot="select-item"]')].map(e => e.textContent?.trim())
    expect(options).toEqual(['claude-opus-5-5', 'claude-sonnet-5-5', 'claude-haiku-5-5', 'claude-opus-5-5 (team-key)'])
    // The gateway's aliases and the vault's credential, each under its heading.
    const labels = [...document.body.querySelectorAll('[data-slot="select-label"]')].map(e => e.textContent?.trim())
    expect(labels).toEqual(['Gateway', 'Credentials'])
    wrapper.unmount()
  })

  it('sets the model of a new session before one exists', async () => {
    const fake = fakeApi(gateway)
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    await pick(wrapper, 'claude-haiku-5-5')
    expect(picker(wrapper).props('modelValue')).toBe('claude-haiku-5-5')
    expect(fake.updates).toEqual([])
    await wrapper.find('textarea').setValue('Hello')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    expect(fake.created.at(-1)?.credential).toBe('claude-haiku-5-5')
    expect(picker(wrapper).props('modelValue')).toBe('claude-haiku-5-5')
  })

  it('switches the open session through update', async () => {
    const fake = fakeApi(gateway, [summary('one', 'claude-opus-5-5')])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    expect(picker(wrapper).props('modelValue')).toBe('claude-opus-5-5')
    expect(wrapper.find('[data-slot="assistant-model"]').attributes('title')).toBe('Model for this conversation')
    await pick(wrapper, 'claude-sonnet-5-5')
    expect(fake.updates).toEqual([['one', { credential: 'claude-sonnet-5-5' }]])
    expect(picker(wrapper).props('modelValue')).toBe('claude-sonnet-5-5')
    expect(wrapper.find('[data-slot="assistant-sessions"]').text()).toContain('claude-sonnet-5-5')
    expect(fake.created).toEqual([])
  })

  it('is disabled while the switch is in flight', async () => {
    const fake = fakeApi(gateway, [summary('one', 'claude-opus-5-5')])
    let release = () => {}
    const update = fake.api.sessions.update
    fake.api.sessions.update = async (id, input) => {
      await new Promise<void>(r => { release = r })
      return update(id, input)
    }
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    picker(wrapper).vm.$emit('update:modelValue', 'claude-haiku-5-5')
    await flushPromises()
    expect(picker(wrapper).props('disabled')).toBe(true)
    expect(picker(wrapper).props('modelValue')).toBe('claude-haiku-5-5')
    release()
    await flushPromises()
    expect(picker(wrapper).props('disabled')).toBe(false)
  })

  it('reports a refused switch and returns to the session model', async () => {
    const fake = fakeApi(gateway, [summary('one', 'claude-opus-5-5')])
    fake.failUpdate = 'start a new conversation to use another kind of model'
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    await pick(wrapper, 'claude-haiku-5-5')
    expect(wrapper.emitted('error')?.at(-1)).toEqual(['start a new conversation to use another kind of model'])
    expect(picker(wrapper).props('modelValue')).toBe('claude-opus-5-5')
    expect(picker(wrapper).props('disabled')).toBe(false)
  })

  it('shows a session model the status does not list as its own disabled entry', async () => {
    const fake = fakeApi(gateway, [summary('old', 'gateway', 'claude-opus-5-5')])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    const trigger = wrapper.find('[data-slot="assistant-model"]')
    expect(trigger.text()).toBe('claude-opus-5-5 (gateway)')
    await trigger.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    const unlisted = [...document.body.querySelectorAll('[data-slot="select-item"]')].find(e => e.textContent?.includes('(gateway)'))
    expect(unlisted?.hasAttribute('data-disabled')).toBe(true)
    wrapper.unmount()
  })
})
