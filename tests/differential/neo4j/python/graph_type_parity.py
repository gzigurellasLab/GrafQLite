#!/usr/bin/env python3
"""Compare documented Cypher 25 graph-type lifecycle and enforcement over Bolt."""

from __future__ import annotations

import argparse
import re
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase


fixture_prefix = ""
fixture_tokens = frozenset(
    "Person Resident Tenant KNOWS MEMBER_OF Audit Audited TypedUuid TypedUuidList Embedding "
    "TypedCollections HAS_COLLECTION IndependentKey IndependentRequired IndependentRelationshipRequired "
    "IndependentTyped IndependentRelationshipTyped InvalidTypeProbe InvalidConstraintTypeProbe "
    "InvalidUuidListProbe StandaloneUuidList Legacy City IsColonAlias IsTypedAlias Existing "
    "AuthFreshLabel AuthAdded AuthDenied AuthAddedAgain Commented Optioned OPTIONED_REL "
    "BareNodeStructuralProbe BareRelationshipStructuralProbe MissingNodeArrowProbe "
    "MissingRelationshipArrowProbe CaseProbe caseprobe UndeclaredKey".split()
)


def namespace_statement(statement: str) -> str:
    """Give every fixture label, relationship type, and named constraint a run-local name.

    This avoids fixture collisions when the parity suite runs against GrafQLite's
    single-file test database. The suite changes the current graph type, so that
    file must still be disposable.
    """
    if not fixture_prefix:
        return statement
    statement = re.sub(
        r"(?<!:):(\s*)([A-Za-z_][A-Za-z0-9_]*)",
        lambda match: ":" + match.group(1) + (
            fixture_prefix if match.group(2) in fixture_tokens else ""
        ) + match.group(2),
        statement,
    )
    return re.sub(
        r"(?i)(\bCONSTRAINT\s+)([A-Za-z_][A-Za-z0-9_]*)(?=\s+(?:FOR\b|[})]))",
        lambda match: match.group(1) + fixture_prefix + match.group(2),
        statement,
    )


def run(driver: Any, database: str, statement: str) -> tuple[bool, list[tuple[Any, ...]]]:
    try:
        with driver.session(database=database) as session:
            result = session.run(namespace_statement(statement))
            return True, [tuple(record.values()) for record in result]
    except Exception as exc:  # The oracle may use different server exception subclasses.
        code = getattr(exc, "code", None)
        if not code:
            raise
        return False, [(code, str(exc))]


def admin(driver: Any, database: str, statement: str) -> None:
    ok, rows = run(driver, database, statement)
    if not ok:
        raise RuntimeError(f"admin command failed in {database}: {statement}: {rows!r}")


def version_at_least(version: str, required: tuple[int, int, int]) -> bool:
    """Compare Neo4j's dotted numeric release version with a minimum release."""
    match = re.match(r"^(\d+)\.(\d+)(?:\.(\d+))?", version)
    if match is None:
        raise ValueError(f"unrecognized Neo4j version {version!r}")
    actual = tuple(int(part or 0) for part in match.groups())
    return actual >= required


def neo4j_version(driver: Any, database: str) -> str:
    ok, rows = run(driver, database, "CALL dbms.components() YIELD versions RETURN versions[0]")
    if not ok or not rows or not isinstance(rows[0][0], str):
        raise RuntimeError(f"could not read Neo4j server version: {rows!r}")
    return rows[0][0]


def create_database(driver: Any, database: str) -> None:
    ok, rows = run(driver, "system", f"CREATE DATABASE `{database}` WAIT")
    if not ok:
        raise RuntimeError(f"could not create isolated graph-type database {database}: {rows!r}")


def drop_database(driver: Any, database: str) -> None:
    ok, rows = run(driver, "system", f"DROP DATABASE `{database}` DESTROY DATA WAIT")
    if not ok:
        raise RuntimeError(f"could not remove isolated graph-type database {database}: {rows!r}")


def compare_case(
    neo: Any,
    gql: Any,
    neo_db: str,
    gql_db: str,
    name: str,
    statement: str,
    want: bool,
    *,
    exact_error_message: bool = False,
) -> None:
    neo_ok, neo_rows = run(neo, neo_db, statement)
    gql_ok, gql_rows = run(gql, gql_db, statement)
    if neo_ok != want or gql_ok != want:
        raise AssertionError(
            f"{name}: expected success={want}; Neo4j success={neo_ok}, result={neo_rows!r}; "
            f"GrafQLite success={gql_ok}, result={gql_rows!r}; statement={statement}"
        )
    if not neo_ok:
        neo_code = neo_rows[0][0] if neo_rows and neo_rows[0] else None
        gql_code = gql_rows[0][0] if gql_rows and gql_rows[0] else None
        same_syntax_error = (
            is_syntax_error_code(neo_code)
            and is_syntax_error_code(gql_code)
            and canonicalize_error_message(neo_rows[0][1]) == canonicalize_error_message(gql_rows[0][1])
        )
        if neo_code != gql_code and not same_syntax_error:
            raise AssertionError(
                f"{name}: Neo4j error={neo_rows[0]!r}; GrafQLite error={gql_rows[0]!r}; "
                f"statement={statement}"
            )
        if exact_error_message and canonicalize_error_message(neo_rows[0][1]) != canonicalize_error_message(gql_rows[0][1]):
            raise AssertionError(
                f"{name}: exact error messages differ; Neo4j={neo_rows[0]!r}; "
                f"GrafQLite={gql_rows[0]!r}; statement={statement}"
            )
    elif name == "show graph type":
        if len(neo_rows) != len(gql_rows):
            raise AssertionError(f"{name}: Neo4j rows={neo_rows!r}; GrafQLite rows={gql_rows!r}")
    elif name == "show node and relationship constraints with their individual REQUIRE options":
        key = lambda row: (str(row[0]), str(row[2]), str(row[1]))
        if sorted(neo_rows, key=key) != sorted(gql_rows, key=key):
            raise AssertionError(f"{name}: Neo4j rows={neo_rows!r}; GrafQLite rows={gql_rows!r}")
    elif name in {"show graph-type virtual nodes", "show graph-type virtual relationships", "filter graph-type virtual SHOW without an explicit YIELD"}:
        if normalize_virtual_rows(neo_rows) != normalize_virtual_rows(gql_rows):
            raise AssertionError(f"{name}: Neo4j rows={neo_rows!r}; GrafQLite rows={gql_rows!r}")
    elif neo_rows != gql_rows:
        raise AssertionError(f"{name}: Neo4j rows={neo_rows!r}; GrafQLite rows={gql_rows!r}")
    outcome = "success" if neo_ok else f"error={neo_rows[0][0]}"
    print(f"PASS {name}: {outcome}")


