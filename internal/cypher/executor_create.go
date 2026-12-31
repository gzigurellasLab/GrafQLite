package cypher

import (
	"errors"
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func execCreate(g *graph.Graph, rows []row, c CreateClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	ctx.creates = c.Patterns
	var out []row
	for _, r := range rows {
		nr := cloneRow(r)
		for _, pat := range c.Patterns {
			path, err := createPattern(g, ctx, nr, pat, false)
			if err != nil {
				return nil, err
			}
			if pat.PathVar != "" {
				nr[pat.PathVar] = path
			}
		}
		out = append(out, nr)
	}
	return out, nil
}

var errNullInMerge = errors.New("cypher: MERGE cannot use a null property value")

// evalProps evaluates a property expression map into stored properties, dropping null values — Neo4j CREATE omits a property whose value is null rather than storing it.
func evalProps(r row, ctx *EvalCtx, m map[string]Expr, parameter Expr) (graph.Properties, error) {
	if parameter != nil {
		return parameterProps(r, ctx, parameter)
	}
	props := make(graph.Properties, len(m))
	for k, e := range m {
		v, err := evalExpr(r, ctx, e)
		if err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		props[k] = v
	}
	return props, nil
}

// parameterProps returns the properties of an element such as (n $props).
func parameterProps(r row, ctx *EvalCtx, parameter Expr) (graph.Properties, error) {
	value, err := evalExpr(r, ctx, parameter)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, typeError("cypher: Parameter provided for node creation is not a Map, instead got NO_VALUE")
	}
	values, ok := value.(map[string]any)
	if !ok {
		return nil, syntaxError(fmt.Errorf("cypher: Type mismatch for parameter '%s': expected Map, Node or Relationship but was %s", parameter.(ParamExpr).Name, labelPredicateValueType(value)))
	}
	if err := checkPropertyNames(values); err != nil {
		return nil, err
	}
	props := make(graph.Properties, len(values))
	for key, value := range values {
		if value != nil {
			props[key] = value
		}
	}
	return props, nil
}

// createRelationships adds one relationship per RelElem in pat between the already-created nodes, enforcing CREATE constraints: a direction must be present (unless merging), exactly one type is required, variable-length relationships are disallowed, and an existing binding may not be re-bound. It returns the created relationships in element order.
func createRelationships(g *graph.Graph, ctx *EvalCtx, r row, pat Pattern, nodes []*graph.Node, mergeCreate bool) ([]*graph.Relationship, error) {
	leftIdx := 0
	var rels []*graph.Relationship
	for _, e := range pat.Elements {
		re, ok := e.(RelElem)
		if !ok {
			continue
		}
		if re.Dir == DirEither && !mergeCreate {
			return nil, fmt.Errorf("cypher: CREATE requires a relationship direction")
		}
		if len(re.Types)+len(re.DynamicTypes) == 0 {
			return nil, fmt.Errorf("cypher: CREATE relationship requires a type")
		}
		if len(re.Types)+len(re.DynamicTypes) > 1 {
			return nil, fmt.Errorf("cypher: CREATE relationship may have only one type")
		}
		if re.VarLength {
			return nil, fmt.Errorf("cypher: CREATE does not allow variable-length relationships")
		}
		if re.Var != "" {
			if _, bound := r[re.Var]; bound {
				return nil, fmt.Errorf("cypher: CREATE cannot re-bind already-bound relationship %q", re.Var)
			}
		}
		start := nodes[leftIdx]
		end := nodes[leftIdx+1]
		if re.Dir == DirIncoming {
			start, end = end, start
		}
		typ := ""
		if len(re.Types) > 0 {
			typ = re.Types[0]
		} else {
			dynamic, err := evalDynamicTypes(r, ctx, re.DynamicTypes)
			if err != nil {
				return nil, err
			}
			if len(dynamic) != 1 {
				return nil, fmt.Errorf("cypher: exactly one relationship type must be specified, but %d were found", len(dynamic))
			}
			typ = dynamic[0]
		}
		props, err := evalProps(r, ctx, re.Props, re.PropsMap)
		if err != nil {
			return nil, err
		}
		if mergeCreate && len(props) < len(re.Props) {
			return nil, errNullInMerge
		}
		if err := checkCreate(ctx.params, "RELATIONSHIP", []string{typ}, props); err != nil {
			return nil, err
		}
		id, err := g.AddRel(typ, start.ID, end.ID, props)
		if err != nil {
			return nil, err
		}
		created := g.Rel(id)
		for key := range props {
			ctx.recordEntityPropertyWrite("RELATIONSHIP", created, key)
		}
		ctx.recordDBHits(1)
		RecordQueryProgress(ctx.params, "relationshipsCreated", 1)
		RecordQueryProgress(ctx.params, "propertiesSet", int64(len(props)))
		rel := created
		if re.Var != "" {
			r[re.Var] = rel
		}
		rels = append(rels, rel)
		leftIdx++
	}
	return rels, nil
}
func createPattern(g *graph.Graph, ctx *EvalCtx, r row, pat Pattern, mergeCreate bool) (PathValue, error) {
	nodes := make([]*graph.Node, 0, (len(pat.Elements)+1)/2)
	for i, e := range pat.Elements {
		ne, ok := e.(NodeElem)
		if !ok {
			continue
		}
		var n *graph.Node
		if ne.Var != "" {
			if bound, ok := r[ne.Var]; ok {
				if n, ok = bound.(*graph.Node); !ok && len(pat.Elements) > 1 {
					rel := pat.Elements[max(i-1, 1)].(RelElem)
					return nil, missingNode(rel.Var, ne.Var, bound)
				}
				if err := checkNotDeleted(n); n != nil && err != nil {
					return nil, err
				}
				// Neo4j rejects re-specifying labels/props on an already-bound
				// node in CREATE.
				if n != nil && (len(ne.Labels) > 0 || len(ne.DynamicLabels) > 0 || len(ne.Props) > 0 || ne.PropsMap != nil) {
					return nil, fmt.Errorf("cypher: CREATE cannot set labels or properties on already-bound node %q", ne.Var)
				}
			}
		}
		if n == nil {
			props, err := evalProps(r, ctx, ne.Props, ne.PropsMap)
			if err != nil {
				return nil, err
			}
			if mergeCreate && len(props) < len(ne.Props) {
				return nil, errNullInMerge
			}
			labels := append([]string(nil), ne.Labels...)
			dynamic, err := evalDynamicLabels(r, ctx, ne.DynamicLabels)
			if err != nil {
				return nil, err
			}
			labels = append(labels, dynamic...)
			if err := checkCreate(ctx.params, "NODE", labels, props); err != nil {
				return nil, err
			}
			id, err := g.AddNode(labels, props)
			if err != nil {
				return nil, err
			}
			created := g.Node(id)
			for key := range props {
				ctx.recordEntityPropertyWrite("NODE", created, key)
			}
			ctx.recordDBHits(1)
			RecordQueryProgress(ctx.params, "nodesCreated", 1)
			RecordQueryProgress(ctx.params, "labelsAdded", int64(len(labels)))
			RecordQueryProgress(ctx.params, "propertiesSet", int64(len(props)))
			n = created
			if _, has := ne.Props[nodeVectorProp]; has {
				syncNodeVector(g, id) // CREATE ... {embedding: [...]} makes the node vector-searchable
			}
			if ne.Var != "" {
				r[ne.Var] = n
			}
		}
		nodes = append(nodes, n)
	}
	rels, err := createRelationships(g, ctx, r, pat, nodes, mergeCreate)
	if err != nil {
		return nil, err
	}
	path := make(PathValue, 0, len(pat.Elements))
	ni, ri := 0, 0
	for _, e := range pat.Elements {
		switch e.(type) {
		case NodeElem:
			path = append(path, nodes[ni])
			ni++
		case RelElem:
			path = append(path, rels[ri])
			ri++
		}
	}
	return path, nil
}

