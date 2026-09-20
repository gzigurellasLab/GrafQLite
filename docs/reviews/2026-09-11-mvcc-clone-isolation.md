# MVCC clone isolation review

- **ID:** F-001
- **Severity:** Critical
- **Status:** Closed
- **Was a merge blocker:** Yes

## Finding

`DenseStorage.Clone` performed shallow copies of mutable slices such as
`nodeLabels` and `nodeProps`. A transaction clone could therefore mutate state
observed by committed readers, violating MVCC snapshot isolation.

References at the time of review:

- `internal/graph/dense.go:620-660`
- `internal/storage/durable.go:190-215`

## Resolution

`DenseStorage.Clone` now deep-copies structural slices, property maps,
label/type maps, and vector storage. Regression coverage was added for labels,
properties, vectors, structural arrays, and type registries.

## Verification

- Defect-class verification: **PASS**. The clone/write path reproduced the
  snapshot-isolation defect.
- Fix verification: **PASS**. Clone-isolation tests cover all mutable engine
  state listed above.
- Race verification: **PASS**.

```text
go test -race -count=1 ./internal/graph ./internal/storage ./internal/db
```
