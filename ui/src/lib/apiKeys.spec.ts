import { describe, expect, it } from 'vitest'
import { apiKeyAccess, apiKeyExpiry, apiKeyInput, apiKeyServices, emptyAPIKeyForm, validateAPIKeyDays, validateAPIKeyName } from './apiKeys'
import { fmtDay } from './format'

describe('validateAPIKeyName', () => {
  it('takes 1 to 64 printable characters, trimmed', () => {
    for (const name of ['a', ' ci runner ', 'Käfer / 2.0 (x)', 'n'.repeat(64), '\u{1D49C}'.repeat(64), ` ${'n'.repeat(64)} `]) {
      expect(validateAPIKeyName(name), name).toBeNull()
    }
  })
  it('refuses an empty, a long and an unprintable name', () => {
    expect(validateAPIKeyName('')).toBe('A name is required.')
    expect(validateAPIKeyName('   ')).toBe('A name is required.')
    expect(validateAPIKeyName('n'.repeat(65))).toContain('at most 64')
    for (const name of ['a\tb', 'a\nb', 'a\u200bb', 'a\u00a0b', 'a\u0000']) {
      expect(validateAPIKeyName(name), JSON.stringify(name)).toContain('cannot be printed')
    }
  })
})

describe('validateAPIKeyDays', () => {
  it('takes nothing and whole days from 0 to 3650', () => {
    for (const days of ['', ' ', '0', '1', ' 30 ', '3650']) expect(validateAPIKeyDays(days), days).toBeNull()
  })
  it('refuses anything else', () => {
    for (const days of ['-1', '1.5', '3651', '1e3', 'soon', '0x10', '30 days']) {
      expect(validateAPIKeyDays(days), days).toContain('0 (no expiry) to 3650')
    }
  })
})

describe('apiKeyInput', () => {
  it('leaves out what is not set', () => {
    expect(apiKeyInput({ ...emptyAPIKeyForm(), name: ' ci ' })).toEqual({ name: 'ci' })
    expect(apiKeyInput({ name: 'ci', days: '0', readOnly: false })).toEqual({ name: 'ci' })
    expect(apiKeyInput({ name: 'ci', days: ' 90 ', readOnly: true })).toEqual({ name: 'ci', expires_in_days: 90, read_only: true })
  })
})

describe('the services of a key', () => {
  it('are sent when some are chosen', () => {
    expect(apiKeyInput({ ...emptyAPIKeyForm(), name: 'ci', services: ['knowledge_service'] })).toEqual({ name: 'ci', services: ['knowledge_service'] })
  })
  it('read as words, and none as every service', () => {
    expect(apiKeyServices({ services: ['knowledge_service', 'model_gateway'] })).toBe('Knowledge, Model gateway')
    for (const services of [undefined, []]) expect(apiKeyServices({ services })).toBe('Every service')
  })
})

describe('apiKeyExpiry', () => {
  const now = Date.parse('2026-06-15T12:00:00Z')
  const DAY = 86_400_000
  const at = (ms: number) => ({ expires_at: new Date(now + ms).toISOString() })

  it('reads a key without an expiry, or with one it cannot read, as never', () => {
    expect(apiKeyExpiry({}, now)).toMatchObject({ state: 'never', label: '', day: 'Never' })
    expect(apiKeyExpiry({ expires_at: 'x' }, now).state).toBe('never')
  })
  it('turns from active to soon to expired', () => {
    expect(apiKeyExpiry(at(14 * DAY + 1), now)).toMatchObject({ state: 'active', label: '' })
    expect(apiKeyExpiry(at(14 * DAY), now)).toMatchObject({ state: 'soon', tone: 'warn', label: 'Expires soon' })
    expect(apiKeyExpiry(at(1), now).state).toBe('soon')
    expect(apiKeyExpiry(at(0), now)).toMatchObject({ state: 'expired', tone: 'bad', label: 'Expired' })
    expect(apiKeyExpiry(at(-DAY), now).day).toBe(fmtDay(now - DAY))
  })
})

describe('apiKeyAccess', () => {
  it('names both kinds', () => {
    expect(apiKeyAccess({ read_only: true }).label).toBe('Read only')
    expect(apiKeyAccess({ read_only: false }).label).toBe('Read and write')
  })
})
