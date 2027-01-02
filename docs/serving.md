# Serving databases and using the web editor

GrafQLite can expose a database over Bolt and can serve its local browser
editor alongside the Bolt endpoint.

## Local serving

The default Bolt listener is loopback-only:

```sh
gql serve ./people.gqlite
```

The server listens on `127.0.0.1:7687` by default. It exposes the
Neo4j-oriented Bolt surface used by the official Python and JavaScript driver
checks.

The server speaks the Bolt versions 4.0 to 4.4, 5.0 to 5.4, 5.6 to 5.8, 6.0 and
6.1, so drivers for Neo4j 4, 5 and 2025 or later can connect. Drivers of version
6 send and receive a `VECTOR` as their own vector type, and with Bolt 6.1 a
`UUID` too. An older driver receives the coordinates of a vector as a list, and a
`UUID` as a text.

## Stop the server

Ctrl+C, `systemctl stop` and `docker stop` all end the server in an orderly way:
it takes no new clients, and closes the connections without a transaction.
Transactions can go on for up to 10 seconds, or as long as
`db.shutdown_transaction_end_timeout` says. A second Ctrl+C does not wait.
Docker kills a container after 10 seconds, so give it more time with
`docker stop --time 20`.

Nothing committed is lost if the server cannot stop like this, for example
after `kill -9` or a power cut.

## Memory

A query that needs more memory than the machine has fails with
`Neo.TransientError.General.MemoryPoolOutOfMemoryError`, and the server goes
on. The limit is the memory of the machine or container, less a quarter of it
or 4 GiB, whichever is smaller. Set `GOMEMLIMIT` (for example `GOMEMLIMIT=2GiB`)
for a lower limit. On systems other than Linux only `GOMEMLIMIT` sets a limit.

## Web editor

Start the database with the browser editor enabled:

```sh
gql serve ./people.gqlite --web
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). The editor supports
graph exploration, search, pagination, Cypher queries, node and relationship
editing, schema notes, and configurable layouts and themes. It has write
access and is intentionally loopback-only by default.

The editor has no login, so it refuses the requests that other web sites make
in your browser, with the status 403: a request must name `localhost` or a
loopback address as its host, and a change must come from the editor itself or
from a program that is not a browser. A reverse proxy in front of the editor has
to send `Host: localhost` and must have a login of its own.

The editor loads results in pages of at most 1,000 rows. **Load more** requests
the next page, and exports include the rows loaded so far. Graph rendering has
separate visible-node and relationship caps so a large result cannot make the
browser unresponsive. [HTTP API](http-api.md) describes the requests that the
editor uses, for programs of your own.

Use `--web-port` or `--web-listen` to change the HTTP endpoint. The editor
source lives in `webapp/` and its bundled assets are embedded in the Go binary.
Frontend changes and asset freshness are checked by `./check.sh frontend`.

## Query API

The server also takes Cypher over HTTP, for programs without a Bolt driver. It
has the [Query API of Neo4j](https://neo4j.com/docs/query-api/current/) at port
7474 of the address of `--listen`:

```sh
curl http://localhost:7474/db/neo4j/query/v2 -u neo4j:secret-password \
  -H 'Content-Type: application/json' \
  -d '{"statement": "MATCH (p:Person {name: $name}) RETURN p.age", "parameters": {"name": "Ada"}}'
