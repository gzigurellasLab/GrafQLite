# GrafQLite native single-file format

This document is normative for files opened by `db.OpenSingleFile` and the
`.gqlite` CLI path. It is separate from the directory-backed snapshot/WAL
layout. A `.gqlb` archive may contain this native image as `database.gqlite`,
protected by the archive manifest and the same native single-file validation
path.

## Version 3 layout

All integers are big-endian. The file starts with a 16-byte header:

| Offset | Size | Field |
| ---: | ---: | --- |
| 0 | 8 | ASCII magic `GQLSFILE` |
| 8 | 4 | format version `3` |
| 12 | 4 | flags: `0`, or `1` for a file that a cluster writes (other values are rejected) |

The header is followed by zero or more records. Every record has a 17-byte
header, payload, and 8-byte CRC-64/ECMA trailer. The CRC covers the record
header and payload, excluding the trailer.

| Record header field | Size |
| --- | ---: |
| kind | 1 |
| LSN | 8 |
| payload length | 8 |

Record kinds are:

- `1`: complete graph snapshot, encoded with the versioned GrafQLite snapshot
  codec;
- `2`: mutation batch, encoded with the versioned mutation codec;
- `3`: metadata key length (`uint32`), UTF-8 key, and opaque metadata bytes.
- `4`: an atomic change-capture commit: mutation-payload length (`uint32`),
  encoded mutation batch, change-payload length (`uint32`), and opaque change
  batch. The frame's LSN is the transaction cursor; both payloads are covered
  by the same CRC and `fsync`.
- `5`: a compacted change-capture snapshot: batch count (`uint32`), followed by
  each batch's LSN (`uint64`), payload length (`uint32`), and opaque payload.
- `6`: a command of a cluster, only in files with the flag `1`: the number of
  the command in the common log (`uint64`), followed by the records that it
  makes, of the kinds `2`, `3`, and `4`. Each has the header of a record and no
  trailer. All of them are stored, or none.

Creating a database durably creates any missing parent directories from the
top down, syncing each directory's parent after adding its entry. It then writes
and `fsync`s the v3 header and `fsync`s the directory containing the database
file before open succeeds. This makes the complete path and file entry part of
the durability boundary; if a required directory sync fails, initialization
returns an error instead of claiming the file is ready.

Ordinary commits append and `fsync` a mutation record before publishing the
in-memory graph. When change capture is enabled, its payload is included in the
same commit frame and becomes visible only with the graph commit. Checkpoints
atomically replace the file with the header, one complete graph snapshot, the
change-capture snapshot when retained events exist, and the latest value of
each metadata key in lexical key order. They leave out the change batches that
the setting `db.tx_log.rotation.retention_policy` no longer keeps, and the
metadata `cdc/removed` is the LSN of the last one they left out.

In a file of a cluster, the metadata `cluster/version` is the number of the last
command that changed the file, and `cluster/applied` the number up to which its
content was copied from another server. Only the cluster can change such a file.
Versions before the flag refuse to open it.

After the first online backup, the directory `<database>.log` has the transactions
since then, so that later backups need only the new ones. Its file `id` has the
LSN at which it began, and the value of the metadata `log/id`, or `cluster/group`
in a cluster. Each other file is named after the LSN before its first transaction,
and has records as the database has them, with the time in front of the payload.
Metadata is there too, except that of the file itself: `cluster/…`, `log/…` and
`cdc/removed`. The database does not
depend on this directory. A start adds transactions that a crash has left out,
and begins an empty log if the transactions are not those of the database. A
checkpoint syncs the log first, removes the files that
`db.tx_log.rotation.retention_policy` no longer keeps, and writes the LSN and the
checksum of the last transaction as the metadata `log/last`.

Checkpoint compaction writes to a uniquely created sibling staging file and
renames it over the database only after the staged image is synced. It never
deletes or reuses the predictable `<database>.tmp` path; that path may belong
to the caller. The regression test
`TestSingleFileCheckpointPreservesConventionalTempFile` checks both successful
and failed checkpoint attempts.

## Compatibility policy

- A v3 reader accepts v1 and v2 files and migrates them atomically to v3 on
  open; `TestSingleFileV1MigratesToCurrentVersion` and
  `TestSingleFileV2MigratesToCurrentVersion` are the compatibility fixtures.
- A v1 reader must accept all valid v1 records and may truncate only an
  incomplete final record left by a crash.
- A complete record with an invalid CRC, unknown record kind, invalid codec
  payload, or impossible length fails closed.
- A reader encountering a version greater than its supported version must
  reject the file without modifying it.
- Future format versions must use a migration or a new reader; they must not
  be silently interpreted as v1.
- A release that changes this layout increments the format version and adds a
  fixture plus an open/recovery/restore test before promotion.

The current implementation writes v3 and migrates v1/v2. Compatibility with
future versions remains unsupported until a versioned migration and fixture are
added.
