import { describe, expect, it } from 'vitest'
import { capabilityHint } from './capabilities'

// That the platform's own are all here is checked on the Go side
// (admin/capabilities_test.go).
describe('capabilityHint', () => {
  it('says what a capability of the platform opens', () => {
    expect(capabilityHint('gateway.read')).toContain('spend')
  })

  it("calls any other the product's own", () => {
    expect(capabilityHint('jobs.run')).toBe("The product's own")
    expect(capabilityHint('constructor')).toBe("The product's own")
  })
})