```

```json
{"data":{"fields":["p.age"],"values":[[36]]},"queryType":"r","bookmarks":["…"]}
```

Users, privileges, and limits are those of Bolt. All of the manual works:
transactions over several requests, JSON with types, and results line by line.
`GET /` returns the addresses of the server without a login.
Older clients can use the [HTTP API](https://neo4j.com/docs/http-api/current/) at
`/db/neo4j/tx`, which Neo4j has deprecated.

- `server.http.listen_address` sets another address, and
  `server.http.enabled=false` switches HTTP off. If another program has port
  7474, the server says so and starts without HTTP, unless a setting asks for it.
- Passwords and data are not encrypted. For HTTPS at port 7473, set
  `server.https.enabled=true` and `dbms.ssl.policy.https.enabled=true`, and put
  `private.key` and `public.crt` into the directory of
  `dbms.ssl.policy.https.base_directory`. With `--tls-cert`, the server offers
  plain HTTP only if `server.http.enabled=true` asks for it.
- A server without users refuses the requests that other web sites make in your
  browser, as the [web editor](#web-editor) does.

| Setting | Default | Meaning |
| --- | --- | --- |
| `server.queryapi.transaction_idle_timeout` | `1m` | how long a transaction of the Query API can be without requests before it ends |
| `server.http.transaction_idle_timeout` | `30s` | the same for a transaction of the HTTP API before the Query API |
| `server.http_enabled_modules` | `TRANSACTIONAL_ENDPOINTS,UNMANAGED_EXTENSIONS,BROWSER,ENTERPRISE_MANAGEMENT_ENDPOINTS,QUERY_API_ENDPOINTS` | what the server answers over HTTP. QUERY_API_ENDPOINTS is the Query API, TRANSACTIONAL_ENDPOINTS the HTTP API before it, and ENTERPRISE_MANAGEMENT_ENDPOINTS the questions about a cluster. The others have no effect |
| `server.http_enabled_transports` | `HTTP1_1,HTTP2` | the versions of HTTP that the server takes |
| `dbms.security.http_access_control_allow_origin` | `*` | which web site may use the answers in a browser. A server without users accepts only requests of the site that this names, and not those of all sites |
| `dbms.security.http_strict_transport_security` |  | the header Strict-Transport-Security of answers over HTTPS, which tells browsers not to use HTTP. It is not sent without a value |
| `server.http.x_forward.enabled` | `true` | whether the addresses that the server returns are those of a proxy that sends X-Forwarded-Host and X-Forwarded-Proto |
| `server.http.x_forward.allow_hosts` |  | the hosts that X-Forwarded-Host can name, separated by commas. Without a value, all |
| `server.http.x_forward.allow_proxies` |  | the IP addresses of the proxies that can send these headers. Without a value, all |
| `server.http.x_forward.private_ips_enabled` | `false` | whether X-Forwarded-Host can name a private address |
| `dbms.logs.http.enabled` | `false` | whether the server writes each HTTP request to http.log. Needs server.directories.logs |

## Network access and security

Non-loopback Bolt binds require authentication:

```sh
gql serve ./people.gqlite --listen 0.0.0.0 \
  --user gql --password 'use-a-secret'
```

For TLS, provide a certificate and private key:

```sh
gql serve ./people.gqlite --listen 0.0.0.0 \
  --user gql --password 'use-a-secret' \
  --tls-cert server.crt --tls-key server.key
```

Separate read and write principals can be configured with
`--reader-user`/`--reader-password` and
`--writer-user`/`--writer-password`. The configured `--user` remains the
administrator. After three wrong passwords in a row, a user cannot log in for
five seconds, as in Neo4j. TLS requires version 1.2 or newer.

The server stores users, roles, and privileges in `auth.json` in the root, or in
`<database>.auth.json` for one database. Keep this file in your backups. If it is
damaged, the server does not start, as it would not know what to deny.

Once there are users, clients have to log in, also if a later start has no `--user`.
So the options are necessary only once, and a password need not be in the command line.
If a start has them, they replace the stored password of that user.
`gql set-initial-password` is another way to the first user, `neo4j`:

```sh
gql set-initial-password ./data < password.txt
gql serve-root ./data --listen 0.0.0.0
```

| `dbms.security.auth_enabled` | |
| --- | --- |
| not set | clients have to log in if there are users |
| `true` | as in Neo4j: without users, the server makes the user `neo4j` with the password `neo4j`, which the first login has to change |
| `false` | nobody has to log in, and only this computer can connect |

To replace the certificate without a restart, write the new files over the old
ones and run `CALL dbms.security.reloadTLS()` as administrator. New connections
use the new certificate. If the files are not valid, the call fails and the
server keeps the old certificate.

The settings of Neo4j can take the place of the two options:

```sh
gql serve ./people.gqlite --listen 0.0.0.0 --user gql --password 'use-a-secret' \
  --setting server.bolt.tls_level=REQUIRED \
  --setting dbms.ssl.policy.bolt.enabled=true \
  --setting dbms.ssl.policy.bolt.base_directory=./certificates
