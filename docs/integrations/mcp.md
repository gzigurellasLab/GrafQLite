# MCP integration

GrafQLite includes an MCP server in the `gql` binary. It communicates over
stdio and does not require a separate MCP package or service.

## Start the server

Pass the database path to `gql mcp`:

```sh
gql mcp /absolute/path/to/memory.gqlite
```

It creates a database that does not exist.

## Tools

These tools and their arguments are stable from 1.0, see the
[versioning policy](../compatibility/versioning-policy.md). A tool that fails
returns the message as a tool error.

### `run_cypher`

Runs a query in its own transaction and returns `{"columns": [...], "rows": [[...]]}`.
[Values in JSON](../cli.md#values-in-json) describes the values.

| Argument | Type | Meaning |
| --- | --- | --- |
| `query` | string, required | the Cypher query |
| `params` | object | its parameters |

### `graph_stats`

Returns how many nodes and relationships there are, and the labels and types:
`{"nodes": 2, "relationships": 1, "labels": ["Person"], "types": ["KNOWS"]}`.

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

## Memory tools

`gql memory-mcp` gives agents three narrow tools in place of Cypher. It keeps the
memories as `Memory` nodes in a server that `gql serve` or `gql serve-root` runs,
so that several agents can share them. The environment says which server:

| Variable | Example |
| --- | --- |
| `GQL_BOLT_URI` | `bolt://127.0.0.1:7687` |
| `GQL_DATABASE` | `neo4j` |
| `GQL_USERNAME`, `GQL_PASSWORD` | a user who can write |

### `memory_store`

Stores a memory and returns `{"stored": true, "memory_id": "..."}`. The same
content with the same kind, project and issue is stored once.

| Argument | Type | Meaning |
| --- | --- | --- |
| `content` | string, required | the text, up to 20,000 bytes |
| `kind` | string | such as `decision`; `fact` unless given |
| `tags` | array | up to 20 texts of up to 100 characters |
| `source` | string | where it comes from |
| `project_id` | string | the project it belongs to |
| `issue_id` | string | the issue it belongs to |
| `agent_id` | string | the agent that stores it |
| `run_id` | string | the run of that agent |

### `memory_search`

Returns the newest memories that contain a text, in any case:
`{"memories": [{"id": "...", "content": "...", "kind": "...", "tags": [], "source": "...", "project_id": "...", "issue_id": "...", "created_at": "..."}]}`.

| Argument | Type | Meaning |
| --- | --- | --- |
| `query` | string, required | the text to look for |
| `project_id` | string | only memories of this project |
| `issue_id` | string | only memories of this issue |
| `limit` | number | how many, from 1 to 20; 8 unless given |

### `memory_stats`

Returns how many memories there are: `{"memories": 2}`.

## Smoke client

The repository includes a scripted MCP smoke client:

```sh
go build -o bin/mcpdemo ./cmd/mcpdemo
./bin/mcpdemo ./bin/gql /tmp/grafqlite-demo.db
```

For binary installation and the same configuration shape, see the
[installation runbook](../../AGENTS.install.md).