def is_syntax_error_code(code: Any) -> bool:
    """Recognize equivalent syntax-error envelopes across Neo4j/GQLSTATUS."""
    value = str(code)
    return "SyntaxError" in value or value in {"42001", "50N11"}


def normalize_virtual_rows(rows: list[tuple[Any, ...]]) -> list[tuple[Any, ...]]:
    """Compare virtual graph values without depending on storage-local entity IDs."""

    def normalize(value: Any) -> Any:
        if hasattr(value, "labels") and hasattr(value, "items"):
            props = dict(value.items())
            if isinstance(props.get("constraints"), list):
                props["constraints"] = sorted(props["constraints"])
            return ("node", tuple(sorted(value.labels)), normalize(props))
        if hasattr(value, "type") and hasattr(value, "nodes") and hasattr(value, "items"):
            props = dict(value.items())
            if isinstance(props.get("constraints"), list):
                props["constraints"] = sorted(props["constraints"])
            return ("relationship", value.type, tuple(normalize(node) for node in value.nodes), normalize(props))
        if isinstance(value, dict):
            return tuple(sorted((key, normalize(item)) for key, item in value.items()))
        if isinstance(value, (list, tuple)):
            return tuple(normalize(item) for item in value)
        return value

    return [tuple(normalize(value) for value in row) for row in rows]


def canonicalize_error_message(message: str) -> str:
    # Entity IDs are storage-local; compare the diagnostic text without
    # requiring Neo4j and GrafQLite to allocate the same numeric IDs. Bolt's
    # message and GQL status description use different entity-name casing and
    # spacing, so normalize both forms.
    return re.sub(
        r"(?i)\b(node|relationship)\s*\(\d+\)",
        lambda match: match.group(1).title() + "(<id>)",
        message,
    )


