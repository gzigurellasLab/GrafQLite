package cypher

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// DeletedEntityError is the error for reading a node or relationship that the
// same transaction has deleted.
type DeletedEntityError struct {
	kind string // "node" or "relationship"
	id   uint64
}

func (e *DeletedEntityError) Error() string {
	name := "Node"
	if e.kind == "relationship" {
		name = "Relationship"
	}
	return fmt.Sprintf("cypher: %s with id %d has been deleted in this transaction", name, e.id)
}

func (e *DeletedEntityError) GQLStatus() *gqlstatus.Status {
	return gqlstatus.New("25N13", e.kind)
}

// isDeletedEntity reports whether the value is a node or relationship that has
// been removed from the graph.
func isDeletedEntity(value any) bool {
	switch v := value.(type) {
	case *graph.Node:
		return v.Deleted
	case *graph.Relationship:
		return v.Deleted
	}
	return false
}

// checkNotDeleted returns the error for reading or changing a deleted entity.
func checkNotDeleted(value any) error {
	switch v := value.(type) {
	case *graph.Node:
		if v.Deleted {
			return &DeletedEntityError{"node", v.ID}
		}
	case *graph.Relationship:
		if v.Deleted {
			return &DeletedEntityError{"relationship", v.ID}
		}
	}
	return nil
}
