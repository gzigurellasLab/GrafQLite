#!/usr/bin/env bash
# Automated verification for the GrafQLite project.
#
# Runs, in order:
#   1. go build ./cmd/... ./internal/... ./pkg/... — everything compiles
#   2. go vet ./cmd/... ./internal/... ./pkg/...   — static checks
#   3. tests                   — fast mode uses go test; full mode uses -race
#   4. coverage gate           — Cypher has a floor and a higher target
#   5. MCP end-to-end demo     — an MCP client drives the real server binary over stdio
#   release                     — full local checks plus all reproducible 1.0 gates
#
# Exits non-zero on the first failure. A single run is the verdict.

set -euo pipefail

COVERAGE_FLOOR="${COVERAGE_FLOOR:-88.5}"
COVERAGE_TARGET="${COVERAGE_TARGET:-90.0}"
GRAPH_COVERAGE_FLOOR="${GRAPH_COVERAGE_FLOOR:-44.0}"
STORAGE_COVERAGE_FLOOR="${STORAGE_COVERAGE_FLOOR:-60.0}"
DISKSTORAGE_COVERAGE_FLOOR="${DISKSTORAGE_COVERAGE_FLOOR:-60.0}"
MCP_COVERAGE_FLOOR="${MCP_COVERAGE_FLOOR:-30.0}"
BOLTSERVER_COVERAGE_FLOOR="${BOLTSERVER_COVERAGE_FLOOR:-45.0}"
WEBSERVER_COVERAGE_FLOOR="${WEBSERVER_COVERAGE_FLOOR:-40.0}"
GRAFQLITE_COVERAGE_FLOOR="${GRAFQLITE_COVERAGE_FLOOR:-40.0}"
MODE="${1:-fast}"
if [ "$MODE" != "fast" ] && [ "$MODE" != "full" ] && [ "$MODE" != "coverage" ] && [ "$MODE" != "tck" ] && [ "$MODE" != "release" ] && [ "$MODE" != "static" ] && [ "$MODE" != "backend" ] && [ "$MODE" != "frontend" ] && [ "$MODE" != "frontend-e2e" ]; then
    echo "usage: $0 [fast|full|backend|coverage|tck|release|static|frontend|frontend-e2e]" >&2
    exit 2
fi
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

GO_PACKAGES=(./cmd/... ./internal/... ./pkg/...)

ensure_frontend_dependencies() {
    if [ ! -x "$ROOT/webapp/node_modules/.bin/esbuild" ] || \
       [ ! -x "$ROOT/webapp/node_modules/.bin/eslint" ] || \
       [ ! -x "$ROOT/webapp/node_modules/.bin/tsc" ] || \
       [ ! -x "$ROOT/webapp/node_modules/.bin/vitest" ] || \
       [ ! -x "$ROOT/webapp/node_modules/.bin/playwright" ]; then
        npm ci --prefix "$ROOT/webapp" --ignore-scripts
    fi
}

build_web_assets() {
    ensure_frontend_dependencies
    npm run build --prefix "$ROOT/webapp"
    if [ "${CI:-}" = "true" ] && ! git diff --quiet -- internal/webserver/static; then
        echo "FAIL: generated web assets are stale; commit the output of npm run build --prefix webapp" >&2
        git diff --stat -- internal/webserver/static >&2
        exit 1
    elif ! git diff --quiet -- internal/webserver/static; then
        echo "NOTICE: generated web assets changed; include internal/webserver/static in the commit"
    fi
}

if [ "$MODE" = "frontend" ] || [ "$MODE" = "frontend-e2e" ]; then
    echo "==> frontend quality checks"
    ensure_frontend_dependencies
    npm run check --prefix "$ROOT/webapp"
    build_web_assets
    if [ "$MODE" = "frontend-e2e" ]; then
        echo "==> browser smoke tests"
        npm run test:browser --prefix "$ROOT/webapp"
    fi
    exit 0
fi

if [ "$MODE" = "static" ]; then
    echo "==> 0/3 gofmt"
    UNFORMATTED="$(gofmt -l cmd internal pkg)"
    if [ -n "$UNFORMATTED" ]; then
        echo "FAIL: files not gofmt-formatted:"
        echo "$UNFORMATTED"
        exit 1
    fi
    echo "==> 1/3 web editor assets"
    build_web_assets
    echo "==> 2/3 go build"
    go build "${GO_PACKAGES[@]}"
    echo "==> 3/3 go vet"
    go vet "${GO_PACKAGES[@]}"
    exit 0
fi

