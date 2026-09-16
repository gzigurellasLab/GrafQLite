<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/grafqlite-logo-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="assets/grafqlite-logo-light.png">
    <img src="assets/grafqlite-logo-light.png" alt="GrafQLite logo" width="760">
  </picture>
</p>

<p align="center">A compact, local-first property-graph database for Go and AI-agent memory.</p>

# GrafQLite

GrafQLite is a compact Go property-graph database with an openCypher query
engine, durable storage, and optional Neo4j-oriented interfaces. It can run
inside Go code through the public `pkg/grafqlite` SDK, as a local `gql` command,
over Bolt, through MCP, or with the bundled browser graph editor.

## Web editor demo

The bundled graph editor executes an openCypher query, presents the matching
nodes in a table, and opens a selected result in the graph canvas:

<p align="center">
  <a href="assets/grafqlite-movies-demo.mp4">
    <img src="assets/grafqlite-movies-demo-poster.png" alt="GrafQLite Movies web editor demo — click to watch" width="960">
  </a>
</p>

<p align="center">
  <a href="assets/grafqlite-movies-demo.mp4">Watch or download the GrafQLite Movies demo</a>
</p>

GrafQLite was developed for local AI-agent memory: a graph store that lives
next to the agent, is embedded in the application, and requires no database
infrastructure to administer. Neo4j and other graph databases provide the
right conceptual model, but are often too external, operationally heavy, or
dependent on a separate service for this use case. GrafQLite keeps the graph
model and Cypher workflow while making the database local, portable, and
zero-ops.

It is not a drop-in replacement for Neo4j. Cypher and Bolt compatibility are
deliberately scoped and tracked in the [compatibility gap
matrix](docs/compatibility/gap-matrix.md). The repository has a 1.0 release
contract, but a green local test run is not by itself a production-readiness
claim; see [release readiness](docs/compatibility/release-readiness.md).

Agents working in a fresh checkout can use the [installation runbook](AGENTS.install.md);
the short [AGENTS.md](AGENTS.md) entry point points to it.

To install the CLI into the current user's OS environment, run
`./tools/install.sh` (default: `~/.local/bin`). For a system-wide installation,
use `sudo ./tools/install.sh --prefix /usr/local/bin`.

## Quick start

Requires Go 1.26.6 or newer. To install the locked frontend dependencies and
build the CLI and embedded web assets in one step, run `./tools/bootstrap.sh`.

```sh
./tools/build.sh

# A .gqlite path is a native single-file database.
./bin/gql init ./people.gqlite
./bin/gql exec ./people.gqlite \
  'CREATE (a:Person {name:"Alice"})-[:KNOWS]->(b:Person {name:"Bob"})'
./bin/gql query ./people.gqlite \
  'MATCH (p:Person) RETURN p.name ORDER BY p.name'
./bin/gql stats ./people.gqlite
./bin/gql check ./people.gqlite
```

The command also accepts a directory path such as `./people.db`; that selects
the directory-backed snapshot/WAL format. This is the compatibility-oriented
layout: the database is a directory containing its snapshot, WAL segments, and
schema catalogs. Use `.gqlite` when you want one portable file containing the
same logical database state.

The suffix selects the format when a database is opened; renaming a path does
not convert it. Backups and restores must keep the same format: use a directory
destination for a directory-backed source and a `.gqlite` destination for a
native source. A `.gqlb` archive preserves the source format as well. To switch
formats, convert into a new path:

```sh
./bin/gql convert ./people.db ./people.gqlite
./bin/gql check ./people.gqlite
```

`convert` refuses an existing destination, builds it atomically, and preserves
the graph, vectors, schema catalogs, migration level, and read-only mode. The
destination gets a new database identity; the source remains unchanged.

## CLI

The main command is `gql` (`cmd/graphdb`). Run `./bin/gql help` for the complete
usage text.

