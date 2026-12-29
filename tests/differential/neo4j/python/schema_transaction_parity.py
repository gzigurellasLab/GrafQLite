#!/usr/bin/env python3
"""Compare schema commands inside explicit transactions."""

import sys

from neo4j import GraphDatabase

INDEX = "CREATE INDEX st FOR (n:St) ON (n.a)"
INDEX_IF = "CREATE INDEX st IF NOT EXISTS FOR (n:St) ON (n.a)"
CONSTRAINT = "CREATE CONSTRAINT st FOR (n:StData) REQUIRE n.a IS UNIQUE"
DROP = "DROP INDEX st"
SHOW = "SHOW INDEXES YIELD name WHERE name STARTS WITH 'st' RETURN name"
SHOW_CONSTRAINTS = "SHOW CONSTRAINTS YIELD name WHERE name STARTS WITH 'st' RETURN name"
WRITE = "CREATE (:StData {a: 1})"
READ = "MATCH (n:StData) RETURN count(n)"
CREATES = [
    INDEX,
    CONSTRAINT,
    "CREATE TEXT INDEX st FOR (n:St) ON (n.a)",
    "CREATE POINT INDEX st FOR (n:St) ON (n.a)",
    "CREATE FULLTEXT INDEX st FOR (n:St) ON EACH [n.a]",
    "CREATE VECTOR INDEX st FOR (n:St) ON (n.a) OPTIONS {indexConfig: "
    "{`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
]
# Each flow: queries before the transaction, queries inside it, how it ends.
FLOWS = [([], [create], end) for create in CREATES for end in ("commit", "rollback")] + [
    ([], [INDEX, SHOW], "commit"),
    ([], [INDEX, SHOW], "rollback"),
    ([], [CONSTRAINT, SHOW_CONSTRAINTS], "commit"),
    ([], [INDEX, INDEX_IF], "commit"),
    ([], [INDEX, INDEX], "commit"),
    ([], [INDEX, DROP], "commit"),
    ([], [INDEX, "CREATE INDEX st2 FOR (n:St) ON (n.b)"], "commit"),
    ([], ["EXPLAIN " + INDEX], "commit"),
    ([], ["CYPHER 5 " + INDEX], "commit"),
    ([], ["PROFILE " + INDEX], "commit"),
    ([], ["/* comment */ " + INDEX, "// comment\n" + SHOW], "commit"),
    ([], ["/* comment */ CREATE /* comment */ TEXT INDEX st FOR (n:St) ON (n.a) // end"], "commit"),
    ([INDEX], ["DROP RANGE INDEX st"], "commit"),
    ([INDEX], [SHOW], "commit"),
    ([INDEX], [DROP], "commit"),
    ([INDEX], [DROP, SHOW], "rollback"),
    ([INDEX], [DROP, INDEX], "commit"),
    ([WRITE, WRITE], [CONSTRAINT], "commit"),
    # Reads and schema commands can share a transaction. Writes cannot.
    ([], [READ, INDEX, READ], "commit"),
    ([], [WRITE, SHOW], "commit"),
    ([], [WRITE, INDEX], "commit"),
    ([], [INDEX, WRITE], "commit"),
    ([], [INDEX, SHOW, WRITE], "commit"),
    ([INDEX], [INDEX_IF, WRITE], "commit"),
    ([], ["DROP INDEX st IF EXISTS", WRITE], "commit"),
    ([], ["MATCH (n:StData) DELETE n", INDEX], "commit"),
]


def clean(session):
    for query in (
        "DROP CONSTRAINT st IF EXISTS",
        "DROP INDEX st IF EXISTS",
        "DROP INDEX st2 IF EXISTS",
        "MATCH (n:StData) DELETE n",
    ):
        session.run(query).consume()


def values(result):
    return sorted(str(list(record)) for record in result)


def run_flow(session, before, inside, end):
    clean(session)
    for query in before:
        session.run(query).consume()
    observed = []
    transaction = session.begin_transaction()
    try:
        for query in inside:
            result = transaction.run(query)
            rows = values(result)
            counters = vars(result.consume().counters)
            observed.append((rows, {k: v for k, v in counters.items() if not k.startswith("_")}))
        getattr(transaction, end)()
    except Exception as error:
        observed.append(getattr(error, "code", str(error)))
        transaction.close()
    observed += [values(session.run(query)) for query in (SHOW, SHOW_CONSTRAINTS, READ)]
    return observed


def observe(uri):
    with GraphDatabase.driver(
        uri, auth=("neo4j", "password"), warn_notification_severity="OFF"
    ) as driver, driver.session() as session:
        observed = [run_flow(session, *flow) for flow in FLOWS]
        clean(session)
        return observed


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: schema_transaction_parity.py NEO4J_URI GRAFQLITE_URI")
    failed = 0
    for flow, want, got in zip(FLOWS, observe(sys.argv[1]), observe(sys.argv[2])):
        if want != got:
            failed += 1
            print(f"FAIL {flow}\n  Neo4j:     {want}\n  GrafQLite: {got}")
    print(f"schema transaction parity: {len(FLOWS) - failed}/{len(FLOWS)} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
