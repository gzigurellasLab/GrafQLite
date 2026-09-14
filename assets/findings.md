# Review Findings

| ID | Severity | Status | Merge Blocker | Description | Reference | Suggested Fix |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| F-001 | Critical | Closed | true | **MVCC Violation: Concurrent Modification of Committed Snapshots.** `DenseStorage.Clone` performed a shallow copy of slices (`nodeLabels`, `nodeProps`, etc.), allowing a transaction clone to mutate committed reader state. | `internal/graph/dense.go:620-660`, `internal/storage/durable.go:190-215` | Fixed with deep copies for structural slices, property maps, label/type maps, and vector storage; regression coverage is in `internal/graph/dense_clone_test.go` and race-verified with `go test -race ./internal/graph ./internal/storage ./internal/db`. |

## Merge Blocker Verification

### F-001
- **Defect-class verification:** PASS. The defect was reproducible in the clone/write path and violated MVCC snapshot isolation.
- **Fix verification:** PASS. `DenseStorage.Clone` now deep-copies all mutable engine state; clone-isolation tests cover labels, properties, vectors, structural arrays, and type registries.
- **Race verification:** PASS. `go test -race -count=1 ./internal/graph ./internal/storage ./internal/db`.
