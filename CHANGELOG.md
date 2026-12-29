# Changelog

All notable changes to GrafQLite are documented here.

## Unreleased

### Security

- `dbms.listConnections()` showed the user names and addresses of all
  connections to every user. A user now sees their own connections, and others
  only with the privilege `SHOW TRANSACTION`. `db.clearQueryCaches()` is an
  administration procedure, as in Neo4j.
- `DENY` on the nodes of a label, or the relationships of a type, did not stop a
  write if the query did not name the label or type, as in `MATCH (n) SET n.k = 1`.
  Each write now checks the element that it changes, as in Neo4j.
- A user who could change the nodes of one label could change every node, by using
  the same variable name twice: `MATCH (n:P) WITH 1 AS x MATCH (n) SET n.k = 1`.
  The same was possible with a name that a subquery, `FOREACH` or `UNION` uses
  again, with `(n:P|Q)`, `(n:!P)` and `[r:R|S]`, and with `DELETE` of an element
  from a list.

### Breaking changes

- The case of letters in database and alias names no longer matters, and new names
  are stored in lower case, as in Neo4j. Databases with capital letters in their
  names keep them.

### Fixed

- `+`, `-`, `*` and `abs()` gave wrong results for integers above 2^53, and a wrong
  number or a `FLOAT` if the result did not fit an `INTEGER`. The results are now
  exact, and an overflow is an `ArithmeticError`, as in Neo4j.
- `range()` with an end near the largest `INTEGER` never ended, and used all the
  memory of the server.
- `CALL { USE <database> ... }` in explicit transactions of `serve-root`, when it
  names the transaction's own database: its changes were saved at once and
  `ROLLBACK` kept them, and it did not see the changes made before. `USE` and
  `CALL { USE ... }` now also work in explicit transactions of `serve`.
- `CALL { USE <database> ... }` without `RETURN` on `serve-root` removed the outer
  rows from the result.
- `USE <database>` before a schema or `SHOW` command was an error, and with
  `PROFILE` it reported success and changed nothing. `PROFILE SHOW ...` now
  returns rows too, but no profile.
- User, role and privilege commands in explicit Bolt transactions, which the
  drivers use for `execute_query`, failed with a syntax error. They now take
  effect together at `COMMIT`, and `ROLLBACK` drops them. As in Neo4j, such a
  command and a graph query cannot share a transaction. Database, alias and
  server commands still need an auto-commit transaction.
- `CREATE` and `MERGE` inside `FOREACH` can declare a variable that already exists
  outside, as in Neo4j 5.26. The outer variable keeps its value. A variable that
  is declared twice now gives a `SyntaxError` over Bolt.
- `CALL { ... }` without a scope clause used the outer variable when it declared a
  variable with the same name. It is now a new variable, as in Neo4j.
- `UNION` works in `CALL`, `COUNT`, `EXISTS` and `COLLECT` subqueries, and its parts
  can end with `FINISH`. The parts can return their columns in another order.
- Errors in the query text had the code `Neo.ClientError.Statement.ExecutionFailed`.
  They now have the code of Neo4j, such as `SyntaxError`, `ParameterMissing` or
  `ProcedureNotFound`.
- `IS` works in the place of `:` before labels and types, as in `(n IS Person)`,
  `[r IS KNOWS]`, `WHERE n IS Person` and `SET n IS Person`. `REMOVE n` without a
  label or a property was accepted and is now an error, as in Neo4j.
- Relationship types can use `!`, `&`, `%`, parentheses, `$any()` and `$all()`, as in
  `[r:!KNOWS]` and `[r:$any($types)]`. The old form `[r:A|:B]` with a variable is now
  an error, as in Neo4j: write `[r:A|B]`.

## 0.1.0 - 2026-12-29

The first release with published binaries, for Linux on x86-64 and ARM64.
Upgrade if your Bolt server has several users or you built GrafQLite from an
earlier commit: see Security.

### Security

- Any user of a Bolt server with authentication could read, change and delete
  all the data with `CALL { USE <database> ... }`. The contents of the subquery
  were not checked in explicit transactions to `graphdb serve-root`, nor outside
  them in `graphdb serve`. They now need the same privileges as other queries.
- A user with the role `reader` could change data by calling a procedure that
  writes, such as `db.create.setNodeVectorProperty`, and create names with
  `db.createLabel`, `db.createRelationshipType` and `db.createProperty`. They
  now need the same privileges as the clauses that write.
