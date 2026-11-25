#!/usr/bin/env python3
"""Compare transactional-subquery REPORT STATUS with RETRY over Bolt."""

from __future__ import annotations

import argparse
import sys
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from typing import Any

from neo4j import GraphDatabase


def rows(driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None):
    with driver.session(database=database) as session:
        return [tuple(record.values()) for record in session.run(statement, parameters or {})]


def create_database(driver: Any, database: str) -> None:
    rows(driver, "system", f"CREATE DATABASE `{database}` WAIT")


def drop_database(driver: Any, database: str) -> None:
    rows(driver, "system", f"DROP DATABASE `{database}` DESTROY DATA WAIT")


def query_async(driver: Any, database: str, statement: str, parameters: dict[str, Any]):
    def execute():
        return rows(driver, database, statement, parameters)

    return ThreadPoolExecutor(max_workers=1), execute


def retries_after_lock_timeout(driver: Any, database: str, suffix: str, engine: str) -> list[tuple[float, float]]:
    setting = "db.lock.acquisition.timeout"
    config_database = "system" if engine == "Neo4j" else database
    previous = rows(
        driver,
        config_database,
        "CALL dbms.listConfig($name) YIELD value RETURN value",
        {"name": setting},
    )[0][0]
    holder_session = None
    holder = None
    try:
        rows(
            driver,
            config_database,
            "CALL dbms.setConfigValue($name, $value)",
            {"name": setting, "value": "100ms"},
        )
        label = f"RetryLock{suffix}"
        rows(driver, database, f"CREATE (n:`{label}` {{id: 1, value: 0}})")

        def hold_write_lock(value: int):
            nonlocal holder_session, holder
            holder_session = driver.session(database=database)
            holder = holder_session.begin_transaction()
            holder.run(f"MATCH (n:`{label}` {{id: 1}}) SET n.value = $value", value=value).consume()

        def release_write_lock() -> None:
            nonlocal holder_session, holder
            if holder is not None:
                holder.commit()
                holder = None
            if holder_session is not None:
                holder_session.close()
                holder_session = None

        def in_background(statement: str):
            pool, execute = query_async(driver, database, statement, {})
            return pool, pool.submit(execute)

        hold_write_lock(40)
        continue_query = (
            f"UNWIND [1] AS x CALL (x) {{ MATCH (n:`{label}` {{id: 1}}) "
            "SET n.value = n.value + x RETURN n.value AS result } "
            "IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status "
            "RETURN x, result, status.started, status.committed, status.errorMessage"
        )
        pool, future = in_background(continue_query)
        try:
            failed_rows = future.result(timeout=5)
        finally:
            pool.shutdown(wait=True)
        if (
            len(failed_rows) != 1
            or failed_rows[0][0:4] != (1, None, True, False)
            or "configured timeout" not in str(failed_rows[0][4]).lower()
        ):
            raise AssertionError(f"lock-timeout control did not report the expected transient batch failure: {failed_rows!r}")
        release_write_lock()

        hold_write_lock(80)
        retry_query = (
            f"UNWIND [1] AS x CALL (x) {{ MATCH (n:`{label}` {{id: 1}}) "
            "SET n.value = n.value + x RETURN n.value AS result } "
            "IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS "
            "REPORT STATUS AS status RETURN result, status.started, "
            "status.committed, status.errorMessage"
        )
        pool, future = in_background(retry_query)
        try:
            time.sleep(0.35)
            if future.done():
                raise AssertionError("ON ERROR RETRY completed before the held lock was released")
            release_write_lock()
            retry_rows = future.result(timeout=5)
        finally:
            release_write_lock()
            pool.shutdown(wait=True)
        if retry_rows != [(81, True, True, None)]:
            raise AssertionError(f"transient retry plus REPORT STATUS rows = {retry_rows!r}")
        print(f"PASS {engine} transient lock timeout is retried and reported as committed")

        hold_write_lock(90)
        exhausted_query = (
            f"UNWIND [1] AS x CALL (x) {{ MATCH (n:`{label}` {{id: 1}}) "
            "SET n.value = n.value + x RETURN n.value AS result } "
            "IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS "
            "THEN CONTINUE REPORT STATUS AS status RETURN x, result, "
            "status.started, status.committed, status.errorMessage"
        )
        pool, future = in_background(exhausted_query)
        exhausted_started = time.monotonic()
        try:
            exhausted_rows = future.result(timeout=5)
            exhausted_elapsed = time.monotonic() - exhausted_started
        finally:
            release_write_lock()
            pool.shutdown(wait=True)
        if (
            len(exhausted_rows) != 1
            or exhausted_rows[0][0:4] != (1, None, True, False)
            or "configured timeout" not in str(exhausted_rows[0][4]).lower()
        ):
            raise AssertionError(
                f"exhausted transient retry did not report the failed batch: {exhausted_rows!r}"
            )
        if not 0.15 <= exhausted_elapsed <= 1.5:
            raise AssertionError(
                f"zero-window retry elapsed {exhausted_elapsed:.3f}s; expected the initial 100ms lock timeout "
                "and Neo4j's guaranteed single retry, within scheduling tolerance"
            )
        print(
            f"PASS {engine} zero-window retry reports the exhausted batch after {exhausted_elapsed:.3f}s "
            "(initial attempt plus one retry)"
        )

        timed_exhaustions: list[tuple[float, float]] = []
        for retry_window in (0.25, 0.65, 1.25):
            hold_write_lock(110 + round(retry_window * 1000))
            timed_query = (
                f"UNWIND [1] AS x CALL (x) {{ MATCH (n:`{label}` {{id: 1}}) "
                "SET n.value = n.value + x RETURN n.value AS result } "
                f"IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR {retry_window} SECONDS "
                "THEN CONTINUE REPORT STATUS AS status RETURN x, result, "
                "status.started, status.committed, status.errorMessage"
            )
            pool, future = in_background(timed_query)
            timed_started = time.monotonic()
            try:
                timed_rows = future.result(timeout=5)
                timed_elapsed = time.monotonic() - timed_started
            finally:
                release_write_lock()
                pool.shutdown(wait=True)
            if (
                len(timed_rows) != 1
                or timed_rows[0][0:4] != (1, None, True, False)
                or "configured timeout" not in str(timed_rows[0][4]).lower()
            ):
                raise AssertionError(f"timed retry exhaustion returned unexpected rows: {timed_rows!r}")
            timed_exhaustions.append((retry_window, timed_elapsed))
            print(f"PASS {engine} {retry_window:.2f}s retry window exhausted after {timed_elapsed:.3f}s")

        hold_write_lock(100)
        concurrent_query = (
            f"UNWIND [1, 2] AS x CALL (x) {{ MATCH (n:`{label}` {{id: 1}}) "
            "SET n.value = n.value + x } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW "
            "ON ERROR RETRY FOR 2 SECONDS REPORT STATUS AS status "
            "RETURN x, status.started, status.committed, status.errorMessage ORDER BY x"
        )
        pool, future = in_background(concurrent_query)
        try:
            time.sleep(0.35)
            if future.done():
                raise AssertionError("concurrent ON ERROR RETRY completed before the held lock was released")
            release_write_lock()
            concurrent_rows = future.result(timeout=5)
        finally:
            release_write_lock()
            pool.shutdown(wait=True)
        expected_status = [(1, True, True, None), (2, True, True, None)]
        if concurrent_rows != expected_status:
            raise AssertionError(
                f"concurrent lock retry REPORT STATUS rows = {concurrent_rows!r}, want {expected_status!r}"
            )
        final_value = rows(driver, database, f"MATCH (n:`{label}` {{id: 1}}) RETURN n.value")[0][0]
        if final_value != 103:
            raise AssertionError(f"concurrent lock retry lost a write: final value={final_value!r}, want 103")
        print(f"PASS {engine} concurrent transactional batches retry after lock release without lost updates")
        return timed_exhaustions
    finally:
        if holder is not None:
            holder.rollback()
        if holder_session is not None:
            holder_session.close()
        rows(
            driver,
            config_database,
            "CALL dbms.setConfigValue($name, $value)",
            {"name": setting, "value": previous},
        )


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-password", default="password")
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument(
        "--gql-database",
        default=None,
        help="optional GrafQLite database name; omit for a standalone single-file endpoint's default database",
    )
    parser.add_argument(
        "--reuse-databases",
        action="store_true",
        help="use the supplied databases without CREATE/DROP DATABASE (GrafQLite can be a standalone .gqlite file)",
    )
    args = parser.parse_args()
    neo = GraphDatabase.driver(args.neo4j, auth=("neo4j", args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=("neo4j", args.gql_password))
    database = f"retry-report-{uuid.uuid4().hex[:10]}"
    if args.reuse_databases:
        neo_database, gql_database = args.neo4j_database, args.gql_database
    else:
        neo_database = gql_database = database
    created: list[tuple[Any, str]] = []
    fixtures: list[tuple[Any, str, str]] = []
    constraints: list[tuple[Any, str, str]] = []
    failure = None
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        if not args.reuse_databases:
            for driver in (neo, gql):
                create_database(driver, database)
                created.append((driver, database))
        run_id = uuid.uuid4().hex[:10]
        status_label = f"RetryStatusReport{run_id}"
        fixtures.extend(((neo, neo_database, status_label), (gql, gql_database, status_label)))
        statement = (
            f"UNWIND [1, 2] AS x CALL (x) {{ CREATE (:{status_label} {{value: x, runId: $runId}}) "
            "RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS "
            "REPORT STATUS AS status RETURN x, out, status.started, "
            "status.committed, status.errorMessage ORDER BY x"
        )
        parameters = {"runId": run_id}
        neo_rows = rows(neo, neo_database, statement, parameters)
        gql_rows = rows(gql, gql_database, statement, parameters)
        expected = [(1, 1, True, True, None), (2, 2, True, True, None)]
        if neo_rows != expected or gql_rows != expected:
            raise AssertionError(f"RETRY REPORT STATUS rows differ: Neo4j={neo_rows!r}; GrafQLite={gql_rows!r}")
        print("PASS successful RETRY REPORT STATUS result over Bolt on both engines")

        break_label = f"RetryBreakStatus{run_id}"
        fixtures.extend(((neo, neo_database, break_label), (gql, gql_database, break_label)))
        break_query = (
            f"UNWIND [1, 0, 2] AS x CALL (x) {{ CREATE (n:`{break_label}` "
            "{value: x}) RETURN 1 / x AS result } IN 1 CONCURRENT TRANSACTIONS OF 1 ROW "
            "ON ERROR BREAK REPORT STATUS AS status RETURN x, result, "
            "status.started, status.committed, status.errorMessage ORDER BY x"
        )

        def break_summary(driver: Any, database_name: str) -> tuple[int, int, int, int]:
            outcome_rows = rows(driver, database_name, break_query)
            if len(outcome_rows) != 3 or [row[0] for row in outcome_rows] != [0, 1, 2]:
                raise AssertionError(f"concurrent BREAK must report every input in order: {outcome_rows!r}")
            started = committed = failed = unstarted = 0
            for value, result, was_started, was_committed, error_message in outcome_rows:
                if was_started:
                    started += 1
                    if was_committed:
                        committed += 1
                        if result is None or error_message is not None:
                            raise AssertionError(f"committed concurrent BREAK row has inconsistent status: {(value, result, was_started, was_committed, error_message)!r}")
                    elif error_message is not None:
                        failed += 1
                        if result is not None:
                            raise AssertionError(f"failed concurrent BREAK row leaked a result: {(value, result, was_started, was_committed, error_message)!r}")
                    else:
                        raise AssertionError(f"started uncommitted concurrent BREAK row lacks an error: {(value, result, was_started, was_committed, error_message)!r}")
                else:
                    unstarted += 1
                    if was_committed or result is not None or error_message is not None:
                        raise AssertionError(f"unstarted concurrent BREAK row has execution data: {(value, result, was_started, was_committed, error_message)!r}")
            failed_rows = [row for row in outcome_rows if row[0] == 0]
            if len(failed_rows) != 1 or not failed_rows[0][2] or failed_rows[0][3] or not failed_rows[0][4]:
                raise AssertionError(f"the failing batch was not reported as started and failed: {outcome_rows!r}")
            if not committed or not failed or not unstarted:
                raise AssertionError(f"concurrent BREAK did not preserve a committed batch and stop later work: {outcome_rows!r}")
            persisted = rows(driver, database_name, f"MATCH (n:`{break_label}`) RETURN count(n)")[0][0]
            if persisted != committed:
                raise AssertionError(f"concurrent BREAK status says {committed} commits but persisted {persisted} nodes")
            return started, committed, failed, unstarted

        neo_break = break_summary(neo, neo_database)
        gql_break = break_summary(gql, gql_database)
        if neo_break != gql_break:
            raise AssertionError(f"concurrent BREAK status distribution differs: Neo4j={neo_break!r}; GrafQLite={gql_break!r}")
        print(f"PASS concurrent ON ERROR BREAK reports and persists the same batch distribution: {neo_break!r}")

        unique_label = f"RetryUniqueBatch{run_id}"
        unique_constraint = f"retry_unique_batch_{run_id}"
        fixtures.extend(((neo, neo_database, unique_label), (gql, gql_database, unique_label)))
        constraints.extend(((neo, neo_database, unique_constraint), (gql, gql_database, unique_constraint)))
        for driver, database_name in ((neo, neo_database), (gql, gql_database)):
            rows(driver, database_name, f"CREATE CONSTRAINT `{unique_constraint}` FOR (n:`{unique_label}`) REQUIRE n.value IS UNIQUE")
        concurrent_failure_query = (
            f"UNWIND [1, 1, 2] AS x CALL (x) {{ CREATE (n:`{unique_label}` "
            "{value: x}) RETURN x AS result } IN 3 CONCURRENT TRANSACTIONS OF 1 ROW "
            "ON ERROR CONTINUE REPORT STATUS AS status RETURN x, result, "
            "status.started, status.committed, status.errorMessage ORDER BY x, status.committed"
        )

        def conflict_summary(driver: Any, database_name: str) -> tuple[tuple[Any, ...], ...]:
            outcome_rows = rows(driver, database_name, concurrent_failure_query)
            if len(outcome_rows) != 3:
                raise AssertionError(f"concurrent uniqueness conflict returned {len(outcome_rows)} status rows: {outcome_rows!r}")
            committed = failed = 0
            outcomes = []
            for value, result, was_started, was_committed, error_message in outcome_rows:
                if not was_started:
                    raise AssertionError(f"ON ERROR CONTINUE unexpectedly left a batch unstarted: {(value, result, was_started, was_committed, error_message)!r}")
                if was_committed:
                    committed += 1
                    if result != value or error_message is not None:
                        raise AssertionError(f"committed uniqueness batch has inconsistent status: {(value, result, was_started, was_committed, error_message)!r}")
                else:
                    failed += 1
                    if not error_message:
                        raise AssertionError(f"failed uniqueness batch omitted its error: {(value, result, was_started, was_committed, error_message)!r}")
                outcomes.append((value, was_started, was_committed, result is None, error_message is not None))
            persisted = rows(driver, database_name, f"MATCH (n:`{unique_label}`) RETURN count(n)")[0][0]
            if (committed, failed, persisted) != (2, 1, 2):
                raise AssertionError(f"concurrent uniqueness outcomes are not atomic: committed={committed}, failed={failed}, persisted={persisted}; rows={outcome_rows!r}")
            return tuple(sorted(outcomes)) + (("persisted", persisted),)

        neo_conflicts = conflict_summary(neo, neo_database)
        gql_conflicts = conflict_summary(gql, gql_database)
        if neo_conflicts != gql_conflicts:
            raise AssertionError(f"concurrent commit-conflict outcomes differ: Neo4j={neo_conflicts!r}; GrafQLite={gql_conflicts!r}")
        print(f"PASS concurrent constraint-conflict batch rollback and REPORT STATUS: {neo_conflicts!r}")

        atomic_label = f"RetryAtomicBatch{run_id}"
        atomic_constraint = f"retry_atomic_batch_{run_id}"
        fixtures.extend(((neo, neo_database, atomic_label), (gql, gql_database, atomic_label)))
        constraints.extend(((neo, neo_database, atomic_constraint), (gql, gql_database, atomic_constraint)))
        for driver, database_name in ((neo, neo_database), (gql, gql_database)):
            rows(driver, database_name, f"CREATE CONSTRAINT `{atomic_constraint}` FOR (n:`{atomic_label}`) REQUIRE n.value IS UNIQUE")
        batched_failure_query = (
            f"UNWIND [1, 2, 3, 4] AS x CALL (x) {{ CREATE (n:`{atomic_label}` "
            "{value: CASE WHEN x = 2 THEN 1 ELSE x END}) RETURN n.value AS result } "
            "IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status "
            "RETURN x, result, status.started, status.committed, status.errorMessage ORDER BY x"
        )

        def batched_atomicity_summary(driver: Any, database_name: str) -> tuple[Any, ...]:
            outcome_rows = rows(driver, database_name, batched_failure_query)
            if len(outcome_rows) != 4:
                raise AssertionError(f"two-row transactional batches returned {len(outcome_rows)} status rows: {outcome_rows!r}")
            normalized = []
            for value, result, was_started, was_committed, error_message in outcome_rows:
                if value in (1, 2):
                    # RETURN values can be emitted from a transaction that later
                    # rolls back; status and persisted state are the atomicity
                    # contract, not a null result for the failed input rows.
                    if not was_started or was_committed or not error_message:
                        raise AssertionError(f"failed two-row batch has inconsistent status: {(value, result, was_started, was_committed, error_message)!r}")
                elif not was_started or not was_committed or result != value or error_message is not None:
                    raise AssertionError(f"successful two-row batch has inconsistent status: {(value, result, was_started, was_committed, error_message)!r}")
                normalized.append((value, result, was_started, was_committed, error_message is not None))
            persisted = rows(driver, database_name, f"MATCH (n:`{atomic_label}`) RETURN n.value ORDER BY n.value")
            if persisted != [(3,), (4,)]:
                raise AssertionError(f"failed batch leaked a partial write or successful batch was lost: {persisted!r}")
            return tuple(normalized), tuple(persisted)

        neo_atomic = batched_atomicity_summary(neo, neo_database)
        gql_atomic = batched_atomicity_summary(gql, gql_database)
        if neo_atomic != gql_atomic:
            raise AssertionError(f"two-row batch rollback/status differs: Neo4j={neo_atomic!r}; GrafQLite={gql_atomic!r}")
        print(f"PASS two-row transaction batch rolls back partial writes atomically: {neo_atomic!r}")

        nested_label = f"RetryNestedAuto{run_id}"
        nested_constraint = f"retry_nested_auto_{run_id}"
        fixtures.extend(((neo, neo_database, nested_label), (gql, gql_database, nested_label)))
        constraints.extend(((neo, neo_database, nested_constraint), (gql, gql_database, nested_constraint)))
        for driver, database_name in ((neo, neo_database), (gql, gql_database)):
            rows(driver, database_name, f"CREATE CONSTRAINT `{nested_constraint}` FOR (n:`{nested_label}`) REQUIRE n.key IS UNIQUE")
        nested_auto_query = (
            f"CYPHER 25 UNWIND ['a', 'b', 'a', 'c', 'b'] AS item "
            f"CALL (item) {{ CALL (item) {{ MERGE (n:`{nested_label}` {{key: item}}) "
            "ON CREATE SET n.count = 0 SET n.count = n.count + 1 } } "
            "IN 2 CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item ORDER BY item"
        )
        neo_nested_rows = rows(neo, neo_database, nested_auto_query)
        gql_nested_rows = rows(gql, gql_database, nested_auto_query)
        nested_state_query = f"MATCH (n:`{nested_label}`) RETURN n.key, n.count ORDER BY n.key"
        neo_nested_state = rows(neo, neo_database, nested_state_query)
        gql_nested_state = rows(gql, gql_database, nested_state_query)
        expected_nested_state = [("a", 2), ("b", 2), ("c", 1)]
        if neo_nested_rows != gql_nested_rows or len(neo_nested_rows) != 5:
            raise AssertionError(f"nested AUTO rows differ: Neo4j={neo_nested_rows!r}; GrafQLite={gql_nested_rows!r}")
        if neo_nested_state != expected_nested_state or gql_nested_state != neo_nested_state:
            raise AssertionError(f"nested AUTO persisted counts differ: expected={expected_nested_state!r}; Neo4j={neo_nested_state!r}; GrafQLite={gql_nested_state!r}")
        print("PASS nested CALL DISJOINT BY AUTO serializes repeated unique keys and persists all increments")

        huge_retry_window = (
            "UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS "
            "ON ERROR RETRY FOR 1e100 SECONDS RETURN out"
        )
        neo_huge_rows = rows(neo, neo_database, huge_retry_window)
        gql_huge_rows = rows(gql, gql_database, huge_retry_window)
        if neo_huge_rows != [(1,)] or gql_huge_rows != neo_huge_rows:
            raise AssertionError(
                f"large finite retry-window results differ: Neo4j={neo_huge_rows!r}; GrafQLite={gql_huge_rows!r}"
            )
        print("PASS finite retry duration above Go time.Duration range")
        neo_suffix, gql_suffix = uuid.uuid4().hex[:8], uuid.uuid4().hex[:8]
        fixtures.extend(((neo, neo_database, f"RetryLock{neo_suffix}"), (gql, gql_database, f"RetryLock{gql_suffix}")))
        neo_retry_timings = retries_after_lock_timeout(neo, neo_database, neo_suffix, "Neo4j")
        gql_retry_timings = retries_after_lock_timeout(gql, gql_database, gql_suffix, "GrafQLite")
        for (neo_window, neo_elapsed), (gql_window, gql_elapsed) in zip(neo_retry_timings, gql_retry_timings):
            delta = abs(neo_elapsed - gql_elapsed)
            if neo_window != gql_window or delta > 0.25:
                raise AssertionError(
                    f"{neo_window:.2f}s retry-window exhaustion timing differs by {delta:.3f}s "
                    f"(Neo4j={neo_elapsed:.3f}s, GrafQLite={gql_elapsed:.3f}s); allowed scheduling tolerance is 250ms"
                )
            print(f"PASS {neo_window:.2f}s retry-window timing within tolerance (delta={delta:.3f}s)")
    except Exception as exc:
        failure = str(exc)
    finally:
        for driver, fixture_database, constraint in reversed(constraints):
            try:
                rows(driver, fixture_database, f"DROP CONSTRAINT `{constraint}` IF EXISTS")
            except Exception as exc:
                failure = f"{failure}; constraint cleanup failed: {exc}" if failure else f"constraint cleanup failed: {exc}"
        for driver, fixture_database, label in reversed(fixtures):
            try:
                rows(driver, fixture_database, f"MATCH (n:`{label}`) DETACH DELETE n")
            except Exception as exc:
                failure = f"{failure}; fixture cleanup failed: {exc}" if failure else f"fixture cleanup failed: {exc}"
        for driver, created_database in reversed(created):
            try:
                drop_database(driver, created_database)
            except Exception as exc:
                failure = f"{failure}; database cleanup failed: {exc}" if failure else f"database cleanup failed: {exc}"
        neo.close()
        gql.close()
    if failure:
        print(f"TRANSACTION RETRY REPORT STATUS PARITY: FAIL: {failure}", file=sys.stderr)
        return 1
    print("TRANSACTION RETRY REPORT STATUS PARITY: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
