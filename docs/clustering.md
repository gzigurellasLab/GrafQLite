# Running a cluster

Several servers can have copies of the same databases. If one of them stops, the
others go on, and no confirmed change is lost. A cluster is optional: the
[embedded database](sdk.md) and a [single server](serving.md) need none of this.

The commands and settings are those of Neo4j. [ADR 0003](adr/0003-cluster-replicates-commits-with-raft.md)
explains how the servers agree.

- [Start a cluster](#start-a-cluster)
- [Connect to it](#connect-to-it)
- [Copies of a database](#copies-of-a-database)
- [Add, replace and remove servers](#add-replace-and-remove-servers)
- [Encrypt the connections](#encrypt-the-connections)
- [Find the servers](#find-the-servers)
- [Load balancers and monitoring](#load-balancers-and-monitoring)
- [Backups](#backups)
- [Replicas in another cluster](#replicas-in-another-cluster)
- [After a disaster](#after-a-disaster)
- [Settings](#settings)

## Start a cluster

Start each server with the addresses of all of them. This is the first of three:

```sh
gql serve-root /var/lib/grafqlite --user neo4j --password 'use-a-secret' \
  --setting dbms.cluster.endpoints=server01:6000,server02:6000,server03:6000 \
  --setting server.default_listen_address=0.0.0.0 \
  --setting server.default_advertised_address=server01
```

The servers wait until three of them are there, and then form the cluster. Each
one keeps what it needs in its directory. After a restart it goes on where it
was, with the same command.

Any number of servers can stop, as long as more than half of those that decide
about a database are left. Three servers go on without one, and five without
two. With `dbms.cluster.minimum_initial_system_primaries_count=1` a single
server is a cluster too, and others can join it later. A directory of
`gql serve-root` becomes the first server of a cluster this way, with its
databases, users and privileges.

A server uses these ports:

| Port | For | Setting |
| --- | --- | --- |
| 7687 | clients | `server.bolt.listen_address` |
| 7474 | [load balancers](#load-balancers-and-monitoring), and clients of the [Query API](serving.md#query-api) | `server.http.listen_address` |
| 6000 | the other servers | `server.cluster.listen_address` |
| 7000 | the changes of the other servers | `server.cluster.raft.listen_address` |
| 7688 | transactions that the other servers pass | `server.routing.listen_address` |

**Whoever reaches the ports 6000, 7000 and 7688 can read and change all
databases, and has the key for the passwords of remote aliases.** Let only the
servers reach them, or [encrypt the connections](#encrypt-the-connections).

## Connect to it

With `neo4j://` and the address of any server, the driver learns about the
others, and sends writes to the server that takes them. Any server also accepts
any transaction, and passes it on if it has to. `dbms.routing.enabled=false`
switches that off.

Parts of a query can run on other servers too. A composite database is on every
server, and each server asks the others for the graphs that it has no copy of.
The same holds for `USE` in a transaction. Like all transactions, this needs a
client that connects with `neo4j://`.

After a write, a client sees its change on every server if it uses bookmarks, as
drivers do within a session. The server waits for the change, at most for
`db.transaction.bookmark_ready_timeout`.

Users, roles and privileges are the same on all servers. The options `--user`
and `--password` count only when the cluster forms.

## Copies of a database

A database has one copy, a primary, if its creation does not say more:

```cypher
CREATE DATABASE films TOPOLOGY 3 PRIMARIES 1 SECONDARY WAIT;
ALTER DATABASE neo4j SET TOPOLOGY 3 PRIMARIES;
SHOW DATABASES YIELD name, address, role, writer, currentStatus, statusMessage;
```

- A **primary** decides about changes. A change counts once more than half of the
  primaries have it on their disks. One of them, the writer, takes the changes.
- A **secondary** only gets the changes. It answers more queries, but does not
  help if primaries are lost.

`initial.dbms.default_primaries_count` and
`initial.dbms.default_secondaries_count` are the numbers for databases whose
creation does not say them. Give them before the cluster forms, or call
`dbms.setDefaultAllocationNumbers(primaries, secondaries)` later.

For one server that writes and others that only answer queries, start the first
with `dbms.cluster.minimum_initial_system_primaries_count=1`, and the others with
`server.cluster.system_database_mode=SECONDARY` and
`initial.server.mode_constraint=SECONDARY`.

## Add, replace and remove servers

A new server joins when it starts with the addresses of the others. It gets
databases once it is enabled:

```cypher
SHOW SERVERS YIELD name, address, state, health, hosting;
ENABLE SERVER '62574fd5-3fb2-4a6e-8dd7-9e2219648e51' OPTIONS {tags: ['west']};
REALLOCATE DATABASES;
```

`initial.dbms.automatically_enable_free_servers=true` makes the second command
unnecessary. To remove a server, move its databases first:

```cypher
DRYRUN DEALLOCATE DATABASES FROM SERVER '103e18f0-17b3-427f-9fa7-d82f26a4b180';
DEALLOCATE DATABASES FROM SERVER '103e18f0-17b3-427f-9fa7-d82f26a4b180';
DROP SERVER '103e18f0-17b3-427f-9fa7-d82f26a4b180';
```

`SHOW SERVERS` has the state `Deallocated` once all databases have moved.

To replace a server whose disk is lost, start a server with an empty directory.
It can have the same address. Enable it, and then remove the old one with the
commands above, which also work for a server that is away. Both have the same
address, so use the names.

To restart all servers, for example for a new version, stop one after the other
with Ctrl+C or SIGTERM, and wait until `SHOW DATABASES` shows its copies online
again before you stop the next one. A server that stops like this first lets its
[transactions end](serving.md#stop-the-server), and then hands the writes of its
databases over to other servers. After a crash, the others need some seconds to
notice that the writer is gone.

## Encrypt the connections

Each server needs a private key and a certificate for its host name, and the
certificate of the authority that signed those of all servers:

```text
/var/lib/grafqlite-certificates/
  private.key
  public.crt
  trusted/authority.crt
  revoked/                # optional, with lists of revoked certificates
```

```sh
  --setting dbms.ssl.policy.cluster.enabled=true \
  --setting dbms.ssl.policy.cluster.base_directory=/var/lib/grafqlite-certificates
```

The servers then show each other their certificates and refuse all others. So use
an authority that signs nothing else. `CALL dbms.security.reloadTLS()` reads new
files on the server that runs it. The connections of clients have
[certificates of their own](serving.md#network-access-and-security).

## Find the servers

`dbms.cluster.discovery.resolver_type` says what `dbms.cluster.endpoints` has:

| Type | Endpoints |
| --- | --- |
| `LIST` | the addresses of the servers |
| `DNS` | a name whose records have the addresses of all servers, with the port |
| `SRV` | a name with `SRV` records |
| `K8S` | nothing. The servers are the services with the labels of `dbms.kubernetes.label_selector`, whose cluster port has the name of `dbms.kubernetes.discovery.service_port_name` |

Kubernetes needs a service for each server, and an account that may list
services.

## Load balancers and monitoring

Each server answers HTTP requests about itself on the port of the
[Query API](serving.md#query-api), 7474. They need a user
and a password, unless `dbms.security.cluster_status_auth_enabled=false`:

| Request | Status 200 on |
| --- | --- |
| `/db/films/cluster/writable` | the server that takes the writes |
| `/db/films/cluster/read-only` | the other servers with a copy |
| `/db/films/cluster/available` | every server with a copy |

The other servers answer 404. `/db/films/cluster/status` and
`/dbms/cluster/status` return the state of the copies as JSON.

With `server.https.enabled=true`, a server answers the same requests on port 7473
with HTTPS. It needs `dbms.ssl.policy.https.enabled=true`, and a key and a
certificate in `dbms.ssl.policy.https.base_directory`, as
[above](#encrypt-the-connections). Then `server.http.enabled=false` switches off
the answers without encryption.

```cypher
CALL dbms.cluster.statusCheck(['films']);       // can the database take writes?
CALL dbms.cluster.checkConnectivity();          // does each server reach the others?
```

## Backups

`gql backup` makes archives [while the servers run](cli.md#backup-and-restore):

```sh
gql backup --from bolt://server01:7687 --user neo4j --password 'use-a-secret' \
  --to-path /backups '*'
```

A database can begin with an archive that all servers can read:

```cypher
CREATE DATABASE films OPTIONS {seedURI: 's3://backups/films-2027-01-31T10-20-30.backup'};
```

The address can also be a path, or begin with `file:`, `gs:` or `azb:`.
`server://name/file` is a file in the directory `seeds` of a server. An address
that ends with `/` stands for the newest archive of the database in this folder,
or of the one that `seedSourceDatabase` names. For a differential archive, the
server takes the archives that it continues from the same folder. With
`seedRestoreUntil`, the database has only the transactions before a time or
before the position of a transaction:

```cypher
CYPHER 25 CREATE DATABASE films OPTIONS {
  seedURI: 's3://backups/films-2027-01-31T10-20-30.backup',
  seedRestoreUntil: datetime('2027-01-31T09:00:00Z')
};
```

`http:`, `https:` and `ftp:` need another value of
`dbms.databases.seed_from_uri_providers`, and always the address of a single full
archive. **Whoever may create databases can read archives with the credentials
of the servers.** The archives are those of GrafQLite. It cannot read the backups
of Neo4j. A `.gqlite` file that no program has open can take the place of an
archive, such as one that `gql import` has made.

## Replicas in another cluster

A cluster can have a read-only copy of a database in another one, for a
disaster or for readers far away:

```cypher
CREATE REPLICA DATABASE films TOPOLOGY 3 PRIMARIES
OPTIONS {replicaConfig: {remote: 'films', addresses: ['server01:6000', 'server02:6000']}};
```

It asks for changes each second. Users and privileges do not come with it. The servers need to reach port 6000 of the
other cluster, and both clusters must trust the same authority if their
connections are encrypted. Add `seedURI` with an archive of the database, and
only the changes after it go over the network.

Without a connection, the clusters can share a folder of archives:

```cypher
CREATE REPLICA DATABASE films
OPTIONS {replicaConfig: {remote: 'films', pullURI: 's3://backups/'}};
```

The replica looks for a newer archive each minute, and reads it as a whole. It
cannot be read during that time. The names of the archives must begin like those
of `gql backup`.

If the other cluster is lost, let the replica take writes:

```cypher
CALL dbms.promoteReplicaDatabase('films', {});
```

It ends the connection for good. If the other cluster still runs, stop the
writes there first, as both databases go their own ways from then on.

## After a disaster

- **Some servers are gone, and `SHOW DATABASES` still works:** replace the servers
  as described [above](#add-replace-and-remove-servers). Call
  `dbms.recreateDatabase(name, {seedingServers: []})` for a database that has lost most of its
  primaries. It takes the newest copy that is left.
- **No command can change the cluster anymore:** it has lost most of the servers
  that decide about the catalogs. Follow [these steps](cli.md#a-cluster-that-has-lost-servers).
- **All servers are gone:** start a new cluster, and create the databases from
  archives. Users and privileges are not in the archives.

## Settings

`--setting NAME=VALUE` gives each of them to `gql serve-root`. Those of a new
cluster, `initial.*`, do nothing later. The setting
`dbms.routing.load_balancing.config.server_policies.NAME` has a
[routing policy of Neo4j](https://neo4j.com/docs/operations-manual/current/clustering/multi-region-deployment/multi-data-center-routing/),
which says from which servers clients read.

| Setting | Default | Meaning |
| --- | --- | --- |
| `dbms.cluster.endpoints` |  | the cluster addresses of the servers of a cluster, separated by commas. With it, serve-root is one of them |
| `dbms.cluster.discovery.resolver_type` | `LIST` | what dbms.cluster.endpoints has: the addresses themselves (LIST), names with the addresses of all servers (DNS), or a name with SRV records (SRV). With K8S, the servers are the services of Kubernetes that dbms.kubernetes.* describes |
| `dbms.cluster.minimum_initial_system_primaries_count` | `3` | the number of servers that it takes to start a new cluster |
| `server.cluster.system_database_mode` | `PRIMARY` | whether the server decides with others about the system database, or only has a copy of it |
| `server.cluster.listen_address` | `:6000` | the address at which the server waits for the other servers of the cluster |
| `server.cluster.advertised_address` | `:6000` | the address at which the other servers of the cluster find this one |
| `server.cluster.raft.listen_address` | `:7000` | the address at which the server waits for the changes of the other servers of the cluster |
| `server.cluster.raft.advertised_address` | `:7000` | the address to which the other servers of the cluster send their changes |
| `dbms.routing.enabled` | `true` | whether a server of a cluster passes transactions that it cannot run to the server that can, for clients that connect with neo4j:// |
| `server.routing.listen_address` | `:7688` | the address at which the server waits for the transactions that other servers of the cluster pass |
| `server.routing.advertised_address` | `:7688` | the address to which the other servers of the cluster pass transactions |
| `dbms.routing.driver.connection.connect_timeout` | `5s` | how long a server waits for a connection with the server to which it passes a transaction |
| `server.bolt.listen_address` | `:7687` | the address at which the server waits for clients. The options --listen and --port win over it |
| `server.bolt.additional_listen_addresses` |  | more addresses at which the server waits for clients, as it does at the first one |
| `server.bolt.advertised_address` | `:7687` | the address at which clients find the server in a cluster |
| `server.default_listen_address` | `localhost` | the host in the addresses at which the server waits, if they name none. 0.0.0.0 stands for all networks of the machine |
| `server.default_advertised_address` | `localhost` | the host in the addresses that the server tells others, if they name none |
| `dbms.kubernetes.address` | `kubernetes.default.svc:443` | the address of the API of Kubernetes |
| `dbms.kubernetes.ca_crt` | `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt` | the file with the certificate of the authority of the API of Kubernetes |
| `dbms.kubernetes.token` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | the file with the token for the API of Kubernetes. Its account needs the permission to list services |
| `dbms.kubernetes.namespace` | `/var/run/secrets/kubernetes.io/serviceaccount/namespace` | the file with the namespace of the services |
| `dbms.kubernetes.cluster_domain` | `cluster.local` | the domain in the names of services |
| `dbms.kubernetes.label_selector` |  | the labels that the services of the servers have, such as app=grafqlite |
| `dbms.kubernetes.discovery.service_port_name` | `transaction` | the name of the cluster port in the services |
| `server.http.enabled` | `true` | whether the server answers HTTP requests: those of the Query API, and in a cluster those about the cluster |
| `server.http.listen_address` | `:7474` | the address at which the server waits for HTTP requests. Its default host is that of --listen |
| `server.http.advertised_address` | `:7474` | the address for HTTP requests that SHOW SERVERS has |
| `server.https.enabled` | `false` | whether the server answers the same requests over HTTPS |
| `server.https.listen_address` | `:7473` | the address at which the server waits for HTTPS requests. Its default host is that of --listen |
| `server.https.advertised_address` | `:7473` | the address for HTTPS requests that SHOW SERVERS has |
| `dbms.security.cluster_status_auth_enabled` | `true` | whether the HTTP requests about a cluster need a user and a password |
| `db.cluster.backup.pull_interval` | `1m` | how often a replica of a database in another cluster looks for newer archives in its folder |
| `db.cluster.catchup.pull_interval` | `1s` | how often a replica of a database in another cluster asks for changes |
| `dbms.cluster.raft.leader_transfer.balancing_strategy` | `EQUAL_BALANCING` | whether the servers of a cluster share the databases whose writes they take evenly (EQUAL_BALANCING) |
| `db.cluster.raft.leader_transfer.priority_tag` |  | the tag of the servers that should take the writes of databases, before all others. db.cluster.raft.leader_transfer.priority_tag.\<database> counts for one database |
| `initial.dbms.default_primaries_count` | `1` | the number of primaries, in a new cluster, of a database whose creation does not say it |
| `initial.dbms.default_secondaries_count` | `0` | the number of secondaries, in a new cluster, of a database whose creation does not say it |
| `initial.dbms.automatically_enable_free_servers` | `false` | whether servers that join a cluster later get databases without ENABLE SERVER. Counts for a new cluster |
| `initial.server.tags` |  | the tags of the server when it joins a cluster |
| `initial.server.mode_constraint` | `NONE` | whether the server only gets primaries or only secondaries, from when it joins a cluster |
| `initial.server.allowed_databases` |  | the only databases that the server gets, from when it joins a cluster. Names can have the wildcards * and ? |
| `initial.server.denied_databases` |  | the databases that the server does not get, from when it joins a cluster. Names can have the wildcards * and ? |
| `dbms.ssl.policy.cluster.enabled` | `false` | whether the servers of a cluster encrypt their connections, and show each other their certificates |
| `dbms.ssl.policy.cluster.base_directory` | `certificates/cluster` | the directory of the files that the other settings of the policy name |
| `dbms.ssl.policy.cluster.private_key` | `private.key` | the file with the private key of the server |
| `dbms.ssl.policy.cluster.private_key_password` |  | the password of this file, if the key is encrypted |
| `dbms.ssl.policy.cluster.public_certificate` | `public.crt` | the file with the certificate of the server |
| `dbms.ssl.policy.cluster.trusted_dir` | `trusted` | the directory of the certificates that the server trusts. Who has a key for one of them, or for one that they signed, can read and change all databases |
| `dbms.ssl.policy.cluster.revoked_dir` | `revoked` | the directory of lists of revoked certificates. It need not exist |
| `dbms.ssl.policy.cluster.client_auth` | `REQUIRE` | whether a server that connects to this one must show its certificate. With another value than REQUIRE, everybody can connect |
| `dbms.ssl.policy.cluster.verify_hostname` | `true` | whether the certificate of another server must have its name |
| `dbms.ssl.policy.cluster.trust_all` | `false` | whether the server accepts every certificate. Only for finding problems |
| `dbms.ssl.policy.cluster.tls_versions` | `TLSv1.2,TLSv1.3` | the versions of TLS that the server uses |
| `dbms.ssl.policy.cluster.ciphers` |  | the cipher suites for TLSv1.2. Without a value, and for TLSv1.3, all safe ones |
| `dbms.ssl.policy.https.enabled` | `false` | whether the server has a certificate for HTTPS. server.https.enabled needs it |
| `dbms.ssl.policy.https.base_directory` | `certificates/https` | the directory of the files that the other settings of the policy name |
| `dbms.ssl.policy.https.private_key` | `private.key` | the file with the private key of the server |
| `dbms.ssl.policy.https.private_key_password` |  | the password of this file, if the key is encrypted |
| `dbms.ssl.policy.https.public_certificate` | `public.crt` | the file with the certificate of the server |
| `dbms.ssl.policy.https.trusted_dir` | `trusted` | the directory of the certificates that the server trusts when clients show theirs. It need not exist unless they have to |
| `dbms.ssl.policy.https.revoked_dir` | `revoked` | the directory of lists of revoked certificates. It need not exist |
| `dbms.ssl.policy.https.client_auth` | `OPTIONAL` | whether clients must show a certificate, in addition to their user and password |
| `dbms.ssl.policy.https.verify_hostname` | `true` | whether the certificate of another server must have its name |
| `dbms.ssl.policy.https.trust_all` | `false` | whether the server accepts every certificate. Only for finding problems |
| `dbms.ssl.policy.https.tls_versions` | `TLSv1.2,TLSv1.3` | the versions of TLS that the server uses |
| `dbms.ssl.policy.https.ciphers` |  | the cipher suites for TLSv1.2. Without a value, and for TLSv1.3, all safe ones |
| `dbms.routing.default_router` | `CLIENT` | who finds the server for a query in a cluster: the driver of a client, or the server that the client has chosen |
| `dbms.routing.client_side.enforce_for_domains` |  | the names of the server, separated by commas, for which the driver finds the server for a query even if dbms.routing.default_router is SERVER. A * stands for any characters |
| `dbms.routing.load_balancing.shuffle_enabled` | `true` | whether each routing table of a cluster has its servers in another order |
| `dbms.routing.reads_on_primaries_enabled` | `true` | whether drivers also read from the primaries of a database that do not take its writes. Without secondaries, they always do |
| `dbms.routing.reads_on_writers_enabled` | `false` | whether drivers also read from the server that takes the writes of a database. They always do if there is no other one |
| `dbms.routing_ttl` | `5m` | how long drivers use a routing table before they ask for the next one |
| `db.transaction.bookmark_ready_timeout` | `30s` | how long a server of a cluster waits for the changes that a client has seen on another one |
| `dbms.databases.seed_from_uri_providers` | `CloudSeedProvider,FileSeedProvider,ServerSeedProvider` | from where CREATE DATABASE reads archives: CloudSeedProvider for s3:, gs:, and azb:, FileSeedProvider for file:, ServerSeedProvider for server:, and URLConnectionSeedProvider for http:, https:, and ftp: |
| `server.directories.seeds` | `seeds` | the directory of the archives that server: names. It is relative to the directory of the databases |
