#!/usr/bin/env python3
"""Compare implemented Cypher 25 pattern and predicate forms over Bolt."""

from __future__ import annotations

import argparse
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase


FIXTURE = """CYPHER 25 CREATE
  (a:Cypher25ParityStart:Cypher25ParityNode {runId: $runId, name: 'A', age: 17}),
  (b:Cypher25ParityNode {runId: $runId, name: 'B', age: 25}),
  (c:Cypher25ParityEnd:Cypher25ParityNode {runId: $runId, name: 'C', age: 31})
CREATE (a)-[:Cypher25ParityHop {weight: 1}]->(b),
       (b)-[:Cypher25ParityHop {weight: 2}]->(c)
CREATE (a)-[:KNOWS]->(b), (b)-[:KNOWS]->(c)
CREATE (a)-[:CYPHER25PARITYHOP]->(b)
CREATE (x:Cypher25ParityCycle {runId: $runId, name: 'X'}),
       (y:Cypher25ParityCycle {runId: $runId, name: 'Y'}),
       (z:Cypher25ParityCycle {runId: $runId, name: 'Z'})
CREATE (x)-[:Cypher25ParityEdge]->(y),
       (y)-[:Cypher25ParityEdge]->(z),
       (z)-[:Cypher25ParityEdge]->(x)
CREATE (s:Cypher25LegacyShortestStart {runId: $runId}),
       (m:Cypher25LegacyShortestMiddle {runId: $runId}),
       (t:Cypher25LegacyShortestEnd {runId: $runId})
CREATE (s)-[:Cypher25LegacyShortestHop]->(t),
       (s)-[:Cypher25LegacyShortestHop]->(t),
       (s)-[:Cypher25LegacyShortestHop]->(m),
       (m)-[:Cypher25LegacyShortestHop]->(t)"""

