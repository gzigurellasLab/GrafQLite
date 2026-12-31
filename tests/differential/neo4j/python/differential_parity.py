#!/usr/bin/env python3
"""Run the same Bolt corpus against Neo4j and gql and compare observables.

The harness deliberately compares the public driver surface: rows, normalized
values, errors, and graph counts before/after mutating statements.  It is
usable against two already-running endpoints so CI can provide any supported
Neo4j version as a matrix service.
"""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass
from typing import Any

from neo4j import GraphDatabase


@dataclass(frozen=True)
class Case:
    name: str
    statement: str
    params: dict[str, Any]
    mutates: bool = False
    min_neo4j: tuple[int, int] = (5, 0)
    enterprise_only: bool = False
    # Columns Neo4j Community always returns as null because the feature behind
    # them is Enterprise-only, while GrafQLite implements it. They are left out
    # of the comparison on Community only; see mask_enterprise_columns.
    enterprise_columns: tuple[str, ...] = ()
    # Neo4j 5.x reports some errors of the user as an internal database error.
    # This is the code of 2026.x and GrafQLite for such an error.
    client_error: str = ""


CASES = (
    Case("empty-count", "MATCH (n) RETURN count(n) AS c", {}),
    Case("create-return", "CREATE (n:Person {name: $name, age: $age}) RETURN n.name AS name, n.age AS age", {"name": "Alice", "age": 30}, True),
    Case("create-chain", "CREATE (a:Chain {name: 'A'})-[:NEXT]->(b:Chain {name: 'B'})-[:NEXT]->(c:Chain {name: 'C'}) RETURN a.name AS start, c.name AS end", {}, True),
    # Dynamic label/type tokens were introduced after the 5.20-5.24 targets.
    # Keep them in the corpus and execute them on Neo4j 5.26+, rather than
    # treating an older server's syntax rejection as a gql mismatch.
    Case("dynamic-token-create", "WITH $label AS label, $typ AS typ CREATE (a:$(label) {name: 'DynamicA'})-[r:$(typ)]->(b) RETURN labels(a) AS labels, type(r) AS typ", {"label": "DynamicLabel", "typ": "DynamicType"}, True, (5, 26)),
    Case("dynamic-token-label-list", "WITH $labels AS labels CREATE (n:$(labels)) RETURN labels(n) AS labels", {"labels": ["DynamicListA", "DynamicListB"]}, True, (5, 26)),
    Case("dynamic-token-match-set", "WITH $label AS label, $target AS target MATCH (n:$(label)) SET n:$(target) RETURN n.name AS name", {"label": "DynamicLabel", "target": "DynamicTarget"}, True, (5, 26)),
    Case("dynamic-token-remove", "WITH $label AS label CREATE (n:Keep:Drop) REMOVE n:$(label) RETURN labels(n) AS labels", {"label": "Drop"}, True, (5, 26)),
    Case("dynamic-token-relationship-list", "CREATE (:DynamicRelList)-[:LIST_TYPE]->(:DynamicRelList) WITH $types AS types MATCH (a:DynamicRelList)-[r:$(types)]->(b:DynamicRelList) RETURN type(r) AS typ", {"types": ["LIST_TYPE"]}, True, (5, 26)),
    Case("dynamic-token-null-match", "CREATE (:Known) WITH $label AS label MATCH (n:$(label)) RETURN count(n) AS c", {"label": None}, True, (5, 26)),
    Case("dynamic-token-null-relationship-match", "CREATE (:DynRelNull)-[:LIST_TYPE]->(:DynRelNull) WITH $types AS types MATCH (a:DynRelNull)-[r:$(types)]->(b:DynRelNull) RETURN type(r) AS typ", {"types": None}, True, (5, 26)),
    Case("using-join-hint", "MATCH (a:Chain)-[:NEXT]->(b:Chain) USING JOIN ON b RETURN count(*) AS paths", {}),
    Case("match-filter", "MATCH (n:Person) WHERE n.age > $age RETURN n.name AS name ORDER BY name", {"age": 18}),
    Case("using-index-hint", "MATCH (n:Person) USING INDEX n:Person(name) WHERE n.name = 'Alice' RETURN n.name AS name ORDER BY name", {}),
    Case("using-scan-hint", "MATCH (n:Person) USING SCAN n:Person RETURN n.name AS name ORDER BY name", {}),
    Case("using-scan-relationship-hint", "MATCH (a:Chain)-[r:NEXT]->(b:Chain) USING SCAN r:NEXT RETURN a.name AS start, b.name AS end ORDER BY start, end", {}),
    Case("variable-length-path", "MATCH p=(a:Chain {name: 'A'})-[:NEXT*1..2]->(b:Chain) RETURN length(p) AS hops, b.name AS name ORDER BY hops", {}),
    Case("nested-values", "RETURN {a: [1, null, {b: true}], c: $value} AS value", {"value": {"x": [1, 2]} }),
    Case("nested-parameter-projection", "RETURN $payload.items[1] AS second, $payload.meta.ok AS ok", {"payload": {"items": [1, 2], "meta": {"ok": True}}}),
    Case("unwind-with-aggregation", "UNWIND $rows AS row WITH row.kind AS kind, sum(row.value) AS total RETURN kind, total ORDER BY kind", {"rows": [{"kind": "a", "value": 2}, {"kind": "a", "value": 3}, {"kind": "b", "value": 4}]}),
    Case("subquery-write-side-effect", "CALL { CREATE (n:SubqueryProbe {value: $value}) RETURN n.value AS value } RETURN value", {"value": 7}, True),
    Case("transactional-subquery-success-status", "UNWIND [1, 2, 3, 4] AS x CALL { WITH x CREATE (:TxBatchSuccessParity {value: x}) RETURN x AS written } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN x, written, status.committed AS committed, status.started AS started ORDER BY x", {}, True),
    Case("transactional-subquery-continue-rolls-back-failed-batch", "UNWIND [1, 0, 2] AS x CALL { WITH x CREATE (:TxBatchContinueParity {value: x}) RETURN 10 / x AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, quotient, status.committed AS committed, status.started AS started, status.errorMessage IS NOT NULL AS failed ORDER BY x", {}, True),
    Case("transactional-subquery-break-reports-unstarted-input", "UNWIND [1, 0, 2] AS x CALL { WITH x CREATE (:TxBatchBreakParity {value: x}) RETURN 10 / x AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN x, quotient, status.committed AS committed, status.started AS started, status.errorMessage IS NOT NULL AS failed ORDER BY x", {}, True),
    Case("transactional-subquery-fail-preserves-prior-commit", "UNWIND [1, 0, 2] AS x CALL { WITH x CREATE (:TxBatchFailParity {value: x}) RETURN 10 / x AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR FAIL RETURN quotient", {}, True),
    Case("numeric-limits", "RETURN $max AS max, $min AS min, $large AS large", {"max": 9223372036854775807, "min": -9223372036854775808, "large": 1.0e308}),
    Case("sum-positive-overflow-promotes", "UNWIND [9223372036854775807, 1] AS x RETURN sum(x) AS total", {}),
    Case("sum-negative-overflow-promotes", "UNWIND [-9223372036854775808, -1] AS x RETURN sum(x) AS total", {}),
    Case("sum-list-type-error", "RETURN sum([1, 2]) AS total", {}),
    Case("integer-division", "RETURN 7 / 2 AS value", {}),
    Case("float-division", "RETURN 7.0 / 2 AS value", {}),
    Case("mixed-numeric-addition", "RETURN 7 + 2.5 AS value", {}),
    Case("integer-modulo", "RETURN 7 % 2 AS value", {}),
    Case("null-coalesce", "RETURN coalesce(null, 7) AS value", {}),
    Case("unicode-normalize-forms", "RETURN normalize('Å') AS nfc, normalize('é', NFD) AS nfd, normalize('﹤', NFKC) AS nfkc, normalize('﹤', NFKD) AS nfkd, normalize(null, NFC) AS null_value", {}),
    Case("aggregate-type-mix", "UNWIND [1, 2, 3] AS x RETURN avg(x) AS average, min(x) AS minimum, max(x) AS maximum, stdevp(x) AS deviation", {}),
    Case("percentile-disc-preserves-integer", "UNWIND [1, 2, 3] AS x RETURN percentileDisc(x, 0.5) AS percentile", {}),
    Case("duration-sum-and-average", "UNWIND [duration('P2DT3H'), duration('PT1H45S')] AS d RETURN sum(d) AS total, avg(d) AS mean", {}),
    Case("vector-similarity-functions", "RETURN vector.similarity.cosine([1.0, 0.0], [0.0, 1.0]) AS cosine, vector.similarity.euclidean([1.0, 0.0], [0.0, 1.0]) AS euclidean", {}),
    Case("count-null", "UNWIND [null, 1, null] AS x RETURN count(x) AS present", {}),
    Case("collect-distinct", "UNWIND [2, 1, 2, null] AS x RETURN collect(DISTINCT x) AS values", {}),
    Case("merge-relationship", "MERGE (a:MergeNode {id: 1}) MERGE (b:MergeNode {id: 2}) MERGE (a)-[r:LINK {weight: 3}]->(b) RETURN type(r) AS kind, r.weight AS weight", {}, True),
    Case("entity-function-surface", "MATCH (a:MergeNode {id: 1})-[r:LINK]->(b:MergeNode {id: 2}) RETURN type(r) AS kind, labels(a) AS source_labels, labels(b) AS target_labels, keys(r) AS rel_keys, properties(r) AS rel_props, startNode(r) = a AS starts, endNode(r) = b AS ends", {}),
    Case("case-reduce-predicates", "RETURN CASE 2 WHEN 1 THEN 'one' WHEN 2 THEN 'two' ELSE 'other' END AS chosen, reduce(total = 0, x IN [1, 2, 3] | total + x) AS total, all(x IN [2, 4] WHERE x % 2 = 0) AS all_even, any(x IN [1, 3, 4] WHERE x % 2 = 0) AS any_even", {}),
    Case("list-and-map-comprehension", "RETURN [x IN [1, 2, 3, 4] WHERE x % 2 = 0 | x * 10] AS evens, [x IN [1, 2] | {value: x, doubled: x * 2}] AS mapped", {}),
    Case("map-projection", "MATCH (n:Person {name: 'Alice'}) RETURN n{.name, age: n.age} AS projected", {}),
    Case("pattern-comprehension", "MATCH (a:MergeNode {id: 1}) RETURN [(a)-[:LINK]->(b) | b.id] AS linked_ids", {}),
    Case("exists-subquery", "MATCH (n:Person {name: 'Alice'}) RETURN EXISTS { MATCH (n)-[:NEXT]->() } AS has_next", {}),
    Case("path-functions", "MATCH p=(a:Chain {name: 'A'})-[:NEXT*1..2]->(b) RETURN length(p) AS hops, size(nodes(p)) AS node_count, size(relationships(p)) AS rel_count ORDER BY hops", {}),
    Case("count-subquery", "RETURN COUNT { MATCH (n:Person) WHERE n.age >= 18 } AS adults", {}),
    Case("tri-valued-predicate", "UNWIND [null, true, false] AS value RETURN value, NOT value AS negated", {}),
    Case("map-replacement", "CREATE (n:MapReplacement {old: 1, keep: 2}) SET n = {fresh: 3} RETURN properties(n) AS props", {}, True),
    Case("union-all", "RETURN 1 AS value UNION ALL RETURN 1 AS value", {}),
    Case("foreach-mutation", "FOREACH (x IN [1, 2, 3] | CREATE (:ForeachProbe {value: x})) RETURN count(*) AS rows", {}, True),
    Case("foreach-redeclared-node", "CREATE (n:ForeachOuter) FOREACH (x IN [1, 2] | CREATE (n:ForeachInner {w: x}) SET n.k = x) RETURN properties(n) AS outer", {}, True),
    Case("foreach-redeclared-node-result", "MATCH (n:ForeachInner) RETURN n.w AS w, n.k AS k ORDER BY w", {}),
    Case("foreach-redeclared-relationship", "CREATE (a:ForeachOuter)-[r:FE_OUTER]->(b:ForeachOuter) FOREACH (x IN [1] | MERGE (a)-[r:FE_INNER]->(b) SET r.k = 1) RETURN type(r) AS outer, properties(r) AS properties", {}, True),
    Case("foreach-redeclared-in-path", "MATCH (n:ForeachOuter) FOREACH (x IN [1] | CREATE (n:ForeachInner)-[:FE_INNER]->())", {}, True),
    Case("foreach-redeclared-after-use", "MATCH (n:ForeachOuter) FOREACH (x IN [1] | SET n.used = true CREATE (n:ForeachInner))", {}, True),
    Case("foreach-redeclared-relationship-as-node", "MATCH (a)-[r:FE_OUTER]->() FOREACH (x IN [1] | CREATE (a)-[r:FE_INNER]->(r))", {}, True),
    Case("set-null-removes-property", "CREATE (n:NullMutation {value: 1}) SET n.value = null RETURN properties(n) AS props", {}, True),
    Case("remove-label", "CREATE (n:LabelMutation:KeepLabel) REMOVE n:LabelMutation RETURN n:KeepLabel AS keep, n:LabelMutation AS removed", {}, True),
    Case("detach-delete", "CREATE (a:DeleteMutation)-[:LINKS]->(b:DeleteMutation) WITH a DETACH DELETE a RETURN count(a) AS deleted", {}, True),
    Case("mutable-collections", "RETURN $payload AS payload", {"payload": {"items": [1, None, {"ok": True}]}}),
    Case("list-slices", "RETURN [1, 2, 3, 4][1..3] AS middle, [1, 2, 3, 4][..2] AS head", {}),
    Case("list-concatenation", "RETURN [1, 2] + [3, 4] AS joined", {}),
    Case("unwind-nested-null-values", "UNWIND [1, null, {ok: true}, [2, 3]] AS value RETURN value", {}),
    Case("nested-map-list-rewrite", "CREATE (n:NestedProbe {payload: $payload}) SET n.payload = n.payload + {tail: [3, {ok: false}]} RETURN n.payload AS payload", {"payload": {"items": [1, 2], "meta": {"ok": True}}}, True),
    Case("null-property-removal", "CREATE (n:NullProbe {present: 1, removed: $value}) RETURN properties(n) AS props", {"value": None}, True),
    Case("invalid-property-value", "CREATE (n:Payload) SET n.payload = $payload RETURN n", {"payload": {"items": [1, None, {"ok": True}]}}, True),
    Case("temporal-values", "RETURN date('2020-02-29') AS d, datetime('2020-02-29T12:34:56.123Z') AS dt, duration('P1Y2DT3.5S') AS dur", {}),
    Case("temporal-edge-values", "RETURN datetime('2015-07-21T21:40:32.142+08:45[Australia/Eucla]') AS named, time('21:40:32.142-02:00') AS offset, localdatetime('2015-W30-2T214032.142') AS compact, localtime('214032.142') AS compact_time", {}),
    Case("temporal-compact-offset-zone", "RETURN datetime('2015-07-21T21:40:32.142-04[America/New_York]') AS value", {}),
    Case("temporal-iana-nanos", "RETURN datetime('2024-01-15T12:34:56.123456789+01:00[Europe/Rome]') AS rome", {}),
    Case("temporal-iana-half-hour", "RETURN datetime('2024-01-15T12:34:56.123456789+05:30[Asia/Kolkata]') AS kolkata", {}),
    Case("temporal-iana-quarter-hour", "RETURN datetime('2024-01-15T12:34:56.123456789+05:45[Asia/Kathmandu]') AS kathmandu", {}),
    Case("temporal-iana-pacific", "RETURN datetime('2024-01-15T12:34:56.123456789+13:00[Pacific/Apia]') AS apia", {}),
    Case("temporal-dst-transition", "RETURN datetime('2024-03-31T03:30:00+02:00[Europe/Rome]') AS spring, datetime('2024-10-27T02:30:00+02:00[Europe/Rome]') AS overlap", {}),
    Case("temporal-invalid-zone", "RETURN datetime('2024-01-01T00:00:00+01:00[Not/AZone]') AS invalid", {}),
    Case("temporal-epoch-maps", "RETURN datetime({epochSeconds: 1}) AS seconds", {}),
    Case("temporal-epoch-millis", "RETURN datetime({epochMillis: 1234567890123}) AS millis", {}),
    Case("temporal-epoch-function-constructors", "RETURN datetime.fromepoch(123, 456000000) AS seconds, datetime.fromepochmillis(1234567890123) AS millis", {}),
    Case("temporal-epoch-seconds-explicit-nanos", "RETURN datetime({epochSeconds: 0, nanosecond: 12}) AS value", {}),
    Case("temporal-localtime-unknown-field", "RETURN localtime({hour: 12, seconds: 14}) AS invalid", {}),
    Case("temporal-date-unknown-field", "RETURN date({year: 2024, month: 2, day: 29, foo: 1}) AS invalid", {}),
    Case("temporal-time-unknown-field", "RETURN time({hour: 12, seconds: 14}) AS invalid", {}),
    Case("temporal-datetime-unknown-field", "RETURN datetime({year: 2024, month: 2, day: 29, foo: 1}) AS invalid", {}),
    Case("temporal-localdatetime-unknown-field", "RETURN localdatetime({year: 2024, month: 2, day: 29, foo: 1}) AS invalid", {}),
    Case("temporal-duration-unknown-field", "RETURN duration({days: 1, foo: 1}) AS invalid", {}, client_error="Neo.ClientError.Statement.ArgumentError"),
    Case("temporal-date-epoch-unsupported", "RETURN date({epochMillis: 0}) AS invalid", {}),
    Case("temporal-time-epoch-unsupported", "RETURN time({epochSeconds: 1}) AS invalid", {}),
    Case("temporal-epoch-microseconds", "RETURN datetime({epochSeconds: 0, microsecond: 12}) AS value", {}),
    Case("temporal-epoch-both-units", "RETURN datetime({epochSeconds: 0, epochMillis: 0}) AS invalid", {}),
    Case("temporal-localdatetime-missing-hour", "RETURN localdatetime({year: 2024, month: 1, day: 1, nanosecond: 12}) AS invalid", {}),
    Case("temporal-date-map", "RETURN date({year: 2024, month: 2, day: 29}) AS value", {}),
    Case("temporal-localtime-map", "RETURN localtime({hour: 12, minute: 31, second: 14, nanosecond: 645876123}) AS value", {}),
    Case("temporal-localdatetime-map", "RETURN localdatetime({year: 1984, month: 10, day: 11, hour: 12, minute: 31, second: 14}) AS value", {}),
    Case("temporal-duration-map", "RETURN duration({months: 14, days: 2, seconds: 3, nanoseconds: 4}) AS value", {}),
    Case("temporal-local-epoch-negative", "RETURN localdatetime({epochSeconds: -1}) AS before_epoch", {}),
    Case("temporal-duration-nanos", "RETURN duration('PT0.000000001S') AS nanos", {}),
    Case("temporal-negative-duration-nanos", "RETURN duration('-P2DT0.000000001S') AS negative", {}),
    Case("temporal-duration-between-dst", "RETURN duration.between(datetime('2017-10-28T23:00:00+02:00[Europe/Stockholm]'), datetime('2017-10-29T04:00:00+01:00[Europe/Stockholm]')) AS elapsed", {}),
    Case("temporal-duration-in-seconds", "RETURN duration.inSeconds(localdatetime('2020-01-01T00:00:00'), localdatetime('2020-01-01T00:00:01.500')) AS elapsed", {}),
    Case("temporal-duration-in-days", "RETURN duration.inDays(date('2020-01-01'), date('2020-01-03')) AS elapsed", {}),
    Case("temporal-duration-in-months", "RETURN duration.inMonths(date('2020-01-01'), date('2021-03-01')) AS elapsed", {}),
    Case("temporal-day-of-week-accessors", "WITH date('2024-02-29') AS d, datetime('2024-02-29T12:34:56.123456789+01:00[Europe/Rome]') AS dt RETURN d.dayOfWeek AS date_dow, dt.dayOfWeek AS datetime_dow, d.weekDay AS alias_dow", {}),
    Case("temporal-duration-in-single-argument", "RETURN duration.inSeconds(duration('PT1S')) AS invalid", {}),
    Case("temporal-unsupported-duration-in-years", "RETURN duration.inYears(date('2020-01-01'), date('2021-01-01')) AS invalid", {}),
    Case("temporal-truncate-named-zone", "RETURN datetime.truncate('day', datetime('2024-10-27T12:34:56+01:00[Europe/Stockholm]'), {timezone: 'Europe/Stockholm'}) AS truncated", {}),
    Case("temporal-datetime-map-zone", "RETURN datetime({year: 2024, month: 10, day: 27, hour: 2, minute: 30, timezone: 'Europe/Stockholm'}) AS value", {}),
    Case("temporal-time-map-zone-current-date", "RETURN time({hour: 12, timezone: 'America/Los_Angeles'}) AS value", {}),
    Case("temporal-invalid-date", "RETURN date('2020-02-30') AS invalid", {}),
    Case("temporal-offset-zone-mismatch", "RETURN datetime('2024-01-15T12:34:56+02:00[Europe/Rome]') AS mismatch", {}),
    Case("point-2d", "RETURN point({x: 1.5, y: 2.5}) AS p", {}),
    Case("point-3d-srid", "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 9157}) AS p", {}),
    Case("point-named-cartesian", "RETURN point({x: 1.5, y: 2.5, crs: 'cartesian'}) AS p", {}),
    Case("point-named-cartesian-3d", "RETURN point({x: 1.5, y: 2.5, z: 3.5, crs: 'cartesian-3d'}) AS p", {}),
    Case("point-named-wgs84", "RETURN point({longitude: 1.5, latitude: 2.5, crs: 'wgs-84'}) AS p", {}),
    Case("point-named-wgs84-3d", "RETURN point({longitude: 1.5, latitude: 2.5, height: 3.5, crs: 'wgs-84-3d'}) AS p", {}),
    Case("point-numeric-wgs84", "RETURN point({x: 1.5, y: 2.5, srid: 4326}) AS p", {}),
    Case("point-numeric-wgs84-3d", "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 4979}) AS p", {}),
    Case("point-numeric-cartesian-3d", "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 7203}) AS p", {}),
    Case("point-distance-3d", "RETURN point.distance(point({x: 1.0, y: 2.0, z: 3.0, srid: 9157}), point({x: 4.0, y: 6.0, z: 3.0, srid: 9157})) AS distance", {}),
    Case("point-distance-wgs84", "RETURN point.distance(point({longitude: 0.0, latitude: 0.0, crs: 'wgs-84'}), point({longitude: 1.0, latitude: 0.0, crs: 'wgs-84'})) AS distance", {}),
    Case("point-distance-wgs84-antimeridian", "RETURN round(point.distance(point({longitude: 179.0, latitude: 0.0, crs: 'wgs-84'}), point({longitude: -179.0, latitude: 0.0, crs: 'wgs-84'})), 6) AS distance", {}),
    Case("point-distance-wgs84-3d", "RETURN point.distance(point({longitude: 0.0, latitude: 0.0, height: 100.0, crs: 'wgs-84-3d'}), point({longitude: 1.0, latitude: 0.0, height: 100.0, crs: 'wgs-84-3d'})) AS distance", {}),
    Case("point-distance-wgs84-3d-altitude", "RETURN round(point.distance(point({longitude: 0.0, latitude: 0.0, height: 0.0, crs: 'wgs-84-3d'}), point({longitude: 0.0, latitude: 1.0, height: 100.0, crs: 'wgs-84-3d'})), 6) AS distance", {}),
    Case("point-distance-crs-mismatch", "RETURN point.distance(point({x: 1.0, y: 2.0, crs: 'cartesian'}), point({longitude: 1.0, latitude: 2.0, crs: 'wgs-84'})) AS distance", {}),
    Case("point-invalid-dimensional-srid", "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 4326}) AS p", {}),
    Case("point-invalid-named-dimension", "RETURN point({x: 1.5, y: 2.5, z: 3.5, crs: 'cartesian'}) AS p", {}),
    # NEXT is created by create-chain above; using an existing type keeps the
    # notification comparison independent of stale token metadata in a reused
    # Neo4j container while still exercising the null OPTIONAL MATCH branch.
    Case("optional-null", "MATCH (n:Person) OPTIONAL MATCH (n)-[r:NEXT]->(m) RETURN n.name AS name, m.name AS friend", {}),
    Case("optional-with-projection", "MATCH (n:Person) OPTIONAL MATCH (n)-[:NEXT]->(m) WITH n, collect(m.name) AS friends RETURN n.name AS name, friends ORDER BY name", {}),
    Case("correlated-call-subquery", "UNWIND [1, 2, 3] AS x CALL { WITH x RETURN x * 2 AS y } RETURN y ORDER BY y", {}),
    Case("merge", "MERGE (n:Person {name: $name}) ON CREATE SET n.created = true RETURN n.name AS name", {"name": "Bob"}, True),
    Case("set-remove", "MATCH (n:Person {name: $name}) SET n += $props REMOVE n.created RETURN n.name AS name", {"name": "Bob", "props": {"age": 42}}, True),
    Case("delete", "MATCH (n:Person {name: $name}) DELETE n RETURN count(n) AS deleted", {"name": "Bob"}, True),
    Case("unsupported-multi-relationship-range-index", "CREATE INDEX unsupported_multi FOR ()-[r:KNOWS|LIKES]-() ON (r.email)", {}, True),
    # Compare the built-in role surface only. The oracle endpoint is persistent
    # across runs and may contain user-created roles from unrelated suites.
    Case("enterprise-show-roles", "SHOW ROLES YIELD role WHERE role IN ['PUBLIC', 'admin', 'architect', 'editor', 'publisher', 'reader'] RETURN role ORDER BY role", {}, enterprise_only=True),
    # Likewise, SHOW PRIVILEGES is instance-global; user-created roles and
    # grants are intentionally excluded from this compatibility smoke case.
    Case("enterprise-show-privileges", "SHOW PRIVILEGES YIELD access, action, graph, resource, role, segment WHERE role IN ['PUBLIC', 'admin', 'architect', 'editor', 'publisher', 'reader'] RETURN access, action, graph, resource, role, segment", {}, enterprise_only=True),
    Case("enterprise-show-role-privileges", "SHOW ROLE admin PRIVILEGES", {}, enterprise_only=True),
    # GrafQLite implements the Enterprise role and account-status catalog, so it
    # reports real values here (gap matrix, "SHOW CURRENT USER contract"). The
    # Enterprise oracle still compares both columns.
    Case("show-current-user", "SHOW CURRENT USER", {}, enterprise_columns=("roles", "suspended")),
    Case("show-current-user-projection", "SHOW CURRENT USER YIELD user RETURN user", {}),
    Case("rollback-error", "CREATE (n:RollbackProbe) RETURN 1 / 0 AS impossible", {}, True),
    Case("side-effect-count", "MATCH (n) RETURN count(n) AS c", {}),
)

