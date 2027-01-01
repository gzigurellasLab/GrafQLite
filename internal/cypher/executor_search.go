package cypher

import (
	"fmt"
	"math"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// searchedInput is the number of the row that a match comes from, while a
// SEARCH runs.
const searchedInput = "__searched_input"

// matchSearched runs a MATCH that has a SEARCH: for each row that comes in, the
// pattern and the conditions tell which elements are searched.
func matchSearched(g *graph.Graph, ctx *EvalCtx, inputs []row, match MatchClause, params Params) ([]row, error) {
	var before, after Expr // what reads the score is known only after the search
	for _, condition := range conjuncts(match.Where) {
		part := &before
		if search := match.Search; search.ScoreAlias != "" && slices.Contains(exprVars(condition), search.ScoreAlias) {
			part = &after
		}
		if *part == nil {
			*part = condition
		} else {
			*part = BinExpr{Op: "AND", L: *part, R: condition}
		}
	}
	candidates := match
	candidates.Search, candidates.Optional, candidates.Where = nil, false, before
	numbered := make([]row, len(inputs))
	for i, input := range inputs {
		numbered[i] = cloneRow(input)
		numbered[i][searchedInput] = i
	}
	rows, err := execMatch(g, numbered, candidates, params)
	if err != nil {
		return nil, err
	}
	matched := make([][]row, len(inputs))
	for _, r := range rows {
		i := r[searchedInput].(int)
		delete(r, searchedInput)
		matched[i] = append(matched[i], r)
	}
	var out []row
	for i, input := range inputs {
		found, err := execSearch(g, ctx, input, matched[i], match.Search, params)
		if err != nil {
			return nil, err
		}
		if after != nil {
			if found, err = execWhere(ctx, found, after); err != nil {
				return nil, err
			}
		}
		if len(found) == 0 && match.Optional {
			nothing := cloneRow(input)
			for _, pattern := range match.Patterns {
				nullUnboundPatternVars(nothing, pattern)
			}
			if match.Search.ScoreAlias != "" {
				nothing[match.Search.ScoreAlias] = nil
			}
			found = []row{nothing}
		}
		out = append(out, found...)
	}
	return out, nil
}

// execSearch returns those of the matched rows whose element is among the best
// results, the best first. The input is the row that all of them come from.
func execSearch(g *graph.Graph, ctx *EvalCtx, input row, matched []row, search *SearchClause, params Params) ([]row, error) {
	indexName, err := resolveSearchIndexName(search, params)
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 { // the numbers can be wrong nevertheless
		for _, bound := range search.bounds() {
			if slices.ContainsFunc(exprVars(bound.Expr), func(name string) bool { _, known := input[name]; return !known }) {
				continue
			}
			if _, err := searchBoundInt(ctx, input, bound.Expr, bound.keyword); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	// The values can come from other elements of the pattern. Each of their
	// combinations is a search of its own.
	var correlated []string
	correlate := func(expression Expr, without string) {
		for _, name := range exprVars(expression) {
			if _, same := input[name]; !same && name != without && !slices.Contains(correlated, name) {
				correlated = append(correlated, name)
			}
		}
	}
	for _, expression := range []Expr{search.Query, search.Analyzer, search.Skip, search.Limit} {
		correlate(expression, "")
	}
	correlate(search.Where, search.Binding)
	var keys []string
	groups := make(map[string][]row)
	for _, r := range matched {
		values := make([]any, len(correlated))
		for i, name := range correlated {
			values[i] = r[name]
		}
		key := groupingKey(values)
		if _, known := groups[key]; !known {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], r)
	}
	var out []row
	for _, key := range keys {
		found, err := searchGroup(g, ctx, groups[key], search, indexName, params)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// searchGroup searches the elements of rows that have the same query.
func searchGroup(g *graph.Graph, ctx *EvalCtx, rows []row, search *SearchClause, indexName string, params Params) ([]row, error) {
	first := rows[0]
	skip, err := searchBoundInt(ctx, first, search.Skip, "SKIP")
	if err != nil {
		return nil, err
	}
	limit, err := searchBoundInt(ctx, first, search.Limit, "LIMIT")
	if err != nil || limit == 0 {
		return nil, err
	}
	query, err := evalExpr(first, ctx, search.Query)
	if err != nil || query == nil { // nothing is like null
		return nil, err
	}
	var filterProperties []string
	if search.Kind == "VECTOR" {
		index, _ := g.IndexCatalog().Vector(indexName)
		filterProperties = index.FilterProperties
		if _, _, invalid := checkQueryVector(index, query); invalid != nil {
			return nil, invalid
		}
	}
	g.IndexCatalog().CountReads(indexName, 1)
	candidates := make(map[searchEntityID][]row, len(rows))
	for _, r := range rows {
		id, ok := searchEntityKey(r[search.Binding])
		if !ok {
			return nil, fmt.Errorf("cypher: SEARCH binding %q is not a node or relationship", search.Binding)
		}
		candidates[id] = append(candidates[id], r)
	}
	args, resultKey, err := searchArgs(first[search.Binding], search, indexName, query, searchCandidateLimit(g, first[search.Binding]), ctx, first)
	if err != nil {
		return nil, err
	}
	if search.Kind == "FULLTEXT" {
		if err := checkFulltextSearch(query, args[2]); err != nil {
			return nil, err
		}
	}
	hits, err := procInvoke(g, searchProcedure(search.Kind, resultKey), args, params)
	if err != nil {
		return nil, err
	}
	var out []row
	filtered := cloneRow(first)
	for _, hit := range hits {
		id, _ := searchEntityKey(hit[resultKey])
		if len(candidates[id]) == 0 {
			continue
		}
		if search.Where != nil {
			filtered[search.Binding] = hit[resultKey]
			if search.Kind == "VECTOR" {
				filtered[search.Binding] = vectorSearchFilterEntity(hit[resultKey], filterProperties)
			}
			value, err := evalExpr(filtered, ctx, search.Where)
			if err != nil {
				return nil, err
			}
			if fits, err := boolVal(value); err != nil {
				return nil, err
			} else if !fits {
				continue
			}
		}
		if skip > 0 {
			skip--
			continue
		}
		for _, r := range candidates[id] {
			if search.ScoreAlias != "" {
				r[search.ScoreAlias] = hit["score"]
			}
			out = append(out, r)
		}
		if limit--; limit == 0 {
			break
		}
	}
	return out, nil
}

// vectorSearchFilterEntity models the values materialized by a vector index's
// additional-property projection. Neo4j stores supported scalar/temporal
// values and represents missing or unsupported property values as null; it
// does not evaluate SEARCH predicates against the entity's full property map.
func vectorSearchFilterEntity(entity any, properties []string) any {
	copyProperties := func(source graph.Properties) graph.Properties {
		projected := make(graph.Properties, len(properties))
		for _, property := range properties {
			value, exists := source[property]
			if exists && vectorSearchFilterValueSupported(value) {
				projected[property] = value
			} else {
				projected[property] = nil
			}
		}
		return projected
	}
	switch value := entity.(type) {
	case *graph.Node:
		if value == nil {
			return nil
		}
		copy := *value
		copy.Labels = append([]string(nil), value.Labels...)
		copy.Props = copyProperties(value.Props)
		return &copy
	case *graph.Relationship:
		if value == nil {
			return nil
		}
		copy := *value
		copy.Props = copyProperties(value.Props)
		return &copy
	default:
		return entity
	}
}

func vectorSearchFilterValueSupported(value any) bool {
	switch value.(type) {
	case bool, string,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64,
		DateValue, DateTimeValue, LocalDateTimeValue, TimeValue, LocalTimeValue, DurationValue:
		return true
	default:
		return false
	}
}

type searchEntityID struct {
	kind string
	id   uint64
}

func searchEntityKey(entity any) (searchEntityID, bool) {
	switch entity := entity.(type) {
	case *graph.Node:
		if entity == nil {
			return searchEntityID{}, false
		}
		return searchEntityID{kind: "node", id: entity.ID}, true
	case *graph.Relationship:
		if entity == nil {
			return searchEntityID{}, false
		}
		return searchEntityID{kind: "relationship", id: entity.ID}, true
	default:
		return searchEntityID{}, false
	}
}

// searchCandidateLimit is a number of results that no search exceeds.
func searchCandidateLimit(g *graph.Graph, entity any) int {
	if _, ok := entity.(*graph.Relationship); ok {
		return max(g.RelCount(), 1)
	}
	return max(g.NodeCount(), 1)
}

func searchBoundInt(ctx *EvalCtx, r row, expr Expr, keyword string) (int, error) {
	if expr == nil {
		if keyword == "SKIP" {
			return 0, nil
		}
		return 0, fmt.Errorf("cypher: SEARCH %s is required", keyword)
	}
	v, err := evalExpr(r, ctx, expr)
	if err != nil {
		return 0, err
	}
	switch value := v.(type) {
	case nil:
		return 0, wrongValueType(nil, "INTEGER or FLOAT", "Expected a numeric value but got: NO_VALUE")
	case int64:
		if value > math.MaxInt32 {
			return 0, &statusError{
				argumentError("Expected an integer between %d and %d, but got: %d", math.MinInt32, math.MaxInt32, value),
				gqlstatus.New("22003", value).Because("22N03", keyword, "INTEGER NOT NULL", 0, math.MaxInt32, value),
			}
		}
		if value >= 0 {
			return int(value), nil
		}
	}
	return 0, wrongNumberOfRows(v)
}

func searchArgs(entity any, search *SearchClause, indexName string, query any, k int, ctx *EvalCtx, r row) ([]any, string, error) {
	var resultKey string
	switch entity.(type) {
	case *graph.Node:
		resultKey = "node"
	case *graph.Relationship:
		resultKey = "relationship"
	default:
		return nil, "", fmt.Errorf("cypher: SEARCH binding %q is not a node or relationship", search.Binding)
	}
	if search.Kind == "VECTOR" {
		return []any{indexName, int64(k), query}, resultKey, nil
	}
	options := map[string]any{"skip": int64(0), "limit": int64(k)}
	if search.Analyzer != nil {
		analyzer, err := evalExpr(r, ctx, search.Analyzer)
		if err != nil {
			return nil, "", err
		}
		options["analyzer"] = analyzer
	}
	return []any{indexName, query, options}, resultKey, nil
}

func resolveSearchIndexName(search *SearchClause, params Params) (string, error) {
	if search.IndexNameParam == "" {
		return search.IndexName, nil
	}
	value, ok := params[search.IndexNameParam]
	name, isString := value.(string)
	if !ok || !isString {
		return "", fmt.Errorf("cypher: SEARCH index parameter $%s must resolve to a string", search.IndexNameParam)
	}
	return name, nil
}

func searchProcedure(kind, resultKey string) string {
	if kind == "VECTOR" {
		if resultKey == "relationship" {
			return "db.index.vector.queryRelationships"
		}
		return "db.index.vector.queryNodes"
	}
	if resultKey == "relationship" {
		return "db.index.fulltext.queryRelationships"
	}
	return "db.index.fulltext.queryNodes"
}
