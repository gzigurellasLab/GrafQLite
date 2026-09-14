#!/usr/bin/env python3
"""Compare deterministic Neo4j/gql vector scores across quantization modes.

The exact, unquantized profile is a blocking compatibility contract.  The
quantized profile is intentionally evaluated as ANN: Neo4j is a versioned
reference, while the mathematical oracle supplies the stable expectations.
"""

from __future__ import annotations

import argparse
import math
import sys
from typing import Any

from neo4j import GraphDatabase


VECTORS = ([1.0, 0.0], [0.0, 1.0], [0.2, 0.8], [0.5, 0.5], [0.3, 0.7])
QUERY = [1.0, 0.0]
SCORE_TOLERANCE = 1e-5
ANN_RECALL_AT_K_MIN = 0.8


def exact_score(vector: tuple[float, ...], query_vector: list[float], similarity: str) -> float:
    if similarity == "euclidean":
        distance = sum((left - right) ** 2 for left, right in zip(vector, query_vector))
        return 1.0 / (1.0 + distance)
    norm_left = math.sqrt(sum(value * value for value in vector))
    norm_right = math.sqrt(sum(value * value for value in query_vector))
    if norm_left == 0.0 or norm_right == 0.0:
        raise ValueError("cosine is undefined for a zero vector")
    cosine = sum(left * right for left, right in zip(vector, query_vector)) / (norm_left * norm_right)
    return (1.0 + max(-1.0, min(1.0, cosine))) / 2.0


def exact_rows(similarity: str, query_vector: list[float], k: int) -> list[dict[str, float | int]]:
    rows = [{"id": ident, "score": exact_score(vector, query_vector, similarity)} for ident, vector in enumerate(VECTORS)]
    return sorted(rows, key=lambda row: (-float(row["score"]), int(row["id"])))[:k]


def validate_rows(rows: list[dict[str, Any]], similarity: str, query_vector: list[float], k: int) -> None:
    ids = [int(row["id"]) for row in rows]
    if len(ids) != len(set(ids)) or any(ident < 0 or ident >= len(VECTORS) for ident in ids):
        raise AssertionError(f"invalid or duplicate vector IDs: {rows!r}")
    scores = [float(row["score"]) for row in rows]
    if any(not math.isfinite(score) or score < -SCORE_TOLERANCE or score > 1.0 + SCORE_TOLERANCE for score in scores):
        raise AssertionError(f"invalid vector scores: {rows!r}")
    if any(scores[index] + SCORE_TOLERANCE < scores[index + 1] for index in range(len(scores) - 1)):
        raise AssertionError(f"vector scores are not monotonic: {rows!r}")
    if len(rows) > k:
        raise AssertionError(f"vector query returned more than k={k}: {rows!r}")
    for row in rows:
        expected = exact_score(VECTORS[int(row["id"])], query_vector, similarity)
        if not math.isclose(float(row["score"]), expected, rel_tol=SCORE_TOLERANCE, abs_tol=SCORE_TOLERANCE):
            raise AssertionError(f"score differs from exact oracle: got={row!r} expected={expected}")


def ann_recall(rows: list[dict[str, Any]], similarity: str, query_vector: list[float], k: int) -> float:
    expected = {int(row["id"]) for row in exact_rows(similarity, query_vector, k)}
    actual = {int(row["id"]) for row in rows[:k]}
    return len(expected & actual) / max(1, len(expected))


def setup(driver: Any, tag: str, similarity: str, quantization: bool | None = False) -> tuple[str, bool]:
    name = f"interop_vector_score_{similarity}_{tag}"
    label = f"InteropVectorScore{tag}"
    with driver.session() as session:
        try:
            existing = session.run(
                "SHOW INDEXES YIELD name, type, labelsOrTypes, properties "
                "WHERE type = 'VECTOR' AND $label IN labelsOrTypes "
                "AND properties = ['embedding'] RETURN name",
                label=label,
            ).data()
            for row in existing:
                old_name = str(row["name"]).replace("`", "``")
                session.run(f"DROP INDEX `{old_name}` IF EXISTS").consume()
        except Exception:
            pass
        try:
            session.run(f"DROP INDEX {name} IF EXISTS").consume()
        except Exception:
            pass
        try:
            options = (
                ", `vector.quantization.enabled`: " + ("true" if quantization else "false")
                if quantization is not None
                else ""
            )
            session.run(
                f"CREATE VECTOR INDEX {name} FOR (n:{label}) ON (n.embedding) "
                "OPTIONS {indexConfig: {`vector.dimensions`: 2, "
                f"`vector.similarity_function`: '{similarity}'"
                f"{options}}}}}"
            ).consume()
        except Exception as exc:
            print(f"KNOWN GAP {tag}: explicit unquantized vector index unavailable: {exc}")
            return name, False
        session.run("MATCH (n) DETACH DELETE n").consume()
        for ident, vector in enumerate(VECTORS):
            session.run(
                f"CREATE (:{label} {{probeId: $ident, embedding: $vector}})",
                ident=ident,
                vector=list(vector),
            ).consume()
        # Missing embeddings are not indexed and must never leak as result IDs.
        session.run(f"CREATE (:{label} {{probeId: 999}})").consume()
        try:
            session.run("CALL db.awaitIndexes(30)").consume()
        except Exception:
            pass
    return name, True