BIN="$(mktemp -d)"
trap 'rm -rf "$BIN"' EXIT

if [ "$MODE" = "backend" ]; then
    echo "==> backend format, build, vet and tests"
    UNFORMATTED="$(gofmt -l cmd internal pkg)"
    if [ -n "$UNFORMATTED" ]; then
        echo "FAIL: files not gofmt-formatted:"
        echo "$UNFORMATTED"
        exit 1
    fi
    go build "${GO_PACKAGES[@]}"
    go vet "${GO_PACKAGES[@]}"
    go test "${GO_PACKAGES[@]}"
    exit 0
fi

if [ "$MODE" = "tck" ]; then
    if [ -z "${TCK_FEATURES:-}" ]; then
        echo "FAIL: TCK_FEATURES must point to the openCypher feature directory" >&2
        exit 2
    fi
    echo "==> openCypher TCK (features: ${TCK_FEATURES})"
    go build -o "$BIN/tck" ./cmd/tck
    TCK_STRICT="${TCK_STRICT:-0}" "$BIN/tck" "$TCK_FEATURES" | tee "$BIN/tck.out"
    if [ "${TCK_STRICT:-0}" = "1" ]; then
        if ! grep -q 'failed: 0' "$BIN/tck.out" || ! grep -q 'skipped: 0' "$BIN/tck.out"; then
            echo "FAIL: strict openCypher TCK requires failed: 0 and skipped: 0" >&2
            exit 1
        fi
    fi
    exit 0
fi

if [ "$MODE" = "release" ]; then
    echo "==> release preflight: full repository checks"
    "$ROOT/check.sh" full
    echo "==> release preflight: blocking reproducible gates"
    bash tests/gates/durability/recovery_gate.sh
    bash tests/gates/durability/host_tmpfs_gate.sh
    bash tests/gates/durability/kernel_failures_gate.sh
    bash tests/gates/compatibility/version_matrix_gate.sh
    bash tests/gates/security/bolt_security_gate.sh
    bash tests/gates/performance/benchmark_gate.sh
    bash tests/gates/fuzz/fuzz_gate.sh
    bash tests/gates/compatibility/gap_matrix_gate.sh
    bash tests/gates/compatibility/release_readiness_gate.sh
    echo "RELEASE PREFLIGHT PASSED (CI Neo4j/TCK evidence still required)"
    exit 0
fi

if [ "$MODE" != "coverage" ]; then
    echo "==> web editor assets"
    build_web_assets
fi

echo "==> 0/5 gofmt"
UNFORMATTED="$(gofmt -l cmd internal pkg)"
if [ -n "$UNFORMATTED" ]; then
    echo "FAIL: files not gofmt-formatted:"
    echo "$UNFORMATTED"
    exit 1
fi

if [ "$MODE" != "coverage" ]; then
    echo "==> 1/5 go build"
    go build "${GO_PACKAGES[@]}"

    echo "==> 2/6 go vet"
    go vet "${GO_PACKAGES[@]}"

    if [ "$MODE" = "full" ]; then
        echo "==> 3/6 go test -race (full)"
        go test -race "${GO_PACKAGES[@]}"
    else
        echo "==> 3/6 go test (fast)"
        go test "${GO_PACKAGES[@]}"
    fi
fi

echo "==> 4/6 coverage gate (Cypher floor >= ${COVERAGE_FLOOR}%, target ${COVERAGE_TARGET}%)"
COVER_OUT="$BIN/coverage.out"
# Routed and transactional Cypher paths are exercised by DB/Bolt integration tests.
if ! COVER_LOG="$(go test -coverpkg=./internal/cypher/... -coverprofile="$COVER_OUT" \
    ./internal/cypher/ ./internal/graph/ ./internal/storage/ \
    ./internal/db/ ./internal/boltserver/ 2>&1)"; then
    printf '%s\n' "$COVER_LOG" >&2
    echo "FAIL: tests failed while measuring coverage" >&2
    exit 1
fi
LINE="$(go tool cover -func="$COVER_OUT" | awk '/^total:/ {print $NF}')"
PCT="${LINE%%%}"
echo "engine coverage: ${LINE}"
awk -v p="$PCT" -v floor="$COVERAGE_FLOOR" -v target="$COVERAGE_TARGET" \
    'BEGIN { if (p < floor) { printf "FAIL: coverage %.1f%% < floor %.1f%%\n", p, floor; exit 1 }
             if (p < target) { printf "WARN: coverage %.1f%% is below target %.1f%%\n", p, target }
             else { printf "OK: coverage %.1f%% >= target %.1f%%\n", p, target } }'

