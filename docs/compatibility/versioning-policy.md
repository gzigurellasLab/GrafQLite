# GrafQLite versioning and migration policy

This document is normative for releases, native database files, backup
archives, and persisted schema catalogs.

## Product versioning

- Before 1.0, the embedded Go API and the declared Cypher subset may change
  incompatibly only with an explicit compatibility-matrix update and release
  note.
- From 1.0 onward, public Go APIs, CLI commands, Bolt behavior, documented
  Cypher, MCP tools, and the web editor's HTTP API and startup options follow
  Semantic Versioning. The editor's appearance may change at any time:
  - patch releases contain compatible fixes only;
  - minor releases may add syntax, procedures, options, and metadata without
    removing documented behavior;
  - major releases may remove or change documented behavior.
- [go-api.txt](go-api.txt) lists the public Go API. `TestPublicAPI` fails when
  the code differs from it. Write the file again with
  `UPDATE_GO_API=1 go test ./pkg/grafqlite -run TestPublicAPI`. From 1.0 onward,
  a change may only add lines, except in a major release.
- Tests compare the other interfaces with their descriptions:
  `TestCommandsAreDocumented` the commands and options with
  [the CLI reference](../cli.md), `TestRunServesDatabaseOverStdio` and
  `TestBoltMemoryStoresAndFindsMemories` the tools and arguments with
  [MCP integration](../integrations/mcp.md), and `TestHTTPAPIIsDocumented` the
  paths with [HTTP API](../http-api.md).
- A name that a later major release removes is marked `Deprecated:` in a minor
  release first, with what to use in its place.
- A compatibility claim is not implied by the product version alone. It must
  remain backed by the strict TCK, differential matrix, and focused regression
  tests.

## Persistent formats

- The native `.gqlite` format has an independent integer format version in its
  header. A release that changes its byte layout increments that format
  version, adds a fixture, and adds open/recovery/restore coverage.
- Readers may automatically migrate a known older format only after validating
  the complete input and publishing the replacement atomically with fsync.
- A newer or unknown format is rejected without modifying the source file.
- Databases of every released version stay readable. After a release, write its
  files with the released binary into `internal/db/testdata/<version>` (the
  queries are in `0.1.1/setup.cypher`) and `internal/boltserver/testdata/<version>`,
  and add the version to `TestDatabasesOfReleasedVersions` and
  `TestServerDirectoryOfReleasedVersion`. Never replace the files of an older
  version.
- The `.gqlb` archive follows the normative `operations/backup-format.md`
  specification and has an independent version marker and checksum manifest.
  Restore validates the marker, paths, file count, and every checksum before
  publishing output. It can carry either a directory-backed database image or
  one native `.gqlite` image; the native path is restored and integrity-checked
  as a single file. Existing archives are never overwritten in place.
- Schema catalog envelopes use their own version field. Known legacy arrays
  migrate atomically; unknown catalog versions fail closed.

## Migration guarantees

- Automatic storage and catalog migrations are restart-safe and must have a
  fixture proving successful reopen, recovery, and integrity validation.
- A failed migration must leave the original source valid and unchanged, or
  leave only a recoverable temporary file that is ignored and removed on the
  next open.
- `grafqlite.DB.MigrateSchema` applies the schema migrations of an application
  to a database of either format. It accepts schema commands with contiguous
  versions, applies the new ones in one transaction and saves the version with
  the schema. After an error or a crash the database has the schema from before.
- Neo4j has no migration commands in Cypher, and GrafQLite adds none. Tools for
  Neo4j that run Cypher over Bolt manage their own versions.
- No release may silently reinterpret an unsupported version or claim rollback
  semantics that its tests do not prove.

## Required release checks

Every release candidate must pass the repository's full unit/race suite,
strict TCK, differential version matrix, backup/restore tests, format future-
version rejection tests, the executable persistent-format matrix
(`tests/gates/compatibility/version_matrix_gate.sh`), and the normative
compatibility-matrix gate.
