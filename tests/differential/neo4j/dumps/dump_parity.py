#!/usr/bin/env python3
"""Load official Neo4j example dumps and compare Neo4j with GrafQLite.

The dump is loaded by neo4j-admin (the source of truth), copied through the
public Bolt API into GrafQLite, and then a generated query corpus is executed
against both databases.  Results are compared after removing driver-specific
integer/entity representations.
"""

from __future__ import annotations

import argparse
import os
import subprocess
import sys
import tempfile
import time
import urllib.request
from collections import defaultdict
from pathlib import Path
from typing import Any

from neo4j import GraphDatabase

_SCRIPT_PATH = Path(__file__).resolve()
ROOT = _SCRIPT_PATH.parents[2] if len(_SCRIPT_PATH.parents) > 2 else Path.cwd()
DATASETS = {
    "movies": ("movies", "movies-50.dump"),
    "northwind": ("northwind", "northwind-50.dump"),
    "stackoverflow": ("stackoverflow", "stackoverflow-50.dump"),
    "recommendations": ("recommendations", "recommendations-50.dump"),
    "fincen": ("fincen", "fincen-50.dump"),
    "pole": ("pole", "pole-50.dump"),
    "twitter-v2": ("twitter-v2", "twitter-v2-50.dump"),
}
MAX_BOLT_PAYLOAD = int(os.environ.get("PARITY_MAX_BOLT_BYTES", str(7 * 1024 * 1024)))


