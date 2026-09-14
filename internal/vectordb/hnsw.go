package vectordb

import (
	"container/heap"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// hnswMagic identifies the HNSW topology file. Vectors themselves are NOT stored here; they are resolved from the SegmentStore
// that built the index, so the segment file stays the single source of vector truth on disk and this is a derived, rebuildable
// artifact (topology only).
var hnswMagic = [8]byte{'H', 'N', 'S', 'W', '1', 0, 0, 0}

// Config tunes an HNSW index. Zero fields fall back to documented defaults that give good recall with modest memory for
// embedding-scale data (M=16, efConstruction=100, cosine), matching the
// default used by Neo4j's current vector index profile.
type Config struct {
	M              int    // max neighbors per node on layers >= 1; layer 0 uses 2*M. Default 16.
	EfConstruction int    // candidate-list width during insert. Default 100.
	Metric         Metric // distance function; must match the `<->` operator used against this index. Default Cosine.
}

func (c Config) withDefaults() Config {
	if c.M <= 0 {
		c.M = 16
	}
	if c.EfConstruction <= 0 {
		c.EfConstruction = 100
	}
	return c
}

// Result is one hit from an ANN search: the entity (node) ID and its distance to the query under the index metric. Lower
// Distance ranks first.
type Result struct {
	ID       uint64
	Distance float64
}

// Index is a persistent hierarchical navigable small world graph over vectors that live in a SegmentStore. Search is sub-linear:
// it descends the layered graph from the entry point to a bounded candidate window instead of scanning every vector. Deletions
// are lazy (tombstones) so Remove is O(1); Rebuild compacts them and re-links the graph.
type Index struct {
	mu sync.RWMutex

	cfg   Config
	store *SegmentStore // source of vectors by entity ID (never nil after New/LoadFile)

	ml       float64 // level multiplier: 1/ln(M)
	entry    uint64  // topmost node; 0 when empty
	maxLevel int     // highest layer index in use (-1 when empty)
	count    int     // number of live (non-tombstoned) vectors

	levels    map[uint64]int        // entity ID -> number of layers it occupies (>=1)
	neighbors map[uint64][][]uint64 // entity ID -> per-layer neighbor lists
	tombstone map[uint64]struct{}   // lazily-removed entities

	rng *rand.Rand // deterministic seeded generator for reproducible level assignment across runs
}

// NewIndex constructs an empty HNSW index that resolves vectors through store. The metric comes from cfg (or its default).
func NewIndex(cfg Config, store *SegmentStore) *Index {
	cfg = cfg.withDefaults()
	return &Index{
		cfg:       cfg,
		store:     store,
		ml:        1 / math.Log(float64(cfg.M)),
		maxLevel:  -1,
		levels:    make(map[uint64]int),
		neighbors: make(map[uint64][][]uint64),
		tombstone: make(map[uint64]struct{}),
		rng:       rand.New(rand.NewPCG(0x9e37_79b9, 0)), // fixed seed → reproducible graphs for tests/benchmarks
	}
}

// Count returns the number of live vectors indexed.
func (ix *Index) Count() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.count
}

// Metric reports the distance function this index ranks by.
func (ix *Index) Metric() Metric {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.cfg.Metric
}

