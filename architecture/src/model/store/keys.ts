import type { MatrixCell, Module, ReferenceRow } from '../types'
import { fact, inZone, nodes, rel } from '../build'

function helper(id: string, name: string, result: string, summary: string, source: string, notes?: string[]): ReferenceRow {
  return { id, cells: { name, result }, summary, notes, sources: [source] }
}

const VERBATIM = 'Taken as given: include the trailing colon to mean one whole segment.'
const APPENDS = 'The method appends the colon: pass the prefix without one.'
const SCOPED = 'The method builds {accountID}:{prefix}: itself: pass a bare prefix.'

function cell(row: string, col: string, state: string, summary: string): MatrixCell {
  return { row, col, state, summary }
}

export const keysModule: Module = {
  id: 'keys',
  title: 'Keys',
  group: 'Data',
  icon: 'key',
  summary: 'The key layout is a contract between every consumer: it separates accounts, orders records and is the only index there is.',
  artifacts: [
    {
      type: 'graph',
      id: 'shapes',
      title: 'Key shapes',
      summary: 'What builds a key, and the shapes it takes. Segments are separated by a colon; nothing else in the store tells one kind of record, or one tenant, from another.',
      zones: [{ id: 'z-st-package' }, { id: 'z-st-keyspace' }],
      nodes: [
        ...nodes('st-caller'),
        ...inZone('z-st-package', 'st-scoped', 'st-key-builders', 'st-single', 'st-query', 'st-sequence'),
        ...inZone('z-st-keyspace', 'st-key-account', 'st-key-global', 'st-key-time', 'st-key-index', 'st-lease'),
      ],
      relations: [
        rel('call-scoped', 'st-caller', 'st-scoped', 'account, prefix, key', 'Bare parts, with no colons in the account ID or the prefix.'),
        rel('call-builders', 'st-caller', 'st-key-builders', 'segments', 'JoinKey for segments from outside: an external id, a tag, a file name.'),
        rel('call-single', 'st-caller', 'st-single', 'a whole key', 'The plain methods take the key as it is.'),
        rel('scoped-builders', 'st-scoped', 'st-key-builders', 'ScopedKey', 'After checking that neither part is empty or holds a colon.'),
        rel('to-account', 'st-key-builders', 'st-key-account', 'builds', 'Every record of an account under one prefix.'),
        rel('to-global', 'st-single', 'st-key-global', 'writes', 'System configuration, and records that belong to no account.'),
        rel('to-index', 'st-single', 'st-key-index', 'writes', 'The consumer writes and removes its own index keys.'),
        rel('to-time', 'st-query', 'st-key-time', 'reads two times', 'A TimeRange compares the segment after the prefix with its start and the next with its end.'),
        rel('to-lease', 'st-sequence', 'st-lease', 'keeps', '8 binary bytes under a prefix nothing reads as JSON.'),
      ],
    },
    {
      type: 'matrix',
      id: 'prefix',
      title: 'Who adds the colon',
      summary: 'The method families treat a prefix differently, which is easy to break and hard to notice: a doubled colon matches nothing, and a missing one matches the neighbours too.',
      rowTitle: 'Methods',
      colTitle: 'What to pass',
      rows: [
        { id: 'get', label: 'Get, GetWithQuery', element: 'st-query' },
        { id: 'delete', label: 'DeleteByPrefix', element: 'st-bulk' },
        { id: 'scan', label: 'Tx.Scan', element: 'st-scan' },
        { id: 'count', label: 'GetCount', element: 'st-query' },
        { id: 'one', label: 'GetOneByFilter, GetOneByFilterRaw', element: 'st-query' },
        { id: 'stream', label: 'GetStream, GetStreamProjected', element: 'st-stream' },
        { id: 'put', label: 'PutSlice, PutStream', element: 'st-bulk' },
        { id: 'scoped', label: 'Methods with Scoped', element: 'st-scoped' },
        { id: 'scopedstream', label: 'GetScopedStream, GetScopedStreamProjected', element: 'st-stream' },
      ],
      cols: [
        { id: 'colon', label: 'prefix with colon', summary: 'For example sensor: with its trailing colon.' },
        { id: 'bare', label: 'prefix without', summary: 'For example sensor.' },
        { id: 'checked', label: 'colon refused', summary: 'Whether the method refuses an empty prefix or account ID, or one with a colon.' },
      ],
      states: [
        { id: 'right', label: 'Pass this', tone: 'on' },
        { id: 'wide', label: 'Works, matches more', tone: 'gated' },
        { id: 'wrong', label: 'Finds nothing', tone: 'planned' },
        { id: 'no', label: 'No', tone: 'off' },
      ],
      empty: 'no',
      emptySummary: 'The method does not do this.',
      cells: [
        cell('get', 'colon', 'right', VERBATIM),
        cell('get', 'bare', 'wide', 'Matches every key that starts so: sensor also finds sensors:1.'),
        cell('delete', 'colon', 'right', VERBATIM),
        cell('delete', 'bare', 'wide', 'Deletes every key that starts so: the neighbours of a prefix go with it.'),
        cell('scan', 'colon', 'right', VERBATIM),
        cell('scan', 'bare', 'wide', 'Visits every key that starts so.'),
        cell('count', 'bare', 'right', APPENDS),
        cell('count', 'colon', 'wrong', 'Scans sensor::, which no key starts with: the count is 0.'),
        cell('one', 'bare', 'right', APPENDS),
        cell('one', 'colon', 'wrong', 'Scans sensor::. No match is not an error, so the target is left as it was.'),
        cell('stream', 'bare', 'right', APPENDS),
        cell('stream', 'colon', 'wrong', 'Scans sensor:: and writes an empty array.'),
        cell('put', 'bare', 'right', 'Each document goes to {prefix}:{id}.'),
        cell('put', 'colon', 'wrong', 'Writes keys with a doubled colon, which the other methods do not look for.'),
        cell('scoped', 'bare', 'right', SCOPED),
        cell('scoped', 'checked', 'right', 'Returns an error when the account ID or the prefix is empty or holds a colon, so a nested prefix such as media:camera is refused.'),
        cell('scopedstream', 'bare', 'right', SCOPED),
        cell('scopedstream', 'colon', 'wrong', 'Refused: the reader gets an empty array and the error goes to the log.'),
        cell('scopedstream', 'checked', 'right', 'An account ID or a prefix that is empty or holds a colon is refused without reading a key. A stream returns nothing, so the reader gets an empty array and the log gets the error. Releases up to v0.7.2 did not check.'),
      ],
    },
    {
      type: 'reference',
      id: 'layout',
      title: 'Key layout',
      summary: 'The contract. Changing any of these changes data that is already stored, for every consumer.',
      columns: [{ key: 'name', label: 'Kind' }, { key: 'shape', label: 'Shape', mono: true }, { key: 'example', label: 'Example', mono: true }],
      rows: [
        {
          id: 'global', element: 'st-key-global',
          cells: { name: 'Global', shape: '{prefix}:{key}', example: 'config:version' },
          summary: 'System configuration and cross-account indexes only.',
          sources: ['store:AGENTS.md', 'store:docs/store-guide.md'],
        },
        {
          id: 'account', element: 'st-key-account',
          cells: { name: 'Account-scoped', shape: '{accountID}:{prefix}:{key}', example: 'acct123:sensor:s1' },
          summary: 'All user-facing data. The last segment may contain colons, as time-series keys do.',
          sources: ['store:store.go', 'store:store_regression_test.go'],
        },
        {
          id: 'nested', element: 'st-key-account',
          cells: { name: 'Nested prefix', shape: '{accountID}:{prefix}:{sub}:{key}', example: 'acct123:media:camera:item1' },
          summary: 'Structure under one prefix. Put the sub-segment in the key: the scoped methods refuse a colon in the prefix.',
          facts: [fact('Write', 'PutScoped(acct, "media", "camera:item1", v)', true), fact('Read one sub-prefix', 'Get("acct123:media:camera:", &v)', true)],
          sources: ['store:docs/store-guide.md', 'store:store.go'],
        },
        {
          id: 'time', element: 'st-key-time',
          cells: { name: 'Time range', shape: 'prefix:startMillis:endMillis', example: 'flow:1000000:1060000' },
          summary: 'For Query.TimeRange, in every query method. An account-scoped key carries the same two segments after its account ID and prefix.',
          notes: ['Releases up to v0.7.2 counted the segments from the start of the whole key, so in an account-scoped key the prefix was read as the start and a range with a start matched nothing.'],
          sources: ['store:store.go', 'store:store_test.go', 'store:store_timerange_test.go'],
        },
        {
          id: 'index', element: 'st-key-index',
          cells: { name: 'Index', shape: '{index}:{value}', example: 'user_email_index:{email}' },
          summary: 'A consumer\'s own way from a value to a record, under a dedicated global prefix.',
          sources: ['store:docs/store-guide.md'],
        },
        {
          id: 'lease', element: 'st-lease',
          cells: { name: 'Sequence', shape: '{accountID}:seq:{name}', example: 'acct:seq:changes' },
          summary: 'A binary value under a prefix of its own.',
          sources: ['store:sequence.go'],
        },
      ],
    },
    {
      type: 'reference',
      id: 'helpers',
      title: 'Key helpers',
      summary: 'The exported functions that build and read keys.',
      columns: [{ key: 'name', label: 'Function', mono: true }, { key: 'result', label: 'Gives', mono: true }],
      rows: [
        helper('scopedkey', 'ScopedKey(acct, prefix, key)', '{acct}:{prefix}:{key}', 'Joins the three parts. It neither checks nor escapes them.', 'store:store.go'),
        helper('scopedprefix', 'ScopedPrefix(acct, prefix)', '{acct}:{prefix}:', 'With the trailing colon: for Get, DeleteByPrefix and Tx.Scan, not for GetStream or GetCount.', 'store:store.go'),
        helper('escape', 'EscapeKeySegment("a:b")', 'a%3Ab', 'Makes any string safe to use as one segment. A string without % or a colon is unchanged, so existing keys keep their layout.', 'store:keys.go', ['Escaping does not keep the sort order of the segments it changes. Segments that must sort are fixed-width digits.']),
        helper('unescape', 'UnescapeKeySegment("a%3Ab")', 'a:b', 'Reverses the escape. A % without two hex digits after it, or a bare colon, is an error.', 'store:keys.go'),
        helper('join', 'JoinKey("acct", "tag", "a:b")', 'acct:tag:a%3Ab', 'Escapes each segment and joins them with colons.', 'store:keys.go'),
        helper('split', 'SplitKey("acct:tag:a%3Ab")', 'acct, tag, a:b', 'Splits on the colon and unescapes each part.', 'store:keys.go', ['Only for keys JoinKey built, or whose segments hold no %.']),
      ],
    },
  ],
}
