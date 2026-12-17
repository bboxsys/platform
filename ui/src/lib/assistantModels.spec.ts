import { describe, it, expect } from 'vitest'
import type { AICredentialRef } from '../types/admin'
import { CREDENTIALS_GROUP, GATEWAY_GROUP, modelGroups, modelOptionLabel, needsNewSession } from './assistantModels'

const alias = (name: string): AICredentialRef => ({ name, provider: 'gateway', model: name })
const vault = (name: string, model: string, provider = 'anthropic'): AICredentialRef => ({ name, provider, model })

describe('modelOptionLabel', () => {
  it('is the alias for a gateway model', () => {
    expect(modelOptionLabel(alias('claude-opus-5-5'))).toBe('claude-opus-5-5')
    expect(modelOptionLabel(alias('gemini-pro'))).toBe('gemini-pro')
  })
  it('names the credential when it says more than the model', () => {
    expect(modelOptionLabel(vault('team-key', 'claude-opus-5-5'))).toBe('claude-opus-5-5 (team-key)')
    expect(modelOptionLabel(vault('claude-opus-5-5', 'claude-opus-5-5'))).toBe('claude-opus-5-5')
    expect(modelOptionLabel({ name: 'local', provider: 'ollama', model: '' })).toBe('ollama (local)')
  })
})

describe('modelGroups', () => {
  it('is one unlabelled group for one kind', () => {
    const gw = [alias('a'), alias('b')]
    expect(modelGroups(gw)).toEqual([{ label: '', models: gw }])
    const creds = [vault('k', 'm')]
    expect(modelGroups(creds)).toEqual([{ label: '', models: creds }])
    expect(modelGroups([])).toEqual([])
  })
  it('groups the gateway and the credentials, the default group first', () => {
    const list = [alias('claude-opus-5-5'), vault('team-key', 'claude-opus-5-5'), alias('gemini-pro')]
    expect(modelGroups(list)).toEqual([
      { label: GATEWAY_GROUP, models: [alias('claude-opus-5-5'), alias('gemini-pro')] },
      { label: CREDENTIALS_GROUP, models: [vault('team-key', 'claude-opus-5-5')] },
    ])
    const vaultFirst = [vault('team-key', 'claude-opus-5-5'), alias('gemini-pro')]
    expect(modelGroups(vaultFirst).map(g => g.label)).toEqual([CREDENTIALS_GROUP, GATEWAY_GROUP])
  })
})

describe('needsNewSession', () => {
  const chat: AICredentialRef = { name: 'local-chat', provider: 'gateway', model: 'local-chat', kind: 'openai_compat' }
  const sonnet: AICredentialRef = { name: 'claude-sonnet-5-5', provider: 'gateway', model: 'claude-sonnet-5-5', kind: 'anthropic' }
  const said = { role: 'user', content: null, created_at: '' }
  it('is false for a model of the session\'s own kind', () => {
    expect(needsNewSession(sonnet, { provider: 'anthropic', messages: [said] })).toBe(false)
  })
  it('is false for a session with no messages, which takes any kind', () => {
    expect(needsNewSession(chat, { provider: 'anthropic', messages: [] })).toBe(false)
    expect(needsNewSession(chat, { provider: 'anthropic', message_count: 0 })).toBe(false)
  })
  it('is true for another kind once the session has messages', () => {
    expect(needsNewSession(chat, { provider: 'anthropic', messages: [said] })).toBe(true)
    expect(needsNewSession(chat, { provider: 'anthropic', message_count: 2 })).toBe(true)
    expect(needsNewSession(sonnet, { provider: 'openai_compat', messages: [said] })).toBe(true)
  })
  it('counts messages sent in this run and not reloaded yet', () => {
    expect(needsNewSession(chat, { provider: 'anthropic', messages: [] }, 1)).toBe(true)
  })
  it('leaves it to the server when the kind is unknown', () => {
    expect(needsNewSession({ ...chat, kind: undefined }, { provider: 'anthropic', messages: [said] })).toBe(false)
    expect(needsNewSession(undefined, { provider: 'anthropic', messages: [said] })).toBe(false)
    expect(needsNewSession(chat, null)).toBe(false)
  })
})
