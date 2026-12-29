#!/usr/bin/env python3
"""Compare user commands inside explicit transactions."""

from __future__ import annotations

import argparse
import sys
from typing import Any

from neo4j import GraphDatabase

CREATE = "CREATE USER txa SET PASSWORD 'password12'"
USERS = "SHOW USERS YIELD user WHERE user STARTS WITH 'tx' RETURN user"
INDEX = "CREATE INDEX admin_tx FOR (n:AdminTx) ON (n.a)"
# (database, statements, end)
FLOWS = [
    (None, [CREATE], "commit"),
    (None, [CREATE], "rollback"),
    ("system", [CREATE], "commit"),
    ("system", [CREATE], "rollback"),
    ("system", [CREATE, "CREATE USER txb SET PASSWORD 'password12'", USERS], "commit"),
    ("system", [CREATE, CREATE], "commit"),
    ("system", [CREATE, "DROP USER txa"], "commit"),
    (None, ["RETURN 1", CREATE], "commit"),
    (None, ["CREATE (:AdminTx)", CREATE], "commit"),
    (None, [INDEX, CREATE], "commit"),
    (None, [CREATE, "RETURN 1"], "commit"),
    (None, [CREATE, "CREATE (:AdminTx)"], "commit"),
    (None, [CREATE, INDEX], "commit"),
    (None, ["RETURN 1", USERS], "commit"),
    (None, [USERS, "RETURN 1"], "commit"),
    (None, ["SHOW CURRENT USER YIELD user RETURN user"], "commit"),
    ("system", ["RETURN 1"], "commit"),
]


def failure(exc: Exception) -> str:
    code = getattr(exc, "code", None)
    if code and code.endswith("ForbiddenDueToTransactionType"):
        return f"{code}: {exc.message}"
    return code or type(exc).__name__


def clean(driver: Any) -> None:
    with driver.session(database="system") as session:
        for user in ("txa", "txb"):
            session.run(f"DROP USER {user} IF EXISTS").consume()
    with driver.session() as session:
        session.run("MATCH (n:AdminTx) DELETE n").consume()
        session.run("DROP INDEX admin_tx IF EXISTS").consume()


def run_flow(driver: Any, database: str | None, statements: list[str], end: str) -> tuple:
    steps: list[Any] = []
    with driver.session(**({"database": database} if database else {})) as session:
        try:
            transaction = session.begin_transaction()
            for statement in statements:
                try:
                    steps.append([row.values() for row in transaction.run(statement)])
                except Exception as exc:
                    steps.append(failure(exc))
            getattr(transaction, end)()
            steps.append(end)
        except Exception as exc:
            steps.append(failure(exc))
    with driver.session(database="system") as session:
        users = sorted(row["user"] for row in session.run(USERS))
    with driver.session() as session:
        nodes = session.run("MATCH (n:AdminTx) RETURN count(n) AS n").single()["n"]
    return steps, users, nodes


def exercise(uri: str, user: str, password: str) -> list[tuple]:
    with GraphDatabase.driver(uri, auth=(user, password), notifications_min_severity="OFF") as driver:
        results = []
        for flow in FLOWS:
            clean(driver)
            results.append(run_flow(driver, *flow))
        clean(driver)
        for statement in (CREATE, USERS, "DROP USER txa"):
            results.append(([row.values() for row in driver.execute_query(statement).records],))
        clean(driver)
        return results


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True, action="append")
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    neo = exercise(args.neo4j, args.user, args.password)
    names = [*FLOWS, "execute_query create", "execute_query show", "execute_query drop"]
    failures = 0
    for uri in args.gql:
        for name, left, right in zip(names, neo, exercise(uri, args.user, args.password), strict=True):
            if left != right:
                failures += 1
                print(f"FAIL {uri} {name}:\n  neo4j {left!r}\n  gql   {right!r}")
    if failures:
        return 1
    print(f"ADMIN TRANSACTION PARITY: PASS ({len(names)} flows)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
