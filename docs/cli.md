# GrafQLite CLI reference

The `gql` command creates and inspects databases, executes Cypher, serves
connections, and manages backups. Run `gql help` for the installed binary's
complete usage text.

## Commands

| Command | Purpose |
| --- | --- |
| `gql init PATH` | Create or open an empty database at `PATH` |
| `gql query PATH CYPHER` | Execute Cypher and print JSON results |
| `gql stats PATH` | Print node/relationship counts, labels, and types |
| `gql check PATH` | Validate storage and schema catalogs |
| `gql backup PATH DEST` | Create a validated native copy or `.gqlb` archive |
| `gql restore SOURCE DEST` | Restore a native file or `.gqlb` archive |
| `gql convert SOURCE DEST` | Copy between directory-backed and `.gqlite` formats |
| `gql serve PATH` | Serve the database over Bolt |
| `gql serve-root DIRECTORY` | Serve a catalog of named databases over Bolt |
| `gql mcp PATH` | Serve MCP over stdio |

`init`, `query`, `serve`, `serve-root` and `mcp` create a database that does not
exist. `stats`, `check`, `backup` and `convert` fail then.

## Querying

`query` accepts one Cypher statement per invocation. Read statements are
read-only; mutating statements are committed durably. Parameters can be passed
as inline JSON or loaded from a file:

```sh
gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params '{"name":"Alice"}'
gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params-file params.json
```

`EXPLAIN` includes the logical plan in the JSON result's `plan` field.
`PROFILE` includes its measured operator tree in `profile`. Ordinary queries
keep the compact `columns` and `rows` shape.

```sh
gql query ./people.gqlite 'EXPLAIN MATCH (p:Person) RETURN p.name'
gql query ./people.gqlite 'PROFILE MATCH (p:Person) RETURN p.name'
```

### Values in JSON

The command line, the MCP server and the web editor's HTTP API write the values
that JSON has no type for in this way:

| Cypher | JSON |
| --- | --- |
| `FLOAT` | a number with a decimal point or an exponent, or `"NaN"`, `"Infinity"`, `"-Infinity"` |
| temporal value, `POINT` | the text that `toString()` gives |
| `VECTOR` | `{"type": "FLOAT32", "coordinates": [1.0, 2.5]}` |
| byte array | text in Base64 |
| node | `{"id": 0, "labels": [], "properties": {}}` |
| relationship | `{"id": 0, "type": "T", "start": 0, "end": 1, "properties": {}}` |
| path | a list of its nodes and relationships |

In parameters, `1` is an `INTEGER`, and `1.0` and `1e3` are a `FLOAT`. Use
`date($text)` and similar functions for the other types.

Use a driver, Bolt, or MCP when you need a longer session or transaction
workflow.

## Storage paths and conversion

The database path suffix selects the storage format when it is opened:

| Path | Format |
| --- | --- |
| `data.gqlite` | Native single-file database |
| `data.db` or another suffix | Directory-backed snapshot/WAL database |

Renaming a path does not convert its format. Backups and restores must use a
matching destination suffix, or a `.gqlb` archive that preserves the source
format. To convert, create a new destination:

```sh
gql convert ./people.db ./people.gqlite
gql check ./people.gqlite
```

Conversion refuses an existing destination, preserves graph data, vectors,
schema catalogs, migration level, and read-only mode, and leaves the source
unchanged. The destination receives a new database identity.

For the storage contracts and native file layout, see the
[single-file format](operations/single-file-format.md),
[backup format](operations/backup-format.md), and
[versioning policy](compatibility/versioning-policy.md).

## Backup and restore

Create a validated same-format copy or a portable archive:

```sh
gql backup ./people.gqlite ./people-backup.gqlite
gql backup ./people.gqlite ./people-backup.gqlb
gql restore ./people-backup.gqlb ./people-restored.gqlite
```

Destinations must not already exist. Directory-backed databases contain their
snapshot, WAL segments, and schema catalogs together; back them up and restore
them as a unit. See the [getting started guide](getting-started.md) for a
short first-use walkthrough.
