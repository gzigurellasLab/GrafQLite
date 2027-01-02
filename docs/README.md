# GrafQLite documentation and developer guide

This document is the detailed guide for product behavior, local operation,
performance, and release checks. Keep normative contracts in
`docs/compatibility/`, and review history in `docs/reviews/`. CI run results
remain in GitHub Actions; distributable release artifacts are built separately.
The root `README.md` is the user-facing entry point; this document contains the
deeper operational and verification detail.

For user-facing workflows, start with the [getting started
guide](getting-started.md). The focused [CLI reference](cli.md),
[serving and web editor guide](serving.md), [guide for clusters](clustering.md),
[metrics for monitoring](metrics.md),
[HTTP API](http-api.md), [MCP integration guide](integrations/mcp.md),
and [Go SDK guide](sdk.md) cover the main ways to use GrafQLite without reading
the developer contracts first.

## Repository conventions

- `tests/gates/` contains blocking CI or release gates. A gate is deterministic,
  executable, and referenced by `.github/workflows/ci.yml`.
- `tests/differential/` contains comparisons against an external reference,
  currently Neo4j. Its Python drivers live under `neo4j/python/`; official dump
  loaders live under `neo4j/dumps/`; Bolt-specific checks live under `bolt/`.
- `tests/interop/` contains direct driver interoperability smoke tests, split by
  `python/`, `typescript/`, and `shell/`.
- Fixtures are input data checked into a clearly named `fixtures/` or
  `testdata/` directory. Generated dumps and reports are local output, not
  fixtures, unless they are deliberately promoted into a release asset.
- `tools/` is for developer utilities and bootstrap helpers; it is not a CI
  gate. CI results are retained in GitHub Actions, while distributable release
  artifacts are limited to the final binaries.

## Layout

| Area | Purpose |
| --- | --- |
| `docs/compatibility/` | Stable compatibility, format, durability, determinism, and release contracts |
| `docs/reviews/` | Completed review records and verification notes |
| `tests/gates/` | Blocking CI/release checks |
| `tests/differential/` | Neo4j/reference comparisons and dump parity |
| `tests/interop/` | Python/TypeScript/Shell driver smoke harnesses |
| `tools/` | Local-only utilities and bootstrap scripts |
| `pkg/grafqlite/` | Supported public Go SDK |

## Product guide

`GrafQLite` is an embedded Go property-graph database with a Cypher query
engine, durable snapshot/WAL storage, an optional Bolt compatibility endpoint,
MCP integration, and a small public Go SDK at `pkg/grafqlite`. The product
contract is deliberately narrower than universal Neo4j parity: the supported
subset and every known divergence are tracked in the [compatibility gap
matrix](compatibility/gap-matrix.md). The active implementation goal includes
the matrix's evidence-backed compatibility requirements; reconcile historical
“missing” lists against current code and tests. Preserve the native single-file
workflow first: opening, querying, backup, restore, and recovery of one
`.gqlite` file must not depend on a manager/catalog. Multi-database and
administration features are optional compatibility layers over independent
files, and so is a [cluster](clustering.md) of several servers.
Prioritize implementation by value to the standalone product while keeping
each additional compatibility claim explicit and tested.

## Product contract

The 1.0 target is a predictable embedded database with:

- native single-file `.gqlite` storage, ACID transactions, crash recovery, and
  no required server process;
- deterministic `check`, snapshot, online backup, restore, and DDL-only schema
  migration workflows;
- optional Bolt/TLS/authentication compatibility for clients that need it;
- a declared Cypher subset verified by strict openCypher TCK and versioned
  Neo4j Community differential tests;
- reproducible performance ceilings for common medium-sized graph workloads.

The durability guarantees, failure boundaries, deterministic result policy,
backup format, release gates, and versioning rules are normative in
[durability-contract.md](operations/durability-contract.md),
[determinism-contract.md](operations/determinism-contract.md),
[backup-format.md](operations/backup-format.md),
[release-readiness.md](compatibility/release-readiness.md), and
[versioning-policy.md](compatibility/versioning-policy.md). `PARTIAL` behavior,
intentional `EXTENSION`s, unsupported syntax, and physical runtime capabilities
outside the declared product scope are not silently promoted to compatibility
claims.

The research and related-work context is collected separately in
[research notes and references](research.md). Those references describe
design influences and possible future directions; they are not additional
compatibility claims.

