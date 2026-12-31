#!/usr/bin/env bash
set -euo pipefail

# Needs strace, Python 3 and Linux.
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

go build -o "$TMP/kernel" ./tests/gates/durability/kernel
python3 tests/gates/durability/kernel_failures.py "$TMP/kernel"

echo "kernel failure and power loss gate passed"
