#!/usr/bin/env python3
"""Compare concurrent uniqueness enforcement over Bolt on Neo4j and gql."""

from __future__ import annotations

import argparse
import sys
from concurrent.futures import ThreadPoolExecutor
from threading import Barrier
from typing import Any

from neo4j import GraphDatabase


LABEL = "InteropConcurrent"
CONSTRAINT = "interop_concurrent_email"
WORKERS = 8


def prepare(driver: Any) -> None:
    with driver.session() as session:
        session.run(f"DROP CONSTRAINT {CONSTRAINT} IF EXISTS").consume()
        session.run(f"MATCH (n:{LABEL}) DETACH DELETE n").consume()
        session.run(
            f"CREATE CONSTRAINT {CONSTRAINT} FOR (n:{LABEL}) REQUIRE n.email IS UNIQUE"
        ).consume()


def run_race(driver: Any, same_value: bool) -> dict[str, Any]:
    barrier = Barrier(WORKERS)

    def worker(worker_id: int) -> tuple[bool, str | None]:
        barrier.wait()
        try:
            with driver.session() as session:
                session.run(
                    f"CREATE (n:{LABEL} {{email: $email}}) RETURN n.email",
                    email="same@example.test" if same_value else f"writer-{worker_id}@example.test",
                ).consume()
            return True, None
        except Exception as exc:  # failure is an expected result for losers
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        outcomes = list(pool.map(worker, range(WORKERS)))
    with driver.session() as session:
        count = session.run(f"MATCH (n:{LABEL}) RETURN count(n) AS c").single()["c"]
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "nodes": int(count),
    }


def run_merge_race(driver: Any) -> dict[str, Any]:
    """MERGE must converge on one unique row and let all concurrent clients succeed."""
    barrier = Barrier(WORKERS)

    def worker(worker_id: int) -> tuple[bool, str | None]:
        try:
            with driver.session() as session:
                barrier.wait()
                session.run(
                    f"MERGE (n:{LABEL} {{email: $email}}) "
                    "ON CREATE SET n.owner = $owner RETURN n",
                    email="merge@example.test",
                    owner=worker_id,
                ).consume()
            return True, None
        except Exception as exc:
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        outcomes = list(pool.map(worker, range(WORKERS)))
    with driver.session() as session:
        row = session.run(
            f"MATCH (n:{LABEL} {{email: $email}}) "
            "RETURN count(n) AS c, collect(n.owner) AS owners",
            email="merge@example.test",
        ).single()
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "nodes": int(row["c"] if row else 0),
        "owners": list(row["owners"] or []) if row else [],
    }


def run_property_lock_race(driver: Any) -> dict[str, Any]:
    """Exercise Neo4j's serialized row-lock behavior for explicit transactions."""
    with driver.session() as session:
        session.run(f"CREATE (:{LABEL} {{value: 0, writer: 0}})").consume()
    barrier = Barrier(2)

    def worker(value: int) -> tuple[bool, str | None]:
        try:
            with driver.session() as session:
                tx = session.begin_transaction()
                barrier.wait()
                tx.run(
                    f"MATCH (n:{LABEL}) SET n.value = $value, n.writer = $value",
                    value=value,
                ).consume()
                tx.commit()
            return True, None
        except Exception as exc:
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=2) as pool:
        outcomes = list(pool.map(worker, (1, 2)))
    with driver.session() as session:
        row = session.run(
            f"MATCH (n:{LABEL}) RETURN n.value AS value, n.writer AS writer"
        ).single()
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "value": row["value"] if row else None,
        "writer": row["writer"] if row else None,
    }


