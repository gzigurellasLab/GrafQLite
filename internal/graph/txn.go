package graph

// Txn is an atomic unit of work over a storage engine: every write made through it either all takes effect (Commit) or
// none does (Rollback). It mirrors the StorageTxn contract so a disk backend can map this to WAL checkpoints without
// changing executor code that uses Graph.Begin().
type Txn struct {
	e StorageTxn
}

func (t *Txn) GetNode(id uint64) *Node        { return t.e.GetNode(id) }
func (t *Txn) GetRel(id uint64) *Relationship { return t.e.GetRel(id) }

func (t *Txn) AddNode(labels []string, props Properties) (uint64, error) {
	return t.e.AddNode(labels, props)
}
func (t *Txn) AdoptNode(id uint64, labels []string, props Properties) error {
	return t.e.AdoptNode(id, labels, props)
}
func (t *Txn) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	return t.e.AddRel(typ, start, end, props)
}
func (t *Txn) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	return t.e.AdoptRel(id, typ, start, end, props)
}

func (t *Txn) SetNodeProp(id uint64, key string, val any) error { return t.e.SetNodeProp(id, key, val) }
func (t *Txn) RemoveNodeProp(id uint64, key string)             { t.e.RemoveNodeProp(id, key) }
func (t *Txn) ReplaceNodeProps(id uint64, props Properties) error {
	return t.e.ReplaceNodeProps(id, props)
}
func (t *Txn) AddNodeLabel(id uint64, label string)            { t.e.AddNodeLabel(id, label) }
func (t *Txn) RemoveNodeLabel(id uint64, label string)         { t.e.RemoveNodeLabel(id, label) }
func (t *Txn) SetRelProp(id uint64, key string, val any) error { return t.e.SetRelProp(id, key, val) }
func (t *Txn) RemoveRelProp(id uint64, key string)             { t.e.RemoveRelProp(id, key) }
func (t *Txn) ReplaceRelProps(id uint64, props Properties) error {
	return t.e.ReplaceRelProps(id, props)
}

func (t *Txn) DeleteRel(id uint64)                     { t.e.DeleteRel(id) }
func (t *Txn) DeleteNode(id uint64, detach bool) error { return t.e.DeleteNode(id, detach) }

// Commit publishes the transaction's writes. For the in-memory backend they are already applied; this finalizes them.
// It returns an error without publishing if a write failed earlier (after which further calls are no-ops).
func (t *Txn) Commit() error { return t.e.Commit() }

// Rollback discards all of the transaction's writes, restoring the engine to its state at Begin.
func (t *Txn) Rollback() { t.e.Rollback() }
