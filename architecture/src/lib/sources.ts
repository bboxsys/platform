// Where a "Defined in" entry opens: the file or directory on GitHub. A
// source is a path in bboxsys/platform unless it carries another
// repository's name as a prefix (`store:tx.go`).
const REPOS: Record<string, string> = {
  store: 'https://github.com/bboxsys/store',
}
const PLATFORM = 'https://github.com/bboxsys/platform'

function inRepo(repo: string, path: string): string {
  // A path that ends in a slash, or has no file extension in its last
  // segment, is a directory.
  const last = path.replace(/\/$/, '').split('/').pop() ?? ''
  const dir = path.endsWith('/') || !last.includes('.')
  return `${repo}/${dir ? 'tree' : 'blob'}/main/${path.replace(/\/$/, '')}`
}

export function sourceHref(source: string): string | undefined {
  // Anything that is not a plain path (a command, a sentence) has no address.
  if (/\s/.test(source)) return undefined
  const prefixed = source.match(/^([a-z-]+):(.+)$/)
  if (prefixed) {
    const repo = REPOS[prefixed[1] ?? '']
    return repo ? inRepo(repo, prefixed[2] ?? '') : undefined
  }
  return inRepo(PLATFORM, source)
}
