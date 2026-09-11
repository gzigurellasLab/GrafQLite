#!/usr/bin/env bash
# Automated verification for the graphdb project.
#
# Runs, in order:
#   1. go build ./...          — everything compiles
#   2. go vet ./...            — static checks
#   3. go test -race ./...     — full unit + integration suite with the race detector
#   4. coverage gate           — Cypher statements must be >= COVERAGE_MIN
#   5. MCP end-to-end demo     — an MCP client drives the real server binary over stdio
#
# Exits non-zero on the first failure. A single run is the verdict.

set -euo pipefail

COVERAGE_MIN="${COVERAGE_MIN:-89.5}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

BIN="$(mktemp -d)"
trap 'rm -rf "$BIN"' EXIT

echo "==> 0/5 gofmt"
UNFORMATTED="$(gofmt -l .)"
if [ -n "$UNFORMATTED" ]; then
    echo "FAIL: files not gofmt-formatted:"
    echo "$UNFORMATTED"
    exit 1
fi

echo "==> 1/5 go build"
go build ./...

echo "==> 2/6 go vet"
go vet ./...

echo "==> 3/6 go test -race"
go test -race ./...

echo "==> 4/6 coverage gate (Cypher >= ${COVERAGE_MIN}%)"
COVER_OUT="$BIN/coverage.out"
go test -coverpkg=./internal/cypher/... -coverprofile="$COVER_OUT" \
    ./internal/cypher/ ./internal/graph/ ./internal/storage/ >/dev/null
LINE="$(go tool cover -func="$COVER_OUT" | awk '/^total:/ {print $NF}')"
PCT="${LINE%%%}"
echo "engine coverage: ${LINE}"
awk -v p="$PCT" -v min="$COVERAGE_MIN" \
    'BEGIN { if (p < min) { printf "FAIL: coverage %.1f%% < min %.1f%%\n", p, min; exit 1 }
             printf "OK: coverage %.1f%% >= %.1f%%\n", p, min }'

echo "==> 5/6 MCP end-to-end demo"
go build -o "$BIN/graphdb" ./cmd/graphdb
go build -o "$BIN/mcpdemo" ./cmd/mcpdemo
DB="$BIN/demo.db"
rm -f "$DB"
"$BIN/mcpdemo" "$BIN/graphdb" "$DB"

# Persistence across process restarts: a fresh graphdb process must read
# the data the MCP client wrote.
STATS="$("$BIN/graphdb" stats "$DB")"
echo "$STATS"
if ! echo "$STATS" | grep -q '"nodes": 3'; then
    echo "FAIL: expected 3 persisted nodes after restart (Alice, Bob, Mallory)"
    exit 1
fi
echo "MCP demo + persistence check passed (database at: $DB)"

echo "==> 6/6 CLI feature demo"
FEAT="$BIN/features.db"
rm -f "$FEAT"
# MERGE (idempotent), SET, aggregation, var-length path, DELETE/DETACH.
"$BIN/graphdb" exec "$FEAT" 'CREATE (a:Person {name:"Alice", age:30}) -[:KNOWS]-> (b:Person {name:"Bob", age:25}) -[:KNOWS]-> (c:Person {name:"Carol", age:35})' >/dev/null
OUT="$("$BIN/graphdb" query "$FEAT" 'MATCH (a {name:"Alice"}) -[:KNOWS*2]-> (c) RETURN c.name')"
echo "$OUT"
if ! echo "$OUT" | grep -q '"Carol"'; then
    echo "FAIL: var-length path demo"
    exit 1
fi
"$BIN/graphdb" exec "$FEAT" 'MATCH (n {name:"Bob"}) SET n.age = 26' >/dev/null
OUT="$("$BIN/graphdb" query "$FEAT" 'MATCH (n:Person) RETURN sum(n.age) AS total')"
echo "$OUT"
if ! echo "$OUT" | grep -q '91'; then
    echo "FAIL: aggregation demo (sum)"
    exit 1
fi
OUT="$("$BIN/graphdb" exec "$FEAT" 'MATCH (b {name:"Bob"}) DETACH DELETE b')"
echo "$OUT"
OUT="$("$BIN/graphdb" stats "$FEAT")"
if echo "$OUT" | grep -q '"nodes": 3'; then
    echo "FAIL: DETACH DELETE demo"
    exit 1
fi
echo "CLI feature demo passed"

if [ -n "${TCK_FEATURES:-}" ]; then
    echo "==> 7/7 openCypher TCK (features: ${TCK_FEATURES})"
    go build -o "$BIN/tck" ./cmd/tck
    "$BIN/tck" "$TCK_FEATURES" | tee "$BIN/tck.out"
    echo "TCK run complete (informational; not a gate)."
fi

echo
echo "ALL CHECKS PASSED"