def exercise(neo: Any, gql: Any, neo_db: str, gql_db: str) -> None:
    cases = (
        (
            "set node and relationship graph types",
            """CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
                 (p:Person => :Resident {name :: STRING NOT NULL}),
                 (t:Tenant => {tenantId :: STRING, shard :: INTEGER})
                   REQUIRE (t.tenantId, t.shard) IS KEY,
                 (:Person)-[:KNOWS => {since :: INTEGER NOT NULL}]->(:Person),
                 (:Tenant)-[member:MEMBER_OF => {id :: INTEGER IS KEY}]->(:Person),
                 (:Audit => :Audited {id :: INTEGER}),
                 (:TypedUuid => {value :: UUID}),
                 (:TypedUuidList => {values :: LIST<UUID NOT NULL>}),
                 (:Embedding => {value :: VECTOR<FLOAT32>(2)}),
                 (:TypedCollections => {numbers :: LIST<INTEGER NOT NULL>, listVariants :: LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>, scalar :: INTEGER | FLOAT}),
                 (:TypedCollections)-[:HAS_COLLECTION => {weights :: LIST<FLOAT NOT NULL>, scalar :: INTEGER | FLOAT}]->(:TypedCollections),
                 CONSTRAINT audit_id FOR (a:Audited) REQUIRE a.id IS UNIQUE
               }""",
            True,
        ),
        (
            "add graph-type label differing only by case",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:caseprobe => {name :: INTEGER NOT NULL}) }",
            True,
        ),
        (
            "enforce graph-type labels with distinct case",
            "CYPHER 25 CREATE (:CaseProbe {Name: 'Upper'}), (:caseprobe {name: 7})",
            True,
        ),
        (
            "reject wrong-case graph-type element DROP",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:CASEPROBE =>) }",
            False,
        ),
        (
            "drop exact-case graph-type element without removing its case-distinct peer",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:caseprobe =>) }",
            True,
        ),
        (
            "preserve the case-distinct graph-type peer after DROP",
            "CYPHER 25 CREATE (:CaseProbe {Name: 'Still typed'})",
            True,
        ),
        (
            "add repeated node and relationship REQUIRE clauses with separate OPTIONS maps",
            """CYPHER 25 ALTER CURRENT GRAPH TYPE ADD {
                 (optioned:Optioned => {id :: INTEGER, name :: STRING})
                   REQUIRE optioned.id IS NODE KEY OPTIONS {indexConfig: {}}
                   REQUIRE optioned.name IS NODE UNIQUE OPTIONS {indexConfig: {}},
                 (:Optioned)-[optionedRel:OPTIONED_REL => {id :: INTEGER, name :: STRING}]->(:Optioned)
                   REQUIRE optionedRel.id IS RELATIONSHIP KEY OPTIONS {indexConfig: {}}
                   REQUIRE optionedRel.name IS RELATIONSHIP UNIQUE OPTIONS {indexConfig: {}}
               }""",
            True,
        ),
        (
            "create values under separately optioned node requirements",
            "CYPHER 25 CREATE (:Optioned {id: 1, name: 'first'}), (:Optioned {id: 2, name: 'second'})",
            True,
        ),
        (
            "reject duplicate node key under repeated REQUIRE options",
            "CYPHER 25 CREATE (:Optioned {id: 1, name: 'third'})",
            False,
        ),
        (
            "reject duplicate node uniqueness under repeated REQUIRE options",
            "CYPHER 25 CREATE (:Optioned {id: 3, name: 'first'})",
            False,
        ),
        (
            "create relationship under separately optioned relationship requirements",
            "CYPHER 25 MATCH (a:Optioned {id: 1}), (b:Optioned {id: 2}) CREATE (a)-[:OPTIONED_REL {id: 1, name: 'first-link'}]->(b)",
            True,
        ),
        (
            "reject duplicate relationship key under repeated REQUIRE options",
            "CYPHER 25 MATCH (a:Optioned {id: 1}), (b:Optioned {id: 2}) CREATE (a)-[:OPTIONED_REL {id: 1, name: 'second-link'}]->(b)",
            False,
        ),
        (
            "reject duplicate relationship uniqueness under repeated REQUIRE options",
            "CYPHER 25 MATCH (a:Optioned {id: 1}), (b:Optioned {id: 2}) CREATE (a)-[:OPTIONED_REL {id: 2, name: 'first-link'}]->(b)",
            False,
        ),
        (
            "show node and relationship constraints with their individual REQUIRE options",
            f"""CYPHER 25 SHOW CONSTRAINTS
               YIELD type, labelsOrTypes, properties, options
               WHERE type IN ['NODE_KEY', 'NODE_PROPERTY_UNIQUENESS',
                              'RELATIONSHIP_KEY', 'RELATIONSHIP_PROPERTY_UNIQUENESS']
                 AND ('{fixture_prefix}Optioned' IN labelsOrTypes
                      OR '{fixture_prefix}OPTIONED_REL' IN labelsOrTypes)
               RETURN type, labelsOrTypes, properties, options
               ORDER BY type, properties""",
            True,
        ),
        (
            "continue graph-type SHOW after wildcard YIELD",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * RETURN count(*)",
            True,
        ),
        (
            "filter graph-type SHOW without an explicit YIELD",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Person'",
            True,
        ),
        (
            "filter graph-type virtual SHOW without an explicit YIELD",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) > 0",
            True,
        ),
        (
            "continue graph-type SHOW into a MATCH clause",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification MATCH (n:Person) "
            "RETURN specification, count(n)",
            True,
        ),
        (
            "continue graph-type virtual SHOW after wildcard YIELD",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD * RETURN count(*)",
            True,
        ),
        (
            "continue graph-type virtual SHOW into a MATCH clause",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes "
            "UNWIND nodes AS node MATCH (person:Person) "
            "RETURN node.name, count(person) ORDER BY node.name",
            True,
        ),
        (
            "filter graph-type SHOW wildcard before continuation",
            "CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * WHERE specification <> '' RETURN count(*)",
            True,
        ),
        ("ADD element type with a REQUIRE key outside its property map", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (u:UndeclaredKey => {name :: STRING}) REQUIRE (u.tenantId, u.code) IS KEY }", True),
        ("create element type value satisfying an undeclared composite key", "CYPHER 25 CREATE (:UndeclaredKey {name: 'Valid', tenantId: 'acme', code: 'A-1'})", True),
        ("reject element type value missing an undeclared composite key field", "CYPHER 25 CREATE (:UndeclaredKey {name: 'Missing', tenantId: 'acme'})", False),
        ("reject duplicate undeclared composite key fields", "CYPHER 25 CREATE (:UndeclaredKey {name: 'Duplicate', tenantId: 'acme', code: 'A-1'})", False),
        ("create independent key before its element type", "CYPHER 25 CREATE CONSTRAINT independent_key FOR (n:IndependentKey) REQUIRE n.code IS KEY", True),
        ("ADD element type over pre-existing key", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:IndependentKey => {code :: STRING, title :: STRING NOT NULL}) }", True),
        ("write valid value under pre-existing key and added element", "CYPHER 25 CREATE (:IndependentKey {code: 'A-1', title: 'Alpha'})", True),
        ("pre-existing key remains enforced after element ADD", "CYPHER 25 CREATE (:IndependentKey {code: 'A-1', title: 'Duplicate'})", False),
        ("create independent existence constraint before its element type", "CYPHER 25 CREATE CONSTRAINT independent_required FOR (n:IndependentRequired) REQUIRE n.code IS NOT NULL", True),
        ("reject ADD element type over pre-existing existence constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:IndependentRequired => {code :: STRING}) }", False),
        ("create independent relationship existence constraint before its element type", "CYPHER 25 CREATE CONSTRAINT independent_relationship_required FOR ()-[r:IndependentRelationshipRequired]-() REQUIRE r.code IS NOT NULL", True),
        ("reject ADD relationship element over pre-existing existence constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:IndependentRelationshipRequired => {code :: STRING}]->() }", False),
        ("create independent property-type constraint before its element type", "CYPHER 25 CREATE CONSTRAINT independent_type FOR (n:IndependentTyped) REQUIRE n.code IS :: STRING", True),
        ("reject ADD element type over pre-existing property-type constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:IndependentTyped => {code :: STRING}) }", False),
        ("create independent relationship property-type constraint before its element type", "CYPHER 25 CREATE CONSTRAINT independent_relationship_type FOR ()-[r:IndependentRelationshipTyped]-() REQUIRE r.code IS :: STRING", True),
        ("reject ADD relationship element over pre-existing property-type constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:IndependentRelationshipTyped => {code :: STRING}]->() }", False),
        (
            "reject partial full node-element DROP",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person => :Resident) }",
            False,
        ),
        (
            "reject mismatched full relationship-element DROP",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person)-[:KNOWS => {since :: STRING NOT NULL}]->(:Person) }",
            False,
        ),
        (
            "show graph-type virtual nodes",
            """CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
               UNWIND nodes AS n
               WITH n, properties(n) AS props
               RETURN labels(n), props
               ORDER BY props.label""",
            True,
        ),
        (
            "show graph-type virtual relationships",
            """CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD relationships
               UNWIND relationships AS r
               WITH r, properties(r) AS props
               RETURN type(r), props,
                      labels(startNode(r)), labels(endNode(r))
               ORDER BY type(r), props.relationshipType,
                        labels(startNode(r)), labels(endNode(r))""",
            True,
        ),
        ("create valid typed graph", "CYPHER 25 CREATE (:Person:Resident {name: 'Ada'})-[:KNOWS {since: 1}]->(:Person:Resident {name: 'Lin'})", True),
        ("add named uniqueness constraint on identifying node label", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT person_name_unique FOR (p:Person) REQUIRE p.name IS NODE UNIQUE }", True),
        ("reject duplicate value under identifying node-label constraint", "CYPHER 25 CREATE (:Person:Resident {name: 'Ada'})", False),
        ("drop identifying node-label constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT person_name_unique }", True),
        ("add named uniqueness constraint on identifying relationship type", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT knows_since_unique FOR ()-[r:KNOWS =>]->() REQUIRE r.since IS RELATIONSHIP UNIQUE }", True),
        ("reject duplicate value under identifying relationship-type constraint", "CYPHER 25 MATCH (a:Person {name: 'Ada'}), (b:Person {name: 'Lin'}) CREATE (a)-[:KNOWS {since: 1}]->(b)", False),
        ("drop identifying relationship-type constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT knows_since_unique }", True),
        ("read valid typed graph", "CYPHER 25 MATCH (p:Person) RETURN count(p)", True),
        (
            "reject dropping a node element referenced by a relationship element",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person =>) }",
            False,
        ),
        ("create valid composite node and relationship keys", "CYPHER 25 CREATE (:Tenant {tenantId: 'acme', shard: 1})-[:MEMBER_OF {id: 1}]->(:Person:Resident {name: 'Mira'})", True),
        ("read composite-key graph", "CYPHER 25 MATCH (t:Tenant)-[r:MEMBER_OF]->(p:Person) RETURN t.tenantId, r.id, p.name ORDER BY t.tenantId", True),
        ("create valid UUID property", "CYPHER 25 CREATE (:TypedUuid {value: uuid()})", True),
        ("reject string for UUID property", "CYPHER 25 CREATE (:TypedUuid {value: '550e8400-e29b-41d4-a716-446655440000'})", False),
        ("create valid UUID list property", "CYPHER 25 CREATE (:TypedUuidList {values: [uuid('550e8400-e29b-41d4-a716-446655440000'), uuid('550e8400-e29b-41d4-a716-446655440001')]})", True),
        ("reject string members from UUID list property", "CYPHER 25 CREATE (:TypedUuidList {values: ['not-a-uuid', 'also-not-a-uuid']})", False),
        ("create standalone UUID-list property constraint", "CYPHER 25 CREATE CONSTRAINT standalone_uuid_list FOR (n:StandaloneUuidList) REQUIRE n.values IS :: LIST<UUID NOT NULL>", True),
        ("write valid standalone UUID list", "CYPHER 25 CREATE (:StandaloneUuidList {values: [uuid('550e8400-e29b-41d4-a716-446655440000'), uuid('550e8400-e29b-41d4-a716-446655440001')]})", True),
        ("reject strings under standalone UUID-list constraint", "CYPHER 25 CREATE (:StandaloneUuidList {values: ['not-a-uuid', 'also-not-a-uuid']})", False),
        ("reject unknown graph property type with syntax error", "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:InvalidTypeProbe => {value :: FROBNICATE}) }", False),
        ("reject node element without implied labels or properties", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:BareNodeStructuralProbe) }", False),
        ("reject node element with empty property map", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:BareNodeStructuralProbe {}) }", False),
        ("reject node element without => or IMPLIES", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:MissingNodeArrowProbe {value :: INTEGER}) }", False),
        ("reject relationship element without typed endpoints or properties", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:BareRelationshipStructuralProbe]->() }", False),
        ("reject relationship element with empty property map", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:BareRelationshipStructuralProbe {}]->() }", False),
        ("reject relationship element without => or IMPLIES", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:MissingRelationshipArrowProbe {value :: INTEGER}]->() }", False),
        ("reject unknown standalone constraint type with syntax error", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT invalid_type FOR (n:InvalidConstraintTypeProbe) REQUIRE n.value IS :: FROBNICATE }", False),
        ("reject nullable UUID list constraint type with syntax error", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT invalid_uuid_list FOR (n:InvalidUuidListProbe) REQUIRE n.value IS :: LIST<UUID> }", False),
        ("create valid vector property", "CYPHER 25 CREATE (:Embedding {value: vector([1.0, 2.0], 2, FLOAT32)})", True),
        ("reject wrong vector dimension", "CYPHER 25 CREATE (:Embedding {value: vector([1.0], 1, FLOAT32)})", False),
        ("create list and closed-union node values", "CYPHER 25 CREATE (:TypedCollections {numbers: [1, 2], scalar: 1}), (:TypedCollections {numbers: [], scalar: 2.5})", True),
        ("create integer list under closed-union list property type", "CYPHER 25 CREATE (:TypedCollections {listVariants: [1, 2, 3]})", True),
        ("create string list under closed-union list property type", "CYPHER 25 CREATE (:TypedCollections {listVariants: ['one', 'two']})", True),
        ("reject heterogeneous list under closed-union list property type", "CYPHER 25 CREATE (:TypedCollections {listVariants: [1, 'two']})", False),
        ("reject wrong list member type", "CYPHER 25 CREATE (:TypedCollections {numbers: ['one'], scalar: 1})", False),
        ("reject value outside closed union", "CYPHER 25 CREATE (:TypedCollections {numbers: [1], scalar: 'one'})", False),
        ("create list and closed-union relationship values", "CYPHER 25 MATCH (a:TypedCollections), (b:TypedCollections) WHERE a.scalar = 1 AND b.scalar = 2.5 CREATE (a)-[:HAS_COLLECTION {weights: [1.0, 2.0], scalar: 1}]->(b)", True),
        ("reject wrong relationship list member type", "CYPHER 25 MATCH (a:TypedCollections), (b:TypedCollections) WHERE a.scalar = 1 AND b.scalar = 2.5 CREATE (a)-[:HAS_COLLECTION {weights: ['bad'], scalar: 1}]->(b)", False),
        ("reject updating list to wrong member type", "CYPHER 25 MATCH (n:TypedCollections) SET n.numbers = ['bad']", False),
        ("reject missing composite node-key property", "CYPHER 25 CREATE (:Tenant {tenantId: 'missing-shard'})", False),
        ("reject duplicate composite node key", "CYPHER 25 CREATE (:Tenant {tenantId: 'acme', shard: 1})", False),
        ("reject duplicate relationship key", "CYPHER 25 CREATE (:Tenant {tenantId: 'beta', shard: 1})-[:MEMBER_OF {id: 7}]->(:Person:Resident {name: 'B'}), (:Tenant {tenantId: 'gamma', shard: 1})-[:MEMBER_OF {id: 7}]->(:Person:Resident {name: 'C'})", False),
        ("create non-identifying unique property", "CYPHER 25 CREATE (:Audit:Audited {id: 9})", True),
        ("reject duplicate non-identifying unique property", "CYPHER 25 CREATE (:Audit:Audited {id: 9})", False),
        ("drop named non-identifying constraint", "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT audit_id }", True),
        ("enforcement removed with named constraint", "CYPHER 25 CREATE (:Audit:Audited {id: 9})", True),
        (
            "drop exact full relationship element definition",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person)-[:KNOWS => {since :: INTEGER NOT NULL}]->(:Person) }",
            True,
        ),
        (
            "restore dropped full relationship element definition",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Person)-[:KNOWS => {since :: INTEGER NOT NULL}]->(:Person) }",
            True,
        ),
        ("reject missing implied label", "CYPHER 25 CREATE (:Person {name: 'missing label'})", False),
        ("reject missing required property", "CYPHER 25 CREATE (:Person:Resident {})", False),
        ("reject wrong property type", "CYPHER 25 CREATE (:Person:Resident {name: 17})", False),
        ("reject wrong relationship property type", "CYPHER 25 MATCH (a:Person)-[r:KNOWS]->(b:Person) DELETE r CREATE (a)-[:KNOWS {since: 'wrong'}]->(b)", False),
        ("show graph type", "CYPHER 25 SHOW CURRENT GRAPH TYPE", True),
        ("add node element type", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:City => {name :: STRING NOT NULL}) }", True),
        ("create added node type", "CYPHER 25 CREATE (:City {name: 'Paris'})", True),
        (
            "alter existing node element type",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => :Resident {name :: STRING NOT NULL, age :: INTEGER}) }",
            True,
        ),
        (
            "reject IS UNIQUE constraint inside graph-type ALTER with exact error parity",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS UNIQUE}) }",
            False,
        ),
        (
            "reject partial node-element DROP with exact error parity",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person => :Resident) }",
            False,
        ),
        ("enforce altered property type", "CYPHER 25 CREATE (:Person:Resident {name: 'Ada', age: 'old'})", False),
        ("reject altering element with inline key", "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS KEY}) }", False),
        ("reject duplicate element in ADD", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Person => {name :: STRING}) }", False),
        ("drop node element type", "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:City =>) }", True),
        (
            "set graph type with interstitial Cypher comments",
            """CYPHER 25 /* version */ ALTER /* command */ CURRENT GRAPH TYPE SET {
                 // comments are valid between graph-type tokens
                 (:Commented => {url :: STRING /* property */})
               } // trailing comment""",
            True,
        ),
        (
            "create valid value under commented graph type",
            "CYPHER 25 CREATE (:Commented {url: 'https://example.test/a/*literal*/'})",
            True,
        ),
        (
            "reject wrong type under commented graph type",
            "CYPHER 25 CREATE (:Commented {url: 42})",
            False,
        ),
        ("empty SET clears graph type", "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { }", True),
        ("graph type enforcement removed by SET", "CYPHER 25 CREATE (:Person {name: 17})", True),
        ("read graph after empty SET", "CYPHER 25 MATCH (p:Person) RETURN count(p)", True),
    )
    rejected_ddl_catalog = None
    for name, statement, want in cases:
        if name in {
            "reject ADD element type over pre-existing existence constraint",
            "reject ADD relationship element over pre-existing existence constraint",
            "reject ADD element type over pre-existing property-type constraint",
            "reject ADD relationship element over pre-existing property-type constraint",
            "reject dropping a node element referenced by a relationship element",
            "reject node element without implied labels or properties",
            "reject node element with empty property map",
            "reject relationship element without typed endpoints or properties",
            "reject relationship element with empty property map",
        }:
            rejected_ddl_catalog = []
            for driver, database in ((neo, neo_db), (gql, gql_db)):
                ok, rows = run(driver, database, "CYPHER 25 SHOW CURRENT GRAPH TYPE")
                if not ok:
                    raise AssertionError(f"could not snapshot graph type before failed graph-type DDL: {rows!r}")
                rejected_ddl_catalog.append(rows)
        compare_case(
            neo, gql, neo_db, gql_db, name, statement, want,
            exact_error_message=name in {
                "reject IS UNIQUE constraint inside graph-type ALTER with exact error parity",
                "reject partial node-element DROP with exact error parity",
                "reject mismatched full relationship-element DROP",
                "reject wrong property type",
                "reject wrong relationship property type",
                "reject ADD element type over pre-existing existence constraint",
                "reject ADD relationship element over pre-existing existence constraint",
                "reject ADD element type over pre-existing property-type constraint",
                "reject ADD relationship element over pre-existing property-type constraint",
                "reject dropping a node element referenced by a relationship element",
                "reject unknown graph property type with syntax error",
                "reject node element without implied labels or properties",
                "reject node element with empty property map",
                "reject node element without => or IMPLIES",
                "reject relationship element without typed endpoints or properties",
                "reject relationship element with empty property map",
                "reject relationship element without => or IMPLIES",
                "reject unknown standalone constraint type with syntax error",
                "reject nullable UUID list constraint type with syntax error",
            },
        )
        if name in {
            "reject ADD element type over pre-existing existence constraint",
            "reject ADD relationship element over pre-existing existence constraint",
            "reject ADD element type over pre-existing property-type constraint",
            "reject ADD relationship element over pre-existing property-type constraint",
            "reject dropping a node element referenced by a relationship element",
            "reject node element without implied labels or properties",
            "reject node element with empty property map",
            "reject relationship element without typed endpoints or properties",
            "reject relationship element with empty property map",
        }:
            for (driver, database), before in zip(((neo, neo_db), (gql, gql_db)), rejected_ddl_catalog):
                ok, after = run(driver, database, "CYPHER 25 SHOW CURRENT GRAPH TYPE")
                if not ok or after != before:
                    raise AssertionError(
                        f"rejected graph-type DDL changed catalog in {database}: before={before!r}, after={after!r}"
                    )

    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "create duplicate data outside open graph type",
        "CYPHER 25 CREATE (:Legacy {name: 'duplicate'}), (:Legacy {name: 'duplicate'})",
        True,
    )
    before_specs = []
    for driver, database in ((neo, neo_db), (gql, gql_db)):
        ok, rows = run(driver, database, "CYPHER 25 SHOW CURRENT GRAPH TYPE")
        if not ok:
            raise AssertionError(f"could not read graph type before rejected ADD: {rows!r}")
        before_specs.append(rows)

    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "reject ADD uniqueness constraint violated by existing data",
        "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT legacy_name FOR (n:Legacy) REQUIRE n.name IS UNIQUE }",
        False,
    )
    for (driver, database), before in zip(((neo, neo_db), (gql, gql_db)), before_specs):
        ok, after = run(driver, database, "CYPHER 25 SHOW CURRENT GRAPH TYPE")
        if not ok or after != before:
            raise AssertionError(
                f"failed graph-type ADD changed the catalog in {database}: before={before!r}, after={after!r}"
            )