# Keep the differential corpus from shrinking without an explicit review. A
# larger corpus is always allowed; this floor protects the measured scope of
# the compatibility gate.
MIN_CORPUS_CASES = 131


def mask_enterprise_columns(oracle: list[dict[str, Any]], actual: list[dict[str, Any]],
                            columns: tuple[str, ...], null: Any = None) -> list[dict[str, Any]]:
    """Null the Enterprise-only columns of GrafQLite's rows for a Community oracle.

    A column is masked only while the oracle returns null for it in every row,
    and only where GrafQLite returned it, so a missing column or a new non-null
    Community value still fails the comparison.
    """
    masked = [column for column in columns if all(column in row and row[column] == null for row in oracle)]
    return [{key: null if key in masked else value for key, value in row.items()} for row in actual]


def normalize(value: Any) -> Any:
    if hasattr(value, "to_number"):
        return {"__bolt_type__": "INTEGER", "value": value.to_number()}
    if hasattr(value, "iso_format"):
        return {"__bolt_type__": type(value).__name__, "value": value.iso_format()}
    if hasattr(value, "x") and hasattr(value, "y"):
        result = {k: normalize(getattr(value, k)) for k in ("x", "y", "z", "srid") if hasattr(value, k)}
        result["__bolt_type__"] = type(value).__name__
        return result
    if isinstance(value, dict):
        return {"__bolt_type__": "MAP", "value": {str(k): normalize(v) for k, v in sorted(value.items(), key=lambda item: str(item[0]))}}
    if isinstance(value, (list, tuple)):
        return {"__bolt_type__": "LIST", "value": [normalize(v) for v in value]}
    # Entity identity is intentionally excluded: IDs are implementation details.
    if hasattr(value, "items") and hasattr(value, "labels"):
        return {"labels": sorted(value.labels), "props": normalize(dict(value))}
    if hasattr(value, "items") and hasattr(value, "type"):
        return {"type": value.type, "props": normalize(dict(value))}
    if value is None:
        return {"__bolt_type__": "NULL"}
    if isinstance(value, bool):
        return {"__bolt_type__": "BOOLEAN", "value": value}
    if isinstance(value, int):
        return {"__bolt_type__": "INTEGER", "value": value}
    if isinstance(value, float):
        return {"__bolt_type__": "FLOAT", "value": value}
    if isinstance(value, str):
        return {"__bolt_type__": "STRING", "value": value}
    return {"__bolt_type__": type(value).__name__, "value": value}