## Build and verify

Requires Go 1.26.12 or newer, matching the `go` directive in `go.mod`, and
Node.js 22.12.0+, 24.x, or 26+ for the web editor. Run `./tools/doctor.sh` to
inspect the local environment, or `./tools/bootstrap.sh` to install locked
frontend dependencies and build the local CLI/assets.

Agents installing the executable for users can follow the dedicated
[binary installation runbook](../AGENTS.install.md). Developer setup remains
documented in this guide and `CONTRIBUTING.md`.

```sh
go build ./cmd/... ./internal/... ./pkg/...
go test ./cmd/... ./internal/... ./pkg/...
go vet ./cmd/... ./internal/... ./pkg/...
./check.sh backend       # Go-only verification
./check.sh frontend      # lint, typecheck, unit tests and asset freshness
./check.sh frontend-e2e  # frontend checks plus Playwright smoke tests
npm run build --prefix webapp
./check.sh fast   # quick local checks
./check.sh full   # race-enabled and integration checks
./check.sh coverage  # coverage gates only
./check.sh release   # full checks plus reproducible 1.0 release gates
TCK_FEATURES=/path/to/opencypher/tck/features TCK_STRICT=1 ./check.sh tck
```

The explicit Go package patterns keep `go` from discovering incidental Go
source shipped inside frontend dependencies under `webapp/node_modules/`.

The remote CI splits static checks, package-level race tests, coverage, smoke
tests, the strict openCypher TCK and disk benchmarks into independent jobs. The
package race tests run in parallel; `fast` and `full` remain convenient local
aggregate commands. `release` is a local preflight for all reproducible gates;
the Neo4j Community version matrix and strict TCK remain required CI evidence.

The optional openCypher TCK runner needs a checked-out feature directory:

```sh
go run ./cmd/tck /path/to/opencypher/tck/features
```

The runner exits non-zero when a feature cannot be parsed or a scenario fails.
Set `OPENCYPHER_TCK` when running the optional parser diagnostic test.
CI runs the official openCypher corpus in strict mode. In that mode every
scenario must execute: both `failed: 0` and `skipped: 0` are required.

## Neo4j dump parity

The interoperability harness can load the official Movies, Northwind,
StackOverflow, Recommendations, FinCEN, POLE, and Twitter v2 Neo4j 5 dump
archives, mirror them into gql through Bolt, and compare a generated Cypher
query corpus against both engines:

```sh
DUMP_PARITY=1 ./tests/interop/shell/test_interop.sh
# Or use an already-running Neo4j:
NEO4J_PARITY_URI=bolt://localhost:7687 NEO4J_PARITY_AUTH=neo4j:password \
  DUMP_PARITY=1 DUMP_PARITY_DATASETS=movies ./tests/interop/shell/test_interop.sh
```

The Docker path requires a runtime that can publish a host port. Archives are
loaded with `neo4j-admin database load` before extraction; this is separate
from gql's native snapshot format, which is not a Neo4j store archive.
Import batches are formed from their estimated Bolt wire size rather than a
fixed row count. The default payload budget is 7 MiB, leaving protocol margin
under Neo4j's 8 MiB message limit; tune it with `PARITY_MAX_BOLT_BYTES`, and
optionally cap rows with `PARITY_BATCH_SIZE`.

For a focused differential run against two already-running Bolt endpoints:

```sh
NEO4J_DIFFERENTIAL_URI=bolt://localhost:7687 \
GQL_DIFFERENTIAL_URI=bolt://localhost:7688 \
  ./tests/interop/shell/test_interop.sh
```