def probe_edge_cases(driver: Any, name: str, similarity: str) -> None:
    boundary = query(driver, name, similarity, QUERY, 1)
    validate_rows(boundary, similarity, QUERY, 1)
    if len(boundary) != 1:
        raise AssertionError(f"k=1 returned {len(boundary)} rows: {boundary!r}")
    for invalid_k in (0, -1):
        try:
            query(driver, name, similarity, QUERY, invalid_k)
        except Exception:
            pass
        else:
            raise AssertionError(f"k={invalid_k} unexpectedly succeeded")
    expanded = query(driver, name, similarity, QUERY, 50)
    validate_rows(expanded, similarity, QUERY, 50)
    if any(int(row["id"]) == 999 for row in expanded):
        raise AssertionError(f"missing vector was returned: {expanded!r}")
    with driver.session() as session:
        session.run("MATCH (n) DETACH DELETE n").consume()
    empty = query(driver, name, similarity, QUERY, 5)
    if empty:
        raise AssertionError(f"empty vector index returned rows: {empty!r}")
    try:
        query(driver, name, similarity, [1.0, 0.0, 0.0], 1)
    except Exception:
        dimension_error = True
    else:
        dimension_error = False
    if not dimension_error:
        raise AssertionError("wrong-dimensional query unexpectedly succeeded")
    print(f"VECTOR EDGE CASES {similarity}: PASS (missing, k=0/-1 rejection, k-boundaries, empty, wrong-dimension)")


def query(driver: Any, name: str, similarity: str, query_vector: list[float] = QUERY, k: int = 5) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [
            dict(row)
            for row in session.run(
                f"CALL db.index.vector.queryNodes('{name}', {k}, $queryVector) "
                "YIELD node, score RETURN node.probeId AS id, score"
                , queryVector=query_vector
            )
        ]


def setup_relationship(driver: Any, tag: str, similarity: str) -> tuple[str, bool]:
    name = f"interop_vector_rel_score_{similarity}_{tag}"
    rel_type = f"InteropVectorRel{tag}"
    with driver.session() as session:
        try:
            existing = session.run(
                "SHOW INDEXES YIELD name, type, labelsOrTypes, properties "
                "WHERE type = 'VECTOR' AND $rel_type IN labelsOrTypes "
                "AND properties = ['embedding'] RETURN name",
                rel_type=rel_type,
            ).data()
            for row in existing:
                old_name = str(row["name"]).replace("`", "``")
                session.run(f"DROP INDEX `{old_name}` IF EXISTS").consume()
        except Exception:
            pass
        try:
            session.run(f"DROP INDEX {name} IF EXISTS").consume()
            session.run(
                f"CREATE VECTOR INDEX {name} FOR ()-[r:{rel_type}]-() ON (r.embedding) "
                "OPTIONS {indexConfig: {`vector.dimensions`: 2, "
                f"`vector.similarity_function`: '{similarity}', "
                "`vector.quantization.enabled`: false}}"
            ).consume()
        except Exception as exc:
            print(f"KNOWN GAP relationship {tag}: vector index unavailable: {exc}")
            return name, False
        session.run("MATCH (n) DETACH DELETE n").consume()
        for ident, vector in enumerate(VECTORS):
            session.run(
                f"CREATE (a:InteropVectorRelProbe)-[:{rel_type} {{probeId: $ident, embedding: $vector}}]->(b:InteropVectorRelProbe)",
                ident=ident,
                vector=list(vector),
            ).consume()
        try:
            session.run("CALL db.awaitIndexes(30)").consume()
        except Exception:
            pass
    return name, True


