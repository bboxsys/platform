import type { Fact, MatrixCell, Module, ReferenceRow } from '../types'
import { call, fact, inZone, nodes, rel, reply, self, send } from '../build'

function method(
  id: string, name: string, family: string, does: string, summary: string,
  extra: { facts?: Fact[]; notes?: string[]; source?: string } = {},
): ReferenceRow {
  return { id, cells: { name, family, does }, summary, facts: extra.facts, notes: extra.notes, sources: [extra.source ?? 'store:store.go'] }
}

function cell(row: string, col: string, state: string, summary: string): MatrixCell {
  return { row, col, state, summary }
}

const AND = 'Every filter must match: the gjson path\'s value, as a string, equal to the filter\'s.'
const PAGE = 'Counted over the documents that pass the filters, in key order.'

export const documentsModule: Module = {
  id: 'documents',
  title: 'Reads and writes',
  group: 'Data',
  icon: 'file',
  summary: 'Documents are raw JSON under a key. Writes marshal, reads scan a prefix and filter on the stored bytes.',
  artifacts: [
    {
      type: 'graph',
      id: 'families',
      title: 'Method families',
      summary: 'Which family to reach for. All of them open their own transaction, so two calls are never one snapshot: use Tx for that.',
      zones: [{ id: 'z-st-package' }, { id: 'z-st-badger' }],
      nodes: [
        ...nodes('st-caller'),
        ...inZone('z-st-package', 'st-scoped', 'st-single', 'st-query', 'st-stream', 'st-bulk', 'st-ops'),
        ...inZone('z-st-badger', 'st-memtable', 'st-tables', 'st-vlog'),
      ],
      relations: [
        rel('scoped', 'st-caller', 'st-scoped', 'for an account', 'Each builds the key and calls the plain method behind it.'),
        rel('single', 'st-caller', 'st-single', 'one document', 'Put, get or delete by key, with an optional expiry and a meta byte.'),
        rel('query', 'st-caller', 'st-query', 'into a slice', 'The whole answer is decoded into memory.'),
        rel('stream', 'st-caller', 'st-stream', 'to a writer', 'One document in memory at a time: for a list endpoint or an export.'),
        rel('bulk', 'st-caller', 'st-bulk', 'many documents', 'One write batch, much faster than a transaction per document.'),
        rel('w-single', 'st-single', 'st-memtable', 'commits', 'One transaction per call.'),
        rel('w-bulk', 'st-bulk', 'st-memtable', 'commits', 'As many transactions as the batch needs.'),
        rel('r-query', 'st-query', 'st-tables', 'scans', 'Keys in order, with their values. A count without filters reads keys alone.'),
        rel('r-stream', 'st-stream', 'st-tables', 'scans', 'With a single iterator.'),
        rel('r-vlog', 'st-query', 'st-vlog', 'follows pointers', 'For values at or above the threshold.'),
        rel('ops', 'st-single', 'st-ops', 'counts', 'One put, get or delete per call.'),
      ],
    },
    {
      type: 'sequence',
      id: 'page',
      title: 'A page of a list',
      summary: 'How a list endpoint answers one page and its total: the count and the stream are two calls and two snapshots, so the total can differ from what is listed by the writes in between.',
      participants: ['st-caller', 'st-scoped', 'st-query', 'st-stream', 'st-badger'],
      messages: [
        call('st-caller', 'st-scoped', 'GetScopedCount', 'The total for the paginator. An invalid account ID or prefix is an error here.'),
        call('st-scoped', 'st-query', 'GetCount', 'On {accountID}:{prefix}, without a trailing colon.'),
        call('st-query', 'st-badger', 'iterate the prefix', 'Keys alone when there are no filters; with filters each value is read and tested.'),
        reply('st-query', 'st-caller', 'n', 'The number of documents that match, whatever Limit and Offset say.'),
        call('st-caller', 'st-scoped', 'GetScopedStream', 'With the writer, a WaitGroup, and Limit and Offset. The method calls Add on the group itself.', [fact('Do not', 'Call wg.Add(1) as well: Wait would never return')]),
        send('st-scoped', 'st-stream', 'GetStream', 'Returns at once: the work goes on in a goroutine.'),
        call('st-stream', 'st-badger', 'iterate the prefix', 'One iterator in one read transaction.'),
        self('st-stream', 'filter, skip, write', 'Documents that pass the filters are counted against Offset, then written as they are stored, with commas between.'),
        send('st-stream', 'st-caller', '[{...},{...}]', 'The loop stops at Limit, and the array is closed.'),
        self('st-stream', 'log a failure', 'An error is logged and not returned. When a value cannot be read the array is closed first, so the client still gets valid JSON, and a short list.'),
        self('st-caller', 'wg.Wait()', 'The page is complete when the group is done.'),
      ],
      frames: [
        { tag: 'total', title: 'one snapshot', from: 0, to: 3 },
        { tag: 'page', title: 'another snapshot', from: 4, to: 10 },
        { tag: 'opt', title: 'on an error', from: 9, to: 9 },
      ],
    },
    {
      type: 'matrix',
      id: 'query-fields',
      title: 'What each method honors',
      summary: 'A Query has one shape, and each method reads only some of it. A field a method does not honor is ignored without an error. Releases up to v0.7.2 honored a time range in GetWithQuery alone.',
      rowTitle: 'Method',
      colTitle: 'Query field',
      rows: [
        { id: 'query', label: 'GetWithQuery', element: 'st-query' },
        { id: 'scopedquery', label: 'ListScopedWithQuery', element: 'st-scoped' },
        { id: 'stream', label: 'GetStream, GetScopedStream', element: 'st-stream' },
        { id: 'projected', label: 'GetStreamProjected, scoped too', element: 'st-stream' },
        { id: 'count', label: 'GetCount, GetScopedCount', element: 'st-query' },
        { id: 'one', label: 'GetOneByFilter, GetScopedByFilter', element: 'st-query', summary: 'These take a prefix and a list of filters, not a Query.' },
        { id: 'oneraw', label: 'GetOneByFilterRaw', element: 'st-query', summary: 'Takes a prefix and one filter.' },
      ],
      cols: [
        { id: 'filters', label: 'Filters' },
        { id: 'limit', label: 'Limit', summary: '0 means no limit.' },
        { id: 'offset', label: 'Offset' },
        { id: 'time', label: 'TimeRange' },
      ],
      states: [
        { id: 'yes', label: 'Honored', tone: 'on' },
        { id: 'partly', label: 'With a catch', tone: 'gated' },
        { id: 'no', label: 'Ignored', tone: 'off' },
      ],
      empty: 'no',
      emptySummary: 'The method does not read this field, or takes no Query.',
      cells: [
        cell('query', 'filters', 'yes', AND),
        cell('query', 'limit', 'yes', `${PAGE} The scan stops there.`),
        cell('query', 'offset', 'yes', PAGE),
        cell('query', 'time', 'yes', 'Tested on the key before the value is read. A start alone or an end alone works too.'),
        cell('scopedquery', 'filters', 'yes', AND),
        cell('scopedquery', 'limit', 'yes', `${PAGE} The scan stops there.`),
        cell('scopedquery', 'offset', 'yes', PAGE),
        cell('scopedquery', 'time', 'yes', 'Read from the two segments after the account ID and the prefix. Releases up to v0.7.2 read the prefix as the start, so a range with a start matched nothing.'),
        cell('stream', 'filters', 'yes', AND),
        cell('stream', 'limit', 'yes', PAGE),
        cell('stream', 'offset', 'yes', PAGE),
        cell('stream', 'time', 'yes', 'Tested on the key before the value is copied. Releases up to v0.7.2 ignored it.'),
        cell('projected', 'filters', 'yes', `${AND} Tested before the projection.`),
        cell('projected', 'limit', 'yes', 'Counted over the documents the projection includes.'),
        cell('projected', 'offset', 'yes', 'Counted over the documents the projection includes.'),
        cell('projected', 'time', 'yes', 'Tested on the key, before the filters and the projection. Releases up to v0.7.2 ignored it.'),
        cell('count', 'filters', 'yes', `${AND} With none, only keys are read.`),
        cell('count', 'time', 'yes', 'Tested on the key, so a count with a range and no filter still reads no value. Releases up to v0.7.2 ignored it.'),
        cell('one', 'filters', 'yes', `${AND} The first match in key order.`),
        cell('oneraw', 'filters', 'partly', 'One filter only.'),
      ],
    },
    {
      type: 'reference',
      id: 'methods',
      title: 'Exported methods',
      summary: 'Every document method of Store. Transactions, sequences, backup and metrics have tables in their own modules.',
      columns: [{ key: 'name', label: 'Method', mono: true }, { key: 'family', label: 'Family' }, { key: 'does', label: 'Does' }],
      rows: [
        method('putone', 'PutOne', 'Write', 'Stores an object as JSON', 'Marshals and commits one key.'),
        method('putonettl', 'PutOneWithTTL', 'Write', 'The same, with an expiry', 'The expiry is an absolute time in whole seconds.'),
        method('putonemeta', 'PutOneWithTTLAndMeta', 'Write', 'The same, with an expiry and a meta byte', 'The byte is kept beside the key, so GetByMeta tests it without decoding a value.'),
        method('putraw', 'PutOneRaw', 'Write', 'Stores a string as it is', 'No JSON encoding.', { notes: ['A raw value that is not JSON makes a list of its prefix fail.'] }),
        method('putrawttl', 'PutOneRawWithTTL', 'Write', 'A raw string with an expiry', 'As PutOneRaw, and gone after the ttl.'),
        method('putrawmeta', 'PutOneRawWithTTLAndMeta', 'Write', 'A raw string with an expiry and a meta byte', 'As PutOneRaw, with both.'),
        method('putslice', 'PutSlice', 'Bulk', 'Stores each element under {prefix}:{id}', 'The id is read from each element by a gjson path.', {
          facts: [fact('No value at the path', 'An error: the elements would overwrite each other'), fact('Not a slice', 'An error')],
          notes: ['A write batch is not one transaction: a failure can leave part of a large slice stored.'],
        }),
        method('putstream', 'PutStream', 'Bulk', 'Stores each object of a JSON array under {prefix}:{uuid}', 'Reads the array from a reader, such as a response body, one object at a time.', {
          facts: [fact('An element that is not an object, or has no uuid', 'Logged and skipped'), fact('A malformed stream', 'An error')],
          notes: ['An error late in a large stream can leave what the batch had already committed.'],
        }),
        method('putpipe', 'PutJSONPipe', 'Bulk', 'PutStream on a pipe', 'Calls PutStream.'),
        method('getone', 'GetOne', 'Read', 'Unmarshals one value', 'badger.ErrKeyNotFound when the key is missing.'),
        method('getraw', 'GetOneRaw', 'Read', 'One value as a string', 'badger.ErrKeyNotFound when the key is missing.'),
        method('exists', 'GetKeyExists', 'Read', 'Whether the value is the text true', 'Not an existence test: a key that holds anything but the raw string true answers false.', {
          notes: ['It is a flag reader. To ask whether a key exists, use Tx.Has.'],
        }),
        method('get', 'Get', 'List', 'Every value under a prefix', 'Unmarshals each into the caller\'s slice.', {
          facts: [fact('Destination', 'A non-nil pointer to a slice, or an error')],
          notes: ['It appends: a slice that already holds elements keeps them.'],
        }),
        method('getquery', 'GetWithQuery', 'List', 'Values that match a Query', 'Honors filters, limit, offset and time range.', {
          notes: ['Appends to the slice, as Get does.', 'A filter for an empty string also matches documents that lack the path.'],
        }),
        method('getmeta', 'GetByMeta', 'List', 'Every value with a given meta byte', 'Walks the whole store, whatever the prefix, and unmarshals the matches as one array.', {
          notes: ['A key written without a meta byte has 0, so GetByMeta(0) is everything else in the store.', 'With no match the target is left as it was.'],
        }),
        method('getfilter', 'GetOneByFilter', 'Find one', 'The first match under a prefix', 'All filters must match.', { notes: ['No match returns nil and leaves the target untouched: check the target, not the error.'] }),
        method('getfilterraw', 'GetOneByFilterRaw', 'Find one', 'The first match, as a string', 'One filter. An empty string when nothing matches.'),
        method('getcount', 'GetCount', 'Count', 'How many documents match', 'Reads keys alone without filters, values too with them.'),
        method('getstream', 'GetStream', 'Stream', 'Writes matches as a JSON array', 'On a goroutine the WaitGroup tracks.', { notes: ['Errors go to the logger alone.'] }),
        method('getprojected', 'GetStreamProjected', 'Stream', 'The same, through a function per value', 'The function returns the bytes to write and whether to include the item, such as an id and a position instead of the whole document.', {
          facts: [fact('A nil function', 'Writes the values as they are')], source: 'store:store_stream_test.go',
        }),
        method('deleteone', 'DeleteOneByKey', 'Delete', 'Removes one key', 'A missing key is not an error.'),
        method('deletekeys', 'DeleteKeys', 'Delete', 'Removes many keys', 'Commits and goes on in a new transaction when Badger says the current one is full.', {
          notes: ['Not atomic past one transaction. Collect the keys in one View, then call this.'],
        }),
        method('deleteprefix', 'DeleteByPrefix', 'Delete', 'Removes every key under a prefix', 'Collects the keys in a read transaction, then deletes them.', {
          notes: ['A key written under the prefix between the two is not deleted.'],
        }),
        method('deletemeta', 'DeleteByMeta', 'Delete', 'Removes every key with a meta byte', 'Walks the whole store, deletes, then runs one round of value-log collection.'),
        method('putscoped', 'PutScoped, PutScopedWithTTL', 'Scoped', 'PutOne on an account\'s key', 'Refuses an empty account ID or prefix, or one with a colon.'),
        method('getscoped', 'GetScoped', 'Scoped', 'GetOne on an account\'s key', 'The same check.'),
        method('deletescoped', 'DeleteScoped', 'Scoped', 'DeleteOneByKey on an account\'s key', 'The same check.'),
        method('listscoped', 'ListScoped', 'Scoped', 'Get on an account\'s prefix', 'The same check.'),
        method('listscopedquery', 'ListScopedWithQuery', 'Scoped', 'GetWithQuery on an account\'s prefix', 'The same check.'),
        method('scopedcount', 'GetScopedCount', 'Scoped', 'GetCount on an account\'s prefix', 'The same check.'),
        method('scopedfilter', 'GetScopedByFilter', 'Scoped', 'GetOneByFilter on an account\'s prefix', 'The same check.'),
        method('scopeddelete', 'DeleteScopedByPrefix', 'Scoped', 'DeleteByPrefix on an account\'s prefix', 'The same check.'),
        method('scopedstream', 'GetScopedStream, GetScopedStreamProjected', 'Scoped', 'The streams on an account\'s prefix', 'The same check. These return nothing, so a refused scope is an empty array for the reader and the error in the log.', {
          notes: ['Releases up to v0.7.2 did not check here: an account ID from a request had to be checked before it got this far.'],
        }),
      ],
    },
  ],
}