```

The directory has the files `private.key` and `public.crt`. If the key is
encrypted, `dbms.ssl.policy.bolt.private_key_password` is its password. With
`server.bolt.tls_level=OPTIONAL`, the server also takes connections without
encryption. With `dbms.ssl.policy.bolt.client_auth=REQUIRE`, clients need a
certificate too, which one in the directory `trusted` has signed. The directory
`revoked` can have lists of revoked certificates. The other settings of
`dbms.ssl.policy.bolt.` are those of a [cluster](clustering.md#settings).

To wait for clients at more than one address, name the others with
`--setting server.bolt.additional_listen_addresses=10.0.0.5:7687,[::1]:7688`. The
same users and the same encryption apply to all of them.

Programs on the same computer can connect through a file instead of a port:

```sh
--setting server.bolt.unix_socket_enabled=true \
--setting server.bolt.unix_socket_path=/run/gql/bolt.sock \
--setting server.bolt.unix_socket_permission_mask=rw-rw----
```

The address for drivers is `bolt+unix:///run/gql/bolt.sock`. The users are the
same, and there is no encryption. Clients need the right to write the file, which
only the user of the server has by default. The server removes the file when it
stops. After a crash, it starts again only if you remove the file, or with
`server.bolt.unix_socket_delete=true`.

With `server.bolt.unix_socket_auth=false`, clients of the file need no login and
may do everything. This helps if nobody knows the password of an administrator
anymore. Leave the permissions of the file at the default then, so that only the
user of the server has this access.

The web editor has write access and does not add authentication, so keep it on
loopback or place it behind an appropriately secured network boundary.

### Rules about users

Auth rules give roles to users with certain tags, and property rules can compare
properties with the tags. The server evaluates the tags only with this setting:

```sh
--setting dbms.security.abac.authorization_providers=native
```

The value can also have identity providers, so that auth rules can read the
claims in a token with `abac.oidc.user_attribute()`.

### Single sign-on

Users can log in with a token of an identity provider that speaks OpenID Connect,
such as Okta, Microsoft Entra ID, or Keycloak. The settings are those of Neo4j. In
them, `work` is a name that you choose:

```sh
gql serve-root ./data --listen 0.0.0.0 --user neo4j --password 'use-a-secret' \
  --setting dbms.security.authentication_providers=oidc-work,native \
  --setting dbms.security.authorization_providers=oidc-work,native \
  --setting dbms.security.oidc.work.well_known_discovery_uri=https://login.example.com/.well-known/openid-configuration \
  --setting dbms.security.oidc.work.audience=grafqlite \
  --setting dbms.security.oidc.work.claims.username=email \
  --setting dbms.security.oidc.work.claims.groups=groups \
  --setting 'dbms.security.oidc.work.authorization.group_to_role_mapping=staff=reader;it=admin'
```

| Setting | What it says |
| --- | --- |
| `authentication_providers` | Who checks the logins |
| `authorization_providers` | Who gives the roles: `native` stands for `GRANT ROLE` in this server, `oidc-work` for the groups in the token |
| `require_local_user=true` | Only users whom `CREATE USER … SET AUTH 'oidc-work' {SET ID '…'}` names can log in |
| `auth_cache_ttl` | How long a login holds, 10 minutes by default. Drivers then log in again on their own |
| `allow_oidc_credential_forwarding_enabled=true` | Remote aliases with `OIDC CREDENTIAL FORWARDING` can be used. They pass the token of the user on to another server |

