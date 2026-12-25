# Documented Neo4j parity defines 1.0

GrafQLite began as an embedded, local database, and could have released 1.0 with its known compatibility gaps declared. We decided instead that 1.0 requires every behaviour documented for Neo4j 5.26 and 2026.x, including Enterprise features and a real cluster. When local simplicity and Neo4j compatibility conflict, compatibility wins.

## Considered options

- Freeze features and release with declared `PARTIAL` areas: much sooner, but not the product we want 1.0 to be.
- Set a finite list of cases for each area: easier to finish, but leaves documented behaviour uncovered.

## Consequences

- 1.0 is distant, so each completed milestone is published as a 0.x release: a clean base first, then 5.26 Community, 2026.x, single-node Enterprise, and the cluster.
- Cluster mode is optional. A single `.gqlite` file with no server remains the default and must not depend on cluster code.
- SDK, CLI, Bolt, documented Cypher, MCP, and the web editor's HTTP API and startup options are stable from 1.0. The editor's appearance is not.