| Command | Purpose |
| --- | --- |
| `gql init PATH` | Create or open an empty database at `PATH` |
| `gql query PATH CYPHER` | Execute Cypher and print JSON results |
| `gql exec PATH CYPHER` | Same executor, conventionally used for writes |
| `gql stats PATH` | Print node/relationship counts, labels, and types |
| `gql check PATH` | Validate storage and schema catalogs |
| `gql backup PATH DEST` | Create a validated native copy or `.gqlb` archive |
| `gql restore SOURCE DEST` | Restore a native file or `.gqlb` archive |
| `gql convert SOURCE DEST` | Copy between directory-backed and `.gqlite` formats |
| `gql serve PATH` | Serve the database over Bolt |
| `gql serve-root DIRECTORY` | Serve a catalog of named databases over Bolt |
| `gql mcp PATH` | Serve MCP over stdio |

Both `query` and `exec` call the same execution path: read statements are
read-only, while mutating statements are committed durably regardless of the
subcommand name. Parameters can be supplied as JSON or from a file:

```sh
./bin/gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params '{"name":"Alice"}'
./bin/gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params-file params.json
```

The CLI accepts one Cypher statement per invocation. Use a driver, Bolt, or
MCP when you need a longer session or transaction workflow.

## Bolt server and web editor

Start the Bolt endpoint on its loopback default (`127.0.0.1:7687`):

```sh
./bin/gql serve ./people.gqlite
```

The server speaks a Neo4j-compatible Bolt surface and is tested with the
official Python and JavaScript drivers. For the local browser graph editor:

```sh
./bin/gql serve ./people.gqlite --web
# open http://127.0.0.1:8080
```

The editor supports graph exploration, search, pagination, Cypher queries,
node/relationship editing, schema notes, and configurable layouts/themes. It
has write access and intentionally binds only to loopback. Non-loopback Bolt
binds require configured credentials; use `--tls-cert` and `--tls-key` for
untrusted networks.

```sh
./bin/gql serve ./people.gqlite --listen 0.0.0.0 \
  --user gql --password 'use-a-secret' \
  --tls-cert server.crt --tls-key server.key
```

