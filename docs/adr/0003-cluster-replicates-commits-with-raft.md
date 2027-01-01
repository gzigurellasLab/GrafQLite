# The cluster replicates commits with Raft

Cluster mode needs copies of a database that stay equal, and a leader that is replaced when its server fails. Each database, and the catalog of databases and users, gets a Raft group of its own. What the group agrees on are committed changes, as they are written to the `.gqlite` file, and not the queries that made them: a query can have another result on another server, a change cannot.

We use the library `go.etcd.io/raft/v3` (Apache 2.0) for the algorithm. Storage, network, and snapshots are ours, in `internal/consensus` and above it.

## Considered options

- Write the algorithm ourselves: no dependency, but errors in it lose data and are hard to find.
- `hashicorp/raft`: brings its own storage and network, which we would have to bend to several groups in one server.
- Extend the copies over Bolt that the database manager already makes: they have no common order of changes, so two servers could both accept writes.

## Consequences

- A write is confirmed when most of the primaries have it on disk. With three primaries, one can fail.
- Every write goes through the leader of its database.
- The SDK does not import this code, and a test checks that. One `.gqlite` file without a server works as before.