The corpus compares normalized rows, stable Bolt error codes (or error
classes), and node/relationship side-effect deltas. The tracked inventory and
acceptance gates are in [compatibility/gap-matrix.md](compatibility/gap-matrix.md).
It clears all nodes and relationships from both target databases before
running, so use disposable test databases only. Manual invocations must pass
`--allow-reset` explicitly; CI and the opt-in interop runner do so only for
their disposable fixtures.
For the standalone official-driver smoke test, set `GRAPHDB_PORT` when the
default Bolt port is already occupied, for example
`GRAPHDB_PORT=17696 ./tests/interop/shell/test_interop.sh`.
The CI matrix also runs the official Python and JavaScript Neo4j drivers against
each supported Neo4j version. `tests/differential/neo4j/python/procedure_parity.py` additionally
checks forty-five common catalog, schema, full-text, vector, operational, and
component procedures, including filtered `dbms.listConfig` metadata.
The same gate covers the `db.stats.*` lifecycle/statistics contracts and
`dbms.queryJmx()`'s callable surface. `go run
./tests/differential/neo4j/procedure_catalog_parity` additionally compares
every Neo4j 5.26 Community procedure name, full signature, and argument/return
metadata with the live GrafQLite registry; CI requires no missing names or
drift in signatures or metadata.
The direct-Bolt auth-rule authorization subset can be rerun against existing
Neo4j and GrafQLite endpoints with
`NEO4J_URI=bolt://localhost:17688 GQL_URI=bolt://localhost:17689 go run ./tests/differential/neo4j/auth_rule_parity`.
It uses unique temporary identities/rules and compares denied, granted, and
revoked lifecycle operations; it does not replace the broader Python auth-rule
projection corpus or close the full privilege action/resource audit.
The focused Cypher 25 temporal-pattern differential can be run against a live
Neo4j Enterprise 2026.09+ Bolt endpoint with
`NEO4J_URI=bolt://localhost:17688 go run ./tests/differential/neo4j/cypher25_temporal_parity`;
GrafQLite is opened from a temporary standalone `.gqlite` file by the harness.
The focused label-subtraction PROFILE differential uses the same Neo4j URI
default and starts GrafQLite on an isolated temporary standalone file:
`NEO4J_URI=bolt://localhost:17688 go run ./tests/differential/neo4j/planner_label_subtraction_profile`.
It compares result rows and per-operator rows/`dbHits`, and verifies that the
`Filter` retains the property predicate without repeating label predicates.
The 5.26 function-catalog comparison also requires every Neo4j function name
to exist, with exact signatures, descriptions, categories, and argument/return
metadata; GrafQLite-only extension functions are allowed.

Concurrent uniqueness semantics can be checked against the same two endpoints:

```sh
python3 tests/differential/neo4j/python/concurrency_parity.py \
  --neo4j bolt://localhost:7687 \
  --gql bolt://localhost:7688
```

The same public Bolt surface can be used for an export/import round-trip:

```sh
python3 tests/differential/neo4j/python/export_import_parity.py \
  --source bolt://localhost:7687 \
  --target bolt://localhost:7688
```

The check preserves labels, properties, relationship types and relationship
properties while treating internal entity IDs as transport-only values.

CI also runs `tests/differential/neo4j/dumps/test_dump_parity_container.sh movies`, which loads
an official Neo4j `neo4j-admin` dump and compares the generated query corpus
after importing the graph through Bolt into gql.

## Durability and recovery

The normative storage guarantees and their failure boundaries are defined in
[`operations/durability-contract.md`](operations/durability-contract.md).
The complete 1.0 release checklist is defined in
[`compatibility/release-readiness.md`](compatibility/release-readiness.md).

Each committed mutation is fsynced to the WAL before it is published to the
in-memory graph. `Checkpoint` writes and fsyncs a temporary snapshot, atomically
renames it, fsyncs the database directory, and only then removes the old WAL.
Commits go on meanwhile. A database gets a checkpoint on its own when its WAL has
more than 16 MiB and more than the snapshot. Closing a database closes its WAL; call
`DB.Close` when the process is finished with the database.

The snapshot and WAL directory are the database state. Back them up together,
and restore both as a unit. Recovery replays complete, checksum-valid WAL
frames after the snapshot and ignores a torn final frame.

Snapshot format v2 is current. Opening a valid v1 snapshot automatically
migrates it to v2 using a temporary file, fsync, atomic replace, and directory
fsync before WAL recovery continues. Schema catalogs likewise migrate legacy
JSON arrays to a versioned envelope on open and fail closed on unknown versions.
`grafqlite.DB.MigrateSchema` applies the versioned schema changes of an
application in one transaction, for both formats. See [the Go SDK](sdk.md).

For portable directory-backed exchange, `gql backup source.db backup.gqlb`
creates a deterministic versioned archive with a SHA-256 manifest, and
`gql restore backup.gqlb restored.db` verifies every file before extraction and
removes partial output on failure. Native `.gqlite` files have their own
validated backup/restore path described below; directory-backed mode remains
available for compatibility and migration workflows.

