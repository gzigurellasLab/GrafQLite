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

## Compatibility policy

- A v2 reader accepts v2 archives produced by older compatible releases when
  their contained database format is supported by the reader.
- Unknown or malformed archive versions fail closed and leave no destination.
- A future archive format requires an explicit reader or migration fixture;
  it must not be interpreted as v2.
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
