#!/usr/bin/env bash
# TLS + authentication smoke test for the public CLI -> Bolt -> Neo4j-driver path.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"
TMP="$(mktemp -d)"
PORT="${TLS_INTEROP_PORT:-17689}"
PYBIN="${PYBIN:-}"
SERVER_PID=""
cleanup() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT INT TERM

if [ -z "$PYBIN" ]; then
  python3 -m venv "$TMP/venv"
  PYBIN="$TMP/venv/bin/python"
  "$PYBIN" -m pip install --quiet --upgrade pip
  "$PYBIN" -m pip install --quiet -r "$ROOT/requirements-ci.txt"
fi

openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -keyout "$TMP/server.key" -out "$TMP/server.crt" \
  -subj "/CN=localhost" >/dev/null 2>&1
go build -o "$TMP/gql" ./cmd/graphdb
"$TMP/gql" serve "$TMP/tls.db" --port "$PORT" \
  --user neo4j --password password \
  --tls-cert "$TMP/server.crt" --tls-key "$TMP/server.key" \
  >"$TMP/server.log" 2>&1 &
SERVER_PID=$!

for _ in $(seq 1 60); do
  if (echo >/dev/tcp/127.0.0.1/"$PORT") >/dev/null 2>&1; then
    break
  fi
  sleep 0.25
done
(echo >/dev/tcp/127.0.0.1/"$PORT") >/dev/null 2>&1

"$PYBIN" - "$PORT" <<'PY'
import sys
from neo4j import GraphDatabase

port = sys.argv[1]
driver = GraphDatabase.driver(f"bolt+ssc://127.0.0.1:{port}", auth=("neo4j", "password"))
try:
    driver.verify_connectivity()
    with driver.session() as session:
        value = session.run("RETURN 42 AS answer").single()["answer"]
        if int(value) != 42:
            raise SystemExit(f"unexpected TLS result: {value!r}")
finally:
    driver.close()

bad = GraphDatabase.driver(f"bolt+ssc://127.0.0.1:{port}", auth=("neo4j", "wrong"))
try:
    try:
        bad.verify_connectivity()
    except Exception as exc:
        if getattr(exc, "code", None) != "Neo.ClientError.Security.Unauthorized":
            raise SystemExit(f"unexpected bad-auth code: {getattr(exc, 'code', None)!r}")
    else:
        raise SystemExit("invalid TLS credentials unexpectedly authenticated")
finally:
    bad.close()
PY

echo "TLS: PASS"