echo "==> package coverage floors"
check_package_coverage() {
    local pkg="$1"
    local floor="$2"
    local output pct
    if ! output="$(go test -cover "$pkg" 2>&1)"; then
        printf '%s\n' "$output" >&2
        echo "FAIL: tests failed in $pkg" >&2
        exit 1
    fi
    echo "$output"
    pct="$(printf '%s\n' "$output" | sed -n 's/.*coverage: \([0-9.]*\)%.*/\1/p')"
    if [ -z "$pct" ]; then
        echo "FAIL: could not read coverage for $pkg" >&2
        exit 1
    fi
    awk -v pkg="$pkg" -v p="$pct" -v floor="$floor" \
        'BEGIN { if (p < floor) { printf "FAIL: %s coverage %.1f%% < floor %.1f%%\n", pkg, p, floor; exit 1 }
                 printf "OK: %s coverage %.1f%% >= floor %.1f%%\n", pkg, p, floor }'
}
check_package_coverage ./internal/graph "$GRAPH_COVERAGE_FLOOR"
check_package_coverage ./internal/storage "$STORAGE_COVERAGE_FLOOR"
check_package_coverage ./internal/diskstorage "$DISKSTORAGE_COVERAGE_FLOOR"
check_package_coverage ./internal/mcpserver "$MCP_COVERAGE_FLOOR"
check_package_coverage ./internal/boltserver "$BOLTSERVER_COVERAGE_FLOOR"
check_package_coverage ./internal/webserver "$WEBSERVER_COVERAGE_FLOOR"
check_package_coverage ./pkg/grafqlite "$GRAFQLITE_COVERAGE_FLOOR"

if [ "$MODE" = "coverage" ]; then
    exit 0
fi

echo "==> 5/6 MCP end-to-end demo"
go build -o "$BIN/gql" ./cmd/graphdb
go build -o "$BIN/mcpdemo" ./cmd/mcpdemo
DB="$BIN/demo.db"
rm -f "$DB"
"$BIN/mcpdemo" "$BIN/gql" "$DB"

# Persistence across process restarts: a fresh gql process must read
# the data the MCP client wrote.
STATS="$("$BIN/gql" stats "$DB")"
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
"$BIN/gql" query "$FEAT" 'CREATE (a:Person {name:"Alice", age:30}) -[:KNOWS]-> (b:Person {name:"Bob", age:25}) -[:KNOWS]-> (c:Person {name:"Carol", age:35})' >/dev/null
OUT="$("$BIN/gql" query "$FEAT" 'MATCH (a {name:"Alice"}) -[:KNOWS*2]-> (c) RETURN c.name')"
echo "$OUT"
if ! echo "$OUT" | grep -q '"Carol"'; then
    echo "FAIL: var-length path demo"
    exit 1
fi
"$BIN/gql" query "$FEAT" 'MATCH (n {name:"Bob"}) SET n.age = 26' >/dev/null
OUT="$("$BIN/gql" query "$FEAT" 'MATCH (n:Person) RETURN sum(n.age) AS total')"
echo "$OUT"
if ! echo "$OUT" | grep -q '91'; then
    echo "FAIL: aggregation demo (sum)"
    exit 1
fi
OUT="$("$BIN/gql" query "$FEAT" 'MATCH (b {name:"Bob"}) DETACH DELETE b')"
echo "$OUT"
OUT="$("$BIN/gql" stats "$FEAT")"
if echo "$OUT" | grep -q '"nodes": 3'; then
    echo "FAIL: DETACH DELETE demo"
    exit 1
fi
echo "CLI feature demo passed"

if [ -n "${TCK_FEATURES:-}" ]; then
	 echo "==> 7/7 openCypher TCK (features: ${TCK_FEATURES})"
	 go build -o "$BIN/tck" ./cmd/tck
	 TCK_STRICT="${TCK_STRICT:-0}" "$BIN/tck" "$TCK_FEATURES" | tee "$BIN/tck.out"
	 if [ "${TCK_STRICT:-0}" = "1" ]; then
		 if ! grep -q 'failed: 0' "$BIN/tck.out" || ! grep -q 'skipped: 0' "$BIN/tck.out"; then
			 echo "FAIL: strict openCypher TCK requires failed: 0 and skipped: 0" >&2
			exit 1
		 fi
	 else
		 echo "TCK run complete (non-strict mode)."
	 fi
fi

echo
echo "ALL CHECKS PASSED"
