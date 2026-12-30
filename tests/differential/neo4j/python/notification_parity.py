#!/usr/bin/env python3
"""Compare the notifications and GQL statuses of query summaries.

Bolt 5.0 carries "notifications". Bolt 5.7 and later carry "statuses".
"""

import json
import sys

from neo4j import GraphDatabase

from bolt_messages import PULL, RESET, RUN, Connection

SETUP = [
    "CREATE (:NtA {x: 1})-[:NtR]->(:NtA {x: 2})",
    "CREATE INDEX nt_index FOR (n:NtA) ON (n.x)",
    "CREATE CONSTRAINT nt_unique FOR (n:NtC) REQUIRE n.x IS UNIQUE",
    "CREATE (n:NtGone {gone: 1})-[:NtGone]->(n)",
    "MATCH (n:NtGone) DETACH DELETE n",
]
CLEANUP = [
    "MATCH (n:NtA) DETACH DELETE n",
    "DROP INDEX nt_index IF EXISTS",
    "DROP CONSTRAINT nt_unique IF EXISTS",
]
# Neo4j's query cache ignores spaces, and returns the positions of the query it
# cached. Two queries must therefore differ in more than their layout.
QUERIES = [
    # No notification: one status that tells how the query ended.
    "RETURN 1 AS x",
    "UNWIND [] AS x RETURN x",
    "MATCH (n:NtA) SET n.x = n.x",
    "MATCH (n:NtA) WHERE n.x > 5 RETURN n",
    "EXPLAIN RETURN 1 AS x",
    "SHOW INDEXES YIELD name WHERE name = 'none' RETURN name",
    # Unknown relationship type.
    "MATCH (a)-[:Missing]->(b) RETURN a",
    "MATCH (a)-[r:Missing]->(b) RETURN count(r)",
    "MATCH (a)\n  -[:MissingBelow]->(b) RETURN a",
    "WITH 'è€𝄞' AS s MATCH (a)-[:Missing]->(b) RETURN s",
    "MATCH (n:NtA) WHERE EXISTS { (n)-[:Missing]->() } RETURN n.x",
    "MATCH ()-[r]->() WHERE r:Missing RETURN r",
    "MATCH ()-[r:`Missing T`|NtR*1..2]->() RETURN count(r)",
    # Unknown label.
    "MATCH (n:Missing) RETURN n",
    "MATCH (n:NtA|Missing) RETURN count(n)",
    "MATCH (n:NtA) WHERE n:Missing RETURN n",
    "MATCH (n:NtA) RETURN count(n:Missing|Missing2)",
    "RETURN EXISTS { (:Missing) } AS found",
    "MATCH (n:$('Missing')) RETURN n",
    "EXPLAIN MATCH (n:Missing) RETURN n",
    # Unknown property.
    "MATCH (n:NtA) RETURN count(n.missing)",
    "MATCH (n:NtA {missing: 1}) RETURN n",
    "MATCH (n:NtA) RETURN count(n['missing'])",
    "MATCH (n:NtA) RETURN count(n {.x, .missing})",
    "MATCH (n:NtA) WITH collect(n) AS c RETURN c[0].missing AS m",
    "MATCH ()-[r:NtR]->() RETURN count(startNode(r).missing)",
    "MATCH (n:NtA)\n  WHERE n.missing = 1\n  RETURN n:Missing",
    "MATCH (n:NtA) RETURN count([(n)-[:Missing]->(m:Missing2) | m.missing])",
    "UNWIND [{a: 1}] AS row RETURN row.missing",
    # A query that writes can create the names.
    "MATCH (n:Missing) SET n.x = 1",
    "MATCH (n:Missing) DETACH DELETE n",
    # The data and the schema had these names.
    "MATCH (n:NtC) RETURN n.gone",
    "MATCH (n:NtGone)-[:NtGone]->() RETURN n",
    # Deprecated syntax.
    "CALL { RETURN 1 AS x } RETURN x",
    "MATCH (n:NtA) CALL { WITH n RETURN 1 AS x } RETURN x",
    "MATCH (n:NtA) OPTIONAL CALL { WITH n RETURN 1 AS x UNION WITH n RETURN 2 AS x } RETURN x",
    "CALL { CALL { RETURN 1 AS y } RETURN y AS x } RETURN x",
    "MATCH (n:NtA) WHERE EXISTS { CALL { RETURN 1 AS x } RETURN x } RETURN count(n)",
    "MATCH (n:NtA) WHERE id(n) < 0 OR ID( n ) < 0 RETURN n",
    "MATCH ()-[:NtR|:NtR]->() RETURN count(*)",
    "MATCH (n:NtA) WHERE (n)-[:NtR|NtR|:NtR]->() RETURN count(*)",
    "MATCH (n:NtA) CALL (n) { CALL db.create.setVectorProperty(n, 'gone', [1.0]) YIELD node RETURN 1 AS x } RETURN count(*)",
    "CYPHER planner=idp connectComponentsPlanner=greedy RETURN 1 AS x",
    # Options of the CYPHER prefix.
    "CYPHER runtime=interpreted RETURN 1 AS x",
    "CYPHER runtime=parallel MATCH (n:NtA) RETURN count(n)",
    "CYPHER replan=force CYPHER 5 updateStrategy=eager expressionEngine=interpreted RETURN 1 AS x",
    "CYPHER runtime=missing RETURN 1 AS x",
    "CYPHER missing=1.5 RETURN 1 AS x",
    "CYPHER missing=value RETURN 1 AS x",
    "CYPHER planner=dp planner=idp RETURN 1 AS x",
    "CYPHER runtime=slotted operatorEngine=compiled RETURN 1 AS x",
    "CYPHER 6 RETURN 1 AS x",
    "CYPHER missing RETURN 1 AS x",
    # Parameters that the request does not have.
    "EXPLAIN RETURN $zz AS x, $yy AS y, $aa AS z, $zz AS w",
    "EXPLAIN MATCH (n:NtA {v: $zz}) SET n.v = $`a b` RETURN n LIMIT $yy",
    "EXPLAIN CALL (*) { RETURN $zz AS a } RETURN a, $yy AS b",
    "EXPLAIN RETURN $zz AS x UNION RETURN $yy AS x",
    "EXPLAIN CALL db.index.fulltext.queryNodes",
    "EXPLAIN SHOW INDEXES YIELD name WHERE name = $zz",
    "EXPLAIN DROP INDEX $zz IF EXISTS",
    "RETURN $zz AS x, $yy AS y",
    "MATCH (n:NtMissing {v: $zz}) RETURN n",
    # Nodes and relationships as property maps.
    "MATCH (n:NtA)-[r]->(m) SET n = m, m += (r), r = properties(n)",
    "MATCH (n:NtA) MERGE (m:NtMissing) ON CREATE SET m = n FOREACH (x IN [1] | SET m += n) DELETE m",
    "MATCH (n:NtA) CALL (n) { WITH n AS `m n` SET n = `m n` } RETURN count(n)",
    "MATCH (n:NtA)-[r]->() SET n = startNode(r)",
    # References to what the same clause creates.
    "CREATE (a:NtA {x: 1}), (b:NtA {x: a.x + a.y, y: a.z}), (c:NtA {x: a.x, y: b.x}) DELETE a, b, c",
    "CREATE (b:NtA {x: a.x}), (a:NtA {x: 1}) DELETE a, b",
    "CREATE p = (a:NtA), (b:NtA {x: length(p)}) DELETE a, b",
    "CREATE (a:NtA {x: 1}), (b:NtA {x: [a IN [1] | a][0]}) DELETE a, b",
    "CREATE (a:NtA {x: 1})-[:NtR]->(b:NtA {x: a.x}) DETACH DELETE a, b",
    "CREATE (a:NtA {x: 1}), (b:NtA {x: a{.x}.x, y: a:NtA}) DELETE a, b",
    "MATCH (a:NtA) CREATE (a)-[r:NtR]->(b:NtA {x: a.x}), (c:NtA {x: b.x}) DELETE r, b, c",
    "MERGE (a:NtA {x: 9})-[r:NtR]->(b:NtA {x: a.x}) DETACH DELETE a, b",
    # Schema commands without effect.
    "DROP INDEX nt_missing IF EXISTS",
    "DROP CONSTRAINT `nt missing` IF EXISTS",
    # Cartesian products.
    "MATCH (n:NtA), (m:NtA) RETURN count(*)",
    "MATCH (n:NtA)\n  OPTIONAL MATCH (a), (b), (a)-->(c), () RETURN count(*)",
    "MATCH (n:NtA) MATCH (m:NtA), (n) SET m.x = m.x",
    "MATCH (n:NtA), (m:NtA), p = shortestPath((n)-[*..2]->(m)) WHERE n.x < m.x RETURN count(p)",
    "RETURN COUNT { (a:NtA), (b:NtA) } AS pairs",
    "MATCH (n:NtA) WHERE EXISTS { MATCH (a:NtA {x:n.x}), (b where b.x>1 and not b.x is null) } RETURN n.x",
    "MATCH (n:NtA), p = (a)-[r:NtR|NtR*2]->(b {x: [1,-2], gone: \"it's\"}) RETURN count(p)",
    "MATCH (n:NtA), (a)-->{,2}(b:!NtA&(NtC|%)) ((c)<-[q:NtR]-(d) WHERE c.x < d.x)+ RETURN count(*)",
    "MATCH (n:NtA), (a:$('NtA')) WHERE n.x = a.x RETURN count(*)",
    # Schema commands without an effect.
    "CREATE INDEX nt_index IF NOT EXISTS FOR (n:NtA) ON (n.x)",
    "CREATE CONSTRAINT nt_unique IF NOT EXISTS FOR (n:NtC) REQUIRE n.x IS UNIQUE",
    # Shortest paths without a limit, or of one relationship.
    "MATCH p = shortestPath( (a:NtA {x:1}) -[ :NtR* ]->(b:NtA) ) WHERE a <> b RETURN count(p)",
    "MATCH (a:NtA {x: 1}), (b:NtA {x: 2}) RETURN size(allShortestPaths((a)-[*]-(b))) AS n",
    "MATCH (a:NtA {x: 1}) WHERE EXISTS { MATCH p = shortestPath((a)-[*]-(b:NtA {x: 2})) } RETURN a.x",
    "MATCH p = shortestPath((a:NtA {x: 1})-[*1..]->(b:NtA {x: 2})) RETURN count(p)",
    "MATCH p = AllShortestPaths( (a:NtA {x:1})<-[r:NtR|NtR]-(b:NtA) ) WHERE a.x < b.x RETURN count(p)",
    "MATCH (a:NtA {x: 1}), (b:NtA {x: 2}) RETURN shortestPath((a)-->(b)) IS NULL AS n",
    # Characters that Cypher 25 does not accept in names.
    "WITH 1 AS a$b, 2 AS `c$d` RETURN a$b + `c$d` AS e\u00a3f$",
    "MATCH (n:NtA) WHERE n.x$ IS NULL SET n = n RETURN count(*) AS a\u200db",
    # Procedures whose output will change.
    "CALL db.schema.nodeTypeProperties() YIELD nodeType RETURN count(*)",
    "MATCH (n) WITH count(n) AS c OPTIONAL CALL db.schema.relTypeProperties() YIELD relType RETURN count(*)",
    # A hint for an index that does not exist.
    "MATCH (n:NtA) USING INDEX n:NtA(x, x) WHERE n.x = 1 RETURN n.x",
]