CASES = (
    (
        "Cypher 25 LET clauses read prior bindings",
        "CYPHER 25 LET seed = 2 LET doubled = seed * 2 LET final = doubled + 1 "
        "RETURN seed, doubled, final",
        {},
    ),
    (
        "Cypher 25 LET expressions share only the input row",
        "CYPHER 25 WITH 2 AS seed LET doubled = seed * 2, incremented = seed + 1 "
        "RETURN doubled, incremented",
        {},
    ),
    (
        "Cypher 25 FOR FILTER ORDER OFFSET LIMIT pipeline",
        "CYPHER 25 FOR value IN [3, 1, 4, 2, 5] FILTER value > 1 "
        "ORDER BY value DESC OFFSET 1 LIMIT 2 RETURN value",
        {},
    ),
    (
        "Cypher 25 NEXT consumes only the preceding result table",
        "CYPHER 25 UNWIND [1, 2, 3] AS value RETURN value AS n "
        "NEXT LET scaled = n * 10 FILTER scaled > 10 "
        "RETURN scaled ORDER BY scaled",
        {},
    ),
    (
        "Cypher 25 FINISH executes writes without returning rows",
        "CYPHER 25 CREATE (:Cypher25ParityNode {runId: $runId, name: 'Finished'}) FINISH",
        {},
    ),
    (
        "Cypher 25 map comprehensions over maps and lists",
        "CYPHER 25 RETURN "
        "{key: value IN {a: 1, b: 2, c: null} WHERE value IS NOT NULL | key: value * 10}, "
        "{item IN [1, 2, 3, null] WHERE item IS NOT NULL | toString(item): item * 10}, "
        "{item IN [] | toString(item): item}, "
        "{key: value IN {outer: {a: 1, b: 2}} | key: "
        "{innerKey: innerValue IN value | innerKey: innerValue * 2}}",
        {},
    ),
    (
        "Cypher 25 map comprehension lexical scope and last-key overwrite",
        "CYPHER 25 WITH 'outer' AS value RETURN "
        "{value IN [1, 2, 3] | 'same': value}, value",
        {},
    ),
    (
        "Cypher 25 string conversions accept lists, maps, nodes, relationships, and paths",
        "CYPHER 25 MATCH p=(a:Cypher25ParityStart {runId: $runId})-"
        "[r:Cypher25ParityHop]->(b:Cypher25ParityNode) "
        "RETURN toString([1, 'two']) AS listValue, "
        "toString({a: 1, b: 2}) AS mapValue, "
        "toString(a) AS nodeValue, toString(r) AS relationshipValue, "
        "toString(p) AS pathValue, "
        "toStringList([1, 'two', null, [1, 2], {a: 1, b: 2}, a, r, p]) AS listValues, "
        "toStringOrNull([1, 'two']) AS nullableList, "
        "toStringOrNull({a: 1, b: 2}) AS nullableMap, "
        "toStringOrNull(a) AS nullableNode, toStringOrNull(r) AS nullableRelationship, "
        "toStringOrNull(p) AS nullablePath",
        {},
    ),
    (
        "Cypher 25 interpolated string literals",
        r'''CYPHER 25 RETURN s"Hello, {'Alice'}! Age: {42}." AS greeting,
            S'Use \{braces\}' AS escaped,
            s"Nested: {s'Inner, {'Alice'}!'}" AS nested''',
        {},
    ),
    (
        "PROPERTY VALUE matches storable values",
        "CYPHER 25 RETURN null IS :: PROPERTY VALUE, [] IS :: PROPERTY VALUE, "
        "[1, 2] IS :: PROPERTY VALUE, [1, 2.0] IS :: PROPERTY VALUE, "
        "[1, 'two'] IS :: PROPERTY VALUE, [1, null] IS :: PROPERTY VALUE, "
        "[[1]] IS :: PROPERTY VALUE, {value: 1} IS :: PROPERTY VALUE",
        {},
    ),
    (
        "inline node predicate",
        "CYPHER 25 MATCH (n:Cypher25ParityNode WHERE n.runId = $runId AND n.age >= $minimum) "
        "RETURN n.name ORDER BY n.name",
        {"minimum": 25},
    ),
    (
        "dynamic node labels from a parameter list",
        "CYPHER 25 MATCH (n:$($labels)) WHERE n.runId = $runId "
        "RETURN n.name ORDER BY n.name",
        {"labels": ["Cypher25ParityNode", "Cypher25ParityStart"]},
    ),
    (
        "row-bound dynamic node label",
        "CYPHER 25 UNWIND [$label] AS label MATCH (n:$(label)) "
        "WHERE n.runId = $runId RETURN n.name ORDER BY n.name",
        {"label": "Cypher25ParityNode"},
    ),
    (
        "row-bound expression dynamic node labels and relationship type",
        "CYPHER 25 UNWIND [{prefix: 'Cypher25Parity', relationship: 'cypher25parityhop'}] "
        "AS selector MATCH (a:$(selector.prefix + 'Start'))-"
        "[r:$(toUpper(selector.relationship))]->"
        "(b:$(selector.prefix + 'Node')) WHERE a.runId = $runId AND b.runId = $runId "
        "RETURN a.name, type(r), b.name ORDER BY b.name",
        {},
    ),
    (
        "dynamic relationship type from a deterministic expression",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[r:$(toUpper($relationshipType))]->"
        "(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, type(r), b.name ORDER BY b.name",
        {"relationshipType": "cypher25parityhop"},
    ),
    (
        "row-bound dynamic relationship type inside quantified path pattern",
        "CYPHER 25 UNWIND [$relationshipType] AS relationshipType "
        "MATCH ((a:Cypher25ParityStart {runId: $runId})-"
        "[r:$(relationshipType)]->(b:Cypher25ParityNode {runId: $runId})){1,2} "
        "RETURN a[0].name, b[-1].name, size(r) ORDER BY size(r), b[-1].name",
        {"relationshipType": "Cypher25ParityHop"},
    ),
    (
        "row-bound dynamic relationship type inside bounded quantified relationship",
        "CYPHER 25 UNWIND [$relationshipType] AS relationshipType "
        "MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:$(relationshipType)]->{1,2}(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, b.name, size(rs) ORDER BY b.name",
        {"relationshipType": "Cypher25ParityHop"},
    ),
    (
        "inline relationship predicate",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[r:Cypher25ParityHop WHERE r.weight >= $minimum]->"
        "(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, b.name, r.weight ORDER BY b.name",
        {"minimum": 1},
    ),
    (
        "legacy shortestPath returns one shortest path",
        "MATCH p = shortestPath((s:Cypher25LegacyShortestStart {runId: $runId})-"
        "[:Cypher25LegacyShortestHop*]->"
        "(t:Cypher25LegacyShortestEnd {runId: $runId})) "
        "RETURN t.runId, length(p)",
        {},
    ),
    (
        "legacy allShortestPaths returns every shortest path",
        "MATCH p = allShortestPaths((s:Cypher25LegacyShortestStart {runId: $runId})-"
        "[:Cypher25LegacyShortestHop*]->"
        "(t:Cypher25LegacyShortestEnd {runId: $runId})) "
        "RETURN t.runId, length(p)",
        {},
    ),
    (
        "independent selected paths across MATCH clauses",
        "CYPHER 25 MATCH p = SHORTEST 1 "
        "(s:Cypher25LegacyShortestStart {runId: $runId})-"
        "[:Cypher25LegacyShortestHop]->+(t:Cypher25LegacyShortestEnd {runId: $runId}) "
        "MATCH q = ALL SHORTEST (a:Cypher25ParityStart {runId: $runId})-"
        "[:Cypher25ParityHop]->+(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN length(p), length(q)",
        {},
    ),
    (
        "selected paths joined at a shared endpoint",
        "CYPHER 25 MATCH p = ANY SHORTEST "
        "(a:Cypher25ParityStart {runId: $runId})-"
        "[:Cypher25ParityHop]->+(b:Cypher25ParityNode {runId: $runId}) "
        "MATCH q = SHORTEST 1 (b:Cypher25ParityNode {runId: $runId})-"
        "[:Cypher25ParityHop]->+(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN length(p), length(q)",
        {},
    ),
    (
        "timestamp with time zone type predicate",
        "CYPHER 25 RETURN datetime('2026-10-01T12:00:00Z') IS :: TIMESTAMP WITH TIME ZONE",
        {},
    ),
    (
        "timestamp without time zone type predicate",
        "CYPHER 25 RETURN localdatetime('2026-10-01T12:00:00') IS :: TIMESTAMP WITHOUT TIME ZONE",
        {},
    ),
    (
        "format specific and generic time-zone names",
        "CYPHER 25 RETURN "
        "format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzz'), "
        "format(datetime('2024-07-15T12:00:00-07:00[America/Los_Angeles]'), 'zzzz'), "
        "format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'v'), "
        "format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'vvvv')",
        {},
    ),
    (
        "format quoted temporal text literals",
        "CYPHER 25 RETURN "
        "format(date('2024-01-02'), $datePattern), "
        "format(duration({months: 16}), $durationPattern)",
        {"datePattern": "'year' yyyy 'month' MM", "durationPattern": "'years' M"},
    ),
    (
        "duration format component conversion and fractional precision",
        "CYPHER 25 RETURN "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'A'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'N'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'SSS'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'h/s'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'h/A'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'h/m/A'), "
        "format(duration({seconds: 18367, nanoseconds: 8009010}), 'h/m/s/A/N')",
        {},
    ),
    (
        "format nested optional sections for temporal value capabilities",
        'CYPHER 25 RETURN '
        'format(datetime(\'2024-01-02T03:04:05Z\'), "yyyy-MM-dd[\'T\'HH:mm[:ss]]"), '
        'format(date(\'2024-01-02\'), "yyyy-MM-dd[\'T\'HH:mm]"), '
        "format(localtime('03:04'), 'HH:mm[XXX]'), "
        "format(time('03:04Z'), 'HH:mm[XXX]')",
        {},
    ),
    (
        "narrow month text parsing including ambiguous glyphs",
        "CYPHER 25 RETURN toString(date('2024 O 7', 'yyyy MMMMM d')), "
        "toString(date('2024 J 7', 'yyyy LLLLL d')), "
        "toString(datetime('2024 F 7 12:34', 'yyyy MMMMM d HH:mm')), "
        "format(date('2024-01-01'), 'MMMMM'), format(date('2024-06-01'), 'LLLLL'), "
        "format(date('2024-10-01'), 'MMMMM')",
        {},
    ),
    (
        "time with time zone type predicate",
        "CYPHER 25 RETURN time('12:00:00Z') IS :: TIME WITH TIME ZONE",
        {},
    ),
    (
        "time without time zone type predicate",
        "CYPHER 25 RETURN localtime('12:00:00') IS :: TIME WITHOUT TIME ZONE",
        {},
    ),
    (
        "vector type predicates with coordinate and dimension supertypes",
        "CYPHER 25 RETURN "
        "vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR, "
        "vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR<FLOAT32>, "
        "vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR(2), "
        "vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR<FLOAT32>(2), "
        "vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR<FLOAT64>, "
        "[1.0, 2.0] IS :: VECTOR",
        {},
    ),
    (
        "INSERT node and relationship with GQL label separators",
        "CYPHER 25 INSERT "
        "(a:Cypher25ParityStart&Cypher25ParityNode {runId: $runId, name: 'Inserted A'})-"
        "[r:Cypher25ParityHop]->"
        "(b:Cypher25ParityEnd&Cypher25ParityNode {runId: $runId, name: 'Inserted B'}) "
        "RETURN a.name, type(r), b.name, size(labels(a)), size(labels(b))",
        {},
    ),
    (
        "outgoing quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]->+(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, b.name, size(rs) ORDER BY b.name",
        {},
    ),
    (
        "bounded quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[:Cypher25ParityHop]->{1,2}(b:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, b.name ORDER BY a.name, b.name",
        {},
    ),
    (
        "incoming quantified relationship",
        "CYPHER 25 MATCH (c:Cypher25ParityEnd {runId: $runId})<-"
        "[rs:Cypher25ParityHop]-{1,2}(a:Cypher25ParityStart {runId: $runId}) "
        "RETURN a.name, c.name, size(rs) ORDER BY a.name, c.name",
        {},
    ),
    (
        "undirected quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]-{1,2}(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, c.name, size(rs)",
        {},
    ),
    (
        "undirected open-ended quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]-+(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, c.name, size(rs)",
        {},
    ),
    (
        "unbound undirected open-ended quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[:KNOWS]-+(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, c.name ORDER BY a.name, c.name",
        {},
    ),
    (
        "unbound undirected bounded quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[:KNOWS]-{1,3}(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, c.name ORDER BY a.name, c.name",
        {},
    ),
    (
        "exact-length quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]->{2}(c:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, c.name, size(rs)",
        {},
    ),
    (
        "open upper quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]->{1,}(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, b.name, size(rs) ORDER BY b.name",
        {},
    ),
    (
        "zero lower quantified relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop]->{,2}(b:Cypher25ParityNode {runId: $runId}) "
        "RETURN a.name, b.name, size(rs) ORDER BY b.name",
        {},
    ),
    (
        "legacy bounded variable-length relationship",
        "CYPHER 25 MATCH (a:Cypher25ParityStart {runId: $runId})-"
        "[rs:Cypher25ParityHop*1..2]->(b:Cypher25ParityEnd {runId: $runId}) "
        "RETURN a.name, b.name, size(rs) ORDER BY b.name, size(rs)",
        {},
    ),
    (
        "quantified path with inline relationship predicate",
        "CYPHER 25 MATCH ((a:Cypher25ParityNode {runId: $runId})-"
        "[r:Cypher25ParityHop WHERE r.weight > 0]->(b:Cypher25ParityNode {runId: $runId})){1,2} "
        "RETURN a[0].name, b[-1].name, size(r) ORDER BY a[0].name, b[-1].name",
        {},
    ),
    (
        "label expression predicate",
        "CYPHER 25 MATCH (n:Cypher25ParityStart {runId: $runId}) "
        "RETURN n IS LABELED (Cypher25ParityStart&Cypher25ParityNode), "
        "n IS NOT LABELED Cypher25Missing",
        {},
    ),
    (
        "abbreviated negated label-expression predicate",
        "CYPHER 25 MATCH (n:Cypher25ParityStart {runId: $runId}) "
        "RETURN n IS NOT (Cypher25ParityStart&Cypher25ParityNode), "
        "n IS NOT (Cypher25ParityStart&Cypher25Missing), "
        "n IS NOT Cypher25Missing",
        {},
    ),
    (
        "REPEATABLE ELEMENTS permits bounded relationship reuse",
        "CYPHER 25 MATCH REPEATABLE ELEMENTS p = "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{4}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p) ORDER BY a.name",
        {},
    ),
    (
        "DIFFERENT RELATIONSHIPS remains the default match mode",
        "CYPHER 25 MATCH DIFFERENT RELATIONSHIPS p = "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{4}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p)",
        {},
    ),
    (
        "DIFFERENT RELATIONSHIPS forbids reuse across comma-separated patterns",
        "CYPHER 25 MATCH DIFFERENT RELATIONSHIPS "
        "(a:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(b:Cypher25ParityCycle {runId: $runId, name: 'Y'}), "
        "(c:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(d:Cypher25ParityCycle {runId: $runId, name: 'Y'}) "
        "RETURN a.name, b.name, c.name, d.name",
        {},
    ),
    (
        "REPEATABLE ELEMENTS permits reuse across comma-separated patterns",
        "CYPHER 25 MATCH REPEATABLE ELEMENTS "
        "(a:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(b:Cypher25ParityCycle {runId: $runId, name: 'Y'}), "
        "(c:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(d:Cypher25ParityCycle {runId: $runId, name: 'Y'}) "
        "RETURN a.name, b.name, c.name, d.name",
        {},
    ),
    (
        "OPTIONAL MATCH applies relationship uniqueness across comma-separated patterns",
        "CYPHER 25 OPTIONAL MATCH "
        "(a:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(b:Cypher25ParityCycle {runId: $runId, name: 'Y'}), "
        "(c:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(d:Cypher25ParityCycle {runId: $runId, name: 'Y'}) "
        "RETURN a.name, b.name, c.name, d.name",
        {},
    ),
    (
        "Relationship uniqueness resets at the next MATCH clause",
        "CYPHER 25 MATCH "
        "(a:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(b:Cypher25ParityCycle {runId: $runId, name: 'Y'}) "
        "MATCH (c:Cypher25ParityCycle {runId: $runId, name: 'X'})-[:Cypher25ParityEdge]->"
        "(d:Cypher25ParityCycle {runId: $runId, name: 'Y'}) "
        "RETURN a.name, b.name, c.name, d.name",
        {},
    ),
    (
        "TRAIL prohibits relationship reuse within a path",
        "CYPHER 25 MATCH p = TRAIL "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{4}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p)",
        {},
    ),
    (
        "WALK alone does not override DIFFERENT RELATIONSHIPS",
        "CYPHER 25 MATCH p = WALK "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{4}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p)",
        {},
    ),
    (
        "WALK allows unbounded quantifiers when relationships remain unique",
        "CYPHER 25 MATCH p = WALK "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->+"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p) ORDER BY a.name, length(p)",
        {},
    ),
    (
        "REPEATABLE ELEMENTS WALK permits relationship and node reuse",
        "CYPHER 25 MATCH REPEATABLE ELEMENTS p = WALK "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{4}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p) ORDER BY a.name",
        {},
    ),
    (
        "ACYCLIC rejects a path that revisits its start node",
        "CYPHER 25 MATCH p = ACYCLIC "
        "(a:Cypher25ParityCycle {runId: $runId})-[:Cypher25ParityEdge]->{3}"
        "(b:Cypher25ParityCycle {runId: $runId}) "
        "RETURN a.name, b.name, length(p)",
        {},
    ),
    (
        "Unicode normalization predicates",
        'CYPHER 25 RETURN "é" IS NORMALIZED, "é" IS NOT NORMALIZED, '
        '"é" IS NFD NORMALIZED, "é" IS NFD NORMALIZED',
        {},
    ),
    (
        "GQL string and list concatenation with mixed values and null",
        "CYPHER 25 RETURN [1, null] || [2.0], ['x'] || [], "
        "'left' || 'right', 'left' || null, null || [1]",
        {},
    ),
    (
        "normalization predicates in extended simple CASE",
        'CYPHER 25 RETURN CASE "é" WHEN IS NORMALIZED THEN "nfc" '
        'WHEN IS NFD NORMALIZED THEN "nfd" ELSE "other" END, '
        'CASE "é" WHEN IS NOT NORMALIZED THEN "decomposed" ELSE "other" END, '
        'CASE "é" WHEN IS NFD NORMALIZED THEN "nfd" '
        'WHEN IS NFC NORMALIZED THEN "nfc" END',
        {},
    ),
    (
        "extended simple CASE comparator forms",
        'CYPHER 25 RETURN CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END, '
        'CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END, '
        'CASE 2 WHEN = 0, = 1, = 2 THEN "small" ELSE "large" END, '
        'CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END, '
        'CASE "abc" WHEN =~ "a.*" THEN "regex" ELSE "other" END, '
        'CASE 42 WHEN IS :: INTEGER THEN "typed-alias" ELSE "other" END, '
        'CASE "word" WHEN IS NOT :: INTEGER THEN "not-typed-alias" ELSE "other" END, '
        'CASE [1, 2] WHEN IS :: LIST<INTEGER NOT NULL> THEN "typed-list" ELSE "other" END',
        {},
    ),
    (
        "Cypher 5 canonical standard-deviation aliases",
        "CYPHER 5 UNWIND [1.0, 2.0, 3.0] AS value "
        "RETURN stDev(value), stDevP(value)",
        {},
    ),
    (
        "Cypher 25 explicit GROUP BY key and projection",
        'CYPHER 25 UNWIND [{genre: "Drama", rating: 4.0}, '
        '{genre: "Drama", rating: 5.0}, {genre: "Comedy", rating: 3.0}] AS movie '
        'RETURN movie.genre AS genre, avg(movie.rating) AS average GROUP BY genre ORDER BY genre',
        {},
    ),
    (
        "Cypher 25 GROUP BY ALL and non-aggregate distinct grouping",
        'CYPHER 25 UNWIND ["a", "a", "b"] AS value '
        'RETURN value, count(*) AS total GROUP BY ALL ORDER BY value',
        {},
    ),
    (
        "Cypher 25 explicit global GROUP BY on empty input",
        'CYPHER 25 UNWIND [] AS value '
        'RETURN count(value) AS total, 7 AS constant GROUP BY ()',
        {},
    ),
    (
        "Cypher 25 collection functions compare nested values and numeric equivalence",
        "CYPHER 25 RETURN "
        "coll.distinct([1, 1.0, null, null, [1], [1.0], {x: 1}, {x: 1.0}]), "
        "coll.indexOf([null, 1, 1.0], 1.0), coll.indexOf([1, null], null), "
        "coll.flatten([[1, [2]], [3]], 1), coll.flatten([[1, [2]], [3]], 2), "
        "coll.sort([5, 1.5, 3, 2]), coll.min([5, 1.5, 3, 2]), coll.max([5, 1.5, 3, 2])",
        {},
    ),
    (
        "Cypher 25 collection functions preserve null and empty-list semantics",
        "CYPHER 25 RETURN coll.distinct(null), coll.distinct([]), "
        "coll.flatten(null), coll.flatten([1, [2]], 0), "
        "coll.indexOf([1], null), coll.insert([1], 0, null), coll.remove([1], 0)",
        {},
    ),
    (
        "allReduce folds the accumulator before testing each item",
        "CYPHER 25 RETURN allReduce(total = 0, value IN [1, 2, 3] | "
        "total + value, total <= 6)",
        {},
    ),
    (
        "allReduce map accumulator compares adjacent values",
        "CYPHER 25 RETURN "
        "allReduce(span = {}, value IN [2, 3, 4] | "
        "{previous: span.current, current: value}, "
        "span.previous IS NULL OR span.previous < span.current), "
        "allReduce(span = {}, value IN [2, 1] | "
        "{previous: span.current, current: value}, "
        "span.previous IS NULL OR span.previous < span.current)",
        {},
    ),
    (
        "allReduce empty input is vacuously true",
        "CYPHER 25 RETURN allReduce(total = 0, value IN [] | "
        "total + value, total = 0)",
        {},
    ),
    (
        "allReduce null list returns null",
        "CYPHER 25 RETURN allReduce(total = 0, value IN null | "
        "total + value, true)",
        {},
    ),
    (
        "allReduce null initial accumulator adopts reducer type",
        "CYPHER 25 RETURN allReduce(total = null, value IN [1, 2] | "
        "value, total > 0)",
        {},
    ),
    (
        "allReduce propagates unknown when no predicate is false",
        "CYPHER 25 RETURN allReduce(total = 0, value IN [1, 2] | "
        "total + value, null)",
        {},
    ),
    (
        "allReduce false dominates an earlier unknown predicate",
        "CYPHER 25 RETURN allReduce(total = 0, value IN [1, 2] | "
        "total + value, CASE WHEN value = 1 THEN null ELSE false END)",
        {},
    ),
    (
        "concurrent transactional subquery serializes repeated imported entities with DISJOINT BY AUTO",
        "CYPHER 25 UNWIND ['A', 'A', 'B'] AS name "
        "MATCH (node:Cypher25ParityNode {runId: $runId, name: name}) "
        "CALL (node) { SET node.counter = coalesce(node.counter, 0) + 1 "
        "RETURN node.counter AS counter } "
        "IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO "
        "RETURN name, counter ORDER BY name, counter",
        {},
    ),
    (
        "eleven-segment quantified path group variables with allReduce",
        None,
        {},
    ),
    (
        "temporal constructor patterns",
        "CYPHER 25 RETURN "
        "toString(date('11/18/1986', 'MM/dd/yyyy')), "
        "toString(datetime('11/18/1986 12:34:56 +00:00', 'MM/dd/yyyy HH:mm:ss XXX')), "
        "toString(localdatetime('1986-11-18T12:34:56.123456789', \"yyyy-MM-dd'T'HH:mm:ss.SSSSSSSSS\")), "
        "toString(time('12:34:56+02:30', 'HH:mm:ssXXX')), "
        "toString(localtime('12:34:56.123456789', 'HH:mm:ss.SSSSSSSSS')), "
        "toString(time('12', 'HH')), "
        "toString(localtime('12', 'HH'))",
        {},
    ),
    (
        "temporal constructor locale week dates and redundant calendar fields",
        "CYPHER 25 RETURN "
        "toString(date('2020-W01-2', \"YYYY-'W'ww-e\")), "
        "toString(date('2020-W01-1', \"YYYY-'W'ww-e\")), "
        "toString(date('2022-W53-1', \"YYYY-'W'ww-e\")), "
        "toString(date('2020-W01-2', \"YYYY-'W'ww[-e]\")), "
        "toString(date('2019-12-30 2020 01', 'uuuu-MM-dd YYYY ww')), "
        "toString(date('2019-12-30 20 01', 'uuuu-MM-dd YY ww')), "
        "toString(date('2019-12-30 01', 'uuuu-MM-dd ww')), "
        "toString(date('10000-W01-1', \"YYYYY-'W'ww-e\")), "
        "toString(date('-00001-W01-1', \"YYYYY-'W'ww-e\")), "
        "format(date('2021-01-03'), 'YYYY-ww-e'), "
        "format(date('2024-01-02'), 'YYYYY'), "
        "format(date('+10000-01-02'), 'YYYY'), "
        "toString(datetime('2020-W01-2 12:34', \"YYYY-'W'ww-e HH:mm\"))",
        {},
    ),
    (
        "temporal constructor patterns with English day-of-week",
        "CYPHER 25 RETURN "
        "toString(date('Tue, 2024-01-02', 'EEE, yyyy-MM-dd')), "
        "toString(date('Tuesday, 2024-01-02', 'EEEE, yyyy-MM-dd')), "
        "toString(date('T, 2024-01-04', 'EEEEE, yyyy-MM-dd')), "
        "toString(date('S, 2024-01-07', 'EEEEE, yyyy-MM-dd')), "
        "toString(date('3, 2024-01-02', 'e, yyyy-MM-dd')), "
        "toString(date('03, 2024-01-02', 'ee, yyyy-MM-dd')), "
        "toString(date('Tuesday, 2024-01-02', 'cccc, yyyy-MM-dd')), "
        "toString(date('Wed, 69-01-02', 'EEE, yy-MM-dd')), "
        "format(date('2024-01-02'), 'e'), "
        "format(date('2024-01-02'), 'ee'), "
        "format(date('2024-01-02'), 'eee'), "
        "format(date('2024-01-02'), 'eeee'), "
        "format(date('2024-01-02'), 'eeeee'), "
        "format(date('2024-01-04'), 'EEEEE'), "
        "toString(datetime('Tuesday, 2024-01-02 12:34:56Z', "
        "'EEEE, yyyy-MM-dd HH:mm:ssX')), "
        "toString(localdatetime('Tue, 2024-01-02 12:34', "
        "'EEE, yyyy-MM-dd HH:mm'))",
        {},
    ),
    (
        "temporal constructor era fields and formatted calendar fields",
        "CYPHER 25 RETURN "
        "toString(date('AD 2024-01-15', 'G yyyy-MM-dd')), "
        "toString(date('Before Christ 0001-02-08', 'GGGG yyyy-MM-dd')), "
        "toString(datetime('A 2024-01-15 03:04:05Z', "
        "'GGGGG yyyy-MM-dd HH:mm:ssX')), "
        "toString(datetime('Before Christ 0001-02-08 03:04:05Z', "
        "'GGGG yyyy-MM-dd HH:mm:ssX')), "
        "toString(localdatetime('AD 2024-01-15 03:04:05', "
        "'G yyyy-MM-dd HH:mm:ss')), "
        "format(date('0000-02-08'), 'G|GGGG|GGGGG|y|u|W|F'), "
        "format(date('2024-01-07'), 'W-F')",
        {},
    ),
    (
        "quarter formatting fields",
        "CYPHER 25 RETURN "
        "format(date('2024-10-15'), 'Q|QQ|QQQ|QQQQ|QQQQQ|q|qqqqq')",
        {},
    ),
    (
        "flexible day-period formatting fields",
        "CYPHER 25 RETURN "
        "format(time('00:00'), 'B'), "
        "format(time('00:05'), 'BBBB'), "
        "format(time('09:00'), 'BBBBB'), "
        "format(time('12:00'), 'BBBBB'), "
        "format(time('19:00'), 'BBBB')",
        {},
    ),
    (
        "temporal constructor patterns with 12-hour clocks",
        "CYPHER 25 RETURN "
        "toString(datetime('2024-01-02 12:05 AM', 'yyyy-MM-dd hh:mm a')), "
        "toString(datetime('2024-01-02 11:59 PM', 'yyyy-MM-dd hh:mm a')), "
        "toString(datetime('2024-01-02 0:15 PM', 'yyyy-MM-dd K:mm a')), "
        "toString(datetime('2024-01-02 24:30', 'yyyy-MM-dd k:mm')), "
        "toString(time('12:30 PM', 'hh:mm a')), "
        "toString(time('0:30 AM', 'K:mm a')), "
        "toString(time('24:30', 'k:mm'))",
        {},
    ),
    (
        "format pad modifier enforces field width",
        "CYPHER 25 RETURN "
        "format(date('2024-01-02'), 'ppppM'), "
        "format(datetime('1986-11-18T06:04:45Z'), 'pppYY')",
        {},
    ),
    (
        "temporal format fields for milli/nano of day and nano of second",
        "CYPHER 25 RETURN "
        "format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'A'), "
        "format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'N'), "
        "format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'n')",
        {},
    ),
    (
        "format zone identifiers preserve IANA and ISO offset forms",
        "CYPHER 25 RETURN "
        "format(datetime('2024-01-02T12:00:00+01:00[Europe/Rome]'), 'VV'), "
        "format(datetime('2024-01-02T12:00:00Z'), 'VV'), "
        "format(datetime('2024-01-02T12:00:00+05:30'), 'VV'), "
        "format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzz'), "
        "format(datetime('2024-07-15T12:00:00-07:00[America/Los_Angeles]'), 'zzzz')",
        {},
    ),
    (
        "temporal constructor pad modifier",
        "CYPHER 25 RETURN "
        "toString(date('  24-01-02', 'ppppyy-MM-dd')), "
        "toString(time(' 6:04', 'ppH:mm')), "
        "toString(localdatetime('2024-01-02   6:04', 'yyyy-MM-dd pppH:mm')), "
        "toString(datetime('2024-01-02 12:34  UTC', 'yyyy-MM-dd HH:mm ppppVV'))",
        {},
    ),
    (
        "temporal constructor modified Julian day",
        "CYPHER 25 RETURN "
        "toString(date('40587', 'g')), "
        "toString(datetime('40587 12:34:56Z', 'g HH:mm:ssX')), "
        "toString(datetime('40587 12:34 Europe/Rome', 'g HH:mm VV')), "
        "toString(localdatetime('40587 12:34', 'g HH:mm')), "
        "format(date('9999-12-31'), 'g'), "
        "toString(date('2973484', 'g')), "
        "toString(datetime('2973484 12:34:56Z', 'g HH:mm:ssX')), "
        "toString(localdatetime('2973484 12:34:56', 'g HH:mm:ss'))",
        {},
    ),
    (
        "temporal constructor patterns with milli/nano of day",
        "CYPHER 25 RETURN "
        "toString(datetime('2024-01-02 45296123456789', 'yyyy-MM-dd N')), "
        "toString(localdatetime('2024-01-02 45296123', 'yyyy-MM-dd A')), "
        "toString(time('45296123', 'A')), "
        "toString(localtime('45296123456789', 'N')), "
        "toString(time('12:34:56 123456789', 'HH:mm:ss n')), "
        "toString(localtime('12:34:56.123456789 123456789', 'HH:mm:ss.SSSSSSSSS n')), "
        "toString(time('" + "0" * 11 + "45296123', 'AAAAAAAAAAAAAAAAAAA')), "
        "toString(time('" + "0" * 5 + "45296123456789', 'NNNNNNNNNNNNNNNNNNN')), "
        "toString(time('12:34:56 " + "0" * 10 + "123456789', 'HH:mm:ss nnnnnnnnnnnnnnnnnnn'))",
        {},
    ),
    (
        "GQL temporal aliases with patterns",
        "CYPHER 25 RETURN "
        "toString(zoned_datetime('1986-11-18T12:34:56Z', \"yyyy-MM-dd'T'HH:mm:ssXXX\")), "
        "toString(local_datetime('1986-11-18T12:34:56', \"yyyy-MM-dd'T'HH:mm:ss\")), "
        "toString(zoned_time('12:34:56Z', 'HH:mm:ssXXX')), "
        "toString(local_time('12:34:56', 'HH:mm:ss'))",
        {},
    ),
    (
        "temporal constructor patterns with optional sections",
        "CYPHER 25 RETURN "
        "toString(localdatetime('1986-11-18T12:34:56', \"yyyy-MM-dd'T'HH:mm:ss[.SSS]\")), "
        "toString(localdatetime('1986-11-18T12:34:56.123', \"yyyy-MM-dd'T'HH:mm:ss[.SSS]\")), "
        "toString(time('12:34', 'HH:mm[:ss]')), "
        "toString(time('12:34:56', 'HH:mm[:ss]')), "
        "toString(time('12:34:56', 'HH[:mm[:ss]]'))",
        {},
    ),
    (
        "temporal constructor patterns with named timezone IDs",
        "CYPHER 25 RETURN "
        "toString(datetime('1986-11-18 12:34:56 Europe/Rome', 'yyyy-MM-dd HH:mm:ss VV')), "
        "toString(datetime('1986-11-18 12:34:56 +01:00 Europe/Rome', 'yyyy-MM-dd HH:mm:ss XXX VV')), "
        "toString(datetime('1986-11-18 in Europe/Rome at 12:34:56', "
        "\"yyyy-MM-dd 'in' VV 'at' HH:mm:ss\")), "
        "toString(datetime('Europe/Rome@1986-11-18T12:34:56', \"VV'@'yyyy-MM-dd'T'HH:mm:ss\"))",
        {},
    ),
    (
        "temporal constructor patterns with localized timezone names",
        "CYPHER 25 RETURN "
        "toString(datetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z')), "
        "toString(datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzz')), "
        "toString(datetime('2024-01-15 12:00:00 PT', 'yyyy-MM-dd HH:mm:ss v')), "
        "toString(datetime('2024-01-15 12:00:00 Pacific Time', 'yyyy-MM-dd HH:mm:ss vvvv')), "
        "toString(datetime('2024-07-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z')), "
        "toString(datetime('2024-01-15 12:00:00 PDT', 'yyyy-MM-dd HH:mm:ss z')), "
        "toString(datetime('2024-01-15 12:00:00 CET', 'yyyy-MM-dd HH:mm:ss z')), "
        "toString(localdatetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z'))",
        {},
    ),
    (
        "temporal constructor patterns with localized time zone names",
        "CYPHER 25 RETURN "
        "toString(time('12:34:56 PST', 'HH:mm:ss z')), "
        "toString(time('12:34:56 Pacific Time', 'HH:mm:ss vvvv')), "
        "toString(localtime('12:34:56 PST', 'HH:mm:ss z')), "
        "toString(localtime('12:34:56 Pacific Time', 'HH:mm:ss vvvv'))",
        {},
    ),
    (
        "temporal constructor patterns with offset precision",
        "CYPHER 25 RETURN "
        "toString(datetime('1986-11-18 12:34:56 +01', 'yyyy-MM-dd HH:mm:ss X')), "
        "toString(datetime('1986-11-18 12:34:56 +0130', 'yyyy-MM-dd HH:mm:ss XX')), "
        "toString(datetime('1986-11-18 12:34:56 +01:30', 'yyyy-MM-dd HH:mm:ss XXX')), "
        "toString(datetime('1986-11-18 12:34:56 +013015', 'yyyy-MM-dd HH:mm:ss XXXX')), "
        "toString(datetime('1986-11-18 12:34:56 +01:30:15', 'yyyy-MM-dd HH:mm:ss XXXXX')), "
        "toString(datetime('1986-11-18 12:34:56 +0000', 'yyyy-MM-dd HH:mm:ss xxxx'))",
        {},
    ),
    (
        "temporal constructor patterns with localized and RFC-822 offsets",
        "CYPHER 25 RETURN "
        "toString(datetime('1986-11-18 12:34:56 +0130', 'yyyy-MM-dd HH:mm:ss Z')), "
        "toString(datetime('1986-11-18 12:34:56 +0130', 'yyyy-MM-dd HH:mm:ss ZZZ')), "
        "toString(datetime('1986-11-18 12:34:56 GMT+1', 'yyyy-MM-dd HH:mm:ss O')), "
        "toString(datetime('1986-11-18 12:34:56 GMT+01:02:03', 'yyyy-MM-dd HH:mm:ss O')), "
        "toString(datetime('1986-11-18 12:34:56 GMT-08:00', 'yyyy-MM-dd HH:mm:ss OOOO')), "
        "toString(datetime('1986-11-18 12:34:56 +01:30:15', 'yyyy-MM-dd HH:mm:ss ZZZZZ')), "
        "toString(datetime('1986-11-18 12:34:56 GMT+01:00 Europe/Rome', "
        "'yyyy-MM-dd HH:mm:ss ZZZZ VV')), "
        "toString(datetime('1986-11-18 12:34:56 Europe/Rome GMT+1', "
        "'yyyy-MM-dd HH:mm:ss VV O')), "
        "toString(time('12:34:56 GMT+1', 'HH:mm:ss O'))",
        {},
    ),
    (
        "temporal constructor patterns with ordinal dates",
        "CYPHER 25 RETURN "
        "toString(date('2024-060', 'yyyy-DDD')), "
        "toString(date('2024-60', 'yyyy-D')), "
        "toString(date('2024-60', 'yyyy-DD')), "
        "toString(date('2023-365', 'yyyy-DDD')), "
        "toString(datetime('2024-060 12:34:56', 'yyyy-DDD HH:mm:ss')), "
        "toString(datetime('2024-60 12:34 Europe/Rome', 'yyyy-DD HH:mm VV')), "
        "toString(localdatetime('2023-365 12:34', 'yyyy-DDD HH:mm'))",
        {},
    ),
)


