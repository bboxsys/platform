import { describe, expect, it } from 'vitest'
import { createApp } from 'vue'
import ServiceCapabilities from './ServiceCapabilities.vue'

function draw(capabilities?: string[] | null) {
  const root = document.createElement('div')
  createApp(ServiceCapabilities, { capabilities }).mount(root)
  return root
}

describe('ServiceCapabilities', () => {
  it('names each with what it opens, and has no control', () => {
    const root = draw(['agents.manage', 'jobs.run'])
    const badges = [...root.querySelectorAll('[title]')]
    expect(badges.map(b => b.textContent)).toEqual(['agents.manage', 'jobs.run'])
    expect(badges[0]!.getAttribute('title')).toContain('managed agents')
    expect(root.querySelectorAll('button, input, a, select')).toHaveLength(0)
  })

  it('shows nothing for a service that holds none', () => {
    expect(draw().textContent).toBe('')
    expect(draw([]).textContent).toBe('')
    expect(draw(null).textContent).toBe('')
  })
})
