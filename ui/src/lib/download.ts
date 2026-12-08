// Saving a file the server answered (a credentials file) under the name it
// gives. Nothing here keeps the content: it goes from the answer to the
// browser's download and is released.

// attachmentFilename reads the file name of a Content-Disposition value
// (filename="...", filename=..., or filename*=UTF-8''...), keeping only its
// last path segment and no control characters. fallback is answered when
// the header names none.
export function attachmentFilename(disposition: string | null | undefined, fallback: string): string {
  const v = disposition ?? ''
  let name = ''
  const ext = /filename\*\s*=\s*([^']*)'[^']*'([^;]+)/i.exec(v)
  if (ext) {
    try {
      name = decodeURIComponent(ext[2].trim())
    } catch {
      name = ''
    }
  }
  if (!name) {
    const quoted = /filename\s*=\s*"((?:[^"\\]|\\.)*)"/i.exec(v)
    const bare = /filename\s*=\s*([^;"\s]+)/i.exec(v)
    name = quoted ? quoted[1].replace(/\\(.)/g, '$1') : bare ? bare[1] : ''
  }
  // eslint-disable-next-line no-control-regex
  name = (name.split(/[\\/]/).pop() ?? '').replace(/[\u0000-\u001f\u007f]/g, '').trim()
  return name && name !== '.' && name !== '..' ? name : fallback
}

// saveText hands text to the browser as a download named filename.
export function saveText(text: string, filename: string, type = 'text/plain'): void {
  const url = URL.createObjectURL(new Blob([text], { type }))
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.click()
  URL.revokeObjectURL(url)
}
