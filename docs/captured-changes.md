# Captured changes

A database can keep a list of its changes, so that other programs can follow
them: a search index, a cache, or a copy in another system. Neo4j calls this
change data capture (CDC). The option, the procedures, and the events are the
same here.

## Turn it on

```cypher
ALTER DATABASE neo4j SET OPTION txLogEnrichment 'FULL' WAIT
```

- `FULL` keeps the whole state of an element before and after each change
- `DIFF` keeps only what is different in an update, and the whole state of elements
  that are created or deleted
- `OFF`, the default, keeps nothing. It also deletes what was captured, and
  identifiers from before become invalid

It works for the databases of `gql serve-root` and for a single `.gqlite` file, but
not for databases that are directories.

## Read changes

Ask for the identifier of the present state first, and then for what came after:

```cypher
CALL db.cdc.current() YIELD id
```

```cypher
CALL db.cdc.query($id)
YIELD id, txId, seq, metadata, event
```

`$id` is the last change that you know. Each row is the change of one node or
relationship, and the `id` of the last row is where the next call goes on. Store it
together with what you did with the changes, so that nothing is lost or done twice
after a crash. To begin with the oldest change that is still there, use
`db.cdc.earliest()`.

This is how the event of a node looks, after
`MATCH (p:Person {name: 'Ann'}) SET p.age = 41`:

```text
{
  eventType: "n",            n for a node, r for a relationship
  operation: "u",            c for created, u for updated, d for deleted
  elementId: "gql1:bmVvNGo:0",
  labels: ["Person"],
  keys: {},                  the properties of key constraints
  state: {
    before: {labels: ["Person"], properties: {name: "Ann"}},
    after:  {labels: ["Person"], properties: {name: "Ann", age: 41}}
  }
}
```

A relationship has its `type`, and the nodes at its ends in `start` and `end`. The
`metadata` say when the transaction was, which user ran it, and from where.

## Ask for some changes only

Selectors are maps. A change has to fit to one of them:

```cypher
CALL db.cdc.query($id, [
  {select: 'n', labels: ['Person'], changesTo: ['age']},
  {select: 'r', type: 'KNOWS', operation: 'c'}
])
```

## Keep changes for longer

A server removes changes that are older than two days, or that need more than
2 GB. If a program was away for longer, `db.cdc.query` answers with an error, and
the program has to start again with a new copy. The setting
`db.tx_log.rotation.retention_policy` changes these limits.

Changes are in the file of the database, and also in the memory of the server. They
have the values of all properties, and the names and addresses of users.

## In a cluster

All servers return the same changes with the same identifiers. A program can go on
at another server if the one that it used is gone.

## Who may read them

`db.cdc.query` returns changes of the whole database, whatever the user may read.
So only users with the privilege for administrative procedures can call it.
