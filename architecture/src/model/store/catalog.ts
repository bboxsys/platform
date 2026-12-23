// Every element of the store architecture, defined once. A view names
// elements by id. Ids take the prefix `st-`, zones `z-st-`.
import type { Element } from '../types'
import { fact } from '../build'

export const STORE_ELEMENTS: Element[] = [
  // Zones
  {
    id: 'z-st-process', name: 'One process', kind: 'zone', icon: 'cpu',
    summary: 'The process that has the store open. It is the only one: Badger locks the directory while it is open.',
    module: 'store/overview',
  },
  {
    id: 'z-st-package', name: 'Package store', kind: 'zone', icon: 'package',
    summary: 'The Go package bboxsys/store: one package, no server, linked into the program that uses it.',
    module: 'store/overview',
  },
  {
    id: 'z-st-badger', name: 'BadgerDB', kind: 'zone', icon: 'database',
    summary: 'The engine underneath, in the same process.',
    module: 'store/durability',
  },
  {
    id: 'z-st-dir', name: 'Store directory', kind: 'zone', icon: 'folder',
    summary: 'Options.Location: the one directory that holds the store. Tables and value log share it.',
    facts: [fact('Set by', 'Options.Location', true), fact('Badger options', 'Dir and ValueDir, both this directory')],
    sources: ['store:store.go'],
    module: 'store/durability',
  },
  {
    id: 'z-st-keyspace', name: 'The key space', kind: 'zone', icon: 'key',
    summary: 'One sorted run of keys. Everything a store separates, it separates by the start of a key.',
    module: 'store/keys',
  },
  {
    id: 'z-st-platform', name: 'Opened by the platform', kind: 'zone', icon: 'boxes',
    summary: 'The stores bboxsys/platform opens, each a directory of its own with its own Store.',
    module: 'store/overview',
  },

  // The whole
  {
    id: 'st-store', name: 'Store', kind: 'service', icon: 'database',
    summary: 'The Store type: a JSON document store over one open BadgerDB, with account-scoped keys.',
    facts: [
      fact('Opened with', 'NewStore(*Options)', true),
      fact('Closed with', 'Close: releases the open sequences, then closes the database'),
      fact('Exported fields', 'DB, Logger, Location', true),
      fact('Module', 'bboxsys/store, Apache-2.0, go 1.24.0'),
    ],
    notes: [
      'Store.DB is public, but the guide for its developers prefers Tx: writes made through DB are not counted in the metrics until Badger writes them to a table.',
      'When Badger refuses to open, NewStore returns a Store with no database beside the error. Check the error before Close.',
    ],
    sources: ['store:store.go'],
    module: 'store/overview',
  },
  {
    id: 'st-badger', name: 'BadgerDB', kind: 'store', icon: 'layers',
    summary: 'The embedded key-value engine: sorted tables, a value log and snapshot transactions.',
    facts: [
      fact('Version', 'v4.9.6', true),
      fact('Compression', 'Snappy, Badger\'s default: the store has no option for it'),
      fact('Versions kept', 'One, Badger\'s default; older ones stay on disk until a compaction drops them'),
      fact('Conflict detection', 'On, Badger\'s default'),
    ],
    notes: ['The store passes on the fields of its own Options and leaves everything else at Badger\'s defaults.'],
    sources: ['store:go.mod', 'store:store.go'],
    module: 'store/durability',
  },
  {
    id: 'st-caller', name: 'Calling code', kind: 'service', icon: 'terminal',
    summary: 'The program that imports the package and holds the open Store.',
    module: 'store/overview',
  },
  {
    id: 'st-other-process', name: 'A second process', kind: 'external', icon: 'terminal',
    summary: 'Another program that tries to open the same directory. Badger refuses it, for reading too.',
    facts: [fact('Why', 'Badger takes an exclusive lock on the directory at open'), fact('A read-only open', 'Not an option of the store')],
    notes: ['A tool that needs the data of a running store asks the process that has it open, or reads a backup loaded into a store of its own.'],
    sources: ['store:store.go'],
    module: 'store/overview',
  },

  // The stores the platform opens
  {
    id: 'st-ai-store', name: 'Assistant store', kind: 'store', icon: 'chat',
    summary: 'Sessions and memory of one assistant instance.',
    facts: [fact('Opened in', 'ai/instance/instance.go (platform)', true), fact('SyncWrites', 'on'), fact('Other options', 'Badger\'s defaults')],
    module: 'store/durability',
  },
  {
    id: 'st-gateway-store', name: 'Gateway store', kind: 'store', icon: 'router',
    summary: 'The model gateway\'s grants, keys and spend.',
    facts: [fact('Opened in', 'ai/gateway/server.go (platform)', true), fact('SyncWrites', 'on'), fact('Other options', 'Badger\'s defaults')],
    module: 'store/durability',
  },
  {
    id: 'st-usage-store', name: 'AI usage store', kind: 'store', icon: 'chart',
    summary: 'The records of model use the admin server collects.',
    facts: [
      fact('Opened in', 'admin/ai_usage_store.go (platform)', true),
      fact('SyncWrites', 'on'),
      fact('BlockCacheSize', '16 MiB'),
    ],
    notes: ['Its reads walk the records in key order and read few twice, so a small block cache keeps a walk of a large store from filling the heap.'],
    module: 'store/durability',
  },
  {
    id: 'st-log-store', name: 'Log store', kind: 'store', icon: 'scroll',
    summary: 'The rolling buffer of log lines the admin server collects.',
    facts: [fact('Opened in', 'admin/logstore.go (platform)', true), fact('SyncWrites', 'off'), fact('Other options', 'Badger\'s defaults')],
    module: 'store/durability',
  },
  {
    id: 'st-metrics-store', name: 'Metrics store', kind: 'store', icon: 'gauge',
    summary: 'The rolling buffer of store metrics the admin server collects.',
    facts: [fact('Opened in', 'admin/metricsstore.go (platform)', true), fact('SyncWrites', 'off'), fact('Other options', 'Badger\'s defaults')],
    module: 'store/durability',
  },
  {
    id: 'st-queue-store', name: 'Queue store', kind: 'store', icon: 'inbox',
    summary: 'The job requests and statuses the platform\'s queue records.',
    facts: [fact('Opened in', 'queue/store.go (platform)', true), fact('SyncWrites', 'off'), fact('Other options', 'Badger\'s defaults')],
    module: 'store/durability',
  },

  // The parts of the package
  {
    id: 'st-scoped', name: 'Scoped methods', kind: 'service', icon: 'users',
    summary: 'The methods with Scoped in their name: they take an account ID, build the key and call the plain method.',
    facts: [
      fact('Key', '{accountID}:{prefix}:{key}', true),
      fact('Refused', 'An account ID or prefix that is empty or contains a colon'),
      fact('The scoped streams', 'Return nothing, so they write an empty array and log the error'),
      fact('Before', 'Releases up to v0.7.2 did not check in GetScopedStream and GetScopedStreamProjected'),
    ],
    notes: ['A colon in an account ID or prefix would shift the segments and could cross into another tenant. The key itself may contain colons.'],
    sources: ['store:store.go', 'store:store_regression_test.go'],
    module: 'store/keys',
  },
  {
    id: 'st-key-builders', name: 'Key builders', kind: 'service', icon: 'key',
    summary: 'ScopedKey and ScopedPrefix build the contract\'s keys; JoinKey, SplitKey and the escapers handle segments from outside.',
    facts: [
      fact('Escaped', '% as %25 and : as %3A, nothing else'),
      fact('ScopedKey', 'Joins and does not escape or check'),
    ],
    notes: ['The escaped set must not grow: that would change the keys already stored.'],
    sources: ['store:keys.go', 'store:store.go'],
    module: 'store/keys',
  },
  {
    id: 'st-single', name: 'Single-key methods', kind: 'service', icon: 'file',
    summary: 'PutOne, GetOne, DeleteOneByKey and their raw, TTL and meta variants: one key, one transaction each.',
    facts: [fact('Value', 'encoding/json of the object; the Raw variants store the string as it is')],
    sources: ['store:store.go'],
    module: 'store/documents',
  },
  {
    id: 'st-query', name: 'List and query', kind: 'service', icon: 'filter',
    summary: 'Get, GetWithQuery, GetCount and the find-one methods: a prefix scan in one read transaction.',
    facts: [
      fact('Filter', 'A gjson path compared as an exact string; all filters must match'),
      fact('Decoding', 'Each value on its own, appended to the caller\'s slice'),
    ],
    notes: [
      'Filters run on the raw bytes, so a rejected document is never unmarshalled.',
      'Decoding value by value avoids one buffer of the whole result and names the value that is malformed.',
    ],
    sources: ['store:store.go', 'store:store_regression_test.go'],
    module: 'store/documents',
  },
  {
    id: 'st-stream', name: 'Stream readers', kind: 'service', icon: 'activity',
    summary: 'GetStream and GetStreamProjected write matching values to a writer as a JSON array, on a goroutine of their own.',
    facts: [
      fact('Tracked by', 'The caller\'s WaitGroup: the method calls Add itself'),
      fact('Errors', 'Logged, never returned'),
      fact('Iterator', 'One, single-threaded'),
    ],
    notes: ['Badger\'s parallel Stream framework was measured and rejected here: slower and far heavier for prefix scans of this size.'],
    sources: ['store:store.go', 'store:BENCHMARKS.md', 'store:store_stream_test.go'],
    module: 'store/documents',
  },
  {
    id: 'st-bulk', name: 'Bulk writes', kind: 'service', icon: 'boxes',
    summary: 'PutSlice and PutStream write many documents through one Badger write batch; DeleteKeys and DeleteByPrefix delete many.',
    facts: [fact('Atomic', 'No: a batch or a large delete commits as several transactions')],
    sources: ['store:store.go'],
    module: 'store/documents',
  },
  {
    id: 'st-tx', name: 'Tx', kind: 'service', icon: 'workflow',
    summary: 'One Badger transaction seen through the store: raw byte values, several keys, all or nothing.',
    facts: [
      fact('Opened by', 'Store.Update to read and write, Store.View to read'),
      fact('Valid', 'Only inside the function, on its goroutine'),
      fact('Counts', 'Each accepted write, as Badger counts it'),
    ],
    sources: ['store:tx.go', 'store:tx_test.go'],
    module: 'store/transactions',
  },
  {
    id: 'st-scan', name: 'Tx.Scan', kind: 'service', icon: 'search',
    summary: 'Visits keys in order inside a transaction: by prefix, by range, forward or in reverse.',
    facts: [
      fact('Bounds', '[Start, End) of whole keys'),
      fact('Stop early', 'Return ErrStop from the callback'),
      fact('Next page', 'Forward: the last key with a zero byte appended. Reverse: End at the last key'),
    ],
    notes: ['A Badger reverse iterator with a prefix set stops at the first key outside it, so a reverse scan leaves that option unset and steps over the bound itself.'],
    sources: ['store:tx.go', 'store:tx_test.go'],
    module: 'store/transactions',
  },
  {
    id: 'st-fits', name: 'Tx.Fits and EntrySize', kind: 'service', icon: 'scale',
    summary: 'Tell a writer, before it writes, whether more entries still fit in this transaction.',
    facts: [
      fact('One Put', 'key + value + 12 bytes; a value at or above the threshold counts as 12'),
      fact('A new transaction', '1 entry and 21 bytes, for Badger\'s commit marker'),
      fact('Exactness', 'The write Fits refuses is the write Badger refuses'),
    ],
    sources: ['store:tx.go', 'store:store.go', 'store:tx_test.go'],
    module: 'store/transactions',
  },
  {
    id: 'st-sequence', name: 'Sequence', kind: 'service', icon: 'sequence',
    summary: 'Hands out increasing numbers that survive a restart, leased from the store in blocks.',
    facts: [
      fact('First number', '1, so that 0 can mean none'),
      fact('Lease', 'bandwidth numbers at a time; 100 to 1000 suits a change log'),
      fact('Safe for', 'Concurrent callers'),
      fact('After Release or Close', 'Next returns an error'),
    ],
    notes: [
      'Badger\'s own sequences start at 0; the store adds one.',
      'A number is taken outside any transaction, so a transaction that fails leaves a gap.',
    ],
    sources: ['store:sequence.go', 'store:sequence_test.go'],
    module: 'store/transactions',
  },
  {
    id: 'st-lease', name: 'Sequence lease', kind: 'store', icon: 'milestone',
    summary: 'The key of a sequence: the end of the block of numbers handed to this process.',
    facts: [fact('Value', '8 binary bytes, not JSON'), fact('Suggested key', '{accountID}:seq:{name}', true)],
    notes: ['Keep it out of any prefix that is read as JSON: those reads fail on it.'],
    sources: ['store:sequence.go'],
    module: 'store/transactions',
  },
  {
    id: 'st-gc', name: 'Value-log collection', kind: 'service', icon: 'sync', status: 'optional',
    summary: 'Rewrites value-log files that are at least half dead, to give their space back.',
    needs: 'The program calls StartGC(ctx, interval), or GarbageCollection for one round.',
    facts: [
      fact('Discard ratio', '0.5'),
      fact('Each tick', 'Repeats until Badger has nothing left to rewrite'),
      fact('Ends', 'When ctx ends, or at the first tick after the store closes'),
    ],
    notes: ['Badger only reclaims value-log space when it is asked. The store never asks by itself, except in DeleteByMeta.'],
    sources: ['store:store.go', 'store:options_test.go'],
    module: 'store/durability',
  },
  {
    id: 'st-backup', name: 'Backup', kind: 'service', icon: 'archive',
    summary: 'Writes one snapshot of the whole open store to a writer, with a checksum on every block.',
    facts: [
      fact('Methods', 'Backup, BackupCounted', true),
      fact('Holds in memory', 'About 8 MiB read and not yet written'),
      fact('Compression', 'None: wrap the writer'),
    ],
    sources: ['store:backup.go', 'store:backup_test.go', 'store:backup_stream_test.go'],
    module: 'store/backup',
  },
  {
    id: 'st-backup-read', name: 'Snapshot read', kind: 'service', icon: 'eye',
    summary: 'The goroutine that reads every live key through one read transaction and encodes it as Badger\'s backup stream.',
    facts: [
      fact('List size', 'Ended once it reaches 1 MiB'),
      fact('Buffers', '8, reused'),
      fact('Budget', '8 MiB ahead of the writer, or one larger list alone'),
    ],
    notes: [
      'The store reads the stream itself instead of using Badger\'s: one transaction makes it one snapshot, and a value Badger cannot read fails the backup instead of being written empty.',
    ],
    sources: ['store:backup.go'],
    module: 'store/backup',
  },
  {
    id: 'st-frame', name: 'Frame writer', kind: 'service', icon: 'package',
    summary: 'Wraps the stream in the store\'s own frame: a header, blocks with a running CRC-32C, and an end marker.',
    facts: [fact('Header', 'bboxsys/store backup v1', true), fact('Block', 'Up to 1 MiB of stream')],
    notes: ['Badger\'s bare stream has no header, checksum or end: cut between two lists it loads as a complete, smaller backup.'],
    sources: ['store:backup.go'],
    module: 'store/backup',
  },
  {
    id: 'st-backup-file', name: 'Backup', kind: 'store', icon: 'archive',
    summary: 'What the writer received: a file, an HTTP response, or anything else behind an io.Writer.',
    notes: ['The format is a contract with every backup already written: a change needs a new version in the header, and Load must go on reading the old one.'],
    sources: ['store:backup.go'],
    module: 'store/backup',
  },
  {
    id: 'st-load', name: 'Load', kind: 'service', icon: 'rocket',
    summary: 'Reads a backup into an empty store, checking each block before any of it reaches Badger.',
    facts: [
      fact('Part', '32 MiB of entries, each weighed at its size plus 512 bytes'),
      fact('Write batches in flight', '16 within one part'),
      fact('At the end', 'Syncs the database to disk'),
    ],
    notes: ['It waits for the writes of one part before it reads the next, so a store that holds writes back slows the load instead of filling memory.'],
    sources: ['store:backup.go', 'store:backup_stream_test.go'],
    module: 'store/backup',
  },
  {
    id: 'st-empty-store', name: 'New store', kind: 'store', icon: 'database',
    summary: 'A store on a new directory: the only thing Load writes to.',
    facts: [fact('Not empty', 'ErrNotEmpty, before anything is read'), fact('Deleted and expired keys', 'Count as keys')],
    sources: ['store:backup.go'],
    module: 'store/backup',
  },
  {
    id: 'st-metrics', name: 'CollectMetrics', kind: 'service', icon: 'gauge',
    summary: 'Sizes, an estimate of the number of keys, cache and operation counts, without reading a key.',
    facts: [fact('Also', 'GetMetrics and NewMetrics: the three sizes alone')],
    sources: ['store:metrics.go', 'store:metrics_test.go'],
    module: 'store/metrics',
  },
  {
    id: 'st-memwrites', name: 'Memory-write tracker', kind: 'service', icon: 'tags',
    summary: 'Remembers how many entries the store has written that Badger may still hold in memory tables.',
    facts: [
      fact('Holds', 'Marks: a version and a count of entries. Never a key'),
      fact('Entries per mark', '256'),
      fact('Marks at most', '4,096; then the oldest two become one'),
      fact('Dropped', 'Once a table\'s highest version reaches the mark'),
    ],
    notes: [
      'Without it NumKeys would miss every key written since the last flush.',
      'A new write path in the package goes through update, updateOne, commit or noteBatch, or its keys are not counted.',
    ],
    sources: ['store:memkeys.go', 'store:metrics_test.go', 'store:metrics_crash_test.go'],
    module: 'store/metrics',
  },
  {
    id: 'st-keyset', name: 'Distinct-key count', kind: 'service', icon: 'fingerprint',
    summary: 'Counts the distinct keys one transaction writes, by hash, since Badger commits only the last write of a key.',
    facts: [fact('Holds', 'A 64-bit hash per key, never the key')],
    sources: ['store:memkeys.go'],
    module: 'store/metrics',
  },
  {
    id: 'st-ops', name: 'Operation counters', kind: 'service', icon: 'chart',
    summary: 'Three atomic counters of puts, gets and deletes since the store was opened.',
    facts: [
      fact('Counted when', 'The call starts, so a failed one counts'),
      fact('Not counted', 'Prefix reads, scans, PutStream, DeleteKeys, DeleteByMeta, Backup'),
      fact('Load and PutSlice', 'One put each'),
    ],
    sources: ['store:store.go', 'store:tx.go', 'store:backup.go', 'store:backup_test.go'],
    module: 'store/metrics',
  },
  {
    id: 'st-allocated', name: 'Directory walk', kind: 'service', icon: 'folder',
    summary: 'Adds up the bytes the store\'s files take on disk, as du does.',
    facts: [fact('Unix', 'Allocated blocks times 512'), fact('Windows', 'The file\'s apparent size')],
    notes: ['Badger\'s value log and memory-table logs are sparse: an empty store has a value-log file of 2 GiB that takes a few KiB.'],
    sources: ['store:metrics.go', 'store:metrics_unix.go', 'store:metrics_windows.go'],
    module: 'store/metrics',
  },
  {
    id: 'st-logger', name: 'Logger', kind: 'service', icon: 'scroll',
    summary: 'The four methods the store logs through: Debug, Info, Warn and Error, each taking a string.',
    facts: [
      fact('When nil', 'A zerolog console logger on standard error, level info'),
      fact('Adapters', 'NewZerologLogger, NewBadgerLogger', true),
      fact('Badger\'s own log', 'Goes through the same logger'),
    ],
    notes: ['The interface must not grow: every consumer implements it.'],
    sources: ['store:store.go'],
    module: 'store/overview',
  },

  // Badger's parts and files
  {
    id: 'st-memtable', name: 'Memory tables', kind: 'store', icon: 'cpu',
    summary: 'Where a commit lands first: sorted, in memory, until Badger flushes it to a table.',
    facts: [
      fact('Size', '64 MiB unless MemTableSize is set'),
      fact('Kept at most', '5 unless NumMemtables is set; then writes wait for a flush'),
      fact('Bounds', 'A transaction: 15 percent of one memory table'),
    ],
    sources: ['store:store.go', 'store:docs/store-guide.md'],
    module: 'store/durability',
  },
  {
    id: 'st-wal', name: 'Memory-table logs', kind: 'store', icon: 'scroll',
    summary: 'The .mem files: a memory-mapped log of each memory table, replayed when a process ended without Close.',
    facts: [fact('Files', '*.mem, sparse', true), fact('Synced', 'At each commit with SyncWrites; otherwise when the operating system writes it back')],
    sources: ['store:store.go', 'store:metrics.go', 'store:memkeys.go'],
    module: 'store/durability',
  },
  {
    id: 'st-tables', name: 'Tables', kind: 'store', icon: 'table',
    summary: 'The .sst files: sorted keys with their small values, in levels that compaction merges.',
    facts: [fact('Files', '*.sst', true), fact('Holds', 'Keys, values under the threshold, pointers to the rest')],
    sources: ['store:metrics.go', 'store:store.go'],
    module: 'store/durability',
  },
  {
    id: 'st-vlog', name: 'Value log', kind: 'store', icon: 'layers',
    summary: 'The .vlog files: values at or above the threshold, appended and never changed in place.',
    facts: [
      fact('Files', '*.vlog, sparse, created at twice their maximum size'),
      fact('Reached by', 'Values of at least ValueThreshold bytes, 1 MiB unless set'),
      fact('File size', 'About 1 GiB unless ValueLogFileSize is set'),
    ],
    sources: ['store:store.go', 'store:metrics.go'],
    module: 'store/durability',
  },
  {
    id: 'st-block-cache', name: 'Block cache', kind: 'store', icon: 'zap',
    summary: 'Badger\'s cache of table blocks in memory.',
    facts: [fact('Size', '256 MiB unless BlockCacheSize is set'), fact('Filled by', 'Any full scan, a backup included')],
    sources: ['store:store.go', 'store:docs/store-guide.md'],
    module: 'store/durability',
  },
  {
    id: 'st-disk', name: 'Disk', kind: 'external', icon: 'disk',
    summary: 'The device under the directory: what is on it survives the machine stopping.',
    module: 'store/durability',
  },

  // Key shapes
  {
    id: 'st-key-global', name: 'Global key', kind: 'store', icon: 'globe',
    summary: '{prefix}:{key}: for system configuration and for indexes across accounts.',
    facts: [fact('Shape', '{prefix}:{key}', true), fact('Example', 'config:version', true)],
    sources: ['store:docs/store-guide.md', 'store:AGENTS.md'],
    module: 'store/keys',
  },
  {
    id: 'st-key-account', name: 'Account-scoped key', kind: 'store', icon: 'users',
    summary: '{accountID}:{prefix}:{key}: for all user-facing data, so one tenant\'s records sit under one prefix.',
    facts: [fact('Shape', '{accountID}:{prefix}:{key}', true), fact('Example', 'acct123:sensor:s1', true)],
    sources: ['store:store.go', 'store:docs/store-guide.md'],
    module: 'store/keys',
  },
  {
    id: 'st-key-time', name: 'Time-range key', kind: 'store', icon: 'clock',
    summary: 'prefix:startMillis:endMillis: the shape a TimeRange query reads its two times from.',
    facts: [
      fact('Shape', 'prefix:startMillis:endMillis', true),
      fact('Account-scoped', '{accountID}:{prefix}:startMillis:endMillis', true),
      fact('Read from', 'The two segments after the prefix: the second and third of a global key, the third and fourth of a scoped one'),
      fact('Matches', 'A start not before the range\'s Start, an end not after its End'),
      fact('Before', 'Releases up to v0.7.2 read the second and third segments of a scoped key too, so a range with a start matched nothing there'),
    ],
    notes: ['Both segments are Unix milliseconds. A key whose segment is not a number never matches.'],
    sources: ['store:store.go', 'store:store_test.go'],
    module: 'store/keys',
  },
  {
    id: 'st-key-index', name: 'Index key', kind: 'store', icon: 'library',
    summary: 'A key a consumer writes to find another: the store has no secondary indexes of its own.',
    facts: [fact('Example', 'user_email_index:{email}', true), fact('Kept in step by', 'The consumer, in the same Update as the record')],
    sources: ['store:docs/store-guide.md'],
    module: 'store/keys',
  },
]
