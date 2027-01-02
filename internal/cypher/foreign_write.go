package cypher

import (
	"fmt"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ForeignElementError is the error for changing an element of another database
// than the one that the part of the query uses.
type ForeignElementError struct {
	kind string // "Node" or "Relationship"
	id   uint64
}

func (e *ForeignElementError) Error() string {
	return fmt.Sprintf("cypher: %s with id %d belongs to another database than the one that this part of the query changes", e.kind, e.id)
}

func checkOwner(g *graph.Graph, element any) error {
	if g.Owns(element) {
		return nil
	}
	if relationship, ok := element.(*graph.Relationship); ok {
		return &ForeignElementError{"Relationship", relationship.ID}
	}
	return &ForeignElementError{"Node", element.(*graph.Node).ID}
}

// withoutForeignElements removes the rows that bind a variable of a pattern to
// an element of another database: the graph has no match for it.
func withoutForeignElements(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern) []row {
	if ctx == nil || ctx.params[ForeignElementsParam] == nil {
		return rows
	}
	foreign := func(r row) bool {
		return slices.ContainsFunc(pattern.Elements, func(element PatternElem) bool {
			name := ""
			switch element := element.(type) {
			case NodeElem:
				name = element.Var
			case RelElem:
				name = element.Var
			}
			return name != "" && !g.Owns(r[name])
		})
	}
	if !slices.ContainsFunc(rows, foreign) {
		return rows
	}
	return slices.DeleteFunc(slices.Clone(rows), foreign)
}
