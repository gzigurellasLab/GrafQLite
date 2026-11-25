#!/usr/bin/env python3
"""Compare GrafQLite's native privilege catalog with Neo4j Enterprise."""

from __future__ import annotations

import argparse
from collections import Counter
from typing import Any

from neo4j import GraphDatabase


def catalog(driver: Any, database: str) -> Counter[tuple[Any, ...]]:
    with driver.session(database=database) as session:
        rows = session.run("SHOW SUPPORTED PRIVILEGES").data()
    return Counter(
        (
            row["action"],
            row["qualifier"],
            row["target"],
            tuple(row["scope"] or ()),
            row["description"],
        )
        for row in rows
    )


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True, help="Neo4j Enterprise Bolt URI")
    parser.add_argument("--gql", required=True, help="GrafQLite Bolt URI")
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument(
        "--gql-database",
        default=None,
        help="optional GrafQLite database name; omit to use the standalone endpoint's default single-file database",
    )
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    parser.add_argument("--neo4j-user")
    parser.add_argument("--neo4j-password")
    parser.add_argument("--gql-user")
    parser.add_argument("--gql-password")
    args = parser.parse_args()

    neo_auth = (args.neo4j_user or args.user, args.neo4j_password or args.password)
    gql_auth = (args.gql_user or args.user, args.gql_password or args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=neo_auth)
    gql = GraphDatabase.driver(args.gql, auth=gql_auth)
    try:
        expected = catalog(neo, args.neo4j_database)
        actual = catalog(gql, args.gql_database)
    finally:
        neo.close()
        gql.close()

    missing = expected - actual
    unexpected_duplicates = actual - expected
    duplicate_rows = [row for row, count in actual.items() if count > 1]
    if missing:
        print("MISSING/DIFFERENT NEO4J PRIVILEGE ROWS:")
        for row, count in sorted(missing.items(), key=lambda item: repr(item[0])):
            print(f"  {count}x {row!r}")
    if unexpected_duplicates:
        extensions = sum(unexpected_duplicates.values())
        print(f"GrafQLite-only extension rows: {extensions}")
    if duplicate_rows:
        print("Duplicate rows (not valid extensions):")
        for row in duplicate_rows:
            print(f"  {row!r}")
        return 1
    if missing:
        return 1
    print(
        "PRIVILEGE CATALOG PARITY: PASS "
        f"(Neo4j rows={sum(expected.values())}, GrafQLite rows={sum(actual.values())}, "
        f"GrafQLite extensions={sum((actual - expected).values())})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