// Add inserts entity id's vector into the index, resolving its value from the store. If id was tombstoned it is revived; if
// already present live it is replaced in place at its existing level. The caller must have already stored the vector via Put.
func (ix *Index) Add(id uint64, v []float32) {
	if len(v) == 0 {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()

	nid := id + 1 // internal node space is offset by one so the absent sentinel (0) can never equal a real entity
	hadLevel, _ := ix.levels[nid]
	_, wasDead := ix.tombstone[nid]
	delete(ix.tombstone, nid)
	lv := hadLevel
	if lv <= 0 {
		lv = ix.randomLevel() + 1 // number of layers (>=1); layer indices are [0, lv-1]
	} else if !wasDead {
		ix.count-- // replacing a live node: net change to the live count is zero
	}

	nbrs := make([][]uint64, lv)
	for l := 0; l < lv; l++ {
		cands := ix.searchLayerLocked(ix.entryIDs(), v, l, ix.cfg.EfConstruction)
		nbrs[l] = ix.selectNeighbors(v, filterByLevel(cands, ix.levels, l), ix.maxM(l))
	}
	ix.levels[nid] = lv
	ix.neighbors[nid] = nbrs

	for l := 0; l < lv; l++ {
		for _, nb := range nbrs[l] {
			nbNbrs := ix.ensureNeighbors(nb, ix.levels[nb])
			if !containsID(nbNbrs[l], nid) {
				nbNbrs[l] = append(nbNbrs[l], nid)
				if len(nbNbrs[l]) > ix.maxM(l) {
					ix.neighbors[nb][l] = ix.pruneLocked(ix.storeVecLocked(nb), nbNbrs[l], ix.maxM(l))
				}
			}
		}
	}

	ix.count++
	if lv-1 > ix.maxLevel {
		ix.entry = nid
		ix.maxLevel = lv - 1
	}
}

// Remove tombstones entity id so subsequent searches skip it. It is O(1) and does not rewire the graph (lazy deletion); call
// Rebuild to compact if many entries are removed over time. Returns true if a live entry was removed.
func (ix *Index) Remove(id uint64) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	nid := id + 1 // internal node space is offset by one so the absent sentinel (0) can never equal a real entity
	if _, dead := ix.tombstone[nid]; dead {
		return false
	}
	if _, ok := ix.levels[nid]; !ok {
		return false
	}
	ix.count--
	ix.tombstone[nid] = struct{}{}
	ix.store.Remove(id) // keep the segment store consistent so a later Rebuild excludes this entity (store is keyed by external id)
	return true
}

// Search returns the k closest live entities to query, best-first by distance. ef is the candidate-list width during search; if
// non-positive it defaults to max(k*2, 16). Results are sorted ascending by Distance and at most k are returned even when fewer
// vectors exist or tombstones shrink the live set.
func (ix *Index) Search(query []float32, k int, ef int) []Result {
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	if k <= 0 || ix.count == 0 || len(query) == 0 || ix.entry == 0 {
		return nil
	}
	if ef <= 0 {
		ef = k * 2
		if ef < 16 {
			ef = 16
		}
	}

	cands := ix.searchLayerLocked(ix.entryIDs(), query, 0, ef) // descend from the top; do the bounded expansion on layer 0 where every node lives
	out := make([]Result, 0, k)
	for _, cd := range cands {
		if len(out) == k {
			break
		}
		if _, dead := ix.tombstone[cd.id]; dead {
			continue
		}
		out = append(out, Result{ID: cd.id - 1, Distance: cd.d}) // map the internal node id back to its external entity id
	}
	return out
}

