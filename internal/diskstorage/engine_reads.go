package diskstorage

import (
	"fmt"
	"reflect"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// nodeExists reports whether a valid node record is present at id.
func (e *DiskStorageEngine) nodeExists(id uint64) bool {
	rec, err := e.readNodeRaw(id)
	if err != nil {
		return false
	}
	return rec[0] == 1
}

func (e *DiskStorageEngine) relExists(id uint64) bool {
	rec, err := e.readRelRaw(id)
	if err != nil {
		return false
	}
	return rec[0] == 1
}

// getNodeObj returns the *graph.Node for id, preserving object identity across calls within this engine's working set so
// that a delete-then-access sequence raises a deleted-entity error. Returns (nil, nil) when no valid node exists at id.
func (e *DiskStorageEngine) getNodeObj(id uint64) (*graph.Node, error) {
	if !e.nodeExists(id) { // on-disk validity wins over the cache so deletes are immediately visible to fresh lookups
		delete(e.nodeObj, id)
		return nil, nil
	}
	if n, ok := e.nodeObj[id]; ok {
		return n, nil
	}
	rec, err := e.readNodeRaw(id)
	if err != nil {
		return nil, err
	}
	labels, props, err := e.nodePayloadAt(rec[3], rec[4])
	if err != nil {
		return nil, fmt.Errorf("diskstorage: node %d payload: %w", id, err)
	}
	n := &graph.Node{ID: id, Labels: labels, Props: props}
	e.cacheNode(id, n)
	return n, nil
}

func (e *DiskStorageEngine) getRelObj(id uint64) (*graph.Relationship, error) {
	if !e.relExists(id) { // on-disk validity wins over the cache so deletes are immediately visible to fresh lookups
		delete(e.relObj, id)
		return nil, nil
	}
	if r, ok := e.relObj[id]; ok {
		return r, nil
	}
	rec, err := e.readRelRaw(id)
	if err != nil {
		return nil, err
	}
	typ, props, err := e.relPayloadAt(rec[7], rec[8])
	if err != nil {
		return nil, fmt.Errorf("diskstorage: rel %d payload: %w", id, err)
	}
	r := &graph.Relationship{ID: id, Type: typ, Start: rec[1], End: rec[2], Props: props}
	e.cacheRel(id, r)
	return r, nil
}

// cacheNode stores an object in the identity cache, evicting oldest entries beyond objCacheLimit to bound RAM. Evicted
// objects stay alive (with their flags intact) as long as a query still references them, so delete semantics are preserved.
func (e *DiskStorageEngine) cacheNode(id uint64, n *graph.Node) {
	if len(e.nodeObj) >= e.objCacheLimit {
		e.evictOldestNode()
	}
	// Re-insert to mark most-recently-used: drop then add so order reflects LRU.
	e.nodeObj[id] = n
	e.nodeLRU.PushBack(id)
	for e.nodeLRU.Len() > e.objCacheLimit {
		e.nodeLRU.Remove(e.nodeLRU.Front())
	}
}

func (e *DiskStorageEngine) evictOldestNode() {
	for len(e.nodeObj) >= e.objCacheLimit && e.nodeLRU.Len() > 0 {
		front := e.nodeLRU.Front()
		old := front.Value.(uint64)
		e.nodeLRU.Remove(front)
		if _, ok := e.nodeObj[old]; ok {
			delete(e.nodeObj, old)
		}
	}
}

func (e *DiskStorageEngine) cacheRel(id uint64, r *graph.Relationship) {
	if len(e.relObj) >= e.objCacheLimit {
		for len(e.relObj) >= e.objCacheLimit && e.relLRU.Len() > 0 {
			front := e.relLRU.Front()
			e.relLRU.Remove(front)
			delete(e.relObj, front.Value.(uint64))
		}
	}
	e.relObj[id] = r
	e.relLRU.PushBack(id)
	for e.relLRU.Len() > e.objCacheLimit {
		e.relLRU.Remove(e.relLRU.Front())
	}
}

// --- StorageEngine reads -------------------------------------------------

func (e *DiskStorageEngine) GetNode(id uint64) *graph.Node        { n, _ := e.getNodeObj(id); return n }
func (e *DiskStorageEngine) GetRel(id uint64) *graph.Relationship { r, _ := e.getRelObj(id); return r }

func (e *DiskStorageEngine) NodeCount() int     { return len(e.nodeIDs()) }
func (e *DiskStorageEngine) RelCount() int      { return len(e.relIDs()) }
func (e *DiskStorageEngine) NextNodeID() uint64 { return e.m.nodeNext }
func (e *DiskStorageEngine) NextRelID() uint64  { return e.m.relNext }

// nodeIDs returns every valid node ID in ascending order by scanning the record file sequentially.
func (e *DiskStorageEngine) nodeIDs() []uint64 {
	n := int(e.m.nodeNext) // IDs are dense from 0; NextNodeID is an upper bound on the highest allocated id+1
	out := make([]uint64, 0, n)
	for id := range n {
		if e.nodeExists(uint64(id)) {
			out = append(out, uint64(id))
		}
	}
	return out
}

func (e *DiskStorageEngine) relIDs() []uint64 {
	n := int(e.m.relNext)
	out := make([]uint64, 0, n)
	for id := range n {
		if e.relExists(uint64(id)) {
			out = append(out, uint64(id))
		}
	}
	return out
}

func (e *DiskStorageEngine) AllNodeIDs() []uint64 { return e.nodeIDs() } // already ascending
func (e *DiskStorageEngine) AllRelIDs() []uint64  { return e.relIDs() }

// Nodes returns all nodes in unspecified order.
func (e *DiskStorageEngine) Nodes() []*graph.Node {
	ids := e.nodeIDs()
	out := make([]*graph.Node, 0, len(ids))
	for _, id := range ids {
		if n, _ := e.getNodeObj(id); n != nil {
			out = append(out, n)
		}
	}
	return out
}

func (e *DiskStorageEngine) Rels() []*graph.Relationship {
	ids := e.relIDs()
	out := make([]*graph.Relationship, 0, len(ids))
	for _, id := range ids {
		if r, _ := e.getRelObj(id); r != nil {
			out = append(out, r)
		}
	}
	return out
}

// ScanNodesByLabel streams the node record file sequentially and returns IDs of nodes carrying label. Sequential access is
// deliberately preferred over an index here (per the design's read-efficiency goal); RAM stays bounded by the page cache.
func (e *DiskStorageEngine) ScanNodesByLabel(label string) []uint64 {
	var out []uint64
	for _, id := range e.nodeIDs() {
		if n, _ := e.getNodeObj(id); n != nil && containsString(n.Labels, label) {
			out = append(out, id)
		}
	}
	return out
}

// ScanRelsByType streams the relationship record file sequentially and returns IDs of relationships of type typ.
func (e *DiskStorageEngine) ScanRelsByType(typ string) []uint64 {
	var out []uint64
	for _, id := range e.relIDs() {
		if r, _ := e.getRelObj(id); r != nil && r.Type == typ {
			out = append(out, id)
		}
	}
	return out
}

// Labels returns the distinct labels across all nodes, sorted.
func (e *DiskStorageEngine) Labels() []string {
	set := map[string]struct{}{}
	for _, n := range e.Nodes() {
		for _, l := range n.Labels {
			set[l] = struct{}{}
		}
	}
	return setKeys(set)
}

// Types returns the distinct relationship types, sorted.
func (e *DiskStorageEngine) Types() []string {
	set := map[string]struct{}{}
	for _, r := range e.Rels() {
		set[r.Type] = struct{}{}
	}
	return setKeys(set)
}

// BuildIndex is a no-op for the disk engine: scans stream records on demand, so there is nothing to pre-build. It exists to
// satisfy the interface and to give callers a hook that remains cheap and side-effect free.
func (e *DiskStorageEngine) BuildIndex() {}

// NodeCountByLabel counts nodes carrying label by streaming scan.
func (e *DiskStorageEngine) NodeCountByLabel(label string) int { return len(e.ScanNodesByLabel(label)) }

// PropPointCount counts nodes carrying label with Props[key] == value by streaming scan and comparing decoded values.
func (e *DiskStorageEngine) PropPointCount(label, key string, value any) int {
	n := 0
	for _, id := range e.ScanNodesByLabel(label) {
		if node, _ := e.getNodeObj(id); node != nil && propsEqual(node.Props[key], value) {
			n++
		}
	}
	return n
}

// NodeIDsByLabelProp returns IDs of nodes carrying label with Props[key] == value (a candidate set for point lookups).
func (e *DiskStorageEngine) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	var out []uint64
	for _, id := range e.ScanNodesByLabel(label) {
		if node, _ := e.getNodeObj(id); node != nil && propsEqual(node.Props[key], value) {
			out = append(out, id)
		}
	}
	return out
}

func (e *DiskStorageEngine) RelIDsByTypeProp(typ, key string, value any) []uint64 {
	var matches []uint64
	for _, id := range e.ScanRelsByType(typ) {
		rel := e.GetRel(id)
		if rel == nil {
			continue
		}
		if actual, ok := rel.Props[key]; ok && propsEqual(actual, value) {
			matches = append(matches, id)
		}
	}
	return matches
}

func containsString(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func setKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// propsEqual compares two decoded property values for equality. Lists compare element-wise; everything else uses ==. The
// disk engine stores values as their codec-decoded form (Temporal becomes its canonical string), so this mirrors how the
// in-memory backend compares them after a WAL round-trip.
func propsEqual(a, b any) bool {
	if la, ok := a.([]any); ok {
		lb, ok2 := b.([]any)
		if !ok2 || len(la) != len(lb) {
			return false
		}
		for i := range la {
			if !propsEqual(la[i], lb[i]) {
				return false
			}
		}
		return true
	}
	if comparison, comparable := graph.CompareIndexValues(a, b); comparable {
		return comparison == 0
	}
	return reflect.DeepEqual(a, b)
}
