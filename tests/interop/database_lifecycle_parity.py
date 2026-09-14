#!/usr/bin/env python3
"""Exercise named-database lifecycle and alias routing over Bolt."""

from __future__ import annotations

import argparse
import sys

from neo4j import GraphDatabase


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--gql", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    driver = GraphDatabase.driver(args.gql, auth=(args.user, args.password))
    database = "interop_lifecycle"
    alias = "interop_alias"
    try:
        with driver.session(database="gql") as session:
            session.run(f"DROP ALIAS {alias} IF EXISTS").consume()
            session.run(f"DROP DATABASE {database} IF EXISTS").consume()
            session.run(f"CREATE DATABASE {database}").consume()
            session.run(f"CREATE ALIAS {alias} FOR DATABASE {database}").consume()
            names = {record["name"] for record in session.run("SHOW DATABASES")}
            if database not in names:
                print(f"FAIL database {database!r} missing from SHOW DATABASES")
                return 1
        with driver.session(database=alias) as session:
            value = session.run("RETURN 7 AS value").single()["value"]
            if int(value) != 7:
                print(f"FAIL alias returned {value!r}")
                return 1
        with driver.session(database="gql") as session:
            session.run(f"DROP ALIAS {alias}").consume()
            session.run(f"DROP DATABASE {database}").consume()
        try:
            with driver.session(database=alias) as session:
                session.run("RETURN 1").consume()
        except Exception as exc:
            if getattr(exc, "code", None) != "Neo.ClientError.Database.DatabaseNotFound":
                print(f"FAIL removed alias error code: {getattr(exc, 'code', None)!r}")
                return 1
        else:
            print("FAIL removed alias remained routable")
            return 1
        print("DATABASE LIFECYCLE PARITY: PASS")
        return 0
    finally:
        driver.close()


if __name__ == "__main__":
    sys.exit(main())