`serve-root` treats each immediate subdirectory as a named database and
creates the default `gql` database when needed. See the detailed [Bolt and
web-server guide](docs/README.md#bolt-server).

## MCP and Pi memory

MCP uses stdio and exposes two tools:

- `run_cypher` executes parameterized Cypher and returns JSON columns/rows;
- `graph_stats` returns counts, labels, and relationship types.

```sh
./bin/gql mcp ./memory.gqlite
```

The scripted MCP smoke client can be run with:

```sh
go build -o bin/mcpdemo ./cmd/mcpdemo
./bin/mcpdemo ./bin/gql /tmp/grafqlite-demo.db
```

The [Pi package](pi/README.md) adds durable `memory_remember`,
`memory_recall`, and `memory_query` tools backed by a native `.gqlite` file.

For Go applications, use the public SDK instead of importing `internal/`
packages:

```go
import "github.com/gzigurella/GrafQLite/pkg/grafqlite"

database, err := grafqlite.Open("./people.gqlite")
if err != nil {
	// handle error
}
defer database.Close()

result, err := database.Query(`MATCH (p:Person) RETURN p.name`)
```

## Cypher and storage scope

The implemented surface includes common graph reads and writes (`MATCH`,
`OPTIONAL MATCH`, `WHERE`, `RETURN`, `WITH`, `UNWIND`, `FOREACH`, `UNION`,
`CREATE`, `MERGE`, `SET`, `REMOVE`, and `DELETE`), aggregations, functions,
subqueries, temporal/spatial values, indexes and constraints, full-text
search, and vector search. The exact supported subset and intentional
extensions are defined by the [gap matrix](docs/compatibility/gap-matrix.md),
not by the presence of a parser keyword.

The default database facade provides MVCC-style reader snapshots, serialized
durable commits, WAL recovery, integrity checks, online backups, and atomic
restore workflows. Native `.gqlite` files currently use format v2 and migrate
valid v1 files on open. Directory-backed databases store their snapshot, WAL,
and schema catalogs together; back up and restore them as a unit. The default
limits are 64 MiB per transaction payload and 1 GiB per snapshot/file.

Normative details live in:

- [durability contract](docs/operations/durability-contract.md)
- [determinism contract](docs/operations/determinism-contract.md)
- [single-file format](docs/operations/single-file-format.md)
- [backup format](docs/operations/backup-format.md)
- [versioning and migrations](docs/compatibility/versioning-policy.md)

## Examples and official data

Pre-converted official Neo4j example databases are checked in under
`examples/neo4j/converted/`. For example:

```sh
./bin/gql serve examples/neo4j/converted/recommendations.db \
  --web --web-port 18080
# open http://127.0.0.1:18080
```

The [examples guide](examples/README.md) documents the source datasets,
download tooling, Neo4j dump conversion, and vendored Movies/Northwind
Cypher sources.

## Development

Run the repository checks from the repository root. `check.sh` also verifies
the bundled web assets, so Node.js/npm must be available:

```sh
./check.sh            # same as fast
./check.sh fast       # build, vet, tests, coverage floors, smoke demos
./check.sh full       # fast checks with the race detector
./check.sh backend    # Go-only format, build, vet and tests
./check.sh coverage   # Go coverage gates only
./check.sh release    # full checks plus reproducible release gates
./check.sh static     # shared format, asset build, build and vet checks
./check.sh frontend   # ESLint, TypeScript, Vitest and asset checks
./check.sh frontend-e2e # frontend checks plus browser smoke tests
```

The optional openCypher TCK requires a checked-out feature directory:

```sh
TCK_FEATURES=/path/to/opencypher/tck/features \
TCK_STRICT=1 ./check.sh tck
```

Neo4j differential and driver interoperability checks are available through
`tests/interop/shell/test_interop.sh`; they may need Python, npm, and Docker
depending on the selected mode. The helper scripts are described in
[`docs/README.md`](docs/README.md) and [`tools/README.md`](tools/README.md).

The web editor is developed in `webapp/` and its bundled assets are tracked in
`internal/webserver/static/`. After changing the React source, run the shared
frontend check; browser smoke tests additionally require Chromium:

```sh
npm ci --prefix webapp
npx --prefix webapp playwright install chromium
./check.sh frontend
./check.sh frontend-e2e  # requires a locally installed Playwright browser
./tools/build.sh
```

## Repository map

| Path | Contents |
| --- | --- |
| `cmd/graphdb` | `gql` CLI and server entry point |
| `internal/cypher` | Parser, semantic analysis, planner, and executor |
| `internal/graph` | Property-graph model and storage-engine abstraction |
| `internal/storage`, `internal/wal` | Durable snapshots, WAL, backups, and recovery |
| `internal/bolt`, `internal/boltserver` | PackStream/Bolt protocol and server |
| `internal/mcpserver` | MCP stdio server |
| `internal/webserver` | Local HTTP API and embedded editor assets |
| `assets` | README branding and WebUI demo media |
| `webapp` | React graph editor source |
| `pi` | Pi memory extension |
| `tests/gates` | Blocking durability, security, compatibility, fuzz, and performance gates |
| `tests/differential`, `tests/interop` | Neo4j comparisons and driver interoperability |
| `docs` | Product contracts, operations, release policy, and review history |
| `tools/build.sh` | Build the local `gql` binary into `bin/gql` |
| `tools/bootstrap.sh` | Install locked frontend dependencies and build local assets/binary |
| `tools/doctor.sh` | Check required and optional local development tools |

## Project gaps to close

The repository is heavily tested, but a few release-engineering items still
matter:

- compatibility remains partial; Enterprise administration, clustering, and
  JMX/system metrics are outside the product scope;
- strict TCK and Neo4j differential evidence are release requirements, not
  replacements for local unit tests;
- the release gate expects `.github/workflows/ci.yml` to wire the blocking
  checks;
- the web asset build is now verified by `check.sh` and CI, and must stay in
  sync with the tracked generated assets;
- the public Go SDK is intentionally small; advanced engine and storage types
  remain internal until they have a compatibility contract.

Start with [the detailed developer guide](docs/README.md) for the full
contracts and verification matrix.

## License

GrafQLite is released under the [MIT License](LICENSE).
