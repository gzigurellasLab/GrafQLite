#!/usr/bin/env python3
"""Compare the update counts, query type, and timings of query summaries."""

import sys

from neo4j import GraphDatabase
from neo4j.exceptions import Neo4jError

# (query, session database). Each query sees the changes of the ones before it.
CASES = [
    (query, None)
    for query in [
        "RETURN 1 AS x",
        "CREATE (:SumA {a: 1, b: 2})-[:SUM {c: 1}]->(:SumB:SumC)",
        "CREATE (n:SumA {a: null}) RETURN n.a AS a",
        "CREATE (:SumA), (:SumA), ()",
        "MATCH (n:SumA) RETURN count(n) AS c",
        "MATCH (n:SumA {a: 1}) SET n.b = 3",
        "MATCH (n:SumA {a: 1}) SET n.b = 3 RETURN n.b AS b",
        "MATCH (n:SumA {a: 1}) SET n.missing = null",
        "MATCH (n:SumA {a: 1}) SET n.b = null",
        "MATCH (n:SumA {a: 1}) SET n += {a: 1, c: 2}",
        "MATCH (n:SumA {a: 1}) SET n = {a: 1, e: 5}",
        "MATCH (n:SumA {a: 1}) SET n:SumA",
        "MATCH (n:SumA {a: 1}) SET n:SumA:SumD:SumE",
        "MATCH (n:SumA {a: 1}) SET n['f'] = 1",
        "MATCH (n:SumA {a: 1}) SET n:$('SumF')",
        "MATCH (n:SumA {a: 1}) REMOVE n:SumD:SumMissing",
        "MATCH (n:SumA {a: 1}) REMOVE n.e, n.missing",
        "MATCH ()-[r:SUM]->() SET r.c = 2, r.d = 3",
        "MERGE (n:SumM {k: 1})",
        "MERGE (n:SumM {k: 1})",
        "MERGE (n:SumM {k: 2}) ON CREATE SET n.created = true RETURN n.k AS k",
        "MERGE (n:SumM {k: 2}) ON MATCH SET n.matched = true, n:SumMatched",
        "MATCH (a:SumM {k: 1}), (b:SumM {k: 2}) MERGE (a)-[r:SUMM {p: 1}]->(b)",
        "MATCH (a:SumM {k: 1}), (b:SumM {k: 2}) MERGE (a)-[r:SUMM {p: 1}]->(b)",
        "FOREACH (i IN range(1, 3) | CREATE (:SumFor {i: i}))",
        "FOREACH (i IN [] | CREATE (:SumFor {i: i}))",
        "UNWIND [1, 2] AS i CALL (i) { CREATE (n:SumCall {i: i}) RETURN n } RETURN n.i AS i",
        "UNWIND [1, 2] AS i CALL (i) { CREATE (:SumCall {i: i}) }",
        "UNWIND [1, 2, 3] AS i CALL (i) { CREATE (:SumBatch {i: i}) } IN TRANSACTIONS OF 2 ROWS",
        "UNWIND [1, 0, 2] AS i CALL (i) { CREATE (:SumBatch {i: 1 / i}) }"
        " IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE",
        "UNWIND [1, 2] AS i CALL (i) { MATCH (n:SumBatch) WHERE n.i = i RETURN count(n) AS c } RETURN c",
        "CREATE (n:SumTemp) DELETE n",
        "CREATE (:SumUnion) RETURN 1 AS x UNION ALL CREATE (:SumUnion) RETURN 2 AS x",
        "MATCH (n:SumNone) DELETE n",
        "MATCH (n:SumNone) SET n.a = 1 RETURN n",
        "EXPLAIN CREATE (:SumA)",
        "EXPLAIN CREATE (n:SumA) RETURN n",
        "EXPLAIN MATCH (n) RETURN n",
        "PROFILE CREATE (:SumA)",
        "CREATE INDEX sum_range FOR (n:SumA) ON (n.a)",
        "CREATE INDEX sum_range IF NOT EXISTS FOR (n:SumA) ON (n.a)",
        "CREATE TEXT INDEX sum_text FOR (n:SumA) ON (n.t)",
        "CREATE POINT INDEX sum_point FOR (n:SumA) ON (n.p)",
        "CREATE FULLTEXT INDEX sum_fulltext FOR (n:SumA) ON EACH [n.t]",
        "CREATE VECTOR INDEX sum_vector FOR (n:SumA) ON (n.v) OPTIONS {indexConfig:"
        " {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
        "EXPLAIN CREATE INDEX sum_other FOR (n:SumA) ON (n.z)",
        "SHOW INDEXES",
        "SHOW INDEXES YIELD name RETURN count(name) AS c",
        "DROP INDEX sum_range",
        "DROP INDEX sum_range IF EXISTS",
        "DROP INDEX sum_text",
        "DROP INDEX sum_point",
        "DROP INDEX sum_fulltext",
        "DROP INDEX sum_vector",
        "CREATE CONSTRAINT sum_unique FOR (n:SumU) REQUIRE n.a IS UNIQUE",
        "CREATE CONSTRAINT sum_unique IF NOT EXISTS FOR (n:SumU) REQUIRE n.a IS UNIQUE",
        "SHOW CONSTRAINTS",
        "DROP CONSTRAINT sum_unique",
        "DROP CONSTRAINT sum_unique IF EXISTS",
        "SHOW PROCEDURES YIELD name RETURN count(name) AS c",
        "SHOW FUNCTIONS YIELD name RETURN count(name) AS c",
        "SHOW TRANSACTIONS YIELD database RETURN count(database) AS c",
        "SHOW SETTINGS YIELD name RETURN count(name) AS c",
        "SHOW DATABASES YIELD name RETURN count(name) AS c",
        "SHOW USERS",
        "CALL dbms.components()",
        "CALL dbms.components() YIELD name RETURN name",
        "CALL db.labels()",
        "CALL db.labels() YIELD label RETURN count(label) AS c",
        "CALL db.awaitIndexes()",
        "CALL db.createLabel('SumLabel')",
        "CALL db.ping()",
        "MATCH (n:SumA {a: 1}) CALL db.create.setNodeVectorProperty(n, 'vec', [1.0, 2.0])",
        "MATCH ()-[r:SUM]->() DELETE r",
        "MATCH (n:SumM) DETACH DELETE n",
        "MATCH (n) WHERE any(label IN labels(n) WHERE label STARTS WITH 'Sum') DETACH DELETE n",
        "MATCH (n:SumA) DELETE n",
    ]
] + [
    (query, "system")
    for query in [
        "SHOW DATABASES YIELD name RETURN count(name) AS c",
        "SHOW USERS",
        "CREATE USER summary_user SET PASSWORD 'password12' CHANGE NOT REQUIRED",
        "CREATE USER summary_user IF NOT EXISTS SET PASSWORD 'password12'",
        "CREATE OR REPLACE USER summary_user SET PASSWORD 'password13'",
        "ALTER USER summary_user SET PASSWORD 'password14'",
        "ALTER USER summary_missing IF EXISTS SET PASSWORD 'password14'",
        "RENAME USER summary_user TO summary_user2",
        "RENAME USER summary_user IF EXISTS TO summary_user3",
        "DROP USER summary_user2",
        "DROP USER summary_user2 IF EXISTS",
    ]
]


def observe(uri):
    """Run every case and return what the summaries say."""
    observed = []
    with GraphDatabase.driver(
        uri, auth=("neo4j", "password"), notifications_min_severity="OFF"
    ) as driver:
        for query, database in CASES:
            with driver.session(database=database) as session:
                try:
                    result = session.run(query)
                    list(result)
                    metadata = result.consume().metadata
                    observed.append(
                        {
                            "stats": metadata.get("stats"),
                            "type": metadata.get("type"),
                            "timings": sorted(
                                key
                                for key in ("t_first", "t_last")
                                if isinstance(metadata.get(key), int)
                                and metadata[key] >= 0
                            ),
                        }
                    )
                except Neo4jError as error:
                    observed.append({"error": error.code})
    return observed


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: summary_parity.py NEO4J_URI GRAFQLITE_URI")
    neo4j, grafqlite = observe(sys.argv[1]), observe(sys.argv[2])
    failed = 0
    for (query, _), expected, actual in zip(CASES, neo4j, grafqlite):
        if expected != actual:
            failed += 1
            print(f"FAIL {query}\n  Neo4j:     {expected}\n  GrafQLite: {actual}")
    print(f"query summary parity: {len(CASES) - failed}/{len(CASES)} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
