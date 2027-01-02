# Coming from Neo4j

GrafQLite does what the manuals of Neo4j 5.26 and 2026.x describe: Cypher 5 and
Cypher 25, the Bolt protocol, schema, users and roles, administration, several
databases, and clusters. This includes features of Neo4j's Enterprise edition.
What works in Neo4j is meant to work here with the same result. This page has
the exceptions, and what GrafQLite adds.

The [compatibility matrix](compatibility/gap-matrix.md) names the tests behind
each area. Features of the Enterprise edition were compared with its manuals
only, not with a running server.

## Connect

```sh
gql serve ./people.gqlite --user neo4j --password secret-password
```

Neo4j's drivers and `cypher-shell` connect to `bolt://localhost:7687`, and
`neo4j://` works as well. `gql serve-root` serves several databases from a
directory. Both take settings of Neo4j, also from an unchanged
[`neo4j.conf`](serving.md#the-configuration-file-of-neo4j), and say at their
start which of them have no effect.

## Move your data

GrafQLite does not read the store files, dumps or backups of Neo4j. Export the
data as Cypher statements, for example with `apoc.export.cypher.all` and its
option `format: 'cypher-shell'`, and run the file:

```sh
cypher-shell -a bolt://localhost:7687 -u neo4j -p secret-password -f export.cypher
```

`LOAD CSV` is another way. The server reads its files from the directory of
`--import-dir`, or from HTTP, FTP and [cloud
storage](serving.md#files-in-cloud-storage).

`gql import full` is the way for much data. It reads the same CSV and Parquet files as
`neo4j-admin database import full`, see [Importing CSV
files](cli.md#importing-csv-files). `gql import incremental` adds, changes, and
deletes data in a database that exists.

## The commands of neo4j-admin

Options have the same names where the command of GrafQLite can do the same.
[The CLI](cli.md) describes them.

| `neo4j-admin` | GrafQLite |
| --- | --- |
| `backup aggregate`, `database aggregate-backup` | `gql aggregate-backup` |
| `backup inspect` | `gql inspect-backup` |
| `database backup` | `gql backup --from` |
| `database check` | `gql check` |
| `database copy` | `gql copy` |
| `database dump`, `database load` | `gql backup PATH DEST.gqlb`, `gql restore` |
| `database import full`, `incremental` | `gql import full`, `gql import incremental` |
| `database info` | `gql info` |
| `database migrate` | No need: a file of an older version becomes a new one when it is opened |
| `database restore` | `gql restore` |
| `dbms set-initial-password` | `gql set-initial-password` |
| `dbms set-default-admin` | None: `GRANT ROLE admin TO name` |
| `dbms unbind-system-db`, `server unbind` | `gql unbind-system-db`, `gql unbind-server` |
| `server console` | `gql serve-root` |
| `server start`, `stop`, `restart`, `status` | None: use the service manager of the system, or containers |
| `server validate-config` | `gql validate-config` |
| `server get-id` | None: `SHOW SERVERS` has the IDs |
| `server memory-recommendation` | None: there are no heap and page cache whose sizes need a choice. See [Memory](serving.md#memory) |
| `server migrate-configuration` | None: a `neo4j.conf` of version 5 or 2026.x works as it is |
| `server report`, `server license`, `database upload`, `fleet` | None: these are for Neo4j's support, licences, and cloud service |

## What is missing

| | |
| --- | --- |
| Plugins in Java | No APOC, Graph Data Science, or own procedures in Java. A Go program that embeds GrafQLite can [register functions and procedures](sdk.md) |
| Neo4j Browser | `gql serve --web` starts a [web editor](serving.md#web-editor) of its own, with an [HTTP API](http-api.md) of its own |
| `LOAD CSV ... WITH SECRET` | New in Neo4j 2026.12. Its manuals do not describe yet how to manage the secrets |
| Sharded databases | Not part of the Enterprise edition, but of a product of its own, Infinigraph |
| Metrics of the JVM | [All others](metrics.md) have Neo4j's names |

## What is different

- **The whole graph is in memory.** The file is for durability. A database needs
  enough memory for all its nodes and relationships.
- **Internal ids differ**, and so does everything that depends on them, such as
  the order of rows without `ORDER BY`. Neo4j does not promise either.
- **Plans differ.** `EXPLAIN` and `PROFILE` use Neo4j's operators, but the
  planner can choose others, and it counts other numbers of database hits. All
  values of `CYPHER runtime=` are accepted, and have no effect on results.
- **Scores of approximate vector search** can differ, because the index is
  another one.
- **Texts of a few errors** differ. Their codes are those of Neo4j.

## What GrafQLite adds

- A database is [one file](operations/single-file-format.md), and a program can
  [embed it](sdk.md) without a server.
- [AI agents](integrations/mcp.md) can use a database over MCP.
- Users, roles, several databases and clusters need no licence.
- Some statements work that Neo4j refuses. An extension never changes the result
  of a statement that works in Neo4j.
