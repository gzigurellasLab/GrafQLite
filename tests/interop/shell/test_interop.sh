#!/usr/bin/env bash
# End-to-end interoperability harness: builds gql, serves a fresh database over Bolt on port 7687,
# waits for readiness, then runs the standalone Python and TypeScript Neo4j-driver tests against it.
# Each client clears the graph before its own sequence, so results are deterministic when run back to back.
# Self-contained: creates an isolated Python venv with the neo4j driver and installs TS deps from
# package.json before running. Prints a combined pass/fail summary; exits non-zero if any client fails
# or the server never becomes ready.

set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT" || exit 1
INTEROP="$ROOT/tests/interop"
DIFFERENTIAL="$ROOT/tests/differential"
PORT="${GRAPHDB_PORT:-7687}"
DBFILE="$(mktemp -d)/graph.db"
LOG="$(mktemp -t gql-serve.XXXXXX.log)"
PYBIN="$INTEROP/.venv/bin/python"

SERVER_PID=""
cleanup() {
  if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" 2>/dev/null; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -f "$LOG"
}
trap cleanup EXIT INT TERM

echo "==> Building gql"
go build -o /tmp/gql ./cmd/graphdb || { echo "build failed"; exit 1; }

# --- Python driver: isolated venv + neo4j (idempotent) ---------------------------
if [ ! -x "$PYBIN" ] || ! "$PYBIN" -c "import neo4j" >/dev/null 2>&1; then
  python3 -m venv "$INTEROP/.venv" >/dev/null 2>&1 || { echo "failed to create Python venv"; exit 1; }
  "$PYBIN" -m pip install --quiet --upgrade pip >/dev/null 2>&1 || { echo "failed to upgrade pip"; exit 1; }
  "$PYBIN" -m pip install --quiet -r "$ROOT/requirements-ci.txt" >/dev/null 2>&1 || { echo "failed to install neo4j (Python)"; exit 1; }
fi

# --- TypeScript driver: npm deps from package.json (idempotent) ------------------
if [ ! -d "$INTEROP/typescript/node_modules" ]; then
  ( cd "$INTEROP/typescript" && npm install --no-audit --no-fund >/dev/null 2>&1 ) || { echo "failed to install TypeScript Neo4j driver"; exit 1; }
fi

# Optional full-fidelity dump parity run. It loads the official Neo4j example
# dumps with neo4j-admin, mirrors them through Bolt into gql, and compares a
# generated Cypher corpus against both engines. Set DUMP_PARITY_DATASETS to a
# space-separated subset (movies northwind stackoverflow recommendations
# fincen pole twitter-v2) to narrow the run.
# For an already-running Neo4j, set NEO4J_PARITY_URI and optionally
# NEO4J_PARITY_AUTH=user:password; otherwise Docker is used.
if [ "${DUMP_PARITY:-0}" = "1" ]; then
  echo "==> Official dump parity (Neo4j vs gql)"
  if [ -n "${NEO4J_PARITY_URI:-}" ]; then
    "$PYBIN" "$DIFFERENTIAL/neo4j/dumps/dump_parity.py" ${DUMP_PARITY_DATASETS:-movies northwind stackoverflow}
  else
    "$DIFFERENTIAL/neo4j/dumps/test_dump_parity_container.sh" ${DUMP_PARITY_DATASETS:-movies northwind stackoverflow}
  fi
fi

# Differential mode compares one corpus against an existing Neo4j and gql.
# It is intentionally opt-in so the ordinary local interop check stays
# self-contained; CI can provide both endpoints through a service matrix.
if [ -n "${NEO4J_DIFFERENTIAL_URI:-}" ] && [ -n "${GQL_DIFFERENTIAL_URI:-}" ]; then
  echo "==> Differential Bolt parity (Neo4j vs gql)"
  "$PYBIN" "$DIFFERENTIAL/neo4j/python/differential_parity.py" \
    --neo4j "$NEO4J_DIFFERENTIAL_URI" \
    --gql "$GQL_DIFFERENTIAL_URI" \
    --user "${NEO4J_DIFFERENTIAL_USER:-neo4j}" \
    --password "${NEO4J_DIFFERENTIAL_PASSWORD:-password}" || exit 1
fi

if [ "${TLS_INTEROP:-0}" = "1" ]; then
  echo "==> TLS Bolt smoke test"
  "$DIFFERENTIAL/bolt/test_tls.sh"
fi

if [ -n "${EXPORT_IMPORT_SOURCE_URI:-}" ] && [ -n "${EXPORT_IMPORT_TARGET_URI:-}" ]; then
  echo "==> Bolt export/import parity"
  "$PYBIN" "$DIFFERENTIAL/neo4j/python/export_import_parity.py" \
    --source "$EXPORT_IMPORT_SOURCE_URI" \
    --target "$EXPORT_IMPORT_TARGET_URI" \
    --user "${EXPORT_IMPORT_USER:-neo4j}" \
    --password "${EXPORT_IMPORT_PASSWORD:-password}" || exit 1
fi

echo "==> Starting server: serve $DBFILE --port $PORT"
/tmp/gql serve "$DBFILE" --port "$PORT" >"$LOG" 2>&1 &
SERVER_PID=$!

# Wait for the Bolt port to accept connections (up to ~30s).
ready=0
for _ in $(seq 1 60); do
  if python3 -c "import socket,sys
s=socket.socket(); s.settimeout(0.5)
try:
    s.connect(('localhost',$PORT)); s.close()
except Exception: sys.exit(1)" >/dev/null 2>&1; then
    ready=1; break
  fi
  sleep 0.5
done

if [ "$ready" -ne 1 ]; then
  echo "server did not become ready on port $PORT"; cat "$LOG"; exit 1
fi
echo "==> Server ready."

python_ok=1
ts_ok=1

echo ""
echo "===== Python (neo4j) ====="
if GRAPHDB_URI="bolt://localhost:$PORT" "$PYBIN" "$INTEROP/python/interop_python.py"; then
  echo "Python: PASS"
else
  echo "Python: FAIL"; python_ok=0
fi

echo ""
echo "===== TypeScript (neo4j-driver) ====="
TSX="$INTEROP/typescript/node_modules/.bin/tsx"
if [ -x "$TSX" ]; then
  if ( cd "$INTEROP/typescript" && GRAPHDB_URI="bolt://localhost:$PORT" ./node_modules/.bin/tsx interop_ts.ts ); then
    echo "TypeScript: PASS"
  else
    echo "TypeScript: FAIL"; ts_ok=0
  fi
else
  echo "TypeScript: FAIL (tsx dependency unavailable)"; ts_ok=0
fi

echo ""
echo "===== Summary ====="
if [ "$python_ok" -eq 1 ] && [ "$ts_ok" -eq 1 ]; then
  echo "RESULT: PASS"; exit 0
else
  echo "RESULT: FAIL (python=$python_ok ts=$ts_ok)"; exit 1
fi