// Rebuild discards the current graph (including tombstones) and reconstructs it from every live vector in the store. It is cheap
// enough to run after bulk loads or heavy deletion; iteration order comes from the segment store snapshot (ascending entity ID),
// so the rebuilt topology is deterministic for a given store.
func (ix *Index) Rebuild() {
	snap := ix.store.All() // capture under the store's lock, then build without holding it across the index mutation

	ix.mu.Lock()
	defer ix.mu.Unlock()

	cfg := ix.cfg.withDefaults()
	ml := 1 / math.Log(float64(cfg.M))
	getVec := func(id uint64) []float32 { v, _ := snap[id-1]; return v } // id is an internal node id (external entity id + 1)

	levels := make(map[uint64]int, len(snap))
	neighbors := make(map[uint64][][]uint64, len(snap))
	entry, maxLevel := uint64(0), -1

	// Build from a deterministic pseudo-random insertion order rather than sorted or map order. Sequential-insertion HNSW quality is
	// highly order-sensitive: sorted (id-clustered) order yields a weakly-connected graph and poor recall, while random order gives the
	// well-connected topology HNSW expects. The seeded generator keeps the result reproducible for a given store (and independent of
	// Go's per-process map iteration randomness). Internal node ids are offset by one so the absent sentinel (0) can never equal a real
	// entity; `nids` is that randomised build order over internal node ids.
	extIDs := make([]uint64, 0, len(snap))
	for id := range snap {
		extIDs = append(extIDs, id)
	}
	sort.Slice(extIDs, func(i, j int) bool { return extIDs[i] < extIDs[j] })
	nids := make([]uint64, len(extIDs))
	for i, id := range extIDs {
		nids[i] = id + 1
	}
	for i := len(nids) - 1; i > 0; i-- { // Fisher–Yates with the seeded generator → stable random build order
		j := ix.rng.IntN(i + 1)
		nids[i], nids[j] = nids[j], nids[i]
	}

	// Bulk builds use the configured efConstruction as their candidate window (clamped to the store size). The search path — with its
	// per-layer bounded descent — is what carries recall, so no extra build width is needed and Rebuild stays O(n·efConstruction).
	bulkEf := cfg.EfConstruction
	if bulkEf > len(snap) {
		bulkEf = len(snap)
	}

	for _, nid := range nids {
		v := snap[nid-1]
		lv := int(math.Floor(-math.Log(posRand(ix.rng.Float64()))*ml)) + 1
		const capLevel = 32
		if lv > capLevel {
			lv = capLevel
		}
		nbrs := make([][]uint64, lv)
		for l := 0; l < lv; l++ {
			cands := searchLayerStatic(entry, maxLevel, v, l, bulkEf, func(id uint64, layer int) []uint64 { return neighborAt(neighbors, id, layer) }, getVec, cfg.Metric)
			nbrs[l] = selectNeighborsBy(v, filterByLevel(cands, levels, l), ix.maxM(l), getVec, cfg.Metric)
		}
		levels[nid] = lv
		neighbors[nid] = nbrs

		// Back-links: make each selected neighbor point back at nid on their shared layers, pruning to capacity. Without these the
		// build degenerates into an insertion-order DAG where later nodes are unreachable from the entry point.
		for l := 0; l < lv; l++ {
			for _, nb := range nbrs[l] {
				if levels[nb] <= l || containsID(neighbors[nb][l], nid) {
					continue
				}
				nbv := getVec(nb)
				list := append(neighbors[nb][l], nid)
				if len(list) > ix.maxM(l) {
					scored := make([]idDist, len(list))
					for i, x := range list {
						scored[i] = idDist{id: x, d: Distance(cfg.Metric, nbv, getVec(x))}
					}
					list = selectNeighborsBy(nbv, scored, ix.maxM(l), getVec, cfg.Metric)
				}
				neighbors[nb][l] = list
			}
		}

		if lv-1 > maxLevel {
			maxLevel = lv - 1
			entry = nid
		}
	}

	ix.cfg = cfg
	ix.ml = ml
	ix.levels = levels
	ix.neighbors = neighbors
	ix.tombstone = make(map[uint64]struct{})
	ix.entry = entry
	ix.maxLevel = maxLevel
	ix.count = len(snap)

	// Defensive guarantee every vector is reachable by search (re-attach any node still orphaned after the build). With correct
	// back-links this is a no-op; kept as a safety net for degenerate topologies. Reuses the `nids` slice built above (internal space).
	ix.repairConnectivity(getVec, nids)
}
func (ix *Index) forwardReachable() map[uint64]bool {
	reach := make(map[uint64]bool, ix.count)
	if ix.entry == 0 {
		return reach
	}
	stack := []uint64{ix.entry}
	reach[ix.entry] = true
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nbrs := ix.neighbors[cur]
		if len(nbrs) == 0 || len(nbrs[0]) == 0 {
			continue
		}
		for _, nb := range nbrs[0] {
			if !reach[nb] {
				reach[nb] = true
				stack = append(stack, nb)
			}
		}
	}
	return reach
}