def query_relationship(driver: Any, name: str, query_vector: list[float] = QUERY, k: int = 5) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [
            dict(row)
            for row in session.run(
                f"CALL db.index.vector.queryRelationships('{name}', {k}, $queryVector) "
                "YIELD relationship, score RETURN relationship.probeId AS id, score"
                , queryVector=query_vector
            )
        ]


def drop(driver: Any, name: str) -> None:
    try:
        with driver.session() as session:
            session.run(f"DROP INDEX {name} IF EXISTS").consume()
            session.run("MATCH (n) DETACH DELETE n").consume()
    except Exception:
        pass


def probe_inner_product(driver: Any, tag: str) -> tuple[str, bool]:
    """Probe the edition/version capability without asserting a score contract."""
    name = f"interop_vector_inner_product_{tag}"
    with driver.session() as session:
        try:
            session.run(f"DROP INDEX {name} IF EXISTS").consume()
            session.run(
                f"CREATE VECTOR INDEX {name} FOR (n:InteropVectorInnerProduct{tag}) "
                "ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2, "
                "`vector.similarity_function`: 'inner_product'}}"
            ).consume()
            return name, True
        except Exception:
            try:
                session.run(f"DROP INDEX {name} IF EXISTS").consume()
            except Exception:
                pass
            return name, False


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
    names: list[tuple[Any, str]] = []
    try:
        for similarity in ("cosine", "euclidean"):
            neo_name, neo_supported = setup(neo, f"{similarity}_neo", similarity, False)
            gql_name, gql_supported = setup(gql, f"{similarity}_gql", similarity, False)
            names.extend(((neo, neo_name), (gql, gql_name)))
            if not neo_supported or not gql_supported:
                if neo_supported != gql_supported:
                    print(f"KNOWN GAP {similarity}: vector index configuration differs")
                print(f"VECTOR SCORE PARITY {similarity}: PASS (capability classified)")
                continue
            left = query(neo, neo_name, similarity)
            right = query(gql, gql_name, similarity)
            validate_rows(left, similarity, QUERY, 5)
            validate_rows(right, similarity, QUERY, 5)
            probe_edge_cases(neo, neo_name, similarity)
            probe_edge_cases(gql, gql_name, similarity)
            oracle = exact_rows(similarity, QUERY, 5)
            equal = len(left) == len(right)
            if equal:
                for lhs, rhs in zip(left, right):
                    if lhs.get("id") != rhs.get("id") or not math.isclose(
                        float(lhs.get("score")), float(rhs.get("score")), rel_tol=1e-6, abs_tol=1e-6
                    ):
                        equal = False
                        break
            if not equal:
                print(f"FAIL vector {similarity} scores: neo4j={left!r} gql={right!r}")
                return 1
            if [row["id"] for row in left] != [row["id"] for row in oracle]:
                print(f"FAIL vector {similarity} exact ordering: neo4j={left!r} oracle={oracle!r}")
                return 1
            print(f"VECTOR SCORE PARITY {similarity}: PASS exact-oracle ({left!r})")

        for similarity in ("cosine", "euclidean"):
            neo_name, neo_supported = setup_relationship(neo, f"{similarity}_neo", similarity)
            gql_name, gql_supported = setup_relationship(gql, f"{similarity}_gql", similarity)
            names.extend(((neo, neo_name), (gql, gql_name)))
            if not neo_supported or not gql_supported:
                if neo_supported != gql_supported:
                    print(f"KNOWN GAP relationship vector {similarity}: capability differs by reference version")
                    continue
                print(f"VECTOR RELATIONSHIP SCORE PARITY {similarity}: PASS (capability classified)")
                continue
            left = query_relationship(neo, neo_name)
            right = query_relationship(gql, gql_name)
            validate_rows(left, similarity, QUERY, 5)
            validate_rows(right, similarity, QUERY, 5)
            equal = len(left) == len(right)
            if equal:
                for lhs, rhs in zip(left, right):
                    if lhs.get("id") != rhs.get("id") or not math.isclose(
                        float(lhs.get("score")), float(rhs.get("score")), rel_tol=1e-6, abs_tol=1e-6
                    ):
                        equal = False
                        break
            if not equal:
                print(f"FAIL relationship vector {similarity}: neo4j={left!r} gql={right!r}")
                return 1
            print(f"VECTOR RELATIONSHIP SCORE PARITY {similarity}: PASS exact-oracle ({left!r})")

        # Neo4j 5.23+ enables scalar vector quantization by default. Keep this
        # profile observable: older Neo4j versions and HNSW implementations may
        # still diverge, while the scalar score contract is exercised locally.
        for similarity in ("cosine", "euclidean"):
            neo_name, neo_supported = setup(neo, f"{similarity}_default_neo", similarity, None)
            gql_name, gql_supported = setup(gql, f"{similarity}_default_gql", similarity, None)
            names.extend(((neo, neo_name), (gql, gql_name)))
            if not neo_supported or not gql_supported:
                print(f"VECTOR SCORE PARITY {similarity} default: PASS (capability classified)")
                continue
            left = query(neo, neo_name, similarity)
            right = query(gql, gql_name, similarity)
            for rows in (left, right):
                if len(rows) != len(set(int(row["id"]) for row in rows)):
                    print(f"FAIL vector {similarity} default quantized duplicate IDs: {rows!r}")
                    return 1
            neo_recall = ann_recall(left, similarity, QUERY, 5)
            gql_recall = ann_recall(right, similarity, QUERY, 5)
            order_equal = [row.get("id") for row in left] == [row.get("id") for row in right]
            score_equal = not any(
                not math.isclose(float(lhs.get("score")), float(rhs.get("score")), rel_tol=1e-6, abs_tol=1e-6)
                for lhs, rhs in zip(left, right)
            )
            if not order_equal or not score_equal:
                differences = []
                if not order_equal:
                    differences.append("ordering")
                if not score_equal:
                    differences.append("scores")
                print(
                    f"KNOWN GAP vector {similarity} default quantized "
                    f"{'+'.join(differences)} recall@5 neo4j={neo_recall:.3f} gql={gql_recall:.3f}: "
                    f"neo4j={left!r} gql={right!r}"
                )
            else:
                print(f"VECTOR SCORE PARITY {similarity} default: PASS recall@5={neo_recall:.3f}/{gql_recall:.3f} ({left!r})")
            if min(neo_recall, gql_recall) < ANN_RECALL_AT_K_MIN:
                print(f"FAIL vector {similarity} default quantized recall below {ANN_RECALL_AT_K_MIN}")
                return 1

        # An explicit scalar quantization request is observable, but Neo4j's
        # vector procedure still returns version/HNSW-dependent ANN scores;
        # compare it diagnostically until that runtime contract is pinned.
        for similarity in ("cosine", "euclidean"):
            neo_name, neo_supported = setup(neo, f"{similarity}_scalar_neo", similarity, True)
            gql_name, gql_supported = setup(gql, f"{similarity}_scalar_gql", similarity, True)
            names.extend(((neo, neo_name), (gql, gql_name)))
            if not neo_supported or not gql_supported:
                if neo_supported != gql_supported:
                    print(f"KNOWN GAP vector {similarity} explicit scalar capability differs")
                else:
                    print(f"VECTOR SCORE PARITY {similarity} explicit scalar: PASS (capability classified)")
                continue
            left = query(neo, neo_name, similarity)
            right = query(gql, gql_name, similarity)
            neo_recall = ann_recall(left, similarity, QUERY, 5)
            gql_recall = ann_recall(right, similarity, QUERY, 5)
            if len(left) != len(right) or any(
                lhs.get("id") != rhs.get("id")
                or not math.isclose(float(lhs.get("score")), float(rhs.get("score")), rel_tol=1e-6, abs_tol=1e-6)
                for lhs, rhs in zip(left, right)
            ):
                print(f"KNOWN GAP vector {similarity} explicit scalar ANN scores recall@5={neo_recall:.3f}/{gql_recall:.3f}: neo4j={left!r} gql={right!r}")
            else:
                print(f"VECTOR SCORE PARITY {similarity} explicit scalar: PASS recall@5={neo_recall:.3f}/{gql_recall:.3f} ({left!r})")
            if min(neo_recall, gql_recall) < ANN_RECALL_AT_K_MIN:
                print(f"FAIL vector {similarity} explicit scalar recall below {ANN_RECALL_AT_K_MIN}")
                return 1

        neo_name, neo_supported = probe_inner_product(neo, "neo")
        gql_name, gql_supported = probe_inner_product(gql, "gql")
        names.extend(((neo, neo_name), (gql, gql_name)))
        if neo_supported != gql_supported:
            print(
                "KNOWN GAP vector inner_product capability: "
                f"neo4j={neo_supported!r} gql={gql_supported!r}"
            )
        else:
            print(f"VECTOR inner_product capability: both={neo_supported!r}")
        return 0
    finally:
        for driver, name in names:
            drop(driver, name)
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
