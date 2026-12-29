import { describe, expect, it } from 'vitest'
import { capabilityHint } from './capabilities'
import source from '../../../client/capability.go?raw'

describe('capabilityHint', () => {
  // A capability added to the platform fails here until it is explained.
  it('knows every capability of the platform', () => {
    const named = [...source.matchAll(/^\tCapability\w+\s*= "([^"]+)"/gm)].map(m => m[1]!)
    expect(named.length).toBeGreaterThanOrEqual(4)
    for (const c of named) expect(capabilityHint(c), c).not.toBe("The product's own")
  })

  it("calls any other the product's own", () => {
    expect(capabilityHint('jobs.run')).toBe("The product's own")
    expect(capabilityHint('constructor')).toBe("The product's own")
  })
})
