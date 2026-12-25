package diskstorage

import (
	"reflect"
	"runtime"
	"sort"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// runScenario drives an identical write sequence through a storage engine, exercising creates, property/label mutations,
// relationship creation, and deletes. Both the in-memory reference and the disk engine must produce the same observable
// state (IDs are allocated identically because both start from zero).
func runScenario(t *testing.T, e graph.StorageEngine) {
	t.Helper()
	a, err := e.AddNode([]string{"Person"}, graph.Properties{"name": "Alice", "age": int64(30)})
	if err != nil {
		t.Fatalf("AddNode a: %v", err)
	}
	b, _ := e.AddNode([]string{"Person", "Friend"}, graph.Properties{"name": "Bob"})
	c, _ := e.AddNode([]string{"Company"}, graph.Properties{"hq": "NYC"})
	d, _ := e.AddNode(nil, nil)

	r1, _ := e.AddRel("KNOWS", a, b, graph.Properties{"since": int64(2020)})
	r2, _ := e.AddRel("WORKS_AT", a, c, nil)
	r3, _ := e.AddRel("KNOWS", b, d, graph.Properties{"weight": 1.5})

	if err := e.SetNodeProp(b, "email", "bob@x.com"); err != nil {
		t.Fatalf("SetNodeProp: %v", err)
	}
	e.RemoveNodeProp(a, "age")
	if err := e.ReplaceNodeProps(c, graph.Properties{"hq": "LA", "size": int64(3)}); err != nil {
		t.Fatalf("ReplaceNodeProps: %v", err)
	}
	e.AddNodeLabel(d, "Person")
	e.RemoveNodeLabel(b, "Friend")
	if err := e.SetRelProp(r2, "fullTime", true); err != nil {
		t.Fatalf("SetRelProp: %v", err)
	}
	e.RemoveRelProp(r1, "since")
	assertU64Slice(t, []uint64{r2}, e.RelIDsByTypeProp("WORKS_AT", "fullTime", true), "RelIDsByTypeProp after relationship mutation")
	assertU64Slice(t, nil, e.RelIDsByTypeProp("KNOWS", "since", int64(2020)), "RelIDsByTypeProp after property removal")

	// r3 is the only relationship touching d; remove it so a non-detach delete of d succeeds.
	e.DeleteRel(r3)
	if err := e.DeleteNode(d, false); err != nil {
		t.Fatalf("DeleteNode d: %v", err)
	}
}

func sortedLabels(n *graph.Node) []string {
	ls := append([]string(nil), n.Labels...)
	sort.Strings(ls)
	return ls
}
func sortedProps(p graph.Properties) interface{} {
	if p == nil {
		return "nil"
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]interface{}{}
	for _, k := range keys {
		out[k] = p[k]
	}
	return out
}

func assertSameState(t *testing.T, ref, got graph.StorageEngine) {
	t.Helper()
	if ref.NodeCount() != got.NodeCount() {
		t.Fatalf("NodeCount: want %d got %d", ref.NodeCount(), got.NodeCount())
	}
	if ref.RelCount() != got.RelCount() {
		t.Fatalf("RelCount: want %d got %d", ref.RelCount(), got.RelCount())
	}

	rn := ref.AllNodeIDs()
	gn := got.AllNodeIDs()
	sort.Slice(rn, func(i, j int) bool { return rn[i] < rn[j] })
	sort.Slice(gn, func(i, j int) bool { return gn[i] < gn[j] })
	if !reflect.DeepEqual(rn, gn) {
		t.Fatalf("AllNodeIDs: want %v got %v", rn, gn)
	}

	for _, id := range rn {
		rn1, gn1 := ref.GetNode(id), got.GetNode(id)
		if (rn1 == nil) != (gn1 == nil) {
			t.Fatalf("node %d presence mismatch: ref=%v got=%v", id, rn1, gn1)
			continue
		}
		if !reflect.DeepEqual(sortedLabels(rn1), sortedLabels(gn1)) {
			t.Fatalf("node %d labels: want %v got %v", id, rn1.Labels, gn1.Labels)
		}
		if !reflect.DeepEqual(sortedProps(rn1.Props), sortedProps(gn1.Props)) {
			t.Fatalf("node %d props: want %v got %v", id, rn1.Props, gn1.Props)
		}
	}

	rr := ref.AllRelIDs()
	gr := got.AllRelIDs()
	sort.Slice(rr, func(i, j int) bool { return rr[i] < rr[j] })
	sort.Slice(gr, func(i, j int) bool { return gr[i] < gr[j] })
	if !reflect.DeepEqual(rr, gr) {
		t.Fatalf("AllRelIDs: want %v got %v", rr, gr)
	}
	for _, id := range rr {
		r1, g1 := ref.GetRel(id), got.GetRel(id)
		if (r1 == nil) != (g1 == nil) {
			t.Fatalf("rel %d presence mismatch", id)
			continue
		}
		if r1.Type != g1.Type || r1.Start != g1.Start || r1.End != g1.End {
			t.Fatalf("rel %d: want (%s %d->%d) got (%s %d->%d)", id, r1.Type, r1.Start, r1.End, g1.Type, g1.Start, g1.End)
		}
		if !reflect.DeepEqual(sortedProps(r1.Props), sortedProps(g1.Props)) {
			t.Fatalf("rel %d props: want %v got %v", id, r1.Props, g1.Props)
		}
	}

	// Neighbors in every direction/type must agree.
	for _, id := range rn {
		for _, dir := range []graph.Direction{graph.Outgoing, graph.Incoming, graph.Either} {
			var want, have []*uint64
			for _, r := range ref.GetNeighbors(id, dir, "") {
				v := r.ID
				want = append(want, &v)
			}
			for _, r := range got.GetNeighbors(id, dir, "") {
				v := r.ID
				have = append(have, &v)
			}
			sort.Slice(want, func(i, j int) bool { return *want[i] < *want[j] })
			sort.Slice(have, func(i, j int) bool { return *have[i] < *have[j] })
			if !reflect.DeepEqual(want, have) {
				t.Fatalf("neighbors(%d,%s): want %v got %v", id, dir, deref(want), deref(have))
			}
		}
	}

	assertStrSlice(t, ref.Labels(), got.Labels(), "Labels()")
	assertStrSlice(t, ref.Types(), got.Types(), "Types()")
	for _, l := range []string{"Person", "Company", "Friend"} {
		assertU64Slice(t, ref.ScanNodesByLabel(l), got.ScanNodesByLabel(l), "ScanNodesByLabel("+l+")")
	}
	for _, ty := range []string{"KNOWS", "WORKS_AT"} {
		assertU64Slice(t, ref.ScanRelsByType(ty), got.ScanRelsByType(ty), "ScanRelsByType("+ty+")")
	}
}

func deref(p []*uint64) []uint64 {
	o := make([]uint64, len(p))
	for i, v := range p {
		o[i] = *v
	}
	return o
}

// assertStrSlice compares two string slices ignoring order.
func assertStrSlice(t *testing.T, want, have []string, what string) {
	t.Helper()
	w := append([]string(nil), want...)
	h := append([]string(nil), have...)
	sort.Strings(w)
	sort.Strings(h)
	if !reflect.DeepEqual(w, h) {
		t.Fatalf("%s: want %v got %v", what, w, h)
	}
}

// assertU64Slice compares two uint64 slices ignoring order.
func assertU64Slice(t *testing.T, want, have []uint64, what string) {
	t.Helper()
	w := append([]uint64(nil), want...)
	h := append([]uint64(nil), have...)
	sort.Slice(w, func(i, j int) bool { return w[i] < w[j] })
	sort.Slice(h, func(i, j int) bool { return h[i] < h[j] })
	if !reflect.DeepEqual(w, h) {
		t.Fatalf("%s: want %v got %v", what, w, h)
	}
}

// TestParityWithInMemory verifies the disk engine is observationally identical to the reference in-memory backend.
func TestParityWithInMemory(t *testing.T) {
	ref := graph.NewEngine()
	got, err := NewDiskStorage(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	runScenario(t, ref)
	runScenario(t, got)
	assertSameState(t, ref, got)
}

// TestRestartPersistenceWithoutWAL proves page-based persistence is self-contained: data inserted and closed in one engine
// instance survives a fresh open of the same directory with no external log to replay.
func TestRestartPersistenceWithoutWAL(t *testing.T) {
	dir := t.TempDir()
	e1, err := NewDiskStorage(dir, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	idA, _ := e1.AddNode([]string{"Person"}, graph.Properties{"name": "Alice", "age": int64(30)})
	_, _ = e1.AddRel("KNOWS", idA, idA, graph.Properties{"self": true}) // self-loop exercises both chains at once
	if err := e1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	e2, err := NewDiskStorage(dir, 0)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer e2.Close()
	n := e2.GetNode(idA)
	if n == nil {
		t.Fatal("node not recovered after restart")
	}
	if !reflect.DeepEqual(n.Props["name"], "Alice") || n.Props["age"] != int64(30) {
		t.Fatalf("props not recovered: %v", n.Props)
	}
	if e2.NodeCount() != 1 || e2.RelCount() != 1 {
		t.Fatalf("counts after restart: nodes=%d rels=%d", e2.NodeCount(), e2.RelCount())
	}
	// self-loop must appear in both outgoing and incoming.
	out := e2.GetNeighbors(idA, graph.Outgoing, "")
	in := e2.GetNeighbors(idA, graph.Incoming, "")
	if len(out) != 1 || len(in) != 1 {
		t.Fatalf("self-loop adjacency lost: out=%d in=%d", len(out), len(in))
	}
}

// TestObjectIdentityAndDelete checks that repeated GetNode calls return the same pointer (so held references stay stable) and
// that deleting marks the cached object deleted while removing it from lookups.
func TestObjectIdentityAndDelete(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	id, _ := e.AddNode(nil, graph.Properties{"k": "v"})
	n1 := e.GetNode(id)
	n2 := e.GetNode(id)
	if n1 == nil || n1 != n2 {
		t.Fatalf("expected stable object identity for node %d (n1=%p n2=%p)", id, n1, n2)
	}
	if err := e.DeleteNode(id, false); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := e.GetNode(id); got != nil {
		t.Fatalf("expected nil after delete, got %+v", got)
	}
	if !n1.Deleted {
		t.Fatal("held reference not marked deleted")
	}
}

// TestCloneIndependence ensures a clone is a full independent copy: mutating it does not affect the source.
func TestCloneIndependence(t *testing.T) {
	src, err := NewDiskStorage(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	id, _ := src.AddNode([]string{"A"}, graph.Properties{"x": int64(1)})
	clone := src.Clone().(*DiskStorageEngine)
	if clone.NodeCount() != 1 || clone.GetNode(id).Props["x"] != int64(1) {
		t.Fatal("clone did not copy state")
	}
	if err := clone.SetNodeProp(id, "y", int64(2)); err != nil {
		t.Fatalf("clone set: %v", err)
	}
	if _, ok := src.GetNode(id).Props["y"]; ok {
		t.Fatal("clone mutation leaked into source")
	}
}

// TestTxnCommitAndRollback verifies Begin/Commit publishes writes and Rollback discards them.
func TestTxnCommitAndRollback(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	tx := e.Begin()
	_, _ = tx.AddNode([]string{"T"}, graph.Properties{"a": int64(1)})
	tx.Rollback()
	if e.NodeCount() != 0 {
		t.Fatalf("rollback did not discard writes: count=%d", e.NodeCount())
	}

	tx2 := e.Begin()
	id, _ := tx2.AddNode([]string{"T"}, graph.Properties{"b": int64(2)})
	if err := tx2.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if e.NodeCount() != 1 || e.GetNode(id).Props["b"] != int64(2) {
		t.Fatal("commit did not publish writes")
	}
}

// TestTxnCommitIsDurableBeforeClose verifies that a successful transaction commit does not rely on engine shutdown
// to flush dirty pages or allocation metadata.
func TestTxnCommitIsDurableBeforeClose(t *testing.T) {
	dir := t.TempDir()
	e, err := NewDiskStorage(dir, 2)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	tx := e.Begin()
	id, err := tx.AddNode([]string{"Durable"}, graph.Properties{"v": int64(42)})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	reopened, err := NewDiskStorage(dir, 2)
	if err != nil {
		t.Fatalf("reopen before original close: %v", err)
	}
	defer reopened.Close()
	n := reopened.GetNode(id)
	if n == nil || n.Props["v"] != int64(42) {
		t.Fatalf("committed node was not durable before close: %+v", n)
	}
	_ = e.Close()
}

// TestLargeInsertScanStress inserts a sizable number of nodes/rels to exercise the page cache and scans, then checks counts.
func TestLargeInsertScanStress(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 8) // small cache (8 pages/file) forces eviction under load
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const N = 20000
	for i := 0; i < N; i++ {
		id, _ := e.AddNode([]string{"N"}, graph.Properties{"i": int64(i)})
		if i > 0 {
			_, _ = e.AddRel("E", uint64(i-1), id, nil)
		}
	}
	if e.NodeCount() != N {
		t.Fatalf("node count: want %d got %d", N, e.NodeCount())
	}
	want := N - 1
	if e.RelCount() != want {
		t.Fatalf("rel count: want %d got %d", want, e.RelCount())
	}
	// Spot-check a mid-range and the last node survived cache eviction.
	for _, probe := range []uint64{0, uint64(N / 2), uint64(N - 1)} {
		if n := e.GetNode(probe); n == nil || n.Props["i"] != int64(probe) {
			t.Fatalf("node %d wrong after eviction: %+v", probe, n)
		}
	}
}

// TestPageCacheBounded proves RAM for the page substrate is bounded by the cache limit, not by the number of records: with a
// tiny 4-page node cache and ~200k nodes (spanning ~1953 physical pages), the LRU never exceeds its limit while every record
// remains readable from disk. This is what keeps memory flat as the graph grows.
func TestPageCacheBounded(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 4) // cache only 4 node pages (~16 KB) regardless of size
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const N = 200000 // ~1953 physical pages of 40-byte records, far more than the 4 cached
	for i := 0; i < N; i++ {
		if _, err := e.AddNode([]string{"N"}, graph.Properties{"i": int64(i)}); err != nil {
			t.Fatalf("AddNode %d: %v", i, err)
		}
	}
	if lruLen := e.nodesPM.lru.Len(); lruLen > 4 {
		t.Fatalf("node page cache grew to %d pages (limit 4)", lruLen)
	}
	if got := e.NodeCount(); got != N {
		t.Fatalf("NodeCount: want %d got %d", N, got)
	}
	// Records far beyond the cached window must still round-trip correctly after eviction + re-read from disk.
	for _, probe := range []uint64{0, 12345, uint64(N - 1)} {
		n := e.GetNode(probe)
		if n == nil || n.Props["i"] != int64(probe) {
			t.Fatalf("node %d wrong after eviction: %+v", probe, n)
		}
	}
}

// BenchmarkDiskTxnCommit measures the current adopt-from-working-copy commit path. It intentionally grows a
// representative graph so changes that accidentally make the full-state copy more expensive are visible.
func BenchmarkDiskTxnCommit(b *testing.B) {
	e, err := NewDiskStorage(b.TempDir(), 32)
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	for i := 0; i < 1000; i++ {
		if _, err := e.AddNode([]string{"Seed"}, graph.Properties{"i": int64(i)}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx := e.Begin()
		if _, err := tx.AddNode([]string{"Bench"}, graph.Properties{"i": int64(i)}); err != nil {
			b.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDiskClone measures the working-copy construction separately from commit adoption.
func BenchmarkDiskClone(b *testing.B) {
	e, err := NewDiskStorage(b.TempDir(), 32)
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	for i := 0; i < 1000; i++ {
		if _, err := e.AddNode([]string{"Seed"}, graph.Properties{"i": int64(i)}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		clone := e.Clone().(*DiskStorageEngine)
		if err := clone.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// TestObjectCacheBoundedOnInsert proves the identity-cache cap is enforced on the INSERT path (not only reads), so bulk loads do
// not grow RAM without bound. It pairs with TestPageCacheBounded: together they show both in-memory structures are bounded by
// their configured limits, independent of record count. Without write-path eviction this test fails.
func TestObjectCacheBoundedOnInsert(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 4) // tiny page cache as well
	if err != nil {
		t.Fatalf("open: %v", e)
	}
	e.objCacheLimit = 1024 // shrink the identity-cache cap for a fast, decisive check
	const N = 50_000       // far more than objCacheLimit nodes and relationships
	for i := 0; i < N; i++ {
		id, _ := e.AddNode([]string{"N"}, graph.Properties{"i": int64(i)})
		if i > 0 && i%5 == 0 {
			_, _ = e.AddRel("E", uint64(i-1), id, nil)
		} // ~10k rels >> cap
	}
	if len(e.nodeObj) > e.objCacheLimit {
		t.Fatalf("node identity cache grew to %d (limit %d)", len(e.nodeObj), e.objCacheLimit)
	}
	if len(e.relObj) > e.objCacheLimit {
		t.Fatalf("rel identity cache grew to %d (limit %d)", len(e.relObj), e.objCacheLimit)
	}
	if got := e.NodeCount(); got != N {
		t.Fatalf("NodeCount: want %d got %d", N, got)
	}
	// Evicted entries must still round-trip from disk.
	if n := e.GetNode(1000); n == nil || n.Props["i"] != int64(1000) {
		t.Fatalf("node 1000 wrong after eviction: %+v", n)
	}
}

// TestMemoryFlatAsNGrows proves resident engine memory stays bounded by the cache
// configuration rather than growing linearly with graph size: building graphs of
// increasing N under fixed page/object-cache limits keeps HeapInuse within a small
// multiplier (not proportional to N). This is the profiling-level evidence for the
// "RAM flat as N grows, bounded by cache size" requirement; it complements the
// deterministic TestPageCacheBounded / TestObjectCacheBoundedOnInsert count bounds.
func TestMemoryFlatAsNGrows(t *testing.T) {
	const pageCap = 8   // pages per file manager (node/rel/prop files)
	const objCap = 4096 // decoded-object identity cache entries

	heapFor := func(n int) uint64 {
		e, err := NewDiskStorage(t.TempDir(), pageCap)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer e.Close()
		e.SetObjectCacheLimit(objCap)
		for i := 0; i < n; i++ {
			id, _ := e.AddNode([]string{"N"}, graph.Properties{"i": int64(i)})
			if i > 0 && i%5 == 0 {
				_, _ = e.AddRel("E", uint64(i-1), id, nil) // ~n/5 rels
			}
		}
		// Structural bounds must hold at every size (deterministic).
		if len(e.nodeObj) > objCap {
			t.Fatalf("node identity cache grew to %d (cap %d)", len(e.nodeObj), objCap)
		}
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapInuse
	}

	small := heapFor(50_000)    // ~1/20th of the large graph
	large := heapFor(1_000_000) // 20x more nodes than "small"

	t.Logf("HeapInuse: N=50k -> %d bytes; N=1M -> %d bytes", small, large)
	// If memory scaled linearly with N, the 20x-larger graph would use ~20x the heap.
	// A bounded cache keeps it within a small constant factor instead. Use a generous
	// margin (4x) to stay robust against GC/runtime noise while still ruling out
	// linear growth.
	if large > 4*small {
		t.Fatalf("engine memory grew ~linearly with N: HeapInuse %d bytes at N=1M vs %d at N=50k", large, small)
	}
}

func TestDiskOrderedPropertyRangePostingsTrackMutationsAndReopen(t *testing.T) {
	dir := t.TempDir()
	e, err := NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	nodes := make([]uint64, 3)
	start, err := e.AddNode([]string{"Start"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, value := range []int64{3, 1, 2} {
		nodes[i], err = e.AddNode([]string{"Person"}, graph.Properties{"age": value})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.AddRel("LINK", start, nodes[i], graph.Properties{"weight": value}); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.NodeIDsByLabelPropRange("Person", "age", "<=", int64(2)); !reflect.DeepEqual(got, []uint64{nodes[1], nodes[2]}) {
		t.Fatalf("node <= range postings = %v", got)
	}
	if got := e.RelIDsByTypePropRange("LINK", "weight", ">", int64(1)); !reflect.DeepEqual(got, []uint64{2, 0}) {
		t.Fatalf("relationship > range postings = %v", got)
	}
	if err := e.SetNodeProp(nodes[1], "age", int64(4)); err != nil {
		t.Fatal(err)
	}
	if got := e.NodeIDsByLabelPropRange("Person", "age", ">", int64(2)); !reflect.DeepEqual(got, []uint64{nodes[0], nodes[1]}) {
		t.Fatalf("node range postings after mutation = %v", got)
	}
	if err := e.SetRelProp(1, "weight", int64(5)); err != nil {
		t.Fatal(err)
	}
	if got := e.RelIDsByTypePropRange("LINK", "weight", ">=", int64(3)); !reflect.DeepEqual(got, []uint64{0, 1}) {
		t.Fatalf("relationship range postings after mutation = %v", got)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.NodeIDsByLabelPropRange("Person", "age", ">=", int64(3)); !reflect.DeepEqual(got, []uint64{nodes[0], nodes[1]}) {
		t.Fatalf("reopened node range postings = %v", got)
	}
	if got := reopened.RelIDsByTypePropRange("LINK", "weight", ">=", int64(3)); !reflect.DeepEqual(got, []uint64{0, 1}) {
		t.Fatalf("reopened relationship range postings = %v", got)
	}
}

func TestDiskTextPredicateCandidatesTrackMutationsAndReopen(t *testing.T) {
	dir := t.TempDir()
	engine, err := NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint64, 3)
	for index, title := range []string{"GraphQLite guide", "ordinary text", "Lite graph"} {
		ids[index], err = engine.AddNode([]string{"Doc"}, graph.Properties{"title": title})
		if err != nil {
			t.Fatal(err)
		}
	}
	relationshipIDs := make([]uint64, 2)
	for index, body := range []string{"GraphQLite mentions graph search", "plain text"} {
		relationshipIDs[index], err = engine.AddRel("MENTIONS", ids[index], ids[(index+1)%len(ids)], graph.Properties{"body": body})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		operator string
		bound    string
		want     []uint64
	}{
		{"STARTS WITH", "Graph", []uint64{ids[0]}},
		{"ENDS WITH", "graph", []uint64{ids[2]}},
		{"CONTAINS", "raphQ", []uint64{ids[0]}},
	} {
		if got := engine.NodeIDsByLabelPropRange("Doc", "title", test.operator, test.bound); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s candidates = %v, want %v", test.operator, got, test.want)
		}
	}
	if got := engine.NodeIDsByLabelPropText("Doc", "title", "CONTAINS", "raphQ"); !reflect.DeepEqual(got, []uint64{ids[0]}) {
		t.Fatalf("bigram intersection candidates = %v, want only %d", got, ids[0])
	}
	if got := engine.NodeIDsByLabelPropText("Doc", "title", "STARTS WITH", "Graph"); !reflect.DeepEqual(got, []uint64{ids[0]}) {
		t.Fatalf("anchored prefix candidates = %v, want only %d", got, ids[0])
	}
	if got := engine.NodeIDsByLabelPropText("Doc", "title", "ENDS WITH", "graph"); !reflect.DeepEqual(got, []uint64{ids[2]}) {
		t.Fatalf("anchored suffix candidates = %v, want only %d", got, ids[2])
	}
	if got := engine.RelIDsByTypePropText("MENTIONS", "body", "CONTAINS", "raphQ"); !reflect.DeepEqual(got, []uint64{relationshipIDs[0]}) {
		t.Fatalf("relationship bigram candidates = %v, want only %d", got, relationshipIDs[0])
	}
	if err := engine.SetNodeProp(ids[1], "title", "Graph database"); err != nil {
		t.Fatal(err)
	}
	if got := engine.NodeIDsByLabelPropText("Doc", "title", "STARTS WITH", "Graph"); !reflect.DeepEqual(got, []uint64{ids[0], ids[1]}) {
		t.Fatalf("prefix candidates after update = %v", got)
	}
	if err := engine.SetRelProp(relationshipIDs[1], "body", "GraphQLite reference"); err != nil {
		t.Fatal(err)
	}
	if got := engine.RelIDsByTypePropText("MENTIONS", "body", "STARTS WITH", "Graph"); !reflect.DeepEqual(got, relationshipIDs) {
		t.Fatalf("relationship prefix candidates after update = %v", got)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.NodeIDsByLabelPropText("Doc", "title", "CONTAINS", "database"); !reflect.DeepEqual(got, []uint64{ids[1]}) {
		t.Fatalf("reopened substring candidates = %v", got)
	}
	if got := reopened.RelIDsByTypePropText("MENTIONS", "body", "CONTAINS", "reference"); !reflect.DeepEqual(got, []uint64{relationshipIDs[1]}) {
		t.Fatalf("reopened relationship text candidates = %v", got)
	}
	entries := []rangeValueEntry{{value: "GraphQLite", id: 1}, {value: int64(7), id: 2}}
	for _, test := range []struct {
		name, operator string
		bound          any
	}{
		{name: "non-string text bound", operator: "CONTAINS", bound: int64(1)},
		{name: "unknown operator", operator: "MATCHES", bound: "Graph"},
		{name: "unsupported ordered family", operator: ">", bound: struct{}{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rangeCandidates(entries, test.operator, test.bound); len(got) != 0 {
				t.Fatalf("rangeCandidates(%s, %#v) = %v, want empty", test.operator, test.bound, got)
			}
		})
	}
	if got := rangeCandidates([]rangeValueEntry{{value: "only text", id: 1}}, ">", int64(1)); len(got) != 0 {
		t.Fatalf("ordered seek with no values in the bound family = %v", got)
	}
}

func TestTextPostingGramShapesAndIntersections(t *testing.T) {
	postings := make(textPostings)
	addTextPostings(postings, "banana", 0)
	addTextPostings(postings, "bandana", 1)
	addTextPostings(postings, "abba", 2)
	for _, test := range []struct {
		operator string
		needle   string
		want     []uint64
	}{
		{"STARTS WITH", "", []uint64{0, 1, 2}},
		{"ENDS WITH", "", []uint64{0, 1, 2}},
		{"CONTAINS", "", []uint64{0, 1, 2}},
		{"STARTS WITH", "ban", []uint64{0, 1}},
		{"ENDS WITH", "ana", []uint64{0, 1}},
		{"CONTAINS", "a", []uint64{0, 1, 2}},
		{"CONTAINS", "ana", []uint64{0, 1}},
		{"CONTAINS", "zz", nil},
		{"MATCHES", "banana", nil},
		{"MATCHES", "", nil},
	} {
		if got := textPostingCandidates(postings, test.operator, test.needle); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s %q candidates = %v, want %v", test.operator, test.needle, got, test.want)
		}
	}
	if got := intersectSortedTextPostings([]uint64{1, 3, 5}, []uint64{2, 3, 4}); !reflect.DeepEqual(got, []uint64{3}) {
		t.Fatalf("sorted posting intersection = %v", got)
	}
	if got := intersectSortedTextPostings([]uint64{1, 2}, []uint64{3, 4}); len(got) != 0 {
		t.Fatalf("disjoint posting intersection = %v", got)
	}
	selectivePostings := textPostings{"Cab": {1, 2, 3}, "Cbc": {3}}
	if got, work := textPostingCandidatesWithWork(selectivePostings, "CONTAINS", "abc"); !reflect.DeepEqual(got, []uint64{3}) || work != 6 {
		t.Fatalf("rarest-gram-first candidates/work = %v/%d, want [3]/6", got, work)
	}
	if got, work := textPostingCandidatesWithWork(textPostings{"Cab": {3}}, "CONTAINS", "abc"); len(got) != 0 || work != 2 {
		t.Fatalf("missing-gram candidates/work = %v/%d, want []/2", got, work)
	}
}