// repairConnectivity guarantees every live node is reachable from the entry point (and thus queryable). It walks the graph and
// re-attaches any unreachable node to its nearest neighbor with a bidirectional layer-0 link. Cost is O(orphans·n·dim) per pass
// rather than O(n²), since only nodes outside the reachable set are examined; it loops until stable (bounded by 16 passes).
func (ix *Index) repairConnectivity(getVec func(uint64) []float32, ids []uint64) {
	for iter := 0; iter < 16; iter++ {
		reach := ix.forwardReachable()
		if len(reach) == len(ids) {
			return // everything is reachable: healthy graph
		}
		progressed := false
		for _, u := range ids {
			if reach[u] {
				continue
			}
			uv := getVec(u)
			if len(uv) == 0 {
				continue
			}
			best, bestD := uint64(0), math.Inf(1)
			for _, v := range ids {
				if v == u {
					continue
				}
				d := Distance(ix.cfg.Metric, uv, getVec(v))
				if d < bestD {
					best, bestD = v, d
				}
			}
			if best == 0 {
				continue
			}
			// Bidirectional layer-0 link so u is reachable from its nearest neighbor (and vice versa).
			ix.linkLayer0(u, best)
			ix.linkLayer0(best, u)
			progressed = true
		}
		if !progressed {
			break // no orphan can find a nearer partner; stop to avoid spinning
		}
	}
}

// linkLayer0 adds b as a layer-0 neighbor of a (and vice versa is the caller's job), pruning back to capacity if it overflows.
func (ix *Index) linkLayer0(a, b uint64) {
	lst := ix.ensureNeighbors(a, 1)
	if containsID(lst[0], b) {
		return
	}
	lst[0] = append(lst[0], b)
	if len(lst[0]) > ix.maxM(0) {
		scored := make([]idDist, len(lst[0]))
		for i, id := range lst[0] {
			scored[i] = idDist{id: id, d: Distance(ix.cfg.Metric, ix.storeVecLocked(a), ix.storeVecLocked(id))}
		}
		sortByIDDistance(scored)
		m := ix.maxM(0)
		if len(scored) < m {
			m = len(scored)
		}
		pruned := make([]uint64, m)
		for i := 0; i < m; i++ {
			pruned[i] = scored[i].id
		}
		ix.neighbors[a][0] = pruned
	}
}

// --------------------------------------------------------------------------- internals (caller holds ix.mu as noted)

func (ix *Index) maxM(layer int) int {
	if layer == 0 {
		return ix.cfg.M * 2
	}
	return ix.cfg.M
}

func (ix *Index) randomLevel() int {
	l := int(math.Floor(-math.Log(posRand(ix.rng.Float64())) * ix.ml))
	const capLevel = 32
	if l > capLevel {
		return capLevel
	}
	return l
}

// ensureNeighbors returns the neighbor list slice for id grown to at least layers entries, preserving existing per-layer lists.
func (ix *Index) ensureNeighbors(id uint64, layers int) [][]uint64 {
	nbrs := ix.neighbors[id]
	if len(nbrs) >= layers {
		return nbrs
	}
	fresh := make([][]uint64, layers)
	copy(fresh, nbrs)
	ix.neighbors[id] = fresh
	return fresh
}

// storeVecLocked fetches a stored vector; the caller already holds ix.mu, which supersedes concurrent mutation of this index. id is an
// internal node id (external entity id + 1); the segment store is keyed by external entity id.
func (ix *Index) storeVecLocked(id uint64) []float32 {
	v, _ := ix.store.Get(id - 1)
	return v
}

// entryIDs returns a one-element slice holding the current entry point (empty when the index is empty), used as the descent seed.
func (ix *Index) entryIDs() []uint64 {
	if ix.entry == 0 {
		return nil
	}
	return []uint64{ix.entry}
}

// selectNeighbors picks up to m neighbors from cands ranked by distance to v (closest first). This is a practical subset of the
// HNSW diversity heuristic: it keeps recall high while staying cheap.
func (ix *Index) selectNeighbors(v []float32, cands []idDist, m int) []uint64 {
	return selectNeighborsBy(v, cands, m, ix.storeVecLocked, ix.cfg.Metric)
}

