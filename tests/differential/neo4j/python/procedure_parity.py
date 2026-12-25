#!/usr/bin/env python3
"""Compare the common Neo4j/gql procedure surface over Bolt.

Neo4j releases do not expose the same SHOW PROCEDURES columns, so this gate
compares stable metadata, catalog output, entity identities, and the score
contracts for full-text and vector procedures while ignoring version drift.
"""

from __future__ import annotations

import argparse
import re
import sys
from typing import Any

from neo4j import GraphDatabase

from differential_parity import language_prefix, mask_enterprise_columns, server_info


COMMON = (
    "db.labels",
    "db.ping",
    "db.awaitIndex",
    "db.awaitIndexes",
    "dbms.showCurrentUser",
    "db.info",
    "dbms.info",
    "dbms.listCapabilities",
    "dbms.listConfig",
    "db.stats.retrieve",
    "db.stats.retrieveAllAnonymized",
    "db.stats.status",
    "db.stats.collect",
    "db.stats.stop",
    "db.stats.clear",
    "dbms.queryJmx",
    "dbms.listConnections",
    "db.clearQueryCaches",
    "db.relationshipTypes",
    "db.propertyKeys",
    "db.index.fulltext.queryNodes",
    "db.index.fulltext.queryRelationships",
    "db.index.fulltext.listAvailableAnalyzers",
    "db.index.fulltext.awaitEventuallyConsistentIndexRefresh",
    "tx.getMetaData",
    "tx.setMetaData",
    "db.index.vector.queryNodes",
    "db.index.vector.queryRelationships",
    "db.index.vector.createNodeIndex",
    "db.createLabel",
    "db.createProperty",
    "db.createRelationshipType",
    "dbms.killConnection",
    "dbms.killConnections",
    "db.schema.nodeTypeProperties",
    "db.schema.relTypeProperties",
    "db.create.setNodeVectorProperty",
    "db.create.setRelationshipVectorProperty",
    "db.create.setVectorProperty",
    "dbms.components",
    "db.resampleIndex",
    "db.resampleOutdatedIndexes",
    "db.prepareForReplanning",
    "dbms.upgradeStatus",
    "dbms.upgrade",
)

# Catalog metadata that Neo4j itself changed between releases. GrafQLite reports
# the newest form, so an older oracle legitimately differs. Each entry is
# (first release with the new value, old value, new value); a difference is
# accepted only below that release and only between exactly these two values.
CHANGED_METADATA = {
    ("db.prepareForReplanning", "description"): (
        (2025, 0),
        "Triggers an index resample and waits for it to complete, and after that clears query caches. "
        "After this procedure has finished queries will be planned using the latest database statistics.",
        "Triggers an index resample and waits for its completion. If the wait time is 0, it skips waiting. "
        "After that, the procedure clears query caches. Once the process is complete, queries are planned "
        "using the latest database statistics.",
    ),
    # Replaced by the SEARCH clause, which no 5.x release has.
    ("db.index.vector.queryNodes", "option"): ((2025, 0), {"deprecated": False}, {"deprecated": True}),
    ("db.index.vector.queryRelationships", "option"): ((2025, 0), {"deprecated": False}, {"deprecated": True}),
    # Replaced by CREATE VECTOR INDEX.
    ("db.index.vector.createNodeIndex", "option"): ((5, 26), {"deprecated": False}, {"deprecated": True}),
}

# Setting that no Neo4j 5.x Community server lists, with GrafQLite's defaults.
THROUGHPUT_SETTING = ("db.checkpoint.throughput.limit", None, True, None, None, False)


def changed_metadata(neo4j_version: tuple[int, int], name: str, field: str, neo: Any, gql: Any) -> bool:
    """Report whether a difference is only Neo4j's own change in a later release."""
    since, old, new = CHANGED_METADATA.get((name, field), ((0, 0), None, None))
    if neo4j_version >= since or neo != old or gql != new:
        return False
    print(f"NOT APPLICABLE: {name} {field} changed after Neo4j {'.'.join(map(str, neo4j_version))}; "
          f"neo4j={neo!r} gql={gql!r}")
    return True


def rows(driver: Any, statement: str, **params: Any) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [dict(record) for record in session.run(statement, params)]


def rows_on_database(driver: Any, database: str, statement: str) -> list[dict[str, Any]]:
    with driver.session(database=database) as session:
        return [dict(record) for record in session.run(statement)]


