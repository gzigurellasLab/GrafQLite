#!/usr/bin/env python3
"""Compare Neo4j and gql full-text analyzer behavior over Bolt.

The check compares the observable match set, ranking order, and absolute
Lucene-compatible BM25 scores for the catalogued analyzers. gql reproduces
the score calculation and Lucene's quantized field-length norm without a
runtime Lucene dependency.
"""

from __future__ import annotations

import argparse
import math
from pprint import pformat
import sys
from typing import Any

from neo4j import GraphDatabase


CORPUS = {
    "standard": (["cat cat cat", "cat cat dog", "cat dog dog dog", "dog bird", "cat"], ["cat"]),
    "german": (["haus", "häuser", "laufen", "lauf", "kind", "kinder", "schnell", "schnelle", "schneller", "straße", "strasse", "allem"], ["haus", "lauf", "kind", "schnell", "strasse", "allem"]),
    "french": (["manger", "mangé", "manges", "cheval", "chevaux", "national", "nationale", "nationaux", "garçon", "garcons", "lui"], ["manger", "cheval", "national", "garcon", "lui"]),
    "italian": (["casa", "case", "cane", "cani", "veloce", "veloci", "nazionale", "nazionali", "allo"], ["cane", "veloce", "nazionale", "allo"]),
    "spanish": (["casa", "casas", "perro", "perros", "nacional", "nacionales", "nación", "naciones", "rápido", "rápida", "cuando", "luz", "luces"], ["casa", "perro", "nacional", "nacion", "rapido", "cuando", "luz"]),
}

EXACT_SCORE_ANALYZERS = set(CORPUS)


def drop_index(driver: Any, name: str) -> None:
    with driver.session() as session:
        try:
            session.run(f"DROP INDEX {name} IF EXISTS").consume()
            return
        except Exception:
            # gql exposes the specific form for full-text indexes; the generic
            # form above is the portable Neo4j spelling.
            try:
                session.run(f"DROP FULLTEXT INDEX {name} IF EXISTS").consume()
            except Exception:
                pass


def describe_index(session: Any, index: str) -> dict[str, Any]:
    """Capture the observable index state without making it a test prerequisite."""
    description: dict[str, Any] = {}
    try:
        description["rows"] = [
            dict(row)
            for row in session.run(
                "SHOW INDEXES YIELD name, state, type, entityType, labelsOrTypes, "
                "properties, options WHERE name = $name "
                "RETURN name, state, type, entityType, labelsOrTypes, properties, options",
                name=index,
            )
        ]
    except Exception as exc:
        description["rows_error"] = f"{type(exc).__name__}: {exc}"
    try:
        description["document_count"] = session.run(
            "MATCH (n:InteropFulltext) RETURN count(n) AS count"
        ).single()["count"]
    except Exception as exc:
        description["document_count_error"] = f"{type(exc).__name__}: {exc}"
    return description


def collect(
    driver: Any, tag: str
) -> tuple[dict[str, dict[str, list[dict[str, Any]]]], dict[str, dict[str, Any]]]:
    result: dict[str, dict[str, list[dict[str, Any]]]] = {}
    index_details: dict[str, dict[str, Any]] = {}
    for number, (analyzer, (texts, queries)) in enumerate(CORPUS.items()):
        index = f"interop_fulltext_{tag}_{number}"
        drop_index(driver, index)
        detail: dict[str, Any] = {
            "endpoint": tag,
            "index": index,
            "analyzer": analyzer,
            "documents": list(texts),
            "queries": list(queries),
        }
        index_details[analyzer] = detail
        try:
            with driver.session() as session:
                session.run(
                    f"CREATE FULLTEXT INDEX {index} FOR (n:InteropFulltext) "
                    "ON EACH [n.title] OPTIONS {indexConfig: "
                    f"{{`fulltext.analyzer`: '{analyzer}'}}}}"
                ).consume()
                # Neo4j can index a node twice if it is created while the index
                # is still populating. The scores then count it twice.
                session.run("CALL db.awaitIndexes()").consume()
                session.run("MATCH (n:InteropFulltext) DETACH DELETE n").consume()
                for title in texts:
                    session.run("CREATE (:InteropFulltext {title: $title})", title=title).consume()
                session.run("CALL db.awaitIndexes()").consume()
                detail["after_await"] = describe_index(session, index)
                result[analyzer] = {}
                for query in queries:
                    detail["phase"] = "query"
                    detail["query"] = query
                    try:
                        rows = session.run(
                            f"CALL db.index.fulltext.queryNodes('{index}', $term) "
                            "YIELD node, score RETURN node.title AS title, score "
                            "ORDER BY score DESC, title",
                            term=query,
                        ).data()
                    except Exception as exc:
                        detail["error"] = f"{type(exc).__name__}: {exc}"
                        raise
                    scores = [float(row["score"]) for row in rows]
                    if any(score < 0 for score in scores) or any(scores[i] < scores[i + 1] for i in range(len(scores) - 1)):
                        detail["phase"] = "query"
                        detail["query"] = query
                        detail["error"] = f"invalid score order: {scores!r}"
                        raise AssertionError(f"{tag}/{analyzer}/{query}: {detail['error']}")
                    result[analyzer][query] = [
                        {"title": row["title"], "score": float(row["score"])}
                        for row in rows
                    ]
        except Exception as exc:
            detail.setdefault("phase", "create/prepare")
            detail.setdefault("error", f"{type(exc).__name__}: {exc}")
            print(
                f"FAIL endpoint={tag} analyzer={analyzer} "
                f"phase={detail['phase']}: {detail['error']}",
                file=sys.stderr,
            )
            print(f"  index diagnostics: {pformat(detail)}", file=sys.stderr)
            raise
        finally:
            drop_index(driver, index)
    return result, index_details


