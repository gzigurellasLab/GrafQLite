package graph

// StorageEngine abstracts all read/write operations over node and relationship data, so the property-graph model can be
// backed by different storage implementations (in-memory today; a fixed-size-record disk layout later) without touching
// the Cypher executor. It mirrors a database handle: elements are addressed by offset/ID, scans enumerate by label/type,
// and Begin() opens an atomic transaction for writes.
type StorageEngine interface {
	// Element access by ID (nil when absent).
	GetNode(id uint64) *Node
	GetRel(id uint64) *Relationship

	// Insertion: Add* assigns a fresh ID; Adopt* uses an explicit one (storage reconstruction). Props are copied.
	AddNode(labels []string, props Properties) (uint64, error)
	AdoptNode(id uint64, labels []string, props Properties) error
	AddRel(typ string, start, end uint64, props Properties) (uint64, error)
	AdoptRel(id uint64, typ string, start, end uint64, props Properties) error

	// Adjacency: relationships touching id in the given direction, optionally filtered by type (empty matches any).
	GetNeighbors(id uint64, dir Direction, typ string) []*Relationship

	// Enumeration. Scan* returns IDs for one label/type; Nodes/Rels return all elements (unspecified order); All*IDs are sorted.
	ScanNodesByLabel(label string) []uint64
	ScanRelsByType(typ string) []uint64
	Labels() []string
	Types() []string
	Nodes() []*Node
	Rels() []*Relationship
	AllNodeIDs() []uint64
	AllRelIDs() []uint64
	// Vector entities (first-class, keyed by node ID). SetVector fixes the engine's vector dimensionality; mixing dimensions
	// returns ErrDimMismatch. SearchVector runs an approximate nearest-neighbour search over the stored vectors.
	SetVector(id uint64, v []float32) error
	GetVector(id uint64) ([]float32, bool)
	DeleteVector(id uint64)
	AllVectors() map[uint64][]float32
	SearchVector(q []float32, opts VectorQuery) ([]VectorHit, error)

	// Cardinality and ID look-ahead.
	NodeCount() int
	RelCount() int
	NextNodeID() uint64
	NextRelID() uint64

	// Property / label mutation (setters validate values; Replace* swaps the whole set).
	SetNodeProp(id uint64, key string, val any) error
	RemoveNodeProp(id uint64, key string)
	ReplaceNodeProps(id uint64, props Properties) error
	AddNodeLabel(id uint64, label string)
	RemoveNodeLabel(id uint64, label string)
	SetRelProp(id uint64, key string, val any) error
	RemoveRelProp(id uint64, key string)
	ReplaceRelProps(id uint64, props Properties) error

	// Deletion. DeleteNode errors if the node still has relationships unless detach is true (which removes them first).
	DeleteRel(id uint64)
	DeleteNode(id uint64, detach bool) error

	// Secondary index for equality point lookups and planner selectivity estimates. Publish forces construction now so a
	// published version is read-only thereafter; the rest build lazily otherwise.
	NodeIDsByLabelProp(label, key string, value any) []uint64
	NodeIDsByLabelPropRange(label, key, operator string, value any) []uint64
	RelIDsByTypeProp(typ, key string, value any) []uint64
	RelIDsByTypePropRange(typ, key, operator string, value any) []uint64
	Publish()
	NodeCountByLabel(label string) int
	RelCountByType(typ string) int
	PropPointCount(label, key string, value any) int

	// Begin starts an atomic write transaction over this engine (see StorageTxn).
	Begin() StorageTxn

	// Clone returns an independent graph with the current state. Engines may share what did not change.
	Clone() StorageEngine
}

// StorageTxn is a unit of atomicity: writes made through it either all take effect on Commit or none do on Rollback. It
// mirrors a database transaction so a disk backend can map Begin/Commit/Rollback onto WAL checkpoints without changing
// executor code that uses Graph.Begin().
type StorageTxn interface {
	GetNode(id uint64) *Node
	GetRel(id uint64) *Relationship

	AddNode(labels []string, props Properties) (uint64, error)
	AdoptNode(id uint64, labels []string, props Properties) error
	AddRel(typ string, start, end uint64, props Properties) (uint64, error)
	AdoptRel(id uint64, typ string, start, end uint64, props Properties) error

	SetNodeProp(id uint64, key string, val any) error
	RemoveNodeProp(id uint64, key string)
	ReplaceNodeProps(id uint64, props Properties) error
	AddNodeLabel(id uint64, label string)
	RemoveNodeLabel(id uint64, label string)
	SetRelProp(id uint64, key string, val any) error
	RemoveRelProp(id uint64, key string)
	ReplaceRelProps(id uint64, props Properties) error

	DeleteRel(id uint64)
	DeleteNode(id uint64, detach bool) error

	// Commit publishes the transaction's writes (returns an error without publishing if a write failed earlier).
	Commit() error
	// Rollback discards all of the transaction's writes.
	Rollback()
}
