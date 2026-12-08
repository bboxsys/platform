import { describe, it, expect, vi, afterEach } from 'vitest'
import { attachmentFilename, saveText } from './download'

describe('attachmentFilename', () => {
  it('reads the quoted, bare and extended forms', () => {
    expect(attachmentFilename('attachment; filename="ada@example.com.creds"', 'x')).toBe('ada@example.com.creds')
    expect(attachmentFilename('attachment; filename=svc.creds', 'x')).toBe('svc.creds')
    expect(attachmentFilename("attachment; filename*=UTF-8''caf%C3%A9.creds", 'x')).toBe('café.creds')
    expect(attachmentFilename('attachment; filename="a\\"b.creds"', 'x')).toBe('a"b.creds')
  })

  it('keeps only the last path segment and drops control characters', () => {
    expect(attachmentFilename('attachment; filename="../../etc/passwd"', 'x')).toBe('passwd')
    expect(attachmentFilename('attachment; filename="..\\\\svc.creds"', 'x')).toBe('svc.creds')
    expect(attachmentFilename('attachment; filename="a\u0001b.creds"', 'x')).toBe('ab.creds')
  })

  it('falls back when the header names nothing usable', () => {
    expect(attachmentFilename(null, 'me.creds')).toBe('me.creds')
    expect(attachmentFilename('attachment', 'me.creds')).toBe('me.creds')
    expect(attachmentFilename('attachment; filename=".."', 'me.creds')).toBe('me.creds')
    expect(attachmentFilename('attachment; filename=""', 'me.creds')).toBe('me.creds')
  })
})

describe('saveText', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('downloads the text as it is under the name given, and releases it', async () => {
    let saved: Blob | undefined
    const create = vi.spyOn(URL, 'createObjectURL').mockImplementation(b => {
      saved = b as Blob
      return 'blob:made-up'
    })
    const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    let clicked: HTMLAnchorElement | undefined
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      clicked = this
    })

    saveText('line one\nline two\n', 'svc.creds')

    expect(create).toHaveBeenCalledTimes(1)
    expect(await saved!.text()).toBe('line one\nline two\n')
    expect(clicked?.download).toBe('svc.creds')
    expect(revoke).toHaveBeenCalledWith('blob:made-up')
  })
})