// missingNode is the error for a relationship to a variable without a node.
func missingNode(relationship, node string, value any) error {
	if value != nil {
		return wrongValueType(value, "NODE", "Expected to find a node at `%s` but found %s instead", node, ValueText(value))
	}
	if relationship != "" {
		relationship = " `" + relationship + "`"
	}
	return describeError(argumentError("Failed to create relationship%s, node `%s` is missing", relationship, node),
		"22G03", "22N01", "NULL", "NODE", "NULL")
}

// execMerge matches the pattern; on no match it creates it. ON MATCH / ON
// CREATE updates apply accordingly.
func execMerge(g *graph.Graph, rows []row, c MergeClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	ctx.creates = []Pattern{c.Pattern}
	pattern, ownReferences := splitOwnReferences(c.Pattern)
	var out []row
	for _, r := range rows {
		frames, err := matchPattern(g, ctx, []row{cloneRow(r)}, pattern)
		if err != nil {
			return nil, err
		}
		if frames, err = ctx.withProperties(frames, ownReferences); err != nil {
			return nil, err
		}
		if len(frames) > 0 {
			for i := range frames {
				nr := frames[i].r
				if c.Pattern.PathVar != "" {
					nr[c.Pattern.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
				if err := applySetItems(ctx, g, nr, c.OnMatch); err != nil {
					return nil, err
				}
				out = append(out, nr)
			}
			continue
		}
		nr := cloneRow(r)
		// MERGE cannot match-or-create on a null property value. createPattern
		// checks the values that refer to the pattern itself.
		for _, el := range pattern.Elements {
			var props map[string]Expr
			if ne, ok := el.(NodeElem); ok {
				props = ne.Props
			} else if re, ok := el.(RelElem); ok {
				props = re.Props
			}
			for _, e := range props {
				v, err := evalExpr(nr, ctx, e)
				if err != nil {
					return nil, err
				}
				if v == nil {
					return nil, errNullInMerge
				}
			}
		}
		path, err := createPattern(g, ctx, nr, c.Pattern, true)
		if err != nil {
			return nil, err
		}
		if c.Pattern.PathVar != "" {
			nr[c.Pattern.PathVar] = path
		}
		if err := applySetItems(ctx, g, nr, c.OnCreate); err != nil {
			return nil, err
		}
		out = append(out, nr)
	}
	return out, nil
}

// nodeVectorProp is the node property that holds a node's embedding vector. When it stores a numeric list, the node becomes
// searchable via the <-> similarity operator (Neo4j-style vector index on an embedding property); writing or removing it through
// Cypher keeps the ANN store in sync so embeddings can be created and updated from within a query.
const nodeVectorProp = "embedding"

// syncNodeVector re-derives node id's registered vector entity from its current properties: it registers the node when the
// embedding property holds a numeric list and drops it otherwise. Because this runs against the same working copy that carries
// the node write, the vector stays atomic with its node (both are diffed/committed or rolled back together). A value whose
// dimensionality does not match the store's is left unregistered but preserved as ordinary property data.
func syncNodeVector(g *graph.Graph, id uint64) {
	n := g.Node(id)
	if n == nil || n.Deleted {
		return
	}
	if v, ok := toFloat32Vec(n.Props[nodeVectorProp]); ok && len(v) > 0 {
		_ = g.SetVector(id, v)
	} else {
		g.DeleteVector(id)
	}
}

// execSet applies SET updates to every row.
