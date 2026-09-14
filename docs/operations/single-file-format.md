# GrafQLite native single-file format

This document is normative for files opened by `db.OpenSingleFile` and the
`.gqlite` CLI path. It is separate from the directory-backed snapshot/WAL
layout. A `.gqlb` archive may contain this native image as `database.gqlite`,
protected by the archive manifest and the same native single-file validation
path.

## Version 2 layout

All integers are big-endian. The file starts with a 16-byte header:

| Offset | Size | Field |
| ---: | ---: | --- |
| 0 | 8 | ASCII magic `GQLSFILE` |
| 8 | 4 | format version `2` |
| 12 | 4 | flags `0` (reserved; non-zero values are rejected) |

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

Commits append and `fsync` a mutation record before publishing the in-memory
graph. Checkpoints atomically replace the file with the header, one complete
snapshot record, and the latest value of each metadata key in lexical key
order.

## Compatibility policy

- A v2 reader accepts v1 files and migrates them atomically to v2 on open;
  `TestSingleFileV1MigratesToV2` is the compatibility fixture.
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

The current implementation writes v2 and migrates v1. Compatibility with
future versions remains unsupported until a versioned migration and fixture are
added.
