// The address of a link as the app's own router takes it: the path, query
// and fragment of an address of the page's own origin, and null for an
// address of another origin or scheme, or one that is not an address. For
// the host of rendered text (AssistantChat's link event) that sends a link
// to one of its own pages through its router instead of a new tab. A
// scheme-relative address (//host/path) and one with a backslash resolve
// as a browser resolves them, so neither passes for the app's own.
export function appLinkPath(href: string): string | null {
  const loc = (globalThis as { location?: Location }).location
  if (!loc || !loc.origin || loc.origin === 'null') return null
  let url: URL
  try {
    url = new URL(href, loc.href)
  } catch {
    return null
  }
  if (url.origin !== loc.origin) return null
  return url.pathname + url.search + url.hash
}
