#!/usr/bin/env bash
set -euo pipefail

# Short bounded smoke budgets keep required CI predictable; longer campaigns
# can run offline or nightly with the same targets.
go test ./internal/cypher -run '^$' -fuzz FuzzParseNeverPanics -fuzztime=5s
go test ./internal/bolt -run '^$' -fuzz FuzzPackStreamNeverPanics -fuzztime=5s
go test ./internal/wal -run '^$' -fuzz FuzzRecoveryNeverPanics -fuzztime=5s
go test ./internal/storage -run '^$' -fuzz FuzzSingleFileOpenNeverPanics -fuzztime=5s
echo "fuzz smoke gate passed"
