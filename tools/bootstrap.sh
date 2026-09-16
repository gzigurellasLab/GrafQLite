#!/usr/bin/env bash
# Install locked frontend dependencies, build web assets, and build gql.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

./tools/doctor.sh
npm ci --prefix "$ROOT/webapp" --ignore-scripts
npm run build --prefix "$ROOT/webapp"
./tools/build.sh
echo "bootstrap complete; run ./check.sh fast to verify the repository"
