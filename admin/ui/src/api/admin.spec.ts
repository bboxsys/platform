import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { aiApi } from './admin'

const fetched = vi.fn()

beforeEach(() => {
  setActivePinia(createPinia())
  fetched.mockReset().mockImplementation(async () => new Response('{}', { headers: { 'Content-Type': 'application/json' } }))
  vi.stubGlobal('fetch', fetched)
})
afterEach(() => vi.unstubAllGlobals())

it("encodes a group's name in the path of its allowance", async () => {
  const path = '/api/v1/ai/budgets/accounts/A1/groups/Lab%20%26%20home%2Fkids%3F%23%C3%A9'
  await aiApi.budgets.putGroup('A1', 'Lab & home/kids?#é', { daily_usd: '5' })
  await aiApi.budgets.deleteGroup('A1', 'Lab & home/kids?#é')
  const calls = fetched.mock.calls.map(([url, init]) => [new URL(String(url), 'http://admin.example').pathname, (init as RequestInit).method])
  expect(calls).toEqual([[path, 'PUT'], [path, 'DELETE']])
  expect(JSON.parse(String((fetched.mock.calls[0]![1] as RequestInit).body))).toEqual({ daily_usd: '5' })
})