def exercise_documented_type_synonyms(
    neo: Any, gql: Any, neo_db: str, gql_db: str, *, require_neo4j_support: bool
) -> None:
    """Compare property-type aliases, requiring current Neo4j releases to accept them."""
    variants = (
        ("IS ::", "IsColonAlias", "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:IsColonAlias => {value IS :: STRING NOT NULL}) }"),
        ("IS TYPED", "IsTypedAlias", "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:IsTypedAlias => {value IS TYPED STRING NOT NULL}) }"),
    )
    for name, label, statement in variants:
        neo_ok, neo_rows = run(neo, neo_db, statement)
        gql_ok, gql_rows = run(gql, gql_db, statement)
        if not gql_ok:
            raise AssertionError(f"GrafQLite rejected documented graph-type {name} syntax: {gql_rows!r}")
        if not neo_ok:
            neo_code = neo_rows[0][0] if neo_rows and neo_rows[0] else None
            if require_neo4j_support or neo_code != "Neo.ClientError.Statement.SyntaxError":
                raise AssertionError(f"Neo4j rejected graph-type {name} with unexpected error: {neo_rows!r}")
            print(f"KNOWN VERSION BOUNDARY {name}: Neo4j {neo4j_version(neo, neo_db)} returns SyntaxError; GrafQLite accepts")
        else:
            print(f"PASS graph-type {name} syntax accepted by both engines")

        valid_write = f"CYPHER 25 CREATE (:{label} {{value: 'valid'}})"
        invalid_write = f"CYPHER 25 CREATE (:{label} {{value: 17}})"
        if neo_ok:
            compare_case(neo, gql, neo_db, gql_db, f"{name} valid value enforcement", valid_write, True)
            compare_case(neo, gql, neo_db, gql_db, f"{name} invalid value enforcement", invalid_write, False)
            print(f"PASS graph-type {name} syntax and value enforcement on both engines")
        else:
            valid, rows = run(gql, gql_db, valid_write)
            if not valid:
                raise AssertionError(f"GrafQLite rejected valid value under {name} graph type: {rows!r}")
            invalid, rows = run(gql, gql_db, invalid_write)
            code = rows[0][0] if rows and rows[0] else None
            if invalid or code != "Neo.ClientError.Schema.ConstraintValidationFailed":
                raise AssertionError(f"GrafQLite failed to enforce {name} graph-type value: {rows!r}")
            print(f"PASS local graph-type {name} value enforcement: {code}")

    for driver, database in ((neo, neo_db), (gql, gql_db)):
        ok, rows = run(driver, database, "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { }")
        if not ok:
            raise AssertionError(f"could not clear graph type after synonym checks in {database}: {rows!r}")


