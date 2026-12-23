import type { Module } from '../../types'
import { call, fact, inZone, rel, reply, self } from '../../build'

export const keywordModule: Module = {
  id: 'keyword',
  title: 'Keyword index',
  group: 'AI',
  icon: 'scroll',
  summary: 'An in-memory BM25 index with phrases, spelling variants and statistics for each group, that a search reads without a lock.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'Writers change one state; a search reads another that never changes. The writer\'s becomes the readers\' when a search next asks.',
      zones: [{ id: 'ai-bm25' }],
      nodes: [
        { id: 'ai-search-caller' },
        ...inZone('ai-bm25', 'ai-bm-tokenizer', 'ai-bm-parser', 'ai-bm-writer', 'ai-bm-state', 'ai-bm-groups', 'ai-bm-vocab', 'ai-bm-search'),
      ],
      relations: [
        rel('add', 'ai-search-caller', 'ai-bm-tokenizer', 'Add', 'An id, a group and weighted fields.'),
        rel('query', 'ai-search-caller', 'ai-bm-parser', 'Parse', 'The words a person typed.'),
        rel('terms-q', 'ai-bm-parser', 'ai-bm-tokenizer', 'the same terms', 'A query and a record must be cut the same way.'),
        rel('write', 'ai-bm-tokenizer', 'ai-bm-writer', 'terms', 'Cut before the lock is taken. A record with the same id is replaced.'),
        rel('publish', 'ai-bm-writer', 'ai-bm-state', 'publishes', 'Freezes what it reaches; the writer copies a page before its next change to it.'),
        rel('search', 'ai-bm-parser', 'ai-bm-search', 'Search', 'With a limit, a filter, a match mode and the groups to see.'),
        rel('read', 'ai-bm-search', 'ai-bm-state', 'reads', 'One atomic load, and no lock after it.'),
        rel('groups', 'ai-bm-search', 'ai-bm-groups', 'counts of', 'The visible groups alone, for the length and the rarity of a term.'),
        rel('vocab', 'ai-bm-search', 'ai-bm-vocab', 'variants', 'When few records match.'),
      ],
    },
    {
      type: 'sequence',
      id: 'search',
      title: 'A search',
      summary: 'A misspelled word is widened only when the plain search finds little, and only to words a visible record holds.',
      participants: ['ai-search-caller', 'ai-bm-search', 'ai-bm-state', 'ai-bm-groups', 'ai-bm-vocab'],
      messages: [
        call('ai-search-caller', 'ai-bm-search', 'Search(query, options)', 'A query with nothing but exclusions matches nothing.'),
        call('ai-bm-search', 'ai-bm-state', 'take the state', 'As it was after the last write that returned before. A write in progress is waited for, a search never.'),
        call('ai-bm-search', 'ai-bm-groups', 'the visible groups', 'Their record count, average length and term frequencies.'),
        self('ai-bm-search', 'score', 'Every record that matches a clause, less the excluded ones and those the filter refuses.'),
        call('ai-bm-search', 'ai-bm-vocab', 'close words', 'For plain terms of four letters or more, at most eight each.'),
        self('ai-bm-search', 'score again', 'A match through a variant counts 1 / (1 + edits), so an exact match stays ahead.'),
        reply('ai-bm-search', 'ai-search-caller', 'hits, total, variants', 'The best first. Total is the number before the limit.', [fact('AllFirst', 'records that match every clause come first', true)]),
      ],
      frames: [
        { tag: 'opt', title: 'fewer than ExpandBelow match and nothing is excluded', from: 4, to: 5 },
      ],
    },
    {
      type: 'reference',
      id: 'syntax',
      title: 'Query syntax',
      summary: 'What Parse makes of a query. It follows PostgreSQL\'s websearch_to_tsquery.',
      columns: [{ key: 'write', label: 'Written', mono: true }, { key: 'means', label: 'Means' }],
      rows: [
        { id: 'words', cells: { write: 'backup schedule', means: 'Both words are wanted' }, summary: 'With AllFirst, records that hold only one come after those that hold both.', sources: ['search/bm25/query.go', 'search/bm25/search.go'] },
        { id: 'phrase', cells: { write: '"backup schedule"', means: 'The words next to each other' }, summary: 'In one field of a record: a phrase never spans two.', sources: ['search/bm25/query.go', 'search/bm25/index.go'] },
        { id: 'not', cells: { write: 'backup -schedule', means: 'Without the second word' }, summary: 'A quoted phrase can be excluded as well. A query with an exclusion is never widened to variants.', sources: ['search/bm25/query.go', 'search/bm25/search.go'] },
        { id: 'or', cells: { write: 'backup or restore', means: 'Either word' }, summary: 'An or beside an exclusion, or with nothing on one side, is ignored.', sources: ['search/bm25/query.go'] },
        { id: 'compound', cells: { write: 'ai.allow_writes', means: 'The identifier as it is written' }, summary: 'It is a phrase of the whole identifier and its parts, so it finds records that hold it. A record that holds it is also found by one of its parts.', element: 'ai-bm-tokenizer', sources: ['search/bm25/tokenize.go', 'search/bm25/query.go'] },
      ],
    },
    {
      type: 'reference',
      id: 'options',
      title: 'Search options',
      summary: 'What a caller narrows and shapes a search with.',
      columns: [{ key: 'option', label: 'Option', mono: true }, { key: 'does', label: 'Does' }, { key: 'unset', label: 'Unset' }],
      rows: [
        { id: 'Limit', cells: { option: 'Limit', does: 'The most hits returned', unset: 'every match' }, summary: 'A small limit is kept with a heap, not a full sort.', sources: ['search/bm25/search.go'] },
        { id: 'Filter', cells: { option: 'Filter', does: 'Drops the records it refuses', unset: 'none dropped' }, summary: 'No lock is held while it runs, so it may call the index.', sources: ['search/bm25/search.go'] },
        { id: 'Groups', cells: { option: 'Groups', does: 'The groups the search sees', unset: 'every group' }, summary: 'An empty set sees nothing. Use it for what a caller may not see, and Filter for what they did not ask for: a filter leaves the statistics as they are.', element: 'ai-bm-groups', sources: ['search/bm25/search.go'] },
        { id: 'Match', cells: { option: 'Match', does: 'How a record that matches part of the query ranks', unset: 'AllFirst' }, summary: 'All drops it, Any ranks by score alone.', sources: ['search/bm25/search.go'] },
        { id: 'ExpandBelow', cells: { option: 'ExpandBelow', does: 'Widens to spelling variants under this many matches', unset: 'never' }, summary: 'The result names the words it added.', element: 'ai-bm-vocab', sources: ['search/bm25/search.go'] },
      ],
    },
  ],
}
