#!/usr/bin/env python3
"""Compare LOAD CSV results over Bolt using a loopback HTTP fixture."""

from __future__ import annotations

import argparse
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Thread
from typing import Any

from neo4j import GraphDatabase


FIXTURES = {
    "/people.csv": b"id,name\r\n1,Alice\r\n2,\r\n",
    "/escaped.csv": b'id,name\n1,"Alice \\"Ace\\""\n',
    "/doubled.csv": b'id,name\n1,"Alice ""Ace"""\n',
    "/custom.csv": "id¦name\n1¦Ada\n2¦Grace\n".encode(),
    "/write.csv": b"id,name\n1,Alice\n2,Bob\n",
    "/malformed.csv": b'id,name\n1,"unterminated\n',
}


class FixtureHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        payload = FIXTURES.get(self.path)
        if payload is None:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/csv; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, format: str, *args: Any) -> None:
        pass


CASES = (
    (
        "headers-empty-field-and-line-number",
        "LOAD CSV WITH HEADERS FROM $url AS row "
        "RETURN row.id AS id, row.name AS name, linenumber() AS line ORDER BY line",
        "/people.csv",
        [["1", "Alice", 2], ["2", None, 3]],
    ),
    (
        "empty-fields-without-headers",
        "LOAD CSV FROM $url AS row RETURN row[0] AS id, row[1] AS name ORDER BY id",
        "/people.csv",
        [["1", "Alice"], ["2", None], ["id", "name"]],
    ),
    (
        "legacy-backslash-quote-escaping",
        "LOAD CSV WITH HEADERS FROM $url AS row RETURN row.name AS name",
        "/escaped.csv",
        [['Alice "Ace"']],
    ),
    (
        "rfc-doubled-quote-escaping",
        "LOAD CSV WITH HEADERS FROM $url AS row RETURN row.name AS name",
        "/doubled.csv",
        [['Alice "Ace"']],
    ),
    (
        "multibyte-field-terminator",
        "LOAD CSV WITH HEADERS FROM $url AS row FIELDTERMINATOR '¦' "
        "RETURN row.id AS id, row.name AS name ORDER BY id",
        "/custom.csv",
        [["1", "Ada"], ["2", "Grace"]],
    ),
    (
        "load-rows-into-graph",
        "LOAD CSV WITH HEADERS FROM $url AS row "
        "CREATE (:LoadCSVParity {runId: $runId, id: toInteger(row.id), name: row.name}) "
        "RETURN row.id AS id, row.name AS name ORDER BY id",
        "/write.csv",
        [["1", "Alice"], ["2", "Bob"]],
    ),
)

ERROR_CASES = (
    (
        "http-not-found",
        "LOAD CSV FROM $url AS row RETURN row",
        "/missing.csv",
    ),
    (
        "malformed-quoted-field",
        "LOAD CSV FROM $url AS row RETURN row",
        "/malformed.csv",
    ),
    (
        "non-string-url-expression",
        "LOAD CSV FROM 42 AS row RETURN row",
        None,
    ),
    (
        "multi-character-field-terminator",
        "LOAD CSV FROM $url AS row FIELDTERMINATOR '::' RETURN row",
        "/people.csv",
    ),
)


def execute(driver: Any, statement: str, url: str, run_id: str) -> dict[str, Any]:
    try:
        with driver.session() as session:
            result = session.run(statement, {"url": url, "runId": run_id})
            records = [[record[key] for key in result.keys()] for record in result]
            return {"rows": records, "error": None}
    except Exception as error:
        return {"rows": None, "error": getattr(error, "code", None) or type(error).__name__}


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    parser.add_argument("--fixture-bind", default="127.0.0.1")
    parser.add_argument("--fixture-host", default="127.0.0.1")
    args = parser.parse_args()

    server = ThreadingHTTPServer((args.fixture_bind, 0), FixtureHandler)
    thread = Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base_url = f"http://{args.fixture_host}:{server.server_port}"
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    failures = 0
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        for index, (name, statement, path, expected) in enumerate(CASES):
            run_id = f"load-csv-parity-{index}"
            left = execute(neo, statement, base_url + path, run_id)
            right = execute(gql, statement, base_url + path, run_id)
            equal = left == right and left["error"] is None
            if equal:
                equal = left["rows"] == expected
            if equal and name == "load-rows-into-graph":
                for driver in (neo, gql):
                    with driver.session() as session:
                        count = session.run(
                            "MATCH (n:LoadCSVParity {runId: $runId}) RETURN count(n) AS c",
                            {"runId": run_id},
                        ).single()["c"]
                        equal = equal and count == 2
            if not equal:
                print(f"FAIL {name}: expected={json.dumps(expected)} neo4j={left} gql={right}")
                failures += 1
            else:
                print(f"PASS {name}")
            for driver in (neo, gql):
                with driver.session() as session:
                    session.run(
                        "MATCH (n:LoadCSVParity {runId: $runId}) DETACH DELETE n",
                        {"runId": run_id},
                    ).consume()
        for name, statement, path in ERROR_CASES:
            url = base_url + path if path is not None else ""
            left = execute(neo, statement, url, "")
            right = execute(gql, statement, url, "")
            if left["error"] is None or left != right:
                print(f"FAIL {name}: neo4j={left} gql={right}")
                failures += 1
            else:
                print(f"PASS {name}: {left['error']}")
        print(f"LOAD CSV DIFFERENTIAL SUMMARY: passed={len(CASES) + len(ERROR_CASES) - failures} failed={failures}")
        return 1 if failures else 0
    finally:
        neo.close()
        gql.close()
        server.shutdown()
        server.server_close()


if __name__ == "__main__":
    sys.exit(main())
