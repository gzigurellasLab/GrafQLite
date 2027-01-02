![GrafQLite logo](assets/grafqlite-logo-light.png)

<p align="center">A compact, local-first property-graph database for Go and AI-agent memory.</p>

# GrafQLite

GrafQLite is a compact Go property-graph database with an openCypher query
engine, durable storage, and optional Neo4j-oriented interfaces. It can run
inside Go code through the public `pkg/grafqlite` SDK, as a local `gql` command,
over Bolt, through MCP, or with the bundled browser graph editor.

## Web editor demo

The bundled graph editor executes an openCypher query, presents the matching
nodes in a table, and opens a selected result in the graph canvas:

![GrafQLite Movies web editor demo](assets/grafqlite-movies-demo.gif)

GrafQLite was developed for local AI-agent memory: a graph store that lives
next to the agent, is embedded in the application, and requires no database
infrastructure to administer. Neo4j and other graph databases provide the
right conceptual model, but are often too external, operationally heavy, or
dependent on a separate service for this use case. GrafQLite keeps the graph
model and Cypher workflow while making the database local, portable, and
zero-ops.

It is not yet a drop-in replacement for Neo4j: 1.0 aims for parity with the
documented behaviour of Neo4j 5.26 and 2026.x ([ADR
0001](docs/adr/0001-documented-neo4j-parity-for-1.0.md)). [Coming from
Neo4j](docs/coming-from-neo4j.md) says what is missing or different now, and
the [compatibility matrix](docs/compatibility/gap-matrix.md) has the tests. The repository has a 1.0 release
contract, but a green local test run is not by itself a production-readiness
claim; see [release readiness](docs/compatibility/release-readiness.md).

Agents working in a fresh checkout can use the [installation runbook](AGENTS.install.md);
the short [AGENTS.md](AGENTS.md) entry point points to it.

To install the CLI into the current user's OS environment, run
`./tools/install.sh` (default: `~/.local/bin`). For a system-wide installation,
use `sudo ./tools/install.sh --prefix /usr/local/bin`.

For the complete first-run workflow, see the [getting started guide](docs/getting-started.md).

## Quick start

Requires Go 1.26.12 or newer. From a development checkout, build the CLI with
`./tools/build.sh`; if you have installed it, use `gql` instead of `./bin/gql`.

```sh
./tools/build.sh

./bin/gql init ./people.gqlite
./bin/gql query ./people.gqlite \
  'CREATE (a:Person {name:"Alice"})-[:KNOWS]->(b:Person {name:"Bob"})'
./bin/gql query ./people.gqlite \
  'MATCH (p:Person) RETURN p.name ORDER BY p.name'
```

## Agent memory over MCP

AI agents can use a GrafQLite database as durable long-term memory through the
MCP server built into `gql`:

```sh
gql mcp /absolute/path/to/memory.gqlite
```

See the [MCP integration guide](docs/integrations/mcp.md) for client
configuration and the available tools.

## Documentation

- [Getting started](docs/getting-started.md): install, create, query, serve,
  back up, and connect an agent over MCP.
- [Coming from Neo4j](docs/coming-from-neo4j.md): moving your data, and what is
  missing, different or new.
- [CLI reference](docs/cli.md): commands, query parameters, and storage-format
  operations.
- [Serving and web editor](docs/serving.md): Bolt, browser access,
  authentication, TLS, and database catalogs.
- [Metrics](docs/metrics.md): how the server is doing, for Prometheus and Graphite.
- [Captured changes](docs/captured-changes.md): how other programs can follow what
  changes in a database.
- [Running a cluster](docs/clustering.md): several servers with copies of the
  same databases.
- [MCP integration](docs/integrations/mcp.md): stdio setup and client
  configuration.
- [Go SDK](docs/sdk.md): use GrafQLite from Go through the public package.
- [Developer guide](docs/README.md): contracts, compatibility, storage,
  performance, and verification.
- [Examples guide](examples/README.md): official datasets and conversion
  tooling.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for local setup, checks, and pull
request conventions. The [developer guide](docs/README.md) contains the
repository map, compatibility contracts, storage guidance, and release checks.

## License

GrafQLite is released under the [MIT License](LICENSE).
