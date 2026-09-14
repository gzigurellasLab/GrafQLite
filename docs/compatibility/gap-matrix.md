# Neo4j compatibility gap matrix

This is the first milestone's living inventory. A row can move to **verified**
only when it has both an automated test and evidence from a Neo4j differential
run. TCK strict remains the release gate: `failed: 0`, `skipped: 0`.

The 1.0 release decision is governed by
`release-readiness.md`; this matrix is necessary evidence, not a
substitute for the complete release gate set.

## Reference editions and self-contained runtime

The differential oracle is Neo4j Community, the open-source edition, exercised
from the published Docker images across the supported version matrix. That is
the appropriate reference for the open-source compatibility surface; it does
not make Enterprise-only constraints, privileges, or JMX/system-bean data
available. Those surfaces are outside this goal and are not CI blockers. Where
an Enterprise fixture is later made available, the same harness may run it as
an optional/future matrix dimension, without changing the Community result.

Lucene is not a runtime dependency and no external indexer is required by gql.
The pinned Apache Lucene source is cloned only for offline oracle checks of
tokenization, stopword catalogs, analyzer behavior, BM25 scoring, and scalar
vector quantization. The corresponding analyzer catalogs and scoring logic are
embedded in gql, so production and CI runtime behavior remains self-contained;
the clone is provenance and test evidence, not an operational service.

## Scope boundary and ANN contract

Neo4j Community is the required reference edition. Clustering, JMX/JVM
metrics, and Enterprise management are not part of the product target for this
milestone and are not tested. Roles and privileges are different: the local
authentication/authorization model is an optional compatibility profile. It
may intentionally diverge from Neo4j's privilege grammar, but its behavior must
be documented and tested locally; that divergence must not fail the core
Cypher/Bolt gate.

The supported vector contract is `db.index.vector.queryNodes(name, k, vector)`
and its relationship equivalent, with deterministic small fixtures, COSINE and
EUCLIDEAN metrics, valid unique IDs, non-increasing scores, and missing
embeddings excluded. Unquantized results must match the exact oracle
(`(1 + cosine) / 2` and `1 / (1 + squared-L2)`) within `1e-5`, including
top-k order. The harness covers `k=1`, oversized `k`, empty indexes, missing
vectors, and invalid query dimensions. Neo4j is a versioned reference, not a
byte-for-byte golden for ANN internals.

Quantized HNSW is approximate: required CI checks valid IDs, monotonic scores,
and recall@5 >= 0.80 against the exact oracle, while recording measured
score/order differences and the Neo4j version. Binary and inner-product
profiles remain explicit capability gaps when Community does not expose them.

Accordingly, older references to Enterprise/JMX parity are historical context
only. Privilege/role behavior is classified **optional profile**, while
clustering and metrics are **not applicable** to this product scope.

## Normative product contract

The statuses below are normative. Every `SUPPORTED` or `PARTIAL` entry names a
CI test; a feature must not be promoted without a reproducible test and an
explicit acceptance invariant.

