package diskstorage

import (
	"container/list"
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// commitNode persists a node's adjacency pointers and payload blob. It is the single write path for every node mutation so
// that record invariants (valid flag, chain heads, overflow offset/length) stay consistent with what scans observe.
func (e *DiskStorageEngine) commitNode(id uint64, firstOut, firstIn uint64, labels []string, props graph.Properties) error {
	blob, err := encNodePayload(labels, props)
	if err != nil {
		return err
	}
	off, length, err := e.allocPayload(blob)
	if err != nil {
		return err
	}
	rec := [9]uint64{1, firstOut, firstIn, off, length}
	if err := e.writeNodeRaw(id, rec); err != nil {
		return err
	}
	e.invalidateDerivedIndexes()
	return nil
}

// commitRel persists a relationship's endpoints, adjacency pointers, and payload blob.
func (e *DiskStorageEngine) commitRel(id uint64, start, end, nextOut, prevOut, nextIn, prevIn uint64, typ string, props graph.Properties) error {
	blob, err := encRelPayload(typ, props)
	if err != nil {
		return err
	}
	off, length, err := e.allocPayload(blob)
	if err != nil {
		return err
	}
	rec := [9]uint64{1, start, end, nextOut, prevOut, nextIn, prevIn, off, length}
	if err := e.writeRelRaw(id, rec); err != nil {
		return err
	}
	e.invalidateDerivedIndexes()
	return nil
}

// persistNodeState rewrites a node's payload (labels + props) while preserving its adjacency chain heads. Callers mutate the
// cached *graph.Node in place first; this persists that state and refreshes the cache entry to the same pointer.
func (e *DiskStorageEngine) persistNodeState(id uint64, n *graph.Node) error {
	rec, err := e.readNodeRaw(id)
	if err != nil {
		return err
	}
	if err := e.commitNode(id, rec[1], rec[2], n.Labels, n.Props); err != nil {
		return err
	}
	e.nodeObj[id] = n
	return nil
}

// persistRelState rewrites a relationship's payload while preserving its adjacency pointers and endpoints.
func (e *DiskStorageEngine) persistRelState(id uint64, r *graph.Relationship) error {
	rec, err := e.readRelRaw(id)
	if err != nil {
		return err
	}
	if err := e.commitRel(id, rec[1], rec[2], rec[3], rec[4], rec[5], rec[6], r.Type, r.Props); err != nil {
		return err
	}
	e.relObj[id] = r
	return nil
}

// --- Reads -----------------------------------------------------------------

func (e *DiskStorageEngine) GetNeighbors(id uint64, dir graph.Direction, typ string) []*graph.Relationship {
	var out []*graph.Relationship
	// A self-loop lives in both the node's outgoing and incoming chains; for Either we must dedupe by rel ID so it is not
	// reported twice (mirrors the reference backend). Deduping only matters in the Either case.
	var seen map[uint64]struct{}
	if dir == graph.Either {
		seen = make(map[uint64]struct{})
	}
	add := func(relID uint64) {
		if relID == nullID || relID >= e.m.relNext {
			return
		}
		if seen != nil {
			if _, dup := seen[relID]; dup {
				return
			}
			seen[relID] = struct{}{}
		}
		r, _ := e.getRelObj(relID)
		if r != nil && (typ == "" || r.Type == typ) {
			out = append(out, r)
		}
	}
	switch dir {
	case graph.Either:
		e.walkChain(id, firstOutIdx, add)
		e.walkChain(id, firstInIdx, add)
	case graph.Incoming:
		e.walkChain(id, firstInIdx, add)
	default:
		e.walkChain(id, firstOutIdx, add)
	}
	return out
}

// walkChain follows a node's relationship chain (outgoing or incoming by head field index) invoking emit for each rel ID.
func (e *DiskStorageEngine) walkChain(nodeID uint64, headField int, emit func(uint64)) {
	nrec, err := e.readNodeRaw(nodeID)
	if err != nil || nrec[0] != 1 {
		return
	}
	step := nextOutIdx
	if headField == firstInIdx {
		step = nextInIdx
	}
	cur := nrec[headField]
	for cur != nullID && cur < e.m.relNext {
		emit(cur)
		rcur, err := e.readRelRaw(cur)
		if err != nil {
			return
		}
		cur = rcur[step]
	}
}

// --- Node writes -----------------------------------------------------------

func (e *DiskStorageEngine) AddNode(labels []string, props graph.Properties) (uint64, error) {
	if err := validateProps(props); err != nil {
		return 0, err
	}
	id := e.m.nodeNext
	e.m.nodeNext++
	if labels == nil {
		labels = []string{}
	}
	if props == nil {
		props = graph.Properties{}
	}
	if err := e.commitNode(id, nullID, nullID, labels, props); err != nil {
		return 0, err
	}
	e.cacheNode(id, &graph.Node{ID: id, Labels: append([]string(nil), labels...), Props: cloneProps(props)})
	return id, nil
}

func (e *DiskStorageEngine) AdoptNode(id uint64, labels []string, props graph.Properties) error {
	if err := validateProps(props); err != nil {
		return err
	}
	if id >= e.m.nodeNext {
		e.m.nodeNext = id + 1
	}
	err := e.commitNode(id, nullID, nullID, labels, props)
	e.cacheNode(id, &graph.Node{ID: id, Labels: append([]string(nil), labels...), Props: cloneProps(props)})
	return err
}

func (e *DiskStorageEngine) SetNodeProp(id uint64, key string, val any) error {
	n := e.getOwnedNode(id)
	if n == nil || key == "" {
		return fmt.Errorf("diskstorage: cannot set prop on missing node or empty key")
	}
	if err := graph.ValidateValue(val); err != nil {
		return err
	}
	if n.Props == nil {
		n.Props = graph.Properties{}
	}
	n.Props[key] = val
	return e.persistNodeState(id, n)
}

func (e *DiskStorageEngine) RemoveNodeProp(id uint64, key string) {
	if n := e.getOwnedNode(id); n != nil && n.Props != nil {
		delete(n.Props, key)
		_ = e.persistNodeState(id, n)
	}
}

func (e *DiskStorageEngine) ReplaceNodeProps(id uint64, props graph.Properties) error {
	n := e.getOwnedNode(id)
	if n == nil {
		return fmt.Errorf("diskstorage: cannot replace props on missing node")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if props == nil {
		n.Props = graph.Properties{}
	} else {
		n.Props = cloneProps(props)
	}
	return e.persistNodeState(id, n)
}

func (e *DiskStorageEngine) AddNodeLabel(id uint64, label string) {
	n := e.getOwnedNode(id)
	if n == nil || label == "" {
		return
	}
	for _, l := range n.Labels {
		if l == label {
			return
		}
	}
	n.Labels = append(n.Labels, label)
	_ = e.persistNodeState(id, n)
}

func (e *DiskStorageEngine) RemoveNodeLabel(id uint64, label string) {
	n := e.getOwnedNode(id)
	if n == nil || label == "" {
		return
	}
	out := make([]string, 0, len(n.Labels))
	for _, l := range n.Labels {
		if l != label {
			out = append(out, l)
		}
	}
	n.Labels = out
	_ = e.persistNodeState(id, n)
}

// --- Relationship writes ---------------------------------------------------

func (e *DiskStorageEngine) AddRel(typ string, start, end uint64, props graph.Properties) (uint64, error) {
	if err := validateProps(props); err != nil {
		return 0, err
	}
	id := e.m.relNext
	e.m.relNext++
	if props == nil {
		props = graph.Properties{}
	}
	srec, _ := e.readNodeRaw(start)
	erec, _ := e.readNodeRaw(end)
	rec := [9]uint64{1, start, end, srec[1], nullID, erec[2], nullID, 0, 0}
	if srec[1] != nullID {
		_ = setRelField(e, srec[1], prevOutIdx, id)
	}
	if erec[2] != nullID {
		_ = setRelField(e, erec[2], prevInIdx, id)
	}
	blob, err := encRelPayload(typ, props)
	if err != nil {
		return 0, err
	}
	off, length, err := e.allocPayload(blob)
	if err != nil {
		return 0, err
	}
	rec[7], rec[8] = off, length
	if err := e.writeRelRaw(id, rec); err != nil {
		return 0, err
	}
	if err := linkNodeHeads(e, start, end, id); err != nil {
		return 0, err
	}
	e.invalidateDerivedIndexes()
	e.cacheRel(id, &graph.Relationship{ID: id, Type: typ, Start: start, End: end, Props: cloneProps(props)})
	return id, nil
}

func (e *DiskStorageEngine) AdoptRel(id uint64, typ string, start, end uint64, props graph.Properties) error {
	if err := validateProps(props); err != nil {
		return err
	}
	if id >= e.m.relNext {
		e.m.relNext = id + 1
	}
	srec, _ := e.readNodeRaw(start)
	erec, _ := e.readNodeRaw(end)
	rec := [9]uint64{1, start, end, srec[1], nullID, erec[2], nullID, 0, 0}
	if srec[1] != nullID {
		_ = setRelField(e, srec[1], prevOutIdx, id)
	}
	if erec[2] != nullID {
		_ = setRelField(e, erec[2], prevInIdx, id)
	}
	blob, err := encRelPayload(typ, props)
	if err != nil {
		return err
	}
	off, length, err := e.allocPayload(blob)
	if err != nil {
		return err
	}
	rec[7], rec[8] = off, length
	if werr := e.writeRelRaw(id, rec); werr != nil {
		return werr
	}
	if err := linkNodeHeads(e, start, end, id); err != nil {
		return err
	}
	e.invalidateDerivedIndexes()
	e.cacheRel(id, &graph.Relationship{ID: id, Type: typ, Start: start, End: end, Props: cloneProps(props)})
	return nil
}

func (e *DiskStorageEngine) SetRelProp(id uint64, key string, val any) error {
	r := e.getOwnedRel(id)
	if r == nil || key == "" {
		return fmt.Errorf("diskstorage: cannot set prop on missing rel or empty key")
	}
	if err := graph.ValidateValue(val); err != nil {
		return err
	}
	if r.Props == nil {
		r.Props = graph.Properties{}
	}
	r.Props[key] = val
	return e.persistRelState(id, r)
}

func (e *DiskStorageEngine) RemoveRelProp(id uint64, key string) {
	if r := e.getOwnedRel(id); r != nil && r.Props != nil {
		delete(r.Props, key)
		_ = e.persistRelState(id, r)
	}
}

func (e *DiskStorageEngine) ReplaceRelProps(id uint64, props graph.Properties) error {
	r := e.getOwnedRel(id)
	if r == nil {
		return fmt.Errorf("diskstorage: cannot replace props on missing rel")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if props == nil {
		r.Props = graph.Properties{}
	} else {
		r.Props = cloneProps(props)
	}
	return e.persistRelState(id, r)
}

// --- Deletes ---------------------------------------------------------------

func (e *DiskStorageEngine) DeleteRel(id uint64) {
	rec, err := e.readRelRaw(id)
	if err != nil || rec[0] != 1 {
		return
	}
	e.spliceOut(rec[1], id) // remove from start's outgoing chain
	e.spliceIn(rec[2], id)  // remove from end's incoming chain
	rec = [9]uint64{0, nullID, nullID, nullID, nullID, nullID, nullID, rec[7], rec[8]}
	_ = e.writeRelRaw(id, rec)
	if r := e.relObj[id]; r != nil {
		r.Deleted = true
	}
	e.invalidateDerivedIndexes()
}

func (e *DiskStorageEngine) DeleteNode(id uint64, detach bool) error {
	nrec, err := e.readNodeRaw(id)
	if err != nil || nrec[0] != 1 {
		return fmt.Errorf("diskstorage: cannot delete missing node %d", id)
	}
	outRels, inRels := e.collectChains(id)
	if !detach && (len(outRels)+len(inRels)) > 0 {
		return fmt.Errorf("diskstorage: node %d still has relationships; pass detach=true to remove them", id)
	}
	for _, relID := range outRels {
		e.DeleteRel(relID)
	}
	for _, relID := range inRels {
		e.DeleteRel(relID)
	}
	nrec = [9]uint64{0, nullID, nullID, nullID, nrec[3], nrec[4]}
	_ = e.writeNodeRaw(id, nrec)
	e.invalidateDerivedIndexes()
	if n := e.nodeObj[id]; n != nil {
		n.Deleted = true
	}
	if _, ok := e.vectors[id]; ok { // cascade: dropping a node also drops its vector entity
		delete(e.vectors, id)
		e.ann.invalidate()
	}
	return nil
}

// collectChains returns the outgoing and incoming relationship IDs of a node.
func (e *DiskStorageEngine) collectChains(id uint64) (out, in []uint64) {
	var o, i []uint64
	e.walkChain(id, firstOutIdx, func(r uint64) { o = append(o, r) })
	e.walkChain(id, firstInIdx, func(r uint64) { i = append(i, r) })
	return o, i
}

// spliceOut removes relID from node's outgoing chain.
func (e *DiskStorageEngine) spliceOut(nodeID, relID uint64) {
	e.spliceChain(nodeID, firstOutIdx, nextOutIdx, prevOutIdx, relID)
}

// spliceIn removes relID from node's incoming chain.
func (e *DiskStorageEngine) spliceIn(nodeID, relID uint64) {
	e.spliceChain(nodeID, firstInIdx, nextInIdx, prevInIdx, relID)
}

// spliceChain unlinks relID from a node's singly-linked-with-backpointers chain identified by its head/next/prev field
// indexes, persisting the affected node and relationship records.
func (e *DiskStorageEngine) spliceChain(nodeID uint64, headIdx, nextIdx, prevIdx int, relID uint64) {
	nrec, err := e.readNodeRaw(nodeID)
	if err != nil || nrec[0] != 1 {
		return
	}
	if nrec[headIdx] == relID {
		nxt := readRelField(e, relID, nextIdx)
		_ = setNodeField(e, nodeID, headIdx, nxt)
		if nxt != nullID && nxt < e.m.relNext {
			_ = setRelField(e, nxt, prevIdx, nullID)
		}
		return
	}
	cur := nrec[headIdx]
	for cur != nullID && cur < e.m.relNext {
		rcur, err := e.readRelRaw(cur)
		if err != nil || rcur[nextIdx] != relID {
			cur = rcur[nextIdx]
			continue
		}
		nxt := readRelField(e, relID, nextIdx)
		_ = setRelField(e, cur, nextIdx, nxt)
		if nxt != nullID && nxt < e.m.relNext {
			_ = setRelField(e, nxt, prevIdx, cur)
		}
		return
	}
}

// --- Clone -----------------------------------------------------------------

func (e *DiskStorageEngine) cloneBase() *DiskStorageEngine {
	return &DiskStorageEngine{
		nodesPM:       NewPageMemory(0), // independent in-memory copies; never touch disk, so no temp files leak per query
		relsPM:        NewPageMemory(0),
		propsPM:       NewPageMemory(0),
		objCacheLimit: e.objCacheLimit,
		nodeObj:       map[uint64]*graph.Node{},
		relObj:        map[uint64]*graph.Relationship{},
		nodeLRU:       list.New(),
		relLRU:        list.New(),
	}
}

// copyNodeRecord copies a node record and its payload blob into dest, re-allocating the overflow so offsets stay valid in
// the destination's own props store.
func (e *DiskStorageEngine) copyNodeRecord(dest *DiskStorageEngine, id uint64) error {
	rec, err := e.readNodeRaw(id)
	if err != nil {
		return fmt.Errorf("diskstorage: copy node %d: read record: %w", id, err)
	}
	if rec[3+1] > 0 { // payloadLen is node index 4 (payloadOff=3, payloadLen=4)
		blob, rerr := e.propsPM.ReadBytes(int(rec[3]), int(rec[4]))
		if rerr != nil {
			return fmt.Errorf("diskstorage: copy node %d: read payload: %w", id, rerr)
		}
		noff, nlen, aerr := dest.allocPayload(blob)
		if aerr != nil {
			return fmt.Errorf("diskstorage: copy node %d: allocate payload: %w", id, aerr)
		}
		rec[3], rec[4] = noff, nlen
	}
	if err := dest.writeNodeRaw(id, rec); err != nil {
		return fmt.Errorf("diskstorage: copy node %d: write record: %w", id, err)
	}
	return nil
}

// copyRelRecord copies a relationship record and its payload blob into dest.
func (e *DiskStorageEngine) copyRelRecord(dest *DiskStorageEngine, id uint64) error {
	rec, err := e.readRelRaw(id)
	if err != nil {
		return fmt.Errorf("diskstorage: copy relationship %d: read record: %w", id, err)
	}
	if rec[relPayloadLen] > 0 {
		blob, rerr := e.propsPM.ReadBytes(int(rec[relPayloadOff]), int(rec[relPayloadLen]))
		if rerr != nil {
			return fmt.Errorf("diskstorage: copy relationship %d: read payload: %w", id, rerr)
		}
		noff, nlen, aerr := dest.allocPayload(blob)
		if aerr != nil {
			return fmt.Errorf("diskstorage: copy relationship %d: allocate payload: %w", id, aerr)
		}
		rec[7], rec[8] = noff, nlen
	}
	if err := dest.writeRelRaw(id, rec); err != nil {
		return fmt.Errorf("diskstorage: copy relationship %d: write record: %w", id, err)
	}
	return nil
}

// Clone returns an independent deep copy of the current state backed by in-memory pages. Reads and writes on the clone are
// invisible to this engine until something copies them back (see diskTxn.Commit).
func (e *DiskStorageEngine) Clone() graph.StorageEngine {
	c := e.cloneBase()
	c.m.nodeNext = e.m.nodeNext
	c.m.relNext = e.m.relNext
	for _, id := range e.AllNodeIDs() {
		if err := e.copyNodeRecord(c, id); err != nil {
			c.copyErr = err
			return c
		}
	}
	for _, id := range e.AllRelIDs() {
		if err := e.copyRelRecord(c, id); err != nil {
			c.copyErr = err
			return c
		}
	}
	return c
}

// --- Transaction -----------------------------------------------------------

func (e *DiskStorageEngine) Begin() graph.StorageTxn { return newDiskTxn(e) }

// adoptFrom replaces this engine's records and metadata with those of other, used to publish a committed transaction. The two
// engines share the same on-disk layout, so publishing copies every record and payload then swaps the allocation cursors.
func (e *DiskStorageEngine) adoptFrom(other *DiskStorageEngine) error {
	if other.copyErr != nil {
		return other.copyErr
	}
	e.invalidateDerivedIndexes()
	e.m = other.m
	for _, id := range other.AllNodeIDs() {
		if err := other.copyNodeRecord(e, id); err != nil {
			return err
		}
	}
	for _, id := range other.AllRelIDs() {
		if err := other.copyRelRecord(e, id); err != nil {
			return err
		}
	}
	return nil
}

// diskTxn is a write transaction over a DiskStorageEngine. All reads and writes go to an independent in-memory working copy
// taken at Begin, so the underlying engine (and any concurrent readers) are unaffected until Commit publishes it. This matches
// the reference backend's atomicity contract; WAL-backed crash durability for the txn arrives in the persistence phase.
type diskTxn struct {
	owner *DiskStorageEngine
	work  *DiskStorageEngine // independent working copy
}

func newDiskTxn(e *DiskStorageEngine) graph.StorageTxn {
	return &diskTxn{owner: e, work: e.Clone().(*DiskStorageEngine)}
}

func (t *diskTxn) GetNode(id uint64) *graph.Node        { return t.work.GetNode(id) }
func (t *diskTxn) GetRel(id uint64) *graph.Relationship { return t.work.GetRel(id) }

func (t *diskTxn) AddNode(labels []string, props graph.Properties) (uint64, error) {
	return t.work.AddNode(labels, props)
}
func (t *diskTxn) AdoptNode(id uint64, labels []string, props graph.Properties) error {
	return t.work.AdoptNode(id, labels, props)
}
func (t *diskTxn) AddRel(typ string, start, end uint64, props graph.Properties) (uint64, error) {
	return t.work.AddRel(typ, start, end, props)
}
func (t *diskTxn) AdoptRel(id uint64, typ string, start, end uint64, props graph.Properties) error {
	return t.work.AdoptRel(id, typ, start, end, props)
}

func (t *diskTxn) SetNodeProp(id uint64, key string, val any) error {
	return t.work.SetNodeProp(id, key, val)
}
func (t *diskTxn) RemoveNodeProp(id uint64, key string) { t.work.RemoveNodeProp(id, key) }
func (t *diskTxn) ReplaceNodeProps(id uint64, props graph.Properties) error {
	return t.work.ReplaceNodeProps(id, props)
}
func (t *diskTxn) AddNodeLabel(id uint64, label string)    { t.work.AddNodeLabel(id, label) }
func (t *diskTxn) RemoveNodeLabel(id uint64, label string) { t.work.RemoveNodeLabel(id, label) }
func (t *diskTxn) SetRelProp(id uint64, key string, val any) error {
	return t.work.SetRelProp(id, key, val)
}
func (t *diskTxn) RemoveRelProp(id uint64, key string) { t.work.RemoveRelProp(id, key) }
func (t *diskTxn) ReplaceRelProps(id uint64, props graph.Properties) error {
	return t.work.ReplaceRelProps(id, props)
}

func (t *diskTxn) DeleteRel(id uint64)                     { t.work.DeleteRel(id) }
func (t *diskTxn) DeleteNode(id uint64, detach bool) error { return t.work.DeleteNode(id, detach) }

// Commit publishes the working copy onto the owning engine.
func (t *diskTxn) Commit() error {
	if err := t.owner.adoptFrom(t.work); err != nil {
		return err
	}
	return t.owner.Flush()
}

// Rollback discards the working copy; the owner is unchanged.
func (t *diskTxn) Rollback() {}

// linkNodeHeads inserts rel id as the new head of start's outgoing chain and end's incoming chain, persisting the affected
// node records. A self-loop (start == end) merges both head updates into a single write so neither clobbers the other.
func linkNodeHeads(e *DiskStorageEngine, start, end, id uint64) error {
	srec, _ := e.readNodeRaw(start)
	if start == end {
		srec[1], srec[2] = id, id
		return e.writeNodeRaw(start, srec)
	}
	erec, _ := e.readNodeRaw(end)
	srec[1] = id
	if err := e.writeNodeRaw(start, srec); err != nil {
		return err
	}
	erec[2] = id
	return e.writeNodeRaw(end, erec)
}
