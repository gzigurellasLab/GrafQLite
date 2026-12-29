# Changelog

All notable changes to GrafQLite are documented here.

## Unreleased

- **Security:** any user of a Bolt server with authentication could read, change
  and delete all the data with `CALL { USE <database> ... }`. The contents of
  the subquery were not checked in explicit transactions, nor in any query to
  `graphdb serve`. They now need the same privileges as other queries.
- **Security:** a user without schema privileges could create and drop indexes
  and constraints on a Bolt server, by writing the command with some `CYPHER`
  options or by calling `db.index.vector.createNodeIndex`. Each schema change
  now checks the privilege.
- **Security:** a user with the role `reader` could change data on a Bolt server
  by calling a procedure that writes, such as `db.create.setNodeVectorProperty`,
  and create names with `db.createLabel`, `db.createRelationshipType` and
  `db.createProperty`. They now need the same privileges as the clauses that
  write. A custom procedure that writes needs `WRITE` or a role that includes it.
- Added a public Go SDK at `github.com/gzigurella/GrafQLite/pkg/grafqlite`.
- Restored the GitHub Actions release workflow and corrected its openCypher
  release-gate dependency.
- Added repository contribution, security, and MIT license guidance.
- Added web-editor asset freshness verification to `check.sh` and CI.
- Expanded the root README with installation, CLI, server, storage, MCP, Pi,
  examples, development, and compatibility guidance.

## Release policy

The 1.0 readiness requirements are defined in
[`docs/compatibility/release-readiness.md`](docs/compatibility/release-readiness.md).
