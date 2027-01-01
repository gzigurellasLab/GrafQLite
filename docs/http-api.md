# HTTP API of the web editor

`gql serve PATH --web` serves the web editor and this API at
`http://127.0.0.1:8080`. The API is a stable interface from 1.0, see the
[versioning policy](compatibility/versioning-policy.md). For applications, the
Bolt drivers and the [Go SDK](sdk.md) have transactions, users and all types.

```sh
curl http://127.0.0.1:8080/api/query \
  --data '{"query": "MATCH (p:Person {name: $name}) RETURN p", "params": {"name": "Ada"}}'
```

## Requests and answers

- Requests and answers have JSON bodies. A field that a request does not know is
  an error. Answers can get more fields in a minor version.
- The `id` of a node or a relationship is a string with a number, as `id()` gives
  it. Within `rows` it is a number.
- [Values in JSON](cli.md#values-in-json) describes dates, vectors and other
  values that JSON has no type for.
- An error is `{"error": "...", "code": "..."}`. `code` is the code of Neo4j,
  such as `Neo.ClientError.Statement.SyntaxError`, and only errors of a query
  have it.

| Status | Meaning |
| --- | --- |
| 200, 201 | done, created |
| 400 | an error in the request or in the query |
| 403 | the request comes from another site, see [Web editor](serving.md#web-editor) |
| 404 | no such path, node or relationship |
| 405 | the path has other methods, which the `Allow` header lists |
| 409 | a change of a read-only database |

A *graph* below is this object:

```json
{
  "nodes": [{"id": "0", "labels": ["Person"], "properties": {"name": "Ada"}}],
  "relationships": [{"id": "0", "type": "KNOWS", "start": "0", "end": "1", "properties": {}}]
}
```

## Queries

### `POST /api/query`

Runs a query in its own transaction.

| Field | Meaning |
| --- | --- |
| `query` | the Cypher query |
| `params` | the parameters, optional |
| `offset`, `limit` | the rows to send, at most 1,000 at a time |

The answer:

| Field | Meaning |
| --- | --- |
| `columns`, `rows` | the names of the columns, and a list of values for each row |
| `graph` | the graph of the nodes and relationships in these rows |
| `totalRows` | how many rows the query has |
| `offset`, `limit` | the rows that were sent |
| `hasMore`, `truncated` | whether there are rows after these |
| `canPage` | whether another request can read them: a query that writes would write again |
| `mutated` | whether the query can write data |
| `serverLimit` | the largest `limit` |
| `durationMs` | how long the query took, in milliseconds |

## Reading the graph

### `GET /api/overview`

`{"nodes": 2, "relationships": 1, "labels": [{"name": "Person", "count": 2}], "types": [{"name": "KNOWS", "count": 1}], "readOnly": false}`

### `GET /api/graph`

The whole database as a graph.

### `GET /api/explore`

A page of nodes with the relationships between them:
`{"graph": {...}, "total": 2, "offset": 0, "limit": 50, "hasMore": false}`.

| Parameter | Meaning |
| --- | --- |
| `q` | words to look for, and filters: `label:Person`, `type:KNOWS`, `id:42`, `name:ada` for a property |
| `label`, `type` | a label or a type, can be there several times |
| `offset`, `limit` | the page, 50 nodes unless given, at most 500 |

### `GET /api/connected`

A page of relationships with their nodes: `{"graph": {...}, "offset": 0, "limit": 200, "hasMore": false}`.
With `nodes=1`, a page of nodes and their `total`. `offset` and `limit` select
the page, at most 500.

### `GET /api/neighbors`

A page of the relationships of the node `id`, with their nodes. `direction` is
`out`, `in` or `both`, `type` is a relationship type, and `offset` and `limit`
select the page, 50 relationships unless given, at most 500.

## Changing the graph

### `POST /api/nodes`

Creates a node from `{"labels": ["Person"], "properties": {"name": "Ada"}}` and
answers with `{"id": "0"}`.

### `PATCH /api/nodes/{id}`

Replaces all labels and all properties of a node with those of the request.
Properties that have the same value keep their type. A number stays a `FLOAT`,
and text stays a date, a time or a duration, if the property had that type and
the new value fits it. The answer is `{"ok": true}`.

### `DELETE /api/nodes/{id}`

Deletes a node and its relationships.

### `POST /api/relationships`

Creates a relationship from
`{"start": "0", "end": "1", "type": "KNOWS", "properties": {}}` and answers with
its `id`.

### `PATCH /api/relationships/{id}`

Replaces the type and all properties of a relationship, as for a node. Without
`type` it keeps its type. With another type it becomes a new relationship; the
answer has the `id`: `{"ok": true, "id": "1"}`.

### `DELETE /api/relationships/{id}`

Deletes a relationship.

## Schema notes

### `GET /api/schema`

`observed` has the labels and types in use with their properties, how many
elements have each, and examples. `manual` has the notes of `/api/manual`.

### `GET /api/manual`

The descriptions that users wrote in the editor:

```json
{
  "version": 1,
  "labels": {"Person": {"description": "...", "fields": {"name": {"description": "...", "type": "string", "required": true, "example": "Ada", "notes": "...", "deprecated": false}}}},
  "relationships": {}
}
```

### `PUT /api/manual`

Replaces these descriptions.
