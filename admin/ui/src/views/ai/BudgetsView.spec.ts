import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { HttpError } from '@bboxsys/ui'
import type { AIBudgetGroup, AIBudgetSettings } from '@/api/admin'
import AIBudgetDialog from '@/components/AIBudgetDialog.vue'
import { Select } from '@/components/ui/select'
import BudgetsView from './BudgetsView.vue'

const api = vi.hoisted(() => ({
  get: vi.fn(), putDefault: vi.fn(), deleteDefault: vi.fn(), putAccount: vi.fn(), deleteAccount: vi.fn(), putUser: vi.fn(), deleteUser: vi.fn(),
  putGroup: vi.fn(), deleteGroup: vi.fn(),
}))
vi.mock('@/api/admin', () => ({
  aiApi: { budgets: api },
  accountsApi: { list: async () => [{ id: 'A1', name: 'Acme' }] },
  usersApi: { list: async () => [{ publicKey: 'U1', email: 'ann@example.com' }] },
  identitiesApi: { names: async () => [] },
  identityNamesMax: 100,
}))

const empty: AIBudgetSettings = { max_in_flight: 7, limits: [], groups: [], rows: [], day_ends: '2026-12-27T00:00:00Z', month_ends: '2027-01-01T00:00:00Z' }
const user = {
  account_id: 'A1', account_name: 'Acme', user_id: 'U1', user_label: 'ann@example.com',
  day_micros: 5_000_000, month_micros: 5_000_000, budget: { daily_usd: '5' }, source: 'user' as const,
}

let w: VueWrapper
beforeEach(() => { for (const f of Object.values(api)) f.mockReset().mockResolvedValue({}) })
afterEach(() => { w.unmount(); document.body.innerHTML = '' })

async function open(answer: AIBudgetSettings | Error) {
  if (answer instanceof Error) api.get.mockRejectedValue(answer)
  else api.get.mockResolvedValue(answer)
  w = mount(BudgetsView, { attachTo: document.body })
  await flushPromises()
}

async function press(label: string) {
  const button = [...document.body.querySelectorAll('button')].find(b => b.getAttribute('aria-label') === label || b.textContent!.trim() === label)
  button!.click()
  await flushPromises()
}

async function submit(daily: string) {
  const input = document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!
  input.value = daily
  input.dispatchEvent(new Event('input'))
  // The field hands its text on a tick later.
  await flushPromises()
  document.body.querySelector('#ai-budget-form')!.dispatchEvent(new Event('submit', { cancelable: true }))
  await flushPromises()
}