def run(*args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(args, check=check, text=True, capture_output=True)


def q(driver: Any, statement: str, **params: Any) -> list[dict[str, Any]]:
    with driver.session() as session:
        return [dict(record) for record in session.run(statement, params)]


def plain(value: Any) -> Any:
    """Convert Neo4j driver values into comparable Python values."""
    if hasattr(value, "to_number"):
        return value.to_number()
    if isinstance(value, dict):
        return {str(k): plain(v) for k, v in sorted(value.items(), key=lambda x: str(x[0]))}
    if isinstance(value, (list, tuple)):
        return [plain(v) for v in value]
    if hasattr(value, "iso_format"):
        return value.iso_format()
    if hasattr(value, "x") and hasattr(value, "y"):
        return {k: plain(getattr(value, k)) for k in ("x", "y", "z") if hasattr(value, k)}
    return value


def comparable(rows: list[dict[str, Any]]) -> list[Any]:
    result = []
    for row in rows:
        normalized = plain(row)
        # Neo4j does not promise an ordering for labels(n); preserve ordering
        # for all ordinary property lists, but canonicalize label columns.
        if isinstance(normalized, dict):
            for key in ("labels", "source", "target"):
                if isinstance(normalized.get(key), list) and all(isinstance(v, str) for v in normalized[key]):
                    normalized[key] = sorted(normalized[key])
        result.append(normalized)
    return result


def ident(name: str) -> str:
    return "`" + name.replace("`", "``") + "`"


def wire_size(value: Any) -> int:
    """Conservative PackStream size estimate used to form sub-8MiB chunks."""
    if value is None or isinstance(value, bool):
        return 2
    if isinstance(value, int | float):
        return 10
    if isinstance(value, str):
        return len(value.encode()) + 5
    if isinstance(value, dict):
        return 8 + sum(wire_size(k) + wire_size(v) for k, v in value.items())
    if isinstance(value, (list, tuple)):
        return 8 + sum(wire_size(v) for v in value)
    # Neo4j temporal/spatial driver values are encoded as small Bolt structs;
    # reserve a conservative amount for those and any future driver scalar.
    return 256


def chunks(rows: list[dict[str, Any]]) -> list[list[dict[str, Any]]]:
    hard_limit = int(os.environ.get("PARITY_BATCH_SIZE", "1000000"))
    result: list[list[dict[str, Any]]] = []
    current: list[dict[str, Any]] = []
    current_size = 64
    for row in rows:
        row_size = wire_size(row) + 16
        if current and (current_size + row_size > MAX_BOLT_PAYLOAD or len(current) >= hard_limit):
            result.append(current)
            current, current_size = [], 64
        current.append(row)
        current_size += row_size
    if current:
        result.append(current)
    return result


def wait_bolt(uri: str, auth: tuple[str, str], timeout: float = 90) -> Any:
    deadline = time.time() + timeout
    last: Exception | None = None
    while time.time() < deadline:
        driver = GraphDatabase.driver(uri, auth=auth)
        try:
            driver.verify_connectivity()
            return driver
        except Exception as exc:  # startup errors are expected while polling
            last = exc
            driver.close()
            time.sleep(1)
    raise RuntimeError(f"Bolt endpoint {uri} did not become ready: {last}")


def start_neo4j(dump: Path, name: str, port: int) -> tuple[Any, str]:
    docker_args = ["docker", "run", "--name", name, "-d", "-p", f"{port}:7687"]
    if os.environ.get("DOCKER_HOST_NETWORK") == "1":
        docker_args = ["docker", "run", "--name", name, "-d", "--network", "host"]
    image = os.environ.get("NEO4J_IMAGE", "neo4j@sha256:22ec5cd05a8cbb372fc4bed5e384c30bc75fd92504c72be4462039761b105f61")
    run(*docker_args, "-e", "NEO4J_AUTH=neo4j/password", image, "tail", "-f", "/dev/null")
    try:
        # neo4j-admin selects archives by database name; the upstream files
        # carry a version suffix (for example movies-50.dump), so present it
        # as the requested database archive.
        # Calling the image with a long-running command bypasses its normal
        # entrypoint initialization, so set the known test password explicitly.
        run("docker", "exec", name, "neo4j-admin", "dbms", "set-initial-password", "password")
        run("docker", "cp", str(dump), f"{name}:/var/lib/neo4j/import/neo4j.dump")
        run("docker", "exec", name, "neo4j-admin", "database", "load", "neo4j",
            f"--from-path=/var/lib/neo4j/import", "--overwrite-destination=true")
        run("docker", "exec", "-d", name, "neo4j", "console")
        return wait_bolt(f"bolt://127.0.0.1:{port}", ("neo4j", "password")), name
    except Exception:
        run("docker", "rm", "-f", name, check=False)
        raise


def labels_from(rows: list[dict[str, Any]]) -> list[str]:
    return sorted({label for row in rows for label in row["labels"]})


def import_graph(target: Any, source: Any) -> tuple[list[str], list[str], list[dict[str, Any]]]:
    # Add the same temporary join key to the source and mirror it into gql.
    # Keeping both graphs identical avoids a second full-graph clone just to
    # remove the key after relationship creation (important for embeddings).
    q(source, "MATCH (n) SET n.__interop_id = elementId(n)")
    nodes = q(source, "MATCH (n) RETURN elementId(n) AS sid, labels(n) AS labels, properties(n) AS props")
    rels = q(source, "MATCH (a)-[r]->(b) RETURN elementId(a) AS a, elementId(b) AS b, type(r) AS typ, properties(r) AS props")
    by_labels: dict[tuple[str, ...], list[dict[str, Any]]] = defaultdict(list)
    for row in nodes:
        props = dict(row["props"])
        props["__interop_id"] = row["sid"]
        by_labels[tuple(sorted(row["labels"]))].append({"props": props})
    for labels, batch in by_labels.items():
        label_clause = "".join(f":{ident(label)}" for label in labels)
        for chunk in chunks(batch):
            try:
                q(target, f"UNWIND $rows AS row CREATE (n:__InteropNode{label_clause}) SET n = row.props",
                  rows=chunk)
            except Exception:
                details = sorted({(key, type(value).__name__) for item in chunk
                                  for key, value in item["props"].items()
                                  if type(value).__name__ not in {"str", "int", "float", "bool", "NoneType", "list", "dict"}})
                print(f"  unsupported node property types: {details}")
                raise
    by_type: dict[str, list[dict[str, Any]]] = defaultdict(list)
    for row in rels:
        props = dict(row["props"])
        by_type[row["typ"]].append({"a": row["a"], "b": row["b"], "props": props})
    for typ, batch in by_type.items():
        for chunk in chunks(batch):
            q(target, f"UNWIND $rows AS row MATCH (a:__InteropNode {{__interop_id: row.a}}), "
              f"(b:__InteropNode {{__interop_id: row.b}}) "
              f"CREATE (a)-[r:{ident(typ)}]->(b) SET r = row.props", rows=chunk)
    q(target, "MATCH (n:__InteropNode) REMOVE n:__InteropNode")
    return labels_from(nodes), sorted(by_type), nodes


def corpus(labels: list[str], types: list[str], nodes: list[dict[str, Any]]) -> list[str]:
    queries = [
        "MATCH (n) RETURN count(n) AS c",
        "MATCH ()-[r]->() RETURN count(r) AS c",
        "MATCH (n) RETURN count(DISTINCT labels(n)) AS c",
        "MATCH (n) UNWIND keys(n) AS k RETURN k, count(*) AS c ORDER BY k",
        "MATCH ()-[r]->() RETURN type(r) AS typ, count(*) AS c ORDER BY typ",
        "MATCH (a)-[r]->(b) RETURN labels(a) AS source, type(r) AS typ, labels(b) AS target, count(*) AS c ORDER BY typ, source, target",
    ]
    for label in labels:
        l = ident(label)
        queries += [f"MATCH (n:{l}) RETURN count(n) AS c",
                    f"MATCH (n:{l}) RETURN count(DISTINCT n) AS c",
                    f"MATCH (n:{l}) UNWIND keys(n) AS k RETURN k, count(*) AS c ORDER BY k"]
    props = sorted({str(k) for row in nodes for k in row["props"]})
    for prop in props:
        p = ident(prop)
        queries.append(f"MATCH (n) WHERE n.{p} IS NOT NULL RETURN count(n) AS c")
    # These exercise filtering, ordering, projection, and null semantics on real data.
    for prop in ("name", "title", "id", "productID", "customerID"):
        if prop in props:
            p = ident(prop)
            queries.append(f"MATCH (n) WHERE n.{p} IS NOT NULL RETURN n.{p} AS value ORDER BY value LIMIT 25")
    return queries


def compare(source: Any, target: Any, queries: list[str], dataset: str) -> None:
    failures = 0
    for i, statement in enumerate(queries, 1):
        try:
            left = comparable(q(source, statement))
            right = comparable(q(target, statement))
        except Exception as exc:
            print(f"  FAIL {dataset} query {i}: {statement}\n       {exc}")
            failures += 1
            continue
        if "labels(a) AS source" in statement:
            # Relationship aggregate rows with equal ORDER BY keys are not
            # ordered consistently by either implementation; compare them as
            # a multiset after canonicalizing label order.
            left, right = sorted(left, key=repr), sorted(right, key=repr)
        if left != right:
            print(f"  FAIL {dataset} query {i}: {statement}\n       neo4j={left[:3]}\n       gql={right[:3]}")
            failures += 1
    if failures:
        raise AssertionError(f"{dataset}: {failures}/{len(queries)} parity checks failed")
    print(f"  PASS {dataset}: {len(queries)} query results identical")


def one_dataset(dataset: str, cache: Path, port: int) -> None:
    repo, filename = DATASETS[dataset]
    dump = cache / filename
    if not dump.exists():
        url = f"https://raw.githubusercontent.com/neo4j-graph-examples/{repo}/main/data/{filename}"
        print(f"  downloading {url}")
        urllib.request.urlretrieve(url, dump)
    name = f"gqlite-parity-{os.getpid()}-{dataset}"
    neo = None
    docker_name: str | None = None
    gql = None
    gql_proc = None
    try:
        if os.environ.get("NEO4J_PARITY_URI"):
            auth = tuple(os.environ.get("NEO4J_PARITY_AUTH", "neo4j:password").split(":", 1))
            neo = wait_bolt(os.environ["NEO4J_PARITY_URI"], (auth[0], auth[1]))
        else:
            neo, docker_name = start_neo4j(dump, name, port)
        gql_uri = os.environ.get("GQL_PARITY_URI")
        if gql_uri:
            gql = wait_bolt(gql_uri, ("neo4j", "password"))
        else:
            gql_db = cache / f"{dataset}.db"
            gql_bin = cache / "gql"
            if not gql_bin.exists():
                subprocess.run(["go", "build", "-o", str(gql_bin), "./cmd/graphdb"], cwd=ROOT, check=True)
            gql_proc = subprocess.Popen([str(gql_bin), "serve", str(gql_db), "--port", str(port + 1)],
                                         cwd=ROOT, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
            gql = wait_bolt(f"bolt://127.0.0.1:{port + 1}", ("neo4j", "password"))
        labels, types, nodes = import_graph(gql, neo)
        compare(neo, gql, corpus(labels, types, nodes), dataset)
    finally:
        if neo is not None:
            neo.close()
        if gql is not None:
            gql.close()
        if gql_proc is not None:
            gql_proc.terminate()
            gql_proc.wait(timeout=10)
        if docker_name is not None:
            run("docker", "rm", "-f", docker_name, check=False)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("datasets", nargs="*", choices=sorted(DATASETS), default=list(DATASETS))
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="gqlite-dump-parity-") as tmp:
        cache = Path(tmp)
        for index, dataset in enumerate(args.datasets):
            print(f"==> {dataset}")
            one_dataset(dataset, cache, 17687 + index * 2)
    print("RESULT: PASS")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"RESULT: FAIL: {exc}", file=sys.stderr)
        raise
