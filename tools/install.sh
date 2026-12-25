#!/usr/bin/env bash
# Build and install the gql executable into an OS-visible bin directory.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PREFIX="${GQL_INSTALL_PREFIX:-${XDG_BIN_HOME:-${HOME}/.local/bin}}"

usage() {
    cat <<'EOF'
usage: ./tools/install.sh [--prefix DIRECTORY]

Build and install the gql executable.

Defaults to ~/.local/bin. Use --prefix /usr/local/bin for a system-wide
installation (the command may require administrator privileges).
EOF
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --prefix)
            if [ "$#" -lt 2 ]; then
                echo "error: --prefix requires a directory" >&2
                exit 2
            fi
            PREFIX="$2"
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "error: unknown argument $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

if ! command -v go >/dev/null 2>&1; then
    echo "error: Go is required; install Go 1.26.12 or newer" >&2
    exit 1
fi

mkdir -p "$PREFIX"
stage_dir="$(mktemp -d)"
trap 'rm -rf -- "$stage_dir"' EXIT

cd "$ROOT"
go build -o "$stage_dir/gql" ./cmd/graphdb
install -m 0755 "$stage_dir/gql" "$PREFIX/gql"

echo "installed $PREFIX/gql"
case ":${PATH}:" in
    *":${PREFIX}:"*) ;;
    *)
        echo "notice: $PREFIX is not currently on PATH"
        echo "add this to your shell profile: export PATH=\"$PREFIX:\$PATH\""
        ;;
esac
