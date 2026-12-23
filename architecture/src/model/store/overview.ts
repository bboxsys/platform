import type { Module, ReferenceRow } from '../types'
import { inZone, nodes, rel } from '../build'

function has(id: string, name: string, answer: string, instead: string, summary: string, sources: string[]): ReferenceRow {
  return { id, cells: { name, answer, instead }, summary, sources }
}

function file(id: string, name: string, what: string, summary: string, element?: string): ReferenceRow {
  return { id, element, cells: { name, what }, summary, sources: [`store:${name}`] }
}

export const overview: Module = {
  id: 'overview',
  title: 'Overview',
  group: 'Overview',
  icon: 'map',
  summary: 'A JSON document store on BadgerDB, linked into the program that uses it, with keys that separate one account from another.',
  artifacts: [
    {
      type: 'graph',
      id: 'context',
      title: 'Context',
      summary: 'The store is a Go package, not a server. A process opens a directory and is then the only one that can; everything else reaches the data through that process. The platform opens several stores this way, and a product opens its own.',
      zones: [{ id: 'z-st-process' }, { id: 'z-st-platform', zone: 'z-st-process' }, { id: 'z-st-dir' }],
      nodes: [
        ...nodes('st-other-process'),
        ...inZone('z-st-process', 'admin', 'product-service', 'st-store', 'st-badger'),
        ...inZone('z-st-platform', 'admin-store', 'st-usage-store', 'st-log-store', 'st-gateway-store', 'st-ai-store'),
        ...inZone('z-st-dir', 'st-tables', 'st-vlog', 'st-wal'),
      ],
      relations: [
        rel('admin-own', 'admin', 'admin-store', 'opens', 'Identities, grants and the vault. Each commit is synced to disk.'),
        rel('admin-usage', 'admin', 'st-usage-store', 'opens', 'A store of its own for the records of model use.'),
        rel('admin-logs', 'admin', 'st-log-store', 'opens', 'A rolling buffer, in a store of its own.'),
        rel('product', 'product-service', 'st-store', 'NewStore', 'A product opens a store of its own for its records, on another directory.'),
        rel('adm-store', 'admin-store', 'st-store', 'is a', 'The admin\'s Store type embeds this one.'),
        rel('usage-store', 'st-usage-store', 'st-store', 'is a', 'One Store on its own directory.'),
        rel('log-store', 'st-log-store', 'st-store', 'is a', 'One Store on its own directory.'),
        rel('gw-store', 'st-gateway-store', 'st-store', 'is a', 'One Store on its own directory, opened by the model gateway.'),
        rel('ai-store', 'st-ai-store', 'st-store', 'is a', 'One Store per assistant instance.'),
        rel('engine', 'st-store', 'st-badger', 'wraps', 'Every method ends in a Badger transaction or a Badger write batch.'),
        rel('f-tables', 'st-badger', 'st-tables', 'flushes', 'Keys and small values, sorted.'),
        rel('f-vlog', 'st-badger', 'st-vlog', 'appends', 'Values at or above the threshold.'),
        rel('f-wal', 'st-badger', 'st-wal', 'logs', 'Each commit, until its memory table is a table.'),
        rel('refused', 'st-other-process', 'st-badger', 'refused', 'Badger holds an exclusive lock on the directory, and the store offers no read-only open.'),
      ],
    },
    {
      type: 'graph',
      id: 'parts',
      title: 'Inside the package',
      summary: 'The families of methods and what each one rests on. The scoped methods only build a key. Single-key methods, queries and streams each open one transaction of their own; Tx gives the caller the transaction.',
      zones: [{ id: 'z-st-package' }],
      nodes: [
        ...nodes('st-caller', 'st-badger'),
        ...inZone('z-st-package', 'st-scoped', 'st-single', 'st-query', 'st-stream', 'st-bulk', 'st-tx', 'st-sequence', 'st-gc', 'st-backup', 'st-load', 'st-metrics', 'st-memwrites'),
      ],
      relations: [
        rel('c-scoped', 'st-caller', 'st-scoped', 'account data', 'An account ID, a prefix and a key.'),
        rel('c-tx', 'st-caller', 'st-tx', 'Update, View', 'Several keys that must land together, or one snapshot of several reads.'),
        rel('c-seq', 'st-caller', 'st-sequence', 'Next', 'The next number of a change log.'),
        rel('c-gc', 'st-caller', 'st-gc', 'StartGC', 'Once, after opening a store whose values reach the value log.'),
        rel('c-backup', 'st-caller', 'st-backup', 'Backup', 'To any writer, while the store is in use.'),
        rel('c-load', 'st-caller', 'st-load', 'Load', 'Into an empty store that nothing else uses.'),
        rel('c-metrics', 'st-caller', 'st-metrics', 'CollectMetrics', 'Sizes and counts, on request.'),
        rel('s-single', 'st-scoped', 'st-single', 'one key', 'PutScoped is PutOne on ScopedKey.'),
        rel('s-query', 'st-scoped', 'st-query', 'a prefix', 'ListScoped is Get on ScopedPrefix.'),
        rel('s-stream', 'st-scoped', 'st-stream', 'a prefix', 'GetScopedStream is GetStream on {accountID}:{prefix}, once both parts pass the scope check.'),
        rel('s-bulk', 'st-scoped', 'st-bulk', 'a prefix', 'DeleteScopedByPrefix is DeleteByPrefix on ScopedPrefix.'),
        rel('b-single', 'st-single', 'st-badger', 'one transaction', 'Reads in a View, writes in an Update.'),
        rel('b-query', 'st-query', 'st-badger', 'one iterator', 'In one read transaction.'),
        rel('b-stream', 'st-stream', 'st-badger', 'one iterator', 'In one read transaction, held until the writer has taken everything.'),
        rel('b-bulk', 'st-bulk', 'st-badger', 'write batch', 'Several transactions under one call.'),
        rel('b-tx', 'st-tx', 'st-badger', 'one transaction', 'Handed to the caller\'s function.'),
        rel('b-seq', 'st-sequence', 'st-badger', 'leases', 'One write per block of numbers.'),
        rel('b-gc', 'st-gc', 'st-badger', 'RunValueLogGC', 'With a discard ratio of 0.5.'),
        rel('b-backup', 'st-backup', 'st-badger', 'one snapshot', 'One read transaction over every live key.'),
        rel('b-load', 'st-load', 'st-badger', 'DB.Load', 'In parts, each waited for.'),
        rel('m-mem', 'st-metrics', 'st-memwrites', 'pending', 'The entries not yet in a table.'),
        rel('m-badger', 'st-metrics', 'st-badger', 'table index', 'Key counts and sizes of the tables, and the block cache\'s hits.'),
      ],
    },
    {
      type: 'reference',
      id: 'scope',
      title: 'What it does not have',
      summary: 'What a reader who knows other databases will look for, whether it is here, and what a consumer does instead.',
      columns: [{ key: 'name', label: 'Looked for' }, { key: 'answer', label: 'Here' }, { key: 'instead', label: 'Instead' }],
      rows: [
        has('server', 'A server or a network protocol', 'No', 'Import the package', 'The store is linked into one program. A service gives others access through its own API.', ['store:store.go']),
        has('second', 'A second open of the directory', 'No', 'Ask the process that has it open', 'Badger locks the directory while it is open, and Options has no read-only mode.', ['store:store.go']),
        has('indexes', 'Secondary indexes', 'No', 'Write index keys yourself', 'A query walks a prefix and tests each document. A lookup across accounts uses a global prefix of its own, such as user_email_index:{email}.', ['store:docs/store-guide.md']),
        has('query-language', 'A query language', 'No', 'Prefix, filters, limit, offset, time range', 'A Query is a struct. Filters are exact matches joined by AND; there is no OR, no comparison and no sort but the key order.', ['store:store.go']),
        has('notfound', 'An ErrNotFound of its own', 'No', 'badger.ErrKeyNotFound', 'Callers compare Badger\'s error. The find-one methods do not even return that: they return nil and leave the target untouched.', ['store:AGENTS.md', 'store:store.go']),
        has('retry', 'Automatic retry of a conflict', 'No', 'Run Update again if the function is safe to repeat', 'Update returns badger.ErrConflict and leaves the decision to the caller.', ['store:tx.go']),
        has('compression', 'Compressed or encrypted backups', 'No', 'Wrap the writer', 'Backup writes to any io.Writer, a gzip writer included.', ['store:backup.go']),
        has('merge', 'Loading a backup over existing data', 'No', 'Load into a new directory', 'Badger keeps the newest version of a key, so a load over existing keys would not replace them.', ['store:backup.go']),
        has('geo', 'Distance and radius helpers', 'No', 'Keep them in the consumer', 'The package\'s rules keep geography out.', ['store:AGENTS.md']),
      ],
    },
    {
      type: 'reference',
      id: 'files',
      title: 'Source files',
      summary: 'The whole package: where to look for what.',
      columns: [{ key: 'name', label: 'File', mono: true }, { key: 'what', label: 'Holds' }],
      rows: [
        file('store', 'store.go', 'Store, Options, documents, queries, streams, scoped methods, GC', 'Opening and closing, every document method, filters and time ranges, value-log collection and the logger.', 'st-store'),
        file('tx', 'tx.go', 'Update, View, Tx, Scan, Fits', 'Transactions over raw bytes, with range and reverse scans.', 'st-tx'),
        file('keys', 'keys.go', 'EscapeKeySegment, JoinKey, SplitKey', 'Escaping for key segments that come from outside the program.', 'st-key-builders'),
        file('sequence', 'sequence.go', 'Sequence', 'Leased, increasing numbers.', 'st-sequence'),
        file('backup', 'backup.go', 'Backup, BackupCounted, Load', 'The frame, the snapshot read, and the bounded load.', 'st-backup'),
        file('metrics', 'metrics.go', 'Metrics, CollectMetrics', 'What is reported, and the walk of the directory.', 'st-metrics'),
        file('unix', 'metrics_unix.go', 'Allocated blocks, disk usage', 'Built on every system but Windows.', 'st-allocated'),
        file('windows', 'metrics_windows.go', 'Apparent size, no disk usage', 'Built on Windows.', 'st-allocated'),
        file('memkeys', 'memkeys.go', 'Entries still in memory tables', 'The tracker behind NumKeys, and the wrappers every write path of the package goes through.', 'st-memwrites'),
        file('guide', 'docs/store-guide.md', 'The API guide', 'Examples for every family of methods. Check a claim about paging against the code.'),
        file('bench', 'store_bench_test.go', 'Benchmarks', 'What BENCHMARKS.md describes.'),
      ],
    },
  ],
}
