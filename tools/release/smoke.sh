#!/usr/bin/env bash
# Check the archive for this machine: checksum, version, and a database round trip.
set -euo pipefail

if [ "$#" -ne 2 ]; then
    echo "usage: ./tools/release/smoke.sh VERSION DIRECTORY" >&2
    exit 2
fi
version="$1"
directory="$(cd "$2" && pwd)"
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
        echo "error: there is no release for $(uname -m)" >&2
        exit 1
        ;;
esac

work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
(cd "$directory" && sha256sum --check --strict SHA256SUMS)
name="gql-$version-linux-$arch"
tar -xzf "$directory/$name.tar.gz" -C "$work"
gql="$work/$name/gql"

reported="$("$gql" version)"
if [ "$reported" != "GrafQLite $version" ]; then
    echo "error: the binary reports \"$reported\"; want \"GrafQLite $version\"" >&2
    exit 1
fi
"$gql" init "$work/smoke.gqlite"
"$gql" query "$work/smoke.gqlite" 'CREATE (:Person {name: "Ada"})' >/dev/null
people="$("$gql" query "$work/smoke.gqlite" 'MATCH (p:Person) RETURN p.name')"
if [[ "$people" != *Ada* ]]; then
    echo "error: the binary did not read back what it wrote" >&2
    exit 1
fi
echo "release smoke test passed: $name"
