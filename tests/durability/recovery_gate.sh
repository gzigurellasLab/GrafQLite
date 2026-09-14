#!/usr/bin/env bash
set -euo pipefail

# Blocking embedded durability contract: crash windows, WAL recovery,
# checkpoint/backup atomicity, size limits, corruption handling, and the
# native single-file path. Keep this list broad enough that new regressions
# cannot silently fall outside the release gate.
go test -count=1 ./internal/wal ./internal/storage \
  -run 'Test(WAL|Crash|Commit|Checkpoint|DatabaseLock|ConcurrentReaders|ConcurrentWritersAndReaders|SingleFile|OnlineBackup|Chaos|Integrity|Recovery|Durable|Oversized|RestoreArchive)'

echo "durability and recovery gate passed"
