# Review Findings

| ID | Severity | Status | Merge Blocker | Description | Reference | Suggested Fix |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| F-001 | Critical | Open | true | **MVCC Violation: Concurrent Modification of Committed Snapshots.** `DenseStorage.Clone` performs a shallow copy of slices (`nodeLabels`, `nodeProps`, etc.). When `CommitTx` clones the committed graph to apply mutations, it modifies the underlying arrays of the committed state in-place. Concurrent readers observing the "immutable" snapshot will see uncommitted or partially applied changes, violating snapshot isolation. | `internal/graph/dense.go:563-586`, `internal/storage/durable.go:190-215` | Implement deep copying of slices in `DenseStorage.Clone` or use a copy-on-write (CoW) mechanism for slice modifications. |

## Merge Blocker Verification

### F-001
- **Defect-class verification:** PASS. This is a fundamental correctness bug causing data inconsistency and violating the promised MVCC snapshot isolation.
- **Merge-impact verification:** PASS. The bug is in the primary write path (`CommitTx`) and the core cloning mechanism. It introduces non-deterministic read-side corruption on any reachable path involving concurrent reads and writes.
