# MCP integration

GrafQLite includes an MCP server in the `gql` binary. It communicates over
stdio and does not require a separate MCP package or service.

## Start the server

Pass the database path to `gql mcp`:

```sh
gql mcp /absolute/path/to/memory.gqlite
```

The server exposes:

- `run_cypher`, which executes parameterized Cypher and returns JSON columns
  and rows;
- `graph_stats`, which returns node and relationship counts, labels, and
  relationship types.

## Client configuration

The exact configuration file is client-specific. The usual shape is:

```json
{
  "mcpServers": {
    "grafqlite": {
      "command": "gql",
      "args": ["mcp", "/absolute/path/to/memory.gqlite"]
    }
  }
}
```

Use the absolute path to `gql` when the MCP host does not inherit the user's
`PATH`.

## Smoke client

The repository includes a scripted MCP smoke client:

```sh
go build -o bin/mcpdemo ./cmd/mcpdemo
./bin/mcpdemo ./bin/gql /tmp/grafqlite-demo.db
```

For binary installation and the same configuration shape, see the
[installation runbook](../../AGENTS.install.md).
