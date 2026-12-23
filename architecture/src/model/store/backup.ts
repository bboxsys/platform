import type { Fact, Module, ReferenceRow } from '../types'
import { call, fact, inZone, nodes, rel, reply, self, send } from '../build'

function part(id: string, name: string, size: string, what: string, summary: string, notes?: string[]): ReferenceRow {
  return { id, cells: { name, size, what }, summary, notes, sources: ['store:backup.go'] }
}

function promise(id: string, name: string, answer: string, summary: string, test: string | null, extra: { facts?: Fact[]; notes?: string[] } = {}): ReferenceRow {
  return { id, cells: { name, answer }, summary, facts: [...(extra.facts ?? []), ...(test ? [fact('Held by', test, true)] : [])], notes: extra.notes, sources: ['store:backup.go', 'store:backup_test.go', 'store:backup_stream_test.go'] }
}

export const backupModule: Module = {
  id: 'backup',
  title: 'Backup and restore',
  group: 'Operations',
  icon: 'archive',
  summary: 'One snapshot of the open store to any writer, checked block by block when it is loaded into a new one.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'A backup reads on one goroutine and writes on another, with a fixed number of bytes between them. A load runs the other way, in parts, and only into an empty store.',
      zones: [{ id: 'z-st-process' }, { id: 'z-st-package', zone: 'z-st-process' }],
      nodes: [
        ...inZone('z-st-process', 'st-caller', 'st-badger', 'st-empty-store'),
        ...inZone('z-st-package', 'st-backup', 'st-backup-read', 'st-frame', 'st-load'),
        ...nodes('st-backup-file'),
      ],
      relations: [
        rel('ask', 'st-caller', 'st-backup', 'BackupCounted(w)', 'While other goroutines read and write.'),
        rel('start', 'st-backup', 'st-backup-read', 'starts', 'A goroutine of its own.'),
        rel('read', 'st-backup-read', 'st-badger', 'one transaction', 'The newest version of each live key.'),
        rel('lists', 'st-backup-read', 'st-frame', 'lists of 1 MiB', 'At most 8 MiB ahead of the writer. A slow writer holds the read back.'),
        rel('write', 'st-frame', 'st-backup-file', 'checked blocks', 'Header, blocks, end marker.'),
        rel('ask-load', 'st-caller', 'st-load', 'Load(r)', 'On a store nothing else uses.'),
        rel('verify', 'st-load', 'st-backup-file', 'reads, checks', 'Each block\'s checksum before a byte of it is used.'),
        rel('fill', 'st-load', 'st-empty-store', 'DB.Load', 'In parts of 32 MiB, each waited for.'),
      ],
    },
    {
      type: 'sequence',
      id: 'backup',
      title: 'Backup',
      summary: 'What BackupCounted does. The counts it returns are of the snapshot it wrote, not of the store before or after, so a check of the restored store can be exact.',
      participants: ['st-caller', 'st-frame', 'st-backup-read', 'st-badger', 'st-backup-file'],
      messages: [
        call('st-caller', 'st-frame', 'BackupCounted(w)', 'On a closed store: badger.ErrDBClosed.'),
        call('st-frame', 'st-backup-file', 'the header', 'Before the snapshot is taken.'),
        send('st-frame', 'st-backup-read', 'start the read', 'With eight reusable buffers and a budget of 8 MiB.'),
        call('st-backup-read', 'st-badger', 'open one read transaction', 'This is the snapshot. A transaction that commits later is not in the backup, not even in part.'),
        self('st-backup-read', 'count the key', 'Live: newest version neither deleted nor expired. Durable: live, with no expiry.'),
        call('st-backup-read', 'st-badger', 'read the value', 'A value the value log does not hold fails the backup. Badger itself would log it and hand it out empty.'),
        send('st-backup-read', 'st-frame', 'a list of about 1 MiB', 'Once the budget has room. A larger value is never split: it is sent alone.'),
        call('st-frame', 'st-backup-file', 'a block and its CRC', 'The checksum runs from the first block on, so a missing, repeated or moved block fails too.'),
        call('st-frame', 'st-backup-file', 'the end marker', 'A zero length, the number of stream bytes, and the last checksum.'),
        reply('st-frame', 'st-caller', 'Keys, Durable, Bytes', 'One log line with the count, the bytes and the time.'),
        reply('st-frame', 'st-caller', 'an error, zero counts', 'What the writer received is not a backup, and Load refuses it.'),
      ],
      frames: [
        { tag: 'loop', title: 'every live key, in key order', from: 4, to: 7 },
        { tag: 'alt', title: 'the read or the writer failed', from: 10, to: 10 },
      ],
    },
    {
      type: 'sequence',
      id: 'load',
      title: 'Load',
      summary: 'The restore half. When it returns nil the whole backup is in the store and on disk. When it returns an error the store may hold a part of it: close it, remove the directory and start with a new one.',
      participants: ['st-caller', 'st-load', 'st-backup-file', 'st-empty-store'],
      messages: [
        call('st-caller', 'st-empty-store', 'NewStore on a new directory', 'With the options the store will run with.'),
        call('st-caller', 'st-load', 'Load(r)', 'Nothing else may use the store until it returns.'),
        call('st-load', 'st-empty-store', 'any key at all?', 'Deleted and expired keys count: they carry versions, and could hide a loaded key.'),
        reply('st-load', 'st-caller', 'ErrNotEmpty', 'Before the backup is read.'),
        call('st-load', 'st-backup-file', 'the header', 'Anything else is ErrInvalidBackup.'),
        call('st-load', 'st-backup-file', 'the next block', 'Its checksum is tested before any of it reaches Badger.'),
        call('st-load', 'st-empty-store', 'DB.Load: one part', 'Entries weighing 32 MiB, in lists of about 1 MiB, with 16 write batches in flight.'),
        reply('st-empty-store', 'st-load', 'its writes are done', 'Only now is the next part read, so a store that holds writes back slows the load.'),
        self('st-load', 'was the end marker read?', 'A backup cut short anywhere fails here or before.'),
        call('st-load', 'st-empty-store', 'sync to disk', 'Whatever SyncWrites says.'),
        reply('st-load', 'st-caller', 'nil', 'The store is the source as of its backup.'),
      ],
      frames: [
        { tag: 'alt', title: 'the store holds a key', from: 3, to: 3 },
        { tag: 'loop', title: 'until the stream ends', from: 5, to: 7 },
      ],
    },
    {
      type: 'reference',
      id: 'promises',
      title: 'What a backup holds',
      summary: 'What a restore can rely on, and the test that holds each promise.',
      columns: [{ key: 'name', label: 'Question' }, { key: 'answer', label: 'Answer' }],
      rows: [
        promise('snapshot', 'Is it consistent?', 'Yes, one snapshot', 'A transaction that commits meanwhile is in it whole or not at all.', 'TestBackupUnderConcurrentWrites'),
        promise('everything', 'What is in it?', 'The whole database', 'JSON, raw and binary values, sequence leases, expiries and meta bytes, whatever their prefix.', 'TestBackupAndLoadEveryKindOfData'),
        promise('newest', 'Are old values in it?', 'No, the newest version only', 'No value a key held before its newest write, and nothing of a key that is deleted or expired, even while Badger still keeps those on disk.', 'TestFullBackupHoldsTheNewestVersionOnly', { notes: ['So a value that was overwritten to remove it is not carried on by the next backup.'] }),
        promise('expiry', 'What of expiring keys?', 'Kept, with their absolute time', 'A key that expires between the backup and the restore is gone in the restored store.', 'TestBackupAndLoadEveryKindOfData'),
        promise('durable', 'Can a restore be checked by count?', 'Yes, by Durable', 'A restored store holds exactly Durable keys without an expiry. Keys counts the expiring ones too, which may be gone.', 'TestBackupCountedMatchesTheLoadedStore'),
        promise('damage', 'Is damage found?', 'Every cut and every flipped bit', 'Load returns an error that wraps ErrInvalidBackup, before the damaged part is written.', 'TestBackupFrameCatchesEveryCutAndEveryFlippedBit'),
        promise('unread', 'What if a value cannot be read?', 'The backup fails', 'It does not write the value empty and report success.', 'TestBackupFailsOnAValueItCannotRead'),
        promise('memory', 'How much memory?', 'About 8 MiB to back up, 32 MiB to load', 'Whatever the size of the store. The load\'s is on top of the store\'s own memory tables.', 'TestBackupMemoryIsBounded, TestLoadMemoryIsBounded', {
          facts: [fact('A value larger than that', 'Backup: up to twice the largest value. Load: about four times it')],
          notes: ['Reading the whole store also fills the block cache, 256 MiB by default.'],
        }),
        promise('sequences', 'Do sequences go on?', 'Yes, with a possible gap', 'Never a number handed out before the backup began. Numbers handed out after it are unknown to the restored store and can come again.', 'TestSequenceContinuesAfterRestore'),
        promise('older', 'Do older backups load?', 'Yes', 'The stream of store v0.5.0, written by Badger itself in lists of up to 100 MiB, still loads.', 'TestLoadReadsABackupOfBadgersStream'),
        promise('later', 'Are later writes newer?', 'Yes', 'Every part of a load moves Badger\'s next version past what it loaded, so a write after the load is never hidden by a loaded one.', 'TestLoadInPartsKeepsTheStoreAhead'),
        promise('source', 'Does it hold up the source?', 'Only its cleaning', 'It holds one read transaction to the end, so a slow writer delays the reclaiming of overwritten data for that long.', null),
      ],
    },
    {
      type: 'reference',
      id: 'format',
      title: 'The frame',
      summary: 'The bytes of a backup, in order. The frame is a contract with every backup already written. Lengths and checksums are big-endian. The badger command-line tool does not read it.',
      columns: [{ key: 'name', label: 'Part' }, { key: 'size', label: 'Bytes' }, { key: 'what', label: 'Holds' }],
      rows: [
        part('header', 'Header', '24', 'bboxsys/store backup v1, and a newline', 'Names the format and its version. A change to the layout needs a new version here.'),
        part('length', 'Block length', '4', '1 to 1,048,576', 'How many stream bytes follow. A larger value is damage, found before anything is allocated for it.'),
        part('stream', 'Block', 'its length', 'Badger\'s backup stream', 'Length-prefixed lists of entries: key, value, user meta, version, expiry and meta.', ['Each entry is byte for byte what Badger\'s Stream.Backup writes for that version.']),
        part('crc', 'Block checksum', '4', 'CRC-32C', 'Over every length, stream and count byte since the header, so the order of blocks is checked too.'),
        part('zero', 'End: zero length', '4', '0', 'Marks the end: a backup without it is cut short.'),
        part('total', 'End: total', '8', 'The stream bytes in all blocks', 'Compared with what was read.'),
        part('last', 'End: checksum', '4', 'CRC-32C', 'The same running checksum, over the end marker too.'),
      ],
    },
  ],
}