def normalize_record(record: dict[str, Any]) -> dict[str, Any]:
    """Normalize a row, treating node labels as a set rather than an ordered list."""
    normalized = {key: normalize(value) for key, value in record.items()}
    labels = normalized.get("labels")
    if isinstance(labels, dict) and labels.get("__bolt_type__") == "LIST":
        labels["value"].sort(key=lambda item: str(item.get("value", "")))
    return normalized


def run_case(driver: Any, case: Case) -> dict[str, Any]:
    with driver.session() as session:
        before = graph_signature(session)
        try:
            result = session.run(case.statement, case.params)
            rows = [normalize_record(dict(record)) for record in result]
            summary = result.consume()
            # The modern status collection includes terminal success statuses;
            # retain only warning/error objects for the notification surface.
            statuses = getattr(summary, "gql_status_objects", ())
            notifications = [normalize_notification(item) for item in statuses
                             if getattr(item, "gql_status", None) != "00000"]
            error = None
        except Exception as exc:  # errors are part of the compatibility surface
            rows = []
            notifications = []
            error = {
                "code": getattr(exc, "code", None),
                "class": type(exc).__name__,
                "message": str(exc),
            }
        after = graph_signature(session)
    return {"rows": rows, "error": error, "notifications": notifications,
            "delta": {k: after["counts"][k] - before["counts"][k] for k in before["counts"]},
            "state": after["state"]}


