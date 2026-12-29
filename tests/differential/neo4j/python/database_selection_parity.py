#!/usr/bin/env python3
"""Check Bolt database selection and unknown-database error parity."""

from __future__ import annotations

import argparse
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase

from differential_parity import language_prefix, server_info


def run_value(driver: Any, database: str) -> int:
    with driver.session(database=database) as session:
        record = session.run("RETURN 1 AS value").single()
        return int(record["value"])


def nested_use_contract(driver: Any, session_database: str, run_id: str,
                        language: str, target: str) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Check local nested routing and transactional batches on the selected graph.

    target is the graph reference after USE: a quoted name or `$database`.
    """
    with driver.session(database=session_database) as session:
        try:
            nested = [dict(record) for record in session.run(
                f"{language}CALL {{ USE {target} RETURN 7 AS value }} RETURN value",
                database=session_database,
            )]
            batches = [dict(record) for record in session.run(
                f"{language}UNWIND [1, 2, 3] AS value "
                f"CALL {{ USE {target} "
                "CREATE (:NestedUseSelectionParity {runId: $runId, value: 1}) "
                "RETURN 7 AS written } "
                "IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status "
                "RETURN written, status.committed AS committed ORDER BY written",
                database=session_database,
                runId=run_id,
            )]
            return nested, batches
        finally:
            session.run(
                "MATCH (n:NestedUseSelectionParity {runId: $runId}) DETACH DELETE n",
                runId=run_id,
            ).consume()


def name_case_contract(driver: Any, database: str) -> list[str]:
    """The case of a database name must not matter, in the session or in USE."""
    names = []
    for selected, prefix in ((database.upper(), ""), (database, f"USE {database.upper()} ")):
        with driver.session(database=selected) as session:
            result = session.run(prefix + "CALL db.info() YIELD name RETURN name")
            names.append(result.single()["name"])
            names.append(result.consume().database)
    return names


def error_code(driver: Any, database: str) -> str | None:
    try:
        with driver.session(database=database) as session:
            session.run("RETURN 1").consume()
    except Exception as exc:
        return getattr(exc, "code", None)
    return None


def transaction_contract(driver: Any, database: str) -> tuple[list[str], dict[str, Any]]:
    """Check the stable SHOW TRANSACTIONS shape without comparing volatile IDs."""
    expected = ["database", "username", "currentQuery", "status", "elapsedTime"]
    with driver.session(database=database) as session:
        result = session.run(
            "SHOW TRANSACTIONS YIELD database, username, currentQuery, status, elapsedTime "
            "RETURN database, username, currentQuery, status, elapsedTime"
        )
        keys = list(result.keys())
        row = result.single()
        return keys, (dict(row) if row is not None else {})


def transaction_registry_contract(driver: Any, database: str) -> tuple[list[str], int]:
    """Keep two Bolt sessions open and verify both appear in the catalog."""
    with driver.session(database=database) as observer, driver.session(database=database) as peer:
        peer_tx = peer.begin_transaction()
        try:
            peer_tx.run("RETURN 1").consume()
            result = observer.run(
                "SHOW TRANSACTIONS YIELD connectionId, currentQuery, status "
                "RETURN connectionId, currentQuery, status ORDER BY connectionId"
            )
            return list(result.keys()), len(list(result))
        finally:
            peer_tx.rollback()


def transaction_termination_contract(driver: Any, database: str) -> tuple[str, str]:
    """Terminate a peer explicit transaction and verify commit is rejected."""
    with driver.session(database=database) as observer, driver.session(database=database) as peer:
        peer_tx = peer.begin_transaction()
        try:
            peer_tx.run("CREATE (:TerminateParity {value: 1})").consume()
            rows = list(observer.run(
                "SHOW TRANSACTIONS YIELD transactionId, currentQuery "
                "RETURN transactionId, currentQuery"
            ))
            candidate = next(
                (row["transactionId"] for row in rows
                 if "SHOW TRANSACTIONS" not in (row.get("currentQuery") or "")),
                None,
            )
            if candidate is None:
                raise AssertionError(f"peer transaction not visible: {rows!r}")
            terminated = observer.run(
                "TERMINATE TRANSACTION $transaction_id",
                transaction_id=candidate,
            ).single()
            message = str(terminated["message"])
            try:
                peer_tx.commit()
            except Exception as exc:
                code = getattr(exc, "code", None) or type(exc).__name__
            else:
                raise AssertionError("terminated transaction committed successfully")
            return message, code
        finally:
            try:
                peer_tx.rollback()
            except Exception:
                pass


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument("--gql-database", default="gql")
    parser.add_argument("--unknown-database", default="interop_missing")
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    try:
        if run_value(neo, args.neo4j_database) != 1 or run_value(gql, args.gql_database) != 1:
            print("FAIL explicit database selection did not return 1")
            return 1
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            names = name_case_contract(driver, database)
            if names != [database] * 4:
                print(f"FAIL database name case for {database}: {names!r}")
                return 1
        run_id = f"nested-use-{uuid.uuid4()}"
        neo_version, _ = server_info(neo)
        language = language_prefix(neo_version, 5)
        neo_nested_use = nested_use_contract(neo, args.neo4j_database, run_id, language, f"`{args.neo4j_database}`")
        gql_nested_use = nested_use_contract(gql, args.gql_database, run_id, language, f"`{args.gql_database}`")
        if neo_nested_use != gql_nested_use or neo_nested_use[0] != [{"value": 7}]:
            print(f"FAIL nested USE routing: neo4j={neo_nested_use!r} gql={gql_nested_use!r}")
            return 1
        expected_batches = [
            {"written": 7, "committed": True},
            {"written": 7, "committed": True},
            {"written": 7, "committed": True},
        ]
        if neo_nested_use[1] != expected_batches:
            print(f"FAIL nested transactional USE batches: neo4j={neo_nested_use[1]!r} gql={gql_nested_use[1]!r}")
            return 1
        # `USE $database` is a syntax error on every Neo4j 5.x server. GrafQLite
        # accepts it as an extension, which must route like the literal name.
        gql_parameter_use = nested_use_contract(gql, args.gql_database, run_id, language, "$database")
        if neo_version >= (2025, 0):
            neo_parameter_use = nested_use_contract(neo, args.neo4j_database, run_id, language, "$database")
        else:
            print("NOT APPLICABLE: Neo4j 5.x rejects USE $database; checking GrafQLite against its literal form only")
            neo_parameter_use = neo_nested_use
        if gql_parameter_use != neo_parameter_use:
            print(f"FAIL parameterized nested USE routing: neo4j={neo_parameter_use!r} gql={gql_parameter_use!r}")
            return 1
        neo_tx_keys, neo_tx = transaction_contract(neo, args.neo4j_database)
        gql_tx_keys, gql_tx = transaction_contract(gql, args.gql_database)
        if neo_tx_keys != gql_tx_keys or neo_tx_keys != ["database", "username", "currentQuery", "status", "elapsedTime"]:
            print(f"FAIL SHOW TRANSACTIONS columns: neo4j={neo_tx_keys!r} gql={gql_tx_keys!r}")
            return 1
        if (not neo_tx or not gql_tx or neo_tx.get("status") != "Running" or gql_tx.get("status") != "Running"
                or not hasattr(neo_tx.get("elapsedTime"), "seconds")
                or not hasattr(gql_tx.get("elapsedTime"), "seconds")):
            print(f"FAIL SHOW TRANSACTIONS current row: neo4j={neo_tx!r} gql={gql_tx!r}")
            return 1
        neo_registry_keys, neo_registry_count = transaction_registry_contract(neo, args.neo4j_database)
        gql_registry_keys, gql_registry_count = transaction_registry_contract(gql, args.gql_database)
        expected_registry_keys = ["connectionId", "currentQuery", "status"]
        if neo_registry_keys != expected_registry_keys or gql_registry_keys != expected_registry_keys:
            print(f"FAIL SHOW TRANSACTIONS registry columns: neo4j={neo_registry_keys!r} gql={gql_registry_keys!r}")
            return 1
        if neo_registry_count < 2 or gql_registry_count < 2:
            print(f"FAIL SHOW TRANSACTIONS registry count: neo4j={neo_registry_count} gql={gql_registry_count}")
            return 1
        neo_termination = transaction_termination_contract(neo, args.neo4j_database)
        gql_termination = transaction_termination_contract(gql, args.gql_database)
        if neo_termination != gql_termination or neo_termination[0] != "Transaction terminated.":
            print(f"FAIL transaction termination: neo4j={neo_termination!r} gql={gql_termination!r}")
            return 1
        neo_code = error_code(neo, args.unknown_database)
        gql_code = error_code(gql, args.unknown_database)
        expected = "Neo.ClientError.Database.DatabaseNotFound"
        if neo_code != expected or gql_code != expected:
            print(f"FAIL unknown database codes: neo4j={neo_code!r} gql={gql_code!r}")
            return 1
        print("DATABASE SELECTION PARITY: PASS")
        return 0
    finally:
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
