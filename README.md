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
  <img src="assets/grafqlite-movies-demo.gif" alt="GrafQLite Movies web editor demo" width="960">
</p>

<p align="center">
  <a href="assets/grafqlite-movies-demo.mp4">Download the GrafQLite Movies demo as MP4</a>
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

For the complete first-run workflow, see the [getting started guide](docs/getting-started.md).

## Quick start

Requires Go 1.26.6 or newer. From a development checkout, build the CLI with
`./tools/build.sh`; if you have installed it, use `gql` instead of `./bin/gql`.

```sh
./tools/build.sh

./bin/gql init ./people.gqlite
./bin/gql query ./people.gqlite \
  'CREATE (a:Person {name:"Alice"})-[:KNOWS]->(b:Person {name:"Bob"})'
./bin/gql query ./people.gqlite \
  'MATCH (p:Person) RETURN p.name ORDER BY p.name'
```

## Pi memory integration

Pi can use GrafQLite as durable long-term memory through the bundled package:

```sh
pi install ./pi
```

See the [Pi memory guide](pi/README.md) for the canonical installation,
configuration, tools, and development instructions.

## Documentation

- [Getting started](docs/getting-started.md): install, create, query, serve,
  back up, and integrate with Pi.
- [CLI reference](docs/cli.md): commands, query parameters, and storage-format
  operations.
- [Serving and web editor](docs/serving.md): Bolt, browser access,
  authentication, TLS, and database catalogs.
- [MCP integration](docs/integrations/mcp.md): stdio setup and client
  configuration.
- [Go SDK](docs/sdk.md): use GrafQLite from Go through the public package.
- [Developer guide](docs/README.md): contracts, compatibility, storage,
  performance, and verification.
- [Examples guide](examples/README.md): official datasets and conversion
  tooling.

Compatibility is deliberately scoped; see the [compatibility gap
matrix](docs/compatibility/gap-matrix.md) for the supported Cypher and Bolt
surface.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for local setup, checks, and pull
request conventions. The [developer guide](docs/README.md) contains the
repository map, compatibility contracts, storage guidance, and release checks.

## License

GrafQLite is released under the [MIT License](LICENSE).
