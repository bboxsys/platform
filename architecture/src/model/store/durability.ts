import type { Fact, MatrixAxisItem, MatrixCell, Module, ReferenceRow } from '../types'
import { call, fact, inZone, nodes, rel, reply, self } from '../build'

function option(id: string, name: string, unset: string, why: string, summary: string, extra: { facts?: Fact[]; notes?: string[]; element?: string } = {}): ReferenceRow {
  return { id, element: extra.element, cells: { name, unset, why }, summary, facts: extra.facts, notes: extra.notes, sources: ['store:store.go', 'store:docs/store-guide.md'] }
}

const SYNCED: MatrixAxisItem[] = [
  { id: 'admin', label: 'Admin store', element: 'admin-store' },
  { id: 'usage', label: 'AI usage store', element: 'st-usage-store' },
  { id: 'gateway', label: 'Gateway store', element: 'st-gateway-store' },
  { id: 'ai', label: 'Assistant store', element: 'st-ai-store' },
]
const UNSYNCED: MatrixAxisItem[] = [
  { id: 'logs', label: 'Log store', element: 'st-log-store' },
  { id: 'metrics', label: 'Metrics store', element: 'st-metrics-store' },
  { id: 'queue', label: 'Queue store', element: 'st-queue-store' },
]

function survives(row: string, synced: boolean): MatrixCell[] {
  return [
    { row, col: 'setting', state: synced ? 'kept' : 'unset', summary: synced ? 'Opened with SyncWrites on.' : 'SyncWrites is left off, the default.' },
    { row, col: 'process', state: 'kept', summary: 'A commit is in the memory table\'s log before it returns, and the next open replays the log.' },
    synced
      ? { row, col: 'machine', state: 'kept', summary: 'Each commit returned only once it was synced to disk.' }
      : { row, col: 'machine', state: 'lost', summary: 'The operating system writes the log back when it chooses: the last seconds of commits can be lost.' },
  ]
}