Without `group_to_role_mapping`, a group gives the role with its name. A group
whose role does not exist gives nothing.

With both `native` and `oidc-work` in `authorization_providers`, somebody whose
token has the name of a user of this server also gets the roles of that user. Use
a claim that people cannot choose themselves, or `require_local_user`.

Settings such as `display_name`, `auth_endpoint`, and `params` are for clients that
show a login page. The server accepts them and does not pass them on.

### Passwords in an LDAP directory

The server can check passwords in a directory such as OpenLDAP or Active
Directory, and give roles to its groups. The settings are those of Neo4j:

```sh
gql serve-root ./data --listen 0.0.0.0 --user neo4j --password 'use-a-secret' \
  --setting dbms.security.authentication_providers=ldap,native \
  --setting dbms.security.authorization_providers=ldap,native \
  --setting dbms.security.ldap.host=ldaps://ldap.example.com \
  --setting 'dbms.security.ldap.authentication.user_dn_template=uid={0},ou=users,dc=example,dc=com' \
  --setting 'dbms.security.ldap.authorization.user_search_base=ou=users,dc=example,dc=com' \
  --setting 'dbms.security.ldap.authorization.group_to_role_mapping="cn=staff,ou=groups,dc=example,dc=com"=reader'
```

The server asks the providers in their order. With `native` in the list, the users
of this server can still log in when the directory does not answer.

- Use `ldaps://` or `dbms.security.ldap.use_starttls=true`. Without them, passwords
  cross the network in clear text. The server trusts the certificates that its
  operating system trusts.
- With `dbms.security.ldap.authorization.use_system_account=true`, a system account
  reads the groups. Changes of groups then hold after `auth_cache_ttl`, without a
  new login. Without it, drivers log in again after that time.
- `SHOW SETTINGS` hides `dbms.security.ldap.authorization.system_password`, but other
  users of the computer can see the options of a command.
- The directory has to limit wrong passwords. `dbms.security.auth_max_failed_attempts`
  counts only those for users of this server.
- The server does not ask other directories to which the directory refers, and it
  does not remember passwords.

## Files for LOAD CSV

Without further options, `LOAD CSV` can read every file that the server process
can read, and any user who may run queries can use it. Give a directory to
limit it, as with Neo4j's `server.directories.import`:

```sh
gql serve ./people.gqlite --import-dir ./import
```

`LOAD CSV FROM 'file:///people.csv'` then reads `./import/people.csv`, and no
path with `..` leaves the directory. Links inside it are followed. Queries
written for Neo4j, whose default configuration has such a directory, need no
change. `http`, `https` and `ftp` sources are not affected.

### Files in cloud storage

`LOAD CSV FROM 's3://bucket/folder/people.csv'` reads an object of Amazon S3.
The server looks for credentials and for the region where the AWS tools do:

1. the variables `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`,
   `AWS_SESSION_TOKEN` and `AWS_REGION`
2. the files `~/.aws/credentials` and `~/.aws/config`, with the profile that
   `AWS_PROFILE` names
3. the role of the container or of the EC2 machine that runs the server

Without any it can read public objects. `AWS_ENDPOINT_URL_S3` names another
storage with the same interface, such as MinIO.

`gs://bucket/folder/people.csv` names an object of Google Cloud Storage. Here
the credentials come from the JSON file that `GOOGLE_APPLICATION_CREDENTIALS`
names, from `gcloud auth application-default login`, or from the service account
of the machine at Google that runs the server.

`azb://account/container/folder/people.csv` names a blob of Azure. The
credentials are, in this order:

1. the application of `AZURE_TENANT_ID` and `AZURE_CLIENT_ID`, with
   `AZURE_CLIENT_SECRET` or `AZURE_FEDERATED_TOKEN_FILE`
2. the identity of the machine or the container at Azure that runs the server
3. the login of the Azure command line, `az login`

