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


def collect(driver: Any, tag: str) -> dict[str, dict[str, list[dict[str, Any]]]]:
    result: dict[str, dict[str, list[dict[str, Any]]]] = {}
    for number, (analyzer, (texts, queries)) in enumerate(CORPUS.items()):
        index = f"interop_fulltext_{tag}_{number}"
        drop_index(driver, index)
        with driver.session() as session:
            session.run(
                f"CREATE FULLTEXT INDEX {index} FOR (n:InteropFulltext) "
                "ON EACH [n.title] OPTIONS {indexConfig: "
                f"{{`fulltext.analyzer`: '{analyzer}'}}}}"
            ).consume()
            session.run("MATCH (n:InteropFulltext) DETACH DELETE n").consume()
            for title in texts:
                session.run("CREATE (:InteropFulltext {title: $title})", title=title).consume()
            session.run("CALL db.awaitIndexes()").consume()
            result[analyzer] = {}
            for query in queries:
                rows = session.run(
                    f"CALL db.index.fulltext.queryNodes('{index}', $term) "
                    "YIELD node, score RETURN node.title AS title, score "
                    "ORDER BY score DESC, title",
                    term=query,
                ).data()
                scores = [float(row["score"]) for row in rows]
                if any(score < 0 for score in scores) or any(scores[i] < scores[i + 1] for i in range(len(scores) - 1)):
                    raise AssertionError(f"{analyzer}/{query}: invalid score order {scores}")
                result[analyzer][query] = [
                    {"title": row["title"], "score": float(row["score"])}
                    for row in rows
                ]
        drop_index(driver, index)
    return result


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
        left = collect(neo, "neo")
        right = collect(gql, "gql")
        failures = 0
        for analyzer, (_, queries) in CORPUS.items():
            for query in queries:
                left_hits = left[analyzer][query]
                right_hits = right[analyzer][query]
                same_hits = len(left_hits) == len(right_hits)
                if same_hits:
                    for left_hit, right_hit in zip(left_hits, right_hits):
                        score_mismatch = (
                            analyzer in EXACT_SCORE_ANALYZERS
                            and not math.isclose(left_hit["score"], right_hit["score"],
                                                 rel_tol=1e-6, abs_tol=1e-6)
                        )
                        if left_hit["title"] != right_hit["title"] or score_mismatch:
                            same_hits = False
                            break
                if not same_hits:
                    print(f"FAIL {analyzer}/{query}: neo4j={left[analyzer][query]!r} gql={right[analyzer][query]!r}")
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
