#!/usr/bin/env python3
"""Compare plural graph-selector privilege enforcement over Bolt."""

from __future__ import annotations

import argparse
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase


def consume(driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None):
    with driver.session(database=database) as session:
        return [tuple(record.values()) for record in session.run(statement, parameters or {})]


def admin(driver: Any, database: str, statement: str) -> None:
    consume(driver, database, statement)


def execute(driver: Any, database: str, statement: str):
    try:
        return True, consume(driver, database, statement), None
    except Exception as exc:
        return False, None, (getattr(exc, "code", None), getattr(exc, "gql_status", None), str(exc))


def canonical_value(value: Any) -> Any:
    """Ignore engine-specific element IDs while retaining entity shape."""
    if hasattr(value, "labels") and hasattr(value, "items"):
        return ("node", tuple(sorted(value.labels)), tuple(sorted(value.items())))
    if hasattr(value, "type") and hasattr(value, "nodes") and hasattr(value, "items"):
        return (
            "relationship",
            value.type,
            canonical_value(value.nodes[0]),
            canonical_value(value.nodes[1]),
            tuple(sorted(value.items())),
        )
    if isinstance(value, list):
        return [canonical_value(item) for item in value]
    if isinstance(value, tuple):
        return tuple(canonical_value(item) for item in value)
    if isinstance(value, dict):
        return {key: canonical_value(item) for key, item in value.items()}
    return value


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-user", default="neo4j")
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-user", default="neo4j")
    parser.add_argument("--gql-password", default="password")
    parser.add_argument("--gql-database", default="gql")
    args = parser.parse_args()

    neo = GraphDatabase.driver(args.neo4j, auth=(args.neo4j_user, args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=(args.gql_user, args.gql_password))
    token = uuid.uuid4().hex[:12]
    neo_database = f"gqlite-graph-priv-{token}"
    role, user = f"gqlite_graph_priv_role_{token}", f"gqlite_graph_priv_user_{token}"
    password = f"GraphPriv-{uuid.uuid4().hex}-A1!"
    label = f"PluralGraphPrivilege{token}"
    other_label = f"PluralGraphPrivilegeOther{token}"
    # Neo4j requires every explicitly named graph in a plural selector to
    # exist; `system` is present on both the Enterprise oracle and the local
    # single-file endpoint's privilege catalog.
    other_graph = "system"
    gql_database = args.gql_database
    neo_created = False
    user_driver = None
    gql_user = None
    failure = None
    cleanup_errors = []
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        admin(neo, "system", f"CREATE DATABASE `{neo_database}` WAIT")
        neo_created = True
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"CREATE ROLE `{role}`")
            admin(driver, admin_database, f"CREATE USER `{user}` SET PASSWORD '{password}' CHANGE NOT REQUIRED")
            admin(driver, admin_database, f"GRANT ACCESS ON DATABASE `{data_database}` TO `{role}`")
            admin(driver, admin_database, f"GRANT ROLE `{role}` TO `{user}`")
            admin(
                driver,
                data_database,
                f"CREATE (:`{label}` {{publicValue: 'visible-a', secret: 'hidden-a'}}), "
                f"(:`{label}` {{publicValue: 'visible-b', secret: 'hidden-b'}}), "
                f"(:`{other_label}` {{publicValue: 'unselected'}}), "
                "(:ParitySecretProbe {private: 'classified'}), (:ParityPublicProbe {private: 'visible'})",
            )

        user_driver = GraphDatabase.driver(args.neo4j, auth=(user, password))
        gql_user = GraphDatabase.driver(args.gql, auth=(user, password))
        query = f"MATCH (n:`{label}`) RETURN n.publicValue, n.secret ORDER BY n.publicValue"
        query_other = f"MATCH (n:`{other_label}`) RETURN n.publicValue"

        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"GRANT TRAVERSE ON GRAPHS `{data_database}`, `{other_graph}` NODES `{label}` TO `{role}`")
            admin(driver, admin_database, f"GRANT READ {{publicValue}} ON GRAPHS `{other_graph}`, `{data_database}` NODES `{label}` TO `{role}`")
            admin(driver, admin_database, f"GRANT TRAVERSE ON GRAPH `{data_database}` NODES ParitySecretProbe, ParityPublicProbe TO `{role}`")
            admin(driver, admin_database, f"GRANT READ {{private}} ON GRAPH `{data_database}` NODES ParityPublicProbe TO `{role}`")

        def compare(name: str, expected_rows: list[tuple[Any, ...]] | None, *, other: bool = False) -> None:
            statement = query_other if other else query
            neo_result = execute(user_driver, neo_database, statement)
            gql_result = execute(gql_user, gql_database, statement)
            if expected_rows is None:
                if neo_result[0] or gql_result[0] or neo_result[2] != gql_result[2]:
                    raise AssertionError(f"{name}: Neo4j={neo_result!r}; GrafQLite={gql_result!r}")
            elif neo_result != (True, expected_rows, None) or gql_result != neo_result:
                raise AssertionError(f"{name}: expected={expected_rows!r}; Neo4j={neo_result!r}; GrafQLite={gql_result!r}")
            print(f"PASS {name}")

        observed_mismatches: list[str] = []

        def compare_observed(name: str, statement: str) -> None:
            neo_result = execute(user_driver, neo_database, statement)
            gql_result = execute(gql_user, gql_database, statement)
            if neo_result[0] and gql_result[0]:
                neo_result = (True, canonical_value(neo_result[1]), None)
                gql_result = (True, canonical_value(gql_result[1]), None)
            if neo_result != gql_result:
                observed_mismatches.append(name)
                print(f"MISMATCH {name}: Neo4j={neo_result!r}; GrafQLite={gql_result!r}")
            else:
                print(f"PASS {name}: {neo_result!r}")

        visible = [("visible-a", None), ("visible-b", None)]
        compare("plural graph GRANT scopes node traversal and readable properties", visible)
        compare("plural graph selector does not authorize an unlisted node label", [], other=True)
        unsupported_current_user_query = "SHOW CURRENT USER YIELD user WITH user MATCH (n) RETURN n"
        neo_unsupported_current_user = execute(user_driver, neo_database, unsupported_current_user_query)
        gql_unsupported_current_user = execute(gql_user, gql_database, unsupported_current_user_query)
        expected_syntax = ("Neo.ClientError.Statement.SyntaxError", "42001")
        for engine, outcome in (("Neo4j", neo_unsupported_current_user), ("GrafQLite", gql_unsupported_current_user)):
            if outcome[0] or outcome[2] is None or outcome[2][:2] != expected_syntax:
                raise AssertionError(
                    f"{engine} SHOW CURRENT USER continuation syntax result: {outcome!r}; "
                    f"expected {expected_syntax!r}"
                )
        print("PASS SHOW CURRENT USER rejects WITH/MATCH after YIELD with SyntaxError/42001")
        compare_observed("unreadable projected property follows Neo4j behavior", f"MATCH (n:`{label}`) RETURN n.secret ORDER BY n.publicValue")
        compare_observed("unreadable predicate property follows Neo4j behavior", f"MATCH (n:`{label}`) WHERE n.secret = 'hidden-a' RETURN n.publicValue ORDER BY n.publicValue")

        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"REVOKE GRANT TRAVERSE ON GRAPHS `{data_database}`, `{other_graph}` NODES `{label}` FROM `{role}`")
            admin(driver, admin_database, f"REVOKE GRANT READ {{publicValue}} ON GRAPHS `{other_graph}`, `{data_database}` NODES `{label}` FROM `{role}`")
            admin(driver, admin_database, f"GRANT TRAVERSE ON GRAPH `{data_database}` NODES `{label}` TO `{role}`")
            admin(driver, admin_database, f"GRANT READ {{publicValue}} ON GRAPH `{data_database}` NODES `{label}` TO `{role}`")
        compare_observed("single-graph grants mask unreadable projected properties", f"MATCH (n:`{label}`) RETURN n.secret ORDER BY n.publicValue")
        compare_observed("single-graph grants mask unreadable predicate properties", f"MATCH (n:`{label}`) WHERE n.secret = 'hidden-a' RETURN n.publicValue ORDER BY n.publicValue")
        compare_observed("unreadable property alone follows Neo4j behavior", f"MATCH (n:`{label}`) RETURN n.secret")
        compare_observed("unreadable extended CASE comparator follows Neo4j behavior", f"MATCH (n:`{label}`) RETURN CASE n.publicValue WHEN < n.secret THEN 'less' ELSE 'more' END")
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"REVOKE GRANT READ {{publicValue}} ON GRAPH `{data_database}` NODES `{label}` FROM `{role}`")
        compare_observed("TRAVERSE without any READ grant masks all properties", f"MATCH (n:`{label}`) RETURN n.secret")
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"GRANT READ {{publicValue}} ON GRAPH `{data_database}` NODES `{label}` TO `{role}`")

        group_labels = [f"ParityPublic{token}", f"ParitySecret{token}", f"ParityDeepSecret{token}", f"ParityOther{token}"]
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, data_database, f"CREATE (:{group_labels[0]}), (:{group_labels[1]}), (:{group_labels[2]}), (:{group_labels[3]})")
            admin(driver, admin_database, f"GRANT TRAVERSE ON GRAPH `{data_database}` NODES `{group_labels[0]}` TO `{role}`")
            admin(driver, admin_database, f"GRANT TRAVERSE ON GRAPH `{data_database}` NODES `{group_labels[3]}` TO `{role}`")
        union = (
            f"{{ MATCH (p:`{group_labels[0]}`) RETURN p AS entity UNION ALL "
            f"{{ MATCH (s:`{group_labels[1]}`) RETURN s AS entity UNION ALL MATCH (d:`{group_labels[2]}`) RETURN d AS entity }} }} "
            f"UNION ALL MATCH (o:`{group_labels[3]}`) RETURN o AS entity"
        )
        compare_observed("grouped UNION with ungranted traversal branches follows Neo4j behavior", union)

        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"DENY READ {{publicValue}} ON GRAPHS `{data_database}` NODES `{label}` TO `{role}`")
        compare_observed("single-graph DENY masks readable properties", query)
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"REVOKE DENY READ {{publicValue}} ON GRAPHS `{data_database}` NODES `{label}` FROM `{role}`")
        compare_observed("REVOKE DENY restores graph property visibility", query)

        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"DENY TRAVERSE ON GRAPHS `{data_database}` NODES `{label}` TO `{role}`")
        compare_observed("single-graph TRAVERSE DENY filters rows under graph grants", query)
        for driver, admin_database, data_database in (
            (neo, "system", neo_database),
            (gql, gql_database, gql_database),
        ):
            admin(driver, admin_database, f"REVOKE DENY TRAVERSE ON GRAPHS `{data_database}` NODES `{label}` FROM `{role}`")
        compare_observed("REVOKE TRAVERSE DENY restores graph rows", query)
        if observed_mismatches:
            raise AssertionError(f"differential mismatches: {', '.join(observed_mismatches)}")
    except Exception as exc:
        failure = str(exc)
    finally:
        if user_driver is not None:
            user_driver.close()
        if gql_user is not None:
            gql_user.close()
        for driver, admin_database in ((gql, gql_database), (neo, "system")):
            for statement in (f"DROP USER `{user}` IF EXISTS", f"DROP ROLE `{role}` IF EXISTS"):
                try:
                    admin(driver, admin_database, statement)
                except Exception as exc:
                    cleanup_errors.append(f"{admin_database} {statement}: {exc}")
        if neo_created:
            try:
                admin(neo, "system", f"DROP DATABASE `{neo_database}` DESTROY DATA WAIT")
            except Exception as exc:
                cleanup_errors.append(f"Neo4j database cleanup: {exc}")
        neo.close()
        gql.close()
    if cleanup_errors:
        failure = f"{failure or ''}; cleanup failed: {'; '.join(cleanup_errors)}".strip("; ")
    if failure:
        print(f"PLURAL GRAPH PRIVILEGE PARITY: FAIL: {failure}", file=sys.stderr)
        return 1
    print("PLURAL GRAPH PRIVILEGE PARITY: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
