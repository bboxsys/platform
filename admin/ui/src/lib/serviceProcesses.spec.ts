import { describe, expect, it } from 'vitest'
import type { ServiceProcess } from '@/api/admin'
import { kindLabel, pairCommand, pairs, processState, SILENT_AFTER_MS } from './serviceProcesses'

const now = Date.parse('2026-01-02T03:04:05Z')
const at = (ago: number) => new Date(now - ago).toISOString()
const process = (p: Partial<ServiceProcess> = {}): ServiceProcess => ({ process: 'knowledge', kind: 'host', services: [], ...p })

describe('processState', () => {
  it('is reporting until the last report is older than two minutes', () => {
    expect(processState(process({ reported_at: at(15_000) }), now).label).toBe('Reporting')
    expect(processState(process({ reported_at: at(SILENT_AFTER_MS) }), now).label).toBe('Reporting')
    expect(processState(process({ reported_at: at(SILENT_AFTER_MS + 1) }), now)).toMatchObject({ tone: 'bad', label: 'Silent' })
  })

  it('does not call a process silent that the admin server has no report of', () => {
    expect(processState(process({ joined_at: at(3_600_000) }), now)).toMatchObject({ tone: 'warn', label: 'No report' })
    expect(processState(process(), now)).toMatchObject({ tone: 'muted', label: 'Not joined' })
    expect(processState(process({ kind: '' }), now).label).toBe('Here')
  })
})

it('pairs a process of a host alone', () => {
  expect(pairs(process())).toBe(true)
  expect(pairs(process({ kind: 'kubernetes' }))).toBe(false)
  expect(pairs(process({ kind: '' }))).toBe(false)
  expect([process(), process({ kind: 'kubernetes' }), process({ kind: '' })].map(kindLabel)).toEqual(['Host', 'Kubernetes', 'Admin server'])
})

it("names the product's server in the command", () => {
  expect(pairCommand('product-agent', 'bbs1.x')).toBe('product service pair bbs1.x')
})