**Every user who may load data can read what the credentials can read.** Give
the server credentials only for the files to import, or take the privilege away
from those who do not need it: `REVOKE LOAD ON ALL DATA FROM PUBLIC`. The
privileges `LOAD ON CIDR` count for the address of the storage.

## The default version of Cypher

A query without a prefix such as `CYPHER 25` runs as Cypher 5. Another default
makes the prefix unnecessary, as with Neo4j's `db.query.default_language`:

```sh
gql serve ./people.gqlite --default-language 25
```

It also holds for the web editor. `serve-root` gives the option to the databases
that it creates from then on, and keeps the language of the others. To change
one, run `ALTER DATABASE films SET DEFAULT LANGUAGE CYPHER 25`.

## Settings

`--setting` gives a value to a setting of Neo4j's configuration file:

```sh
gql serve ./people.gqlite --setting db.transaction.timeout=30s \
  --setting dbms.security.auth_minimum_password_length=12
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `db.transaction.timeout` | `0s` | how long a transaction may take if the client gives no limit |
| `db.transaction.concurrent.maximum` | `1000` | how many transactions of a database can be open at once, 0 for any number |
| `db.tx_log.rotation.retention_policy` | `2 days 2G` | which [changes](captured-changes.md) `db.cdc.query` can still return, for databases with `txLogEnrichment`. Checkpoints remove older ones, but never the last transaction. The policy is also the one of the log for differential backups. Other forms are `keep_all`, `keep_none`, `500M size`, `100k txs`, and `12 hours` |
| `db.tx_log.rotation.size` | `256MiB` | the space that one of the `files` of this policy stands for, and the size at which the log for differential backups begins another file |
| `dbms.max_databases` | `100` | how many databases `serve-root` can have, with `system` and the stopped ones |
| `server.cypher.debugger.enabled` | `false` | whether the procedures `debug.*` exist. `debug.trace` returns the rows between the operators of a read query, and a debug session pauses queries of other connections; `CALL debug.help()` explains it |
| `server.dynamic.setting.allowlist` | `*` | which settings `dbms.setConfigValue` can change while the server runs, such as `db.logs.*,db.transaction.timeout`. An empty list allows none |
| `server.databases.read_only` | | names of read-only databases, separated by commas |
| `server.databases.default_to_read_only` | `false` | whether all databases are read-only, except those in `server.databases.writable` |
| `server.databases.writable` | | names of databases that `default_to_read_only` leaves out |
| `initial.dbms.default_database` | `neo4j` | the name of the default database that the first start of `serve-root` creates |
| `db.temporal.timezone` | `Z` | the time zone of `datetime()` and `time()` without one, such as `Europe/Rome` |
| `dbms.security.allow_csv_import_from_file_urls` | `true` | whether `LOAD CSV` can read files of the server |
| `db.shutdown_transaction_end_timeout` | `10s` | how long the server waits for open transactions when it [stops](#stop-the-server) |
| `db.lock.acquisition.timeout` | `0s` | how long a transaction waits for a lock |
| `db.memory.transaction.max` | `0B` | about how much memory one transaction can take for the rows of its queries and for its changes. A query that needs more fails with `Neo.TransientError.General.MemoryPoolOutOfMemoryError`. 0 stands for no limit. GrafQLite estimates the memory, so that the limit is not exact |
| `db.memory.transaction.total.max` | `0B` | the same for all transactions of a database together |
| `dbms.memory.transaction.total.max` | `0B` | the same for all transactions together. Without it, a query fails only when the memory of the machine, the container or `GOMEMLIMIT` is almost full |
| `dbms.cypher.forbid_exhaustive_shortestpath` | `false` | whether `shortestPath` fails instead of trying one path after the other, if the shortest path does not meet a condition on the whole path, such as `length(p) > 3` |
| `dbms.cypher.forbid_shortestpath_common_nodes` | `true` | whether `shortestPath` fails if both ends are the same node. With `false` it finds no path |
| `dbms.cypher.hints_error` | `false` | whether a query fails if it has a hint for an index that does not exist or for a join that is not possible, instead of giving a notification |
| `dbms.cypher.lenient_create_relationship` | `false` | whether `CREATE` and `MERGE` skip a relationship if one of its nodes is null, instead of failing |
| `dbms.cypher.transactions.default_subquery_batch_strategy` | `DEFAULT` | how `CALL { ... } IN CONCURRENT TRANSACTIONS` forms batches |
| `dbms.cypher.transactions.default_subquery_retry_timeout` | `30s` | how long `ON ERROR RETRY` tries a batch again |
| `dbms.security.auth_max_failed_attempts` | `3` | the wrong passwords in a row that lock a user, 0 for no limit |
| `dbms.security.auth_lock_time` | `5s` | how long that user stays locked |
| `dbms.security.auth_minimum_password_length` | `8` | the characters that a new password needs |
| `db.index.fulltext.default_analyzer` | `standard-no-stop-words` | the analyzer of new full-text indexes that name none |
| `db.import.csv.legacy_quote_escaping` | `true` | whether a backslash escapes a quote in the files of `LOAD CSV` |
| `dbms.integrations.cloud_storage.azb.blob_endpoint_suffix` | `blob.core.windows.net` | how the host names of the storage of Azure end |
| `dbms.integrations.cloud_storage.azb.authority_endpoint` | | the address that gives tokens for Azure, if it is not the public one |
| `dbms.integrations.cloud_storage.s3.cross_region_access_enabled` | `false` | whether `LOAD CSV` also reads buckets of Amazon S3 in another region than the configured one |
| `dbms.routing.driver.connection.connect_timeout` | `5s` | how long a remote alias waits for a connection with its server |
| `dbms.routing.driver.connection.max_lifetime` | `1h` | how old such a connection can get, 0 for any age |
| `dbms.routing.driver.connection.pool.acquisition_timeout` | `1m` | how long a query waits if all connections of a remote alias are in use, less than 0 for no limit |
| `dbms.routing.driver.connection.pool.idle_test` | | how long a connection can be idle before the server tests it ahead of the next query. Without a value it always does |
| `dbms.routing.driver.connection.pool.max_size` | `-1` | how many connections remote aliases can have to one address with one user, less than 0 for no limit |
| `db.query.default_language` | `CYPHER_5` | the same as `--default-language` |
| `server.directories.import` | | the same as `--import-dir` |
| `server.directories.logs` | | the directory of the [logs](#logs) |
| `db.logs.query.*` | | what the [query log](#query-log) has |
| `dbms.security.log_successful_authentication` | `true` | whether the [security log](#security-log) has the logins that succeed |

`SHOW SETTINGS` lists them with their values. Those with `isDynamic` can also be
changed with `CALL dbms.setConfigValue(name, value)` until the server stops.

### The configuration file of Neo4j

`--config` reads settings from a file, which can be the `neo4j.conf` that you have:

```sh
gql serve-root ./data --user neo4j --password 'use-a-secret' --config ./neo4j.conf
```

- Neo4j has settings for its Java machine, caches, and files. GrafQLite does not
  need them. It ignores them and prints their names. The same holds for
  `dbms.security.keystore.*`: a server makes its own key for the passwords of
  remote aliases.
- The server does not start with other settings that it does not support, as
  limits, results, or the rights of users could be different from what you expect.
- It does not start with a name that Neo4j does not have either, unless the file
  has `server.config.strict_validation.enabled=false`.
- With `--expand-commands`, a value such as `$(cat /run/secrets/ldap)` is what the
  command prints. Only the owner may be able to write the file, and only the owner
  and the group may be able to read it.
- Relative paths start at the directory in which you start the server.

`gql validate-config ./neo4j.conf` lists all problems of a file without a server.
It looks at each setting by itself, not at the files that settings name.

## Logs

With a directory for logs, the server writes the files `query.log` and, if it
has users, `security.log`. `http.log` has the [HTTP requests](#http-log) if the
settings ask for it:

```sh
gql serve ./people.gqlite --setting server.directories.logs=./logs
```

An entry is always one line: a line break in a query is `\n`. A file has up to
20 MB. Then it gets the name `query.log.01`, and the server keeps seven of these
files. Only the user of the server can read new files. The logs do not have
what you do in the web editor.

### Query log

```text
2027-01-01 09:30:12.345+0000 INFO  id:3 - transaction id:17 - 12 ms: bolt-session	bolt	neo4j-python/6.0		client/127.0.0.1:50312	server/127.0.0.1:7687>	neo4j - ann - MATCH (n {name: $name}) RETURN n - {name: 'Ada'} - {app: 'people'}
```

An entry has the connection, the transaction, the time that the query took, the
client, the database, the user, the query, its parameters and the metadata of
the transaction. The level of a failed query is `ERROR`, and the message is at
the end. Passwords in administration commands are `******`. The time does not
include what the client needs to read the rows.

| Setting | Default | Meaning |
| --- | --- | --- |
| `db.logs.query.enabled` | `VERBOSE` | `INFO` for the end of queries, `VERBOSE` also for their start, `OFF` for nothing |
| `db.logs.query.threshold` | `0s` | how long a query takes at least to be logged with `INFO` |
| `db.logs.query.parameter_logging_enabled` | `true` | whether entries have the parameters |
| `db.logs.query.max_parameter_length` | `2147483647` | the characters of a parameter that an entry has |
| `db.logs.query.transaction.enabled` | `OFF` | the same for the start and the end of transactions |
| `db.logs.query.transaction.threshold` | `0s` | how long a transaction takes at least to be logged with `INFO` |
| `db.logs.query.obfuscate_errors` | `false` | whether error messages are `******` |
| `db.logs.query.obfuscate_literals` | `false` | whether the texts, numbers and other literals of queries are `******`, here and in `SHOW TRANSACTIONS` |

### HTTP log

With `dbms.logs.http.enabled=true`, the server writes each request to the [Query
API](#query-api) and to the other addresses of its HTTP port to `http.log`:

```text
2027-01-01 09:30:12.345+0000 INFO  127.0.0.1 - 0 [Fri Jan 01 09:30:12 UTC 2027] "http://localhost:7474/db/neo4j/query/v2" 202 159 "" "curl/8.5.0" 12
```

An entry has the address of the client, the time of the request, its URL, the
status and the size of the answer, the headers `Referer` and `User-Agent`, and the
milliseconds until the end of the answer. The entries look like those of Neo4j.

### Security log

```text
2027-01-01 09:30:12.345+0000 INFO  [neo4j]: logged in
2027-01-01 09:30:14.012+0000 ERROR [ann]: failed to log in: invalid principal or credentials
2027-01-01 09:30:20.771+0000 INFO  [neo4j]: CREATE USER ann SET PASSWORD ******
2027-01-01 09:31:02.118+0000 INFO  [neo4j:ann]: SHOW CURRENT USER
```

It has the logins, the administration commands with their errors, and the
requests that were refused because the user lacks a privilege. In `[neo4j:ann]`,
the user `neo4j` impersonates the user `ann`.

## Metrics

Prometheus, Graphite, and CSV files can have the numbers of connections,
transactions, and queries, and much more. See [Metrics](metrics.md).

## Database catalogs

`serve-root` serves a directory of named databases:

```sh
gql serve-root ./databases
```

Each immediate subdirectory is a named database, and the default `neo4j`
database is created when needed. Version 0.1 named it `gql`: a directory that
version created keeps that name, and each of the two names selects the default
database until another database takes the name. The same holds for the single
database of `gql serve`. Catalog administration and the deeper Bolt
compatibility details are documented in the
[developer guide](README.md#bolt-server-implementation-and-verification).

Several servers with the same databases are a [cluster](clustering.md).
