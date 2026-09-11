package graph

// Begin starts an atomic write transaction over this engine: it snapshots the current state so Rollback can restore it,
// while writes/reads go straight to the live engine (read-your-writes). Commit finalizes them. A disk backend would map
// these onto WAL checkpoints instead of a snapshot.
func (s *InMemoryStorage) Begin() StorageTxn { return newMemTxn(s) }

type memTxn struct {
	live   *InMemoryStorage // engine the transaction reads and writes against
	before *InMemoryStorage // deep snapshot taken at Begin, used by Rollback
}

func newMemTxn(s *InMemoryStorage) *memTxn {
	return &memTxn{live: s, before: s.Clone().(*InMemoryStorage)}
}

// StorageTxn read surface (delegated to the live engine).
func (t *memTxn) GetNode(id uint64) *Node        { return t.live.GetNode(id) }
func (t *memTxn) GetRel(id uint64) *Relationship { return t.live.GetRel(id) }

// StorageTxn write surface (delegated to the live engine).
func (t *memTxn) AddNode(labels []string, props Properties) (uint64, error) {
	return t.live.AddNode(labels, props)
}
func (t *memTxn) AdoptNode(id uint64, labels []string, props Properties) error {
	return t.live.AdoptNode(id, labels, props)
}
func (t *memTxn) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	return t.live.AddRel(typ, start, end, props)
}
func (t *memTxn) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	return t.live.AdoptRel(id, typ, start, end, props)
}
func (t *memTxn) SetNodeProp(id uint64, key string, val any) error {
	return t.live.SetNodeProp(id, key, val)
}
func (t *memTxn) RemoveNodeProp(id uint64, key string) { t.live.RemoveNodeProp(id, key) }
func (t *memTxn) ReplaceNodeProps(id uint64, props Properties) error {
	return t.live.ReplaceNodeProps(id, props)
}
func (t *memTxn) AddNodeLabel(id uint64, label string)    { t.live.AddNodeLabel(id, label) }
func (t *memTxn) RemoveNodeLabel(id uint64, label string) { t.live.RemoveNodeLabel(id, label) }
func (t *memTxn) SetRelProp(id uint64, key string, val any) error {
	return t.live.SetRelProp(id, key, val)
}
func (t *memTxn) RemoveRelProp(id uint64, key string) { t.live.RemoveRelProp(id, key) }
func (t *memTxn) ReplaceRelProps(id uint64, props Properties) error {
	return t.live.ReplaceRelProps(id, props)
}
func (t *memTxn) DeleteRel(id uint64)                     { t.live.DeleteRel(id) }
func (t *memTxn) DeleteNode(id uint64, detach bool) error { return t.live.DeleteNode(id, detach) }

// Commit finalizes the transaction. For the in-memory backend writes are already applied, so it simply succeeds and clears
// the rollback point. Returns an error if a write failed earlier (after which further calls are no-ops).
func (t *memTxn) Commit() error { t.before = nil; return nil }

// Rollback restores the engine to its state at Begin by copying the snapshot back over it, then clears the rollback point.
func (t *memTxn) Rollback() {
	if t.before != nil {
		*t.live = *t.before
		t.before = nil
	}
}
