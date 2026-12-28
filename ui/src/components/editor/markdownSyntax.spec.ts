import { parser } from '@lezer/markdown'
import { describe, expect, it } from 'vitest'
import { NotesSyntax, PlainBrackets } from './markdownSyntax'
import { wikiTitle } from './wikiTitle'

const notes = parser.configure(NotesSyntax)

// The nodes of one kind in a text, as the text they cover.
function nodes(text: string, name: string): string[] {
  const out: string[] = []
  notes.parse(text).iterate({
    enter: n => {
      if (n.name === name) out.push(text.slice(n.from, n.to))
    },
  })
  return out
}

describe('wiki links', () => {
  it('reads a link, a label, a section and an embed', () => {
    const text = 'See [[Lab network]], [[Lab network|the network]], [[Backups#Restore]] and ![[Diagram]].'
    expect(nodes(text, 'WikiLink')).toEqual(['[[Lab network]]', '[[Lab network|the network]]', '[[Backups#Restore]]', '![[Diagram]]'])
    expect(nodes(text, 'WikiLinkTarget')).toEqual(['Lab network', 'Lab network', 'Backups#Restore', 'Diagram'])
    expect(nodes(text, 'WikiLinkLabel')).toEqual(['the network'])
  })

  it('reads no link that is empty, unclosed, split by a line or nested', () => {
    expect(nodes('[[ ]] [[open and [[a [b]] c]]', 'WikiLink')).toEqual([])
    expect(nodes('[[one\ntwo]]', 'WikiLink')).toEqual([])
  })

  it('leaves a link in code as code', () => {
    expect(nodes('`[[Not a link]]`', 'WikiLink')).toEqual([])
  })

  it('names a note by the target without its section', () => {
    expect(wikiTitle(' Backups#Restore ')).toBe('Backups')
    expect(wikiTitle('Lab network')).toBe('Lab network')
  })
})

describe('tags', () => {
  it('reads a tag after a space, the start, or ( [ , ;', () => {
    expect(nodes('#infra and #ops/dns, (#a1) [#b-2];#c_3', 'Hashtag')).toEqual(['#infra', '#ops/dns', '#a1', '#b-2', '#c_3'])
  })

  it('reads letters of any script', () => {
    expect(nodes('#café #日本', 'Hashtag')).toEqual(['#café', '#日本'])
  })

  it('reads no tag inside a word, before a digit, as a heading or in code', () => {
    expect(nodes('a#b #1st `#code`', 'Hashtag')).toEqual([])
    expect(nodes('# Heading', 'Hashtag')).toEqual([])
  })
})

describe('without wiki links', () => {
  const plain = parser.configure(PlainBrackets)
  function names(text: string): string[] {
    const out: string[] = []
    plain.parse(text).iterate({ enter: n => { out.push(n.name) } })
    return out
  }

  it('reads [[x]] and ![[x]] as text, and what is in them as ever', () => {
    expect(names('a [[Lab network]] b ![[Diagram]]')).toEqual(['Document', 'Paragraph'])
    expect(names('[[**x**]]')).toContain('StrongEmphasis')
  })

  it('keeps every link that is one', () => {
    for (const text of ['[x](/y)', '[[x]](/y)', '![x](/y)', '![[x]](/y)', '[x]']) {
      expect(names(text).some(n => n === 'Link' || n === 'Image'), text).toBe(true)
    }
  })

  it('reads a #word as text and a heading as a heading', () => {
    expect(names('#text and #more')).toEqual(['Document', 'Paragraph'])
    expect(names('# Heading')).toContain('ATXHeading1')
  })
})