describe('BudgetsView', () => {
  it('shows no limits', async () => {
    await open(empty)
    expect(w.findAll('[data-default]').map(d => d.text())).toEqual([expect.stringContaining('no limit'), expect.stringContaining('no limit')])
    expect(w.text()).toContain('No spend recorded this month')
    expect(w.text()).toContain('UTC')
    expect(w.get('[data-rules]').text()).toContain('at most 7 runs in progress at once')
  })

  it('says that budgets are not available', async () => {
    await open(new HttpError(503, '{"error":"their store could not be opened"}'))
    expect(w.text()).toContain('Budgets are not available')
    expect(w.text()).toContain('their store could not be opened')
    expect(w.text()).toContain('Unless this installation runs with ai.budgets_optional, the assistant refuses runs')
    expect(w.find('[data-rules]').exists()).toBe(false)
    expect(w.find('table').exists()).toBe(false)
    expect(w.text()).not.toContain('Set a budget')
  })

  it("marks a reached limit and removes it by the user's route", async () => {
    await open({ ...empty, rows: [user] })
    expect(w.text()).toContain('100%, limit reached')
    expect(w.text()).toContain('Budget reached')
    expect(w.text()).toContain('own limit')
    await press('Remove limit')
    await press('Remove')
    expect(api.deleteUser).toHaveBeenCalledWith('A1', 'U1')
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('checks an amount before it is sent and shows what the server refuses', async () => {
    await open({ ...empty, rows: [user] })
    await press('Edit limit')
    await submit('1.2345678')
    expect(api.putUser).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('at most six decimals')

    api.putUser.mockRejectedValueOnce(new HttpError(400, '{"error":"daily_usd: refused here"}'))
    await submit('7.50')
    expect(api.putUser).toHaveBeenCalledWith('A1', 'U1', { daily_usd: '7.50' })
    expect(document.body.textContent).toContain('daily_usd: refused here')

    await submit('8')
    expect(document.body.querySelector('#ai-budget-form')).toBeNull()
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('sets the default for users', async () => {
    await open(empty)
    await w.get('[data-default="user"] button').trigger('click')
    await flushPromises()
    await submit('2')
    expect(api.putDefault).toHaveBeenCalledWith('user', { daily_usd: '2' })
  })

  it('saves no limit only by the explicit choice', async () => {
    await open({ ...empty, rows: [user] })
    await press('Edit limit')
    await submit('')
    expect(api.putUser).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Enter a daily amount')

    document.body.querySelector<HTMLElement>('#ai-budget-no-limit')!.click()
    await flushPromises()
    expect(document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!.disabled).toBe(true)
    document.body.querySelector('#ai-budget-form')!.dispatchEvent(new Event('submit', { cancelable: true }))
    await flushPromises()
    expect(api.putUser).toHaveBeenCalledWith('A1', 'U1', {})
  })

  it('opens an exempt user with the choice made, and a default without it', async () => {
    const exempt = { ...user, budget: {} }
    await open({ ...empty, rows: [exempt], limits: [{ scope: 'user', account_id: 'A1', user_id: 'U1', budget: {} }] })
    await press('Edit limit')
    expect(document.body.querySelector('#ai-budget-no-limit')!.getAttribute('aria-checked')).toBe('true')
    await press('Cancel')
    await w.get('[data-default="user"] button').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('#ai-budget-no-limit')).toBeNull()
    await submit('')
    expect(api.putDefault).not.toHaveBeenCalled()
  })

  it('shows a 404 of a row in the notice, and of a chosen account or user under its field', async () => {
    const missing = new HttpError(404, '{"error":"no such target"}')
    api.putUser.mockRejectedValue(missing)
    api.putAccount.mockRejectedValue(missing)
    await open({ ...empty, rows: [user] })
    await press('Edit limit')
    await submit('3')
    expect(document.body.querySelector('#ai-budget-form [data-slot="app-notice"]')!.textContent).toContain('no such target')
    await press('Cancel')

    await press('Set a budget')
    const selects = () => w.getComponent(AIBudgetDialog).findAllComponents(Select)
    selects()[0]!.vm.$emit('update:modelValue', 'A1')
    await flushPromises()
    await submit('3')
    expect(document.body.querySelector('#ai-budget-account-error')!.textContent).toBe('no such target')
    selects()[1]!.vm.$emit('update:modelValue', 'U1')
    await flushPromises()
    expect(document.body.querySelector('#ai-budget-account-error')).toBeNull()
    await submit('3')
    expect(document.body.querySelector('#ai-budget-user-error')!.textContent).toBe('no such target')
    expect(document.body.querySelector('#ai-budget-form [data-slot="app-notice"]')).toBeNull()
  })
})

describe('BudgetsView groups', () => {
  const group = (g: Partial<AIBudgetGroup> = {}): AIBudgetGroup =>
    ({ account_id: 'A1', account_name: 'Acme', group: 'family', members: 2, day_micros: 3_000_000, month_micros: 9_000_000, ...g })
  const family = group({ budget: { daily_usd: '5' }, set_by: 'A0:root@example.com', set_at: '2026-12-26T10:00:00Z' })

  async function openGroups(groups: AIBudgetGroup[], more: Partial<AIBudgetSettings> = {}) {
    await open({ ...empty, groups, ...more })
    await w.findAll('[role="tab"]').find(t => t.text().startsWith('Groups'))!.trigger('click')
    await flushPromises()
  }

  async function type(id: string, text: string) {
    const input = document.body.querySelector<HTMLInputElement>(id)!
    input.value = text
    input.dispatchEvent(new Event('input'))
    await flushPromises()
  }

  async function pickGroup() {
    await press('Set a budget')
    const selects = () => w.getComponent(AIBudgetDialog).findAllComponents(Select)
    selects()[0]!.vm.$emit('update:modelValue', 'A1')
    await flushPromises()
    selects()[1]!.vm.$emit('update:modelValue', '__group__')
    await flushPromises()
  }

  it('says that there are no groups', async () => {
    await openGroups([])
    expect(w.text()).toContain('No user is in a group')
    expect(w.get('[data-group-rules]').text()).toContain('what each member may spend')
    expect(w.get('[data-group-rules]').text()).toContain('no limit holds it')
  })

  it('shows none set, an allowance and an exemption', async () => {
    await openGroups([group({ group: 'guests' }), family, group({ group: 'admins', budget: {} })])
    const rows = w.findAll('tbody tr').map(r => r.text())
    expect(rows[0]).toContain('none set')
    expect(rows[1]).toContain('$5 a day')
    expect(rows[1]).toContain('$3.00')
    expect(rows[1]).toContain('$9.00')
    expect(rows[1]).not.toContain('%')
    expect(rows[2]).toContain('no limit')
    expect(rows[2]).toContain('exempt from the default for users')
    expect(w.findAll('[aria-label="Set allowance"]')).toHaveLength(1)
    expect(w.findAll('[aria-label="Remove allowance"]')).toHaveLength(2)
  })

  it('sets an allowance, with the guard against an empty one', async () => {
    await openGroups([group()])
    await press('Set allowance')
    await submit('')
    expect(api.putGroup).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Enter a daily amount')
    await submit('2.50')
    expect(api.putGroup).toHaveBeenCalledWith('A1', 'family', { daily_usd: '2.50' })
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('exempts by the explicit choice, and opens an exempt group with it made', async () => {
    await openGroups([group({ budget: {} })])
    await press('Edit allowance')
    expect(document.body.querySelector('#ai-budget-no-limit')!.getAttribute('aria-checked')).toBe('true')
    expect(document.body.textContent).toContain('members are exempt from the default for users')
    document.body.querySelector('#ai-budget-form')!.dispatchEvent(new Event('submit', { cancelable: true }))
    await flushPromises()
    expect(api.putGroup).toHaveBeenCalledWith('A1', 'family', {})
  })

  it('offers no allowance for a name the route cannot carry', async () => {
    await openGroups([group({ group: '/admins' })])
    const button = w.get('[aria-label="Set allowance"]')
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.attributes('title')).toContain('slash')
  })

  it("removes an allowance by the group's route", async () => {
    await openGroups([family], { default_user: { scope: 'default_user', budget: { daily_usd: '1' } } })
    await press('Remove allowance')
    expect(document.body.textContent).toContain('or the default for users: $1 a day')
    await press('Remove')
    expect(api.deleteGroup).toHaveBeenCalledWith('A1', 'family')
  })

  it('sets a budget for a known group or a new one', async () => {
    await open({ ...empty, groups: [family, group({ account_id: 'A2', group: 'elsewhere' })] })
    await pickGroup()
    expect([...document.body.querySelectorAll('#ai-budget-groups option')].map(o => o.getAttribute('value'))).toEqual(['family'])
    await submit('3')
    expect(document.body.querySelector('#ai-budget-group-error')!.textContent).toContain('Choose a group')
    expect(api.putGroup).not.toHaveBeenCalled()

    // A known group shows its allowance; leaving it clears that again.
    await type('#ai-budget-group', 'family')
    expect(document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!.value).toBe('5')
    await type('#ai-budget-group', 'family 2')
    expect(document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!.value).toBe('')

    // Amounts typed first stay while a new name is typed.
    await type('#ai-budget-daily', '4')
    await type('#ai-budget-group', ' new ones ')
    expect(document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!.value).toBe('4')
    await submit('4')
    expect(api.putGroup).toHaveBeenCalledWith('A1', 'new ones', { daily_usd: '4' })
  })

  it("never takes a group's limit for the account's own", async () => {
    await open({ ...empty, groups: [family], limits: [{ scope: 'group', account_id: 'A1', group: 'family', budget: { daily_usd: '5' } }] })
    await press('Set a budget')
    w.getComponent(AIBudgetDialog).findAllComponents(Select)[0]!.vm.$emit('update:modelValue', 'A1')
    await flushPromises()
    expect(document.body.querySelector<HTMLInputElement>('#ai-budget-daily')!.value).toBe('')
  })

  it("shows a user's groups and the one that holds them, and filters by a group", async () => {
    const ann = { ...user, groups: ['family', 'chess', 'garden', 'books'], source: 'group' as const, group: 'family' }
    const bob = { ...user, user_id: 'U2', user_label: 'bob@example.com', source: 'default_user' as const }
    await open({ ...empty, groups: [family], rows: [ann, bob] })
    const rows = () => w.findAll('tbody tr')
    expect(rows()[0]!.get('[data-groups]').text()).toContain('+1')
    expect(rows()[0]!.text()).toContain('group family')
    expect(rows()[1]!.find('[data-groups]').exists()).toBe(false)
    expect(w.find('[aria-label="Remove limit"]').exists()).toBe(false)
    await w.get('input[aria-label="Filter rows"]').setValue('books')
    expect(rows()).toHaveLength(1)
    expect(rows()[0]!.text()).toContain('ann@example.com')
  })
})
