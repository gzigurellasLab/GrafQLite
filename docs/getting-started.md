# Getting started with GrafQLite

This guide takes a new installation from the `gql` command to a database you
can query, inspect in the web editor, back up, and use from an AI agent.

## 1. Install the CLI

On Linux you can [download a release binary](../AGENTS.install.md#download-a-release).
To build `gql` instead, you need Go 1.26.12 or newer. From the repository root,
run:

```sh
./tools/install.sh
```

This installs `gql` into `~/.local/bin` by default. Verify the installation:

```sh
gql version
```

If the shell cannot find `gql`, add the install directory to `PATH` and open a
new shell:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

For a system-wide installation or other destinations, see the
[installation runbook](../AGENTS.install.md).

## 2. Create a database

Initialize a native single-file database wherever you want to keep it:

```sh
gql init ./memory.gqlite
```

The `.gqlite` suffix selects GrafQLite's native single-file format. A
directory-backed database can use a different suffix such as `./memory.db`.

## 3. Query the database

Write some graph data with Cypher:

```sh
gql query ./memory.gqlite \
  'CREATE (a:Person {name:"Alice"})-[:KNOWS]->(b:Person {name:"Bob"})'
```

Read it back:

```sh
gql query ./memory.gqlite \
  'MATCH (p:Person) RETURN p.name ORDER BY p.name'
```

The CLI accepts one Cypher statement per invocation and prints JSON results.
Use `--params` or `--params-file` for parameterized queries.

## 4. Serve the web editor

Start the local server with the web editor enabled:

```sh
gql serve ./memory.gqlite --web
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080) in a browser. The editor
supports graph exploration, Cypher queries, and node and relationship editing.
It binds to loopback by default; stop the server with `Ctrl-C` when finished.

## 5. Back up the database

Create a validated backup before moving or archiving the database:

```sh
gql backup ./memory.gqlite ./memory-backup.gqlite
```

You can also create a portable `.gqlb` archive:

```sh
gql backup ./memory.gqlite ./memory-backup.gqlb
```

Restore to a new destination when needed:

```sh
gql restore ./memory-backup.gqlb ./memory-restored.gqlite
```

Do not overwrite an existing destination. Keep the source and destination
formats consistent: a native source restores to `.gqlite`, while a
directory-backed source restores to a directory.

## 6. Connect an AI agent over MCP

`gql` includes an MCP server, so an agent can use the database as long-term
memory. Configure your MCP client to run this command, using an absolute
database path:

```sh
gql mcp /absolute/path/to/memory.gqlite
```

The client starts the server and communicates with it over stdio. The agent
can then read and write the graph with the `run_cypher` tool and inspect it
with `graph_stats`.

See the [MCP integration guide](integrations/mcp.md) for the client
configuration and a smoke test.