def normalize_notification(value: Any) -> dict[str, Any]:
    """Keep only the stable notification fields exposed by Neo4j drivers."""
    diagnostic = getattr(value, "diagnostic_record", None) or {}
    code = getattr(value, "code", None) or getattr(value, "gql_status", None)
    description = getattr(value, "description", None) or getattr(value, "status_description", None)
    return {
        "code": code,
        "title": getattr(value, "title", None),
        "description": description,
        "severity": getattr(value, "severity", None) or getattr(value, "raw_severity", None) or diagnostic.get("_severity"),
        "category": getattr(value, "category", None) or getattr(value, "raw_classification", None) or diagnostic.get("_classification"),
    }


def notification_key(notification: dict[str, Any]) -> tuple[Any, ...]:
    """Return the stable semantic identity of a notification.

    Neo4j 5.20 exposes the missing-relationship warning as GQL status 01N42,
    while newer 5.x releases expose the equivalent 01N51 status. Their
    category, severity, and meaning are identical; version-specific code and
    prose must not make a cross-version compatibility run fail.
    """
    code = notification.get("code")
    if (code in {"01N42", "01N51"}
            and notification.get("category") == "UNRECOGNIZED"
            and "relationship type does not exist" in str(notification.get("description", "")).lower()):
        return ("relationship-type-missing", notification.get("severity"), notification.get("category"))
    return (code, notification.get("title"), notification.get("description"),
            notification.get("severity"), notification.get("category"))


