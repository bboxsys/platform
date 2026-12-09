import { describe, expect, it } from 'vitest'
import { httpStatusText } from './httpStatus'

describe('httpStatusText', () => {
  it('names a status by number or by string', () => {
    expect(httpStatusText(200)).toBe('OK')
    expect(httpStatusText('404')).toBe('Not Found')
    expect(httpStatusText(410)).toBe('Gone')
    expect(httpStatusText(429)).toBe('Too Many Requests')
    expect(httpStatusText(431)).toBe('Request Header Fields Too Large')
  })

  it('answers the empty string for a status it does not know', () => {
    expect(httpStatusText(299)).toBe('')
    expect(httpStatusText('default')).toBe('')
    expect(httpStatusText('')).toBe('')
  })

  it('never answers a value inherited from Object', () => {
    expect(httpStatusText('constructor')).toBe('')
    expect(httpStatusText('toString')).toBe('')
  })
})
