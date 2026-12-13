import { describe, it, expect } from 'vitest'
import type { AICredentialRef } from '../types/admin'
import { CREDENTIALS_GROUP, GATEWAY_GROUP, modelGroups, modelOptionLabel } from './assistantModels'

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