def execute(driver: Any, database: str, statement: str, parameters: dict[str, Any]) -> list[tuple[Any, ...]]:
    with driver.session(database=database) as session:
        return [tuple(record.values()) for record in session.run(statement, parameters)]


def prepare(driver: Any, database: str, run_id: str) -> None:
    execute(driver, database, FIXTURE, {"runId": run_id})
    nodes = ", ".join(
        f"(long{index}:Cypher25LongQPPNode {{runId: $runId, seq: {index}}})"
        for index in range(23)
    )
    edges = ", ".join(
        f"(long{index})-[:Cypher25LongQPPHop]->(long{index + 1})"
        for index in range(22)
    )
    execute(
        driver,
        database,
        f"CYPHER 25 CREATE {nodes} CREATE {edges}",
        {"runId": run_id},
    )


def long_qpp_group_variable_query() -> str:
    pattern = ["CYPHER 25 MATCH ("]
    for segment in range(12):
        if segment:
            pattern.append(f"-[r{segment - 1}:Cypher25LongQPPHop]->")
        pattern.append(
            f"(n{segment}:Cypher25LongQPPNode {{runId: $runId}})"
        )
    pattern.append(
        "){2} RETURN size(n0), size(r0), "
        "allReduce(total = 0, node IN n0 | total + node.seq + 1, total > 0)"
    )
    return "".join(pattern)