def notifications_compatible(left: list[dict[str, Any]], right: list[dict[str, Any]]) -> bool:
    """Compare notifications while accounting for documented Neo4j 5 drift.

    01N00 (the unscoped CALL-subquery deprecation) and 01G11 (the null-value
    eliminated-in-set-function warning) are version/configuration-dependent in
    Neo4j 5.x. The driver may surface the CALL deprecation as status 01N42;
    filter that status only when its category and description identify that
    exact warning, preserving 01N42 relationship-type warnings.
    All other notification count, category, severity, and text differences
    remain failures.
    """
    def stable(items: list[dict[str, Any]]) -> list[tuple[Any, ...]]:
        def optional_call_scope_deprecation(item: dict[str, Any]) -> bool:
            description = str(item.get("description", "")).lower()
            return (item.get("category") == "DEPRECATION"
                    and "call subquery without a variable scope clause" in description)

        return sorted(
            notification_key(item) for item in items
            if item.get("code") not in {"01N00", "01G11"}
            and not (item.get("code") == "01N42" and optional_call_scope_deprecation(item))
        )

    return stable(left) == stable(right)


def graph_counts(session: Any) -> dict[str, int]:
    node = session.run("MATCH (n) RETURN count(n) AS c").single()["c"]
    rel = session.run("MATCH ()-[r]->() RETURN count(r) AS c").single()["c"]
    return {"nodes": int(node), "relationships": int(rel)}


