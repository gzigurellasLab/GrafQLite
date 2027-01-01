#!/usr/bin/env bash
# Runs dump_parity.py with Neo4j, gql, and the Python client in one Docker
# network namespace. This works even when the Docker daemon cannot publish
# container ports to the host.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
INTEROP="$ROOT/tests/differential/neo4j/dumps"
DATASETS="${*:-movies northwind stackoverflow}"
NAME="gqlite-dump-parity-$$"
GQL_PORT="${GQL_PARITY_PORT:-$((18000 + $$ % 1000))}"
NEO4J_IMAGE="${NEO4J_IMAGE:-neo4j@sha256:22ec5cd05a8cbb372fc4bed5e384c30bc75fd92504c72be4462039761b105f61}"
TMP="$(mktemp -d -t gqlite-dumps.XXXXXX)"
cleanup() {
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT INT TERM

go build -o "$TMP/gql" ./cmd/graphdb
docker run --name "$NAME" -d --network host -e NEO4J_AUTH=neo4j/password \
  "$NEO4J_IMAGE" tail -f /dev/null >/dev/null
docker exec "$NAME" neo4j-admin dbms set-initial-password password >/dev/null

for dataset in $DATASETS; do
  case "$dataset" in
    movies) repo=movies; dump=movies-50.dump ;;
    northwind) repo=northwind; dump=northwind-50.dump ;;
    stackoverflow) repo=stackoverflow; dump=stackoverflow-50.dump ;;
    recommendations) repo=recommendations; dump=recommendations-50.dump ;;
    fincen) repo=fincen; dump=fincen-50.dump ;;
    pole) repo=pole; dump=pole-50.dump ;;
    twitter-v2) repo=twitter-v2; dump=twitter-v2-50.dump ;;
    *) echo "unknown dataset: $dataset" >&2; exit 2 ;;
  esac
  curl -L --fail --silent --show-error \
    -o "$TMP/$dump" "https://raw.githubusercontent.com/neo4j-graph-examples/$repo/main/data/$dump"
  docker cp "$TMP/$dump" "$NAME:/var/lib/neo4j/import/neo4j.dump"
  docker exec "$NAME" neo4j-admin database load neo4j \
    --from-path=/var/lib/neo4j/import --overwrite-destination=true >/dev/null
  docker cp "$TMP/gql" "$NAME:/tmp/gql"
  docker exec -d "$NAME" /tmp/gql serve /tmp/$dataset.db --listen 0.0.0.0 --port "$GQL_PORT" --setting server.http.enabled=false \
    --user neo4j --password password >/dev/null
  docker exec -d "$NAME" neo4j console >/dev/null
  docker run --rm --network container:"$NAME" \
    -v "$INTEROP:/interop:ro" -v "$ROOT/requirements-ci.txt:/requirements-ci.txt:ro" -e NEO4J_PARITY_URI=bolt://127.0.0.1:7687 \
    -e GQL_PARITY_URI=bolt://127.0.0.1:"$GQL_PORT" \
    python:3.14-slim sh -lc \
    'pip install --quiet -r /requirements-ci.txt && python /interop/dump_parity.py "$1"' sh "$dataset"
  docker exec "$NAME" pkill -f '/tmp/gql serve' >/dev/null 2>&1 || true
  docker exec "$NAME" neo4j stop >/dev/null 2>&1 || true
done
