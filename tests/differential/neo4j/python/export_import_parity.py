#!/usr/bin/env python3
"""Verify a lossless graph export/import round-trip through public Bolt queries."""

from __future__ import annotations

import argparse
import sys
from collections import defaultdict
from typing import Any

from neo4j import GraphDatabase


def query(driver: Any, statement: str, **params: Any) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [dict(record) for record in session.run(statement, params)]


def reset(driver: Any) -> None:
    query(driver, "MATCH (n) DETACH DELETE n")


def export_graph(driver: Any) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    nodes = query(driver, "MATCH (n) RETURN id(n) AS sid, labels(n) AS labels, properties(n) AS props ORDER BY sid")
    rels = query(driver, "MATCH (a)-[r]->(b) RETURN id(a) AS source, id(b) AS target, type(r) AS typ, properties(r) AS props ORDER BY source, target, typ")
    return nodes, rels


def import_graph(driver: Any, nodes: list[dict[str, Any]], rels: list[dict[str, Any]]) -> None:
    with driver.session() as session:
        by_labels: dict[tuple[str, ...], list[dict[str, Any]]] = defaultdict(list)
        for node in nodes:
            by_labels[tuple(sorted(node["labels"]))].append(node)
        for labels, batch in by_labels.items():
            label_clause = "".join(f":{ident(label)}" for label in labels)
            session.run(
                f"UNWIND $rows AS row CREATE (n:__ExportNode{label_clause}) SET n = row.props",
                rows=batch,
            ).consume()
        by_type: dict[str, list[dict[str, Any]]] = defaultdict(list)
        for row in rels:
            by_type[row["typ"]].append(row)
        for typ, batch in by_type.items():
            session.run(
                "UNWIND $rows AS row MATCH (a:__ExportNode), (b:__ExportNode) "
                "WHERE a.__export_id = row.source AND b.__export_id = row.target "
                f"CREATE (a)-[r:{ident(typ)}]->(b) SET r = row.props",
                rows=batch,
            ).consume()
        session.run("MATCH (n:__ExportNode) REMOVE n:__ExportNode, n.__export_id").consume()


def ident(name: str) -> str:
    return "`" + name.replace("`", "``") + "`"


def signature(driver: Any) -> tuple[Any, ...]:
    nodes = query(driver, "MATCH (n) RETURN labels(n) AS labels, properties(n) AS props")
    rels = query(driver, "MATCH (a)-[r]->(b) RETURN type(r) AS typ, properties(r) AS props")
    return (
        tuple(sorted((tuple(sorted(row["labels"])), canonical(row["props"])) for row in nodes)),
        tuple(sorted((row["typ"], canonical(row["props"])) for row in rels)),
    )


def canonical(value: Any) -> Any:
    """Make Bolt scalar/container values comparable across two engines."""
    if value is None or isinstance(value, (bool, int, float, str)):
        return value
    if isinstance(value, dict):
        return ("map", tuple(sorted((str(key), canonical(item)) for key, item in value.items())))
    if isinstance(value, (list, tuple)):
        return ("list", tuple(canonical(item) for item in value))
    if all(hasattr(value, attr) for attr in ("srid", "x", "y")):
        return ("point", int(value.srid), float(value.x), float(value.y), None if value.z is None else float(value.z))
    if all(hasattr(value, attr) for attr in ("year", "month", "day", "hour", "minute", "second", "nanosecond")):
        return (
            "datetime",
            int(value.year), int(value.month), int(value.day), int(value.hour),
            int(value.minute), int(value.second), int(value.nanosecond),
            getattr(value, "tzinfo", None).__str__() if getattr(value, "tzinfo", None) is not None else None,
        )
    if all(hasattr(value, attr) for attr in ("months", "days", "seconds", "nanoseconds")):
        return ("duration", int(value.months), int(value.days), int(value.seconds), int(value.nanoseconds))
    return (type(value).__name__, str(value))


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--source", required=True)
    parser.add_argument("--target", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    args = parser.parse_args()
    source = GraphDatabase.driver(args.source, auth=(args.user, args.password))
    target = GraphDatabase.driver(args.target, auth=(args.user, args.password))
    try:
        source.verify_connectivity()
        target.verify_connectivity()
        reset(source)
        reset(target)
        query(
            source,
            "CREATE (a:Person {name:'Alice', age:30, "
            "tags:['graph', 'bolt'], "
            "location:point({x:1.5, y:2.5, z:3.5, srid:9157}), "
            "seen:datetime('2024-01-15T12:34:56.123456789+01:00[Europe/Rome]'), "
            "ageSpan:duration({months:2, days:3, seconds:4, nanoseconds:5})}), "
            "(b:Person {name:'Bob', age:25}) "
            "CREATE (a)-[:KNOWS {since:2020}]->(b)",
        )
        nodes, rels = export_graph(source)
        # Add an explicit stable join key to the exported node payload. IDs are
        # transport-only and must not be exposed as target database IDs.
        for node in nodes:
            node["props"] = dict(node["props"])
            node["props"]["__export_id"] = node["sid"]
        import_graph(target, nodes, rels)
        if signature(source) != signature(target):
            print(f"FAIL export/import mismatch: source={signature(source)!r} target={signature(target)!r}")
            return 1
        print(f"EXPORT/IMPORT: PASS nodes={len(nodes)} relationships={len(rels)}")
        return 0
    finally:
        source.close()
        target.close()


if __name__ == "__main__":
    sys.exit(main())
