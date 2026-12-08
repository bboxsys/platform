import { describe, it, expect } from 'vitest'
import { secretDestinationChanges } from './apitokenDestination'
import type { APIToken, APITokenInput, APITokenMetadata } from '../types/admin'
import { readAICredential, withAICredential } from './aiCredential'

const stored: APIToken = {
  name: 'claude',
  type: 'bearer',
  scope: 'account',
  id: 'key-1',
  has_token: true,
  metadata: {
    resource_type: 'ai',
    endpoint: 'https://api.example.com',
    tags: { ai_provider: 'anthropic', oidc_issuer: 'https://idp.example.com', model: 'm1' },
  },
  user_id: 'u',
  created_at: '',
  updated_at: '',
}

function input(over: Partial<APITokenInput> = {}): APITokenInput {
  return { name: 'claude', type: 'bearer', id: 'key-1', metadata: structuredClone(stored.metadata), ...over }
}

describe('secretDestinationChanges', () => {
  it('is empty when the stored values are sent back, or nothing is', () => {
    expect(secretDestinationChanges(stored, input())).toEqual([])
    expect(secretDestinationChanges(stored, { name: 'claude', type: 'bearer' })).toEqual([])
  })

  it('names each field of the destination that moves', () => {
    const m = stored.metadata
    expect(secretDestinationChanges(stored, input({ id: 'key-2' }))).toEqual(['id'])
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, endpoint: 'https://other.example.com' } }))).toEqual(['metadata.endpoint'])
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, resource_type: 'other' } }))).toEqual(['metadata.resource_type'])
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, tags: { ...m.tags, ai_provider: 'openai' } } }))).toEqual(['metadata.tags.ai_provider'])
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, tags: { ...m.tags, oidc_issuer: 'https://evil.example.com' } } }))).toEqual(['metadata.tags.oidc_issuer'])
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, tags: { ...m.tags, oidc_token_url: 'https://idp.example.com/t' } } }))).toEqual(['metadata.tags.oidc_token_url'])
  })

  it('ignores tags that do not decide where the secret goes', () => {
    const m = stored.metadata
    expect(secretDestinationChanges(stored, input({ metadata: { ...m, tags: { ...m.tags, model: 'm2' } } }))).toEqual([])
  })

  it('counts a metadata block without a field as a change of it, since the block is replaced whole', () => {
    expect(secretDestinationChanges(stored, input({ metadata: { resource_id: 'x' } }))).toEqual([
      'metadata.resource_type', 'metadata.endpoint', 'metadata.tags.ai_provider', 'metadata.tags.oidc_issuer',
    ])
  })

  it('asks nothing of a credential with no secret', () => {
    expect(secretDestinationChanges({ ...stored, has_token: false }, input({ id: 'key-2' }))).toEqual([])
  })
})

describe('secretDestinationChanges over the AI credential form', () => {
  // An edit that changes nothing, read with readAICredential and written
  // back with withAICredential as the admin console does, moves nothing.
  it('is empty for an unchanged edit of every use', () => {
    const metas: APITokenMetadata[] = [
      { resource_type: 'ai_model', endpoint: 'https://api.example.com', tags: { ai_provider: 'anthropic', ai_model: 'm' } },
      { resource_type: 'ai_model', endpoint: 'http://local.example:8080/v1', tags: { ai_provider: 'openai_compat', ai_model: 'm' } },
      { resource_type: 'ai_embedding', tags: { ai_provider: 'voyage', ai_model: 'voyage-3' } },
      { resource_type: 'ai_rerank', endpoint: 'http://gateway.example/v1', tags: { ai_provider: 'openai_compat', ai_model: 'rerank' } },
      { resource_type: 'ai_upstream', endpoint: 'https://upstream.example.com/v1', tags: {} },
      { resource_type: 'mcp_server', endpoint: 'https://mcp.example/mcp', tags: {} },
    ]
    for (const metadata of metas) {
      const t: APIToken = { ...stored, id: '', metadata }
      const out = withAICredential({ name: t.name, type: 'bearer', metadata: {} }, readAICredential(t))
      expect(secretDestinationChanges(t, { ...out, name: t.name, type: 'bearer' }), metadata.resource_type).toEqual([])
    }
  })
})