def stable_metadata(driver: Any) -> dict[str, tuple[Any, ...]]:
    result: dict[str, tuple[Any, ...]] = {}
    for row in rows(driver, "SHOW PROCEDURES"):
        name = row.get("name")
        if name in COMMON:
            result[name] = (
                row.get("mode"),
                row.get("worksOnSystem"),
                row.get("worksOnSystemDatabase"),
                row.get("admin"),
            )
    return result


def signature_shape(signature: str | None) -> tuple[tuple[str, ...], tuple[str, ...]]:
    """Extract ordered argument/output names from Neo4j-style signatures.

    Neo4j releases vary in type spelling (notably VECTOR and LIST syntax),
    while argument and output names are the stable callable contract.  Keep
    the comparison semantic without treating harmless type-text formatting as
    a false incompatibility.
    """
    if not signature:
        return (), ()
    # The type grammar contains nested parentheses and angle brackets, so a
    # balanced parser would be overkill for this gate.  `::` is the stable
    # delimiter before every declared argument/output name in Neo4j's display
    # form; collecting those names preserves their callable order.
    names = tuple(re.findall(r"([A-Za-z_][A-Za-z0-9_]*)\s*::", signature))
    return names, ()


def stable_signatures(driver: Any) -> dict[str, tuple[tuple[str, ...], tuple[str, ...]]]:
    result: dict[str, tuple[tuple[str, ...], tuple[str, ...]]] = {}
    for row in rows(driver, "SHOW PROCEDURES"):
        name = row.get("name")
        if name in COMMON:
            result[name] = signature_shape(row.get("signature"))
    return result


def stable_descriptions(driver: Any) -> dict[str, str | None]:
    return {
        row["name"]: row.get("description")
        for row in rows(driver, "SHOW PROCEDURES")
        if row.get("name") in COMMON
    }


def stable_options(driver: Any) -> dict[str, dict[str, Any]]:
    return {
        row["name"]: row.get("option") or {}
        for row in rows(driver, "SHOW PROCEDURES YIELD name, option RETURN name, option")
        if row.get("name") in COMMON
    }


def prepare(driver: Any) -> None:
    for statement in (
        "DROP INDEX proc_docs IF EXISTS",
        "DROP INDEX proc_rel IF EXISTS",
        "DROP INDEX proc_vectors IF EXISTS",
        "DROP VECTOR INDEX proc_vectors IF EXISTS",
        "DROP INDEX proc_rel_vectors IF EXISTS",
        "DROP VECTOR INDEX proc_rel_vectors IF EXISTS",
        "DROP INDEX proc_english IF EXISTS",
        "DROP INDEX proc_german IF EXISTS",
        "DROP INDEX proc_french IF EXISTS",
        "DROP INDEX proc_italian IF EXISTS",
        "DROP INDEX proc_spanish IF EXISTS",
        "DROP INDEX proc_resample IF EXISTS",
    ):
        try:
            rows(driver, statement)
        except Exception:
            pass
    try:
        # Neo4j applies schema drops asynchronously; let the catalog settle
        # before recreating the same label/property fixtures.
        rows(driver, "CALL db.awaitIndexes(30)")
    except Exception:
        pass
    with driver.session() as session:
        session.run("MATCH (n) DETACH DELETE n").consume()
        session.run("CREATE (:ProcDoc {title: 'Graph Search', body: 'procedure test', embedding: [1.0, 0.0]})").consume()
        session.run("CREATE (:ProcDoc {title: 'Graph Other', body: 'unrelated', embedding: [0.0, 1.0]})").consume()
        session.run("CREATE (:ProcDoc {title: 'Graphology', body: 'token boundary probe', embedding: [0.2, 0.8]})").consume()
        session.run("CREATE (:ProcDoc {title: 'the', body: 'stop word probe', embedding: [0.5, 0.5]})").consume()
        session.run("CREATE (:ProcDoc {title: 'running', body: 'stemming probe', embedding: [0.3, 0.7]})").consume()
        session.run("CREATE (:ProcOther {title: 'out-of-scope', embedding: [1.0, 0.0]})").consume()
        session.run("CREATE (:ProcDoc {title: 'der graph', german_title: 'der graph', body: 'german analyzer probe'})").consume()
        session.run("CREATE (:ProcDoc {title: 'le graph', french_title: 'le graph', body: 'french analyzer probe'})").consume()
        session.run("CREATE (:ProcDoc {title: 'il graph', italian_title: 'il graph', body: 'italian analyzer probe'})").consume()
        session.run("CREATE (:ProcDoc {title: 'el graph', spanish_title: 'el graph', body: 'spanish analyzer probe'})").consume()
        session.run("MATCH (a:ProcDoc {title:'Graph Search'}), (b:ProcDoc {title:'Graph Other'}) CREATE (a)-[:PROC_REL {note:'Graph link', embedding:[1.0, 0.0]}]->(b)").consume()
        session.run("CREATE FULLTEXT INDEX proc_docs FOR (n:ProcDoc) ON EACH [n.title, n.body]").consume()
        session.run("CREATE FULLTEXT INDEX proc_rel FOR ()-[r:PROC_REL]-() ON EACH [r.note]").consume()
        session.run("CREATE FULLTEXT INDEX proc_english FOR (n:ProcDoc) ON EACH [n.title] OPTIONS {indexConfig: {`fulltext.analyzer`: 'english'}}").consume()
        session.run("CREATE FULLTEXT INDEX proc_german FOR (n:ProcDoc) ON EACH [n.german_title] OPTIONS {indexConfig: {`fulltext.analyzer`: 'german'}}").consume()
        session.run("CREATE FULLTEXT INDEX proc_french FOR (n:ProcDoc) ON EACH [n.french_title] OPTIONS {indexConfig: {`fulltext.analyzer`: 'french'}}").consume()
        session.run("CREATE FULLTEXT INDEX proc_italian FOR (n:ProcDoc) ON EACH [n.italian_title] OPTIONS {indexConfig: {`fulltext.analyzer`: 'italian'}}").consume()
        session.run("CREATE FULLTEXT INDEX proc_spanish FOR (n:ProcDoc) ON EACH [n.spanish_title] OPTIONS {indexConfig: {`fulltext.analyzer`: 'spanish'}}").consume()
        session.run("CREATE VECTOR INDEX proc_vectors FOR (n:ProcDoc) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}").consume()
        session.run("CREATE VECTOR INDEX proc_rel_vectors FOR ()-[r:PROC_REL]-() ON (r.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}").consume()
        session.run("CREATE RANGE INDEX proc_resample FOR (n:ProcDoc) ON (n.title)").consume()
        # Keep setter coverage independent from the ANN fixture: Neo4j's
        # Community vector index may still be repopulating immediately after
        # a setter mutates an indexed property.
        session.run("MATCH (n:ProcDoc {title: 'Graph Other'}) CALL db.create.setNodeVectorProperty(n, 'setter_embedding', [0.0, 1.0]) RETURN n").consume()
        session.run("MATCH ()-[r:PROC_REL]->() CALL db.create.setRelationshipVectorProperty(r, 'setter_embedding', [1.0, 0.0]) RETURN r").consume()
        # Numeric score comparisons must not race asynchronous vector
        # population on Neo4j.
        try:
            session.run("CALL db.awaitIndexes(30)").consume()
        except Exception:
            pass


