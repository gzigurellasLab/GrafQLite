#!/usr/bin/env bash
set -euo pipefail

# Use several wall-clock samples rather than one iteration. This makes the
# ceiling a regression gate instead of a noisy single local timing, while the
# bounded duration keeps CI predictable.
out=$(go test ./internal/perf -run '^$' -bench 'Benchmark(LookupIndexed|Traversal|PatternMultiHop|Aggregation|ImportRestore|ConcurrentReads|VectorSearch|CypherIndexedLookup|CypherAggregation|CypherDeterministicScan)$' -benchtime=100ms -count=3)
printf '%s\n' "$out"

# Conservative Linux CI budgets in ns/op. They are ceilings, not machine-specific targets.
check_budget() {
  name=$1
  limit=$2
  value=$(awk -v pattern="^${name}-" '$1 ~ pattern { if (!found || ($3 + 0) > max) max = $3 + 0; found = 1 } END { if (found) print max }' <<<"$out")
  if [[ -z "$value" ]]; then
    echo "missing benchmark: $name" >&2
    exit 1
  fi
  awk -v name="$name" -v value="$value" -v limit="$limit" 'BEGIN {
    if ((value + 0) > (limit + 0)) {
      printf "benchmark %s exceeded %d ns/op: %s\n", name, limit, value > "/dev/stderr"
      exit 1
    }
  }'
}

check_budget BenchmarkLookupIndexed 100000
check_budget BenchmarkTraversal 1000000
check_budget BenchmarkPatternMultiHop 2000000
check_budget BenchmarkAggregation 10000000
check_budget BenchmarkImportRestore 100000000
check_budget BenchmarkConcurrentReads 1000000
check_budget BenchmarkVectorSearch 600000000
check_budget BenchmarkCypherIndexedLookup 1000000
check_budget BenchmarkCypherAggregation 20000000
check_budget BenchmarkCypherDeterministicScan 10000000

echo "performance benchmark gate passed"
