# GrafQLite 1.0 release-readiness contract

This checklist is normative. A release is not `PRODUCTION_READY` unless every
blocking item below has current CI evidence. A green local unit run alone is
insufficient.

`tests/gates/compatibility/release_readiness_gate.sh` verifies that the blocking
scripts named here remain executable and wired into `.github/workflows/ci.yml`.
`./check.sh release` runs the same reproducible local gates, but cannot replace
the CI Neo4j version matrix or strict openCypher TCK artifacts.
The `release-gate` workflow job aggregates every blocking job and fails unless
all of them report `success`.

The 1.0 scope is decided in
[ADR 0001](../adr/0001-documented-neo4j-parity-for-1.0.md): documented parity
with Neo4j 5.26 and 2026.x, including Enterprise features and an optional
cluster. The gates below apply to every release. 1.0 also requires that no row
of the compatibility matrix is `PARTIAL`. Earlier 0.x releases may contain
`PARTIAL` rows, provided the matrix describes them.

## Blocking gates

| Area | Required evidence | Current gate |
| --- | --- | --- |
| Build and static checks | `gofmt`, `go vet`, complete build | `static` CI job |
| Complete behavior | all repository tests pass | `unit-tests` CI job |
| Durability | commit/checkpoint/rotation/recovery/import/concurrency, corruption, torn tails, limits, backup/restore | `tests/gates/durability/recovery_gate.sh` |
| Host resource exhaustion | real isolated ENOSPC with integrity after failure | `tests/gates/durability/host_tmpfs_gate.sh` |
| Kernel failures and loss of power | every system call that writes fails once or for good, and the run is cut off at each one without what `fsync` had not confirmed | `tests/gates/durability/kernel_failures_gate.sh` |
| Data races | all packages pass the race detector | `race-tests` matrix |
| Fuzz smoke | parser, PackStream, WAL and single-file recovery targets pass | `tests/gates/fuzz/fuzz_gate.sh` |
| Performance | all benchmark ceilings pass on the CI runner | `tests/gates/performance/benchmark_gate.sh` |
| Compatibility contract | every matrix row has a recognized test/gate/probe/scope audit and all five statuses remain represented | `tests/gates/compatibility/gap_matrix_gate.sh` |
| Persistent format compatibility | v1/v2→v3 migration, legacy catalog migration, current archive/native round trips, and future-version fail-closed behavior | `tests/gates/compatibility/version_matrix_gate.sh` |
| Bolt security hardening | TLS 1.2 minimum, constant-time password verification, non-loopback authentication guard, and non-plaintext credential persistence | `tests/gates/security/bolt_security_gate.sh` and `tests/differential/bolt/test_tls.sh` |
| openCypher | pinned strict corpus reports `failed: 0` and `skipped: 0` | `openCypher-tck` CI job |
| Neo4j differential | supported corpus passes on every declared Community version | `bolt-differential` matrix |
| Bolt interoperability | Python and JavaScript drivers, TLS, authentication, transactions, import/export | differential CI job |
| Backup/restore | native file and `.gqlb` archive round trips validate integrity | smoke and durability gates |

## Explicit non-blockers

The following do not block this product contract and must remain documented as
such:

- for 0.x releases only: Enterprise privilege grammar, administration parity,
  and clustering;
- JMX and JVM/system metrics;
- Neo4j quantized ANN score/order byte parity;
- GrafQLite `inner_product`, which is an explicit extension;
- hardware-specific failure of the kernel or storage device during `fsync`.

## Release decision

The release owner must review the current CI run results and publish the
compatibility matrix with the release. If any required gate is unavailable,
stale, or only locally reproduced, the release status is `NOT_READY`, even if
the implementation appears correct.
