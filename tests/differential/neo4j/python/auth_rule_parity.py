#!/usr/bin/env python3
"""Compare auth-rule lifecycle and SHOW behavior over direct Bolt."""

from __future__ import annotations

import argparse
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase


def rows(driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None):
    with driver.session(database=database) as session:
        return [tuple(record.values()) for record in session.run(statement, parameters or {})]


def result(driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None):
    try:
        return True, rows(driver, database, statement, parameters), None
    except Exception as exc:
        return False, None, (getattr(exc, "code", None), str(exc))


def compare(neo: Any, gql: Any, neo_db: str, gql_db: str, name: str, query: str, params=None):
    expected = result(neo, neo_db, query, params)
    actual = result(gql, gql_db, query, params)
    if expected[0] != actual[0]:
        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
    if expected[0]:
        if expected[1] != actual[1]:
            raise AssertionError(f"{name}: Neo4j rows={expected[1]!r}; GrafQLite rows={actual[1]!r}")
    elif expected[2][0] != actual[2][0]:
        raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
    print(f"PASS {name}: {'success' if expected[0] else expected[2]}")
    return expected


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-user", default="neo4j")
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-user", default="neo4j")
    parser.add_argument("--gql-password", default="password")
    parser.add_argument("--neo4j-database", default="system")
    parser.add_argument("--gql-database", default="gql")
    args = parser.parse_args()

    neo = GraphDatabase.driver(args.neo4j, auth=(args.neo4j_user, args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=(args.gql_user, args.gql_password))
    suffix = uuid.uuid4().hex[:10]
    role = f"auth_parity_role_{suffix}"
    rule = f"auth_parity_rule_{suffix}"
    invalid_condition_rule = f"auth_parity_invalid_condition_{suffix}"
    renamed = f"auth_parity_renamed_{suffix}"
    guarded_role = f"auth_parity_guarded_role_{suffix}"
    guarded_user = f"auth_parity_guarded_user_{suffix}"
    guarded_rule = f"auth_parity_guarded_rule_{suffix}"
    guarded_renamed = f"auth_parity_guarded_renamed_{suffix}"
    guarded_password = f"Auth-{uuid.uuid4().hex}-A1!"
    neo_guard = gql_guard = None
    failure = None
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        for driver, database, data_database in (
            (neo, args.neo4j_database, args.neo4j_database),
            (gql, args.gql_database, args.gql_database),
        ):
            rows(driver, database, f"CREATE ROLE `{role}`")
            rows(driver, database, f"CREATE ROLE `{guarded_role}`")
            rows(driver, database,
                 f"CREATE USER `{guarded_user}` SET PASSWORD '{guarded_password}' CHANGE NOT REQUIRED")
            rows(driver, database,
                 f"GRANT ACCESS ON DATABASE `{data_database}` TO `{guarded_role}`")
            rows(driver, database, f"GRANT ROLE `{guarded_role}` TO `{guarded_user}`")

        neo_guard = GraphDatabase.driver(args.neo4j, auth=(guarded_user, guarded_password))
        gql_guard = GraphDatabase.driver(args.gql, auth=(guarded_user, guarded_password))
        neo_guard.verify_connectivity()
        gql_guard.verify_connectivity()

        invalid_create = compare(
            neo, gql, args.neo4j_database, args.gql_database,
            "CREATE AUTH RULE defers non-boolean condition evaluation",
            f"CREATE AUTH RULE `{invalid_condition_rule}` SET CONDITION NOT 1",
        )
        if not invalid_create[0]:
            raise AssertionError(
                "Neo4j-compatible CREATE AUTH RULE rejected a non-boolean expression: "
                f"{invalid_create[2]!r}"
            )

        def compare_guarded(name: str, statement: str, want_success: bool) -> None:
            expected = result(neo_guard, args.neo4j_database, statement)
            actual = result(gql_guard, args.gql_database, statement)
            if expected[0] != want_success or actual[0] != want_success:
                raise AssertionError(
                    f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                )
            if not want_success and expected[2][0] != actual[2][0]:
                raise AssertionError(f"{name}: Neo4j={expected[2]!r}; GrafQLite={actual[2]!r}")
            print(f"PASS {name}: {'success' if want_success else expected[2][0]}")

        compare_guarded(
            "CREATE AUTH RULE denied without CREATE AUTH RULE",
            f"CREATE AUTH RULE `{guarded_rule}` SET CONDITION true",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT CREATE AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "CREATE AUTH RULE allowed after CREATE AUTH RULE grant",
            f"CREATE AUTH RULE `{guarded_rule}` SET CONDITION true",
            True,
        )
        compare_guarded(
            "CREATE OR REPLACE AUTH RULE also requires DROP AUTH RULE",
            f"CREATE OR REPLACE AUTH RULE `{guarded_rule}` SET CONDITION false",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT DROP AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "CREATE OR REPLACE AUTH RULE allowed with both privileges",
            f"CREATE OR REPLACE AUTH RULE `{guarded_rule}` SET CONDITION false",
            True,
        )
        compare_guarded(
            "GRANT ROLE TO AUTH RULE denied without ASSIGN ROLE",
            f"GRANT ROLE reader TO AUTH RULE `{guarded_rule}`",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT ASSIGN ROLE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "GRANT ROLE TO AUTH RULE allowed after ASSIGN ROLE grant",
            f"GRANT ROLE reader TO AUTH RULE `{guarded_rule}`",
            True,
        )
        compare_guarded(
            "CREATE AUTH RULE IF NOT EXISTS leaves existing rule unchanged",
            f"CREATE AUTH RULE `{guarded_rule}` IF NOT EXISTS SET CONDITION false",
            True,
        )
        compare(
            neo, gql, args.neo4j_database, args.gql_database,
            "CREATE AUTH RULE IF NOT EXISTS preserves existing role assignments",
            "SHOW AUTH RULES YIELD name, condition, roles "
            "WHERE name = $name RETURN name, condition, roles",
            {"name": guarded_rule},
        )
        compare_guarded(
            "CREATE OR REPLACE AUTH RULE rejects IF NOT EXISTS",
            f"CREATE OR REPLACE AUTH RULE `{guarded_rule}` IF NOT EXISTS SET CONDITION false",
            False,
        )
        compare_guarded(
            "ALTER AUTH RULE denied without ALTER AUTH RULE",
            f"ALTER AUTH RULE `{guarded_rule}` SET ENABLED false",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT ALTER AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "ALTER AUTH RULE allowed after ALTER AUTH RULE grant",
            f"ALTER AUTH RULE `{guarded_rule}` SET ENABLED false",
            True,
        )
        compare_guarded(
            "SHOW AUTH RULES denied without SHOW AUTH RULE",
            f"SHOW AUTH RULES YIELD name WHERE name = '{guarded_rule}' RETURN name",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT SHOW AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "SHOW AUTH RULES allowed after SHOW AUTH RULE grant",
            f"SHOW AUTH RULES YIELD name WHERE name = '{guarded_rule}' RETURN name",
            True,
        )
        hidden_roles_query = (
            "SHOW AUTH RULES YIELD name, roles "
            "WHERE name = $name RETURN name, roles"
        )
        neo_hidden_roles = result(neo_guard, args.neo4j_database, hidden_roles_query,
                                  {"name": guarded_rule})
        gql_hidden_roles = result(gql_guard, args.gql_database, hidden_roles_query,
                                  {"name": guarded_rule})
        if neo_hidden_roles[0] is not True or gql_hidden_roles[0] is not True:
            raise AssertionError(
                "SHOW AUTH RULES role redaction query failed: "
                f"Neo4j={neo_hidden_roles!r}; GrafQLite={gql_hidden_roles!r}"
            )
        if neo_hidden_roles[1] != gql_hidden_roles[1] or neo_hidden_roles[1] != [(guarded_rule, None)]:
            raise AssertionError(
                "SHOW AUTH RULES exposed assigned roles without SHOW ROLE: "
                f"Neo4j={neo_hidden_roles[1]!r}; GrafQLite={gql_hidden_roles[1]!r}"
            )
        print("PASS SHOW AUTH RULES redacts roles without SHOW ROLE")
        compare_guarded(
            "RENAME AUTH RULE denied without RENAME AUTH RULE",
            f"RENAME AUTH RULE `{guarded_rule}` TO `{guarded_renamed}`",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT RENAME AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "RENAME AUTH RULE allowed after RENAME AUTH RULE grant",
            f"RENAME AUTH RULE `{guarded_rule}` TO `{guarded_renamed}`",
            True,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database,
                 f"REVOKE GRANT DROP AUTH RULE ON DBMS FROM `{guarded_role}`")
        compare_guarded(
            "DROP AUTH RULE denied without DROP AUTH RULE",
            f"DROP AUTH RULE `{guarded_renamed}`",
            False,
        )
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database, f"GRANT DROP AUTH RULE ON DBMS TO `{guarded_role}`")
        compare_guarded(
            "DROP AUTH RULE allowed after DROP AUTH RULE grant",
            f"DROP AUTH RULE `{guarded_renamed}`",
            True,
        )

        compare(neo, gql, args.neo4j_database, args.gql_database,
                "CREATE AUTH RULE with enabled condition",
                f"CREATE AUTH RULE `{rule}` SET CONDITION true SET ENABLED true")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW AUTH RULES row shape",
                "SHOW AUTH RULES YIELD name, condition, enabled, roles "
                "WHERE name = $name RETURN name, condition, enabled, roles",
                {"name": rule})
        invalid_alter = compare(
            neo, gql, args.neo4j_database, args.gql_database,
            "ALTER AUTH RULE defers non-boolean condition evaluation",
            f"ALTER AUTH RULE `{invalid_condition_rule}` SET CONDITION true AND 1",
        )
        if not invalid_alter[0]:
            raise AssertionError(
                "Neo4j-compatible ALTER AUTH RULE rejected a non-boolean expression: "
                f"{invalid_alter[2]!r}"
            )
        unchanged_condition = compare(
            neo, gql, args.neo4j_database, args.gql_database,
            "ALTER AUTH RULE stores its non-boolean expression for fail-closed evaluation",
            "SHOW AUTH RULES YIELD name, condition WHERE name = $name "
            "RETURN name, condition",
            {"name": invalid_condition_rule},
        )
        if unchanged_condition[1] != [(invalid_condition_rule, "true AND 1")]:
            raise AssertionError(
                "ALTER AUTH RULE did not preserve the submitted condition: "
                f"{unchanged_condition[1]!r}"
            )

        compare(neo, gql, args.neo4j_database, args.gql_database,
                "GRANT ROLE to AUTH RULE",
                f"GRANT ROLE `{role}` TO AUTH RULE `{rule}`")
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            rows(driver, database,
                 f"GRANT TRAVERSE ON GRAPH * NODES * TO `{role}`")
            rows(driver, database,
                 f"GRANT TRAVERSE ON GRAPH * RELATIONSHIPS * TO `{role}`")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW ROLE PRIVILEGES after grant",
                f"SHOW ROLE `{role}` PRIVILEGES YIELD access, action, resource, graph, "
                "segment, role RETURN access, action, resource, graph, segment, role")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW AUTH RULE PRIVILEGES row shape",
                f"SHOW AUTH RULE `{rule}` PRIVILEGES YIELD access, action, resource, graph, "
                "segment, role, immutable, authRule RETURN access, action, resource, graph, "
                "segment, role, immutable, authRule")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW AUTH RULE PRIVILEGES AS COMMANDS",
                f"SHOW AUTH RULE `{rule}` PRIVILEGES AS COMMANDS YIELD command, access, action, "
                "roles, authRules RETURN command, access, action, roles, authRules")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW AUTH RULE PRIVILEGES AS REVOKE COMMANDS",
                f"SHOW AUTH RULE `{rule}` PRIVILEGES AS REVOKE COMMANDS YIELD command, access, "
                "action, roles, authRules RETURN command, access, action, roles, authRules")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW AUTH RULES AS COMMANDS",
                "SHOW AUTH RULES AS COMMANDS YIELD command, roles "
                "WHERE command CONTAINS $name RETURN command, roles",
                {"name": rule})

        compare(neo, gql, args.neo4j_database, args.gql_database,
                "ALTER AUTH RULE condition and enabled state",
                f"ALTER AUTH RULE `{rule}` SET CONDITION false SET ENABLED false")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "RENAME AUTH RULE",
                f"RENAME AUTH RULE `{rule}` TO `{renamed}`")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "REVOKE ROLE from AUTH RULE",
                f"REVOKE ROLE `{role}` FROM AUTH RULE `{renamed}`")

        compare(neo, gql, args.neo4j_database, args.gql_database,
                "CREATE OR REPLACE AUTH RULE clears prior role assignments",
                f"CREATE OR REPLACE AUTH RULE `{renamed}` SET CONDITION true")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "SHOW replaced AUTH RULE has no assigned roles",
                "SHOW AUTH RULES YIELD name, condition, enabled, roles "
                "WHERE name = $name RETURN name, condition, enabled, roles",
                {"name": renamed})
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "ALTER AUTH RULE IF EXISTS is a no-op for a missing rule",
                "ALTER AUTH RULE `missing_auth_rule_" + suffix +
                "` IF EXISTS SET ENABLED false")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "DROP AUTH RULE IF EXISTS removes renamed rule",
                f"DROP AUTH RULE `{renamed}` IF EXISTS")
        compare(neo, gql, args.neo4j_database, args.gql_database,
                "DROP AUTH RULE IF EXISTS accepts missing rule",
                f"DROP AUTH RULE `{renamed}` IF EXISTS")
    except Exception as exc:
        failure = str(exc)
    finally:
        if neo_guard is not None:
            neo_guard.close()
        if gql_guard is not None:
            gql_guard.close()
        for driver, database in (
            (neo, args.neo4j_database),
            (gql, args.gql_database),
        ):
            try:
                rows(driver, database, f"DROP AUTH RULE `{rule}` IF EXISTS")
                rows(driver, database, f"DROP AUTH RULE `{invalid_condition_rule}` IF EXISTS")
                rows(driver, database, f"DROP AUTH RULE `{renamed}` IF EXISTS")
                rows(driver, database, f"DROP AUTH RULE `{guarded_rule}` IF EXISTS")
                rows(driver, database, f"DROP AUTH RULE `{guarded_renamed}` IF EXISTS")
                rows(driver, database, f"DROP USER `{guarded_user}` IF EXISTS")
                rows(driver, database, f"DROP ROLE `{role}` IF EXISTS")
                rows(driver, database, f"DROP ROLE `{guarded_role}` IF EXISTS")
            except Exception as exc:
                failure = f"{failure}; cleanup failed: {exc}" if failure else f"cleanup failed: {exc}"
        neo.close()
        gql.close()
    if failure:
        print(f"AUTH RULE PARITY: FAIL: {failure}", file=sys.stderr)
        return 1
    print("AUTH RULE PARITY: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
