#!/usr/bin/env python3
"""Compare the stable schema-administration surface of Neo4j and gql."""

from __future__ import annotations

import argparse
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase

from differential_parity import language_prefix, server_info


def rows(session: Any, statement: str) -> list[dict[str, Any]]:
    return [dict(record) for record in session.run(statement)]


def stable_constraint(row: dict[str, Any]) -> tuple[Any, ...]:
    constraint_type = row.get("type")
    if constraint_type in {
        "PROPERTY_UNIQUENESS",
        "NODE_UNIQUENESS",
        "RELATIONSHIP_UNIQUENESS",
        "NODE_PROPERTY_UNIQUENESS",
        "RELATIONSHIP_PROPERTY_UNIQUENESS",
    }:
        constraint_type = "UNIQUENESS"
    return (row.get("name"), constraint_type, row.get("entityType"),
            tuple(row.get("labelsOrTypes") or ()), tuple(row.get("properties") or ()))


def stable_index(row: dict[str, Any]) -> tuple[Any, ...]:
    return (row.get("name"), row.get("type"), row.get("entityType"),
            tuple(row.get("labelsOrTypes") or ()), tuple(row.get("properties") or ()))


def query_outcome_signature(
    driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None
) -> tuple[Any, ...]:
    try:
        with driver.session(database=database) as session:
            summary = session.run(statement, parameters or {}).consume()
        notifications = tuple(sorted(
            (
                item.get("code") if isinstance(item, dict) else getattr(item, "code", None),
                item.get("title") if isinstance(item, dict) else getattr(item, "title", None),
                item.get("description") if isinstance(item, dict) else getattr(item, "description", None),
                item.get("severity") if isinstance(item, dict) else getattr(item, "severity", None),
                item.get("category") if isinstance(item, dict) else getattr(item, "category", None),
            )
            for item in (getattr(summary, "notifications", None) or ())
        ))
        gql_notifications = tuple(
            (getattr(item, "gql_status", None), getattr(item, "status_description", None))
            for item in (getattr(summary, "gql_status_objects", None) or ())
            if getattr(item, "is_notification", False)
        )
        return ("SUCCESS", notifications, gql_notifications)
    except Exception as exc:
        return (
            getattr(exc, "code", None),
            getattr(exc, "gql_status", None),
            getattr(exc, "message", None),
            getattr(exc, "diagnostic_record", None),
        )


def profiled_rows_and_operators(
    driver: Any, database: str, statement: str, parameters: dict[str, Any]
) -> tuple[list[tuple[Any, ...]], list[str]]:
    with driver.session(database=database) as session:
        result = session.run(statement, parameters)
        result_rows = [tuple(record.values()) for record in result]
        summary = result.consume()

    operators: list[str] = []

    def visit(operator: Any) -> None:
        if isinstance(operator, dict):
            operators.append(str(operator.get("operatorType", "")))
            children = operator.get("children", ())
        else:
            operators.append(str(getattr(operator, "operator_type", "")))
            children = getattr(operator, "children", ())
        for child in children:
            visit(child)

    if summary.profile is not None:
        visit(summary.profile)
    return result_rows, operators