| Capability | Status | Acceptance evidence |
| --- | --- | --- |
| Embedded database open/close and committed graph persistence | `SUPPORTED` | `go test ./internal/storage ./internal/db`; `TestDurableRecoverAfterCrash` |
| ACID commit ordering and WAL checksum recovery | `PARTIAL` | `operations/durability-contract.md`; blocking `tests/gates/durability/recovery_gate.sh` runs `TestCrashAfterConfirmedCommit`, `TestCrashAfterWALBeforePublish`, `TestCrashAfterMassImportWAL`, `TestCrashDuringRecoveryReplaysCompleteWAL`, `TestCrashAfterCheckpointRename`, `TestWALCrashAfterRotationRecoversPrefix`, `TestCommitInjectedWALSyncFailureDoesNotPublishOrRecover`, `TestInvalidCommitDoesNotLeaveRecoverableWAL`, `TestSingleFileInvalidCommitDoesNotLeaveRecoverableFrame`, `TestWALInjectedWriteENOSPCRollsBackFrame`, `TestCheckpointInjectedFsyncFailurePreservesPreviousSnapshotAndWAL`, `TestConcurrentWritersAndReaders`, `TestIntegrityDetectsCorruptWAL`, `TestIntegrityAllowsTornFinalWAL`, `TestRecoveryFailsClosedOnInvalidMutationPayload`, `TestWALCorruptOlderSegmentFailsClosed`, `TestChaosTornWALAppendRecovery`; blocking `tests/gates/durability/host_tmpfs_gate.sh` verifies real isolated-tmpfs ENOSPC and post-failure integrity; hardware/kernel `fsync` failure remains unverified |
| Crash-safe checkpoint and torn snapshot fail-closed behavior | `SUPPORTED` | `TestChaosCheckpointRenameWindowRecovery`, `TestChaosCorruptSnapshotFailsClosed`, `TestCheckpointInjectedENOSPCPreservesPreviousSnapshotAndWAL` |
| WAL segment rotation and replay | `SUPPORTED` | `TestWALSegmentRotation`, `TestWALInjectedRotationFailureLeavesPriorSegmentsIntact`, `TestWALInjectedSegmentOpenFailureRestoresWriter`, `TestWALCrashAfterRotationRecoversPrefix`, `TestWALTornTailIsTruncatedBeforeRetry`, `TestWALResetSyncsAndStartsFreshLog`, `TestChaosTornWALAppendRecovery` |
| Persistent transaction/snapshot size limits | `SUPPORTED` | `TestOversizedMutationIsRejectedBeforeWAL`, `TestSingleFileOversizedMutationIsRejectedBeforeAppend`, `TestOversizedSnapshotIsRejectedBeforeReplace`; defaults are 64 MiB per transaction payload and 1 GiB per snapshot, with explicit overrides |
| Single-writer process ownership | `SUPPORTED` | Advisory database lock rejects concurrent open and releases on close; `TestDatabaseLockPreventsConcurrentOpenAndReleasesOnClose` and subprocess proof `TestDatabaseLockWorksAcrossProcesses` |
| Single-file database format | `PARTIAL` | `operations/single-file-format.md` defines v2 layout/policy and v1→v2 migration; `DB.Open`/`DB.OpenSingleFile` and `.gqlite` CLI paths use `storage.SingleFileStore`; CRC-protected snapshot/WAL/metadata records, fsync-before-publish, atomic checkpoint compaction, validated backup/restore, subprocess crash recovery, torn-tail recovery, concurrent writer/reader recovery, injected commit-sync and checkpoint write/fsync failure preservation (`TestSingleFileCommitSyncFailureDoesNotLeaveRecoverableFrame`, `TestSingleFileCheckpointInjectedWriteFailurePreservesState`, `TestSingleFileCheckpointInjectedSyncFailurePreservesState`, `TestSingleFileCrashAfterCheckpointRename`), embedded Cypher/Bolt and full-text/vector catalog tests (`TestOpenAutomaticallySelectsGqliteBackend`, `TestSingleFileV1MigratesToV2`, `TestOpenSingleFilePersistsCypherAndSchemaMetadata`, `TestOpenSingleFilePersistsFulltextAndVectorCatalogs`, `TestRestoreSingleFileRoundTrip`, `TestBoltAgainstSingleFileDatabase`, `TestSingleFileCommitRecoveryAndCheckpoint`, `TestSingleFileConcurrentWritersAndReaders`, `TestSingleFileCrashAfterSyncRecoversCommit`, `TestSingleFileMetadataSurvivesCheckpointAndReopen`, `TestSingleFileBackupAndValidatedRestore`, `TestNativeBackupArchiveRoundTrip`, `TestSingleFileTornTailIsRecovered`, `TestSingleFileCorruptionFailsClosed`, `TestSingleFileFutureVersionFailsClosed`); future-version compatibility remains required |
| Online snapshot/backup and validated restore | `PARTIAL` | `operations/backup-format.md`; `DB.Backup`, native `.gqlite` backup/restore, deterministic versioned `.gqlb` archive with SHA-256 manifest, staged directory restore with atomic publish, refusal to overwrite existing destinations, `gql backup`, `gql restore`, `TestBackupIsCheckpointedAndIntegrityChecked`, `TestOnlineBackupDuringConcurrentWrites`, `TestSingleFileOnlineBackupDuringConcurrentWrites`, `TestRestoreArchiveRejectsManifestMismatch`, `TestRestoreArchiveRejectsUnsafePaths`, `TestRestoreArchiveCleansStagingOnExtractionFailure`, `TestArchiveOperationsRefuseExistingDestinations`, `TestRestoreArchiveRejectsUnsupportedVersionsWithoutOutput`, `TestRestoreSingleFileRoundTrip`, `TestVersionedNativeBackupFixtureRestores`, `TestNativeBackupArchiveRestoresLegacyNativeV1`; the locked current-v2 fixture is a forward-compatibility anchor, while a historical release-to-release producer matrix remains required |
| Automatic on-disk format migrations | `PARTIAL` | `TestV1SnapshotMigratesToV2OnOpen` validates atomic v1→v2 snapshot migration, `TestV1SnapshotMigrationFailureLeavesSourceUntouched` verifies a failed pre-publish migration leaves the source byte-identical and retryable, and `TestV1SnapshotMigrationPostRenameFailureLeavesValidV2` verifies a post-rename directory-sync failure leaves a valid v2 snapshot that reopens; future format versions remain required |
| Schema catalog migrations | `PARTIAL` | Legacy JSON-array constraint, range/text, full-text, and vector catalogs migrate atomically to versioned envelope v1 on open; `TestLegacySchemaCatalogsMigrateToVersionedEnvelope` and `TestFutureSchemaCatalogVersionFailsClosed` |
| Directory-backed application schema migrations | `UNSUPPORTED` | The migration runner intentionally rejects non-`.gqlite` paths; no live directory-backed migration API is declared or gate-tested |
| `inner_product` vector similarity | `EXTENSION` | `TestSearchVectorUsesRequestedMetric`, `TestSearchVectorUsesRequestedMetricAcrossCachedTopologies`, and `tests/differential/neo4j/python/vector_score_parity.py` capability probe; Neo4j Community rejection is reported as `KNOWN GAP`, while GrafQLite's native ranking remains locally tested |
| Embedded Cypher subset | `PARTIAL` | Strict TCK and differential corpus; unsupported syntax remains explicitly listed |
| Optional Bolt compatibility endpoint | `SUPPORTED` | `TestBoltAgainstSingleFileDatabase`, `TestBoltAuthentication`, `tests/differential/bolt/test_tls.sh`, Python/JavaScript driver interop, and the blocking differential CI jobs |
| Bolt/TLS/auth credential durability | `PARTIAL` | `TestBoltAuthentication`, `TestAuthCatalogPersistenceFailureIsReturned`, `tests/differential/bolt/test_tls.sh`, `tests/gates/security/bolt_security_gate.sh`, and CLI non-loopback bind guard; credential catalog writes use temp-file fsync, atomic rename, and directory fsync; certificate rotation and broader deployment policy remain operational concerns |
| Deterministic result/order semantics | `PARTIAL` | `operations/determinism-contract.md`; differential corpus, `TestRepeatedOrderedQueryResultsAreDeterministic` (4096 nested-list rows repeated 8 times and after reopen, plus four unordered scans), `TestDeterministicResultsCoverGraphAndTypedValues` (nodes, relationships, paths, temporal/spatial values, nested maps/lists and null), `TestInMemoryScansAndNeighborsAreDeterministic`, `TestMarshalMutationsIsDeterministicForPropertyMaps`, and deterministic storage tests; broader benchmark-scale coverage remains required |
| Schema migrations | `PARTIAL` | Native `.gqlite` only: `MigrateSingleFileSchema` validates contiguous DDL-only migrations, creates a pre-migration backup, applies on a copy, checks graph invariants/integrity, and atomically replaces the source; `TestMigrateSingleFileSchemaAppliesDDLAndKeepsBackup`, `TestMigrateSingleFileSchemaFailureLeavesSourceUntouched`, `TestMigrateSingleFileSchemaRejectsDataWrites`; user-authored Cypher migration commands and directory-backed migrations remain unsupported (`TestUserSchemaMigrationCommandsRemainUnsupported`) |
| Release/versioning and migration policy | `PARTIAL` | `versioning-policy.md`; blocking `tests/gates/compatibility/version_matrix_gate.sh` runs v1→v2 migration, future-format rejection, legacy catalog migration, native/archive round trips, manifest rejection, and schema-migration success/failure/data-write cases; cross-platform replacement and broader live/deployment orchestration remain required |
| Performance regression thresholds | `SUPPORTED` | `internal/perf/perf_test.go` covers lookup, traversal, multi-hop, aggregation, import/restore, concurrent reads, vector search, Cypher lookup/aggregation, and deterministic unordered Cypher scans; `tests/gates/performance/benchmark_gate.sh` enforces versioned ns/op ceilings in CI |
| Fuzz smoke targets | `SUPPORTED` | `tests/gates/fuzz/fuzz_gate.sh` runs bounded parser, PackStream, WAL recovery, and single-file recovery fuzz targets in CI; long-duration campaigns remain future hardening |
| Roles/privileges compatibility profile | `EXTENSION` | `TestRoleCapabilityHierarchy`, `TestAuthenticatedDynamicTokenAuthorization`, `TestBoltRoleAuthorization`, and local auth tests; policy may intentionally diverge from Neo4j and is excluded from core parity |
| Clustering, JMX/metrics and Enterprise management | `OUT OF SCOPE` | No product or CI target for these surfaces; scope audit is enforced by `tests/gates/compatibility/gap_matrix_gate.sh` |