def in_order(summary):
    """Sort the notifications of a summary, which Neo4j gives in any order."""
    return {
        key: value and sorted(value, key=lambda entry: json.dumps(entry, sort_keys=True))
        for key, value in summary.items()
    }


def run_all(driver, queries):
    with driver.session() as session:
        for query in queries:
            session.run(query).consume()


def old_protocol(uri):
    connection = Connection(uri)
    observed = []
    for query in QUERIES:
        kind, value = connection.ask(RUN, query, {}, {})[-1]
        if kind == "SUCCESS":
            kind, value = connection.ask(PULL, {"n": -1})[-1]
        if kind == "SUCCESS":
            observed.append(in_order({key: value.get(key) for key in ("notifications", "statuses")}))
        else:
            observed.append(value["code"])
            connection.ask(RESET)
    connection.close()
    return observed


def new_protocol(driver):
    observed = []
    with driver.session() as session:
        for query in QUERIES:
            try:
                metadata = session.run(query).consume().metadata
                observed.append(in_order({key: metadata.get(key) for key in ("notifications", "statuses")}))
            except Exception as error:
                observed.append(getattr(error, "code", str(error)))
    return observed


def observe(uri):
    with GraphDatabase.driver(
        uri, auth=("neo4j", "password"), warn_notification_severity="OFF"
    ) as driver:
        run_all(driver, CLEANUP + SETUP)
        try:
            return old_protocol(uri), new_protocol(driver)
        finally:
            run_all(driver, CLEANUP)


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: notification_parity.py NEO4J_URI GRAFQLITE_URI")
    neo4j, grafqlite = observe(sys.argv[1]), observe(sys.argv[2])
    failed = 0
    for protocol, expected, actual in zip(("Bolt 5.0", "Bolt 5.7+"), neo4j, grafqlite):
        for query, want, got in zip(QUERIES, expected, actual):
            if want != got:
                failed += 1
                print(f"FAIL {protocol} {query!r}")
                print(f"  Neo4j:     {json.dumps(want, sort_keys=True)}")
                print(f"  GrafQLite: {json.dumps(got, sort_keys=True)}")
    total = 2 * len(QUERIES)
    print(f"notification parity: {total - failed}/{total} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