def stable_outcome(outcome: tuple[Any, ...]) -> tuple[Any, ...]:
    if outcome and outcome[0] == "SUCCESS":
        return ("SUCCESS",)
    return outcome[:2]


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument("--gql-database", default="gql")
    args = parser.parse_args()
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    names = {"constraint": "interop_person_email", "index": "interop_person_name", "text_index": "interop_person_text_index", "point_index": "interop_point_place", "relationship_point_index": "interop_point_route", "relationship_index": "interop_rel_name", "relationship_composite_index": "interop_rel_composite_range",
             "composite_constraint": "interop_person_pair", "relationship_constraint": "interop_rel_email",
             "fulltext": "interop_person_text", "fulltext_multi": "interop_person_multi_text",
             "fulltext_eventual": "interop_person_eventual_text",
             "fulltext_rel": "interop_rel_text", "vector": "interop_person_vector",
             "vector_rel": "interop_rel_vector", "type_constraint": "interop_type_probe",
             "relationship_type_constraint": "interop_rel_type_probe",
             "relationship_key_constraint": "interop_rel_key_probe",
             "relationship_existence": "interop_rel_existence_probe",
             "vector_options": "interop_vector_options_probe",
             "vector_quantization_type": "interop_vector_quantization_type_probe",
             "composite_point": "interop_composite_point_probe",
             "generic_fulltext": "interop_generic_drop_fulltext",
             "generic_vector": "interop_generic_drop_vector",
             "point_parameter": "interop_point_parameter_options"}
    conflict_suffix = uuid.uuid4().hex[:10]
    conflict_index = f"interop_name_conflict_{conflict_suffix}"
    conflict_constraint = f"interop_constraint_conflict_{conflict_suffix}"
    conflict_index_label, conflict_index_other = f"InteropIndexOwner{conflict_suffix}", f"InteropIndexOther{conflict_suffix}"
    conflict_constraint_label, conflict_constraint_other = f"InteropConstraintOwner{conflict_suffix}", f"InteropConstraintOther{conflict_suffix}"
    relationship_index_run = uuid.uuid4().hex
    point_index_run = uuid.uuid4().hex
    relationship_constraint_run_ids: list[str] = []
    failures = 0
    type_constraint_supported: dict[str, bool] = {}
    relationship_type_supported: dict[str, bool] = {}
    relationship_key_supported: dict[str, bool] = {}
    relationship_existence_supported: dict[str, bool] = {}
    vector_options_supported: dict[str, bool] = {}
    vector_quantization_type_supported: dict[str, bool] = {}
    composite_point_error: dict[str, str] = {}
    duplicate_point_bound: dict[str, list[float]] = {}
    point_parameter_config: dict[str, dict[str, Any]] = {}
    point_config_error_codes: dict[str, dict[str, str]] = {}
    relationship_vector_supported: dict[str, bool] = {}
    lookup_indexes: dict[str, list[tuple[Any, ...]]] = {}
    try:
        neo_version, _ = server_info(neo)
        language = language_prefix(neo_version, 25)
        # Neo4j creates two token lookup indexes automatically. Their names
        # and IDs are generated, so compare only their stable shape.
        for endpoint, driver, database in (("neo4j", neo, args.neo4j_database), ("gql", gql, args.gql_database)):
            try:
                with driver.session(database=database) as session:
                    lookup_indexes[endpoint] = sorted(
                        (row.get("type"), row.get("entityType"),
                         tuple(row.get("labelsOrTypes") or ()),
                         tuple(row.get("properties") or ()))
                        for row in rows(session, "SHOW LOOKUP INDEXES")
                    )
            except Exception:
                lookup_indexes[endpoint] = []
        if lookup_indexes["neo4j"] != lookup_indexes["gql"]:
            print(f"FAIL SHOW LOOKUP INDEXES: neo4j={lookup_indexes['neo4j']!r} gql={lookup_indexes['gql']!r}")
            failures += 1
        for endpoint, driver, database in (("neo4j", neo, args.neo4j_database), ("gql", gql, args.gql_database)):
            with driver.session(database=database) as session:
                session.run(f"DROP CONSTRAINT {names['constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['composite_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['type_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_type_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_key_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_existence']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector_options']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector_quantization_type']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['composite_point']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['generic_fulltext']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['generic_vector']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['point_parameter']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['text_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['point_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['relationship_point_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['relationship_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['relationship_composite_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['fulltext']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['fulltext_multi']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['fulltext_eventual']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['fulltext_rel']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector_rel']} IF EXISTS").consume()
                session.run(f"CREATE CONSTRAINT {names['constraint']} FOR (n:InteropPerson) REQUIRE n.email IS UNIQUE").consume()
                session.run(f"CREATE CONSTRAINT {names['composite_constraint']} FOR (n:InteropPerson) REQUIRE (n.first, n.last) IS UNIQUE").consume()
                session.run(f"CREATE CONSTRAINT {names['relationship_constraint']} FOR ()-[r:InteropKnows]-() REQUIRE r.email IS UNIQUE").consume()
                session.run(f"CREATE RANGE INDEX {names['index']} FOR (n:InteropPerson) ON (n.name)").consume()
                session.run(f"CREATE TEXT INDEX {names['text_index']} FOR (n:InteropPerson) ON (n.name)").consume()
                session.run(
                    f"CREATE POINT INDEX {names['point_index']} "
                    "FOR (n:InteropPointPlace) ON (n.location)"
                ).consume()
                session.run(
                    f"CREATE POINT INDEX {names['point_parameter']} "
                    "FOR (n:InteropPointParameter) ON (n.location) OPTIONS $options",
                    options={
                        "indexConfig": {
                            "spatial.cartesian.min": [-4.0, -5.0],
                            "spatial.cartesian.max": [4.0, 5.0],
                        }
                    },
                ).consume()
                parameter_index_rows = rows(
                    session,
                    f"SHOW POINT INDEXES YIELD name, options WHERE name = '{names['point_parameter']}' RETURN options",
                )
                point_parameter_config[endpoint] = parameter_index_rows[0]["options"]["indexConfig"]
                session.run(
                    f"CREATE POINT INDEX {names['relationship_point_index']} "
                    "FOR ()-[r:InteropPointRoute]-() ON (r.location)"
                ).consume()
                session.run(
                    "UNWIND range(-50, 50) AS i "
                    "CREATE (:InteropPointPlace {runId: $runId, id: i, "
                    "location: point({x: toFloat(i), y: 0.0})})",
                    runId=point_index_run,
                ).consume()
                session.run(
                    "CREATE (a:InteropPointAnchor {runId: $runId}) "
                    "WITH a UNWIND range(-50, 50) AS i "
                    "CREATE (a)-[:InteropPointRoute {runId: $runId, id: i, "
                    "location: point({x: toFloat(i), y: 0.0})}]->"
                    "(:InteropPointTarget {runId: $runId})",
                    runId=point_index_run,
                ).consume()
                # Keep this separate from the relationship uniqueness
                # constraint on r.email: Neo4j uses that constraint's backing
                # index and rejects a duplicate explicit range index.
                session.run(f"CREATE INDEX {names['relationship_index']} FOR ()-[r:InteropKnows]-() ON (r.indexed)").consume()
                session.run(
                    f"CREATE RANGE INDEX {names['relationship_composite_index']} "
                    "FOR ()-[r:InteropCompositeKnows]-() ON (r.tenant, r.score)"
                ).consume()
                session.run(
                    "UNWIND range(0, 39) AS i "
                    "CREATE (a:InteropCompositeAnchor {runId: $runId})-"
                    "[:InteropCompositeKnows {runId: $runId, "
                    "tenant: CASE WHEN i < 4 THEN 'wanted' ELSE 'other' END, score: i}]->"
                    "(:InteropCompositeTarget {runId: $runId})",
                    runId=relationship_index_run,
                ).consume()
                session.run(f"CREATE FULLTEXT INDEX {names['fulltext']} FOR (n:InteropPerson) ON EACH [n.name, n.bio]").consume()
                session.run(f"CREATE FULLTEXT INDEX {names['fulltext_multi']} FOR (n:InteropPerson|InteropArticle) ON EACH [n.name]").consume()
                session.run(f"CREATE FULLTEXT INDEX {names['fulltext_eventual']} FOR (n:InteropPerson) ON EACH [n.bio] OPTIONS {{indexConfig: {{`fulltext.eventually_consistent`: true}}}}").consume()
                session.run(f"CREATE FULLTEXT INDEX {names['fulltext_rel']} FOR ()-[r:InteropKnows|InteropLikes]-() ON EACH [r.note]").consume()
                # Neo4j 5.20 only recognizes dimensions and similarity in
                # community vector indexes; newer releases add HNSW and
                # quantization settings, which are covered by local/unit
                # probes rather than making this common DDL version-specific.
                session.run(f"CREATE VECTOR INDEX {names['vector']} FOR (n:InteropPerson) ON (n.embedding) OPTIONS {{indexConfig: {{`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}}}").consume()
                try:
                    session.run(
                        f"CREATE VECTOR INDEX {names['vector_rel']} FOR ()-[r:InteropKnows]-() ON (r.embedding) "
                        "OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}"
                    ).consume()
                    relationship_vector_supported[endpoint] = True
                except Exception:
                    relationship_vector_supported[endpoint] = False
                try:
                    session.run(
                        f"CREATE VECTOR INDEX {names['vector_options']} FOR (n:InteropVectorProbe) ON (n.embedding) "
                        "OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.hnsw.m`: 16, `vector.hnsw.ef_construction`: 200}}"
                    ).consume()
                    vector_options_supported[endpoint] = True
                except Exception:
                    vector_options_supported[endpoint] = False
                try:
                    session.run(
                        f"CREATE VECTOR INDEX {names['vector_quantization_type']} FOR (n:InteropVectorQuantizationProbe) ON (n.embedding) "
                        "OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.quantization.type`: 'binary'}}"
                    ).consume()
                    vector_quantization_type_supported[endpoint] = True
                except Exception:
                    vector_quantization_type_supported[endpoint] = False
                finally:
                    session.run(f"DROP INDEX {names['vector_quantization_type']} IF EXISTS").consume()
                try:
                    session.run(
                        f"CREATE CONSTRAINT {names['type_constraint']} FOR (n:InteropTypeProbe) REQUIRE n.value IS :: DATE"
                    ).consume()
                    type_constraint_supported[endpoint] = True
                except Exception:
                    type_constraint_supported[endpoint] = False
                try:
                    session.run(
                        f"{language}CREATE CONSTRAINT {names['relationship_type_constraint']} "
                        "FOR ()-[r:InteropRelationshipTypedProbe]-() REQUIRE r.amount IS :: INTEGER"
                    ).consume()
                    relationship_type_supported[endpoint] = True
                except Exception:
                    relationship_type_supported[endpoint] = False
                try:
                    session.run(
                        f"{language}CREATE CONSTRAINT {names['relationship_key_constraint']} "
                        "FOR ()-[r:InteropRelationshipKeyProbe]-() "
                        "REQUIRE (r.tenant, r.id) IS RELATIONSHIP KEY"
                    ).consume()
                    relationship_key_supported[endpoint] = True
                except Exception:
                    relationship_key_supported[endpoint] = False
                try:
                    session.run(
                        f"CREATE CONSTRAINT {names['relationship_existence']} "
                        "FOR ()-[r:InteropExistence]-() REQUIRE r.required IS NOT NULL"
                    ).consume()
                    relationship_existence_supported[endpoint] = True
                except Exception:
                    relationship_existence_supported[endpoint] = False

                try:
                    session.run(
                        f"CREATE POINT INDEX {names['composite_point']} "
                        "FOR (n:InteropPointProbe) ON (n.location, n.backupLocation)"
                    ).consume()
                    composite_point_error[endpoint] = "SUCCESS"
                except Exception as exc:
                    composite_point_error[endpoint] = str(getattr(exc, "code", type(exc).__name__))

                duplicate_point_name = "interop_duplicate_point_" + uuid.uuid4().hex[:8]
                session.run(
                    f"CREATE POINT INDEX {duplicate_point_name} "
                    "FOR (n:InteropDuplicatePointProbe) ON (n.location) "
                    "OPTIONS {indexConfig: {`spatial.cartesian.min`: [0.0, 0.0], "
                    "`spatial.cartesian.min`: [-1.0, -1.0]}}"
                ).consume()
                duplicate_point_rows = rows(
                    session,
                    f"SHOW POINT INDEXES YIELD name, options WHERE name = '{duplicate_point_name}' RETURN options",
                )
                duplicate_point_bound[endpoint] = duplicate_point_rows[0]["options"]["indexConfig"]["spatial.cartesian.min"]
                session.run(f"DROP INDEX {duplicate_point_name}").consume()

                point_config_error_codes[endpoint] = {}
                invalid_point_options = (
                    ("unknown key", "{`spatial.unknown.min`: [0.0, 0.0]}"),
                    ("wrong dimension", "{`spatial.cartesian.min`: [0.0, 0.0, 0.0]}"),
                    ("inverted bounds", "{`spatial.cartesian.min`: [10.0, 0.0], `spatial.cartesian.max`: [0.0, 10.0]}"),
                )
                for option_case, index_config in invalid_point_options:
                    try:
                        session.run(
                            f"CREATE POINT INDEX interop_invalid_point_{uuid.uuid4().hex[:8]} "
                            "FOR (n:InteropInvalidPointProbe) ON (n.location) "
                            f"OPTIONS {{indexConfig: {index_config}}}"
                        ).consume()
                        point_config_error_codes[endpoint][option_case] = "SUCCESS"
                    except Exception as exc:
                        point_config_error_codes[endpoint][option_case] = str(getattr(exc, "code", type(exc).__name__))

                # Neo4j accepts the generic DROP INDEX spelling for every
                # index family. Keep this disposable fixture separate from
                # the metadata comparison below so the command itself is a
                # blocking differential assertion.
                session.run(
                    f"CREATE FULLTEXT INDEX {names['generic_fulltext']} "
                    "FOR (n:InteropGenericDrop) ON EACH [n.text]"
                ).consume()
                session.run(
                    f"CREATE VECTOR INDEX {names['generic_vector']} "
                    "FOR (n:InteropGenericDrop) ON (n.embedding) "
                    "OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}"
                ).consume()
                session.run(f"DROP INDEX {names['generic_fulltext']}").consume()
                session.run(f"DROP INDEX {names['generic_vector']}").consume()
                remaining = {
                    row.get("name")
                    for row in rows(session, "SHOW INDEXES")
                }
                for fixture_name in (names["generic_fulltext"], names["generic_vector"]):
                    if fixture_name in remaining:
                        print(f"FAIL generic DROP INDEX left {fixture_name} on {endpoint}")
                        failures += 1

        duplicate_label = "InteropDuplicateUnique" + uuid.uuid4().hex[:8]
        duplicate_constraint = "interop_duplicate_unique_" + uuid.uuid4().hex[:8]
        for endpoint, driver, database in (("neo4j", neo, args.neo4j_database), ("gql", gql, args.gql_database)):
            with driver.session(database=database) as session:
                session.run(
                    f"CREATE (:{duplicate_label} {{value: 'duplicate'}}), "
                    f"(:{duplicate_label} {{value: 'duplicate'}})"
                ).consume()
                before = {stable_constraint(row) for row in rows(session, "SHOW CONSTRAINTS")}
                try:
                    session.run(
                        f"CREATE CONSTRAINT {duplicate_constraint} "
                        f"FOR (n:{duplicate_label}) REQUIRE n.value IS UNIQUE"
                    ).consume()
                    creation_error = "SUCCESS"
                except Exception as exc:
                    creation_error = str(getattr(exc, "code", type(exc).__name__))
                after = {stable_constraint(row) for row in rows(session, "SHOW CONSTRAINTS")}
                if creation_error != "Neo.DatabaseError.Schema.ConstraintCreationFailed":
                    print(f"FAIL uniqueness constraint creation on duplicate data ({endpoint}): {creation_error}")
                    failures += 1
                if before != after:
                    print(f"FAIL rejected uniqueness constraint creation changed catalog ({endpoint})")
                    failures += 1
                session.run(f"DROP CONSTRAINT {duplicate_constraint} IF EXISTS").consume()
                session.run(f"MATCH (n:{duplicate_label}) DETACH DELETE n").consume()

        # Neo4j treats an existing global schema name as authoritative:
        # IF NOT EXISTS succeeds as a no-op even if the requested definition
        # differs. Compare both the Bolt outcome and the preserved definition.
        conflict_cases = (
            (
                "index name conflict",
                f"CREATE RANGE INDEX {conflict_index} FOR (n:{conflict_index_label}) ON (n.value)",
                f"CREATE RANGE INDEX {conflict_index} IF NOT EXISTS FOR (n:{conflict_index_other}) ON (n.other)",
                f"DROP INDEX {conflict_index} IF EXISTS",
            ),
            (
                "constraint name conflict",
                f"CREATE CONSTRAINT {conflict_constraint} FOR (n:{conflict_constraint_label}) REQUIRE n.value IS UNIQUE",
                f"CREATE CONSTRAINT {conflict_constraint} IF NOT EXISTS FOR (n:{conflict_constraint_other}) REQUIRE n.other IS UNIQUE",
                f"DROP CONSTRAINT {conflict_constraint} IF EXISTS",
            ),
        )
        for case_name, create_statement, conflict_statement, cleanup_statement in conflict_cases:
            signatures, before_catalogs, after_catalogs = {}, {}, {}
            for endpoint, driver, database in (("neo4j", neo, args.neo4j_database), ("gql", gql, args.gql_database)):
                with driver.session(database=database) as session:
                    session.run(create_statement).consume()
                    if case_name == "index name conflict":
                        before_catalogs[endpoint] = [stable_index(row) for row in rows(session, "SHOW INDEXES") if row.get("name") == conflict_index]
                    else:
                        before_catalogs[endpoint] = [stable_constraint(row) for row in rows(session, "SHOW CONSTRAINTS") if row.get("name") == conflict_constraint]
                signatures[endpoint] = query_outcome_signature(driver, database, conflict_statement)
                with driver.session(database=database) as session:
                    if case_name == "index name conflict":
                        after_catalogs[endpoint] = [stable_index(row) for row in rows(session, "SHOW INDEXES") if row.get("name") == conflict_index]
                    else:
                        after_catalogs[endpoint] = [stable_constraint(row) for row in rows(session, "SHOW CONSTRAINTS") if row.get("name") == conflict_constraint]
                    session.run(cleanup_statement).consume()
            if neo_version < (5, 26) and all(signature[0] == "SUCCESS" for signature in signatures.values()):
                # The GQLSTATUS code and wording settled in 5.26. The legacy
                # notification (code, text, severity, category) is unchanged.
                print(f"NOT APPLICABLE: {case_name} GQLSTATUS text differs before Neo4j 5.26; "
                      f"comparing the notification only: neo4j={signatures['neo4j'][2]!r}")
                signatures = {endpoint: signature[:2] for endpoint, signature in signatures.items()}
            if signatures["neo4j"][0] != "SUCCESS" or signatures["gql"][0] != "SUCCESS" or signatures["neo4j"] != signatures["gql"]:
                print(f"FAIL {case_name} IF NOT EXISTS outcome/notification: neo4j={signatures['neo4j']!r} gql={signatures['gql']!r}")
                failures += 1
            elif before_catalogs["neo4j"] != after_catalogs["neo4j"] or before_catalogs["gql"] != after_catalogs["gql"]:
                print(f"FAIL {case_name} changed the existing definition: before={before_catalogs!r} after={after_catalogs!r}")
                failures += 1
            elif before_catalogs["neo4j"] != before_catalogs["gql"]:
                print(f"FAIL {case_name} existing definition differs: neo4j={before_catalogs['neo4j']!r} gql={before_catalogs['gql']!r}")
                failures += 1
            else:
                print(f"PASS {case_name}: no-op success preserves the differently-defined schema rule")

        for feature_name, supported in (
            ("relationship property-type constraint", relationship_type_supported),
            ("relationship key constraint", relationship_key_supported),
        ):
            neo_support = supported.get("neo4j", False)
            gql_support = supported.get("gql", False)
            if neo_support != gql_support:
                if not neo_support and gql_support:
                    print(f"KNOWN GAP: Neo4j Community does not expose {feature_name}; GrafQLite supports the Enterprise feature")
                else:
                    print(f"FAIL {feature_name} capability: neo4j={neo_support!r} gql={gql_support!r}")
                    failures += 1
                continue
            if not neo_support:
                continue
            run_id = uuid.uuid4().hex
            relationship_constraint_run_ids.append(run_id)
            if feature_name == "relationship property-type constraint":
                runtime_cases = (
                    (
                        "accept INTEGER relationship property",
                        f"{language}CREATE "
                        "(:InteropRelationshipTypeAnchor {runId: $runId})-"
                        "[:InteropRelationshipTypedProbe {runId: $runId, amount: 7}]->"
                        "(:InteropRelationshipTypeTarget {runId: $runId})",
                    ),
                    (
                        "reject STRING relationship property",
                        f"{language}CREATE "
                        "(:InteropRelationshipTypeAnchor {runId: $runId})-"
                        "[:InteropRelationshipTypedProbe {runId: $runId, amount: 'wrong'}]->"
                        "(:InteropRelationshipTypeTarget {runId: $runId})",
                    ),
                )
            else:
                runtime_cases = (
                    (
                        "accept complete relationship key",
                        f"{language}CREATE "
                        "(:InteropRelationshipKeyAnchor {runId: $runId})-"
                        "[:InteropRelationshipKeyProbe {runId: $runId, tenant: 'north', id: 1}]->"
                        "(:InteropRelationshipKeyTarget {runId: $runId})",
                    ),
                    (
                        "reject missing relationship-key property",
                        f"{language}CREATE "
                        "(:InteropRelationshipKeyAnchor {runId: $runId})-"
                        "[:InteropRelationshipKeyProbe {runId: $runId, tenant: 'south'}]->"
                        "(:InteropRelationshipKeyTarget {runId: $runId})",
                    ),
                    (
                        "reject duplicate composite relationship key",
                        f"{language}CREATE "
                        "(:InteropRelationshipKeyAnchor {runId: $runId})-"
                        "[:InteropRelationshipKeyProbe {runId: $runId, tenant: 'north', id: 1}]->"
                        "(:InteropRelationshipKeyTarget {runId: $runId})",
                    ),
                )
            for case_name, statement in runtime_cases:
                parameters = {"runId": run_id}
                neo_result = stable_outcome(query_outcome_signature(
                    neo, args.neo4j_database, statement, parameters
                ))
                gql_result = stable_outcome(query_outcome_signature(
                    gql, args.gql_database, statement, parameters
                ))
                if neo_result != gql_result:
                    print(f"FAIL {feature_name} {case_name}: neo4j={neo_result!r} gql={gql_result!r}")
                    failures += 1
                else:
                    print(f"PASS {feature_name}: {case_name} ({neo_result[0]})")

        with neo.session(database=args.neo4j_database) as session:
            constraint_names = {names["constraint"], names["composite_constraint"], names["relationship_constraint"]}
            neo_constraints = {stable_constraint(r) for r in rows(session, "SHOW CONSTRAINTS") if r.get("name") in constraint_names}
            neo_index_rows = rows(session, "SHOW INDEXES")
            neo_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["index"]}
            neo_text_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["text_index"]}
            neo_relationship_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["relationship_index"]}
            neo_relationship_composite_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["relationship_composite_index"]}
            neo_fulltext = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext"]}
            neo_fulltext_multi = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext_multi"]}
            neo_fulltext_eventual_rows = [r for r in neo_index_rows if r.get("name") == names["fulltext_eventual"]]
            neo_fulltext_rel = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext_rel"]}
            neo_vector_rows = [r for r in neo_index_rows if r.get("name") == names["vector"]]
            neo_vector = {stable_index(r) for r in neo_vector_rows}
        with gql.session(database=args.gql_database) as session:
            gql_constraints = {stable_constraint(r) for r in rows(session, "SHOW CONSTRAINTS") if r.get("name") in constraint_names}
            gql_index_rows = rows(session, "SHOW INDEXES")
            gql_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["index"]}
            gql_text_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["text_index"]}
            gql_relationship_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["relationship_index"]}
            gql_relationship_composite_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["relationship_composite_index"]}
            gql_fulltext = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext"]}
            gql_fulltext_multi = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext_multi"]}
            gql_fulltext_eventual_rows = [r for r in gql_index_rows if r.get("name") == names["fulltext_eventual"]]
            gql_fulltext_rel = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext_rel"]}
            gql_vector_rows = [r for r in gql_index_rows if r.get("name") == names["vector"]]
            gql_vector = {stable_index(r) for r in gql_vector_rows}
        fixture_index_names = {
            "RANGE": {names["index"], names["relationship_index"], names["relationship_composite_index"], *constraint_names},
            "TEXT": {names["text_index"]},
            "POINT": {names["point_index"], names["relationship_point_index"]},
            "FULLTEXT": {names["fulltext"], names["fulltext_multi"], names["fulltext_eventual"], names["fulltext_rel"]},
            "VECTOR": {names["vector"], names["vector_rel"]},
        }
        for statement, index_type in (("SHOW RANGE INDEXES", "RANGE"), ("SHOW TEXT INDEXES", "TEXT"), ("SHOW POINT INDEXES", "POINT"), ("SHOW FULLTEXT INDEXES", "FULLTEXT"), ("SHOW VECTOR INDEXES", "VECTOR")):
            with neo.session(database=args.neo4j_database) as session:
                neo_view = {stable_index(r) for r in rows(session, statement) if r.get("type") == index_type and r.get("name") in fixture_index_names[index_type] and r.get("name") != names["vector_options"]}
            with gql.session(database=args.gql_database) as session:
                gql_view = {stable_index(r) for r in rows(session, statement) if r.get("type") == index_type and r.get("name") in fixture_index_names[index_type] and r.get("name") != names["vector_options"]}
            if neo_view != gql_view:
                print(f"FAIL {statement}: neo4j={neo_view!r} gql={gql_view!r}")
                failures += 1
        if neo_constraints != gql_constraints:
            print(f"FAIL constraints: neo4j={neo_constraints!r} gql={gql_constraints!r}")
            failures += 1
        pipeline_query = f"SHOW INDEXES YIELD name WHERE name = '{names['index']}' RETURN name"
        with neo.session(database=args.neo4j_database) as session:
            neo_pipeline = [row["name"] for row in rows(session, pipeline_query)]
        with gql.session(database=args.gql_database) as session:
            gql_pipeline = [row["name"] for row in rows(session, pipeline_query)]
        if neo_pipeline != gql_pipeline:
            print(f"FAIL SHOW INDEXES pipeline: neo4j={neo_pipeline!r} gql={gql_pipeline!r}")
            failures += 1
        composite_relationship_queries = (
            (
                "relationship composite RANGE equality-prefix/range seek",
                "wanted",
                2,
                4,
            ),
            (
                "relationship composite RANGE IN-prefix/range seek",
                ["wanted", "other"],
                38,
                40,
            ),
        )
        for case_name, tenant, minimum, maximum in composite_relationship_queries:
            statement = (
                "PROFILE MATCH (a:InteropCompositeAnchor)-"
                "[r:InteropCompositeKnows]->(b:InteropCompositeTarget) "
                "USING RANGE INDEX r:InteropCompositeKnows(tenant, score) "
                "WHERE r.runId = $runId AND r.tenant = $tenant "
                "AND r.score >= $minimum AND r.score < $maximum "
                "RETURN r.score ORDER BY r.score"
            )
            parameters = {
                "runId": relationship_index_run,
                "tenant": tenant,
                "minimum": minimum,
                "maximum": maximum,
            }
            neo_rows, neo_operators = profiled_rows_and_operators(
                neo, args.neo4j_database, statement, parameters
            )
            gql_rows, gql_operators = profiled_rows_and_operators(
                gql, args.gql_database, statement, parameters
            )
            if neo_rows != gql_rows:
                print(f"FAIL {case_name} rows: neo4j={neo_rows!r} gql={gql_rows!r}")
                failures += 1
            elif not any("RelationshipIndex" in op for op in neo_operators):
                print(f"FAIL {case_name}: Neo4j did not use a relationship index operator: {neo_operators!r}")
                failures += 1
            elif not any("RelationshipIndex" in op for op in gql_operators):
                print(f"FAIL {case_name}: GrafQLite did not use a relationship index operator: {gql_operators!r}")
                failures += 1
            else:
                print(f"PASS {case_name}: rows match and both profiles use a relationship index operator")
        point_queries = (
            (
                "node POINT-index distance predicate",
                f"PROFILE {language}MATCH (n:InteropPointPlace) "
                "USING POINT INDEX SEEK n:InteropPointPlace(location) "
                "WHERE n.runId = $runId AND "
                "point.distance(n.location, point({x: 0.0, y: 0.0})) < 2 "
                "RETURN n.id ORDER BY n.id",
            ),
            (
                "node POINT-index bounding-box predicate",
                f"PROFILE {language}MATCH (n:InteropPointPlace) "
                "USING POINT INDEX SEEK n:InteropPointPlace(location) "
                "WHERE n.runId = $runId AND point.withinBBox(n.location, "
                "point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) "
                "RETURN n.id ORDER BY n.id",
            ),
            (
                "relationship POINT-index distance predicate",
                f"PROFILE {language}MATCH (a:InteropPointAnchor)-"
                "[r:InteropPointRoute]->(b:InteropPointTarget) "
                "USING POINT INDEX SEEK r:InteropPointRoute(location) "
                "WHERE r.runId = $runId AND "
                "point.distance(r.location, point({x: 0.0, y: 0.0})) < 2 "
                "RETURN r.id ORDER BY r.id",
            ),
            (
                "relationship POINT-index bounding-box predicate",
                f"PROFILE {language}MATCH (a:InteropPointAnchor)-"
                "[r:InteropPointRoute]->(b:InteropPointTarget) "
                "USING POINT INDEX SEEK r:InteropPointRoute(location) "
                "WHERE r.runId = $runId AND point.withinBBox(r.location, "
                "point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) "
                "RETURN r.id ORDER BY r.id",
            ),
        )
        for case_name, statement in point_queries:
            parameters = {"runId": point_index_run}
            neo_rows, neo_operators = profiled_rows_and_operators(
                neo, args.neo4j_database, statement, parameters
            )
            gql_rows, gql_operators = profiled_rows_and_operators(
                gql, args.gql_database, statement, parameters
            )
            if neo_rows != gql_rows:
                print(f"FAIL {case_name} rows: neo4j={neo_rows!r} gql={gql_rows!r}")
                failures += 1
            elif not any("Index" in op for op in neo_operators):
                print(f"FAIL {case_name}: Neo4j did not use an index operator: {neo_operators!r}")
                failures += 1
            elif not any("Index" in op for op in gql_operators):
                print(f"FAIL {case_name}: GrafQLite did not use an index operator: {gql_operators!r}")
                failures += 1
            else:
                print(f"PASS {case_name}: rows match and both profiles use an index operator")
        if type_constraint_supported.get("neo4j") != type_constraint_supported.get("gql"):
            if not type_constraint_supported.get("neo4j") and type_constraint_supported.get("gql"):
                print("KNOWN GAP: Neo4j Community exposes property-type constraints as Enterprise-only; gql supports the extension")
            else:
                print(f"FAIL type-constraint capability: neo4j={type_constraint_supported.get('neo4j')!r} gql={type_constraint_supported.get('gql')!r}")
                failures += 1
        if relationship_existence_supported.get("neo4j") != relationship_existence_supported.get("gql"):
            if not relationship_existence_supported.get("neo4j") and relationship_existence_supported.get("gql"):
                print("KNOWN GAP: Neo4j Community exposes relationship-property-existence constraints as Enterprise-only; gql supports the extension")
            else:
                print(f"FAIL relationship-existence capability: neo4j={relationship_existence_supported.get('neo4j')!r} gql={relationship_existence_supported.get('gql')!r}")
                failures += 1
        if composite_point_error.get("neo4j") != composite_point_error.get("gql"):
            print(f"FAIL composite point index rejection: neo4j={composite_point_error.get('neo4j')!r} gql={composite_point_error.get('gql')!r}")
            failures += 1
        elif composite_point_error.get("neo4j") != "Neo.ClientError.Statement.SyntaxError":
            print(f"FAIL composite point index error code: expected Neo.ClientError.Statement.SyntaxError, got {composite_point_error.get('neo4j')!r}")
            failures += 1
        if duplicate_point_bound.get("neo4j") != duplicate_point_bound.get("gql") or duplicate_point_bound.get("neo4j") != [-1.0, -1.0]:
            print(f"FAIL duplicate point index setting: neo4j={duplicate_point_bound.get('neo4j')!r} gql={duplicate_point_bound.get('gql')!r}")
            failures += 1
        else:
            print("PASS duplicate point index settings: last value wins on both endpoints")
        expected_parameter_bounds = {
            "spatial.cartesian.min": [-4.0, -5.0],
            "spatial.cartesian.max": [4.0, 5.0],
        }
        parameter_bounds = {
            endpoint: {
                key: config.get(key)
                for key in expected_parameter_bounds
            }
            for endpoint, config in point_parameter_config.items()
        }
        if (
            set(parameter_bounds) != {"neo4j", "gql"}
            or parameter_bounds["neo4j"] != expected_parameter_bounds
            or parameter_bounds["gql"] != expected_parameter_bounds
        ):
            print(f"FAIL parameterized point index options: {parameter_bounds!r}")
            failures += 1
        else:
            print("PASS parameterized point index OPTIONS: configured bounds persist on both endpoints")
        for option_case in ("unknown key", "wrong dimension", "inverted bounds"):
            neo_code = point_config_error_codes.get("neo4j", {}).get(option_case)
            gql_code = point_config_error_codes.get("gql", {}).get(option_case)
            argument_error = "Neo.ClientError.Statement.ArgumentError"
            if (neo_version < (2025, 0) and neo_code == "Neo.DatabaseError.Statement.ExecutionFailed"
                    and gql_code == argument_error):
                # Neo4j 5.x reports this user error as an internal database
                # error; 2026.x and GrafQLite report it as the client's.
                print(f"NOT APPLICABLE: Neo4j 5.x reports point index {option_case} as {neo_code}; gql={gql_code}")
            elif neo_code != gql_code or neo_code != argument_error:
                print(f"FAIL point index {option_case} error code: neo4j={neo_code!r} gql={gql_code!r}")
                failures += 1
            else:
                print(f"PASS point index {option_case} error code: {neo_code}")
        if vector_options_supported.get("neo4j") != vector_options_supported.get("gql"):
            if not vector_options_supported.get("neo4j") and vector_options_supported.get("gql"):
                print("KNOWN GAP: this Neo4j Community target does not expose HNSW vector index settings; gql supports them")
            else:
                print(f"FAIL vector-option capability: neo4j={vector_options_supported.get('neo4j')!r} gql={vector_options_supported.get('gql')!r}")
                failures += 1
        if vector_quantization_type_supported.get("neo4j") != vector_quantization_type_supported.get("gql"):
            if not vector_quantization_type_supported.get("neo4j") and vector_quantization_type_supported.get("gql"):
                print("KNOWN GAP: Neo4j Community 5.26 rejects vector.quantization.type; gql retains it as a forward-compatible schema extension")
            else:
                print(f"FAIL vector quantization-type capability: neo4j={vector_quantization_type_supported.get('neo4j')!r} gql={vector_quantization_type_supported.get('gql')!r}")
                failures += 1
        if relationship_vector_supported.get("neo4j") != relationship_vector_supported.get("gql"):
            print(f"FAIL relationship-vector capability: neo4j={relationship_vector_supported.get('neo4j')!r} gql={relationship_vector_supported.get('gql')!r}")
            failures += 1
        if neo_indexes != gql_indexes:
            print(f"FAIL indexes: neo4j={neo_indexes!r} gql={gql_indexes!r}")
            failures += 1
        if neo_text_indexes != gql_text_indexes:
            print(f"FAIL text indexes: neo4j={neo_text_indexes!r} gql={gql_text_indexes!r}")
            failures += 1
        if neo_relationship_indexes != gql_relationship_indexes:
            print(f"FAIL relationship indexes: neo4j={neo_relationship_indexes!r} gql={gql_relationship_indexes!r}")
            failures += 1
        if neo_relationship_composite_indexes != gql_relationship_composite_indexes:
            print(f"FAIL composite relationship range indexes: neo4j={neo_relationship_composite_indexes!r} gql={gql_relationship_composite_indexes!r}")
            failures += 1
        if neo_fulltext != gql_fulltext:
            print(f"FAIL fulltext indexes: neo4j={neo_fulltext!r} gql={gql_fulltext!r}")
            failures += 1
        if neo_fulltext_multi != gql_fulltext_multi:
            print(f"FAIL multi-label fulltext indexes: neo4j={neo_fulltext_multi!r} gql={gql_fulltext_multi!r}")
            failures += 1
        def eventual_option(rows_for_index: list[dict[str, Any]]) -> Any:
            if not rows_for_index:
                return None
            return (rows_for_index[0].get("options") or {}).get("indexConfig", {}).get("fulltext.eventually_consistent")
        neo_eventual = eventual_option(neo_fulltext_eventual_rows)
        gql_eventual = eventual_option(gql_fulltext_eventual_rows)
        if neo_eventual != gql_eventual:
            print(f"FAIL fulltext eventually-consistent option: neo4j={neo_eventual!r} gql={gql_eventual!r}")
            failures += 1
        else:
            print("PASS fulltext eventually-consistent SHOW metadata")
        if neo_fulltext_rel != gql_fulltext_rel:
            print(f"FAIL relationship fulltext indexes: neo4j={neo_fulltext_rel!r} gql={gql_fulltext_rel!r}")
            failures += 1
        vector_keys = ("vector.dimensions", "vector.similarity_function")
        neo_vector_options = {r.get("name"): tuple((r.get("options") or {}).get("indexConfig", {}).get(k) for k in vector_keys) for r in neo_vector_rows}
        gql_vector_options = {r.get("name"): tuple((r.get("options") or {}).get("indexConfig", {}).get(k) for k in vector_keys) for r in gql_vector_rows}
        vector_option_mismatches = []
        for name in set(neo_vector_options) | set(gql_vector_options):
            for position, (neo_value, gql_value) in enumerate(zip(
                    neo_vector_options.get(name, ()), gql_vector_options.get(name, ()))):
                # Neo4j 5.20 omits vector dimensions from SHOW INDEXES even
                # though the configured value is accepted and enforced.
                if neo_value is not None and gql_value is not None and neo_value != gql_value:
                    vector_option_mismatches.append((name, position, neo_value, gql_value))
        if neo_vector != gql_vector or vector_option_mismatches:
            print(f"FAIL vector indexes: neo4j={neo_vector!r}/{neo_vector_options!r} gql={gql_vector!r}/{gql_vector_options!r}")
            failures += 1
        neo_vector_rel = {stable_index(r) for r in neo_index_rows if r.get("name") == names["vector_rel"]}
        gql_vector_rel = {stable_index(r) for r in gql_index_rows if r.get("name") == names["vector_rel"]}
        if neo_vector_rel != gql_vector_rel:
            print(f"FAIL relationship vector indexes: neo4j={neo_vector_rel!r} gql={gql_vector_rel!r}")
            failures += 1
    finally:
        for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
            try:
                with driver.session(database=database) as session:
                    for run_id in relationship_constraint_run_ids:
                        for label in (
                            "InteropRelationshipTypeAnchor",
                            "InteropRelationshipTypeTarget",
                            "InteropRelationshipKeyAnchor",
                            "InteropRelationshipKeyTarget",
                        ):
                            session.run(
                                f"MATCH (n:{label} {{runId: $runId}}) DETACH DELETE n",
                                runId=run_id,
                            ).consume()
                    session.run(
                        "MATCH (n:InteropPointPlace {runId: $runId}) DETACH DELETE n",
                        runId=point_index_run,
                    ).consume()
                    session.run(
                        "MATCH (n:InteropPointAnchor {runId: $runId}) DETACH DELETE n",
                        runId=point_index_run,
                    ).consume()
                    session.run(
                        "MATCH (n:InteropPointTarget {runId: $runId}) DETACH DELETE n",
                        runId=point_index_run,
                    ).consume()
                    session.run(
                        "MATCH (n:InteropCompositeAnchor {runId: $runId}) DETACH DELETE n",
                        runId=relationship_index_run,
                    ).consume()
                    session.run(
                        "MATCH (n:InteropCompositeTarget {runId: $runId}) DETACH DELETE n",
                        runId=relationship_index_run,
                    ).consume()
                    session.run(f"DROP CONSTRAINT {names['constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['composite_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['type_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_type_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_key_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_existence']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector_options']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['text_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['point_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['relationship_point_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['relationship_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['relationship_composite_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_multi']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_eventual']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_rel']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector_rel']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['generic_fulltext']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['generic_vector']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['point_parameter']} IF EXISTS").consume()
            except Exception:
                pass
            driver.close()
    if failures:
        return 1
    print("SCHEMA PARITY: PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main())
