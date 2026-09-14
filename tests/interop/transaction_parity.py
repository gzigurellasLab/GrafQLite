#!/usr/bin/env python3
"""Compare explicit Bolt transaction commit/rollback semantics."""

from __future__ import annotations

import argparse
import sys
from typing import Any

from neo4j import GraphDatabase


def state(driver: Any) -> list[tuple[str, int]]:
    with driver.session() as session:
        return [(row["name"], int(row["age"])) for row in session.run(
            "MATCH (n:TxParity) RETURN n.name AS name, n.age AS age ORDER BY name"
        )]


def exercise(uri: str, user: str, password: str) -> list[tuple[str, int]]:
    driver = GraphDatabase.driver(uri, auth=(user, password))
    try:
        driver.verify_connectivity()
        with driver.session() as session:
            session.run("MATCH (n:TxParity) DETACH DELETE n").consume()

        with driver.session() as session:
            def commit(tx: Any) -> None:
                tx.run("CREATE (:TxParity {name: 'committed', age: 1})").consume()

            session.execute_write(commit)

            def rollback(tx: Any) -> None:
                tx.run("CREATE (:TxParity {name: 'rolled-back', age: 2})").consume()
                raise RuntimeError("intentional rollback")

            try:
                session.execute_write(rollback)
            except RuntimeError as exc:
                if "intentional rollback" not in str(exc):
                    raise
            else:
                raise AssertionError("rollback callback unexpectedly committed")

        return state(driver)
    finally:
        driver.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    neo = exercise(args.neo4j, args.user, args.password)
    gql = exercise(args.gql, args.user, args.password)
    if neo != gql:
        print(f"TRANSACTION PARITY: FAIL neo4j={neo!r} gql={gql!r}")
        return 1
    if neo != [("committed", 1)]:
        print(f"TRANSACTION PARITY: FAIL unexpected final state={neo!r}")
        return 1
    print("TRANSACTION PARITY: PASS (explicit commit preserved; explicit rollback discarded)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
