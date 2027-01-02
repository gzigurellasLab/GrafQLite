package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// DeletedEntityError is the error for a node or relationship that a transaction
// of the same query has deleted.
type DeletedEntityError struct {
	kind    string // "node" or "relationship"
	id      uint64
	earlier bool // in an earlier transaction and not in this one
}

func (e *DeletedEntityError) Error() string {
	name := "Node"
	if e.kind == "relationship" {
		name = "Relationship"
	}
	if e.earlier {
		return fmt.Sprintf("cypher: Unable to load %s %d.", strings.ToUpper(e.kind), e.id)
	}
	return fmt.Sprintf("cypher: %s with id %d has been deleted in this transaction", name, e.id)
}

func (e *DeletedEntityError) GQLStatus() *gqlstatus.Status {
	if e.earlier {
		return gqlstatus.New("50N00", "Operations", strings.TrimPrefix(e.Error(), "cypher: "))
	}
	return gqlstatus.New("25N13", e.kind)
}

// checkNotDeleted returns the error for reading or changing a deleted entity.
func checkNotDeleted(value any) error {
	switch v := value.(type) {
	case *graph.Node:
		if v.Deleted {
			return &DeletedEntityError{kind: "node", id: v.ID}
		}
	case *graph.Relationship:
		if v.Deleted {
			return &DeletedEntityError{kind: "relationship", id: v.ID}
		}
	}
	return nil
}

// ignoresProperties reports whether a write of properties changes nothing,
// because a transaction of the query has deleted the entity.
func ignoresProperties(g *graph.Graph, entity any) bool {
	switch v := entity.(type) {
	case *graph.Node:
		return v.Deleted || g.Node(v.ID) == nil
	case *graph.Relationship:
		return v.Deleted || g.Rel(v.ID) == nil
	}
	return false
}

// checkNodeExists returns the error for a node that cannot get labels or
// relationships, because a transaction of the query has deleted it.
func checkNodeExists(g *graph.Graph, node *graph.Node) error {
	if err := checkOwner(g, node); err != nil {
		return err
	}
	if err := checkNotDeleted(node); err != nil {
		return err
	}
	if g.Node(node.ID) == nil {
		return &DeletedEntityError{kind: "node", id: node.ID, earlier: true}
	}
	return nil
}