def cleanup(driver: Any, database: str, run_id: str) -> None:
    execute(
        driver,
        database,
        "MATCH (n {runId: $runId}) DETACH DELETE n",
        {"runId": run_id},
    )


def prepare_search(driver: Any, database: str, run_id: str) -> tuple[str, str, str]:
    suffix = run_id.replace("-", "")
    label = f"Cypher25Search{suffix}"
    index = f"cypher25_search_{suffix}"
    fulltext_index = f"cypher25_search_text_{suffix}"
    try:
        execute(
            driver,
            database,
            f"CREATE VECTOR INDEX {index} FOR (n:{label}) ON (n.embedding) "
            "WITH [n.rating, n.category] "
            "OPTIONS {indexConfig: {`vector.dimensions`: 2, "
            "`vector.similarity_function`: 'cosine'}}",
            {},
        )
        execute(
            driver,
            database,
            f"CREATE (:{label} {{runId: $runId, title: 'alpha', embedding: [1.0, 0.0], rating: 1, category: 'a'}}), "
            f"(:{label} {{runId: $runId, title: 'beta', embedding: [0.8, 0.2], rating: 8, category: 'b'}}), "
            f"(:{label} {{runId: $runId, title: 'gamma', embedding: [0.0, 1.0], rating: 10, category: 'c'}})",
            {"runId": run_id},
        )
        execute(
            driver,
            database,
            f"CREATE FULLTEXT INDEX {fulltext_index} FOR (n:{label}) ON EACH [n.title]",
            {},
        )
        try:
            execute(driver, database, "CALL db.awaitIndexes(30)", {})
        except Exception:
            pass
    except Exception:
        try:
            execute(driver, database, f"DROP INDEX {index} IF EXISTS", {})
            execute(driver, database, f"DROP INDEX {fulltext_index} IF EXISTS", {})
        finally:
            cleanup(driver, database, run_id)
        raise
    return label, index, fulltext_index


