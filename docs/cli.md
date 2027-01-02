# GrafQLite CLI reference

The `gql` command creates and inspects databases, executes Cypher, serves
connections, and manages backups. Run `gql help` for the installed binary's
complete usage text.

## Commands

| Command | Purpose |
| --- | --- |
| `gql init PATH` | Create or open an empty database at `PATH` |
| `gql query PATH CYPHER` | Execute Cypher and print JSON results |
| `gql stats PATH` | Print node/relationship counts, labels, and types |
| `gql check PATH` | Validate storage and schema catalogs |
| `gql info PATH` | Show the [format and the last transaction](#information-about-database-files) of a database file |
| `gql backup PATH DEST` | Create a validated native copy or `.gqlb` archive |
| `gql restore SOURCE DEST` | Restore a native file, or [an archive or a chain of them](#backup-and-restore) |
| `gql convert SOURCE DEST` | Copy between directory-backed and `.gqlite` formats |
| `gql inspect-backup PATH` | Show [what archives contain](#backup-and-restore) |
| `gql aggregate-backup --from-path PATH` | Make [one archive](#backup-and-restore) of a chain of them |
| `gql copy SOURCE COPY` | Copy [a part of a database](#copying-a-part-of-a-database), or make its file smaller |
| `gql import full PATH` | Make a `.gqlite` database from [CSV files](#importing-csv-files) |
| `gql import incremental PATH` | Change a `.gqlite` database [with CSV files](#changing-a-database-with-csv-files) |
| `gql serve PATH` | Serve the database over Bolt |
| `gql serve-root DIRECTORY` | Serve a catalog of named databases over Bolt |
| `gql set-initial-password PATH [PASSWORD]` | Set the password of the user `neo4j` [before the first start](serving.md#network-access-and-security) of `serve` or `serve-root`. Without `PASSWORD`, read it from the standard input. With `--require-password-change`, the first login has to change it |
| `gql validate-config FILE` | Check the settings of a [configuration file](serving.md#the-configuration-file-of-neo4j) without a server. It lists all problems, and then the exit status is 78 |
| `gql unbind-system-db DIRECTORY` | Take the catalogs of a stopped server out of a [lost cluster](#a-cluster-that-has-lost-servers) |
| `gql unbind-server DIRECTORY` | Let a stopped server forget its cluster |
| `gql mcp PATH` | Serve [MCP](integrations/mcp.md) over stdio |
| `gql memory-mcp` | Serve [memory tools](integrations/mcp.md#memory-tools) over MCP, stored in a Bolt server |
| `gql version` | Print the version, also `-v` and `--version` |
| `gql help` | Print the usage, also `-h` and `--help` |

`init`, `query`, `serve`, `serve-root` and `mcp` create a database that does not
exist. `stats`, `check`, `backup` and `convert` fail then.

After an error, a command prints it to the standard error and ends with the
status 1, or 2 for a command that `gql` does not have.

## Querying

`query` accepts one Cypher statement per invocation. Read statements are
read-only; mutating statements are committed durably. An option gives the
parameters:

| Option | Meaning |
| --- | --- |
| `--params JSON` | the parameters as a JSON object |
| `--params-file FILE` | a file with this object |

```sh
gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params '{"name":"Alice"}'
gql query ./people.gqlite \
  'MATCH (p:Person) WHERE p.name = $name RETURN p' \
  --params-file params.json
```

`EXPLAIN` includes the logical plan in the JSON result's `plan` field.
`PROFILE` includes its measured operator tree in `profile`. Ordinary queries
keep the compact `columns` and `rows` shape.

```sh
gql query ./people.gqlite 'EXPLAIN MATCH (p:Person) RETURN p.name'
gql query ./people.gqlite 'PROFILE MATCH (p:Person) RETURN p.name'
```

### Values in JSON

The command line, the MCP server and the web editor's HTTP API write the values
that JSON has no type for in this way:

| Cypher | JSON |
| --- | --- |
| `FLOAT` | a number with a decimal point or an exponent, or `"NaN"`, `"Infinity"`, `"-Infinity"` |
| temporal value, `POINT` | the text that `toString()` gives |
| `VECTOR` | `{"type": "FLOAT32", "coordinates": [1.0, 2.5]}` |
| byte array | text in Base64 |
| node | `{"id": 0, "labels": [], "properties": {}}` |
| relationship | `{"id": 0, "type": "T", "start": 0, "end": 1, "properties": {}}` |
| path | a list of its nodes and relationships |

In parameters, `1` is an `INTEGER`, and `1.0` and `1e3` are a `FLOAT`. Use
`date($text)` and similar functions for the other types.

Use a driver, Bolt, or MCP when you need a longer session or transaction
workflow.

## Importing CSV files

`gql import full` makes a new database from CSV files, and `gql import incremental`
[changes one](#changing-a-database-with-csv-files). It is for the first load
of much data, where it is faster than `LOAD CSV`. The files and the options are
those of `neo4j-admin database import full`.

```sh
gql import full ./films.gqlite \
  --nodes=Movie=movies.csv \
  --nodes=Person=people-header.csv,people-1.csv,people-2.csv \
  --relationships=ACTED_IN=roles.csv
```

The first line of the first file of each option is the header. It names the
columns:

```text
movieId:ID(Movie),title,year:int,genres:string[],:LABEL
tt0133093,The Matrix,1999,Action;Sci-Fi,Classic

:START_ID(Person),role,:END_ID(Movie)
keanu,Neo,tt0133093
```

| Column | Meaning |
| --- | --- |
| `name`, `name:type` | a property; the type is `string` unless given |
| `:ID`, `name:ID` | the id of the node for the relationships, which the node keeps as the property `name`; several such columns make one id together |
| `:LABEL` | more labels for the node, with `;` between them |
| `:START_ID`, `:END_ID` | the ids of the two nodes of a relationship |
| `:TYPE` | the type of the relationship, in place of the one of the option |
| `:IGNORE`, or an empty one | nothing |

An id is unique in its group, such as `:ID(Movie)`. `name:ID{id-type:int}` keeps
the property as an `INTEGER`.

The types are `string`, `char`, `int`, `long`, `short`, `byte`, `float`, `double`,
`boolean`, `date`, `localtime`, `time`, `localdatetime`, `datetime`, `duration`,
`point`, and `vector`, and all but the last one also as a list, such as `int[]`. Three
types can have options in the header:

| Header | Meaning |
| --- | --- |
| `at:datetime{timezone:Europe/Rome}` | the time zone of values without one, also for `time` |
| `"place:point{crs:WGS-84}"` | what the values leave out, such as `{x: 12.5, y: 41.9}` |
| `"v:vector{coordinateType:float,dimensions:3}"` | needed; the types are `byte`, `short`, `int`, `long`, `float`, and `double` |

A field without text gives no property, and `""` gives an empty text.

| Option | Meaning |
| --- | --- |
| `--nodes [LABEL[:LABEL]...=]FILE[,FILE]...` | files with nodes, and labels for all of them; can be repeated, or have more of these values after it |
| `--relationships [TYPE=]FILE[,FILE]...` | files with relationships, and their type; can be repeated in the same way |
| `--delimiter CHAR` | the character between fields, `,` unless given |
| `--array-delimiter CHAR` | the character between the parts of a list, `;` unless given |
| `--vector-delimiter CHAR` | the character between the coordinates of a vector, `;` unless given |
| `--quote CHAR` | the character around a field, `"` unless given |
| `--input-encoding NAME` | the character set of the files with data, such as `ISO-8859-1`, `windows-1252`, or `UTF-16`; `UTF-8` unless given |
| `--input-type TYPE` | `csv` or [`parquet`](#parquet-files); `csv` unless given |
| `--id-type TYPE` | `string`, `integer`, or `actual`, which makes the ids the internal numbers of the nodes; `string` unless given |
| `--path-pattern-style STYLE` | the kind of patterns for files, see below |
| `--trim-strings` | remove spaces around fields |
| `--ignore-empty-strings` | `""` gives no property |
| `--ignore-extra-columns` | accept lines with more fields than the header |
| `--legacy-style-quoting` | `\"` inside quotes stands for `"` |
| `--multiline-fields` | accept fields in quotes with more than one line; with a value such as `=people.csv,films.csv`, only in these files |
| `--auto-skip-subsequent-headers` | leave out the header if a later file repeats it |
| `--overwrite-destination` | replace the database, which nobody may use at that time |
| `--target-format FORMAT` | `database`, or `backup` for an archive [in place of the database](#importing-into-an-archive); `database` unless given |
| `--target-location DIR` | the directory for this archive, or a folder in cloud storage |
| `--compress` | compress this archive |
| `--temp-path DIR` | where an archive for cloud storage is made; the directory of the system unless given |
| `--schema FILE` | a file with commands for [indexes and constraints](#indexes-and-constraints-of-an-import) |
| `--dry-run` | read all files and write nothing |
| `--additional-config FILE` | a file with settings, such as `neo4j.conf`, for the default time zone and cloud storage; with `--expand-commands`, its commands run |
| `--skip-duplicate-nodes` | leave out a node if another one before it has its id |
| `--skip-bad-relationships` | leave out a relationship whose type, id, or node is missing |
| `--bad-tolerance N` | end the import after more than `N` of these entries; -1, the default, allows all |
| `--report-file FILE` | the file with a line of JSON for each of them, `import.report` unless given |
| `--skip-bad-entries-logging` | do not write this file |

The name of a file can be a pattern for the names in its directory, if no file has
exactly this name. `part-\d+\.csv` stands for `part-2.csv` and `part-10.csv` in
this order, as numbers go by their value. `--path-pattern-style` says what kind of
pattern it is:

| Style | Pattern |
| --- | --- |
| `regex`, the default | a regular expression for the name |
| `glob` | `*` and `?` for parts of a name, `**` also for directories, `[a-z]`, and `{jan,feb}` |
| `none` | there are no patterns |

A name with commas needs quotes around it that the shell keeps, except for commas in
braces: `--nodes="header.csv,part-\d{1,3}.csv"`.

A file can be compressed with gzip or be a zip archive with one file. It can also be in
[cloud storage](serving.md#files-in-cloud-storage), such as `s3://bucket/people.csv`.

`@FILE` stands for the arguments in a file. They have spaces or line ends between them,
and can have quotes around them. `#` starts a comment.

A character can also be `TAB`, `\t`, `\` with its decimal number, or `U+` with its
hexadecimal number. Options of Neo4j about threads, memory, profiling, and the
format of the database have no effect.

Any other mistake in a file ends the import, and the error has the line. The
database is there only once all of it is written. The import needs memory for
the whole database.

### Parquet files

With `--input-type=parquet`, the files with data are Parquet files. The names of their
columns are the header, such as `movieId:ID`, `title`, and `:LABEL`.

```sh
gql import full ./films.gqlite --input-type=parquet --nodes=Movie=movies-header.csv,movies.parquet
```

If the names are others, the first file is a CSV file with a header. Its first line
has the columns as above, and the second one their names in the Parquet files:

```text
movieId:ID,title,year,:LABEL
id,movie_title,release_year,label
```

Without the second line, the header is for the columns in their order. Columns that
the header does not have are left out.

A column without a type in the header gets the type that the file has for it:

| Parquet | Property |
| --- | --- |
| `BOOLEAN` | `BOOLEAN` |
| `INT32`, `INT64`, and integers of other sizes | `INTEGER` |
| `FLOAT`, `DOUBLE` | `FLOAT` |
| `STRING`, `ENUM`, `JSON`, `UUID`, `DECIMAL` | `STRING` |
| other bytes | a `STRING` such as `0x61FF` |
| `DATE` | `DATE` |
| `TIME`, `TIMESTAMP` | `ZONED TIME` and `ZONED DATETIME` if the file has them in UTC, or else `LOCAL TIME` and `LOCAL DATETIME` |
| `INTERVAL` | `DURATION` |
| `LIST` | a list |
| `MAP`, or a group of columns | a property for each entry, such as `address.city` |

The ids of nodes keep their type too. The names of the properties of a `MAP` begin
with the name of the column in the Parquet file, also if the header has another one.

With a type, such as `year:string`, the value is converted. A null or an empty text
gives no property, and an empty list is an empty list. Parquet files have their own compression, and
can be in cloud storage.

### Indexes and constraints of an import

The file of `--schema` can have `CREATE INDEX`, `CREATE CONSTRAINT`, and `ALTER
CURRENT GRAPH TYPE SET`, with `;` between them. `CYPHER 25` before a command is also
for those after it.

```cypher
CREATE CONSTRAINT FOR (m:Movie) REQUIRE m.movieId IS UNIQUE;
CREATE INDEX FOR (p:Person) ON (p.name);
```

If the data break a constraint, there is no database. `--dry-run` reads the
commands, but does not check the data with them.

A server makes a database from this file with `CREATE DATABASE films OPTIONS
{seedURI: 'file:///imports/films.gqlite'}`.

### Importing into an archive

With `--target-format=backup`, the import writes an archive that servers can make a
database from. There is no other file afterwards. The archive gets its name from the
database and the time.

```sh
gql import full films.gqlite --nodes=Movie=movies.csv --target-format=backup --target-location=s3://bucket/backups
```

`gql restore` makes a file of it, and `CREATE DATABASE films OPTIONS {seedURI:
's3://bucket/backups/…'}` a database of a server.

### Changing a database with CSV files

`gql import incremental` adds data to a database, and changes or deletes what is
there. The files and the options are those of `neo4j-admin database import
incremental`. Nobody may use the database at that time: a server has to
`STOP DATABASE films WAIT` first.

```sh
gql import incremental ./films.gqlite --nodes=people.csv --relationships=ACTED_IN=roles.csv
```

```text
:ACTION,name:ID{label:Person},born:int,:+LABEL,:-LABEL,:-PROPERTY
CREATE,Keanu,1964,Actor,,
UPDATE,Carrie,1967,Actor,Dancer,town;age
DELETE,Hugo,,,,

:ACTION,:START_ID,:END_ID,year:int{identifier:true},role
UPDATE,Keanu,Carrie,1999,Neo
```

`:ID{label:Person}`, or `:ID(label:Person)`, has the label of the nodes with these
ids. A constraint has to make the property unique for this label. A file with a header
alone says where the nodes of relationships are.

| Column | Meaning |
| --- | --- |
| `:ACTION` | `CREATE`, `UPDATE`, or `DELETE`, or the first letter of it. Without the column, or without text, a line creates. If there is a column `:-LABEL` or `:-PROPERTY` and none for the action, it updates. |
| `:LABEL`, `:+LABEL` | labels that a node gets |
| `:-LABEL` | labels that a node loses |
| `:-PROPERTY` | names of properties that a node or a relationship loses |
| `name:type{identifier:true}` | a property that a relationship must have to be changed or deleted |

An update keeps the properties without text in the line. `DELETE` also deletes the
relationships of a node.

The command has the options of `gql import full`, except for
`--overwrite-destination` and those for an archive, and these:

| Option | Meaning |
| --- | --- |
| `--update-all-matching-relationships` | a line can change or delete several relationships with this type and these nodes, which is otherwise a bad entry |
| `--stage STAGE` | `prepare`, `build`, `merge`, or `all`, see below |
| `--force` | accepted, as Neo4j needs it |

The file of `--schema` can also have `DROP INDEX` and `DROP CONSTRAINT`, and
`ALTER CURRENT GRAPH TYPE` with `ADD`, `DROP`, or `ALTER` in place of `SET`. What it
drops is gone before the import, and the other commands come after it.

The command works on a copy of the file, which takes the place of the database at the
end. After an error the database is as before. The import is one transaction, and needs
memory for the whole database and all changes.

With stages, the database can have readers during the longest part:

| Stage | Database | What it does |
| --- | --- | --- |
| `prepare` | stopped | copies the database, and checks the headers of the files |
| `build` | stopped, or read-only | makes the changed database next to the copy |
| `merge` | stopped | puts it in the place of the database, and does not need the files |

```cypher
STOP DATABASE films WAIT;                         // then --stage=prepare
ALTER DATABASE films SET ACCESS READ ONLY WAIT;
START DATABASE films WAIT;                        // then --stage=build
STOP DATABASE films WAIT;                         // then --stage=merge
ALTER DATABASE films SET ACCESS READ WRITE WAIT;
START DATABASE films WAIT;
```

If the database has changed since `prepare`, `merge` is an error, and `prepare` has to
begin again. The stages keep their files in `films.gqlite.increment`.

## Options of serve and serve-root

| Option | Meaning |
| --- | --- |
| `--listen ADDRESS` | the address for Bolt, `127.0.0.1` unless given |
| `--port N`, `-p N` | the port for Bolt, 7687 unless given; 0 takes a free one |
| `--user NAME`, `--password PASSWORD` | an administrator; also `GQL_BOLT_USERNAME` and `GQL_BOLT_PASSWORD` in the environment |
| `--reader-user NAME`, `--reader-password PASSWORD` | a user who reads |
| `--writer-user NAME`, `--writer-password PASSWORD` | a user who reads and writes |
| `--tls-cert FILE`, `--tls-key FILE` | the certificate and the private key for TLS |
| `--import-dir DIRECTORY` | the only directory with files for `LOAD CSV` |
| `--default-language 5` or `25` | the version of Cypher of queries without a `CYPHER` prefix, 5 unless given |
| `--setting NAME=VALUE` | a setting with the name that Neo4j gives it; can be repeated |
| `--config FILE` | a file with settings, such as `neo4j.conf`; the other options win over it |
| `--expand-commands` | run the commands in that file, such as `$(cat secret)` |
| `--web` | serve the web editor too, only with `serve` |
| `--web-listen ADDRESS` | a loopback address for the editor, `127.0.0.1` unless given |
| `--web-port N` | the port for the editor, 8080 unless given |

[Serving databases](serving.md) has more about them.

`serve-root` starts although a database cannot be opened, for example because
its file is damaged. It prints the reason, and `SHOW DATABASES` has it in
`currentStatus` and `statusMessage`. `START DATABASE` tries again.

## Storage paths and conversion

The database path suffix selects the storage format when it is opened:

| Path | Format |
| --- | --- |
| `data.gqlite` | Native single-file database |
| `data.db` or another suffix | Directory-backed snapshot/WAL database |

Renaming a path does not convert its format. Backups and restores must use a
matching destination suffix, or a `.gqlb` archive that preserves the source
format. To convert, create a new destination:

```sh
gql convert ./people.db ./people.gqlite
gql check ./people.gqlite
```

Conversion refuses an existing destination, preserves graph data, vectors,
schema catalogs, migration level, and read-only mode, and leaves the source
unchanged. The destination receives a new database identity.

For the storage contracts and native file layout, see the
[single-file format](operations/single-file-format.md),
[backup format](operations/backup-format.md), and
[versioning policy](compatibility/versioning-policy.md).

## Copying a part of a database

`gql copy` follows `neo4j-admin database copy`. This copies `people.gqlite`
without the nodes with the label `Draft`, and without the relationships of these
nodes:

```sh
gql copy ./people.gqlite ./public.gqlite --copy-schema --ignore-nodes-with-labels=Draft
```

No server may have the database open. The source is a database or an archive, and
the copy is a new `.gqlite` file, or an archive if its name ends with `.gqlb`. If
both are the same file, the copy replaces it, and can be much smaller. Names that
only omitted data has are not in the copy.

| Option | Meaning |
| --- | --- |
| `--copy-only-nodes-with-labels LABELS` | only nodes that have one of the labels |
| `--ignore-nodes-with-labels LABELS` | no nodes that have one of the labels |
| `--copy-only-relationships-with-types TYPES` | only relationships of these types |
| `--ignore-relationships-with-types TYPES` | no relationships of these types |
| `--skip-labels LABELS` | the nodes do not have these labels in the copy. The other options still see them |
| `--skip-properties KEYS` | no properties with these names |
| `--copy-only-node-properties LABEL.KEY` | nodes with this label have only the properties in the list |
| `--skip-node-properties LABEL.KEY` | nodes with this label do not have these properties |
| `--copy-only-relationship-properties TYPE.KEY` | relationships of this type have only the properties in the list |
| `--skip-relationship-properties TYPE.KEY` | relationships of this type do not have these properties |
| `--compact-node-store` | new IDs without gaps. Otherwise, nodes and relationships keep their IDs |
| `--copy-schema` | the copy has the indexes and constraints. It is an error if the copied data breaks a constraint |
| `--to-path-schema DIRECTORY` | without `--copy-schema`, the directory for a file with the commands that create the schema, such as `public-schema.cypher`. The default is the current directory |
| `--from-path-data DIRECTORY`, `--to-path-data DIRECTORY` | the directories of the source and of the copy, which then have names and not paths |
| `--source-format FORMAT`, `--target-format FORMAT` | `database`, or `backup` for an archive; `database` unless given |
| `--source-location PATH` | the archive of the source, or a directory with archives, where the newest one of the source is taken. It can be in cloud storage |
| `--target-location DIRECTORY` | the directory for the archive of the copy, or a folder in cloud storage |
| `--compress` | compress this archive |
| `--temp-path DIRECTORY` | where the database of an archive is for the time of the copy; the directory of the system unless given |
| `--additional-config FILE` | a file with settings for cloud storage, such as `neo4j.conf`; with `--expand-commands`, its commands run |

This makes an archive without drafts of the newest archive of `people`:

```sh
gql copy people public --source-format=backup --source-location=s3://bucket/backups/ \
  --target-format=backup --target-location=./public --ignore-nodes-with-labels=Draft
```

There are commas between several names. An option can also be there several times.
Put backticks around a name with a comma or a dot, such as `` `first.name` ``.

Options that only say how Neo4j does the work have no effect, for example
`--force` and `--from-pagecache`. The command does not know
`--property-shard-count` and `--split-archive-part-size`. To copy the files of a server in a cluster, write to
another file and create a database from it.

## Information about database files

`gql info` describes a database file, or those of a server, without opening the
databases or changing the files. Its output is that of
`neo4j-admin database info`:

```sh
gql info ./people.gqlite
gql info --from-path ./data 'film*'     # databases of a server
gql info --from-path ./data --format json
```

Of a database that a program uses, it only says so. A database needs recovery if
its file ends with a transaction that a crash cut off. The next start does it. In
a cluster, the files have the IDs of the databases as their names.

## Backup and restore

Create a validated same-format copy or a portable archive:

```sh
gql backup ./people.gqlite ./people-backup.gqlite
gql backup ./people.gqlite ./people-backup.gqlb
gql restore ./people-backup.gqlb ./people-restored.gqlite
```

While a server has a database open, the server makes the archive:

```sh
gql backup --from localhost:7687 --user neo4j --password secret \
  --to-path /backups films 'archive-*'
```

| Option | Meaning |
| --- | --- |
| `--from URI` | the Bolt address of the server, as drivers use it, such as `bolt+s://graph.example.com`, or `localhost:7687`. With several ones, separated by commas, the command asks one after another |
| `--to-path DIRECTORY` | where the archives are written: a directory, or a folder in cloud storage |
| `--temp-path DIRECTORY` | for cloud storage, where an archive is before it is complete. It needs the space for one. The default is the temporary directory of the system |
| `--type TYPE` | `FULL`, `DIFF`, or `AUTO`, which is the default |
| `--compress` | compress the archives. This is the default. With `=false` behind it, they are larger, and need less time |
| `--include-metadata WHAT` | which users and roles the archive has: `all`, which is the default, `roles`, `users`, `users=alice,bob`, or `none` |
| `--keep-failed` | keep the files of a backup that fails |
| `--prefer-diff-as-parent` | continue the last differential archive, also after a later full one |
| `--skip-empty-diffs` | write no archive if nothing has changed |
| `--skip-backup-chain-validation` | do not look whether the archives in the directory are complete |

The other options of `neo4j-admin database backup` only say how Neo4j does the work
and have no effect, for example `--pagecache`. An archive is always one file, so
`--split-archive-part-size` can only be `0`.

The names of the databases can be patterns with `*`, `?` and `[a-z]`, and the
default is `neo4j`. Each archive gets a name such as
`films-2027-01-31T10-20-30.backup`, and is checked before. The user needs the
role `admin`. `GQL_BOLT_USERNAME` and `GQL_BOLT_PASSWORD` take the place of
`--user` and `--password`, which other users of the computer can see. If one
database fails, or one server does not answer, the others are still asked, and
the status is 1.

A full archive has the whole database. A differential one has only what has
changed since the last archive in the same directory, so it is small and fast.
`AUTO` makes a differential archive if it can, and otherwise a full one. `DIFF`
fails then. So the first archive of a database is always a full one.

```sh
gql backup --from localhost:7687 --to-path /backups films   # each hour
gql backup --from localhost:7687 --to-path /backups --type FULL films   # each week
gql restore /backups/films-2027-01-31T10-20-30.backup ./films.gqlite
```

The folder can be in [cloud storage](serving.md#files-in-cloud-storage), with the
credentials that this page describes:

```sh
gql backup --from localhost:7687 --to-path s3://backups/graphs/ films
```

These credentials must allow to write, read, and list objects. An archive is
there only once it is complete, and it never replaces another one. For a
differential one, the command reads what the archives in the folder say about
themselves, and not their data.

An archive also has the commands that create the roles with privileges for the
database, their auth rules, and the users with these roles, with their encrypted
passwords. So treat archives like the users file of the server. This needs the
privileges `SHOW PRIVILEGE`, `SHOW USER` and `SHOW USER CREDENTIALS`. Without
them, the archive has only the database, and the command gives a warning.
`gql restore` writes the commands into a file beside the database, and you decide
whether to run them:

```sh
cypher-shell -u neo4j -p secret -d system --param "database => 'films'" \
  < films.restore_metadata.cypher
```

Privileges for all databases become privileges for the restored one. Of the
built-in roles, such as `reader`, the archive has only what was added to them.

To restore a differential archive, leave those that it continues in the same
directory. `gql restore` finds them, and applies the changes to the last full
one. It needs less time if the full archive is not old.

The source can also be a directory, which stands for its newest archive, or an
address such as `s3://backups/films-2027-01-31T10-20-30.backup`, with the
credentials as for `LOAD CSV`. The options are those of
`neo4j-admin database restore`:

```sh
gql restore --from-path /backups --source-database films ./films.gqlite
gql restore /backups/films-2027-01-31T10-20-30.backup ./films.gqlite \
  --restore-until '2027-01-31 09:00:00'
gql restore --from-path /backups/a.backup,/backups/b.backup --to-path-data ./data
```

| Option | Meaning |
| --- | --- |
| `--from-path PATH` | the source, or several ones, separated by commas |
| `--source-database NAME` | the database whose newest archive is wanted, if a directory has those of several ones |
| `--restore-until END` | leave out the transactions from a time on, in UTC, or from the position of a transaction on, such as `123` |
| `--overwrite-destination` | replace the file of a database that no program uses. Without it, the file must not exist |
| `--to-path-data DIRECTORY` | where the databases get files with their names, in place of `DEST` |

`gql inspect-backup` shows the archives in a directory or in a folder in cloud
storage, or a single one. It has the same columns as `neo4j-admin backup
inspect`: among others the time, whether it is full, and its first and last
transaction. `gql backup --inspect-path PATH` does the same.

```sh
gql inspect-backup /backups
gql inspect-backup /backups --latest-chain --database films
gql inspect-backup s3://backups/graphs/
```

| Option | Meaning |
| --- | --- |
| `--database NAME` | only the archives of this database |
| `--latest-backup` | only the last archive of each database |
| `--latest-chain` | the last archive, and those that a restore of it needs |
| `--empty` | also the archives without changes |
| `--format FORMAT` | `TABULAR`, which is the default, or `JSON` |

`gql aggregate-backup` makes one full archive of such a chain, so that a restore
later needs less time. Then it removes the archives of the chain, and the next
differential one continues the new archive:

```sh
gql aggregate-backup --from-path /backups films     # the last chain of films
gql aggregate-backup --from-path /backups/films-2027-01-31T10-20-30.backup
```

| Option | Meaning |
| --- | --- |
| `--from-path PATH` | a directory or a folder in cloud storage with archives, or the last archive of a chain |
| `--keep-old-backup` | do not remove the archives of the chain |
| `--temp-path DIRECTORY` | for cloud storage, where the archives are while the command works |

For differential archives, a server keeps the transactions of a database from
its first backup on, in a directory beside the file of the database. In a cluster
all servers do so from the start, and the archives can come from different ones.
The setting
`db.tx_log.rotation.retention_policy` says for how long: by default two days, and
at most 2 GB. If the last archive is older, the next one is a full one.

The command calls the procedure `grafqlite.backup()`, which returns the archive
in parts as `data`. So another program can do the same with any driver. Its first
argument is the file `information.json` of an archive that the new one continues.
Whoever may execute admin procedures in a database can read all of it this way. A
full archive needs about two more copies of the database in the memory of the
server while it runs, and the second one is smaller if it is compressed.

Directory-backed databases contain their
snapshot, WAL segments, and schema catalogs together; back them up and restore
them as a unit. See the [getting started guide](getting-started.md) for a
short first-use walkthrough.

## A cluster that has lost servers

A cluster needs more than half of the servers that decide about its catalogs.
With fewer of them, no command can change it anymore. This is the way back:

1. Stop all servers.
2. Use `gql unbind-system-db DIRECTORY` for the directory of each server that is
   left.
3. Start these servers, and new ones in place of those that are lost. The server
   with the newest catalogs founds a new cluster, and the others join it. So
   start all servers that are left, as the cluster takes the newest catalogs
   that it finds.
4. Remove the lost servers with `dbms.cluster.cordonServer`, `DEALLOCATE
   DATABASES FROM SERVER` and `DROP SERVER`.
5. Use `dbms.recreateDatabase` for each database that has lost most of its
   servers.

Changes that only a lost server had are gone. If the catalogs do not know a
database whose copy a server has, the server writes a dump of it to its
directory `dumps`.

`gql unbind-server DIRECTORY` is for a single server with a problem. It starts
as a new server, which the cluster has to enable. The databases that it had are
in `DIRECTORY/unbound` then, as `.gqlite` files.

The catalogs, and these archives of them, also have the key for the passwords of
remote aliases. Keep them as safe as the databases.

Both commands write an archive of what the server knew about its cluster with
`--archive-path PATH`, and both refuse a server that is running.
