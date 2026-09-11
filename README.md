# graphdb

`graphdb` is a Go property-graph database prototype with a Cypher query engine,
durable snapshot/WAL storage, Bolt protocol support, MCP integration, and
optional disk-backed graph storage.

## Build and verify

Requires Go 1.21 or newer.

```sh
go build ./...
go test ./...
go vet ./...
./check.sh
```

The optional openCypher TCK runner needs a checked-out feature directory:

```sh
go run ./cmd/tck /path/to/opencypher/tck/features
```

The runner exits non-zero when a feature cannot be parsed or a scenario fails.
Set `OPENCYPHER_TCK` when running the optional parser diagnostic test.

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
graphdb serve ./data --port 7687
```

For a deliberate network bind, specify `--listen` and enable authentication:

```sh
graphdb serve ./data --listen 0.0.0.0 --port 7687 \
  --user graphdb --password 'use-a-secret-from-your-secret-store'
```

The CLI can terminate TLS directly when a certificate and private key are
available:

```sh
graphdb serve ./data --listen 0.0.0.0 --tls-cert server.crt --tls-key server.key \
  --user graphdb --password 'use-a-secret-from-your-secret-store'
```

TLS requires version 1.2 or newer. Certificate rotation currently requires a
process restart.

Bolt messages are capped at 8 MiB. The server applies a five-minute connection
deadline. This is a lightweight protocol layer, not a TLS terminator; use a
TLS-capable reverse proxy or private network when traffic crosses an untrusted
network.

## Scope

Cypher compatibility is partial and is tracked by the test suite and optional
openCypher TCK runs. The dense backend is intended for benchmark scenarios;
applications should use the default in-memory or disk-backed backend unless
they explicitly require its benchmark semantics.