def cleanup_search(driver: Any, database: str, run_id: str, index: str, fulltext_index: str) -> None:
    try:
        execute(driver, database, f"DROP INDEX {index} IF EXISTS", {})
        execute(driver, database, f"DROP INDEX {fulltext_index} IF EXISTS", {})
    finally:
        cleanup(driver, database, run_id)


def compare_case(
    neo: Any, gql: Any, neo_database: str, gql_database: str, run_id: str,
    name: str, statement: str, extra_parameters: dict[str, Any],
) -> None:
    parameters = {"runId": run_id, **extra_parameters}
    expected = execute(neo, neo_database, statement, parameters)
    actual = execute(gql, gql_database, statement, parameters)
    if expected != actual:
        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
    print(f"PASS {name}: {actual!r}")


def compare_error_case(
    neo: Any, gql: Any, neo_database: str, gql_database: str, name: str, statement: str,
    parameters: dict[str, Any] | None = None,
) -> None:
    errors = []
    parameters = parameters or {}
    for driver, database in ((neo, neo_database), (gql, gql_database)):
        try:
            execute(driver, database, statement, parameters)
        except Exception as exc:
            errors.append((
                getattr(exc, "code", None),
                getattr(exc, "gql_status", None),
                str(exc),
            ))
        else:
            errors.append((None, None, "query unexpectedly succeeded"))
    if errors[0][0] != errors[1][0] or errors[0][1] != errors[1][1] or errors[0][0] is None:
        raise AssertionError(f"{name}: Neo4j={errors[0]!r}; GrafQLite={errors[1]!r}")
    print(f"PASS {name}: {errors[0][0]} / {errors[0][1]}")