def compare_hits(
    analyzer: str,
    query: str,
    neo_hits: list[dict[str, Any]],
    gql_hits: list[dict[str, Any]],
) -> dict[str, Any]:
    """Return categorized differences while preserving the existing verdict."""
    neo_titles = [hit["title"] for hit in neo_hits]
    gql_titles = [hit["title"] for hit in gql_hits]
    neo_set = set(neo_titles)
    gql_set = set(gql_titles)
    differences: dict[str, Any] = {}
    if neo_set != gql_set:
        differences["match_set"] = {
            "missing_in_gql": sorted(neo_set - gql_set),
            "extra_in_gql": sorted(gql_set - neo_set),
        }
    if neo_set == gql_set and neo_titles != gql_titles:
        differences["order"] = {"neo4j": neo_titles, "gql": gql_titles}

    neo_scores = {hit["title"]: hit["score"] for hit in neo_hits}
    gql_scores = {hit["title"]: hit["score"] for hit in gql_hits}
    score_differences = []
    for title in sorted(neo_set & gql_set):
        neo_score = neo_scores[title]
        gql_score = gql_scores[title]
        if analyzer in EXACT_SCORE_ANALYZERS and not math.isclose(
            neo_score, gql_score, rel_tol=1e-6, abs_tol=1e-6
        ):
            score_differences.append(
                {
                    "title": title,
                    "neo4j": neo_score,
                    "gql": gql_score,
                    "absolute_delta": abs(neo_score - gql_score),
                }
            )
    if score_differences:
        differences["score"] = score_differences
    return differences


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
        try:
            left, left_indexes = collect(neo, "neo")
        except Exception as exc:
            print(f"FAIL endpoint=neo4j during full-text collection: {type(exc).__name__}: {exc}")
            return 1
        try:
            right, right_indexes = collect(gql, "gql")
        except Exception as exc:
            print(f"FAIL endpoint=gql during full-text collection: {type(exc).__name__}: {exc}")
            return 1
        failures = 0
        for analyzer, (_, queries) in CORPUS.items():
            for query in queries:
                left_hits = left[analyzer][query]
                right_hits = right[analyzer][query]
                differences = compare_hits(analyzer, query, left_hits, right_hits)
                if differences:
                    print(f"FAIL {analyzer}/{query}:")
                    print(f"  neo4j hits: {pformat(left_hits)}")
                    print(f"  gql hits:   {pformat(right_hits)}")
                    for category, detail in differences.items():
                        print(f"  {category}: {pformat(detail)}")
                    print(f"  neo4j index: {pformat(left_indexes[analyzer])}")
                    print(f"  gql index:   {pformat(right_indexes[analyzer])}")
                    failures += 1
                else:
                    print(f"PASS {analyzer}/{query}: {left_hits!r}")
        if failures:
            return 1
        print("FULLTEXT PARITY: PASS (analyzer matching, ranking, and BM25 scores)")
        return 0
    finally:
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