def graph_signature(session: Any) -> dict[str, Any]:
    """Return ID-independent graph state for detecting property/label side effects."""
    nodes = []
    for record in session.run("MATCH (n) RETURN labels(n) AS labels, properties(n) AS props"):
        nodes.append({"labels": sorted(record["labels"]), "props": normalize(record["props"])})
    relationships = []
    for record in session.run("MATCH ()-[r]->() RETURN type(r) AS type, properties(r) AS props"):
        relationships.append({"type": record["type"], "props": normalize(record["props"])})
    nodes.sort(key=lambda item: json.dumps(item, sort_keys=True, default=str))
    relationships.sort(key=lambda item: json.dumps(item, sort_keys=True, default=str))
    return {"counts": {"nodes": len(nodes), "relationships": len(relationships)},
            "state": {"nodes": nodes, "relationships": relationships}}


def reset(driver: Any) -> None:
    with driver.session() as session:
        session.run("MATCH (n) DETACH DELETE n").consume()
        session.run("CREATE INDEX diff_person_name IF NOT EXISTS FOR (n:Person) ON (n.name)").consume()


def server_info(driver: Any) -> tuple[tuple[int, int], str]:
    with driver.session() as session:
        record = session.run("CALL dbms.components() YIELD versions, edition RETURN versions[0] AS version, edition").single()
        value = record["version"]
    major, minor = (int(part) for part in value.split(".", 2)[:2])
    return (major, minor), str(record["edition"]).lower()