def compare_temporal_cc_rejection(
    neo: Any, gql: Any, neo_db: str, gql_db: str,
) -> None:
    """Keep the verified `cc` runtime rejection in the full Cypher 25 gate.

    The current manual lists `cc`, but Enterprise 2026.09.0 rejects both the
    constructor and formatting forms. GrafQLite follows the observed runtime
    behavior, so compare the Bolt error code and GQL status on both engines.
    """
    for name, statement in (
        (
            "temporal constructor `cc` weekday rejects unsupported width",
            "CYPHER 25 RETURN toString(date('03, 2024-01-02', 'cc, yyyy-MM-dd'))",
        ),
        (
            "temporal format `cc` weekday rejects unsupported width",
            "CYPHER 25 RETURN format(date('2024-01-02'), 'cc')",
        ),
    ):
        compare_error_case(neo, gql, neo_db, gql_db, name, statement)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument(
        "--gql-database",
        default=None,
        help="optional GrafQLite database name; omit to use the standalone endpoint's default single-file database",
    )
    parser.add_argument("--neo4j-user", default="neo4j")
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-user", default="neo4j")
    parser.add_argument("--gql-password", default="password")
    args = parser.parse_args()
    neo = GraphDatabase.driver(args.neo4j, auth=(args.neo4j_user, args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=(args.gql_user, args.gql_password))
    run_id = str(uuid.uuid4())
    neo_prepared = gql_prepared = False
    neo_search_index = gql_search_index = None
    neo_fulltext_index = gql_fulltext_index = None
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        prepare(neo, args.neo4j_database, run_id)
        neo_prepared = True
        prepare(gql, args.gql_database, run_id)
        gql_prepared = True
        compare_temporal_cc_rejection(neo, gql, args.neo4j_database, args.gql_database)
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "toString rejects a statically typed homogeneous list",
            "CYPHER 25 RETURN toString([1, 2])",
        )
        for name, statement, parameters in CASES:
            if statement is None:
                statement = long_qpp_group_variable_query()
            print(f"RUN {name}", flush=True)
            compare_case(
                neo, gql, args.neo4j_database, args.gql_database,
                run_id, name, statement, parameters,
            )
        for name, statement, parameters in (
            ("GQL concatenation rejects list and scalar", "CYPHER 25 RETURN [1] || 2", {}),
            ("GQL concatenation rejects scalar and list", "CYPHER 25 RETURN 1 || [2]", {}),
            ("GQL concatenation rejects two scalars", "CYPHER 25 RETURN 1 || 2", {}),
            ("GQL concatenation rejects parameter scalar and list", "CYPHER 25 RETURN $value || [2]", {"value": 1}),
            ("GQL concatenation rejects list and parameter scalar", "CYPHER 25 RETURN [1] || $value", {"value": 2}),
        ):
            compare_error_case(
                neo, gql, args.neo4j_database, args.gql_database, name, statement, parameters,
            )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "DISJOINT BY requires Cypher 25",
            "CYPHER 5 UNWIND [1] AS x CALL { WITH x RETURN x AS value } "
            "IN CONCURRENT TRANSACTIONS DISJOINT BY NONE RETURN value",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "duration constructor pattern requires Cypher 25",
            "CYPHER 5 RETURN duration('5 hours 6 minutes', \"h 'hours' m 'minutes'\")",
        )
        neo_search_label, neo_search_index, neo_fulltext_index = prepare_search(neo, args.neo4j_database, run_id)
        gql_search_label, gql_search_index, gql_fulltext_index = prepare_search(gql, args.gql_database, run_id)
        for name, label, index, predicate in (
            ("vector SEARCH bounded filter", neo_search_label, neo_search_index, "n.rating >= 1 AND n.rating < 10"),
            ("vector SEARCH IN filter", neo_search_label, neo_search_index, "n.rating IN [1, 8]"),
            ("vector SEARCH intersecting IN filters", neo_search_label, neo_search_index, "n.rating IN [1, 8] AND n.rating IN [8, 10]"),
        ):
            query = (
                f"CYPHER 25 MATCH (n:{label} {{runId: $runId}}) SEARCH n IN "
                f"(VECTOR INDEX {index} FOR [1.0, 0.0] WHERE {predicate} LIMIT 5) "
                "RETURN n.title ORDER BY n.title"
            )
            compare_case(
                neo, gql, args.neo4j_database, args.gql_database,
                run_id, name, query, {},
            )
        for name, query in (
            (
                "full-text SEARCH returns matching indexed entities",
                f"CYPHER 25 MATCH (n:{neo_search_label} {{runId: $runId}}) SEARCH n IN "
                f"(FULLTEXT INDEX {neo_fulltext_index} FOR 'alpha' LIMIT 5) "
                "RETURN n.title ORDER BY n.title",
            ),
            (
                "full-text SEARCH analyzer, score, and bounded top-k window",
                f"CYPHER 25 MATCH (n:{neo_search_label} {{runId: $runId}}) SEARCH n IN "
                f"(FULLTEXT INDEX {neo_fulltext_index} FOR 'alpha OR beta' "
                "WITH ANALYZER 'standard' SKIP 0 LIMIT 5) SCORE AS score "
                "RETURN n.title, score ORDER BY n.title",
            ),
        ):
            compare_case(
                neo, gql, args.neo4j_database, args.gql_database,
                run_id, name, query, {},
            )
        parameterized_fulltext = (
            f"CYPHER 25 MATCH (n:{neo_search_label} {{runId: $runId}}) SEARCH n IN "
            "(FULLTEXT INDEX $searchIndex FOR 'alpha' LIMIT 1) RETURN n.title"
        )
        try:
            execute(
                neo, args.neo4j_database, parameterized_fulltext,
                {"runId": run_id, "searchIndex": neo_fulltext_index},
            )
        except Exception as exc:
            if getattr(exc, "code", None) != "Neo.ClientError.Statement.SyntaxError":
                raise AssertionError(
                    "Neo4j parameterized FULLTEXT SEARCH index returned "
                    f"{getattr(exc, 'code', None)!r}, expected SyntaxError"
                ) from exc
        else:
            raise AssertionError("Neo4j unexpectedly accepted a parameterized FULLTEXT index name")
        parameterized_fulltext_rows = execute(
            gql, args.gql_database, parameterized_fulltext,
            {"runId": run_id, "searchIndex": neo_fulltext_index},
        )
        if parameterized_fulltext_rows != [("alpha",)]:
            raise AssertionError(
                "GrafQLite parameterized FULLTEXT SEARCH extension returned "
                f"{parameterized_fulltext_rows!r}, expected [('alpha',)]"
            )
        print(
            "VERIFIED EXTENSION parameterized FULLTEXT SEARCH index: "
            "Neo4j 2026.09 rejects the syntax; GrafQLite resolves the catalog parameter"
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "parameterized vector SEARCH index name is a syntax error",
            f"CYPHER 25 MATCH (n:{neo_search_label}) SEARCH n IN "
            "(VECTOR INDEX $searchIndex FOR [1.0, 0.0] LIMIT 1) RETURN n.title",
            {"searchIndex": neo_search_index},
        )
        invalid_search_predicates = (
            "n.rating > 0 AND n.rating >= 1",
            "n.rating = 1 AND n.rating > 0",
            "n.rating IN [1, 8] AND n.rating < 10",
            "[1, 8] IN n.rating",
        )
        for number, predicate in enumerate(invalid_search_predicates, start=1):
            for driver, label, index in (
                (neo, neo_search_label, neo_search_index),
                (gql, gql_search_label, gql_search_index),
            ):
                try:
                    execute(
                        driver,
                        args.neo4j_database if driver is neo else args.gql_database,
                        f"CYPHER 25 MATCH (n:{label}) SEARCH n IN "
                        f"(VECTOR INDEX {index} FOR [1.0, 0.0] WHERE {predicate} LIMIT 5) RETURN n",
                        {},
                    )
                except Exception as exc:
                    if getattr(exc, "code", None) != "Neo.ClientError.Statement.SyntaxError":
                        raise AssertionError(
                            f"incompatible SEARCH predicate {predicate!r} returned "
                            f"{getattr(exc, 'code', None)!r}, expected SyntaxError"
                        ) from exc
                else:
                    raise AssertionError(f"incompatible SEARCH predicate unexpectedly succeeded: {predicate}")
            print(f"PASS incompatible vector SEARCH predicate {number}: Neo.ClientError.Statement.SyntaxError")
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "INSERT rejects colon-separated labels",
            "CYPHER 25 INSERT (:Cypher25ParityNode:Cypher25ParityStart)",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "LET expressions cannot reference sibling bindings",
            "CYPHER 25 LET seed = 2, doubled = seed * 2 RETURN doubled",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "unknown timestamp type is a syntax error",
            "CYPHER 25 RETURN 1 IS :: TIMESTAMP",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "unknown localized timezone name is a syntax error",
            "CYPHER 25 RETURN datetime('2024-01-15 12:00:00 BADZONE', 'yyyy-MM-dd HH:mm:ss z')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "localdatetime rejects unknown timezone names",
            "CYPHER 25 RETURN localdatetime('2024-01-15 12:00:00 BADZONE', 'yyyy-MM-dd HH:mm:ss z')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects inconsistent day-of-week",
            "CYPHER 25 RETURN date('Monday, 2024-01-02', 'EEEE, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects inconsistent narrow day-of-week",
            "CYPHER 25 RETURN date('F, 2024-01-02', 'EEEEE, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects inconsistent week-of-month",
            "CYPHER 25 RETURN date('2024-01-16 2', 'yyyy-MM-dd W')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects nonexistent locale week 53",
            "CYPHER 25 RETURN date('2021-W53-2', \"YYYY-'W'ww-e\")",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor requires weekday for week date",
            "CYPHER 25 RETURN date('2020-W01', \"YYYY-'W'ww\")",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects an unnecessary sign at padded week-year width",
            "CYPHER 25 RETURN date('+10000-W01-1', \"YYYYY-'W'ww-e\")",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor requires present optional weekday for week date",
            "CYPHER 25 RETURN date('2020-W01', \"YYYY-'W'ww[-e]\")",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects redundant week fields that disagree",
            "CYPHER 25 RETURN date('2019-12-30 2020 02', 'uuuu-MM-dd YYYY ww')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects inconsistent day-of-week-in-month",
            "CYPHER 25 RETURN date('2024-01-16 1', 'yyyy-MM-dd F')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects era inconsistent with year-of-era",
            "CYPHER 25 RETURN date('AD 0000-01-02', 'G yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects quarter inconsistent with date",
            "CYPHER 25 RETURN date('2024-10-15 3rd quarter', 'yyyy-MM-dd QQQQ')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects out-of-range quarter",
            "CYPHER 25 RETURN date('2024 Q5', 'yyyy QQQ')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "narrow T is Thursday, not Tuesday",
            "CYPHER 25 RETURN date('T, 2024-01-02', 'EEEEE, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "narrow S is Sunday, not Saturday",
            "CYPHER 25 RETURN date('S, 2024-01-06', 'EEEEE, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "localized narrow T is Thursday, not Tuesday",
            "CYPHER 25 RETURN date('T, 2024-01-02', 'eeeee, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "standalone narrow T is Thursday, not Tuesday",
            "CYPHER 25 RETURN date('T, 2024-01-02', 'ccccc, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects inconsistent localized day-of-week",
            "CYPHER 25 RETURN date('2, 2024-01-02', 'e, yyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "format rejects over-wide day-of-week text",
            "CYPHER 25 RETURN format(date('2024-01-02'), 'EEEEEE')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "format rejects five-character zone name",
            "CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzzz')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "datetime constructor rejects five-character zone-name pattern",
            "CYPHER 25 RETURN datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzzz')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "date constructor rejects year pattern wider than 19 letters",
            "CYPHER 25 RETURN date('2024-01-02', 'yyyyyyyyyyyyyyyyyyyy-MM-dd')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "format rejects two-character flexible day period",
            "CYPHER 25 RETURN format(time('13:00'), 'BB')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "format rejects three-character flexible day period",
            "CYPHER 25 RETURN format(time('22:00'), 'BBB')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "format rejects a value wider than its pad modifier",
            "CYPHER 25 RETURN format(date('2024-01-02'), 'ppEEEE')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects a field wider than its pad modifier",
            "CYPHER 25 RETURN time('12:04', 'pH:mm')",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "temporal constructor rejects a field narrower than its pad modifier",
            "CYPHER 25 RETURN time(' 6:04', 'pppH:mm')",
        )
        for name, statement, parameters in (
            (
                "IS LABELED rejects an integer operand",
                "CYPHER 25 RETURN 1 IS LABELED Cypher25ParityNode",
                {},
            ),
            (
                "IS NOT LABELED rejects a string operand",
                "CYPHER 25 RETURN 'text' IS NOT LABELED Cypher25ParityNode",
                {},
            ),
            (
                "IS LABELED rejects a non-node parameter",
                "CYPHER 25 RETURN $entity IS LABELED Cypher25ParityNode",
                {"entity": "text"},
            ),
            (
                "CASE IS NOT LABELED rejects a scalar operand",
                "CYPHER 25 RETURN CASE 1 WHEN IS NOT LABELED Cypher25ParityNode "
                "THEN true ELSE false END",
                {},
            ),
        ):
            compare_error_case(
                neo, gql, args.neo4j_database, args.gql_database,
                name, statement, parameters,
            )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "legacy variable-length relationship inline predicate is a syntax error",
            "CYPHER 25 MATCH (a)-[rs:Cypher25ParityHop*1..2 "
            "WHERE all(r IN rs WHERE r.weight > 0)]->(b) RETURN b",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "quantified path rejects nested legacy variable-length relationship",
            "CYPHER 25 MATCH ((a:Cypher25ParityStart)-"
            "[r:Cypher25ParityHop*1..2]->(b:Cypher25ParityNode))+ RETURN a",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "selective path selector rejects multiple path patterns",
            "CYPHER 25 MATCH "
            "p = SHORTEST 1 (s:Cypher25LegacyShortestStart)-"
            "[:Cypher25LegacyShortestHop]->+(t:Cypher25LegacyShortestEnd), "
            "q = ALL SHORTEST (a:Cypher25ParityStart)-"
            "[:Cypher25ParityHop]->+(c:Cypher25ParityEnd) RETURN p, q",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "REPEATABLE ELEMENTS rejects an unbounded quantifier",
            "CYPHER 25 MATCH REPEATABLE ELEMENTS "
            "(a:Cypher25ParityCycle)-[:Cypher25ParityEdge]->+"
            "(b:Cypher25ParityCycle) RETURN a",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "REPEATABLE ELEMENTS WALK rejects an unbounded quantifier",
            "CYPHER 25 MATCH REPEATABLE ELEMENTS p = WALK "
            "(a:Cypher25ParityCycle)-[:Cypher25ParityEdge]->+"
            "(b:Cypher25ParityCycle) RETURN a",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "REPEATABLE ELEMENTS rejects an unbounded quantified-path prefix",
            "CYPHER 25 MATCH REPEATABLE ELEMENTS "
            "((a:Cypher25ParityCycle)-[:Cypher25ParityEdge]->"
            "(b:Cypher25ParityCycle))+ "
            "((b:Cypher25ParityCycle)-[:Cypher25ParityEdge]->"
            "(c:Cypher25ParityCycle)){1,2} RETURN a",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "REPEATABLE ELEMENTS rejects an unbounded relationship prefix",
            "CYPHER 25 MATCH REPEATABLE ELEMENTS "
            "(a:Cypher25ParityCycle)-[:Cypher25ParityEdge]->+"
            "(b:Cypher25ParityCycle) "
            "((b:Cypher25ParityCycle)-[:Cypher25ParityEdge]->"
            "(c:Cypher25ParityCycle)){1,2} RETURN a",
        )
        compare_error_case(
            neo, gql, args.neo4j_database, args.gql_database,
            "path modes reject legacy variable-length relationships",
            "CYPHER 25 MATCH ACYCLIC "
            "(a:Cypher25ParityCycle)-[r:Cypher25ParityEdge*1..2]->"
            "(b:Cypher25ParityCycle) RETURN a",
        )
        for width in ("O", "OOOO"):
            compare_error_case(
                neo, gql, args.neo4j_database, args.gql_database,
                f"localized timezone pattern {width} rejects UTC prefix",
                "CYPHER 25 RETURN datetime('1986-11-18 12:34:56 UTC-08:00', "
                f"'yyyy-MM-dd HH:mm:ss {width}')",
            )
        print("CYPHER 25 SYNTAX PARITY: PASS")
        return 0
    except Exception as exc:
        print(f"CYPHER 25 SYNTAX PARITY: FAIL: {exc}")
        return 1
    finally:
        if gql_prepared:
            if gql_search_index is not None:
                cleanup_search(gql, args.gql_database, run_id, gql_search_index, gql_fulltext_index)
            else:
                cleanup(gql, args.gql_database, run_id)
        if neo_prepared:
            if neo_search_index is not None:
                cleanup_search(neo, args.neo4j_database, run_id, neo_search_index, neo_fulltext_index)
            else:
                cleanup(neo, args.neo4j_database, run_id)
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
