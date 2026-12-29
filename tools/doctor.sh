#!/usr/bin/env bash
# Check the local tools needed for the normal development workflow.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
failed=0

require_command() {
    local command_name="$1"
    local install_hint="$2"
    if ! command -v "$command_name" >/dev/null 2>&1; then
        echo "MISSING: $command_name ($install_hint)" >&2
        failed=1
        return
    fi
    local version_output
    case "$command_name" in
        go) version_output="$(go version 2>&1 | head -n 1)" ;;
        *) version_output="$($command_name --version 2>&1 | head -n 1)" ;;
    esac
    echo "OK: $command_name ($version_output)"
}

require_command go "install Go 1.26.12 or newer"
require_command node "install Node.js 22.12.0 or newer"
require_command npm "install npm (bundled with Node.js)"

if command -v go >/dev/null 2>&1; then
    go_version="$(go env GOVERSION 2>/dev/null | sed 's/^go//' || true)"
    if [ -n "$go_version" ] && [ "$(printf '%s\n' '1.26.12' "$go_version" | sort -V | head -n 1)" != "1.26.12" ]; then
        echo "FAIL: Go $go_version is too old; need 1.26.12 or newer" >&2
        failed=1
    fi
fi

if command -v node >/dev/null 2>&1; then
    node_version="$(node -p 'process.versions.node' 2>/dev/null || true)"
    node_major="${node_version%%.*}"
    node_minor="${node_version#*.}"
    node_minor="${node_minor%%.*}"
    node_supported=0
    case "$node_major" in
        22)
            if [ "$node_minor" -ge 12 ] 2>/dev/null; then
                node_supported=1
            fi
            ;;
        24)
            node_supported=1
            ;;
        *)
            if [ "$node_major" -ge 26 ] 2>/dev/null; then
                node_supported=1
            fi
            ;;
    esac
    if [ -n "$node_version" ] && [ "$node_supported" -ne 1 ]; then
        echo "FAIL: Node.js $node_version is unsupported; need 22.12.0+, 24.x, or 26+" >&2
        failed=1
    fi
fi

if [ -x "$ROOT/webapp/node_modules/.bin/esbuild" ]; then
    echo "OK: webapp dependencies installed"
else
    echo "NOTICE: webapp dependencies are not installed; run ./tools/bootstrap.sh"
fi

if command -v python3 >/dev/null 2>&1; then
    echo "OK: python3 ($(python3 --version 2>&1))"
else
    echo "NOTICE: python3 is unavailable; interop and dump tooling will be skipped"
fi

if command -v docker >/dev/null 2>&1; then
    echo "OK: docker ($(docker --version 2>&1 | head -n 1))"
else
    echo "NOTICE: docker is unavailable; Neo4j differential and dump gates need Docker"
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "doctor OK"
