import type { BarRow, Module, ReferenceRow } from '../types'
import { fact } from '../build'

function limit(id: string, name: string, value: string, over: string, summary: string, sources: string[], notes?: string[]): ReferenceRow {
  return { id, cells: { name, value, over }, summary, notes, sources }
}

function guarantee(id: string, name: string, area: string, summary: string, test: string, sources: string[]): ReferenceRow {
  return { id, cells: { name, area, test }, summary, sources }
}

function edge(id: string, name: string, instead: string, summary: string, sources: string[]): ReferenceRow {
  return { id, cells: { name, instead }, summary, sources }
}

function op(id: string, label: string, ns: number, bytes: string, allocs: string, summary: string): BarRow {
  return {
    id, label, summary,
    segments: [{ series: 'ns', value: ns, summary, facts: [fact('Memory', `${bytes} B/op`), fact('Allocations', `${allocs} allocs/op`)] }],
  }
}

function bench(id: string, name: string, records: string, time: string, bytes: string, allocs: string, summary: string, notes?: string[]): ReferenceRow {
  return { id, cells: { name, records, time, bytes, allocs }, summary, notes, sources: ['store:benchmarks/baseline.txt', 'store:store_bench_test.go'] }
}

export const limitsModule: Module = {
  id: 'limits',
  title: 'Limits and benchmarks',
  group: 'Reference',
  icon: 'scale',
  summary: 'Every bound, every guarantee and the test that holds it, the sharp edges, and what the baseline measured.',
  artifacts: [
    {
      type: 'reference',
      id: 'limits',
      title: 'Limits',
      summary: 'Bounds that a caller can meet, with the defaults. Those of Badger are named as such: they are its v4.9.6 rules as the store runs it.',
      columns: [{ key: 'name', label: 'Limit' }, { key: 'value', label: 'Value' }, { key: 'over', label: 'Past it' }],
      rows: [
        limit('processes', 'Processes per directory', '1', 'The open fails', 'Badger\'s lock on the directory.', ['store:store.go']),
        limit('txn-bytes', 'Bytes in a transaction', '10,066,329', 'ErrTxnTooBig', '15 percent of MemTableSize, by Badger\'s estimate. Ask Tx.Fits.', ['store:docs/store-guide.md', 'store:tx.go'], ['A value at or above the threshold counts as a 12-byte pointer.']),
        limit('txn-entries', 'Entries in a transaction', '104,857', 'ErrTxnTooBig', 'It follows MemTableSize too. A key written twice counts twice, and the commit marker counts one.', ['store:docs/store-guide.md', 'store:tx.go']),
        limit('threshold', 'ValueThreshold', 'At most 1 MiB', 'The open fails', 'And at most 15 percent of MemTableSize.', ['store:store.go', 'store:options_test.go']),
        limit('vlog-file', 'ValueLogFileSize', '1 MiB to under 2 GiB', 'The open fails', 'Badger maps the file at twice this size.', ['store:store.go', 'store:options_test.go']),
        limit('memory-writes', 'Writes not yet in tables', '64 MiB x 5', 'Writes wait for a flush', 'MemTableSize times NumMemtables.', ['store:store.go']),
        limit('bandwidth', 'Sequence bandwidth', 'At least 1', 'Sequence returns an error', 'Badger refuses 0. 100 to 1000 suits a change log.', ['store:sequence.go']),
        limit('scope', 'Account ID and prefix', 'Not empty, no colon', 'An error', 'In every scoped method that returns one.', ['store:store.go', 'store:store_regression_test.go']),
        limit('backup-memory', 'Backup read ahead', '8 MiB', 'The read waits', 'Or one list alone, when a value is larger.', ['store:backup.go']),
        limit('backup-block', 'Backup block', '1 MiB', 'Load calls it damaged', 'The stream bytes of one checked block.', ['store:backup.go']),
        limit('load-part', 'Load part', '32 MiB', 'The next part waits', 'Weighed at each entry\'s size plus 512 bytes.', ['store:backup.go']),
        limit('marks', 'Marks of the write tracker', '4,096', 'The oldest two become one', 'So tracking memory writes takes bounded memory.', ['store:memkeys.go', 'store:metrics_test.go']),
        limit('gc-ratio', 'Dead part before a rewrite', 'Half of a file', 'Below it the file stays', 'So the value log can stay at up to about twice its live data.', ['store:store.go']),
      ],
    },
    {
      type: 'reference',
      id: 'guarantees',
      title: 'Guarantees',
      summary: 'What the package promises, and the test that fails when it stops being true.',
      columns: [{ key: 'name', label: 'Guarantee' }, { key: 'area', label: 'Area' }, { key: 'test', label: 'Held by', mono: true }],
      rows: [
        guarantee('atomic', 'An Update lands whole or not at all', 'Transactions', 'An error from the function writes nothing.', 'TestUpdateCommitsAllOrNothing', ['store:tx_test.go']),
        guarantee('own-writes', 'An Update reads its own writes', 'Transactions', 'A Get after a Put in the same transaction sees the new value.', 'TestUpdateReadsItsOwnWrites', ['store:tx_test.go']),
        guarantee('snapshot', 'A View reads one snapshot', 'Transactions', 'A write that commits meanwhile is not seen.', 'TestViewIsASnapshot', ['store:tx_test.go']),
        guarantee('conflict', 'A stale read never commits', 'Transactions', 'Update fails with badger.ErrConflict.', 'TestUpdateConflict', ['store:tx_test.go']),
        guarantee('fits', 'Fits agrees with Badger', 'Transactions', 'The first write it refuses is the first Badger refuses.', 'TestTxFits', ['store:tx_test.go']),
        guarantee('scan', 'A scan visits exactly its range', 'Transactions', 'Compared with a sorted slice for random keys, bounds, directions and limits.', 'TestScanMatchesModel', ['store:tx_test.go']),
        guarantee('large', 'A document of 2 MiB fits one transaction', 'Transactions', 'In 1,700 chunks with a few index keys each, at the default options.', 'TestUpdateFitsLargestDocument', ['store:tx_test.go']),
        guarantee('repeat', 'A sequence never repeats a number', 'Sequences', 'After a crash it skips. After a clean stop it does not even skip.', 'TestSequenceAfterCrashSkipsButNeverRepeats', ['store:sequence_test.go']),
        guarantee('concurrent', 'A sequence serves concurrent callers', 'Sequences', 'Eight goroutines, no number twice.', 'TestSequenceConcurrentNext', ['store:sequence_test.go']),
        guarantee('scope', 'A colon cannot cross a tenant', 'Keys', 'Every scoped method refuses an account ID or a prefix that is empty or holds a colon. The two scoped streams, which return nothing, write an empty array and log the error.', 'TestScopeInjectionGuard, TestScopedStreamsRefuseAnInvalidScope', ['store:store_regression_test.go', 'store:store_timerange_test.go']),
        guarantee('time', 'A time range is honored wherever a Query goes', 'Keys', 'GetWithQuery, the streams, the counts and their scoped forms test the key\'s two times, read from the segments after the prefix. A key without them never matches.', 'TestATimeRangeOnScopedKeys, TestStreamsAndCountsHonorATimeRange', ['store:store_timerange_test.go']),
        guarantee('paging', 'GetWithQuery honors Limit and Offset', 'Reads', 'Pages follow the key order and do not overlap.', 'TestGetWithQueryPagination', ['store:store_regression_test.go']),
        guarantee('sync', 'The size options reach Badger', 'Options', 'Threshold, value-log file size and memory tables, read back from the options Badger runs with.', 'TestOptionsReachBadger', ['store:options_test.go']),
        guarantee('gc', 'A collection gives space back', 'Options', 'Once compaction has found the old versions.', 'TestStartGCReclaimsTheValueLog', ['store:options_test.go']),
        guarantee('gc-stop', 'The collection loop ends with the store', 'Options', 'Without a warning per tick.', 'TestStartGCStopsWithTheStore', ['store:options_test.go']),
        guarantee('counts', 'Backup counts match the restored store', 'Backup', 'Whatever is written to the source meanwhile.', 'TestBackupCountedMatchesTheLoadedStore', ['store:backup_test.go']),
        guarantee('damage', 'A damaged backup is refused', 'Backup', 'Every cut and every flipped bit of a small backup is tried.', 'TestBackupFrameCatchesEveryCutAndEveryFlippedBit', ['store:backup_test.go']),
        guarantee('estimate', 'NumKeys is within 10 percent', 'Metrics', 'Of the live keys in the tested stores, before and after a reopen.', 'TestCollectMetricsEstimatesKeys', ['store:metrics_test.go']),
        guarantee('race', 'Metrics can be collected beside writers', 'Metrics', 'Under the race detector.', 'TestCollectMetricsRunsBesideWrites', ['store:metrics_test.go']),
      ],
    },
    {
      type: 'reference',
      id: 'edges',
      title: 'Sharp edges',
      summary: 'What surprises a reader of the method names, and what to do.',
      columns: [{ key: 'name', label: 'Edge' }, { key: 'instead', label: 'Do' }],
      rows: [
        edge('exists', 'GetKeyExists tests for the text true, not for the key', 'Use Tx.Has', 'A key that holds a JSON document answers false.', ['store:store.go', 'store:store_regression_test.go']),
        edge('find-one', 'A find-one that finds nothing returns nil', 'Check the target', 'GetOneByFilter and GetScopedByFilter leave it untouched. GetOneByFilterRaw returns an empty string.', ['store:store.go']),
        edge('append', 'Get and GetWithQuery append', 'Pass a new slice', 'Elements already in the slice stay.', ['store:store.go']),
        edge('wg', 'The streams call wg.Add themselves', 'Do not add before the call', 'An extra Add makes Wait block forever.', ['store:store.go', 'store:store_test.go']),
        edge('stream-errors', 'A stream\'s error is only logged', 'Watch the log; count if it matters', 'The caller sees a valid array that may be short.', ['store:store.go']),
        edge('stream-scope', 'A scoped stream refuses a bad scope without an error', 'Watch the log', 'It has no error to return: the reader gets an empty array. Releases up to v0.7.2 did not check at all.', ['store:store.go', 'store:store_timerange_test.go']),
        edge('colon', 'Some methods add the colon and some do not', 'See Keys, Who adds the colon', 'A doubled colon matches nothing, without an error.', ['store:store.go', 'store:AGENTS.md']),
        edge('time', 'A TimeRange needs keys that carry both times', 'Shape the key as startMillis:endMillis after the prefix', 'A key without the two segments never matches. Releases up to v0.7.2 misread account-scoped keys and ignored the range in streams and counts.', ['store:store.go', 'store:store_timerange_test.go']),
        edge('meta', 'The meta-byte methods walk the whole store', 'Keep them for small stores', 'And DeleteByMeta(0) deletes every key written without a meta byte.', ['store:store.go']),
        edge('empty-filter', 'A filter for an empty string matches a missing path', 'Test the field yourself', 'gjson gives an empty string for a path that is not there.', ['store:store.go']),
        edge('batch', 'Bulk writes and large deletes are not atomic', 'Use Update for what must land together', 'They commit in several transactions.', ['store:store.go']),
        edge('binary', 'A binary or raw value under a listed prefix breaks the list', 'Give it a prefix of its own', 'A list unmarshals every value it meets.', ['store:sequence.go', 'store:store.go']),
        edge('threshold', 'A low threshold without a collection only grows', 'Call StartGC, and size the files', 'Badger reclaims the value log only when asked, and never the file it writes to.', ['store:store.go']),
        edge('drop', 'DropPrefix and DropAll are Badger\'s', 'Expect NumKeys to lag', 'The store does not wrap them. They are reached through Store.DB, and the dropped keys count until a flush or a reopen.', ['store:memkeys.go', 'store:metrics_test.go']),
        edge('failed-open', 'A failed NewStore returns a Store that is not nil', 'Check the error first', 'It has no database: calling Close on it would panic.', ['store:store.go']),
      ],
    },
    {
      type: 'bars',
      id: 'single',
      title: 'Single-key speed',
      summary: 'The baseline for one key at a time, from benchmarks/baseline.txt: an Apple M4 Max, BadgerDB v4.9.6, a benchmark time of 1 s, SyncWrites off. For comparison on one machine only: record a new baseline on your own.',
      unit: 'ns/op',
      series: [{ id: 'ns', label: 'Time per operation' }],
      rows: [
        op('put', 'PutScoped', 6166, '3554', '55', 'One document, one transaction, one caller.'),
        op('putp', 'PutScoped, parallel', 3054, '3121', '50', 'Many callers at once.'),
        op('get', 'GetScoped', 3490, '2320', '28', 'One document out of 10,000, one caller.'),
        op('getp', 'GetScoped, parallel', 1281, '2320', '28', 'One document out of 10,000, many callers.'),
      ],
    },
    {
      type: 'reference',
      id: 'benchmarks',
      title: 'Benchmarks',
      summary: 'The rest of the baseline, copied from benchmarks/baseline.txt: an Apple M4 Max, BadgerDB v4.9.6, a benchmark time of 1 s. A record is a JSON document of about 250 bytes.',
      columns: [
        { key: 'name', label: 'Benchmark', mono: true }, { key: 'records', label: 'Records' },
        { key: 'time', label: 'ns/op' }, { key: 'bytes', label: 'B/op' }, { key: 'allocs', label: 'allocs/op' },
      ],
      rows: [
        bench('perkey', 'BulkWrite/PerKeyTxn', '1,000', '6251443', '3366851', '50562', 'A transaction per record.'),
        bench('batch', 'BulkWrite/WriteBatch', '1,000', '1320989', '2318660', '22368', 'One write batch: about 4.7 times faster than a transaction per record.', ['Prefer batched writes for bulk ingest.']),
        bench('putstream', 'PutStream', '1,000', '5048952', '5421483', '96618', 'A JSON array decoded, encoded again and written through a write batch.'),
        bench('list100', 'ListScopedFullScan/n=100', '100', '286514', '258123', '2623', 'A whole prefix decoded into a slice.'),
        bench('list1000', 'ListScopedFullScan/n=1000', '1,000', '2949947', '1650655', '21644', 'The same, ten times the records.'),
        bench('list10000', 'ListScopedFullScan/n=10000', '10,000', '31035412', '18266474', '210760', 'The same again: the cost follows the number of records.'),
        bench('page', 'GetWithQueryPaginated', '50 of 10,000', '1462231', '334988', '6668', 'One page through Limit and Offset.', ['A page is far cheaper than the whole list, but its cost grows with the offset: skipped records are still read.']),
        bench('stream1000', 'GetScopedStream/n=1000', '1,000', '318166', '543938', '3633', 'Written to a discarding writer, not decoded.'),
        bench('stream10000', 'GetScopedStream/n=10000', '10,000', '3412522', '4194560', '30741', 'About a ninth of the time of decoding the same records into a slice.'),
        bench('proj10000', 'GetScopedStreamProjected/n=10000', '10,000', '9821292', '9297568', '120736', 'With a function that emits three fields per record.'),
        bench('proj100000', 'GetScopedStreamProjected/n=100000', '100,000', '103272721', '91385565', '1200861', 'The same, ten times the records.'),
        bench('count', 'GetScopedCount', '10,000', '613413', '1879', '24', 'Keys alone: no value is read.'),
      ],
    },
  ],
}
