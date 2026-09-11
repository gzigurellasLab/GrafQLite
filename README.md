# GrafQLite

`GrafQLite` is a Go property-graph database prototype with a Cypher query engine,
durable snapshot/WAL storage, Bolt protocol support, MCP integration, and
optional disk-backed graph storage.

## Build and verify

Requires Go 1.26.6 or newer, matching the `go` directive in `go.mod`.

```sh
go build ./...
go test ./...
go vet ./...
./check.sh fast   # quick local checks
./check.sh full   # race-enabled and integration checks
./check.sh coverage  # coverage gates only
TCK_FEATURES=/path/to/opencypher/tck/features TCK_STRICT=1 ./check.sh tck
```

The remote CI splits static checks, package-level race tests, coverage, smoke
tests, the strict openCypher TCK and disk benchmarks into independent jobs. The
package race tests run in parallel; `fast` and `full` remain convenient local
aggregate commands.

The optional openCypher TCK runner needs a checked-out feature directory:

```sh
go run ./cmd/tck /path/to/opencypher/tck/features
```

The runner exits non-zero when a feature cannot be parsed or a scenario fails.
Set `OPENCYPHER_TCK` when running the optional parser diagnostic test.
CI runs the official openCypher corpus in strict mode. In that mode every
scenario must execute: both `failed: 0` and `skipped: 0` are required.

## Durability and recovery

Each committed mutation is fsynced to the WAL before it is published to the
in-memory graph. `Checkpoint` writes and fsyncs a temporary snapshot, atomically
renames it, fsyncs the database directory, and only then resets the WAL. A
checkpoint is serialized with commits. Closing a database closes its WAL; call
`DB.Close` when the process is finished with the database.

The snapshot and WAL directory are the database state. Back them up together,
and restore both as a unit. Recovery replays complete, checksum-valid WAL
frames after the snapshot and ignores a torn final frame.

## Bolt server

The CLI binds to localhost by default:

```sh
gql serve ./data --port 7687
```

For a deliberate network bind, specify `--listen` and enable authentication:

```sh
gql serve ./data --listen 0.0.0.0 --port 7687 \
  --user gql --password 'use-a-secret-from-your-secret-store'
```

The CLI can terminate TLS directly when a certificate and private key are
available:

```sh
gql serve ./data --listen 0.0.0.0 --tls-cert server.crt --tls-key server.key \
  --user gql --password 'use-a-secret-from-your-secret-store'
```

TLS requires version 1.2 or newer. Certificate rotation currently requires a
process restart.

Bolt messages are capped at 8 MiB. The server applies a five-minute connection
deadline. TLS is optional: when it is not configured, use a TLS-capable reverse
proxy or a private network for traffic crossing an untrusted network.

## Scope

Cypher compatibility is partial and is tracked by the test suite and optional
openCypher TCK runs. The dense backend is intended for benchmark scenarios;
applications should use the default in-memory or disk-backed backend unless
they explicitly require its benchmark semantics.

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
