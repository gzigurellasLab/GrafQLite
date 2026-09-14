#!/usr/bin/env python3
"""Interop test: exercises the GrafQLite Bolt server with the official Neo4j Python driver.

Covers CREATE, MATCH with filters, aggregations, and full verification that Node /
Relationship / Path objects deserialize to their proper types (labels, relationship type,
directedness). Also exercises an explicit transaction with commit and rollback, plus a
multi-row ordered stream. Exits non-zero on any failure.

NOTE: uses neo4j driver v6 public API — entities are Mappings (access properties by key),
Nodes expose .labels, Relationships expose .type/.start_node/.end_node, Paths expose
.nodes/.relationships.
"""

import os
import sys
from datetime import timezone

from neo4j import GraphDatabase
from neo4j.graph import Node, Relationship, Path
from neo4j.spatial import CartesianPoint, Point
from neo4j.time import DateTime, Duration


def fail(msg):
    print(f"FAIL: {msg}")
    sys.exit(1)


def main():
    uri = os.environ.get("GRAPHDB_URI", "bolt://localhost:7687")
    driver = GraphDatabase.driver(uri, auth=("neo4j", "password"))

    try:
        with driver.session() as s:
            # Start from an empty graph so results are deterministic even when re-run against a shared server.
            s.run("MATCH (n) DETACH DELETE n")
            # ---- 1. CREATE via parameterized query ---------------------------------
            r = s.run("CREATE (p:Person {name:$n, age:$a}) RETURN p", n="Alice", a=30).single()
            node = r["p"]
            if not isinstance(node, Node):
                fail(f"created entity is not a Node: {type(node)}")
            if "Person" not in node.labels:
                fail(f"bad labels: {node.labels}")
            if node["name"] != "Alice" or int(node["age"]) != 30:
                fail(f"bad props: {dict(node)}")

            # ---- 2. MATCH with filter ----------------------------------------------
            r = s.run(
                "MATCH (p:Person) WHERE p.age > $t RETURN p.name AS name, p.age AS age", t=18
            ).data()
            if len(r) != 1 or r[0]["name"] != "Alice" or int(r[0]["age"]) != 30:
                fail(f"filtered match wrong: {r}")

            # ---- 2b. Temporal/spatial Bolt values -------------------------------
            temporal_spatial = s.run(
                "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 9157}) AS p, "
                "datetime('2024-01-15T12:34:56.123456789+01:00[Europe/Rome]') AS dt, "
                "duration({months: 2, days: 3, seconds: 4, nanoseconds: 5}) AS dur"
            ).single()
            point = temporal_spatial["p"]
            if not isinstance(point, Point) or point.srid != 9157 or point.z != 3.5:
                fail(f"3D spatial Bolt value was not preserved: {point!r}")
            dt = temporal_spatial["dt"]
            if not isinstance(dt, DateTime) or dt.nanosecond != 123456789:
                fail(f"temporal Bolt nanoseconds were not preserved: {dt!r}")
            dur = temporal_spatial["dur"]
            if not isinstance(dur, Duration) or dur.months != 2 or dur.nanoseconds != 5:
                fail(f"duration Bolt value was not preserved: {dur!r}")

            # Driver -> server typed parameters, including Bolt 5 UTC temporal tags.
            typed_params = s.run(
                "RETURN $p AS p, $dt AS dt, $dur AS dur",
                p=CartesianPoint((1.5, 2.5, 3.5)),
                dt=DateTime(2024, 1, 15, 12, 34, 56, 123456789, tzinfo=timezone.utc),
                dur=Duration(months=2, days=3, seconds=4, nanoseconds=5),
            ).single()
            input_point = typed_params["p"]
            if not isinstance(input_point, Point) or input_point.srid != 9157 or input_point.z != 3.5:
                fail(f"3D spatial parameter was not preserved: {input_point!r}")
            input_dt = typed_params["dt"]
            if not isinstance(input_dt, DateTime) or input_dt.nanosecond != 123456789:
                fail(f"datetime parameter nanoseconds were not preserved: {input_dt!r}")
            input_dur = typed_params["dur"]
            if not isinstance(input_dur, Duration) or input_dur.months != 2 or input_dur.nanoseconds != 5:
                fail(f"duration parameter was not preserved: {input_dur!r}")

            # Null, integer boundaries, large FLOAT and nested map/list parameters.
            limits = s.run(
                "RETURN $max AS max, $min AS min, $large AS large, $payload AS payload",
                max=9223372036854775807,
                min=-9223372036854775808,
                large=1.0e308,
                payload={"items": [1, None, {"ok": True}], "absent": None},
            ).single()
            if int(limits["max"]) != 9223372036854775807 or int(limits["min"]) != -9223372036854775808:
                fail(f"integer boundary mismatch: {limits!r}")
            if float(limits["large"]) != 1.0e308:
                fail(f"large float mismatch: {limits['large']!r}")
            payload = limits["payload"]
            if payload["items"][1] is not None or payload["items"][2]["ok"] is not True or payload["absent"] is not None:
                fail(f"nested null/container mismatch: {payload!r}")

            # ---- 3. Aggregation ----------------------------------------------------
            s.run("CREATE (:Person {name:'Bob', age:25})")
            r = s.run(
                "MATCH (p:Person) RETURN count(p) AS c, min(p.age) AS mn"
            ).single()
            if int(r["c"]) != 2 or int(r["mn"]) != 25:
                fail(f"aggregation wrong: {dict(r)}")

            # ---- 4. Relationship round-trip ----------------------------------------
            s.run(
                "MATCH (a:Person {name:'Alice'}), (b:Person {name:'Bob'}) "
                "CREATE (a)-[:FRIENDS]->(b)"
            )
            recs = list(s.run("MATCH (a)-[r:FRIENDS]->(b) RETURN a.name AS an, b.name AS bn, r"))
            if len(recs) != 1 or recs[0]["an"] != "Alice" or recs[0]["bn"] != "Bob":
                fail(f"relationship traversal wrong: {recs}")
            rel = recs[0]["r"]
            if not isinstance(rel, Relationship):
                fail(f"entity is not a Relationship: {type(rel)}")
            if rel.type != "FRIENDS":
                fail(f"bad relationship type: {rel.type}")

            # ---- 5. Path object ----------------------------------------------------
            r = s.run("MATCH p=(a)-[:FRIENDS]->(b) RETURN p").single()
            path = r["p"]
            if not isinstance(path, Path):
                fail(f"entity is not a Path: {type(path)}")
            if len(path.nodes) != 2 or len(path.relationships) != 1:
                fail(f"bad path: nodes={len(path.nodes)} rels={len(path.relationships)}")

        # ---- 6. Explicit transaction: commit then rollback -------------------------
        with driver.session() as s:
            committed_rec = s.execute_write(lambda tx: tx.run("CREATE (x:Person {name:'Committed', age:40}) RETURN x").single())
            committed = committed_rec["x"] if committed_rec is not None else None
            if not isinstance(committed, Node):
                fail(f"committed entity is not a Node: {type(committed)}")

            def rolled_back(tx):
                tx.run("CREATE (:Person {name:'Doomed', age:99})")
                raise Exception("rollback trigger")

            try:
                s.execute_write(rolled_back)
                fail("expected rollback exception to propagate")
            except Exception as e:
                if "rollback" not in str(e):
                    fail(f"unexpected error: {e}")

            # The committed node must exist; the rolled-back one must not.
            names = [row["n"] for row in s.run(
                "MATCH (p:Person) RETURN p.name AS n ORDER BY p.name").data()]
            if "Committed" not in names or "Doomed" in names:
                fail(f"transaction commit/rollback wrong: {names}")

        # ---- 7. Multi-row ordered stream -------------------------------------------
        with driver.session() as s:
            ages = [int(row["a"]) for row in s.run(
                "MATCH (p:Person) RETURN p.age AS a ORDER BY a DESC").data()]
            if ages != sorted(ages, reverse=True):
                fail(f"stream not ordered desc: {ages}")

        print("Python interop tests passed.")
    finally:
        driver.close()


if __name__ == "__main__":
    main()
