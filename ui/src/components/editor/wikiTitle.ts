// A wiki link's target names a note by its title; the section part after
// # is not part of the name. In a file of its own, so a page that only
// needs the title loads no parser.
export function wikiTitle(target: string): string {
  const i = target.indexOf('#')
  return (i < 0 ? target : target.slice(0, i)).trim()
}
