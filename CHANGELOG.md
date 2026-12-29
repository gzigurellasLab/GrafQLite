# Changelog

All notable changes to GrafQLite are documented here.

## Unreleased

- **Security:** a user without schema privileges could create and drop indexes
  and constraints on a Bolt server, by writing the command with some `CYPHER`
  options or by calling `db.index.vector.createNodeIndex`. Each schema change
  now checks the privilege.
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
