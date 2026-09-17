#!/usr/bin/env bash
set -euo pipefail

# Exercise a real ENOSPC path in an isolated tmpfs. The database and failed
# writes never touch the host filesystem; Docker is used only as a portable
# Linux harness for a bounded filesystem.
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
IMAGE="${DURABILITY_TMPFS_IMAGE:-neo4j@sha256:22ec5cd05a8cbb372fc4bed5e384c30bc75fd92504c72be4462039761b105f61}"
SIZE="${DURABILITY_TMPFS_SIZE:-128k}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

go build -o "$TMP/gql" ./cmd/graphdb

docker run --rm --network none \
  --tmpfs "/db:rw,size=${SIZE}" \
  -v "$TMP/gql:/gql:ro" \
  "$IMAGE" bash -eu -c '
    /gql init /db/host.gqlite >/dev/null 2>&1 || true
    payload=$(printf "%10000s" x | tr " " x)
    failed=0
    for i in $(seq 1 100); do
      set +e
      /gql query /db/host.gqlite "CREATE (:Fill {id: $i, payload: \"$payload\"})" >/dev/null 2>&1
      rc=$?
      set -e
      if [ "$rc" -ne 0 ]; then
        failed=1
        break
      fi
    done
    test "$failed" -eq 1
    /gql check /db/host.gqlite | grep -q "integrity OK"
  '

echo "isolated tmpfs ENOSPC durability gate passed"