# First Neo4j release in the matrix that accepts each `CYPHER <n>` prefix.
# 5.20 rejects the version selector itself; no 5.x release knows Cypher 25.
LANGUAGE_MIN_NEO4J = {5: (5, 22), 25: (2025, 6)}


def language_prefix(neo4j_version: tuple[int, int], language: int) -> str:
    """Return the `CYPHER <n> ` prefix, or say it is left out for this oracle.

    Without a prefix both servers use their default language, so a statement
    that is valid in either language is still compared rather than skipped.
    """
    if neo4j_version >= LANGUAGE_MIN_NEO4J[language]:
        return f"CYPHER {language} "
    release = ".".join(map(str, neo4j_version))
    print(f"NOT APPLICABLE: Neo4j {release} has no CYPHER {language} prefix; "
          "running those statements in the default language")
    return ""


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True, help="Neo4j Bolt URI")
    parser.add_argument("--gql", required=True, help="gql Bolt URI")
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    parser.add_argument(
        "--allow-reset",
        action="store_true",
        help="allow clearing every node and relationship in both target databases before the corpus",
    )
    args = parser.parse_args()
    if not args.allow_reset:
        parser.error(
            "the corpus resets both target graphs; use disposable databases and pass --allow-reset explicitly"
        )
    if len(CASES) < MIN_CORPUS_CASES:
        print(f"DIFFERENTIAL SUMMARY: corpus has {len(CASES)} cases, minimum is {MIN_CORPUS_CASES}")
        return 1
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    failures = 0
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        neo4j_version, neo4j_edition = server_info(neo)
        reset(neo)
        reset(gql)
        for case in CASES:
            if neo4j_version < case.min_neo4j:
                print(f"NOT APPLICABLE {case.name}: requires Neo4j >= {case.min_neo4j[0]}.{case.min_neo4j[1]}, server is {neo4j_version[0]}.{neo4j_version[1]}")
                continue
            if case.enterprise_only and neo4j_edition != "enterprise":
                print(f"NOT APPLICABLE {case.name}: requires Neo4j Enterprise, server edition is {neo4j_edition}")
                continue
            left, right = run_case(neo, case), run_case(gql, case)
            right_rows = right["rows"]
            if case.enterprise_columns and neo4j_edition != "enterprise":
                right_rows = mask_enterprise_columns(left["rows"], right_rows, case.enterprise_columns, normalize(None))
                print(f"NOT APPLICABLE {case.name} columns {', '.join(case.enterprise_columns)}: "
                      f"require Neo4j Enterprise, server edition is {neo4j_edition}")
            # Error messages are allowed to vary by server version, but the
            # error surface and stable Bolt code must agree when available.
            if left["error"] or right["error"]:
                equal = bool(left["error"]) == bool(right["error"])
                if equal and left["error"] and right["error"]:
                    left_code, right_code = left["error"]["code"], right["error"]["code"]
                    if case.client_error and neo4j_version < (2025, 0) and left_code == "Neo.DatabaseError.Statement.ExecutionFailed":
                        left_code = case.client_error
                    equal = (left_code == right_code if left_code and right_code
                             else left["error"]["class"] == right["error"]["class"])
                    equal = equal and left["delta"] == right["delta"] and left["state"] == right["state"]
            else:
                equal = (left["rows"] == right_rows
                         and notifications_compatible(left["notifications"], right["notifications"])
                         and left["delta"] == right["delta"]
                         and left["state"] == right["state"])
            if not equal:
                print(f"FAIL {case.name}:\n  neo4j={json.dumps(left, sort_keys=True)}\n  gql={json.dumps(right, sort_keys=True)}")
                failures += 1
            else:
                print(f"PASS {case.name}")
        applicable = sum(1 for case in CASES if neo4j_version >= case.min_neo4j and (not case.enterprise_only or neo4j_edition == "enterprise"))
        not_applicable = len(CASES) - applicable
        print(f"DIFFERENTIAL SUMMARY: passed={applicable - failures} failed={failures} not_applicable={not_applicable} corpus={len(CASES)}")
        return 1 if failures else 0
    finally:
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