def exercise_documented_is_implies_grammar(
    neo: Any, gql: Any, neo_db: str, gql_db: str, *, require_neo4j_support: bool
) -> None:
    """Compare graph-type aliases, requiring current Neo4j releases to accept them."""
    implies_person = f"{fixture_prefix}ImpliesOnlyPerson"
    implies_resident = f"{fixture_prefix}ImpliesOnlyResident"
    implies_employee = f"{fixture_prefix}ImpliesOnlyEmployee"
    implies_company = f"{fixture_prefix}ImpliesOnlyCompany"
    implies_relationship = f"{fixture_prefix}IMPLIES_ONLY_EMPLOYED_BY"
    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "graph-type IMPLIES declarations",
        f"""CYPHER 25 ALTER CURRENT GRAPH TYPE SET {{
            (:{implies_person} IMPLIES :{implies_resident}&{implies_employee} {{name :: STRING NOT NULL}}),
            (:{implies_company} => {{name :: STRING NOT NULL}}),
            (:{implies_person})-[:{implies_relationship} IMPLIES {{since :: DATE NOT NULL}}]->(:{implies_company})
        }}""",
        True,
    )
    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "graph-type IMPLIES valid node and relationship write",
        f"""CYPHER 25 CREATE (:{implies_person}:{implies_resident}:{implies_employee} {{name: 'Ada'}})
           -[:{implies_relationship} {{since: date('2026-01-01')}}]->(:{implies_company} {{name: 'Acme'}})""",
        True,
    )
    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "graph-type IMPLIES enforces implied labels",
        f"CYPHER 25 CREATE (:{implies_person}:{implies_resident} {{name: 'missing implied label'}})",
        False,
    )
    compare_case(
        neo,
        gql,
        neo_db,
        gql_db,
        "graph-type IMPLIES enforces relationship property types",
        f"""CYPHER 25 MATCH (a:{implies_person}), (b:{implies_company})
           CREATE (a)-[:{implies_relationship} {{since: 'not a date'}}]->(b)""",
        False,
    )

    person = f"{fixture_prefix}ImpliesPerson"
    resident = f"{fixture_prefix}ImpliesResident"
    employee = f"{fixture_prefix}ImpliesEmployee"
    company = f"{fixture_prefix}ImpliesCompany"
    relationship = f"{fixture_prefix}IMPLIES_EMPLOYED_BY"
    declaration = f"""CYPHER 25 ALTER CURRENT GRAPH TYPE SET {{
        (person IS {person} IMPLIES IS {resident}&:{employee} {{name :: STRING NOT NULL}}),
        (company IS {company} => {{name :: STRING NOT NULL}}),
        (person)-[employment IS {relationship} IMPLIES {{since :: DATE NOT NULL}}]->(company)
    }}"""
    neo_ok, neo_rows = run(neo, neo_db, declaration)
    gql_ok, gql_rows = run(gql, gql_db, declaration)
    if not gql_ok:
        raise AssertionError(f"GrafQLite rejected documented IS/IMPLIES graph-type syntax: {gql_rows!r}")
    neo_code = neo_rows[0][0] if neo_rows and neo_rows[0] else None
    if neo_ok:
        print("PASS graph-type IS/IMPLIES declarations: accepted by both engines")
    elif neo_code == "Neo.ClientError.Statement.SyntaxError":
        if require_neo4j_support:
            raise AssertionError(f"current Neo4j release rejected documented IS/IMPLIES grammar: {neo_rows!r}")
        print(f"KNOWN VERSION BOUNDARY graph-type IS/IMPLIES: Neo4j {neo4j_version(neo, neo_db)} returns SyntaxError; GrafQLite accepts")
    else:
        raise AssertionError(f"Neo4j rejected graph-type IS/IMPLIES with unexpected error: {neo_rows!r}")

    write_cases = (
        (
            "graph-type IS/IMPLIES valid node and relationship write",
            f"""CYPHER 25 CREATE (:{person}:{resident}:{employee} {{name: 'Ada'}})
               -[:{relationship} {{since: date('2026-01-01')}}]->(:{company} {{name: 'Acme'}})""",
            True,
            "",
        ),
        (
            "graph-type IMPLIES enforces implied labels",
            f"CYPHER 25 CREATE (:{person}:{resident} {{name: 'missing implied label'}})",
            False,
            "Neo.ClientError.Schema.ConstraintValidationFailed",
        ),
        (
            "graph-type IS/IMPLIES enforces relationship property types",
            f"""CYPHER 25 MATCH (a:{person}), (b:{company})
               CREATE (a)-[:{relationship} {{since: 'not a date'}}]->(b)""",
            False,
            "Neo.ClientError.Schema.ConstraintValidationFailed",
        ),
    )
    for name, statement, want, local_error_code in write_cases:
        if neo_ok:
            compare_case(neo, gql, neo_db, gql_db, name, statement, want)
            continue
        gql_write_ok, gql_write_rows = run(gql, gql_db, statement)
        code = gql_write_rows[0][0] if gql_write_rows and gql_write_rows[0] else None
        if gql_write_ok != want or (local_error_code and code != local_error_code):
            raise AssertionError(
                f"{name}: GrafQLite success={gql_write_ok}, result={gql_write_rows!r}; "
                f"expected success={want}, error={local_error_code!r}"
            )
        print(f"PASS local graph-type IS/IMPLIES behavior {name}")
    for driver, database in ((neo, neo_db), (gql, gql_db)):
        ok, rows = run(driver, database, "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { }")
        if not ok:
            raise AssertionError(f"could not clear graph type after IS/IMPLIES checks in {database}: {rows!r}")


