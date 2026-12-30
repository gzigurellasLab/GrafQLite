#!/usr/bin/env bash
set -euo pipefail

# Short bounded smoke budgets keep required CI predictable; longer campaigns
# can run offline or nightly with the same targets.
go test ./internal/cypher -run '^$' -fuzz FuzzParseNeverPanics -parallel=2 -fuzztime=5s
go test ./internal/fulltext -run '^$' -fuzz FuzzParse -parallel=2 -fuzztime=5s
go test ./internal/bolt -run '^$' -fuzz FuzzPackStreamNeverPanics -parallel=2 -fuzztime=5s
go test ./internal/wal -run '^$' -fuzz FuzzRecoveryNeverPanics -parallel=2 -fuzztime=5s
go test ./internal/storage -run '^$' -fuzz FuzzSingleFileOpenNeverPanics -parallel=2 -fuzztime=5s
echo "fuzz smoke gate passed"
