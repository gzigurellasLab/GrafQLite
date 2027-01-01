package cypher

import "github.com/gzigurellasLab/GrafQLite/internal/graph"

// WriteAccessFilter returns an error if the user may not do a write. The
// executor calls it for each element that a query changes, with the labels or
// the type that the element has at that moment. The action is "CREATE",
// "DELETE", "SET PROPERTY", "REMOVE PROPERTY", "SET LABEL" or "REMOVE LABEL",
// and name is the property or the label, or empty for "CREATE" and "DELETE".
// MERGE asks for "MERGE" if it has created an element that the user cannot see.
// The procedures that only create a name ask for "CREATE NEW LABEL",
// "CREATE NEW TYPE" or "CREATE NEW PROPERTY NAME" without an element.
type WriteAccessFilter func(action, kind string, elements []string, name string) error

const WriteAccessFilterParam = "__gql.writeAccessFilter"

func checkNodeWrite(p Params, action string, labels []string, names ...string) error {
	return checkWriteAccess(p, action, "NODE", labels, names)
}

func checkRelWrite(p Params, action, typ string, names ...string) error {
	return checkWriteAccess(p, action, "RELATIONSHIP", []string{typ}, names)
}

func checkWriteAccess(p Params, action, kind string, elements, names []string) error {
	allowed, restricted := p[WriteAccessFilterParam].(WriteAccessFilter)
	if !restricted {
		return nil
	}
	if action == "CREATE" || action == "DELETE" {
		return allowed(action, kind, elements, "")
	}
	for _, name := range names {
		if err := allowed(action, kind, elements, name); err != nil {
			return err
		}
	}
	return nil
}

// checkCreate checks a new element and the properties that it gets.
func checkCreate(p Params, kind string, elements []string, props map[string]any) error {
	if err := checkWriteAccess(p, "CREATE", kind, elements, nil); err != nil {
		return err
	}
	return checkWriteAccess(p, "SET PROPERTY", kind, elements, propertyNames(props))
}

// checkMergeSees refuses an element that MERGE has created if the user cannot
// see it: the same element may have existed before without a match, and each
// further MERGE would create one more.
func checkMergeSees(ctx *EvalCtx, g *graph.Graph, kind string, created any, elements []string, props map[string]any) error {
	seen := true
	var err error
	if ctx.entityAccessFilter != nil {
		seen, err = ctx.entityAccessFilter(kind, created, g)
	}
	for name := range props {
		if seen && err == nil && ctx.entityPropertyAccessFilter != nil {
			seen, err = ctx.entityPropertyAccessFilter(kind, created, name, g)
		}
	}
	if err != nil || seen {
		return err
	}
	return checkWriteAccess(ctx.params, "MERGE", kind, elements, []string{""})
}

// checkNodeDelete checks a node and, for DETACH, its relationships.
func checkNodeDelete(p Params, g *graph.Graph, id uint64, detach bool) error {
	if _, restricted := p[WriteAccessFilterParam]; !restricted {
		return nil
	}
	node := g.Node(id)
	if node == nil {
		return nil
	}
	if err := checkNodeWrite(p, "DELETE", node.Labels); err != nil || !detach {
		return err
	}
	for _, relationship := range g.Neighbors(id, graph.Either, "") {
		if err := checkRelWrite(p, "DELETE", relationship.Type); err != nil {
			return err
		}
	}
	return nil
}

func checkRelDelete(p Params, g *graph.Graph, id uint64) error {
	if relationship := g.Rel(id); relationship != nil {
		return checkRelWrite(p, "DELETE", relationship.Type)
	}
	return nil
}

func propertyNames(maps ...map[string]any) []string {
	var names []string
	for _, properties := range maps {
		for name := range properties {
			names = append(names, name)
		}
	}
	return names
}