def exercise_graph_type_privileges(
    neo: Any, gql: Any, neo_uri: str, gql_uri: str, neo_db: str, gql_db: str,
    role: str, user: str, password: str
) -> None:
    for driver, admin_db, data_db in ((neo, "system", neo_db), (gql, gql_db, gql_db)):
        admin(driver, data_db, "CREATE (:Existing {name: 'seed'})")
        admin(driver, admin_db, f"CREATE ROLE `{role}`")
        admin(driver, admin_db, f"CREATE USER `{user}` SET PASSWORD '{password}' CHANGE NOT REQUIRED")
        admin(driver, admin_db, f"GRANT ROLE `{role}` TO `{user}`")
        admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{role}`")

    neo_user = GraphDatabase.driver(neo_uri, auth=(user, password))
    gql_user = GraphDatabase.driver(gql_uri, auth=(user, password))
    try:
        def compare_privileged(name: str, statement: str, want: bool) -> None:
            compare_case(neo_user, gql_user, neo_db, gql_db, name, statement, want)

        existing = "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Existing => {name :: STRING}) }"
        clear_type = "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { }"
        new_tokens = "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:AuthFreshLabel => {authFreshProperty :: INTEGER}) }"
        add = "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:AuthAdded => {created :: STRING}) }"
        alter = "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:AuthAdded => {created :: STRING, changed :: INTEGER}) }"
        drop = "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:AuthAdded =>) }"
        denied_add = "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:AuthDenied => {property :: STRING}) }"

        compare_privileged("graph-type SET needs CREATE CONSTRAINT", existing, False)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            admin(driver, admin_db, f"GRANT CREATE CONSTRAINT ON DATABASE `{neo_db if driver is neo else gql_db}` TO `{role}`")
        compare_privileged("graph-type SET adding a constraint needs no DROP", existing, True)
        compare_privileged("graph-type SET removing a constraint needs DROP", clear_type, False)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"GRANT DROP CONSTRAINT ON DATABASE `{database}` TO `{role}`")
        compare_privileged("graph-type SET clearing a constraint with DROP", clear_type, True)
        compare_privileged("graph-type SET over existing tokens", existing, True)
        compare_privileged("graph-type SET new tokens needs NAME MANAGEMENT", new_tokens, False)
        compare_privileged("graph-type ADD new tokens needs NAME MANAGEMENT", add, False)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"GRANT NAME MANAGEMENT ON DATABASE `{database}` TO `{role}`")
        compare_privileged("graph-type SET with NAME MANAGEMENT", new_tokens, True)
        compare_privileged("graph-type ADD with CREATE and NAME MANAGEMENT", add, True)
        compare_privileged("graph-type ALTER needs CREATE and DROP", alter, True)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"REVOKE GRANT DROP CONSTRAINT ON DATABASE `{database}` FROM `{role}`")
        compare_privileged(
            "graph-type ALTER adding property constraint needs no DROP",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:AuthAdded => {created :: STRING, changed :: INTEGER, extra :: STRING}) }",
            True,
        )
        compare_privileged(
            "graph-type ALTER removing property constraint needs DROP",
            "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:AuthAdded => {created :: STRING, extra :: STRING}) }",
            False,
        )
        compare_privileged("graph-type DROP needs DROP CONSTRAINT", drop, False)
        compare_privileged("graph-type ADD remains allowed without DROP", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:AuthAddedAgain => {created :: STRING}) }", True)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"GRANT DROP CONSTRAINT ON DATABASE `{database}` TO `{role}`")
        compare_privileged("graph-type DROP with DROP CONSTRAINT", drop, True)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"DENY CREATE CONSTRAINT ON DATABASE `{database}` TO `{role}`")
        compare_privileged("graph-type DENY overrides CREATE grant", denied_add, False)
        for driver, admin_db in ((neo, "system"), (gql, gql_db)):
            database = neo_db if driver is neo else gql_db
            admin(driver, admin_db, f"REVOKE DENY CREATE CONSTRAINT ON DATABASE `{database}` FROM `{role}`")
        compare_privileged("graph-type ADD after DENY revoke", denied_add, True)
    finally:
        neo_user.close()
        gql_user.close()


def main() -> int:
    global fixture_prefix
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True, help="Neo4j Enterprise Bolt URI with graph-type support")
    parser.add_argument("--gql", required=True, help="GrafQLite Bolt URI")
    parser.add_argument("--neo4j-user", default="neo4j")
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-user", default="neo4j")
    parser.add_argument("--gql-password", default="password")
    parser.add_argument(
        "--gql-database",
        help="use this database on a disposable GrafQLite .gqlite test file (no catalog server required)",
    )
    args = parser.parse_args()

    neo = GraphDatabase.driver(args.neo4j, auth=(args.neo4j_user, args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=(args.gql_user, args.gql_password))
    token = uuid.uuid4().hex[:12]
    fixture_prefix = f"gt{token}_"
    # Neo4j database names allow simple ASCII characters, numbers, dots, and
    # dashes, but reject underscores even when escaped with backticks.
    neo_db = f"gt-neo-{token}"
    gql_db = args.gql_database or f"gt-gql-{token}"
    role, user = f"gt_role_{token}", f"gt_user_{token}"
    password = f"GraphType-{uuid.uuid4().hex}-A1!"
    neo_created = gql_created = False
    failure = None
    cleanup_errors = []
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        create_database(neo, neo_db)
        neo_created = True
        if args.gql_database is None:
            create_database(gql, gql_db)
            gql_created = True
        exercise(neo, gql, neo_db, gql_db)
        neo_release = neo4j_version(neo, neo_db)
        # The current Cypher Manual documents these forms as synonyms, but a
        # live 2026.09.0 server still rejects them. Keep the verified release
        # boundary visible until a later release accepts them over Bolt.
        require_documented_aliases = version_at_least(neo_release, (2026, 10, 0))
        exercise_documented_type_synonyms(
            neo, gql, neo_db, gql_db, require_neo4j_support=require_documented_aliases
        )
        exercise_documented_is_implies_grammar(
            neo, gql, neo_db, gql_db, require_neo4j_support=require_documented_aliases
        )
        exercise_graph_type_privileges(neo, gql, args.neo4j, args.gql, neo_db, gql_db, role, user, password)
    except Exception as exc:
        failure = str(exc)
    finally:
        for driver, admin_db in ((gql, gql_db), (neo, "system")):
            try:
                admin(driver, admin_db, f"DROP USER `{user}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{role}` IF EXISTS")
            except Exception as exc:
                cleanup_errors.append(f"principal cleanup via {admin_db}: {exc}")
        if gql_created:
            try:
                drop_database(gql, gql_db)
            except Exception as exc:
                cleanup_errors.append(f"GrafQLite {gql_db}: {exc}")
        if neo_created:
            try:
                drop_database(neo, neo_db)
            except Exception as exc:
                cleanup_errors.append(f"Neo4j {neo_db}: {exc}")
        neo.close()
        gql.close()
    if failure:
        print(f"GRAPH TYPE PARITY: FAIL: {failure}", file=sys.stderr)
    if cleanup_errors:
        print("DATABASE CLEANUP FAILED: " + "; ".join(cleanup_errors), file=sys.stderr)
    if failure or cleanup_errors:
        return 1
    print("GRAPH TYPE PARITY: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