// pruneLocked re-scores a raw neighbor-ID list against v and keeps the m closest, used to cap reverse-links at capacity.
func (ix *Index) pruneLocked(v []float32, ids []uint64, m int) []uint64 {
	scored := make([]idDist, len(ids))
	for i, id := range ids {
		scored[i] = idDist{id: id, d: Distance(ix.cfg.Metric, v, ix.storeVecLocked(id))}
	}
	return selectNeighborsBy(v, scored, m, ix.storeVecLocked, ix.cfg.Metric)
}

// searchLayerLocked descends from the top layer to `level`, greedily following the closest node, then runs a bounded best-first
// expansion at `level` with candidate width ef. It returns up to ef entities nearest-first (closest first). Callers hold ix.mu and
// filter tombstones out of the result; entryIDs seeds the descent and must be non-empty.
func (ix *Index) searchLayerLocked(entryIDs []uint64, query []float32, level int, ef int) []idDist {
	return searchLayerStatic(ix.entry, ix.maxLevel, query, level, ef, func(id uint64, layer int) []uint64 { return neighborAt(ix.neighbors, id, layer) }, ix.storeVecLocked, ix.cfg.Metric)
}

// --------------------------------------------------------------------------- pure helpers (no index state; shared by Rebuild)

func posRand(f float64) float64 {
	for f <= 0 {
		f = math.Abs(f) + 1e-9
	}
	return f
}

func neighborAt(neighbors map[uint64][][]uint64, id uint64, layer int) []uint64 {
	nbrs := neighbors[id]
	if layer < len(nbrs) {
		return nbrs[layer]
	}
	return nil
}

// searchLayerStatic is the stateless core of HNSW search. It descends from entry (the topmost node at maxLevel) down to `level`
// and returns up to ef entities nearest-first, scoring with metric and resolving vectors via vec. neighbors(id) yields id's
// adjacency list on the target layer for expansion during descent/expansion.
func searchLayerStatic(entry uint64, maxLevel int, query []float32, level int, ef int, neighbors func(id uint64, layer int) []uint64, vec func(uint64) []float32, metric Metric) []idDist {
	if entry == 0 || ef <= 0 {
		return nil
	}

	// bestFirstOnLayer runs a bounded best-first search on one layer seeded from seedID and returns up to ef nearest hits (nearest first). It is the standard HNSW expansion: keep an ef-sized window of closest seen nodes, expanding the closest unexpanded node until no closer candidate remains.
	bestFirstOnLayer := func(l int, seedID uint64) []idDist {
		candidates := &minPQ{} // min-heap by distance: closest to expand next
		results := &maxPQ{}    // max-heap by distance, bounded to ef: farthest on top for eviction
		member := make(map[uint64]struct{}, ef*2)
		push := func(id uint64, d float64) {
			if _, seen := member[id]; seen {
				return
			}
			member[id] = struct{}{}
			heap.Push(candidates, idDist{id: id, d: d})
			heap.Push(results, idDist{id: id, d: d})
			if results.Len() > ef {
				heap.Pop(results) // evict the farthest to keep the window at ef
			}
		}
		push(seedID, Distance(metric, query, vec(seedID)))
		for candidates.Len() > 0 {
			c := heap.Pop(candidates).(idDist)
			if results.Len() == ef && c.d >= results.Peek().d {
				break // everything left is farther than our best-ef window: no closer candidate remains
			}
			nbrs := neighbors(c.id, l)
			for _, nb := range nbrs {
				push(nb, Distance(metric, query, vec(nb)))
			}
		}
		out := make([]idDist, results.Len())
		for i := range out {
			out[i] = heap.Pop(results).(idDist) // pops farthest-first → reverse into nearest-first below
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	}

	// Bounded descent through each layer above the target: on every upper layer keep an ef-window (not just a single greedy node) so search lands in the right region before the final expansion. A pure single-node greedy walk can strand search in a local minimum and cap recall; per-layer candidate windows are what give HNSW its accuracy at a given M/ef.
	cur := entry
	for l := maxLevel; l > level && cur != 0; l-- {
		w := bestFirstOnLayer(l, cur)
		if len(w) == 0 {
			break
		}
		cur = w[0].id // closest on this layer becomes the entry into the next one down
	}

	return bestFirstOnLayer(level, cur)
}

// selectNeighborsBy picks up to m neighbor IDs from cands ranked by distance to v (closest first).
func selectNeighborsBy(v []float32, cands []idDist, m int, vec func(uint64) []float32, metric Metric) []uint64 {
	if len(cands) <= m {
		out := make([]uint64, len(cands))
		for i, cd := range cands {
			out[i] = cd.id
		}
		return out
	}
	sorted := append([]idDist(nil), cands...)
	sortByIDDistance(sorted)
	out := make([]uint64, m)
	for i := 0; i < m; i++ {
		out[i] = sorted[i].id
	}
	return out
}

func sortByIDDistance(in []idDist) {
	sort.Slice(in, func(i, j int) bool { return in[i].d < in[j].d })
}

// filterByLevel keeps only candidates that actually occupy layer l (i.e., have an adjacency slot there). HNSW layers are
// subgraphs of nodes with level > l, so a node may only be linked at layer l if it is present on that layer; this prevents
// dangling high-layer links to low-level nodes.
func filterByLevel(cands []idDist, levels map[uint64]int, l int) []idDist {
	out := make([]idDist, 0, len(cands))
	for _, cd := range cands {
		if levels[cd.id] > l {
			out = append(out, cd)
		}
	}
	return out
}

func containsID(list []uint64, id uint64) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

// --------------------------------------------------------------------------- priority queues (container/heap adapters)

type idDist struct {
	id uint64
	d  float64
}

// minPQ is a binary min-heap over idDist with the closest element on top.
type minPQ []idDist

func (q minPQ) Len() int           { return len(q) }
func (q minPQ) Less(i, j int) bool { return q[i].d < q[j].d }
func (q minPQ) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *minPQ) Push(x any)        { *q = append(*q, x.(idDist)) }
func (q *minPQ) Pop() any          { old := *q; n := len(old); it := old[n-1]; *q = old[:n-1]; return it }
func (q minPQ) Peek() idDist       { return q[0] }

