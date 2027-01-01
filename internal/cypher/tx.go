package cypher

import (
	"fmt"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TransactionMetadataParam is the adapter-owned execution context key used to
// carry Bolt transaction metadata into Cypher transaction procedures.
const TransactionMetadataParam = "__gql.txMetadata"

// RemoteBearerTokenParam carries an authenticated Bolt bearer token only to
// configured remote aliases. Bolt adapters must overwrite caller-supplied
// values before execution; remote drivers remove it before forwarding query
// parameters to the target database.
const RemoteBearerTokenParam = "__gql.remoteBearerToken"

// ChangeCaptureService is supplied by the database adapter to the built-in
// CDC procedures. It deliberately exposes only cursors and event rows, not a
// storage handle.
type ChangeCaptureService interface {
	CDCCurrentID() (string, error)
	CDCCurrentCommitTime() (time.Time, bool, error)
	CDCEarliestID() (string, error)
	CDCTranslateID(from string) (string, error)
	CDCQuery(from string, selectors []any) ([][]any, error)
}

const ChangeCaptureServiceParam = "__gql.changeCaptureService"

// TxMode controls whether a procedure may mutate the graph during its execution.
type TxMode int

const (
	TxReadOnly TxMode = iota // default: read-only access to the current graph state
	TxWrite                  // may add/delete nodes, relationships and properties
)

func (m TxMode) String() string {
	if m == TxWrite {
		return "write"
	}
	return "read"
}

// Tx is the transactional handle passed to procedures. It exposes the current graph state for
// reads and, when in write mode, mutation operations that commit atomically with the enclosing
// query: a write query executes against a working copy of the graph that is applied only on
// success (see ExecParams), so an error raised mid-procedure leaves the committed graph
// unchanged. Procedures never touch the graph package directly; they go through Tx, which lets
// the engine later swap in WAL-backed or MVCC-aware implementations without changing procedure
// code. Node/Rel lookups return a nil pointer when the id is absent (matching *graph.Graph).
type Tx struct {
	g      *graph.Graph
	mode   TxMode
	params Params
	failed error // of the first Query or check of a privilege that failed
	access readAccess
}

func newTx(g *graph.Graph, mode TxMode, params Params) *Tx {
	return &Tx{g: g, mode: mode, params: params, access: readAccessOf(params)}
}

// ContextValue returns an internal execution-context value supplied by the
// Bolt adapter. User parameters remain available to Cypher, while built-in
// procedures can consume server-owned identity metadata.
func (t *Tx) ContextValue(name string) (any, bool) {
	return contextValue(t.params, name)
}

// LazyParam is a value of the execution context that is only computed for
// queries that need it.
type LazyParam func() any

func contextValue(params Params, name string) (any, bool) {
	value, ok := params[name]
	if lazy, isLazy := value.(LazyParam); isLazy {
		return lazy(), true
	}
	return value, ok
}

// TransactionMetadata returns a copy of the current transaction metadata.
func (t *Tx) TransactionMetadata() map[string]any {
	metadata, _ := t.params[TransactionMetadataParam].(map[string]any)
	copy := make(map[string]any, len(metadata))
	for key, value := range metadata {
		copy[key] = value
	}
	return copy
}

// SetTransactionMetadata replaces the current transaction metadata while
// preserving the adapter's map identity so the update survives later RUNs in
// the same Bolt transaction.
func (t *Tx) SetTransactionMetadata(metadata map[string]any) {
	if t.params == nil {
		t.params = Params{}
	}
	current, ok := t.params[TransactionMetadataParam].(map[string]any)
	if !ok {
		current = make(map[string]any, len(metadata))
		t.params[TransactionMetadataParam] = current
	}
	clear(current)
	for key, value := range metadata {
		current[key] = value
	}
}

// CheckCancelled reports whether the enclosing query has been terminated.
// Procedures that perform long-running scans should call it at cooperative
// boundaries so Bolt termination also reaches custom procedure code.
func (t *Tx) CheckCancelled() error {
	if c, ok := t.params["__gql.cancel"].(Cancellation); ok && c.IsCancelled() {
		return ErrQueryTerminated
	}
	return nil
}

// CanWrite reports whether this transaction permits graph mutation.
func (t *Tx) CanWrite() bool { return t.mode == TxWrite }

// --- read API (always available): what the caller may see ---------------------

// NodeCount returns the number of nodes in the graph.
func (t *Tx) NodeCount() int {
	if t.access.entity != nil {
		return len(t.Nodes())
	}
	return t.g.NodeCount()
}

// RelCount returns the number of relationships in the graph.
func (t *Tx) RelCount() int {
	if t.access.entity != nil {
		return len(t.Rels())
	}
	return t.g.RelCount()
}

// Node returns the node with the given id, or nil if absent.
func (t *Tx) Node(id uint64) *graph.Node { return t.g.Node(id) }

// Rel returns the relationship with the given id, or nil if absent.
func (t *Tx) Rel(id uint64) *graph.Relationship { return t.g.Rel(id) }

// Nodes returns every node in the graph (unstable order).
func (t *Tx) Nodes() []*graph.Node { return visibleEntities(t, t.g.Nodes()) }

// Rels returns every relationship in the graph (unstable order).
func (t *Tx) Rels() []*graph.Relationship { return visibleEntities(t, t.g.Rels()) }

// NodeIDsByLabel lists node ids carrying the given label.
func (t *Tx) NodeIDsByLabel(label string) []uint64 { return t.g.NodesByLabel(label) }

// RelIDsByType lists relationship ids of the given type.
func (t *Tx) RelIDsByType(relType string) []uint64 { return t.g.RelIDsByType(relType) }

// Labels returns the set of node labels present in the graph, sorted.
func (t *Tx) Labels() []string { return t.visibleNames("NODE", t.g.Labels()) }

// Types returns the set of relationship types present in the graph, sorted.
func (t *Tx) Types() []string { return t.visibleNames("RELATIONSHIP", t.g.Types()) }

func (t *Tx) FulltextIndex(name string) (graph.FulltextIndex, bool) {
	if t.g.IndexCatalog() == nil {
		return graph.FulltextIndex{}, false
	}
	return t.g.IndexCatalog().Fulltext(name)
}

func (t *Tx) VectorIndex(name string) (graph.VectorIndex, bool) {
	if t.g.IndexCatalog() == nil {
		return graph.VectorIndex{}, false
	}
	return t.g.IndexCatalog().Vector(name)
}

// Neighbors returns relationships incident to a node in the given direction; typ may be ""
// for any type.
func (t *Tx) Neighbors(id uint64, dir graph.Direction, typ string) []*graph.Relationship {
	return visibleEntities(t, t.g.Neighbors(id, dir, typ))
}

// --- write API (require TxWrite mode; mutate the working copy) -----------------

func (t *Tx) checkWrite(op string) error {
	if !t.CanWrite() {
		return fmt.Errorf("cypher: procedure attempted a %s in a read-only transaction", op)
	}
	return nil
}

func (t *Tx) checkNode(action string, nodeID uint64, name string) error {
	if node := t.g.Node(nodeID); node != nil {
		return checkNodeWrite(t.params, action, node.Labels, name)
	}
	return nil
}

func (t *Tx) checkRelProps(relID uint64, names ...string) error {
	if relationship := t.g.Rel(relID); relationship != nil {
		return checkRelWrite(t.params, "SET PROPERTY", relationship.Type, names...)
	}
	return nil
}

// AddNode creates a new node with the given labels and properties, returning its id.
func (t *Tx) AddNode(labels []string, props map[string]any) (uint64, error) {
	if err := t.checkWrite("node create"); err != nil {
		return 0, err
	}
	if err := checkCreate(t.params, "NODE", labels, props); err != nil {
		return 0, err
	}
	return t.g.AddNode(labels, props)
}

// AddRel creates a new relationship of the given type from start to end, returning its id.
func (t *Tx) AddRel(relType string, start, end uint64, props map[string]any) (uint64, error) {
	if err := t.checkWrite("relationship create"); err != nil {
		return 0, err
	}
	if err := checkCreate(t.params, "RELATIONSHIP", []string{relType}, props); err != nil {
		return 0, err
	}
	return t.g.AddRel(relType, start, end, props)
}

// SetNodeProp sets a property on a node.
func (t *Tx) SetNodeProp(nodeID uint64, key string, v any) error {
	if err := t.checkWrite("property set"); err != nil {
		return err
	}
	if err := t.checkNode("SET PROPERTY", nodeID, key); err != nil {
		return err
	}
	return t.g.SetNodeProp(nodeID, key, v)
}

// RemoveNodeProp removes a property from a node.
func (t *Tx) RemoveNodeProp(nodeID uint64, key string) error {
	if err := t.checkWrite("property remove"); err != nil {
		return err
	}
	if err := t.checkNode("SET PROPERTY", nodeID, key); err != nil {
		return err
	}
	t.g.RemoveNodeProp(nodeID, key)
	return nil
}

// ReplaceNodeProps wholesale replaces a node's property map.
func (t *Tx) ReplaceNodeProps(nodeID uint64, props map[string]any) error {
	if err := t.checkWrite("property replace"); err != nil {
		return err
	}
	if node := t.g.Node(nodeID); node != nil {
		if err := checkNodeWrite(t.params, "SET PROPERTY", node.Labels, propertyNames(node.Props, props)...); err != nil {
			return err
		}
	}
	return t.g.ReplaceNodeProps(nodeID, props)
}

// AddNodeLabel adds a label to a node.
func (t *Tx) AddNodeLabel(nodeID uint64, label string) error {
	if err := t.checkWrite("label add"); err != nil {
		return err
	}
	if err := t.checkNode("SET LABEL", nodeID, label); err != nil {
		return err
	}
	t.g.AddNodeLabel(nodeID, label)
	return nil
}

// RemoveNodeLabel removes a label from a node.
func (t *Tx) RemoveNodeLabel(nodeID uint64, label string) error {
	if err := t.checkWrite("label remove"); err != nil {
		return err
	}
	if err := t.checkNode("REMOVE LABEL", nodeID, label); err != nil {
		return err
	}
	t.g.RemoveNodeLabel(nodeID, label)
	return nil
}

// SetRelProp sets a property on a relationship.
func (t *Tx) SetRelProp(relID uint64, key string, v any) error {
	if err := t.checkWrite("property set"); err != nil {
		return err
	}
	if err := t.checkRelProps(relID, key); err != nil {
		return err
	}
	return t.g.SetRelProp(relID, key, v)
}

// RemoveRelProp removes a property from a relationship.
func (t *Tx) RemoveRelProp(relID uint64, key string) error {
	if err := t.checkWrite("property remove"); err != nil {
		return err
	}
	if err := t.checkRelProps(relID, key); err != nil {
		return err
	}
	t.g.RemoveRelProp(relID, key)
	return nil
}

// ReplaceRelProps wholesale replaces a relationship's property map.
func (t *Tx) ReplaceRelProps(relID uint64, props map[string]any) error {
	if err := t.checkWrite("property replace"); err != nil {
		return err
	}
	if relationship := t.g.Rel(relID); relationship != nil {
		if err := t.checkRelProps(relID, propertyNames(relationship.Props, props)...); err != nil {
			return err
		}
	}
	return t.g.ReplaceRelProps(relID, props)
}

// DeleteRel removes a relationship from the graph.
func (t *Tx) DeleteRel(relID uint64) error {
	if err := t.checkWrite("relationship delete"); err != nil {
		return err
	}
	if err := checkRelDelete(t.params, t.g, relID); err != nil {
		return err
	}
	t.g.DeleteRel(relID)
	return nil
}

// DeleteNode removes a node; when detach is true its incident relationships are removed too.
func (t *Tx) DeleteNode(nodeID uint64, detach bool) error {
	if err := t.checkWrite("node delete"); err != nil {
		return err
	}
	if err := checkNodeDelete(t.params, t.g, nodeID, detach); err != nil {
		return err
	}
	return t.g.DeleteNode(nodeID, detach)
}
