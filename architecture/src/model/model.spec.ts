import { describe, expect, it } from 'vitest'
import { ARCHITECTURES, detailFor, problems, tableFor } from './index'

describe('the architecture model', () => {
  it('has no dangling reference', () => {
    expect(problems()).toEqual([])
  })

  it('opens every item of every view in the inspector', () => {
    for (const arch of ARCHITECTURES) {
      for (const m of arch.modules) {
        for (const a of m.artifacts) {
          const where = `${arch.id}/${m.id}/${a.id}`
          expect(detailFor(arch, m, a, 'about'), where).not.toBeNull()
          for (const row of tableFor(a)) {
            expect(detailFor(arch, m, a, row.key), `${where} ${row.key}`).not.toBeNull()
          }
          if (a.type === 'reference') {
            for (const r of a.rows) expect(detailFor(arch, m, a, `t:${r.id}`), `${where} ${r.id}`).not.toBeNull()
          }
        }
      }
    }
  })

  it('gives every architecture a landing page with a view', () => {
    for (const arch of ARCHITECTURES) {
      expect(arch.modules[0]?.artifacts.length ?? 0, arch.id).toBeGreaterThan(0)
      for (const m of arch.modules) expect(m.artifacts.length, `${arch.id}/${m.id}`).toBeGreaterThan(0)
    }
  })

  it('names no host but example.com', () => {
    // The repository's rule: nothing here names an installation.
    const text = JSON.stringify(ARCHITECTURES)
    const hosts = text.match(/\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:com|net|org|io|dev|local|internal)\b/gi) ?? []
    expect(hosts.filter(h => !/(^|\.)example\.com$/i.test(h))).toEqual([])
  })
})