def run_read_modify_write_race(driver: Any) -> dict[str, Any]:
    """Exercise serialized increments on one property under concurrent transactions."""
    with driver.session() as session:
        session.run(f"CREATE (:{LABEL} {{value: 0}})").consume()
    barrier = Barrier(WORKERS)

    def worker(_: int) -> tuple[bool, str | None]:
        try:
            with driver.session() as session:
                tx = session.begin_transaction()
                barrier.wait()
                tx.run(f"MATCH (n:{LABEL}) SET n.value = n.value + 1").consume()
                tx.commit()
            return True, None
        except Exception as exc:
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        outcomes = list(pool.map(worker, range(WORKERS)))
    with driver.session() as session:
        value = session.run(f"MATCH (n:{LABEL}) RETURN n.value AS value").single()["value"]
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "value": int(value),
    }


def run_relationship_lock_race(driver: Any) -> dict[str, Any]:
    """Exercise concurrent relationship creation from one shared endpoint."""
    with driver.session() as session:
        session.run(
            f"CREATE (:{LABEL} {{id: 0}}), (:{LABEL} {{id: 1}}), (:{LABEL} {{id: 2}})"
        ).consume()
    barrier = Barrier(2)

    def worker(target: int) -> tuple[bool, str | None]:
        try:
            with driver.session() as session:
                tx = session.begin_transaction()
                barrier.wait()
                tx.run(
                    f"MATCH (a:{LABEL} {{id: 0}}), (b:{LABEL} {{id: $id}}) "
                    "CREATE (a)-[:InteropLink {target: $id}]->(b)",
                    id=target,
                ).consume()
                tx.commit()
            return True, None
        except Exception as exc:
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=2) as pool:
        outcomes = list(pool.map(worker, (1, 2)))
    with driver.session() as session:
        count = session.run(
            f"MATCH (a:{LABEL} {{id: 0}})-[:InteropLink]->() RETURN count(*) AS c"
        ).single()["c"]
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "relationships": int(count),
    }


def run_delete_property_race(driver: Any) -> dict[str, Any]:
    """Compare a structural delete against a concurrent property write."""
    with driver.session() as session:
        session.run(f"CREATE (:{LABEL} {{value: 0}})").consume()
    barrier = Barrier(2)

    def worker(delete: bool) -> tuple[bool, str | None]:
        try:
            with driver.session() as session:
                tx = session.begin_transaction()
                barrier.wait()
                if delete:
                    tx.run(f"MATCH (n:{LABEL}) DELETE n").consume()
                else:
                    tx.run(f"MATCH (n:{LABEL}) SET n.value = 1").consume()
                tx.commit()
            return True, None
        except Exception as exc:
            return False, getattr(exc, "code", None) or type(exc).__name__

    with ThreadPoolExecutor(max_workers=2) as pool:
        outcomes = list(pool.map(worker, (True, False)))
    with driver.session() as session:
        count = session.run(f"MATCH (n:{LABEL}) RETURN count(n) AS c").single()["c"]
    return {
        "successes": sum(success for success, _ in outcomes),
        "failures": sum(not success for success, _ in outcomes),
        "error_taxonomy": sorted(code for _, code in outcomes if code),
        "nodes": int(count),
    }


def comparable(outcome: dict[str, Any]) -> dict[str, Any]:
    return {key: outcome[key] for key in ("successes", "failures", "nodes")}


