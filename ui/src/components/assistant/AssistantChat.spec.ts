import { describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantChat from './AssistantChat.vue'
import { Select } from '../../ui/select'
import { MODEL_STORAGE_PREFIX } from '../../lib/assistantModels'
import type { AssistantApi } from '../../lib/assistantApi'
import type { AIEvent, AISession, AISessionInput, AISessionSummary, AISessionUpdate, AIStatus } from '../../types/admin'

const usage = { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 }

interface Fake {
  api: AssistantApi
  sent: string[]
  // The context of each message sent, '' when none.
  contexts: string[]
  // The ref of each list call, '' for the whole list.
  listed: string[]
  created: AISessionInput[]
  updates: [string, AISessionUpdate][]
  // The next update fails with this message.
  failUpdate?: string
}

function fakeApi(status: AIStatus, sessions: AISessionSummary[] = []): Fake {
  const sent: string[] = []
  const contexts: string[] = []
  const listed: string[] = []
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
      list: async opts => {
        listed.push(opts?.ref ?? '')
        return [...store.values()]
          .filter(s => !opts?.ref || s.ref === opts.ref)
          .map(s => ({ id: s.id, title: s.title, ref: s.ref, provider: s.provider, model: s.model, message_count: s.messages.length, usage: s.usage, created_at: s.created_at, updated_at: s.updated_at }))
      },
      create: async input => {
        created.push({ ...input })
        const s: AISession = { id: `s${store.size + 1}`, account_id: 'A', user_id: 'U', title: input?.title, ref: input?.ref, provider: 'fake', model: 'fake-1', credential: input?.credential, messages: [], usage, created_at: 'now', updated_at: 'now' }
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
    sendMessage: async (id, content, onEvent: (e: AIEvent) => void, _signal, opts) => {
      sent.push(content)
      contexts.push(opts?.context ?? '')
      onEvent({ type: 'tool_use', call: { id: 'c1', name: 'things_list', input: { q: 1 } } })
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
  const fake: Fake = { api, sent, contexts, listed, created, updates }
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

  it('adds no stop note to a run the budget ended, whose last text says why', async () => {
    const sentence = 'your daily assistant budget of $5.00 is spent; it is available again at 2026-12-27 00:00 UTC'
    for (const [reason, note] of [['budget_exceeded', false], ['budget_uncosted', false], ['budget_unavailable', false], ['max_turns', true]] as const) {
      const { api } = fakeApi(enabled, [
        { id: 'old', title: 'Older', provider: 'fake', model: 'fake-1', message_count: 0, usage, created_at: 'a', updated_at: 'a' },
      ])
      api.sendMessage = async (_id, _content, onEvent: (e: AIEvent) => void) => {
        onEvent({ type: 'text', text: sentence })
        onEvent({ type: 'done', stop_reason: reason })
      }
      const wrapper = mount(AssistantChat, { props: { api, layout: 'page' } })
      await flushPromises()
      await wrapper.find('textarea').setValue('One more question')
      await wrapper.find('textarea').trigger('keydown.enter')
      await flushPromises()
      const transcript = wrapper.find('[data-slot="assistant-transcript"]').text()
      expect(transcript.includes(`Stopped: ${reason}`)).toBe(note)
      wrapper.unmount()
    }
  })

  it('puts a question back in the box when the request was refused before a run', async () => {
    const sentence = 'your daily assistant budget of $5.00 is spent; it is available again at 2026-12-27 00:00 UTC'
    const { api } = fakeApi(enabled, [
      { id: 'old', title: 'Older', provider: 'fake', model: 'fake-1', message_count: 0, usage, created_at: 'a', updated_at: 'a' },
    ])
    api.sendMessage = async () => { throw new Error(sentence) }
    const wrapper = mount(AssistantChat, { props: { api, layout: 'page' } })
    await flushPromises()
    const box = wrapper.find('textarea')
    await box.setValue('What did I spend?')
    await box.trigger('keydown.enter')
    await flushPromises()
    expect((box.element as HTMLTextAreaElement).value).toBe('What did I spend?')
    expect(wrapper.find('[data-slot="assistant-transcript"]').text()).toContain(sentence)

    // A run that began and then failed keeps its question in the session,
    // so the box stays empty.
    api.sendMessage = async (_id, _content, onEvent: (e: AIEvent) => void) => {
      onEvent({ type: 'text', text: 'Half an ans' })
      throw new Error('the stream broke')
    }
    await box.trigger('keydown.enter')
    await flushPromises()
    expect((box.element as HTMLTextAreaElement).value).toBe('')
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

  // A gateway with a messages alias and a chat alias: two provider kinds.
  const kinds: AIStatus = {
    ...gateway,
    models: [
      { name: 'claude-opus-5-5', provider: 'gateway', model: 'claude-opus-5-5', kind: 'anthropic' },
      { name: 'local-chat', provider: 'gateway', model: 'local-chat', kind: 'openai_compat' },
    ],
  }
  const anthropicSession: AISessionSummary = { ...summary('one', 'claude-opus-5-5'), provider: 'anthropic' }

  it('offers a new session for a model of another kind once the conversation has messages', async () => {
    const fake = fakeApi(kinds, [anthropicSession])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' }, attachTo: document.body })
    await flushPromises()
    await wrapper.find('textarea').setValue('Hello')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    await pick(wrapper, 'local-chat')
    expect(fake.updates).toEqual([])
    expect(picker(wrapper).props('modelValue')).toBe('claude-opus-5-5')
    const dialog = document.body.querySelector('[role="alertdialog"]')
    expect(dialog?.textContent).toContain('local-chat uses another API')
    const start = [...(dialog?.querySelectorAll('button') ?? [])].find(b => b.textContent?.trim() === 'New session')
    expect(start).toBeDefined()
    start!.click()
    await flushPromises()
    expect(fake.created.at(-1)?.credential).toBe('local-chat')
    expect(fake.updates).toEqual([])
    wrapper.unmount()
  })

  it('switches an empty session to another kind in place', async () => {
    const fake = fakeApi(kinds, [anthropicSession])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
    await flushPromises()
    await pick(wrapper, 'local-chat')
    expect(fake.updates).toEqual([['one', { credential: 'local-chat' }]])
    expect(fake.created).toEqual([])
  })

  it('starts a new conversation on the model chosen last, after a remount too', async () => {
    // happy-dom has no localStorage: a Map stands in for this test alone.
    const m = new Map<string, string>()
    const storage = {
      get length() { return m.size }, clear: () => m.clear(), key: (i: number) => [...m.keys()][i] ?? null,
      getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => { m.set(k, v) }, removeItem: (k: string) => { m.delete(k) },
    } as Storage
    Object.defineProperty(window, 'localStorage', { value: storage, configurable: true })
    try {
      const fake = fakeApi(gateway)
      fake.api.service = 'remember'
      const first = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
      await flushPromises()
      await pick(first, 'claude-sonnet-5-5')
      first.unmount()
      expect(m.get(`${MODEL_STORAGE_PREFIX}remember`)).toBe('claude-sonnet-5-5')

      const again = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
      await flushPromises()
      expect(picker(again).props('modelValue')).toBe('claude-sonnet-5-5')
      again.unmount()

      // A remembered model the status no longer offers is the default again.
      m.set(`${MODEL_STORAGE_PREFIX}remember`, 'retired-model')
      const stale = mount(AssistantChat, { props: { api: fake.api, layout: 'page' } })
      await flushPromises()
      expect(picker(stale).props('modelValue')).toBe('claude-opus-5-5')
      stale.unmount()
    } finally {
      delete (window as { localStorage?: Storage }).localStorage
    }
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

describe('AssistantChat with a session ref', () => {
  function tied(id: string, ref: string, updated: string, title = id): AISessionSummary {
    return { id, title, ref, provider: 'fake', model: 'fake-1', message_count: 0, usage, created_at: 'a', updated_at: updated }
  }

  it('opens the newest session of its ref and shows no session controls', async () => {
    const fake = fakeApi(enabled, [
      tied('other', 'note:b', '2026-12-03'),
      tied('old', 'note:a', '2026-12-01'),
      tied('new', 'note:a', '2026-12-02'),
    ])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'panel', sessionRef: 'note:a' } })
    await flushPromises()
    expect(fake.listed).toEqual(['note:a'])
    expect(wrapper.emitted('session')).toEqual([['new']])
    expect((wrapper.vm as unknown as { sessionId: string }).sessionId).toBe('new')
    expect(wrapper.find('[data-slot="assistant-sessions-bar"]').exists()).toBe(false)
    expect(wrapper.find('[aria-label="New session"]').exists()).toBe(false)
    expect(wrapper.find('[aria-label="Delete session"]').exists()).toBe(false)
    expect(wrapper.find('[data-slot="assistant-composer"]').exists()).toBe(true)
  })

  it('has no sidebar in the page layout either', async () => {
    const fake = fakeApi(enabled)
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'page', sessionRef: 'note:a' } })
    await flushPromises()
    expect(wrapper.find('[data-slot="assistant-sessions"]').exists()).toBe(false)
  })

  it('creates the session with its ref and title at the first message, with the context', async () => {
    const fake = fakeApi(enabled, [tied('other', 'note:b', '2026-12-03')])
    let note = 'first draft'
    const wrapper = mount(AssistantChat, {
      props: { api: fake.api, layout: 'panel', sessionRef: 'note-draft:x', sessionTitle: 'Note: Plans', context: () => `Body: ${note}` },
    })
    await flushPromises()
    expect(wrapper.emitted('session')).toBeUndefined()
    expect(wrapper.find('[data-slot="assistant-transcript"]').text()).toContain('Start a conversation below.')

    note = 'second draft'
    await wrapper.find('textarea').setValue('Tidy it up')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    expect(fake.created).toEqual([{ title: 'Note: Plans', ref: 'note-draft:x', credential: 'claude' }])
    expect(wrapper.emitted('session')).toEqual([['s2']])
    expect(fake.sent).toEqual(['Tidy it up'])
    expect(fake.contexts).toEqual(['Body: second draft'])
    // The transcript shows what the user wrote, never the context.
    expect(wrapper.find('[data-slot="assistant-transcript"]').text()).not.toContain('second draft')
  })

  it('hands each tool call of a live run to the host once, and none of a stored session', async () => {
    const fake = fakeApi(enabled)
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'panel', sessionRef: 'note:a' } })
    await flushPromises()
    await wrapper.find('textarea').setValue('Go')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    expect(wrapper.emitted('toolCall')).toEqual([[{ id: 'c1', name: 'things_list', input: { q: 1 } }]])

    // Opened again, the stored session replays its call without announcing it.
    const again = mount(AssistantChat, { props: { api: fake.api, layout: 'panel', sessionRef: 'note:a' } })
    await flushPromises()
    expect(again.find('[data-slot="assistant-transcript"]').text()).toContain('Called things_list')
    expect(again.emitted('toolCall')).toBeUndefined()
  })

  it('sends no context without the prop', async () => {
    const fake = fakeApi(enabled)
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'panel' } })
    await flushPromises()
    await wrapper.find('textarea').setValue('Hello')
    await wrapper.find('textarea').trigger('keydown.enter')
    await flushPromises()
    expect(fake.contexts).toEqual([''])
    expect(fake.created.at(-1)?.ref).toBeUndefined()
  })

  it('opens the conversation of a new ref', async () => {
    const fake = fakeApi(enabled, [tied('a1', 'note:a', '2026-12-01'), tied('b1', 'note:b', '2026-12-01', 'Bee')])
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'panel', sessionRef: 'note:a' } })
    await flushPromises()
    await wrapper.setProps({ sessionRef: 'note:b' })
    await flushPromises()
    expect(fake.listed).toEqual(['note:a', 'note:b'])
    expect(wrapper.emitted('session')).toEqual([['a1'], ['b1']])
    await wrapper.setProps({ sessionRef: 'note:none' })
    await flushPromises()
    expect((wrapper.vm as unknown as { sessionId: string }).sessionId).toBe('')
  })

  it('draws a host block of a reply with the host component and hands on a click on a link', async () => {
    const fake = fakeApi(enabled, [
      { id: 'one', title: 'Things', provider: 'fake', model: 'fake-1', message_count: 2, usage, created_at: 'a', updated_at: 'a' },
    ])
    const get = fake.api.sessions.get
    fake.api.sessions.get = async id => {
      const s = await get(id)
      s.messages = [
        { role: 'user', content: null, text: 'Which thing?', created_at: 'now' },
        { role: 'assistant', content: null, text: 'See [number seven](/things/7).\n\n```thing\n{"name":"Seven"}\n```\n', created_at: 'now' },
        { role: 'user', content: null, text: 'And in words?', created_at: 'now' },
        { role: 'assistant', content: null, text: 'It is the seventh.', created_at: 'now' },
      ]
      return s
    }
    const Thing = defineComponent({
      props: { source: { type: String, required: true }, lang: { type: String, required: true } },
      setup(props) {
        return () => h('div', { 'data-test': 'thing' }, `${props.lang}: ${JSON.parse(props.source).name}`)
      },
    })
    const wrapper = mount(AssistantChat, { props: { api: fake.api, layout: 'panel', blocks: { thing: Thing } }, attachTo: document.body })
    await flushPromises()
    await vi.waitFor(() => expect(wrapper.find('[data-test="thing"]').exists()).toBe(true))
    expect(wrapper.find('[data-test="thing"]').text()).toBe('thing: Seven')
    // The reply with the block takes the transcript's width; the one
    // without hugs its text.
    const bubbles = wrapper.findAll('[data-slot="assistant-markdown"]').map(m => m.element.parentElement!.className)
    expect(bubbles[0]).toContain('w-full')
    expect(bubbles[1]).not.toContain('w-full')

    await wrapper.find('[data-slot="assistant-markdown"] a').trigger('click')
    const [href, event] = wrapper.emitted('link')![0] as [string, MouseEvent]
    expect(href).toBe('/things/7')
    expect(event).toBeInstanceOf(MouseEvent)
    wrapper.unmount()
  })
})