- A user without schema privileges could create and drop indexes and constraints
  by writing the command with some `CYPHER` options or by calling
  `db.index.vector.createNodeIndex`. Each schema change now checks the privilege.
- Updated Go to 1.26.12 and go-jose to 4.1.6, which fix known vulnerabilities.

### Breaking changes

- The Go module path is now `github.com/gzigurellasLab/GrafQLite`, the same as
  the repository. Replace `github.com/gzigurella/GrafQLite` in imports of the
  SDK.
- User passwords follow Neo4j's rules. A new password must have at least 8
  characters, and a user made by `CREATE USER` without a `CHANGE` clause must
  change their password at first login. Add `CHANGE NOT REQUIRED` to keep the old
  behavior.
- `exists()` accepts only a pattern, as in Neo4j 5. Replace `exists(n.name)` with
  `n.name IS NOT NULL`. It now tests the pattern: it used to be true for every
  row.
- `DROP RANGE INDEX` and `DROP POINT INDEX`, which reported success and changed
  nothing, are now errors, as in Neo4j. Use `DROP INDEX`.
- A custom role needs `WRITE` to call a custom procedure that writes.
- Removed the Pi memory extension (`pi/`, also documented as the
  `gqlite-pi-memory` package). [MCP](https://github.com/gzigurellasLab/GrafQLite/blob/master/docs/integrations/mcp.md)
  is now the
  supported way to give an agent GrafQLite memory. Existing memory is not
  deleted: it stays in `~/.pi/memory/memory.gqlite`, or in the file set by
  `PI_MEMORY_DB`. It is a regular native GrafQLite database, so `gql` can still
  open it, for example with `gql stats ~/.pi/memory/memory.gqlite`, and `gql mcp`
  can serve it to an MCP client.

### Fixed: wrong data or lost changes

- Schema commands in explicit Bolt transactions, which the drivers use for
  `execute_query`, and commands with a comment or `PROFILE` in front reported
  success and changed nothing. **If you created a constraint or an index in one
  of these ways, check that it exists** with `SHOW CONSTRAINTS` or
  `SHOW INDEXES`.
- After a failed query, a Bolt transaction could still run the messages already
  sent, and commit half of the changes.
- A Bolt session that named no database could read from or write to the database
  that another session had used on the same connection.
- `CREATE (:A&B)` and `MERGE (:A&B)` stored nodes without their labels.
- `CALL { ... FINISH }` removed the outer rows.
- A write could still reach a database that was being dropped or made read-only.

### Fixed

- Authenticated Bolt connections were closed after five minutes, even during a
  query.
- Ordinary queries built the `SHOW` catalogs, which added about 12 ms to each.
- `FOREACH` can update variables from outside.
- Cypher 5 accepts the syntax that Neo4j 5.26 accepts, such as `FINISH`,
  `INSERT` and path selectors, without the `CYPHER 25` prefix.
- `TEXT` index hints work with equality, and a hint for an index that does not
  exist is a warning instead of an error.
- Plans and `PROFILE` follow Neo4j 5.26.

### Added

- Bolt query summaries report the database, update counts, query type, timings
  and Neo4j's notifications. Bolt also supports bookmarks and the fetch size.
- `CREATE USER` and `ALTER USER` accept all of Neo4j's password clauses.
- A public Go SDK at `github.com/gzigurellasLab/GrafQLite/pkg/grafqlite`.
- A release workflow: each version tag publishes `gql` binaries with SHA-256
  checksums.
- Contribution, security, and MIT license guidance.
- Web-editor asset freshness verification in `check.sh` and CI.
- Installation, CLI, server, storage, MCP, examples, development, and
  compatibility guidance in the README.

### Known limits

- User and role commands fail in explicit transactions
  ([#131](https://github.com/gzigurellasLab/GrafQLite/issues/131)). Run them on
  their own.
- Database names are case-sensitive over Bolt
  ([#111](https://github.com/gzigurellasLab/GrafQLite/issues/111)).
- Schema commands do not work after `USE`
  ([#137](https://github.com/gzigurellasLab/GrafQLite/issues/137)).

## Release policy

The 1.0 readiness requirements are defined in
[`docs/compatibility/release-readiness.md`](docs/compatibility/release-readiness.md).