def property_comparable(outcome: dict[str, Any]) -> dict[str, Any]:
    return {key: outcome[key] for key in ("successes", "failures")}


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
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        prepare(neo)
        prepare(gql)
        left_unique = run_race(neo, same_value=True)
        right_unique = run_race(gql, same_value=True)
        unique_expected = {"successes": 1, "failures": WORKERS - 1, "nodes": 1}
        if comparable(left_unique) != unique_expected or comparable(right_unique) != unique_expected:
            print(f"FAIL concurrent uniqueness: neo4j={left_unique!r} gql={right_unique!r}")
            return 1
        if len(set(left_unique["error_taxonomy"])) != 1 or len(set(right_unique["error_taxonomy"])) != 1:
            print(f"FAIL inconsistent error taxonomy: neo4j={left_unique!r} gql={right_unique!r}")
            return 1
        if left_unique["error_taxonomy"][0] != right_unique["error_taxonomy"][0]:
            print(f"FAIL error taxonomy mismatch: neo4j={left_unique!r} gql={right_unique!r}")
            return 1
        prepare(neo)
        prepare(gql)
        left_merge = run_merge_race(neo)
        right_merge = run_merge_race(gql)
        merge_shape = {"successes": WORKERS, "failures": 0, "nodes": 1}
        if ({key: left_merge[key] for key in merge_shape} != merge_shape
                or {key: right_merge[key] for key in merge_shape} != merge_shape):
            print(f"FAIL concurrent MERGE convergence: neo4j={left_merge!r} gql={right_merge!r}")
            return 1
        prepare(neo)
        prepare(gql)
        left_disjoint = run_race(neo, same_value=False)
        right_disjoint = run_race(gql, same_value=False)
        disjoint_expected = {"successes": WORKERS, "failures": 0, "nodes": WORKERS}
        if comparable(left_disjoint) != disjoint_expected or comparable(right_disjoint) != disjoint_expected:
            print(f"FAIL concurrent disjoint writes: neo4j={left_disjoint!r} gql={right_disjoint!r}")
            return 1

        prepare(neo)
        prepare(gql)
        left_property = run_property_lock_race(neo)
        right_property = run_property_lock_race(gql)
        property_expected = {"successes": 2, "failures": 0}
        if property_comparable(left_property) != property_expected or property_comparable(right_property) != property_expected:
            print(f"FAIL concurrent property locking: neo4j={left_property!r} gql={right_property!r}")
            return 1
        if (left_property["value"] != left_property["writer"]
                or right_property["value"] != right_property["writer"]
                or left_property["value"] not in {1, 2}
                or right_property["value"] not in {1, 2}):
            print(f"FAIL concurrent property final value: neo4j={left_property!r} gql={right_property!r}")
            return 1

        prepare(neo)
        prepare(gql)
        left_increment = run_read_modify_write_race(neo)
        right_increment = run_read_modify_write_race(gql)
        increment_shape = {"successes": WORKERS, "failures": 0, "value": WORKERS}
        if ({key: left_increment[key] for key in increment_shape} != increment_shape
                or {key: right_increment[key] for key in increment_shape} != increment_shape):
            print(f"FAIL concurrent read-modify-write increments: neo4j={left_increment!r} gql={right_increment!r}")
            return 1

        prepare(neo)
        prepare(gql)
        left_relationship = run_relationship_lock_race(neo)
        right_relationship = run_relationship_lock_race(gql)
        relationship_expected = {"successes": 2, "failures": 0, "relationships": 2}
        if ({key: left_relationship[key] for key in relationship_expected}
                != relationship_expected
                or {key: right_relationship[key] for key in relationship_expected}
                != relationship_expected):
            print(f"FAIL concurrent relationship writes: neo4j={left_relationship!r} gql={right_relationship!r}")
            return 1

        prepare(neo)
        prepare(gql)
        left_delete = run_delete_property_race(neo)
        right_delete = run_delete_property_race(gql)
        delete_keys = ("successes", "failures", "nodes")
        left_delete_shape = {key: left_delete[key] for key in delete_keys}
        right_delete_shape = {key: right_delete[key] for key in delete_keys}
        if left_delete_shape != right_delete_shape or left_delete["nodes"] != 0 or right_delete["nodes"] != 0:
            print(f"FAIL concurrent delete/property conflict: neo4j={left_delete!r} gql={right_delete!r}")
            return 1
        print(f"CONCURRENCY PARITY: PASS ({WORKERS} writers; unique winner, disjoint commits, serialized property/increment/relationship writes, delete conflict)")
        return 0
    finally:
        for driver in (neo, gql):
            try:
                with driver.session() as session:
                    session.run(f"DROP CONSTRAINT {CONSTRAINT} IF EXISTS").consume()
                    session.run(f"MATCH (n:{LABEL}) DETACH DELETE n").consume()
            except Exception:
                pass
            driver.close()


if __name__ == "__main__":
    sys.exit(main())
