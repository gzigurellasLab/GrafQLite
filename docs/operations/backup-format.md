# GrafQLite `.gqlb` backup format

This document is normative for portable GrafQLite backup archives. A backup
is immutable: creation refuses an existing destination and restore refuses an
existing destination.

## Archive version 2

`.gqlb` version 2 is a ZIP container using stored (uncompressed) entries. The
following entry is required and must contain the exact UTF-8 string
`GrafQLite backup v2`:

- `.gqlb-version`

Every other entry is covered by `.gqlb-manifest`, a JSON object mapping the
POSIX archive path to its lowercase SHA-256 digest. The manifest must contain
exactly the regular files present in the archive. Directory-backed archives
may contain the checkpoint, WAL segments, and schema catalogs; the lock file
is never included. Native archives contain exactly `database.gqlite`.

Archive entry paths must be relative, must not escape through `..`, and must
not be absolute. Restore validates the version marker, manifest, file count,
and every digest before publishing output. Directory restores are staged in a
sibling temporary directory, fsynced, and atomically renamed into place;
native restore additionally opens and integrity-checks the extracted
`.gqlite` file before installation.

Writers use zero timestamps and lexical entry order. The manifest is emitted
from the sorted file set, so two backups of the same checkpointed state are
byte-for-byte deterministic. The archive file and its parent directory are
fsynced before creation succeeds. A checkpoint is completed before archive capture;
the archive therefore represents one committed state, not an arbitrary WAL
prefix.

## Archive version 3

The archives of a running server say `GrafQLite backup v3` in `.gqlb-version`.
They have the manifest of version 2, and two or three other entries:

- `information.json` describes the archive: the name and the ID of the database,
  the time in UTC, whether it is full, and the lowest and the highest number of
  its transactions. `position` is the place in the history of the database, with
  the ID of this history, the number of the last transaction, and its checksum.
  `metadata` is a checksum of the schema and the other metadata.
- A full archive has the database as `database.gqlite`.
- A differential archive has `changes.log` instead, and its information has the
  position `after`, at which it begins. The records are those of the
  [log of a database](single-file-format.md). They can begin with metadata that
  is already in the archive before.
- `restore_metadata.cypher`, which can be absent, has the commands that create the
  users and roles of the database.

The second entry can be compressed with Deflate. An archive continues another one
if both have the same history, and the other one ends neither before `after` nor
behind the own end. So the first differential archive can overlap with a full
one. Restore reads the information of all archives in the directory, finds those
that lead to the wanted one, checks their digests and that no transaction is
missing, and adds the records to the full database in a staging file. It then
goes on as for version 2. `TestDifferentialBackups`,
`TestDifferentialBackupOfAnotherHistory`, `TestRestoreUntil`, and
`TestDamagedDifferentialBackup` enforce this.

## Native single-file backup and restore publication

Standalone `.gqlite` backup and restore stage bytes in a uniquely created file
beside the destination. They never delete or reuse a predictable
`<destination>.tmp` path. Restore requires an existing source, holds its
single-writer lock while copying one consistent image, and validates/migrates
only the staged copy; it never modifies a legacy v1 backup during restore.
After the staged file is synced and closed, a same-directory hard link
publishes it atomically only if the destination is still absent; this preserves
the no-overwrite contract even if another process creates the destination
during the operation. The parent directory is synced after publication.
`TestSingleFileBackupAndRestorePreserveConventionalTempFiles`,
`TestPublishSingleFileNoReplaceDoesNotOverwriteDestination`,
`TestRestoreSingleFileLeavesLegacySourceUnchanged`, and
`TestRestoreSingleFileDoesNotCreateMissingSource` enforce these properties.
`TestRestoreSingleFileWithOpsCoversFailureStages` exercises failure cleanup at
the source lock/stat, staging, validation, integrity, close, and publication
boundaries; the restore orchestration, bounded stage writer, and staging/
publication helpers each have 100% focused statement coverage.

Single-file checkpoint compaction follows the same temp-file safety rule but
still atomically replaces its own database path: it stages under a unique
sibling name and never removes `<database>.tmp`. Both successful and injected
failure paths preserve a caller-owned sentinel at that conventional path via
`TestSingleFileCheckpointPreservesConventionalTempFile`.

Both native single-file and directory-backed `.gqlb` archive writers also
build the complete archive in a uniquely created sibling file. They sync and
close it before no-replace publication; staging and published archives are
owner-only by default, errors leave no partial archive at the destination, and
the conventional `<destination>.tmp` path is never reused.
`TestBackupArchivesPublishFromUniqueStages` verifies archive validity and
sentinel preservation for both backends, while
`TestCreateBackupArchiveStageFailure` covers stage creation failure, and
`TestWriteBackupArchiveWriteFailureDoesNotPublishOrTouchTempSentinel` verifies
that an invalid ZIP entry leaves no published archive or staging file.

## Compatibility policy

- A v2 reader accepts v2 archives produced by older compatible releases when
  their contained database format is supported by the reader.
- Unknown or malformed archive versions fail closed and leave no destination.
- A future archive format requires an explicit reader or migration fixture;
  it must not be interpreted as v2 or v3.
- The archive format version is independent of the native `.gqlite` format
  version and the directory snapshot/WAL format.

The executable evidence is `TestNativeBackupArchiveRoundTrip`,
`TestVersionedNativeBackupFixtureRestores`,
`TestNativeBackupArchiveRestoresLegacyNativeV1`,
`TestRestoreArchiveRejectsUnsafePaths`,
`TestRestoreArchiveCleansStagingOnExtractionFailure`,
`TestArchiveOperationsRefuseExistingDestinations`,
`TestRestoreArchiveRejectsUnsupportedVersionsWithoutOutput`,
`TestRestoreArchiveRejectsManifestMismatch`, and the blocking
`tests/gates/compatibility/version_matrix_gate.sh`.
