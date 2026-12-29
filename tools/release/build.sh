#!/usr/bin/env bash
# Build the files of a GitHub release: Linux archives, checksums, and notes.
# It publishes nothing.
set -euo pipefail

usage() {
    cat <<'EOF'
usage: ./tools/release/build.sh VERSION OUTPUT_DIRECTORY [--draft-notes]

VERSION has no leading "v", for example 0.1.0 or 0.2.0-rc.1. The notes come from
the CHANGELOG.md section with that version. With --draft-notes, the "Unreleased"
section is used when that section does not exist yet.
EOF
}

if [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
    usage
    exit 0
fi
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ] || { [ "$#" -eq 3 ] && [ "$3" != "--draft-notes" ]; }; then
    usage >&2
    exit 2
fi

version="$1"
number='(0|[1-9][0-9]*)'
if ! [[ "$version" =~ ^$number\.$number\.$number(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ ]]; then
    echo "error: $version is not a version such as 0.1.0 or 0.2.0-rc.1" >&2
    exit 2
fi

mkdir -p "$2"
output="$(cd "$2" && pwd)"
if [ -n "$(ls -A "$output")" ]; then
    echo "error: $output is not empty" >&2
    exit 1
fi
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# Print the lines between "## HEADING", with an optional " - DATE", and the next
# section.
changelog_section() {
    awk -v heading="$1" '
        /^## / { inside = ($2 == heading); next }
        inside { print }
    ' CHANGELOG.md | sed -e '/./,$!d'
}
notes="$(changelog_section "$version")"
if [ -z "$notes" ] && [ "${3:-}" = "--draft-notes" ]; then
    echo "notice: CHANGELOG.md has no section for $version; using Unreleased"
    notes="$(changelog_section Unreleased)"
    # The section is empty right after a release.
    notes="${notes:-No changes yet.}"
fi
if [ -z "$notes" ]; then
    echo "error: CHANGELOG.md has no notes under \"## $version\"" >&2
    exit 1
fi

stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
for arch in amd64 arm64; do
    name="gql-$version-linux-$arch"
    mkdir "$stage/$name"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
        -ldflags "-s -w -X main.buildVersion=$version" \
        -o "$stage/$name/gql" ./cmd/graphdb
    cp LICENSE "$stage/$name/"
    # Fixed metadata: the same commit and Go version give the same archive.
    tar --sort=name --owner=0 --group=0 --numeric-owner --mode='u=rwX,go=rX' \
        --mtime="@$(git log -1 --format=%ct)" \
        -C "$stage" -cf - "$name" | gzip -n >"$output/$name.tar.gz"
done
(cd "$output" && sha256sum -- *.tar.gz >SHA256SUMS)
printf '%s\n' "$notes" >"$output/notes.md"
echo "built GrafQLite $version in $output"