Release-hardening fuzz smoke targets are available through
`tests/gates/fuzz/fuzz_gate.sh`: they exercise arbitrary Cypher parser input,
PackStream values, WAL recovery, and native single-file recovery for bounded
five-second campaigns. Fuzz
errors are expected inputs; panics are failures. Longer campaigns remain
appropriate for scheduled jobs rather than the blocking smoke budget.

The durability gate includes WAL rotation, torn-WAL and torn-snapshot recovery,
checkpoint rename-window recovery, process death after a confirmed commit,
process death after WAL fsync but before in-memory publication, concurrent
writer/reader snapshot consistency, and an all-or-nothing 1,000-node bulk-import
crash window. These tests establish the current embedded directory-store
contract. The native single-file path has equivalent commit, checkpoint,
corruption, torn-tail, crash-recovery, metadata, backup, and restore fixtures;
cross-version promotion remains an explicit gap in the compatibility matrix.
The WAL test seam also injects write, fsync, and rotation failures and verifies
that a failed commit neither publishes nor becomes recoverable; OS-level disk
exhaustion and physical fsync failure remain environment-dependent gaps.
Checkpoint writes also have deterministic injected-`ENOSPC` and injected-`fsync`
tests: the prior snapshot remains byte-identical, the temporary file is removed,
and committed post-checkpoint WAL state remains recoverable. These are
reproducible fault models, not a claim that every real filesystem-full behavior
has been tested.

Persistent-size limits are finite and deterministic: a transaction payload
defaults to 64 MiB and a database/checkpoint file to 1 GiB. Oversized
transactions are rejected before WAL or single-file append; oversized
snapshots are rejected before the atomic replace. Embedded callers can
override the directory-backed limits through `storage.OpenDurableWithOptions`
and native single-file limits through
`storage.OpenSingleFileWithOptions` for deployment policy and deterministic
tests.

The directory-backed engine enforces single-writer process ownership with an
advisory lock. A second opener fails explicitly, while the kernel releases the
lock after process death; the lock file is excluded from backups.

`storage.SingleFileStore` provides a real single-file
format (versioned header, CRC-protected snapshot/WAL/metadata records,
fsync-before-publish, atomic checkpoint compaction, validated backup/restore,
subprocess crash recovery, and torn-tail recovery). `DB.OpenSingleFile` and the
CLI use this path for `.gqlite` files. Multi-version format compatibility and
the extended Bolt/catalog matrix remain before promoting it as the default for
paths without an explicit `.gqlite` suffix.

The public `db.Open` API also selects the native backend automatically for
`.gqlite` paths; other paths retain the directory-backed compatibility mode.

### Switching storage formats

The path suffix is a format selector when a database is opened:

| Source | Same-format backup/restore destination | Format produced |
| --- | --- | --- |
| `source.db` | `backup.db`, `restored.db` | directory-backed snapshot/WAL |
| `source.gqlite` | `backup.gqlite`, `restored.gqlite` | native single file |
| either source | `backup.gqlb` | archive preserving the source format |

Renaming a directory or file does not change its storage format. Cross-format
backup/restore is rejected. Use `gql convert source.db target.gqlite` or
`gql convert source.gqlite target.db` to create a new database in the other
format. The destination must not already exist; conversion stages the output,
copies the graph and vector entities, preserves schema catalogs, migration
level, and read-only mode, validates integrity, and then publishes it
atomically. The destination receives a new database identity, while the source
is left unchanged. There is no in-place conversion: validate the target with
`gql check` before cutting consumers over, and retain the original until the
migration is verified.

The normative byte layout and versioning policy are documented in
[`operations/single-file-format.md`](operations/single-file-format.md)
and [`compatibility/versioning-policy.md`](compatibility/versioning-policy.md).

## Performance contract

`internal/perf/perf_test.go` uses deterministic 2,000-node graph fixtures (and
500-node durable Cypher fixtures) for direct lookup, traversal, four-hop
patterns, aggregation, import/restore, concurrent reads, vector search, and
Cypher lookup/aggregation. `tests/gates/performance/benchmark_gate.sh` runs the same
benchmarks with three bounded 100 ms samples and enforces conservative Linux
`ns/op` ceilings in CI, rejecting the
worst observed sample. Vector search warms the lazy HNSW index before timing;
index-build latency is intentionally a separate future budget.

## Bolt server implementation and verification

