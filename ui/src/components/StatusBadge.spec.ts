import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import StatusBadge from './StatusBadge.vue'

// A state is a word with its tone, never color alone: the badge always
// shows the status as text, and a status it does not know keeps no tone.
describe('StatusBadge', () => {
  it.each([
    ['active', 'emerald'],
    ['pending', 'amber'],
    ['revoked', 'red'],
  ])('shows %s as its word with a tone', (status, hue) => {
    const wrapper = mount(StatusBadge, { props: { status } })
    expect(wrapper.text()).toBe(status)
    expect(wrapper.classes().join(' ')).toContain(`${hue}-`)
  })

  it('shows a status it does not know as its word alone', () => {
    const wrapper = mount(StatusBadge, { props: { status: 'offline' } })
    expect(wrapper.text()).toBe('offline')
    expect(wrapper.classes().join(' ')).not.toMatch(/(emerald|amber|red)-/)
  })

  it('renders the status as text, never as markup', () => {
    const wrapper = mount(StatusBadge, { props: { status: '<img src=x onerror=alert(1)>' } })
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.text()).toBe('<img src=x onerror=alert(1)>')
  })
})
