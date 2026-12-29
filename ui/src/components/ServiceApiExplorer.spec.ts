import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { reactive } from 'vue'
import ServiceApiExplorer from './ServiceApiExplorer.vue'
import ApiExplorer, { type ApiService } from './api-explorer/ApiExplorer.vue'
import type { OperationRule } from './api-explorer/openapi'
import type { ServiceEndpoint } from '../types/admin'

function endpoint(url: string): ServiceEndpoint {
  return { kind: '', url, health: {} }
}

function fakeSession(endpoints: Record<string, ServiceEndpoint>, auth: { token?: string; accountId?: string }) {
  return { endpoints, auth, bootstrapEndpoints: vi.fn(), authForURL: vi.fn(async (_url: string) => auth) }
}

function mountExplorer(session: ReturnType<typeof fakeSession>, props: Record<string, unknown> = {}) {
  return mount(ServiceApiExplorer as any, {
    props: { session, ...props },
    global: { stubs: { ApiExplorer: true } },
  })
}

describe('ServiceApiExplorer', () => {
  const endpoints = {
    login_service: endpoint('https://admin.example.com'),
    controller_service: endpoint('nats://nats.example.com:4222'),
    knowledge_service: endpoint('https://kg.example.com'),
    command_service: endpoint('wss://cmd.example.com'),
    socket_only: endpoint('tcp://raw.example.com:9000'),
    admin_service: endpoint('https://admin.example.com'),
  }

  it('lists the HTTP services of the endpoint map, with their documents, primary first', () => {
    const session = fakeSession(endpoints, { token: 't' })
    const wrapper = mountExplorer(session, { primary: 'knowledge_service' })
    expect(session.bootstrapEndpoints).toHaveBeenCalledOnce()
    const services = wrapper.findComponent(ApiExplorer).props('services') as ApiService[]
    expect(services).toEqual([
      { name: 'knowledge_service', baseUrl: 'https://kg.example.com', specUrl: 'https://kg.example.com/api/v1/openapi.json' },
      { name: 'admin_service', baseUrl: 'https://admin.example.com', specUrl: 'https://admin.example.com/api/v1/openapi.json' },
      { name: 'command_service', baseUrl: 'https://cmd.example.com', specUrl: 'https://cmd.example.com/api/v1/openapi.json' },
    ])
  })

  it('puts the included services ahead and skips the excluded kinds', () => {
    const session = fakeSession(endpoints, {})
    const own: ApiService = { name: 'admin', baseUrl: '', specUrl: '/api/v1/openapi.json' }
    const wrapper = mountExplorer(session, { include: [own], exclude: ['login_service', 'controller_service', 'admin_service', 'command_service'] })
    const services = wrapper.findComponent(ApiExplorer).props('services') as ApiService[]
    expect(services.map(s => s.name)).toEqual(['admin', 'knowledge_service'])
  })

  it('hands the explorer the bearer the session has for the address, with the account, and nothing without a token', async () => {
    type Headers = (url: string) => Promise<Record<string, string>>
    const session = fakeSession(endpoints, { token: 'made-up-jwt', accountId: 'ACCT' })
    const headers = mountExplorer(session).findComponent(ApiExplorer).props('authHeaders') as Headers
    expect(await headers('https://kg.example.com')).toEqual({ Authorization: 'Bearer made-up-jwt', 'X-Blackbox-AccountID': 'ACCT' })
    expect(session.authForURL).toHaveBeenCalledWith('https://kg.example.com')
    session.authForURL.mockRejectedValueOnce(new Error('not now'))
    await expect(headers('https://kg.example.com')).rejects.toThrow('not now')

    const without = mountExplorer(fakeSession(endpoints, { accountId: 'ACCT' }))
    expect(await (without.findComponent(ApiExplorer).props('authHeaders') as Headers)('https://kg.example.com')).toEqual({})
  })

  it('gives the explorer the session rule, following the session, or the host\'s own', () => {
    const session = reactive({ ...fakeSession({}, {}), canWrite: false })
    const rule = mountExplorer(session).findComponent(ApiExplorer).props('mayRun') as OperationRule
    const put = { service: 's', method: 'PUT', path: '/x', op: {} }
    expect(rule(put)).toBe('Your account is read-only')
    expect(rule({ ...put, method: 'GET' })).toBe(true)
    session.canWrite = true
    expect(rule(put)).toBe(true)

    const own: OperationRule = () => false
    expect(mountExplorer(session, { mayRun: own }).findComponent(ApiExplorer).props('mayRun')).toBe(own)
  })

  it('passes readOnly through', () => {
    const wrapper = mountExplorer(fakeSession({}, {}), { readOnly: true })
    expect(wrapper.findComponent(ApiExplorer).props('readOnly')).toBe(true)
  })
})