def cleanup(driver: Any) -> None:
    for statement in (
        "DROP INDEX proc_docs IF EXISTS",
        "DROP INDEX proc_rel IF EXISTS",
        "DROP INDEX proc_vectors IF EXISTS",
        "DROP VECTOR INDEX proc_vectors IF EXISTS",
        "DROP INDEX proc_rel_vectors IF EXISTS",
        "DROP VECTOR INDEX proc_rel_vectors IF EXISTS",
        "DROP INDEX proc_english IF EXISTS",
        "DROP INDEX proc_german IF EXISTS",
        "DROP INDEX proc_french IF EXISTS",
        "DROP INDEX proc_italian IF EXISTS",
        "DROP INDEX proc_spanish IF EXISTS",
        "MATCH (n) DETACH DELETE n",
    ):
        try:
            rows(driver, statement)
        except Exception:
            pass


def procedure_rows(driver: Any, statement: str) -> list[tuple[Any, ...]]:
    return [tuple(row.values()) for row in rows(driver, statement)]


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
    failures = 0
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        neo_version, neo_edition = server_info(neo)
        cypher5 = language_prefix(neo_version, 5)
        neo_meta = stable_metadata(neo)
        gql_meta = stable_metadata(gql)
        neo_signatures = stable_signatures(neo)
        gql_signatures = stable_signatures(gql)
        neo_descriptions = stable_descriptions(neo)
        gql_descriptions = stable_descriptions(gql)
        neo_options = stable_options(neo)
        gql_options = stable_options(gql)
        for name in COMMON:
            if name not in neo_meta or name not in gql_meta:
                print(f"FAIL missing common procedure {name}: neo4j={name in neo_meta} gql={name in gql_meta}")
                failures += 1
        for name in COMMON:
            if name in neo_meta and name in gql_meta:
                # Neo4j 5.20/5.24 omit some null metadata columns; compare
                # only fields present on both sides.
                left, right = neo_meta[name], gql_meta[name]
                for index, field in enumerate(("mode", "worksOnSystem", "worksOnSystemDatabase", "admin")):
                    if left[index] is not None and right[index] is not None and left[index] != right[index]:
                        print(f"FAIL metadata {name} {field}: neo4j={left[index]!r} gql={right[index]!r}")
                        failures += 1
        for name in COMMON:
            # Neo4j 5.20/5.24 may omit the signature column entirely from
            # SHOW PROCEDURES; compare shapes whenever both servers expose it.
            if (name in neo_signatures and name in gql_signatures
                    and neo_signatures[name][0] and gql_signatures[name][0]
                    and neo_signatures[name] != gql_signatures[name]):
                print(f"FAIL signature shape {name}: neo4j={neo_signatures[name]!r} gql={gql_signatures[name]!r}")
                failures += 1
        for name in COMMON:
            if name in neo_descriptions and name in gql_descriptions and neo_descriptions[name] != gql_descriptions[name]:
                if changed_metadata(neo_version, name, "description", neo_descriptions[name], gql_descriptions[name]):
                    continue
                print(f"FAIL description {name}: neo4j={neo_descriptions[name]!r} gql={gql_descriptions[name]!r}")
                failures += 1
        for name in COMMON:
            if name in neo_options and name in gql_options and neo_options[name] != gql_options[name]:
                if changed_metadata(neo_version, name, "option", neo_options[name], gql_options[name]):
                    continue
                print(f"FAIL option metadata {name}: neo4j={neo_options[name]!r} gql={gql_options[name]!r}")
                failures += 1

        pipeline_query = (
            "SHOW PROCEDURES YIELD name WHERE name IN "
            "['db.ping', 'db.awaitIndex', 'db.awaitIndexes'] "
            "RETURN name ORDER BY name"
        )
        neo_pipeline = [row["name"] for row in rows(neo, pipeline_query)]
        gql_pipeline = [row["name"] for row in rows(gql, pipeline_query)]
        if neo_pipeline != gql_pipeline:
            print(f"FAIL SHOW PROCEDURES pipeline: neo4j={neo_pipeline!r} gql={gql_pipeline!r}")
            failures += 1

        config_query = (
            "CALL dbms.listConfig('db.checkpoint') YIELD name, value, dynamic, "
            "defaultValue, startupValue, explicitlySet RETURN name, value, dynamic, "
            "defaultValue, startupValue, explicitlySet ORDER BY name"
        )
        neo_config = [tuple(row[key] for key in ("name", "value", "dynamic", "defaultValue", "startupValue", "explicitlySet")) for row in rows(neo, config_query)]
        gql_config = [tuple(row[key] for key in ("name", "value", "dynamic", "defaultValue", "startupValue", "explicitlySet")) for row in rows(gql, config_query)]
        if neo_version < (2025, 0) and THROUGHPUT_SETTING in gql_config and all(
                row[0] != THROUGHPUT_SETTING[0] for row in neo_config):
            print(f"NOT APPLICABLE: this Neo4j {neo_edition} server has no {THROUGHPUT_SETTING[0]} setting")
            gql_config.remove(THROUGHPUT_SETTING)
        if neo_config != gql_config:
            print(f"FAIL dbms.listConfig: neo4j={neo_config!r} gql={gql_config!r}")
            failures += 1

        stats_status = "CALL db.stats.status() YIELD section, status, data RETURN section, status, data"
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            status_rows = rows(driver, stats_status)
            if len(status_rows) != 1 or status_rows[0].get("section") != "QUERIES" or status_rows[0].get("status") not in {"collecting", "stopped", "idle"} or not isinstance(status_rows[0].get("data"), dict):
                print(f"FAIL db.stats.status on {endpoint}: {status_rows!r}")
                failures += 1

        # The stable administration contract is the lifecycle, not the
        # implementation-specific query counters or the process-global
        # initial state. Neo4j may already be collecting when this gate starts,
        # while a fresh gql process starts idle. Compare the transitions after
        # the explicit operations instead of making that incidental state a
        # parity failure.
        stats_lifecycle = []
        for driver in (neo, gql):
            initial = rows(driver, stats_status)
            rows(driver, "CALL db.stats.collect('QUERIES') YIELD section, success RETURN section, success")
            collecting = rows(driver, stats_status)
            rows(driver, "CALL db.stats.stop('QUERIES') YIELD section, success RETURN section, success")
            stopped = rows(driver, stats_status)
            cleared = rows(driver, "CALL db.stats.clear('QUERIES') YIELD section, success RETURN section, success")
            stats_lifecycle.append((initial, collecting, stopped, cleared))
        collecting_statuses = [lifecycle[1][0].get("status") for lifecycle in stats_lifecycle]
        stopped_statuses = [lifecycle[2][0].get("status") for lifecycle in stats_lifecycle]
        cleared_successes = [lifecycle[3][0].get("success") for lifecycle in stats_lifecycle]
        if collecting_statuses != ["collecting", "collecting"] or any(
            status not in {"idle", "stopped"} for status in stopped_statuses
        ) or cleared_successes != [True, True]:
            print(f"FAIL db.stats lifecycle transitions: neo4j={stats_lifecycle[0]!r} gql={stats_lifecycle[1]!r}")
            failures += 1

        # A deliberately absent domain is deterministic across Community and
        # gql. The wildcard JMX surface remains a documented gap because gql
        # has no JVM management runtime to enumerate.
        jmx_probe = "CALL dbms.queryJmx('gql.compatibility.no_such_domain:*') YIELD name, description, attributes RETURN name, description, attributes"
        neo_jmx = rows(neo, jmx_probe)
        gql_jmx = rows(gql, jmx_probe)
        if neo_jmx != gql_jmx:
            print(f"FAIL dbms.queryJmx empty-domain probe: neo4j={neo_jmx!r} gql={gql_jmx!r}")
            failures += 1
        def jmx_error_code(driver: Any) -> str | None:
            try:
                rows(driver, "CALL dbms.queryJmx('*') YIELD name RETURN name")
            except Exception as exc:
                return getattr(exc, "code", None)
            return None
        neo_jmx_error = jmx_error_code(neo)
        gql_jmx_error = jmx_error_code(gql)
        if neo_jmx_error != gql_jmx_error:
            print(f"FAIL dbms.queryJmx malformed-pattern error: neo4j={neo_jmx_error!r} gql={gql_jmx_error!r}")
            failures += 1
        stats_query = "CALL db.stats.retrieve('GRAPH COUNTS') YIELD section, data RETURN section, data"
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            stats_rows = rows(driver, stats_query)
            if len(stats_rows) != 1 or stats_rows[0].get("section") != "GRAPH COUNTS" or not isinstance(stats_rows[0].get("data"), dict):
                print(f"FAIL db.stats.retrieve on {endpoint}: {stats_rows!r}")
                failures += 1
            else:
                indexes = stats_rows[0]["data"].get("indexes", [])
                for index in indexes:
                    if index.get("indexType") != "LOOKUP":
                        continue
                    if not isinstance(index.get("properties"), list):
                        print(f"FAIL db.stats.lookup properties on {endpoint}: {index!r}")
                        failures += 1
                    schema_key = "relationshipTypes" if index.get("relationshipTypes") is not None else "labels"
                    if not isinstance(index.get(schema_key), list):
                        print(f"FAIL db.stats.lookup {schema_key} on {endpoint}: {index!r}")
                        failures += 1
        anonymized_query = "CALL db.stats.retrieveAllAnonymized('parity-token') YIELD section, data RETURN section, data"
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            anonymized_rows = rows(driver, anonymized_query)
            sections = [row.get("section") for row in anonymized_rows]
            # Neo4j releases vary on whether the anonymized collector emits
            # QUERIES (5.26 may omit it); META and GRAPH COUNTS are stable.
            required = {"META", "GRAPH COUNTS"}
            if not required.issubset(sections) or any(not isinstance(row.get("data"), dict) for row in anonymized_rows):
                print(f"FAIL db.stats.retrieveAllAnonymized on {endpoint}: {anonymized_rows!r}")
                failures += 1

        prepare(neo)
        prepare(gql)
        resample_calls = (
            "CALL db.resampleIndex('proc_resample')",
            "CALL db.resampleOutdatedIndexes()",
            "CALL db.prepareForReplanning()",
            "CALL db.prepareForReplanning(0)",
        )
        for statement in resample_calls:
            for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
                result = rows(driver, statement)
                if result:
                    print(f"FAIL {statement} on {endpoint}: expected no rows, got {result!r}")
                    failures += 1
        catalog_cases = {
            "labels": "CALL db.labels() YIELD label RETURN label ORDER BY label",
            "relationshipTypes": "CALL db.relationshipTypes() YIELD relationshipType RETURN relationshipType ORDER BY relationshipType",
            "propertyKeys": "CALL db.propertyKeys() YIELD propertyKey RETURN propertyKey ORDER BY propertyKey",
        }
        for label, statement in catalog_cases.items():
            left = procedure_rows(neo, statement)
            right = procedure_rows(gql, statement)
            if label == "propertyKeys":
                # Neo4j keeps property-key tokens after MATCH ... DELETE and
                # after schema cleanup; gql reports keys present in the live
                # graph. Compare the keys introduced by this fixture rather
                # than historical token metadata from an earlier gate.
                fixture_keys = {"title", "body", "embedding", "note"}
                left = [row for row in left if row and row[0] in fixture_keys]
                right = [row for row in right if row and row[0] in fixture_keys]
            elif label == "labels":
                left = [row for row in left if row and row[0] == "ProcDoc"]
                right = [row for row in right if row and row[0] == "ProcDoc"]
            elif label == "relationshipTypes":
                left = [row for row in left if row and row[0] == "PROC_REL"]
                right = [row for row in right if row and row[0] == "PROC_REL"]
            if left != right:
                print(f"FAIL {label}: neo4j={left!r} gql={right!r}")
                failures += 1

        for label, statement, key in (
            ("node-fulltext", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph') YIELD node, score RETURN node.title AS title", "title"),
            ("relationship-fulltext", "CALL db.index.fulltext.queryRelationships('proc_rel', 'graph') YIELD relationship, score RETURN relationship.note AS note", "note"),
        ):
            left = {row[key] for row in rows(neo, statement)}
            right = {row[key] for row in rows(gql, statement)}
            if left != right:
                print(f"FAIL {label}: neo4j={left!r} gql={right!r}")
                failures += 1

        for label, statement in (
            ("node-fulltext-options", "CALL db.index.fulltext.queryNodes('proc_docs', 'search', {limit: 1}) YIELD node, score RETURN node.title AS title"),
            ("relationship-fulltext-options", "CALL db.index.fulltext.queryRelationships('proc_rel', 'graph', {skip: 0, limit: 1}) YIELD relationship, score RETURN relationship.note AS note"),
            ("vector-query", "CALL db.index.vector.queryNodes('proc_vectors', 1, [1.0, 0.0]) YIELD node, score RETURN node.title AS title"),
            ("vector-query-scope", "CALL db.index.vector.queryNodes('proc_vectors', 2, [1.0, 0.0]) YIELD node, score RETURN node.title AS title"),
            ("relationship-vector-query", "CALL db.index.vector.queryRelationships('proc_rel_vectors', 1, [1.0, 0.0]) YIELD relationship, score RETURN relationship.note AS note"),
            ("standard-token-boundary", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph') YIELD node, score RETURN node.title AS title"),
            ("simple-token-boundary", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph', {analyzer: 'simple'}) YIELD node, score RETURN node.title AS title"),
            ("classic-token-boundary", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph', {analyzer: 'classic'}) YIELD node, score RETURN node.title AS title"),
            ("stop-token-boundary", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph', {analyzer: 'stop'}) YIELD node, score RETURN node.title AS title"),
            ("standard-no-stop-words", "CALL db.index.fulltext.queryNodes('proc_docs', 'the', {analyzer: 'standard-no-stop-words'}) YIELD node, score RETURN node.title AS title"),
            ("unicode-whitespace", "CALL db.index.fulltext.queryNodes('proc_docs', 'graph', {analyzer: 'unicode_whitespace'}) YIELD node, score RETURN node.title AS title"),
        ):
            result_key = "note" if label.startswith("relationship") else "title"
            left = [row[result_key] for row in rows(neo, statement)]
            right = [row[result_key] for row in rows(gql, statement)]
            # Lucene does not define a stable order for equal-score hits;
            # compare membership for the tokenization probes while keeping
            # ordered comparison for the unique/limited and vector cases.
            unordered = label.endswith("token-boundary") or label == "unicode-whitespace"
            if (set(left) != set(right)) if unordered else (left != right):
                print(f"FAIL {label}: neo4j={left!r} gql={right!r}")
                failures += 1

        fulltext_score_probe = "CALL db.index.fulltext.queryNodes('proc_docs', 'graph') YIELD node, score RETURN node.title AS title, score ORDER BY score DESC"
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            score_rows = rows(driver, fulltext_score_probe)
            scores = [row.get("score") for row in score_rows]
            if any(not isinstance(score, (int, float)) or score < 0 for score in scores) or scores != sorted(scores, reverse=True):
                print(f"FAIL fulltext score contract on {endpoint}: {score_rows!r}")
                failures += 1

        vector_score_probe = "CALL db.index.vector.queryNodes('proc_vectors', 3, [-1.0, 0.0]) YIELD node, score RETURN node.title AS title, score"
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            probe_rows = rows(driver, vector_score_probe)
            if not probe_rows or any(not isinstance(row.get("score"), (int, float)) or not 0.0 <= row["score"] <= 1.0 for row in probe_rows):
                print(f"FAIL vector score range on {endpoint}: {probe_rows!r}")
                failures += 1

        for label, statement in (
            ("node-schema", f"{cypher5}CALL db.schema.nodeTypeProperties() YIELD nodeType, nodeLabels, propertyName, propertyTypes, mandatory RETURN nodeType, nodeLabels, propertyName, propertyTypes, mandatory ORDER BY nodeType, propertyName"),
            ("relationship-schema", f"{cypher5}CALL db.schema.relTypeProperties() YIELD relType, propertyName, propertyTypes, mandatory RETURN relType, propertyName, propertyTypes, mandatory ORDER BY relType, propertyName"),
        ):
            left = procedure_rows(neo, statement)
            right = procedure_rows(gql, statement)
            if left != right:
                print(f"FAIL {label}: neo4j={left!r} gql={right!r}")
                failures += 1

        english_stopword = "CALL db.index.fulltext.queryNodes('proc_english', 'the') YIELD node, score RETURN node.title AS title"
        left = rows(neo, english_stopword)
        right = rows(gql, english_stopword)
        if left != right:
            print(f"FAIL english-stopword-query: neo4j={left!r} gql={right!r}")
            failures += 1

        english_stemming = "CALL db.index.fulltext.queryNodes('proc_english', 'run') YIELD node, score RETURN node.title AS title ORDER BY title"
        left = [row["title"] for row in rows(neo, english_stemming)]
        right = [row["title"] for row in rows(gql, english_stemming)]
        if left != right:
            print(f"FAIL english-stemming-query: neo4j={left!r} gql={right!r}")
            failures += 1

        for analyzer, stopword in (("german", "der"), ("french", "le"), ("italian", "il"), ("spanish", "el")):
            for suffix, query in (("stopword", f"{stopword} graph"), ("token-boundary", "graph")):
                statement = f"CALL db.index.fulltext.queryNodes('proc_{analyzer}', '{query}') YIELD node, score RETURN node.title AS title"
                left = {row["title"] for row in rows(neo, statement)}
                right = {row["title"] for row in rows(gql, statement)}
                if left != right:
                    print(f"FAIL {analyzer}-{suffix}-query: neo4j={left!r} gql={right!r}")
                    failures += 1

        analyzer_statement = "CALL db.index.fulltext.listAvailableAnalyzers() YIELD analyzer, stopwords RETURN analyzer, stopwords ORDER BY analyzer"
        neo_analyzer_catalog = rows(neo, analyzer_statement)
        gql_analyzer_catalog = rows(gql, analyzer_statement)
        analyzer_rows = {row["analyzer"] for row in neo_analyzer_catalog}
        gql_analyzer_rows = {row["analyzer"] for row in gql_analyzer_catalog}
        if analyzer_rows != gql_analyzer_rows:
            print(f"FAIL fulltext-analyzers: neo4j={sorted(analyzer_rows)!r} gql={sorted(gql_analyzer_rows)!r}")
            failures += 1
        neo_english_stopwords = next((set(row.get("stopwords") or ()) for row in neo_analyzer_catalog if row.get("analyzer") == "english"), set())
        gql_english_stopwords = next((set(row.get("stopwords") or ()) for row in gql_analyzer_catalog if row.get("analyzer") == "english"), set())
        if neo_english_stopwords != gql_english_stopwords:
            print(f"FAIL english-stopwords: neo4j={sorted(neo_english_stopwords)!r} gql={sorted(gql_english_stopwords)!r}")
            failures += 1
        for analyzer in ("classic", "standard", "standard-folding", "stop"):
            neo_stopwords = next((set(row.get("stopwords") or ()) for row in neo_analyzer_catalog if row.get("analyzer") == analyzer), set())
            gql_stopwords = next((set(row.get("stopwords") or ()) for row in gql_analyzer_catalog if row.get("analyzer") == analyzer), set())
            if neo_stopwords != gql_stopwords:
                print(f"FAIL {analyzer}-stopwords: neo4j={sorted(neo_stopwords)!r} gql={sorted(gql_stopwords)!r}")
                failures += 1
        for analyzer in ("german", "french", "italian", "spanish"):
            neo_stopwords = next((set(row.get("stopwords") or ()) for row in neo_analyzer_catalog if row.get("analyzer") == analyzer), set())
            gql_stopwords = next((set(row.get("stopwords") or ()) for row in gql_analyzer_catalog if row.get("analyzer") == analyzer), set())
            if neo_stopwords != gql_stopwords:
                print(f"FAIL {analyzer}-stopwords: neo4j={sorted(neo_stopwords)!r} gql={sorted(gql_stopwords)!r}")
                failures += 1

        for driver, label in ((neo, "neo4j"), (gql, "gql")):
            components = rows(driver, "CALL dbms.components() YIELD name, versions, edition RETURN name, versions, edition")
            if not components or any(not row.get("name") or not row.get("versions") or not row.get("edition") for row in components):
                print(f"FAIL dbms.components on {label}: {components!r}")
                failures += 1
        neo_user = rows(neo, "CALL dbms.showCurrentUser() YIELD username, roles, flags RETURN username, roles, flags")
        gql_user = rows(gql, "CALL dbms.showCurrentUser() YIELD username, roles, flags RETURN username, roles, flags")
        if neo_edition != "enterprise":
            # Community has no roles and always returns null for them;
            # GrafQLite implements roles for authenticated users.
            masked_user = mask_enterprise_columns(neo_user, gql_user, ("roles",))
            if masked_user != gql_user:
                print(f"NOT APPLICABLE: Neo4j {neo_edition} has no roles in dbms.showCurrentUser; gql={gql_user!r}")
            gql_user = masked_user
        if [(row.get("username"), row.get("flags")) for row in neo_user] != [(row.get("username"), row.get("flags")) for row in gql_user]:
            print(f"FAIL dbms.showCurrentUser identity: neo4j={neo_user!r} gql={gql_user!r}")
            failures += 1
        elif [(row.get("roles")) for row in neo_user] != [(row.get("roles")) for row in gql_user]:
            print(f"FAIL dbms.showCurrentUser roles metadata: neo4j={neo_user!r} gql={gql_user!r}")
            failures += 1
        for statement, label in (("CALL db.info()", "db.info"), ("CALL dbms.info()", "dbms.info")):
            for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
                metadata = rows(driver, statement)
                if len(metadata) != 1 or any(not isinstance(metadata[0].get(key), str) or not metadata[0].get(key) for key in ("id", "name", "creationDate")):
                    print(f"FAIL {label} on {endpoint}: {metadata!r}")
                    failures += 1
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            connections = rows(driver, "CALL dbms.listConnections()")
            required_connection_fields = ("connectionId", "connectTime", "connector", "serverAddress", "clientAddress")
            if not connections or any(not isinstance(connections[0].get(field), str) or not connections[0].get(field) for field in required_connection_fields):
                print(f"FAIL dbms.listConnections on {endpoint}: {connections!r}")
                failures += 1
        for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
            cache_rows = rows(driver, "CALL db.clearQueryCaches()")
            if len(cache_rows) != 1 or not isinstance(cache_rows[0].get("value"), str) or "Query caches successfully cleared of " not in cache_rows[0]["value"]:
                print(f"FAIL db.clearQueryCaches on {endpoint}: {cache_rows!r}")
                failures += 1
        capability_query = "CALL dbms.listCapabilities() YIELD name, description, value RETURN name, description, value ORDER BY name"
        neo_capabilities = rows(neo, capability_query)
        gql_capabilities = rows(gql, capability_query)
        if neo_capabilities != gql_capabilities:
            print(f"FAIL dbms.listCapabilities: neo4j={neo_capabilities!r} gql={gql_capabilities!r}")
            failures += 1
        # Check the virtual-system-only procedures last: Neo4j drivers may
        # reuse a Bolt connection whose selected database persists across
        # sessions, while GrafQLite intentionally has no full `system` data DB.
        upgrade_expectations = (
            ("dbms.upgradeStatus", [{"status": "CURRENT", "description": "The sub-graph is already at the current version", "resolution": "nothing to do"}]),
            ("dbms.upgrade", [{"status": "CURRENT", "upgradeResult": "nothing to do"}]),
        )
        for procedure, expected in upgrade_expectations:
            query = f"CALL {procedure}()"
            for driver, endpoint in ((neo, "neo4j"), (gql, "gql")):
                try:
                    actual = rows_on_database(driver, "system", query)
                except Exception as error:
                    print(f"FAIL {procedure} on {endpoint} system database: {error}")
                    failures += 1
                    continue
                if actual != expected:
                    print(f"FAIL {procedure} on {endpoint}: {actual!r}, expected {expected!r}")
                    failures += 1
        print(f"PROCEDURE PARITY: {'PASS' if failures == 0 else 'FAIL'} ({len(COMMON)} common procedures)")
        return 1 if failures else 0
    finally:
        cleanup(neo)
        cleanup(gql)
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