The user-facing commands and security setup are summarized in the
[serving and web editor guide](serving.md). The editor source lives in
`webapp/` and is bundled into the Go binary's embedded assets. After changing
the React UI, run `npm ci --prefix webapp` once and then
`npm run build --prefix webapp`, or use `./check.sh frontend` to run the
complete frontend check and asset freshness validation.

Bolt messages are capped at 8 MiB and the server applies a five-minute
connection deadline. TLS requires version 1.2 or newer; certificate rotation
currently requires a process restart. When TLS is not configured, use a
TLS-capable reverse proxy or a private network for traffic crossing an
untrusted network.

## Scope

Cypher compatibility is partial and is tracked by the test suite and optional
openCypher TCK runs. The dense backend is intended for benchmark scenarios;
applications should use the default in-memory or disk-backed backend unless
they explicitly require its benchmark semantics.

The supported Cypher pipeline includes correlated inline subqueries such as
`CALL { WITH x RETURN x * 2 AS y }`, variable-length relationship patterns,
and atomic rollback when a subquery fails. The differential corpus exercises
these forms against Neo4j in CI. Temporal map constructors support epoch-based
`datetime({epochSeconds: ...})`, `datetime({epochMillis: ...})`, and their
`localdatetime` equivalents.

The Bolt differential corpus now contains 131 cases, including duration
`sum()`/`avg()`, Neo4j 5 vector-similarity parity, and all four Unicode
`normalize()` forms. The previously verified 128-case corpus passed
121/121 applicable cases against Neo4j 5.20, 5.22, and 5.24 (the seven
dynamic-token cases are explicitly reported as not applicable there), and
128/128 against Neo4j 5.26. A fresh local Neo4j 5.26 Community run of the
131-case corpus passed all 128 applicable cases; three Enterprise-only role
and privilege cases are now edition-gated. The 5.20/5.22/5.24 matrix still
runs as a blocking CI gate. The current full 131-case rerun passes 121/121
applicable cases on each of 5.20, 5.22, and 5.24, and 128/128 on 5.26; the
remaining cases are explicitly reported as version- or edition-gated. The
corpus includes planner hints
such as `USING INDEX`, `USING SCAN`, and `USING JOIN`, while gql preserves
their observable query semantics with its own matcher.

The database facade enforces persisted single-property uniqueness constraints
using Neo4j syntax, for example `CREATE CONSTRAINT person_email FOR (p:Person)
REQUIRE p.email IS UNIQUE` and `DROP CONSTRAINT person_email`. Property
existence constraints use `REQUIRE p.name IS NOT NULL`. Duplicate or invalid
writes fail atomically. Scalar/list type constraints are also supported, for
example `REQUIRE p.age IS :: INTEGER`; these are a gql capability extension
when compared with the Neo4j Community Docker images used by the matrix,
where Neo4j reports property-type constraints as Enterprise-only. Broader
constraint families remain in the compatibility gap matrix. Composite node
uniqueness, composite node keys, and relationship-property uniqueness are also
supported, for example `REQUIRE (p.first, p.last) IS UNIQUE` and
`FOR ()-[r:KNOWS]-() REQUIRE r.email IS UNIQUE`.

GrafQLite is a superset of Neo4j: what works in Neo4j works here, and some
commands that Neo4j rejects work too. The index and constraint commands have
these extensions, in Cypher 5 and Cypher 25:

| Extension | Example |
| --- | --- |
| `DROP INDEX` can name the kind of the index | `DROP FULLTEXT INDEX i` |
| The keys of `OPTIONS` can be texts | `{indexConfig: {'vector.dimensions': 2}}` |
| The similarity functions `l2`, another name of `euclidean`, and `inner_product` | `{'vector.similarity_function': 'l2'}` |
| A type can also require the property | `REQUIRE p.name IS :: STRING NOT NULL` |
| `DATETIME` means `ZONED DATETIME` | `REQUIRE p.born IS :: DATETIME` |
| `ANY` allows each type | `REQUIRE p.note IS :: ANY` |
| Cypher 5 has what Cypher 25 added: `UUID`, `VECTOR`, and vector indexes with several labels or `WITH` | `REQUIRE p.id IS :: UUID` |

Queries have these:

