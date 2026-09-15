#!/usr/bin/env python3
"""Convert an official Neo4j dump into GrafQLite and serve it in the browser."""

from __future__ import annotations

import argparse
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
HARNESS = ROOT / "tests" / "differential" / "neo4j" / "dumps"
sys.path.insert(0, str(HARNESS))

try:
    import dump_parity as parity  # noqa: E402
except ModuleNotFoundError as exc:
    if exc.name == "neo4j":
        raise SystemExit("missing Python dependency: install it with 'python3 -m pip install neo4j'") from exc
    raise


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("dataset", choices=sorted(parity.DATASETS), nargs="?", default="recommendations")
    parser.add_argument("--database", type=Path, help="GrafQLite database path")
    parser.add_argument("--web-port", type=int, default=8080)
    parser.add_argument("--bolt-port", type=int, default=17688)
    parser.add_argument("--convert-only", action="store_true", help="convert and exit without serving the web UI")
    args = parser.parse_args()

    repo, filename = parity.DATASETS[args.dataset]
    cache = Path(tempfile.mkdtemp(prefix=f"grafqlite-{args.dataset}-"))
    dump = cache / filename
    url = f"https://raw.githubusercontent.com/neo4j-graph-examples/{repo}/main/data/{filename}"
    print(f"Downloading {url}", flush=True)
    urllib.request.urlretrieve(url, dump)

    database = args.database or Path.cwd() / f"{args.dataset}.db"
    gql_binary = cache / "gql"
    subprocess.run(["go", "build", "-o", str(gql_binary), "./cmd/graphdb"], cwd=ROOT, check=True)

    neo_name = f"grafqlite-example-{args.dataset}-{time.time_ns()}"
    neo = None
    gql = None
    gql_process = None
    try:
        neo, neo_name = parity.start_neo4j(dump, neo_name, 17687)
        gql_process = subprocess.Popen(
            [
                str(gql_binary),
                "serve",
                str(database),
                "--port",
                str(args.bolt_port),
                "--web",
                "--web-listen",
                "127.0.0.1",
                "--web-port",
                str(args.web_port),
            ],
            cwd=ROOT,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
        )
        gql = parity.wait_bolt(f"bolt://127.0.0.1:{args.bolt_port}", ("neo4j", "password"))
        labels, types, nodes = parity.import_graph(gql, neo)
        print(
            f"Converted {args.dataset}: {len(nodes)} nodes, "
            f"labels={len(labels)}, relationship_types={len(types)}",
            flush=True,
        )
        print(f"GrafQLite database: {database}", flush=True)
        if args.convert_only:
            print("Conversion complete.", flush=True)
            gql.close()
            gql = None
            gql_process.terminate()
            gql_process.wait(timeout=10)
            return 0
        print(f"Open http://127.0.0.1:{args.web_port}", flush=True)
        print("Press Ctrl-C to stop GrafQLite.", flush=True)
        gql.close()
        gql = None
        gql_process.wait()
        return gql_process.returncode or 0
    except KeyboardInterrupt:
        return 0
    finally:
        if neo is not None:
            neo.close()
        if gql is not None:
            gql.close()
        if gql_process is not None and gql_process.poll() is None:
            gql_process.terminate()
            gql_process.wait(timeout=10)
        if neo_name:
            parity.run("docker", "rm", "-f", neo_name, check=False)


if __name__ == "__main__":
    raise SystemExit(main())