export const durabilityModule: Module = {
  id: 'durability',
  title: 'Options and durability',
  group: 'Operations',
  icon: 'disk',
  summary: 'What is on disk, when a commit is safe, what a consumer may tune, and how space comes back.',
  artifacts: [
    {
      type: 'graph',
      id: 'files',
      title: 'Where a write goes',
      summary: 'A commit lands in a memory table and its log. Badger flushes memory tables to sorted tables in the background, and keeps large values apart in the value log, where only a collection gives space back.',
      zones: [{ id: 'z-st-process' }, { id: 'z-st-dir' }],
      nodes: [
        ...inZone('z-st-process', 'st-store', 'st-badger', 'st-memtable', 'st-block-cache', 'st-gc'),
        ...inZone('z-st-dir', 'st-wal', 'st-vlog', 'st-tables'),
        ...nodes('st-disk'),
      ],
      relations: [
        rel('commit', 'st-store', 'st-badger', 'commits', 'Badger writes one commit after another, in the order of their versions.'),
        rel('large', 'st-badger', 'st-vlog', 'large values', 'At or above the threshold: the value goes here and the key keeps a pointer.'),
        rel('mem', 'st-badger', 'st-memtable', 'keys, small values', 'Sorted in memory.'),
        rel('log', 'st-badger', 'st-wal', 'the same, logged', 'Memory-mapped: what a dead process wrote is still there for the next open.'),
        rel('flush', 'st-memtable', 'st-tables', 'flushes', 'When a memory table is full, and at Close. A table then replaces the log.'),
        rel('sync', 'st-wal', 'st-disk', 'msync', 'At every commit with SyncWrites; when the operating system chooses without.'),
        rel('syncv', 'st-vlog', 'st-disk', 'msync', 'The second sync of a commit with SyncWrites.'),
        rel('cache', 'st-tables', 'st-block-cache', 'blocks read', 'A full scan fills it.'),
        rel('gc', 'st-gc', 'st-vlog', 'rewrites', 'Files at least half overwritten or deleted, never the one being written.'),
        rel('start', 'st-store', 'st-gc', 'StartGC', 'Only when the program asks.'),
      ],
      steps: [
        { relation: 'commit', title: 'A commit arrives', summary: 'From a single write, an Update or a batch.' },
        { relation: 'large', title: 'Large values are appended', summary: 'The default threshold of 1 MiB keeps the values of a JSON store in the tables.' },
        { relation: 'log', title: 'The rest is logged', summary: 'From here a process that dies loses nothing.' },
        { relation: 'sync', title: 'With SyncWrites, synced', summary: 'From here a machine that stops loses nothing. A millisecond or more per commit.' },
        { relation: 'mem', title: 'It is readable', summary: 'Every transaction that starts now sees it.' },
        { relation: 'flush', title: 'Later, a table', summary: 'In the background, in the order of the commits.' },
      ],
    },
    {
      type: 'sequence',
      id: 'open-close',
      title: 'Open and close',
      summary: 'One process at a time holds the directory. A Close leaves nothing to replay; without one the next open replays the logs and counts what it found.',
      participants: ['st-caller', 'st-store', 'st-badger', 'st-memwrites'],
      messages: [
        call('st-caller', 'st-store', 'NewStore(options)', 'The directory is created if it is missing.'),
        call('st-store', 'st-badger', 'open', 'With the options that were set, and Badger\'s defaults for the rest.'),
        reply('st-badger', 'st-store', 'refused', 'Another process holds the directory, or an option is out of bounds: a threshold above 1 MiB, a value-log file under 1 MiB or from 2 GiB.'),
        self('st-badger', 'replay the logs', 'The memory tables of a process that ended without Close.'),
        self('st-memwrites', 'count what was replayed', 'Keys only, once, so that NumKeys is right from the open on. After a clean close nothing is read.'),
        reply('st-store', 'st-caller', 'the Store', 'Ready.'),
        call('st-caller', 'st-store', 'StartGC(ctx, interval)', 'If values reach the value log.'),
        call('st-caller', 'st-store', 'Close()', 'Releases every open Sequence first, so numbering continues without a gap.'),
        call('st-store', 'st-badger', 'close', 'Writes the memory tables to tables and releases the lock. A collection loop ends at its next tick.'),
      ],
      frames: [
        { tag: 'alt', title: 'the open fails', from: 2, to: 2 },
        { tag: 'opt', title: 'after an end without Close', from: 3, to: 4 },
      ],
    },
    {
      type: 'sequence',
      id: 'collection',
      title: 'Giving value-log space back',
      summary: 'An overwritten or deleted value leaves its bytes in the value log. They come back in two steps: compaction finds the dead values, then a collection rewrites the files that hold them.',
      participants: ['st-caller', 'st-gc', 'st-tables', 'st-vlog'],
      messages: [
        call('st-caller', 'st-gc', 'StartGC(ctx, interval)', 'Returns at once; the loop is a goroutine of its own.'),
        self('st-tables', 'compaction', 'Merges tables and drops old versions. Only now does Badger know which values are dead.', [fact('Waits for', 'The newer versions to leave the memory table')]),
        call('st-gc', 'st-vlog', 'RunValueLogGC(0.5)', 'At each tick. Badger picks the file with the most dead data.'),
        self('st-vlog', 'rewrite the live values', 'When at least half of the file is dead and it is not the file being written to. Then the file goes.'),
        reply('st-vlog', 'st-gc', 'a file was rewritten', 'So the loop asks again, until nothing is left to rewrite.'),
        reply('st-vlog', 'st-gc', 'nothing to rewrite', 'Not an error. The loop waits for the next tick.'),
      ],
      frames: [{ tag: 'loop', title: 'each interval, until ctx ends or the store closes', from: 2, to: 5 }],
    },
    {
      type: 'matrix',
      id: 'survives',
      title: 'What a commit survives',
      summary: 'The stores the platform opens, by whether they sync each commit. What a restore or an owner could not replace is synced; rolling buffers are not.',
      rowTitle: 'Store',
      colTitle: 'What happens',
      rows: [...SYNCED, ...UNSYNCED],
      cols: [
        { id: 'setting', label: 'SyncWrites', summary: 'As the platform opens the store.' },
        { id: 'process', label: 'The process dies', summary: 'A crash, a kill or an out-of-memory end.' },
        { id: 'machine', label: 'The machine stops', summary: 'A power cut or a kernel crash.' },
      ],
      states: [
        { id: 'kept', label: 'On, or kept', tone: 'on' },
        { id: 'lost', label: 'Last seconds at risk', tone: 'gated' },
        { id: 'unset', label: 'Off', tone: 'off' },
      ],
      empty: 'unset',
      emptySummary: 'Not set.',
      cells: [...SYNCED.flatMap(r => survives(r.id, true)), ...UNSYNCED.flatMap(r => survives(r.id, false))],
    },
    {
      type: 'reference',
      id: 'options',
      title: 'Options',
      summary: 'Every field of store.Options. A size left at zero keeps Badger\'s default.',
      columns: [{ key: 'name', label: 'Field', mono: true }, { key: 'unset', label: 'When unset' }, { key: 'why', label: 'Set it to' }],
      rows: [
        option('location', 'Location', 'No default', 'Name the directory', 'The store\'s one directory. It is created if it is missing.'),
        option('sync', 'SyncWrites', 'Off', 'Keep commits through a power cut', 'Each commit returns only once it is synced to disk.', {
          facts: [fact('Cost', 'Two msync per commit: a millisecond or more')],
          notes: ['Batch writes that belong together in one Update: one commit, one sync.'],
        }),
        option('threshold', 'ValueThreshold', '1 MiB', 'Keep key-only reads off large values', 'Values of at least this many bytes go to the value log.', {
          facts: [fact('At most', '1 MiB, and 15 percent of MemTableSize'), fact('Example in the guide', '1024')],
          notes: [
            'Then start a collection: without StartGC the value log only grows.',
            'It applies as values are written. A store opened with another threshold keeps its old values where they are.',
          ],
        }),
        option('vlogsize', 'ValueLogFileSize', '1 GiB', 'Let a small value log give space back', 'The size at which Badger starts a new value-log file.', {
          facts: [fact('Bounds', 'At least 1 MiB, under 2 GiB'), fact('Example in the guide', '64 MiB')],
          notes: ['A collection never rewrites the file being written to, so a value log smaller than one file never shrinks.'],
        }),
        option('memtable', 'MemTableSize', '64 MiB', 'Bound memory', 'The size of one memory table.', {
          notes: ['It also bounds a transaction, at 15 percent of it, and with that the threshold.'],
        }),
        option('memtables', 'NumMemtables', '5', 'Bound memory', 'How many memory tables Badger keeps before writes wait for a flush.', {
          facts: [fact('Writes held in memory', 'At most MemTableSize times NumMemtables')],
        }),
        option('blockcache', 'BlockCacheSize', '256 MiB', 'Bound memory where reads rarely repeat', 'Badger\'s cache of table blocks.', {
          facts: [fact('The platform', '16 MiB for the AI usage store')],
        }),
        option('indexcache', 'IndexCacheSize', 'Badger\'s default', 'Bound the memory of table indexes', 'Badger\'s cache of table indexes.'),
        option('app', 'Application, Component', 'Empty', 'Tag the default logger', 'Used only when Logger is nil.'),
        option('logger', 'Logger', 'A zerolog console logger', 'Send the store\'s and Badger\'s log to your own', 'Any value with Debug, Info, Warn and Error, each taking a string.', { element: 'st-logger' }),
      ],
    },
  ],
}
