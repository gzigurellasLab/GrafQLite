package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type nodeCountStoreSpec struct {
	label  string
	column string
}

// nodeCountStoreQuery recognizes only the semantically complete single-node
// count shape. Any filter, additional pattern, pagination, or non-count
// expression falls back to the general matcher and aggregation executor.
func nodeCountStoreQuery(query *Query) (nodeCountStoreSpec, bool) {
	if query == nil || query.Union != nil || len(query.Clauses) != 2 {
		return nodeCountStoreSpec{}, false
	}
	match, ok := query.Clauses[0].(MatchClause)
	if !ok || match.Optional || match.Where != nil || match.QuantifiedPruneWhere != nil || match.Search != nil || len(match.Patterns) != 1 {
		return nodeCountStoreSpec{}, false
	}
	pattern := match.Patterns[0]
	if len(pattern.Elements) != 1 || pattern.PathVar != "" || pattern.Quantified != nil || pattern.Prefix != nil || pattern.Where != nil {
		return nodeCountStoreSpec{}, false
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || len(node.Labels) > 1 || len(node.DynamicLabels) != 0 || node.LabelExpr != nil || len(node.Props) != 0 || node.Where != nil {
		return nodeCountStoreSpec{}, false
	}
	returned, ok := query.Clauses[1].(ReturnClause)
	if !ok || returned.Star || returned.Distinct || returned.GroupBySet || returned.GroupByAll || len(returned.Items) != 1 || returned.Order != nil || returned.Skip != nil || returned.Limit != nil {
		return nodeCountStoreSpec{}, false
	}
	count, ok := returned.Items[0].Expr.(CallExpr)
	if !ok || !strings.EqualFold(count.Name, "count") || count.Distinct {
		return nodeCountStoreSpec{}, false
	}
	if count.Star {
		if len(count.Args) != 0 {
			return nodeCountStoreSpec{}, false
		}
	} else {
		if len(count.Args) != 1 {
			return nodeCountStoreSpec{}, false
		}
		variable, ok := count.Args[0].(VarExpr)
		if !ok || variable.Name != node.Var {
			return nodeCountStoreSpec{}, false
		}
	}
	label := ""
	if len(node.Labels) == 1 {
		label = node.Labels[0]
	}
	return nodeCountStoreSpec{label: label, column: colName(returned.Items[0])}, true
}

// nodeCountStoreQueryForParams keeps metadata-only counts off the fast path
// when graph traversal filters must inspect each entity. Count-store totals do
// not pass through the matcher, so using them with an entity filter would
// disclose counts for entities the principal cannot see. Property filters do
// not change entity visibility (a denied property is yielded as null), so they
// remain compatible with the count store.
func nodeCountStoreQueryForParams(query *Query, params Params) (nodeCountStoreSpec, bool) {
	if _, filtered := params[EntityAccessFilterParam]; filtered {
		return nodeCountStoreSpec{}, false
	}
	return nodeCountStoreQuery(query)
}

func executeNodeCountStore(g *graph.Graph, spec nodeCountStoreSpec) int64 {
	if spec.label != "" {
		return int64(g.NodeCountByLabel(spec.label))
	}
	return int64(g.NodeCount())
}

func nodeCountStorePlan(query *Query, spec nodeCountStoreSpec) map[string]any {
	countInput := "()"
	if spec.label != "" {
		countInput = "(:" + spec.label + ")"
	}
	details := fmt.Sprintf("count( %s ) AS `%s`", countInput, strings.ReplaceAll(spec.column, "`", "``"))
	returned := query.Clauses[len(query.Clauses)-1].(ReturnClause)
	return map[string]any{
		"operatorType":  "ProduceResults",
		"args":          map[string]any{"Details": projectionDetails(returned.Projection)},
		"identifiers":   stringValues(queryOutputColumns(query)),
		"estimatedRows": float64(1),
		"children": []any{map[string]any{
			"operatorType":  "NodeCountFromCountStore",
			"args":          map[string]any{"Details": details},
			"identifiers":   []any{},
			"estimatedRows": float64(1),
			"children":      []any{},
		}},
	}
}
