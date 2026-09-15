#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"

workflow=".github/workflows/ci.yml"
contract="docs/compatibility/release-readiness.md"
test -f "$workflow"
test -f "$contract"

for gate in \
  tests/gates/durability/recovery_gate.sh \
  tests/gates/durability/host_tmpfs_gate.sh \
  tests/gates/fuzz/fuzz_gate.sh \
  tests/gates/performance/benchmark_gate.sh \
  tests/gates/compatibility/gap_matrix_gate.sh \
  tests/gates/compatibility/version_matrix_gate.sh \
  tests/gates/security/bolt_security_gate.sh; do
  test -x "$gate" || {
    echo "release contract references missing/non-executable gate: $gate" >&2
    exit 1
  }
  grep -Fq "$gate" "$workflow" || {
    echo "release gate is not wired into CI: $gate" >&2
    exit 1
  }
done

# The release checklist is only meaningful if each blocking evidence path is
# present in the workflow, not merely described in documentation.
for workflow_ref in \
  'TCK_STRICT: "1"' \
  'go test -race -count=1' \
  'version: 5.20-community' \
  'version: 5.22-community' \
  'version: 5.24-community' \
  'version: 5.26-community' \
  'image: neo4j@sha256:' \
  'tests/differential/neo4j/python/differential_parity.py' \
  'tests/interop/python/interop_python.py' \
  'npm test --prefix tests/interop/typescript' \
  'tests/differential/neo4j/python/vector_score_parity.py' \
  'tests/differential/bolt/test_tls.sh' \
  'tests/differential/neo4j/dumps/test_dump_parity_container.sh' \
  'tests/differential/neo4j/python/schema_parity.py' \
  'tests/differential/neo4j/python/fulltext_parity.py' \
  'tests/differential/neo4j/python/procedure_parity.py' \
  'tests/differential/neo4j/python/admin_parity.py' \
  'tests/differential/neo4j/python/concurrency_parity.py' \
  'tests/differential/neo4j/python/transaction_parity.py' \
  'tests/differential/neo4j/python/database_selection_parity.py' \
  'tests/differential/neo4j/python/database_lifecycle_parity.py' \
  'tests/differential/neo4j/python/export_import_parity.py' \
  'backup "$db"' \
  'restore "$RUNNER_TEMP/features-backup.gqlb"' \
  'native-backup.gqlb' \
  'native-archive-restored.gqlite'; do
  grep -Fq "$workflow_ref" "$workflow" || {
    echo "release evidence is not wired into CI: $workflow_ref" >&2
    exit 1
  }
done

for marker in \
  'failed: 0' \
  'skipped: 0' \
  'bolt-differential' \
  'release-gate:' \
  'Require every blocking job to pass' \
  'name: release-evidence' \
  'path: release-evidence.txt' \
  'race-tests' \
  'NOT_READY' \
  'PRODUCTION_READY'; do
  grep -Fq "$marker" "$contract" "$workflow" || {
    echo "release contract is missing marker: $marker" >&2
    exit 1
  }
done

echo "release readiness wiring gate: PASS"