| Extension | Example |
| --- | --- |
| `DELETE` takes a list of nodes, relationships and paths | `MATCH (n:Old) WITH collect(n) AS nodes DETACH DELETE nodes` |
| `wgs84` and `wgs84-3d` are other names of `wgs-84` and `wgs-84-3d` | `point({x: 1, y: 2, crs: 'wgs84'})` |
| The reference system of a point can come first | `point({cartesian: {x: 1, y: 2}})` |

Single-property range indexes for nodes and relationships are also available
through `CREATE INDEX` or the explicit Neo4j form `CREATE RANGE INDEX`, together
with `SHOW INDEXES`, `SHOW RANGE INDEXES`, and `DROP INDEX`; they use the graph’s
maintained label/property lookup index.

Neo4j-compatible single-property text indexes are available for nodes and
relationships through `CREATE TEXT INDEX`, `SHOW TEXT INDEXES`, and `DROP INDEX`.

Dedicated `SHOW FULLTEXT INDEXES` and `SHOW VECTOR INDEXES` views expose the
corresponding subset of the same schema metadata.

Automatic node and relationship token lookup indexes are also exposed through
`SHOW LOOKUP INDEXES` and included in `SHOW INDEXES`.

`lastRead`, `readCount`, and `trackedSince` tell which indexes nobody needs, as
in Neo4j. Each server counts its own reads, and begins again at 0 when it opens
the database.

The full-text query procedures `db.index.fulltext.queryNodes(indexName, query,
options)` and `db.index.fulltext.queryRelationships(indexName, query, options)`
are available for Cypher procedure calls and return the matching entity plus
Lucene-compatible BM25 `score` columns. `options` supports `skip`, `limit`, and a
per-query `analyzer`. Create a node index with
`CREATE FULLTEXT INDEX name FOR (n:Label) ON EACH [n.title, n.body]`; multiple
node labels can be listed with `|`. Relationship indexes use
`FOR ()-[r:TYPE|OTHER]-() ON EACH [r.note]`.

A query has the syntax of Lucene:

| Query | Finds |
| --- | --- |
| `full metal` | any of the words |
| `full AND metal`, `+full +metal` | all the words |
| `full NOT metal`, `full -metal` | the first word without the second |
| `title:full` | the word in one property |
| `"full jacket"`, `"full jacket"~2` | the phrase, or its words at most two places apart |
| `met*`, `m?tal` | words that match a pattern |
| `metla~`, `metla~1` | words with up to two characters, or one, that differ |
| `[jacket TO metal]`, `{a TO b}` | words in a range, with or without its ends |
| `/m[aeiou]tal/` | words that match a regular expression |
| `(full OR metal) AND jacket`, `metal^2` | groups, and words that count more |

A backslash before a character removes its special meaning. A query that breaks
the syntax is an error.

The supported analyzer values include `standard`, `standard-no-stop-words`,
`classic`, `stop`, `simple`, `keyword`, `whitespace`, and
`unicode_whitespace`; the whitespace variants use exact whitespace-token
matching, `classic`/`stop` use normalized whole-token matching, the English
analyzer applies English stopwords and inflection stemming, and the `german`,
`french`, `italian`, and `spanish` analyzers apply their verified Snowball
stopword/stemming catalogs. Absolute BM25 score parity is differential-tested
for these analyzers; the remaining catalogued analyzers retain their explicit
tokenization compatibility status in the matrix.

Vector nearest-neighbor queries are available through
`db.index.vector.queryNodes(indexName, k, queryVector)` and
`db.index.vector.queryRelationships(indexName, k, queryVector)`. Node queries
use the maintained embedding ANN store; relationship queries scan the indexed
relationship property set with the same metric and deterministic ordering.
Cosine scores use Neo4j's `1 - distance/2` transform and Euclidean scores use
`1/(1+distance)`; the blocking unquantized contract is checked against an exact
mathematical oracle within `1e-5`. Deterministic fixtures also verify missing
vectors, empty indexes, `k` boundaries, valid IDs, score monotonicity, and
invalid dimensions. Quantized HNSW is explicitly approximate: CI requires
recall@5 >= 0.80 against the oracle and records versioned Neo4j differences;
it does not require byte-for-byte ANN scores.
Create a node catalog entry with
`CREATE VECTOR INDEX name FOR (n:Label) ON (n.embedding)` or a relationship
entry with `CREATE VECTOR INDEX name FOR ()-[r:TYPE]-() ON (r.embedding)`;
dimensions, similarity, quantization, and HNSW `m`/`ef_construction` options are
persisted and exposed through `SHOW INDEXES`.

