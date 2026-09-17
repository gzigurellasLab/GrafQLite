# GrafQLite Memory for Pi

First-class [Pi](https://pi.dev) package that gives the agent durable long-term
memory backed by GrafQLite's native `.gqlite` database.

## Install

From this checkout:

```sh
pi install ./pi
```

For a published package:

```sh
pi install npm:gqlite-pi-memory
```

The extension needs the GrafQLite `gql` executable. It looks for it in this
order:

1. `PI_MEMORY_GQL`
2. `~/.pi/memory/bin/gql`
3. `bin/gql` in a checkout containing `go.mod`
4. `gql` on `PATH`

If the package is running from a GrafQLite checkout and no binary is found, it
builds `gql` into `~/.pi/memory/bin/` without modifying the checkout. Set
`PI_MEMORY_REPO` when the checkout is elsewhere.

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `PI_MEMORY_DB` | `~/.pi/memory/memory.gqlite` | Native GrafQLite database path |
| `PI_MEMORY_GQL` | auto-detected | Path to the `gql` executable |
| `PI_MEMORY_REPO` | auto-detected | GrafQLite checkout used for auto-build |

## Tools

- `memory_remember` stores a durable fact, decision, preference, task, project
  note, or general note. Repeating the same content/kind/source is idempotent.
- `memory_recall` searches full-text, then tags, then content substring. It
  reports `No memories match` only after every strategy succeeds; if a later
  fallback returns results after an earlier failure it reports `Search
  degraded`, and if every strategy fails it reports the failed strategies and
  remediation hints. The structured tool details retain the underlying search
  errors for debugging.
- `memory_query` runs parameterized openCypher for advanced inspection and
  maintenance. Mutations are committed.
- `/memory` shows database statistics, or executes an openCypher statement.

The design context for the current lexical retrieval pipeline, and its
possible graph/vector retrieval extensions, is documented in the repository’s
[research notes and references](../docs/research.md#agent-memory-and-retrieval).

Memory nodes use the `Memory` label and have `id`, `content`, `kind`, `source`,
`tags`, `created`, and `updated` properties. Tags are also represented as
`(:Memory)-[:TAGGED]->(:Tag)` edges.

## Development

The extension is loaded directly as TypeScript by Pi; no build step is needed.
From the repository root:

```sh
PI_MEMORY_REPO="$PWD" pi -e ./pi/index.ts
```

The native database can be checked independently with:

```sh
./bin/gql check "$PI_MEMORY_DB"
```
