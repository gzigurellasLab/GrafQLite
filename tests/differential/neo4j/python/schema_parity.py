#!/usr/bin/env python3
"""Compare the stable schema-administration surface of Neo4j and gql."""

from __future__ import annotations

import argparse
import sys
from typing import Any

from neo4j import GraphDatabase


def rows(session: Any, statement: str) -> list[dict[str, Any]]:
    return [dict(record) for record in session.run(statement)]


def stable_constraint(row: dict[str, Any]) -> tuple[Any, ...]:
    constraint_type = row.get("type")
    if constraint_type == "PROPERTY_UNIQUENESS":
        constraint_type = "UNIQUENESS"
    return (row.get("name"), constraint_type, row.get("entityType"),
            tuple(row.get("labelsOrTypes") or ()), tuple(row.get("properties") or ()))


def stable_index(row: dict[str, Any]) -> tuple[Any, ...]:
    return (row.get("name"), row.get("type"), row.get("entityType"),
            tuple(row.get("labelsOrTypes") or ()), tuple(row.get("properties") or ()))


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
    names = {"constraint": "interop_person_email", "index": "interop_person_name", "text_index": "interop_person_text_index", "relationship_index": "interop_rel_name",
             "composite_constraint": "interop_person_pair", "relationship_constraint": "interop_rel_email",
             "fulltext": "interop_person_text", "fulltext_multi": "interop_person_multi_text",
             "fulltext_eventual": "interop_person_eventual_text",
             "fulltext_rel": "interop_rel_text", "vector": "interop_person_vector",
             "vector_rel": "interop_rel_vector", "type_constraint": "interop_type_probe",
             "relationship_existence": "interop_rel_existence_probe",
             "vector_options": "interop_vector_options_probe",
             "vector_quantization_type": "interop_vector_quantization_type_probe",
             "generic_fulltext": "interop_generic_drop_fulltext",
             "generic_vector": "interop_generic_drop_vector"}
    failures = 0
    type_constraint_supported: dict[str, bool] = {}
    relationship_existence_supported: dict[str, bool] = {}
    vector_options_supported: dict[str, bool] = {}
    vector_quantization_type_supported: dict[str, bool] = {}
    relationship_vector_supported: dict[str, bool] = {}
    lookup_indexes: dict[str, list[tuple[Any, ...]]] = {}
    try:
        # Neo4j creates two token lookup indexes automatically. Their names
        # and IDs are generated, so compare only their stable shape.
        for endpoint, driver in (("neo4j", neo), ("gql", gql)):
            try:
                with driver.session() as session:
                    lookup_indexes[endpoint] = [
                        (row.get("type"), row.get("entityType"),
                         tuple(row.get("labelsOrTypes") or ()),
                         tuple(row.get("properties") or ()))
                        for row in rows(session, "SHOW LOOKUP INDEXES")
                    ]
            except Exception:
                lookup_indexes[endpoint] = []
        if lookup_indexes["neo4j"] != lookup_indexes["gql"]:
            print(f"FAIL SHOW LOOKUP INDEXES: neo4j={lookup_indexes['neo4j']!r} gql={lookup_indexes['gql']!r}")
            failures += 1
        for endpoint, driver in (("neo4j", neo), ("gql", gql)):
            with driver.session() as session:
                session.run(f"DROP CONSTRAINT {names['constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['composite_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['type_constraint']} IF EXISTS").consume()
                session.run(f"DROP CONSTRAINT {names['relationship_existence']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector_options']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['vector_quantization_type']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['generic_fulltext']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['generic_vector']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['text_index']} IF EXISTS").consume()
                session.run(f"DROP INDEX {names['relationship_index']} IF EXISTS").consume()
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
                # Keep this separate from the relationship uniqueness
                # constraint on r.email: Neo4j uses that constraint's backing
                # index and rejects a duplicate explicit range index.
                session.run(f"CREATE INDEX {names['relationship_index']} FOR ()-[r:InteropKnows]-() ON (r.indexed)").consume()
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
                        f"CREATE CONSTRAINT {names['relationship_existence']} "
                        "FOR ()-[r:InteropExistence]-() REQUIRE r.required IS NOT NULL"
                    ).consume()
                    relationship_existence_supported[endpoint] = True
                except Exception:
                    relationship_existence_supported[endpoint] = False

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

        with neo.session() as session:
            constraint_names = {names["constraint"], names["composite_constraint"], names["relationship_constraint"]}
            neo_constraints = {stable_constraint(r) for r in rows(session, "SHOW CONSTRAINTS") if r.get("name") in constraint_names}
            neo_index_rows = rows(session, "SHOW INDEXES")
            neo_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["index"]}
            neo_text_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["text_index"]}
            neo_relationship_indexes = {stable_index(r) for r in neo_index_rows if r.get("name") == names["relationship_index"]}
            neo_fulltext = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext"]}
            neo_fulltext_multi = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext_multi"]}
            neo_fulltext_eventual_rows = [r for r in neo_index_rows if r.get("name") == names["fulltext_eventual"]]
            neo_fulltext_rel = {stable_index(r) for r in neo_index_rows if r.get("name") == names["fulltext_rel"]}
            neo_vector_rows = [r for r in neo_index_rows if r.get("name") == names["vector"]]
            neo_vector = {stable_index(r) for r in neo_vector_rows}
        with gql.session() as session:
            gql_constraints = {stable_constraint(r) for r in rows(session, "SHOW CONSTRAINTS") if r.get("name") in constraint_names}
            gql_index_rows = rows(session, "SHOW INDEXES")
            gql_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["index"]}
            gql_text_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["text_index"]}
            gql_relationship_indexes = {stable_index(r) for r in gql_index_rows if r.get("name") == names["relationship_index"]}
            gql_fulltext = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext"]}
            gql_fulltext_multi = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext_multi"]}
            gql_fulltext_eventual_rows = [r for r in gql_index_rows if r.get("name") == names["fulltext_eventual"]]
            gql_fulltext_rel = {stable_index(r) for r in gql_index_rows if r.get("name") == names["fulltext_rel"]}
            gql_vector_rows = [r for r in gql_index_rows if r.get("name") == names["vector"]]
            gql_vector = {stable_index(r) for r in gql_vector_rows}
        fixture_index_names = {
            "RANGE": {names["index"], names["relationship_index"], *constraint_names},
            "TEXT": {names["text_index"]},
            "FULLTEXT": {names["fulltext"], names["fulltext_multi"], names["fulltext_eventual"], names["fulltext_rel"]},
            "VECTOR": {names["vector"], names["vector_rel"]},
        }
        for statement, index_type in (("SHOW RANGE INDEXES", "RANGE"), ("SHOW TEXT INDEXES", "TEXT"), ("SHOW FULLTEXT INDEXES", "FULLTEXT"), ("SHOW VECTOR INDEXES", "VECTOR")):
            with neo.session() as session:
                neo_view = {stable_index(r) for r in rows(session, statement) if r.get("type") == index_type and r.get("name") in fixture_index_names[index_type] and r.get("name") != names["vector_options"]}
            with gql.session() as session:
                gql_view = {stable_index(r) for r in rows(session, statement) if r.get("type") == index_type and r.get("name") in fixture_index_names[index_type] and r.get("name") != names["vector_options"]}
            if neo_view != gql_view:
                print(f"FAIL {statement}: neo4j={neo_view!r} gql={gql_view!r}")
                failures += 1
        if neo_constraints != gql_constraints:
            print(f"FAIL constraints: neo4j={neo_constraints!r} gql={gql_constraints!r}")
            failures += 1
        pipeline_query = f"SHOW INDEXES YIELD name WHERE name = '{names['index']}' RETURN name"
        with neo.session() as session:
            neo_pipeline = [row["name"] for row in rows(session, pipeline_query)]
        with gql.session() as session:
            gql_pipeline = [row["name"] for row in rows(session, pipeline_query)]
        if neo_pipeline != gql_pipeline:
            print(f"FAIL SHOW INDEXES pipeline: neo4j={neo_pipeline!r} gql={gql_pipeline!r}")
            failures += 1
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
            if neo_eventual is None and gql_eventual is True:
                print("KNOWN GAP: Neo4j Community may omit fulltext.eventually_consistent from SHOW INDEXES metadata; gql persists and exposes it")
            else:
                print(f"FAIL fulltext eventually-consistent option: neo4j={neo_eventual!r} gql={gql_eventual!r}")
                failures += 1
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
        for driver in (neo, gql):
            try:
                with driver.session() as session:
                    session.run(f"DROP CONSTRAINT {names['constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['composite_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['type_constraint']} IF EXISTS").consume()
                    session.run(f"DROP CONSTRAINT {names['relationship_existence']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector_options']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['text_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['relationship_index']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_multi']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_eventual']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['fulltext_rel']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['vector_rel']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['generic_fulltext']} IF EXISTS").consume()
                    session.run(f"DROP INDEX {names['generic_vector']} IF EXISTS").consume()
            except Exception:
                pass
            driver.close()
    if failures:
        return 1
    print("SCHEMA PARITY: PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main())
