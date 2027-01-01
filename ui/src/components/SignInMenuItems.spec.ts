import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, nextTick } from 'vue'
import SignInMenuItems from './SignInMenuItems.vue'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '../ui/dropdown-menu'

const other = { accountId: 'tenant', token: 'x', user: { id: 'd', email: 'd@example.com' } }
const store = (others: unknown[] = [other]) => ({
  otherSignIns: others, switchTo: vi.fn(() => true), signOut: vi.fn(() => true), signOutOfAll: vi.fn(),
})

async function menu(session: ReturnType<typeof store>) {
  const said: string[] = []
  const wrapper = mount(defineComponent({
    components: { SignInMenuItems, DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger },
    setup: () => ({ session, say: (what: string) => said.push(what) }),
    template: `<DropdownMenu default-open><DropdownMenuTrigger>me</DropdownMenuTrigger><DropdownMenuContent>
      <SignInMenuItems :session="session" home="/home" @add="say('add')" @signed-out="say('signedOut')"><DropdownMenuItem>Profile</DropdownMenuItem></SignInMenuItems>
    </DropdownMenuContent></DropdownMenu>`,
  }), { attachTo: document.body })
  await nextTick()
  await nextTick()
  const items = () => [...document.querySelectorAll<HTMLElement>('[role=menuitem]')]
  return { wrapper, said, labels: () => items().map(i => i.textContent!.trim()), pick: async (at: number) => { items()[at]!.click(); await nextTick() } }
}

afterEach(() => { document.body.innerHTML = '' })

describe('SignInMenuItems', () => {
  it('lists the other accounts, the app\'s own items and the ways out', async () => {
    const { wrapper, labels } = await menu(store())
    expect(labels()).toEqual(['Dd@example.com', 'Add another account', 'Profile', 'Sign out', 'Sign out of all accounts'])
    wrapper.unmount()
  })

  it('offers one way out where one account is signed in', async () => {
    const { wrapper, labels } = await menu(store([]))
    expect(labels()).toEqual(['Add another account', 'Profile', 'Sign out'])
    wrapper.unmount()
  })

  it('changes, and asks for the sign-in again when it has run out', async () => {
    const session = store()
    const first = await menu(session)
    await first.pick(0)
    expect(session.switchTo).toHaveBeenCalledWith(other, '/home')
    expect(first.said).toEqual([])
    first.wrapper.unmount()
    session.switchTo.mockReturnValue(false)
    const second = await menu(session)
    await second.pick(0)
    expect(second.said).toEqual(['add'])
    second.wrapper.unmount()
  })

  it('says that nobody is signed in any more, and only then', async () => {
    const session = store()
    const first = await menu(session)
    await first.pick(3)
    expect(first.said).toEqual([])
    first.wrapper.unmount()
    session.signOut.mockReturnValue(false)
    const second = await menu(session)
    await second.pick(3)
    expect(second.said).toEqual(['signedOut'])
    second.wrapper.unmount()
    const third = await menu(session)
    await third.pick(4)
    expect(session.signOutOfAll).toHaveBeenCalledOnce()
    expect(third.said).toEqual(['signedOut'])
    third.wrapper.unmount()
  })
})
