#!/usr/bin/env python3
"""Compare the stable authenticated Community administration projections."""

from __future__ import annotations

import argparse
import sys
from typing import Any

from neo4j import GraphDatabase

from differential_parity import mask_enterprise_columns, server_info


def rows(driver: Any, statement: str) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [dict(record) for record in session.run(statement)]


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    projections = (
        "SHOW CURRENT USER YIELD user, passwordChangeRequired, suspended, home "
        "RETURN user, passwordChangeRequired, suspended, home",
        "SHOW USERS YIELD user, passwordChangeRequired, suspended, home "
        "RETURN user, passwordChangeRequired, suspended, home ORDER BY user",
    )
    try:
        _, edition = server_info(neo)
        for statement in projections:
            left, right = rows(neo, statement), rows(gql, statement)
            if edition != "enterprise":
                # Community always returns null for the account status, which
                # GrafQLite implements (gap matrix, "SHOW CURRENT USER contract").
                right = mask_enterprise_columns(left, right, ("suspended",))
            if left != right:
                print(f"FAIL {statement}: neo4j={left!r} gql={right!r}")
                return 1
        print("ADMIN PARITY: PASS (authenticated Community projections)")
        return 0
    finally:
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