// maxPQ is a binary max-heap over idDist with the farthest element on top.
type maxPQ []idDist

func (q maxPQ) Len() int           { return len(q) }
func (q maxPQ) Less(i, j int) bool { return q[i].d > q[j].d }
func (q maxPQ) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *maxPQ) Push(x any)        { *q = append(*q, x.(idDist)) }
func (q *maxPQ) Pop() any          { old := *q; n := len(old); it := old[n-1]; *q = old[:n-1]; return it }
func (q maxPQ) Peek() idDist       { return q[0] }

// --------------------------------------------------------------------------- persistence (topology only)

// Save writes the index topology to w: header, then per entity its level and each layer's neighbor list. Vectors are resolved
// from the segment store, not written here.
func (ix *Index) Save(w io.Writer) error {
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	var tmp [8]byte
	if _, err := w.Write(hnswMagic[:]); err != nil {
		return err
	}
	binary.LittleEndian.PutUint32(tmp[:4], uint32(ix.cfg.M))
	if _, err := w.Write(tmp[:4]); err != nil {
		return err
	}
	binary.LittleEndian.PutUint32(tmp[:4], uint32(int(ix.cfg.Metric)))
	if _, err := w.Write(tmp[:4]); err != nil {
		return err
	}
	binary.LittleEndian.PutUint64(tmp[:], uint64(len(ix.levels)))
	if _, err := w.Write(tmp[:8]); err != nil {
		return err
	}

	for id, lv := range ix.levels {
		binary.LittleEndian.PutUint64(tmp[:], id)
		if _, err := w.Write(tmp[:8]); err != nil {
			return err
		}
		binary.LittleEndian.PutUint32(tmp[:4], uint32(lv))
		if _, err := w.Write(tmp[:4]); err != nil {
			return err
		}
		for l := 0; l < lv; l++ {
			nbrs := ix.neighbors[id][l]
			binary.LittleEndian.PutUint32(tmp[:4], uint32(len(nbrs)))
			if _, err := w.Write(tmp[:4]); err != nil {
				return err
			}
			for _, nb := range nbrs {
				binary.LittleEndian.PutUint64(tmp[:], nb)
				if _, err := w.Write(tmp[:8]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Load reads an index topology from r, replacing any current contents. The store must already hold every referenced vector (load
// the segment file first); stored M/metric values override cfg on read.
func (ix *Index) Load(r io.Reader) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	var tmp [8]byte
	if _, err := io.ReadFull(r, tmp[:8]); err != nil {
		return fmt.Errorf("vectordb: short HNSW header: %w", err)
	}
	for i := range hnswMagic {
		if tmp[i] != hnswMagic[i] {
			return fmt.Errorf("vectordb: bad HNSW magic")
		}
	}
	if _, err := io.ReadFull(r, tmp[:4]); err != nil {
		return err
	}
	M := int(binary.LittleEndian.Uint32(tmp[:4]))
	if _, err := io.ReadFull(r, tmp[:4]); err != nil {
		return err
	}
	metric := Metric(binary.LittleEndian.Uint32(tmp[:4]))
	cfg := ix.cfg.withDefaults()
	cfg.M = M
	cfg.Metric = metric

	if _, err := io.ReadFull(r, tmp[:8]); err != nil {
		return err
	}
	n := binary.LittleEndian.Uint64(tmp[:])

	levels := make(map[uint64]int, n)
	neighbors := make(map[uint64][][]uint64, n)
	entry, maxLevel := uint64(0), -1
	for i := uint64(0); i < n; i++ {
		if _, err := io.ReadFull(r, tmp[:8]); err != nil {
			return fmt.Errorf("vectordb: truncated entity header: %w", err)
		}
		id := binary.LittleEndian.Uint64(tmp[:])
		if _, err := io.ReadFull(r, tmp[:4]); err != nil {
			return err
		}
		lv := int(binary.LittleEndian.Uint32(tmp[:4]))
		nbrs := make([][]uint64, lv)
		for l := 0; l < lv; l++ {
			if _, err := io.ReadFull(r, tmp[:4]); err != nil {
				return err
			}
			cnt := int(binary.LittleEndian.Uint32(tmp[:4]))
			list := make([]uint64, cnt)
			for j := 0; j < cnt; j++ {
				if _, err := io.ReadFull(r, tmp[:8]); err != nil {
					return err
				}
				list[j] = binary.LittleEndian.Uint64(tmp[:])
			}
			nbrs[l] = list
		}
		levels[id] = lv
		neighbors[id] = nbrs
		if lv-1 > maxLevel {
			maxLevel = lv - 1
			entry = id
		}
	}

	ix.cfg = cfg
	ix.ml = 1 / math.Log(float64(cfg.M))
	ix.levels = levels
	ix.neighbors = neighbors
	ix.tombstone = make(map[uint64]struct{})
	ix.entry = entry
	ix.maxLevel = maxLevel
	ix.count = int(n)
	return nil
}

// SaveFile persists the topology to path atomically (temp file + rename).
func (ix *Index) SaveFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("vectordb: mkdir for %s: %w", path, err)
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("vectordb: create %s: %w", tmp, err)
	}
	werr := ix.Save(f)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp) //nolint:errcheck
		if werr != nil {
			return werr
		}
		return cerr
	}
	if rerr := os.Rename(tmp, path); rerr != nil {
		os.Remove(tmp) //nolint:errcheck
		return fmt.Errorf("vectordb: rename to %s: %w", path, rerr)
	}
	return nil
}

// LoadFile reads topology from path if it exists (a missing file leaves the index empty). The store must already be loaded.
func (ix *Index) LoadFile(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil // nothing to load; start empty
	} else if err != nil {
		return fmt.Errorf("vectordb: stat %s: %w", path, err)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("vectordb: open %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck
	return ix.Load(f)
}