The required Community compatibility scope is Neo4j Cypher/syntax and Bolt.
Enterprise Cypher 25 and selected administration surfaces are compatibility
extensions tracked in the gap matrix, not prerequisites for the primary product.
The primary storage unit is one self-contained `.gqlite` file; database catalogs
and file-per-database lifecycle/routing are opt-in and must not change standalone
CLI or Go SDK workflows. Report local behavior and Enterprise differential
parity separately where no Enterprise oracle is available. The current
remote-server catalog and snapshot routing do not provide consensus-backed
replication, primary fencing, or automatic failover; catalog grammar does not
claim those runtime guarantees. The architecture must preserve an optional
multi-file path for future sharding or HA without changing the standalone
single-file contract. Before such a runtime is claimed, it needs explicit
placement/ownership, replication consistency and fencing, recovery, and RPO/RTO
contracts; the current catalog is not that runtime. JMX is a separate
Neo4j-specific runtime surface; [Prometheus and Graphite](metrics.md) can have
the metrics.

Operational introspection includes `SHOW DATABASES`, `SHOW PROCEDURES`, the
index/constraint schema views, and `CALL db.info()`, `CALL dbms.info()`,
`CALL dbms.showCurrentUser()`, and `CALL dbms.components()` for the current
database. The SHOW views support Neo4j-style `YIELD`, `WHERE`, `RETURN`, aliases,
and `ORDER BY`; `SHOW PROCEDURES` reports typed live-registry signatures,
descriptions, execution mode, administrative flags, and option metadata. A
read-only `CALL dbms.listConfig()` surface exposes supported database, Cypher,
authentication, and Bolt configuration entries with optional search and
Neo4j-compatible metadata columns. A
`dbms.listConnections()` reports the live Bolt connections visible at the
server instance, including their connector and endpoint metadata.
Embedders can register scalar and aggregating user functions backed by
explicitly configured WASM modules with `cypher.LoadWASMUserFunctionFile` and
`cypher.LoadWASMUserAggregateFunctionFile`; admins can atomically reload
matching modules with `CALL dbms.reloadFunctions()`. Aggregate modules receive
`init`, `step`, and `result` operations over the existing JSON ABI. Module files
and paths remain host-managed external configuration and are not stored inside
the single `.gqlite` database file.
`dbms.killConnection()` / `dbms.killConnections()` closes selected live Bolt
sockets; this interrupts active work and rolls back any uncommitted explicit
transaction. Users may terminate their own connections, while terminating
another user's connection requires the matching `TERMINATE TRANSACTION`
privilege. A multi-database Bolt catalog is available with
`gql serve-root <directory>`; each managed database is an independent native
`.gqlite` file under the root's hidden `.databases/` directory, and `neo4j` is
created as the default. Existing directory-backed databases remain readable in
place for compatibility. `CREATE DATABASE name` and `DROP DATABASE name` are
available on the catalog server; dropped files or legacy directories are moved
to a hidden recovery location. `CREATE ALIAS alias FOR DATABASE name` and `DROP ALIAS alias`
provide persistent routing aliases. `ALTER DATABASE name SET ACCESS READ ONLY`
and `... READ WRITE` persist the access mode and reject writes with the matching
Bolt error classification. Admin authorization and the broader Neo4j
configuration lifecycle are exposed through the role-aware server API and the
optional `--reader-*`/`--writer-*` CLI credentials; the configured `--user`
remains the admin principal.

## Storage backend guidance

The default database path uses the in-memory graph engine together with the
durable snapshot/WAL layer. It is the preferred choice for normal application
workloads: commits clone the graph state, and readers receive immutable
snapshots.

The disk engine is selected through `db.OpenWith` and
`diskstorage.NewDiskStorage`. Use it when the graph itself must remain in
fixed-size page files and the working set should be bounded by a page cache.
Its transaction commit currently adopts the working copy by copying records
and overflow payloads into the owner engine, so commit cost grows with the
transaction state and payload volume. The `BenchmarkDisk*` benchmarks measure
this behavior; run them with `go test -bench=Disk -benchmem ./internal/diskstorage`.

The disk backend is not a drop-in performance replacement for the in-memory
engine. Choose it for bounded storage behavior and inspect benchmark results
with representative graph sizes before using it for latency-sensitive loads.
