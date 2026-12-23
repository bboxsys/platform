import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, reactive } from 'vue'
import WriteGate from './WriteGate.vue'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

const session = reactive({ canWrite: false, canAdminister: false, isSuperAdmin: false })
vi.mock('@/stores/session', () => ({ useSessionStore: () => session }))

beforeEach(() => Object.assign(session, { canWrite: false, canAdminister: false, isSuperAdmin: false }))
afterEach(() => { document.body.innerHTML = '' })

const tooltip = () => document.body.querySelector('[data-slot="tooltip-content"]')

function mountForm() {
  const pressed = vi.fn()
  const submitted = vi.fn()
  const w = mount(defineComponent({
    components: { WriteGate, Button },
    props: { more: Boolean },
    setup: () => ({ pressed, submitted }),
    template: `
      <form @submit.prevent="submitted">
        <WriteGate class="gap-2">
          <Button type="submit">Save</Button>
          <Button v-if="more" type="button" @click="pressed">Remove</Button>
        </WriteGate>
      </form>`,
  }), { attachTo: document.body, props: { more: false } })
  return { w, pressed, submitted }
}

describe('WriteGate', () => {
  it('keeps a refused control in the tab order, described by the reason', async () => {
    const { w, submitted } = mountForm()
    const button = w.get('button')
    expect(button.attributes('disabled')).toBeUndefined()
    expect(button.attributes('aria-disabled')).toBe('true')
    expect(document.getElementById(button.attributes('aria-describedby')!)!.textContent).toBe('Your account is read-only')

    button.element.focus()
    await flushPromises()
    expect(document.activeElement).toBe(button.element)
    expect(tooltip()!.textContent).toContain('Your account is read-only')

    button.element.click()
    await flushPromises()
    expect(submitted).not.toHaveBeenCalled()
    w.unmount()
  })

  it('holds a control that is unavailable to a caller who may write', async () => {
    Object.assign(session, { canWrite: true })
    const pressed = vi.fn()
    const w = mount(WriteGate, { attachTo: document.body, props: { unavailable: 'Not in another account' }, slots: { default: '<button>Delete</button>' } })
    w.element.querySelector('button')!.addEventListener('click', pressed)
    const button = w.get('button')
    expect(document.getElementById(button.attributes('aria-describedby')!)!.textContent).toBe('Not in another account')
    button.element.click()
    expect(pressed).not.toHaveBeenCalled()

    await w.setProps({ unavailable: '' })
    expect(button.attributes('aria-disabled')).toBeUndefined()
    button.element.click()
    expect(pressed).toHaveBeenCalledOnce()
    w.unmount()
  })

  it('covers a control that appears later', async () => {
    const { w, pressed } = mountForm()
    await w.setProps({ more: true })
    const later = w.findAll('button')[1]!
    expect(later.attributes('aria-disabled')).toBe('true')
    later.element.click()
    expect(pressed).not.toHaveBeenCalled()
    w.unmount()
  })

  it('leaves the control alone for a caller who may, and follows the roles', async () => {
    const { w, submitted } = mountForm()
    session.canWrite = true
    await flushPromises()
    const button = w.get('button')
    expect(button.attributes('aria-disabled')).toBeUndefined()
    expect(button.attributes('aria-describedby')).toBeUndefined()
    button.element.focus()
    await flushPromises()
    expect(tooltip()).toBeNull()
    await button.trigger('submit')
    expect(submitted).toHaveBeenCalledOnce()

    session.canWrite = false
    await flushPromises()
    expect(button.attributes('aria-disabled')).toBe('true')
    w.unmount()
  })

  it('leaves a refused menu item within reach of the arrow keys and holds it', async () => {
    const chosen = vi.fn()
    const w = mount(defineComponent({
      components: { WriteGate, DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger },
      setup: () => ({ chosen }),
      template: `
        <DropdownMenu default-open>
          <DropdownMenuTrigger>Actions</DropdownMenuTrigger>
          <DropdownMenuContent>
            <WriteGate needs="superAdministrator"><DropdownMenuItem @click="chosen">Delete</DropdownMenuItem></WriteGate>
          </DropdownMenuContent>
        </DropdownMenu>`,
    }), { attachTo: document.body })
    await flushPromises()
    const item = document.body.querySelector<HTMLElement>('[role="menuitem"]')!
    expect(item.getAttribute('aria-disabled')).toBe('true')
    expect(item.hasAttribute('data-disabled')).toBe(false)
    item.focus()
    item.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await flushPromises()
    expect(item.getAttribute('aria-disabled')).toBe('true')
    expect(chosen).not.toHaveBeenCalled()
    expect(document.body.querySelector('[role="menuitem"]')).not.toBeNull()
    expect(tooltip()!.textContent).toContain('Needs a super administrator')
    w.unmount()
  })
})