| Area | Current evidence | Status | Next gap / acceptance evidence |
| --- | --- | --- | --- |
| Cypher core (`MATCH`, `WITH`, `UNWIND`, subqueries) | Pinned openCypher TCK: 220 feature files, 3,897 scenarios, 0 failed, 0 skipped; correlated `CALL { ... }`, variable-length path and differential regressions | `PARTIAL` (pinned TCK + covered subset) | Keep the strict gate green while expanding Neo4j-specific coverage |
| Results, errors and notifications over Bolt | `tests/interop/python/interop_python.py`, `tests/interop/typescript/interop_ts.ts`, 127-case differential corpus with ID-independent node/relationship property snapshots, typed Bolt 5 temporal/spatial values and status notifications; cross-version notification normalization documents Neo4j 5.20 `01N42` vs newer `01N51`, version-gated `01N00` deprecation output, and version/configuration-dependent `01G11` null-elimination warnings; Python and JavaScript official-driver interop gates; explicit schema, spatial argument, invalid-timezone, invalid-date, epoch precision, unsupported local-epoch and timezone-offset error-code regressions, including unsupported multi-type range-index syntax; same-statement CREATE/MERGE relationship types are excluded from false missing-type warnings; same-session `FAILURE → RESET → RUN` recovery is covered by `TestBoltSessionRecoversAfterFailure`; post-FAILURE `RESET` recovery now acknowledges with Bolt `SUCCESS` like Neo4j; `SHOW CURRENT USER` and its `YIELD` projection match the Community result shape; namespaced `point.distance()`, CRS/dimension mismatch null semantics, geodesic WGS84 2D/3D distance with differing altitudes, and antimeridian handling; dynamic relationship-type lists are evaluated with Neo4j's single-type/unsatisfiable semantics; null dynamic-token errors preserve Neo4j's TypeError surface; temporal epoch nanosecond/microsecond overrides, unsupported epoch fields, missing-hour validation, mutually-exclusive epochs, and unknown-map-field argument errors match Neo4j; `duration.inSeconds/inDays/inMonths` two-temporal-argument contracts and syntax errors for unsupported overloads; `date.dayOfWeek`/`datetime.dayOfWeek` accessors and epoch function constructors | `SUPPORTED` (120/120 applicable cases passed locally against Neo4j 5.20, 5.22, and 5.24; all 127 passed against 5.26; seven dynamic-token cases are explicitly capability-gated, not silently ignored) | Keep green when adding newer matrix versions |
| Scalar / nested Bolt values | `internal/bolt/value_test.go`, PackStream tests, typed differential corpus (INTEGER/FLOAT/BOOLEAN/NULL distinctions, numeric limits and overflow promotion, rejected list-valued `sum/avg` arguments, integer/float division and mixed arithmetic, `avg`/`min`/`max`/`stdevp`, `count(null)`, `collect(DISTINCT)`, nested maps/lists, nested parameter projection, map/list rewrite, map projection, path functions, `COUNT {}`, null-property removal, TypeError) | `SUPPORTED` (127-case corpus) | Expand numeric-limit and nested mutation corpus |
| Temporal and spatial values | temporal fidelity tests, typed Bolt values, Bolt 5 UTC temporal tags, differential corpus including IANA zones, compact forms with named-zone offsets, nanoseconds, signed durations, epoch seconds/millis maps with exact integer precision, date/time/localdatetime/duration map constructors, invalid calendar dates, unsupported local epoch maps, offset/zone consistency and 3D/SRID points; numeric/named CRS and `crs`/`height` validation for 7203/9157/4326/4979; 3D `point.distance()`, geodesic WGS84 2D/3D distance including varying altitudes and antimeridian handling, and CRS mismatch null semantics; additional 7203, Asia/Kolkata, Asia/Kathmandu and Pacific/Apia cases; deterministic Europe/Rome DST transition and overlap cases; named cartesian/WGS84 2D/3D CRS and invalid named-dimension errors; ambiguous named-zone map constructors now choose Neo4j's earlier DST offset; epoch nanosecond/microsecond overrides, unsupported epoch fields, missing-hour validation, mutually-exclusive epochs, and unknown map-field errors; `duration.inSeconds/inDays/inMonths` two-temporal-argument contracts; `date.dayOfWeek`/`datetime.dayOfWeek` accessors and epoch function constructors; unknown-timezone rejection and syntax/argument error mapping | `SUPPORTED` (120/120 applicable cases pass Neo4j 5.20/5.22/5.24; 127/127 pass 5.26; dynamic-token cases are capability-gated at 5.26) | Add remaining temporal zones and spatial CRS edge cases |
| Writes, transactions and concurrency | Bolt transaction tests, TCK side effects, differential corpus, `transaction_parity.py` explicit commit/rollback parity, atomic rollback checks, `TestConcurrentUniqueConstraintWritesHaveSingleWinner` under `go test -race`, MVCC snapshot/reader-writer tests, deep-clone isolation regressions for labels/properties/vectors/structure, `TestCommitTxRebasesConcurrentPropertyDeltas`, `TestCommitTxRebasesConcurrentNumericIncrements` with WAL recovery, relationship-ID rebase coverage in `TestCommitTxRebasesConcurrentRelationshipCreates`, and CI `concurrency_parity.py` covering unique-winner, disjoint commits, serialized same-node property writes, concurrent read-modify-write increments, shared-endpoint relationship writes, and structural delete versus property-write conflicts | `SUPPORTED` (transaction and concurrency parity pass on fresh Neo4j 5.24; race-free covered subset; additive property rebasing and WAL recovery now match Neo4j's 8/8 increment result; critical MVCC clone finding F-001 closed) | Expand concurrent locking/serialization cases beyond property/relationship/delete conflicts and uniqueness |
| Indexes and constraints | Persisted single-property range and text indexes for nodes and relationships (`CREATE/DROP INDEX`, `CREATE TEXT INDEX`, `SHOW INDEXES`, `SHOW RANGE INDEXES`, `SHOW TEXT INDEXES`) backed by the graph label/property index; automatic node/relationship token lookup indexes with `SHOW LOOKUP INDEXES`; persisted single and composite node uniqueness, relationship-property uniqueness, node-property-existence, relationship-property-existence, scalar/list and temporal/spatial type constraints plus arbitrary-property-list node-key constraints (`CREATE/DROP CONSTRAINT`, `SHOW CONSTRAINTS`) with atomic enforcement and restart tests; persisted full-text indexes for nodes and relationships plus node and relationship vector indexes and query procedures (`db.index.fulltext.queryNodes`, `db.index.fulltext.queryRelationships`, `db.index.vector.queryNodes`, `db.index.vector.queryRelationships`) and schema parity coverage, including multi-label full-text indexes, multi-type relationship indexes, vector dimensions/similarity/quantization/HNSW options, index-scope filtering by label/type/property, full-text `skip`/`limit`/query-analyzer options, English stemming for node and relationship indexes and stopwords, complete German/French/Italian/Spanish Snowball stopword catalogs with differential comparison, localized light stemming, token-boundary semantics across the catalogued analyzers, Lucene-compatible absolute BM25 TF/IDF scores for all catalogued analyzers with quantized field-length norms, whole-token `classic`/`stop` analyzer semantics, `fulltext.eventually_consistent` metadata, analyzer negotiation via `db.index.fulltext.listAvailableAnalyzers()` with English/standard stopword catalog parity, and `standard`, `standard-no-stop-words`, `classic`, `stop`, `simple`, `keyword`, `whitespace`, and `unicode_whitespace` analyzers; vector cosine score transform `1 - distance/2` and Euclidean score contract; Lucene-compatible 7-bit scalar vector quantization with quantiles, clipping, corrective offsets, cosine/L2 ordering and scores; `schema_parity.py` and `vector_score_parity.py` probe property-type, HNSW, relationship-vector, composite uniqueness, relationship uniqueness, relationship range/text indexes, relationship-existence, eventual-consistency, and deterministic vector score capabilities explicitly | `PARTIAL` (Neo4j Community targets reject property-type and relationship-existence constraints as Enterprise-only; 5.20/5.22 also reject HNSW settings; 5.26 Community accepts only COSINE/EUCLIDEAN vector similarity, so inner-product support is a gql extension; Community may omit eventual-consistency metadata; explicit scalar quantization capability is probed while ANN score parity is a measured gap, and Neo4j default-profile HNSW behavior and binary/inner-product quantized scoring remain distinct) | Enterprise-edition constraint parity, default-profile HNSW parity, explicit scalar ANN score parity, binary quantized score parity, temporal timezone/type edge cases, additional vector configuration and Neo4j error/planner parity |
| Procedures and administration | procedure tests, typed live-registry signatures, descriptions, administrative flags and `option` metadata in `SHOW PROCEDURES`, `SHOW DATABASES`, `SHOW INDEXES`, `SHOW CONSTRAINTS`, and specialized schema views with `YIELD/WHERE/RETURN/ORDER BY` projections, aliases, and normalized `IN`/equality filters, `procedure_parity.py` covering thirty-one common procedures with ordered argument/output signature-shape comparison, authenticated `admin_parity.py` for `SHOW CURRENT USER` and `SHOW USERS` Community projections, persistent `db.info`/`dbms.info` metadata, `db.ping`, `db.awaitIndex`, `db.awaitIndexes`, authenticated `dbms.showCurrentUser` with Community-compatible null role metadata, empty-capability `dbms.listCapabilities`, filtered `dbms.listConfig`, instance-wide live `dbms.listConnections`, `db.stats.retrieve/retrieveAllAnonymized/status/collect/stop/clear`, and idempotent `db.clearQueryCaches`, node/relationship full-text and node/relationship vector query coverage, node/relationship schema-property introspection, node/relationship vector-property setters, and analyzer catalog, `dbms.components()`, authenticated standalone and managed `SHOW DATABASES`, Neo4j-shaped `SHOW TRANSACTIONS` columns/current-row and transaction-ID filtering, multi-session registry, Bolt `DURATION` elapsed-time contract, and real Bolt `TERMINATE TRANSACTION[S]` rollback/error behavior for literal and parameter/list IDs through `TestTerminateExplicitTransactionOverBolt` and focused admin regressions, `db.Manager` persistent catalog, `serve-root`, persistent `CREATE/DROP ALIAS` routing, Bolt 5 entity encoding and `database_selection_parity.py` (explicit database selection plus matching `DatabaseNotFound` code), end-to-end `CREATE/DROP DATABASE`, `ALTER DATABASE ... SET ACCESS READ ONLY/READ WRITE` with persisted enforcement, Neo4j-aligned `reader`/`editor`/`publisher`/`architect`/`admin` capability hierarchy for data writes, schema inspection, and schema management, static-token editor/publisher name-management checks, role-aware authorization driven by live procedure `admin` metadata and combined-role regressions, CLI admin/reader/writer credentials with same-principal role composition, `TestBoltAuthentication`, `test_tls.sh`, differential notifications, Bolt export/import and official Neo4j dump parity | `PARTIAL` (database selection/lifecycle parity passes on fresh Neo4j 5.24 and gql; `test_tls.sh` and Bolt export/import also pass against fresh Neo4j 5.24; named-database creation, persistence, routing, aliases, isolation, recoverable drop, access-mode lifecycle, role enforcement, same-principal role composition, statistics contracts, SHOW TRANSACTIONS current/multi-session/elapsed-time shape and ID filtering, explicit-transaction termination/rollback, parameter/list termination, cooperative cancellation checks at clause, matcher, variable-length traversal, streaming-aggregate, vector-seek, full-text/vector procedure, and custom-procedure ABI boundaries, and common procedure behavior covered; parameter-resolved dynamic-token authorization is covered through dedicated role/Bolt tests; recovery/status and notification semantics verified through dedicated gates) | full Neo4j statistical data/JMX parity, expression-derived dynamic-token privilege semantics, and user/role privilege administration |
| CI compatibility matrix | `.github/workflows/ci.yml`: explicit `unit-tests` gate (`go test -count=1 ./...`), race matrix, strict TCK, blocking Neo4j 5.20/5.22/5.24/5.26 differential jobs, Python/JavaScript driver interop, schema/procedure/concurrency/explicit-transaction/database lifecycle parity, authenticated gql/Neo4j endpoints, official-dump parity, and native `.gqlite` CLI exec/query/check/backup/restore smoke | `SUPPORTED` (blocking full-suite, race, TCK, four-version differential, two-driver interop, transaction/concurrency/admin parity, dump parity, and native single-file smoke gates) | Add newer Neo4j releases when their Docker images are available; retain all parity jobs as required checks |

## Strict gates

1. The TCK job must report `failed: 0` and `skipped: 0`.
2. The differential job must report `failed=0`, retain at least 127 cases, and print any capability-gated cases as `not_applicable`; its normalizer preserves Bolt scalar/container types, so INTEGER/FLOAT/BOOLEAN/NULL differences cannot be hidden by host-language equality.
3. A newly supported feature must add a focused regression test and update the
   relevant row above.
4. `tests/gates/compatibility/gap_matrix_gate.sh` rejects unknown statuses and any
   `SUPPORTED`/`PARTIAL` row without recognizable CI/test evidence; all five
   normative statuses must remain represented.

The current differential corpus is 127 cases: unsupported administration
commands verify Neo4j's stable
`Neo.ClientError.Statement.UnsupportedAdministrationCommand` surface.

Dynamic label and relationship-type expressions using `$(variable)` are now
supported for `CREATE`, `MATCH`, `SET`, and `REMOVE`. Their values are
evaluated per row, including list-valued labels, static scan/index shortcuts
are bypassed safely, and editor authorization rejects introducing dynamic
schema tokens without publisher privileges.

The embedded `ExecParams` API accepts both PackStream-shaped `[]any` lists and
native Go `[]string` lists for dynamic labels and relationship types. The
native path has focused regressions because it is not observable through Bolt,
where the driver decoder always produces the PackStream-shaped representation.

## Measured full-text update

`tests/differential/neo4j/python/fulltext_parity.py` is now a blocking CI gate for German,
French, Italian, and Spanish localized analyzers. Its corpus verifies the
Neo4j match set and ranking order for light stemming, diacritic normalization,
and representative stopwords from the full Snowball catalogs. The catalogs
are embedded in gql; the Apache Lucene source tree is used only as an offline
oracle (tested against commit `1160d3c8a256ee967b16df7e9e26ec39da3aea01`).
`procedure_parity.py` now compares the complete localized stopword sets
against Neo4j as a blocking assertion.
The gate compares absolute Lucene BM25 scores for the standard, German,
French, Italian, and Spanish analyzers. The runtime stays self-contained: the
score formula, stopword-filtered field statistics, and quantized field-length
norm are implemented locally.

Historical JMX object-name fixtures, if retained, are optional regression
evidence only. They are not part of the compatibility contract, are not
required by CI, and cannot block the Community Cypher/Bolt goal. Full JVM bean
enumeration remains outside the self-contained runtime scope.

The public Bolt export/import gate now round-trips supported property values
including primitive lists, 3D points, nanosecond datetimes and durations. Bolt
5 UTC temporal tags (`I`/`i`) are normalized on input alongside the legacy
offset/zone tags (`F`/`f`), including when nested in parameter maps.

A fresh Neo4j 5.26 Community fixture was also exercised through the complete
schema, full-text, common-procedure, authenticated-administration, transaction,
and concurrency gates. All passed; the only reported differences were the
edition/version capability gaps listed above (Enterprise constraints,
eventual-consistency metadata, and vector quantization extensions).

The official `movies-50.dump` fixture was additionally loaded with
`neo4j-admin`, mirrored through Bolt into gql, and compared over 13 generated
queries; the dump parity gate passed with identical results.

`db.stats.retrieve('GRAPH COUNTS')` now receives the persisted schema catalog
and reports token-lookup, range/text, full-text/vector index metadata and
constraint metadata instead of placeholder empty lists. Full JVM/system
statistics remain outside the self-contained scope. A live Neo4j 5.26 probe
also confirms that `META.system` contains JVM/OS/memory fields and that
`QUERIES` contains historical execution plans; gql intentionally exposes only
the stable catalog counters and lifecycle/status contract, so these fields are
tracked as a measured gap rather than normalized away.

The authenticated Bolt server now supports the Community user-management
subset `SHOW USERS`, `CREATE USER`, `ALTER USER ... SET PASSWORD/STATUS`,
`DROP USER`, `GRANT ROLE`, and `REVOKE ROLE`, with live role changes reflected
on already-open sessions, reader-role enforcement for reads, password-change-
required state, suspension/reactivation, concurrent access protection,
restart/login coverage, and tests for authentication visibility.
User administration is deliberately unavailable on an unauthenticated server
and cannot remove the last user; `ALTER CURRENT USER SET PASSWORD FROM ... TO
...` now clears the required-change flag and gates other queries until it is
completed. A live Neo4j Community 5.26 probe confirms that `GRANT ROLE` itself
is an `UnsupportedAdministrationCommand`, so dynamic-token privilege behavior
cannot be differentially validated on that edition; local gql role tests cover
the configured reader/editor/publisher hierarchy. External auth providers and
granular Enterprise privileges remain outside this tranche.

Dynamic token authorization is now parameter-aware for the local role model:
an `editor` may use a dynamic label or relationship type when a scalar/list
parameter resolves entirely to already registered schema tokens, while new,
null, non-string, expression-derived, or otherwise unknown tokens still
require `publisher`. Parameter-only dynamic expressions are covered as the
accepted known-token path; expression-derived tokens, including function
calls such as `trim($label)`, remain conservatively publisher-only. This is
covered by `TestRoleCapabilityHierarchy`,
`TestAuthenticatedDynamicTokenAuthorization`, and the Bolt parameter
normalization path; Neo4j Community does not expose the
privilege-management commands needed for a complete cross-engine privilege
differential, so remaining privilege edge cases stay edition-gated.

`test_tls.sh` now starts an authenticated TLS endpoint, verifies a successful
`bolt+ssc` login and asserts that incorrect credentials return
`Neo.ClientError.Security.Unauthorized`; the TLS gate therefore covers
encryption and authentication together rather than encryption alone.

Generic `DROP INDEX name` is also verified for full-text and vector indexes,
matching Neo4j's schema DDL; type-specific `DROP FULLTEXT INDEX` and `DROP
VECTOR INDEX` remain supported as well.

The typed differential corpus found and closed three aggregation mismatches: gql
now returns an integer for `sum()` over integer inputs, matching Neo4j, while
mixed numeric input remains floating-point; integer overflow promotes to
floating-point instead of wrapping; list-valued `sum/avg` arguments are
rejected with the Neo4j-compatible syntax error. The corpus is currently
127/127. The same corpus also covers mutation, path, deletion, entity functions,
map projections, comprehensions, count subqueries, and notification
edge cases, planner `USING INDEX`/`USING SCAN`/`USING JOIN` hints, and
same-statement `CREATE`/`MERGE` relationship types.

The concurrency gate now also covers eight simultaneous `MERGE` operations
under a uniqueness constraint: all clients succeed and both engines converge
to one node, with the `ON CREATE` side effect applied once.

The native ANN cache now keeps a separate HNSW topology per metric and requested
`M`/`efConstruction`. `SearchVector` therefore honors cosine, L2, and
inner-product queries instead of reusing a cosine topology for every request,
and does not reuse a topology built with different HNSW settings. Focused
regressions check ranking and distance values for all three metrics on both
memory and disk-backed engines, plus distinct custom HNSW cache keys in
`internal/diskstorage/engine_vectors_test.go`.
`vector_score_parity.py` now checks node and relationship deterministic
scores, including Neo4j-compatible Euclidean scores (`1 / (1 + squared distance)`) alongside
cosine on explicit unquantized indexes. It also probes Neo4j's default-quantized
profile and records approximate score/order divergence as a visible known gap.
The schema layer accepts and persists the newer
`vector.quantization.type` values (`none`, `scalar`, and `binary`) as a
forward-compatible extension; Neo4j 5.26 Community rejects this option as
unrecognized, and `schema_parity.py` now probes and records that edition/version
difference explicitly. Explicit scalar quantized cosine and
Euclidean procedure scores use a local Lucene-compatible 7-bit quantizer;
Neo4j's version/HNSW-dependent scalar scores, the default HNSW profile,
binary, and inner-product quantized scoring remain explicit gaps.
The implementation target is pinned to the Apache Lucene source at commit
`1160d3c8a256ee967b16df7e9e26ec39da3aea01`: scalar scoring requires segment
quantiles, 7-bit quantization and corrective offsets, so a naive byte cast is
not accepted as local scoring evidence. Neo4j 5.26 exposes
version/HNSW-dependent scores for its default profile, which remains a
separate measured differential gap.

The fresh Neo4j 5.26 matrix fixture for the five-vector probe returns cosine
explicit-scalar scores `[1.0, 0.8535534, 0.8216414, 0.7203654, 0.5]`, while
gql returns `[1.0, 0.8532290, 0.6959193, 0.6226504, 0.5]`; Euclidean also
changes the top-two order. Unquantized cosine/euclidean node and relationship
scores remain exact. These values are diagnostic evidence, not a relaxed
acceptance threshold.

The same vector gate probes `inner_product` as a separate schema capability:
Neo4j 5.26 Community rejects that similarity function, while gql accepts it
as a native extension. The harness reports this as `KNOWN GAP` and does not
pretend that score parity was evaluated for a schema Neo4j did not create.

### Measured constraint update

gql now implements persisted relationship-property-existence constraints (`CREATE CONSTRAINT ... FOR ()-[r:TYPE]-() REQUIRE r.property IS NOT NULL`) with atomic enforcement, restart persistence, and `SHOW CONSTRAINTS` metadata. The schema differential gate verifies the capability explicitly: the Neo4j 5.26 Community target rejects it as Enterprise-only, while gql supports it, so this remains a known edition gap rather than a gql implementation gap. The same gate continues to classify Neo4j Community property-type constraints as Enterprise-only.
