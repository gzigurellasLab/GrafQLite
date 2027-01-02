# GrafQLite

An embedded property-graph database that aims for documented parity with Neo4j.

## Language

**Reference version**:
A Neo4j release whose documented behaviour GrafQLite must match. For 1.0 these are 5.26 and 2026.x.
_Avoid_: target version, supported version

**Documented parity**:
The state in which every behaviour in a **Reference version**'s public manuals is implemented and has evidence. It does not include undocumented internals.
_Avoid_: full compatibility, drop-in replacement

**Embedded mode**:
The default way to run GrafQLite: one `.gqlite` file opened by one process, with no server required.
_Avoid_: standalone profile, core profile

**Cluster mode**:
The optional way to run GrafQLite as several servers that replicate data by consensus.
_Avoid_: distributed mode, multi-server

**Primary**:
A copy of a database in **Cluster mode** that decides, with the other primaries, whether a change counts.
_Avoid_: core, master

**Secondary**:
A copy of a database in **Cluster mode** that only receives the changes and answers queries.
_Avoid_: read replica, follower

**Writer**:
The one **Primary** of a database that takes the changes of clients. The others choose a new one if it stops.
_Avoid_: leader (for users), master

**Replica**:
A read-only database that follows a database of another cluster.
_Avoid_: mirror, standby

**Milestone**:
A completed step toward 1.0, published as a 0.x release.
_Avoid_: phase, stage
