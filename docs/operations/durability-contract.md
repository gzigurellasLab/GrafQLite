# GrafQLite durability contract

This document is normative for the embedded storage contract. It applies to
both the native `.gqlite` backend and the directory-backed compatibility
backend; backend-specific differences are called out explicitly.

## Commit invariant

A successful commit has this ordering:

1. validate and apply the mutation batch to a private graph clone;
2. append the known-valid batch to the WAL or native file;
3. `fsync` the durable record;
4. publish the clone as the committed in-memory state.

Therefore:

- a returned commit cannot be lost by a subsequent process crash, provided the
  operating system honors the successful `fsync`;
- a rejected mutation cannot become a recoverable commit;
- a crash after the durable record and before publication is recovered by WAL
  replay;
- a failed write or sync is rolled back and does not publish state.

## Recovery invariant

- Complete records are checksum-validated before replay.
- Only a physically truncated tail of the newest WAL/file is tolerated as a
  crash artifact; it is removed and fsynced before a later append. The same holds
  for a last record in which a whole 4 KiB page, or the part of one that belongs
  to the record, reads as zeros: a loss of power can leave the new size of a file
  without its data.
- A bad record counts as cut off only if no valid record follows it and it is not
  a snapshot. Otherwise opening fails and does not change the file. Damage in the
  length of the very last record looks like a write that was cut off.
- CRC/magic corruption, malformed mutation payloads, invalid record kinds, and
  corruption in an older WAL segment fail closed.
- Snapshot replacement is temporary-file write, file `fsync`, atomic rename,
  and directory `fsync`.
- A checkpoint of a directory begins a new WAL segment. Before it replaces the
  snapshot, the file `checkpoint.mark` names the new snapshot and that segment.
  If a crash leaves older segments behind, recovery removes them, because their
  changes are already in the snapshot.
- A single-writer lock prevents two processes from mutating one database at
  the same time.

## Checkpoint, backup, and restore

- A checkpoint never replaces the previous snapshot before the new snapshot is
  complete and synced. Commits go on meanwhile. For a native file, their records
  are copied behind the new snapshot, and only the last of them wait for it. For
  a directory, they go to a new WAL segment.
- A database gets a checkpoint on its own when the changes behind its snapshot
  need more than 16 MiB and more than the snapshot. If such a checkpoint fails,
  the log of the process says why, the database stays as it was, and the next
  attempt comes after as many changes again.
- Online backup takes a consistent checkpointed image while holding the store
  lock; native and archive restore validate checksums and metadata before
  publishing output.
- Backup archives fsync both their contents and the parent directory before
  reporting success, so the archive entry itself is durable after a crash.
- Existing backup/restore destinations are never overwritten in place.
- The directory-backed database state includes its snapshot, WAL, and schema
  catalogs. Native `.gqlite` state is self-contained in one file.

## Limits and non-guarantees

- The default mutation payload limit is 2 GiB.
- The default snapshot/native-file limit is 1 TiB, and the memory is the real one;
  callers may override both limits through the storage options.
- Filesystem-full, permission, device, and hardware `fsync` failures are
  surfaced as errors. CI deterministically injects these failures; a release
  cannot claim immunity from host or hardware failure without an environment-
  specific test.
- A database that fails integrity validation must be restored from a validated
  backup or repaired by an explicit versioned migration; recovery does not
  silently discard a complete corrupt record.

## Required evidence

The blocking `tests/gates/durability/recovery_gate.sh` covers commit/crash windows,
crash during WAL replay (`TestCrashDuringRecoveryReplaysCompleteWAL`),
checkpoint and WAL rotation, torn tails, corruption, invalid payloads,
concurrent readers/writers, native single-file recovery, backups, restores,
and persistent size limits. The blocking `tests/gates/durability/host_tmpfs_gate.sh`
also fills an isolated real `tmpfs` and verifies ENOSPC handling plus
post-failure integrity. The blocking
`tests/gates/durability/kernel_failures_gate.sh` uses `strace` on Linux: it lets
each `fsync`, write, rename, truncation and opening of a file fail, and it
replays the system calls of a run up to each one, with the data that `fsync` had
not confirmed present, missing, or present in part. Confirmed changes must be
there, refused ones must not, and the database must open and accept writes.
