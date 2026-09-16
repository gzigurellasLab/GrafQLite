#!/usr/bin/env bash
# Build the gql CLI into a predictable local location.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT="${GQL_BIN:-$ROOT/bin/gql}"

mkdir -p "$(dirname "$OUTPUT")"
go build -o "$OUTPUT" ./cmd/graphdb
echo "built $OUTPUT"
