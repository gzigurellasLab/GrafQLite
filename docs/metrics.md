# Metrics

`gql serve` and `gql serve-root` measure how they are doing. They can give the
metrics to [Prometheus](#prometheus) and to [Graphite](#graphite), and write
them to [CSV files](#csv-files). The metrics have the names of Neo4j, so that
its dashboards and alerts work. They do not have queries or data, but the names
of the databases.

## Prometheus

[Prometheus](https://prometheus.io) asks the server for the metrics:

```sh
gql serve-root ./databases --setting server.metrics.prometheus.enabled=true
curl http://localhost:2004/metrics
```

```text
# HELP neo4j_database_neo4j_transaction_committed_total neo4j.database.neo4j.transaction.committed: The number of committed transactions.
# TYPE neo4j_database_neo4j_transaction_committed_total counter
neo4j_database_neo4j_transaction_committed_total 42
```

In the names, `_` replaces dots, and a counter ends with `_total`. A histogram is
a summary with the quantiles 0.5, 0.75, 0.95, 0.98, 0.99, and 0.999 of the last
1,024 values.

The address asks for no password and does not encrypt. Without the setting
`server.metrics.prometheus.endpoint`, only programs on the same computer reach
it.

## Graphite

The server sends the metrics to [Graphite](https://graphiteapp.org), or to
another program that understands its text protocol, every 30 seconds:

```sh
gql serve-root ./databases \
  --setting server.metrics.graphite.enabled=true \
  --setting server.metrics.graphite.server=graphite.example.com:2003
```

A histogram becomes several values, such as
`neo4j.database.neo4j.db.query.execution.latency.millis.p95`. The others are
`count`, `max`, `mean`, `min`, `stddev`, `p50`, `p75`, `p98`, `p99`, and `p999`.
The connection is not encrypted.

## CSV files

With a directory for metrics, the server adds a row to a file for each metric
every 30 seconds:

```sh
gql serve-root ./databases --setting server.directories.metrics=./metrics
tail -n 1 ./metrics/neo4j.database.neo4j.transaction.committed.csv
```

```text
1798817400,42
```

The first column is the time in seconds since 1970. The columns have the names
`t` and `value` for a gauge, `t` and `count` for a counter, and for a histogram
`t` and the names that Graphite gets. A full file is compressed and gets the name
`….csv.01.zip`. Neo4j writes the files without being asked. GrafQLite needs the
directory.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `server.metrics.enabled` | `true` | whether the server has metrics |
| `server.metrics.prometheus.enabled` | `false` | whether Prometheus can read them |
| `server.metrics.prometheus.endpoint` | `localhost:2004` | the address for Prometheus |
| `server.metrics.graphite.enabled` | `false` | whether the server sends them to Graphite |
| `server.metrics.graphite.server` | `:2003` | the address of Graphite |
| `server.metrics.graphite.interval` | `30s` | the time after which it sends them again |
| `server.directories.metrics` | | the directory of the CSV files |
| `server.metrics.csv.enabled` | `true` | whether the server writes CSV files if it has the directory |
| `server.metrics.csv.interval` | `30s` | the time between two rows |
| `server.metrics.csv.rotation.size` | `10.00MiB` | the size at which a file is full, or `0` for no limit |
| `server.metrics.csv.rotation.keep_number` | `7` | how many full files the server keeps for each metric |
| `server.metrics.csv.rotation.compression` | `ZIP` | `ZIP`, `GZ`, or `NONE` for full files |
| `server.metrics.filter` | as in Neo4j | the metrics that the server has: patterns with `*` and `?`, separated by commas |
| `server.metrics.deny_filter` | | the metrics that it does not have, although the filter has them |
| `server.metrics.prefix` | `neo4j` | the beginning of all names |

The default filter has what most people need. `SHOW SETTINGS
'server.metrics.filter'` shows it, and `server.metrics.filter=*` selects
everything.

## Metrics of the server

The names begin with `neo4j.dbms.`. Counters begin with 0 when the server
starts. Connections from other servers of a cluster do not count.

| Name | Kind | Meaning |
| --- | --- | --- |
| `bolt.accumulated_processing_time` | counter | the milliseconds in which the server handled messages |
| `bolt.connections_closed` | counter | the number of those that have ended |
| `bolt.connections_idle` | gauge | the number of the other open connections |
| `bolt.connections_opened` | counter | the number of connections from clients so far |
| `bolt.connections_running` | gauge | the number of connections with a message that the server handles now |
| `bolt.messages_done` | counter | the number of messages that the server has handled |
| `bolt.messages_failed` | counter | the number of messages with an error |
| `bolt.messages_received` | counter | the number of messages from clients |
| `bolt.messages_started` | counter | the number of messages that the server has begun to handle |
| `cluster.discovery.memberset.reachable` | gauge | the number of servers of the cluster that answer, with this one |
| `cluster.discovery.memberset.unreachable` | gauge | the number of servers of the cluster that do not answer |
| `db.operation.count.create` | counter | the number of databases that this server created |
| `db.operation.count.drop` | counter | the number of databases that a command dropped |
| `db.operation.count.failed` | counter | the number of commands for databases that failed |
| `db.operation.count.start` | counter | the number of databases that a command started |
| `db.operation.count.stop` | counter | the number of databases that a command stopped |
| `db.state.count.desired_started` | gauge | the number of databases that should run on this server |
| `db.state.count.failed` | gauge | the number of databases of this server that failed |
| `db.state.count.hosted` | gauge | the number of databases that run on this server |
| `routing.query.count.local` | counter | the number of queries that this server executed |
| `routing.query.count.remote_external` | counter | the number of queries on remote databases |
| `routing.query.count.remote_internal` | counter | the number of queries that another server of the cluster executed |
| `vm.cpu_load.process` | gauge | the part of all processors that the server uses, from 0 to 1 |
| `vm.cpu_load.system` | gauge | the part of all processors that is in use, from 0 to 1 |
| `vm.file.descriptors.count` | gauge | the number of open files and connections |
| `vm.file.descriptors.maximum` | gauge | how many files and connections can be open |
| `vm.gc.count.go` | counter | the number of garbage collections |
| `vm.gc.time.go` | counter | milliseconds of processor time for garbage collection |
| `vm.heap.committed` | gauge | bytes that the server has reserved for objects |
| `vm.heap.max` | gauge | the limit of the memory in bytes |
| `vm.heap.used` | gauge | bytes of the objects in memory |
| `vm.pause_time` | counter | milliseconds in which garbage collection stopped the server |
| `vm.threads.virtual` | gauge | the number of goroutines |
| `vm.threads` | gauge | the number of threads |

## Metrics of a database

The names begin with `neo4j.database.<name>.`. Each server of a cluster has
those of its own copies, and the database `system` has the ones about
transactions and queries. Only a cluster has those that begin with `cluster.`. If
`cluster.raft.is_leader` is 0 on all servers for some time, nobody can write.

| Name | Kind | Meaning |
| --- | --- | --- |
| `check_point.duration` | gauge | the milliseconds that the last one took |
| `check_point.events` | counter | the number of checkpoints since the database started |
| `check_point.total_time` | counter | the milliseconds that they took |
| `cluster.raft.append_index` | gauge | the number of the last change in the log of this server |
| `cluster.raft.applied_index` | gauge | the number of the last change that the copy of the database has |
| `cluster.raft.commit_index` | gauge | the number of the last change that this server knows to be confirmed |
| `cluster.raft.elections_triggered` | counter | the number of elections that this server started |
| `cluster.raft.is_leader` | gauge | 1 if this server takes the writes, and 0 otherwise |
| `cluster.raft.last_leader_message` | gauge | the milliseconds since the last message of the leader |
| `cluster.raft.pre_elections_triggered` | counter | the number of times that it asked whether it could win one |
| `cluster.raft.replication_attempt` | counter | the same number, because the server proposes each change once |
| `cluster.raft.replication_fail` | counter | the number of its changes that were refused |
| `cluster.raft.replication_maybe` | counter | the number of its changes of which it does not know whether they are confirmed |
| `cluster.raft.replication_new` | counter | the number of changes that this server proposed |
| `cluster.raft.replication_success` | counter | the number of its changes that are confirmed |
| `cluster.raft.term` | gauge | the number of the last election |
| `db.query.execution.failure` | counter | the number of queries with an error |
| `db.query.execution.latency.millis` | histogram | the milliseconds until queries without an error have a result |
| `db.query.execution.success` | counter | the number of queries without an error |
| `ids_in_use.node` | gauge | the number of nodes |
| `ids_in_use.property` | gauge | the number of property names |
| `ids_in_use.relationship_type` | gauge | the number of relationship types |
| `ids_in_use.relationship` | gauge | the number of relationships |
| `index.fulltext.populated` | counter | the number of fulltext indexes that were created since the database started |
| `index.fulltext.queried` | counter | the number of times that queries read a fulltext index |
| `index.lookup.populated` | counter | the number of lookup indexes that were created since the database started |
| `index.lookup.queried` | counter | the number of times that queries read a lookup index |
| `index.point.populated` | counter | the number of point indexes that were created since the database started |
| `index.point.queried` | counter | the number of times that queries read a point index |
| `index.range.populated` | counter | the number of range indexes that were created since the database started |
| `index.range.queried` | counter | the number of times that queries read a range index |
| `index.text.populated` | counter | the number of text indexes that were created since the database started |
| `index.text.queried` | counter | the number of times that queries read a text index |
| `index.vector.populated` | counter | the number of vector indexes that were created since the database started |
| `index.vector.queried` | counter | the number of times that queries read a vector index |
| `neo4j.count.node` | gauge | the number of nodes |
| `neo4j.count.relationship_types` | gauge | the number of relationship types |
| `neo4j.count.relationship` | gauge | the number of relationships |
| `store.size.database` | gauge | the bytes of the files without separate transaction logs |
| `store.size.full` | gauge | the bytes of all files |
| `transaction.active_read` | gauge | the number of open transactions that have not written |
| `transaction.active_write` | gauge | the number of open transactions that have written |
| `transaction.active` | gauge | the number of open transactions |
| `transaction.committed_read` | counter | the number of committed transactions that only read |
| `transaction.committed_write` | counter | the number of committed transactions that wrote |
| `transaction.committed` | counter | the number of committed transactions |
| `transaction.last_closed_tx_id` | counter | the number of the last transaction that wrote |
| `transaction.last_committed_tx_id` | counter | the number of the last transaction that wrote |
| `transaction.peak_concurrent` | counter | the most transactions that were open at once |
| `transaction.rollbacks_deadlocked` | counter | the number of transactions that were rolled back because of a deadlock |
| `transaction.rollbacks_read` | counter | the number of transactions that only read and were rolled back |
| `transaction.rollbacks_write` | counter | the number of transactions that wrote and were rolled back |
| `transaction.rollbacks` | counter | the number of transactions that were rolled back |
| `transaction.started` | counter | the number of transactions |
| `transaction.terminated_read` | counter | the number of those that only read |
| `transaction.terminated_write` | counter | the number of those that wrote |
| `transaction.terminated` | counter | the number of transactions that a user or a time limit ended |

## What is different from Neo4j

- The metrics `vm.…` are about the process of GrafQLite, which has no Java
  virtual machine: `vm.threads.virtual` is the number of goroutines, and
  `vm.gc.time.go` and `vm.gc.count.go` are about its only garbage collector. The
  load of the processors, the threads, and the open files are only known on
  Linux.
- A transaction writes from its first query that can write. Neo4j waits for the
  first change.
- Without an equivalent, these metrics do not exist: `page_cache.…`, because the
  graph is in memory, `dbms.pool.…`, `bolt_driver.…`, `cypher.cache.…`,
  `vm.memory.…`, and `server.threads.jetty.…`.
- There are no MBeans for JMX.
