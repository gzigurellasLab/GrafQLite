#!/usr/bin/env bash
# Builds the server binary used by the browser tests and prints its path.
# `npm run test:browser` runs this before Playwright, so that a cold build does
# not count against the webServer startup timeout. start-web-server.sh runs it
# again: Go skips the work when the binary is current, and otherwise rebuilds
# it, so a missing or stale binary is never used.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
server_bin="$root/bin/graphdb-e2e"
go build -C "$root" -o "$server_bin" ./cmd/graphdb
printf '%s\n' "$server_bin"
