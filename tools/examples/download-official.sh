#!/usr/bin/env bash
# Download canonical Neo4j example dumps without checking generated archives in.
set -euo pipefail

if [ "$#" -gt 0 ] && [[ "$1" != -* ]]; then
    destination="$1"
    shift
else
    destination="/tmp/neo4j-example-dumps"
fi
mkdir -p "$destination"

if [ "$#" -eq 0 ]; then
    set -- movies northwind stackoverflow recommendations fincen pole twitter-v2
fi

for dataset do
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
    url="https://raw.githubusercontent.com/neo4j-graph-examples/$repo/main/data/$dump"
    curl --fail --location --silent --show-error --output "$destination/$dump" "$url"
    echo "$dataset: $url"
done
