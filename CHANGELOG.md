# Changelog

All notable changes to GrafQLite are documented here.

## Unreleased

- **Breaking:** the Go module path is now `github.com/gzigurellasLab/GrafQLite`,
  the same as the repository. Replace `github.com/gzigurella/GrafQLite` in
  imports of the SDK.
- **Breaking:** removed the Pi memory extension (`pi/`, also documented as the
  `gqlite-pi-memory` package). [MCP](docs/integrations/mcp.md) is now the
  supported way to give an agent GrafQLite memory. Existing memory is not
  deleted: it stays in `~/.pi/memory/memory.gqlite`, or in the file set by
  `PI_MEMORY_DB`. It is a regular native GrafQLite database, so `gql` can still
  open it, for example with `gql stats ~/.pi/memory/memory.gqlite`, and
  `gql mcp` can serve it to an MCP client.
- **Breaking:** user passwords follow Neo4j's rules. A new password must have at
  least 8 characters, and a user made by `CREATE USER` without a `CHANGE` clause
  must change their password at first login. Add `CHANGE NOT REQUIRED` to keep
  the old behavior.
- Fixed schema commands in explicit Bolt transactions, which the drivers use for
  `execute_query`. They reported success and changed nothing. If you created a
  constraint or an index this way, check that it exists with `SHOW CONSTRAINTS`
  or `SHOW INDEXES`.
- Fixed user, role and privilege commands in explicit Bolt transactions, which
  the drivers use for `execute_query`. They failed with a syntax error. They now
  take effect together at `COMMIT`, and `ROLLBACK` drops them. As in Neo4j, such
  a command and a graph query cannot share a transaction. Database, alias and
  server commands still need an auto-commit transaction.
- **Breaking:** `exists()` accepts only a pattern, as in Neo4j 5. Replace
  `exists(n.name)` with `n.name IS NOT NULL`. It now tests the pattern: it used
  to be true for every row.
- **Security:** any user of a Bolt server with authentication could read, change
  and delete all the data with `CALL { USE <database> ... }`. The contents of
  the subquery were not checked in explicit transactions, nor in any query to
  `graphdb serve`. They now need the same privileges as other queries.
- **Security:** a user without schema privileges could create and drop indexes
  and constraints on a Bolt server, by writing the command with some `CYPHER`
  options or by calling `db.index.vector.createNodeIndex`. Each schema change
  now checks the privilege.
- Fixed schema commands with a comment or `PROFILE` in front. They reported
  success and changed nothing. `DROP RANGE INDEX` and `DROP POINT INDEX`, which
  did the same, are now errors, as in Neo4j. Use `DROP INDEX`.
- **Security:** a user with the role `reader` could change data on a Bolt server
  by calling a procedure that writes, such as `db.create.setNodeVectorProperty`,
  and create names with `db.createLabel`, `db.createRelationshipType` and
  `db.createProperty`. They now need the same privileges as the clauses that
  write. A custom procedure that writes needs `WRITE` or a role that includes it.
- `CREATE` and `MERGE` inside `FOREACH` can declare a variable that already
  exists outside, as in Neo4j 5.26. The outer variable keeps its value. A
  variable that is declared twice now gives a `SyntaxError` over Bolt.
- Added a public Go SDK at `github.com/gzigurellasLab/GrafQLite/pkg/grafqlite`.
- Added a release workflow. Each version tag now publishes `gql` binaries for
  Linux on x86-64 and ARM64, with SHA-256 checksums.
- Added repository contribution, security, and MIT license guidance.
- Added web-editor asset freshness verification to `check.sh` and CI.
- Expanded the root README with installation, CLI, server, storage, MCP,
  examples, development, and compatibility guidance.

## Release policy

The 1.0 readiness requirements are defined in
[`docs/compatibility/release-readiness.md`](docs/compatibility/release-readiness.md).
