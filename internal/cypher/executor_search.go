package cypher

import (
	"fmt"
	"reflect"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// execSearch applies a SEARCH subclause after the surrounding MATCH has
// produced candidate rows. The index procedures remain the single source of
// truth for scoring and index validation; this adapter supplies Cypher's
// binding, top-k window, optional score alias, and SEARCH-local WHERE.
func execSearch(g *graph.Graph, ctx *EvalCtx, rows []row, search *SearchClause, params Params) ([]row, error) {
	if search == nil {
		return rows, nil
	}
	indexName, err := resolveSearchIndexName(search, params)
	if err != nil {
		return nil, err
	}
	var vectorFilterProperties []string
	if search.Kind == "VECTOR" && search.Where != nil {
		index, _ := g.IndexCatalog().Vector(indexName)
		vectorFilterProperties = index.FilterProperties
		allowed := make(map[string]bool, len(index.FilterProperties))
		for _, property := range index.FilterProperties {
			allowed[property] = true
		}
		var missing string
		walk(search.Where, func(expr Expr) bool {
			if property, ok := searchProperty(expr, search.Binding); ok && !allowed[property] {
				missing = property
				return false
			}
			return true
		})
		if missing != "" {
			return nil, fmt.Errorf("cypher: SEARCH filter property %q is not stored in vector index %q; add it to the index WITH property list", missing, indexName)
		}
	}
	skip, err := searchBoundInt(ctx, rows, search.Skip, "SEARCH SKIP")
	if err != nil {
		return nil, err
	}
	limit, err := searchBoundInt(ctx, rows, search.Limit, "SEARCH LIMIT")
	if err != nil {
		return nil, err
	}
	if limit > 1<<31-1 {
		return nil, fmt.Errorf("cypher: SEARCH LIMIT must not exceed 2147483647")
	}
	if skip > int(^uint(0)>>1)-limit {
		return nil, fmt.Errorf("cypher: SEARCH window is too large")
	}
	type rankedRow struct {
		row   row
		group int
		rank  int
		order int
	}
	type searchHit struct {
		rank  int
		score any
	}
	type searchGroup struct {
		context row
		first   row
		hits    map[searchEntityID]searchHit
	}
	includeBinding := exprReferencesVariable(search.Query, search.Binding) ||
		exprReferencesVariable(search.Analyzer, search.Binding) ||
		exprReferencesVariable(search.Skip, search.Binding) ||
		exprReferencesVariable(search.Limit, search.Binding)
	groups := make([]searchGroup, 0)
	rowGroups := make([]int, len(rows))
	for rowOrder, r := range rows {
		context := searchContext(r, search, includeBinding)
		group := 0
		for ; group < len(groups); group++ {
			if sameSearchContext(groups[group].context, context) {
				break
			}
		}
		if group == len(groups) {
			groups = append(groups, searchGroup{context: context, first: r})
		}
		rowGroups[rowOrder] = group
	}
	// Search once per correlated input context, then intersect the ranked hits
	// with the nodes/relationships produced by MATCH. Re-running a global index
	// query for every candidate made SEARCH quadratic in the candidate count.
	for group := range groups {
		r := groups[group].first
		entity := r[search.Binding]
		if entity == nil || limit == 0 {
			groups[group].hits = map[searchEntityID]searchHit{}
			continue
		}
		query, err := evalExpr(r, ctx, search.Query)
		if err != nil {
			return nil, err
		}
		if query == nil {
			continue // nothing is like it
		}
		if search.Kind == "VECTOR" {
			index, _ := g.IndexCatalog().Vector(indexName)
			if _, _, invalid := checkQueryVector(index, query); invalid != nil {
				return nil, invalid
			}
		}
		groupSkip, err := searchBoundInt(ctx, []row{r}, search.Skip, "SEARCH SKIP")
		if err != nil {
			return nil, err
		}
		groupLimit, err := searchBoundInt(ctx, []row{r}, search.Limit, "SEARCH LIMIT")
		if err != nil {
			return nil, err
		}
		if groupLimit > 1<<31-1 {
			return nil, fmt.Errorf("cypher: SEARCH LIMIT must not exceed 2147483647")
		}
		if groupSkip > int(^uint(0)>>1)-groupLimit {
			return nil, fmt.Errorf("cypher: SEARCH window is too large")
		}
		k := searchCandidateLimit(g, entity, groupSkip, groupLimit)
		args, resultKey, err := searchArgs(entity, search, indexName, query, k, ctx, r)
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
		if search.Where != nil {
			filtered := hits[:0]
			for _, hit := range hits {
				candidate := hit[resultKey]
				wr := cloneRow(hit)
				if search.Kind == "VECTOR" {
					candidate = vectorSearchFilterEntity(candidate, vectorFilterProperties)
				}
				wr[search.Binding] = candidate
				v, err := evalExpr(wr, ctx, search.Where)
				if err != nil {
					return nil, err
				}
				ok, err := boolVal(v)
				if err != nil {
					return nil, err
				}
				if ok {
					filtered = append(filtered, hit)
				}
			}
			hits = filtered
		}
		if groupSkip >= len(hits) {
			hits = nil
		} else if groupSkip > 0 {
			hits = hits[groupSkip:]
		}
		if len(hits) > groupLimit {
			hits = hits[:groupLimit]
		}
		groups[group].hits = make(map[searchEntityID]searchHit, len(hits))
		for rank, hit := range hits {
			id, ok := searchEntityKey(hit[resultKey])
			if ok {
				groups[group].hits[id] = searchHit{rank: rank, score: hit["score"]}
			}
		}
	}
	ranked := make([]rankedRow, 0, len(rows))
	for rowOrder, r := range rows {
		group := rowGroups[rowOrder]
		entity := r[search.Binding]
		if entity == nil {
			// OPTIONAL MATCH preserves its null row when SEARCH has no entity to
			// search. A score alias is also null, matching optional semantics.
			nr := cloneRow(r)
			if search.ScoreAlias != "" {
				nr[search.ScoreAlias] = nil
			}
			ranked = append(ranked, rankedRow{row: nr, group: group, rank: int(^uint(0) >> 1), order: rowOrder})
			continue
		}
		id, ok := searchEntityKey(entity)
		if !ok {
			return nil, fmt.Errorf("cypher: SEARCH binding %q is not a node or relationship", search.Binding)
		}
		hit, matched := groups[group].hits[id]
		if !matched {
			continue
		}
		nr := cloneRow(r)
		if search.ScoreAlias != "" {
			nr[search.ScoreAlias] = hit.score
		}
		ranked = append(ranked, rankedRow{row: nr, group: group, rank: hit.rank, order: rowOrder})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].group != ranked[j].group {
			return ranked[i].group < ranked[j].group
		}
		if ranked[i].rank != ranked[j].rank {
			return ranked[i].rank < ranked[j].rank
		}
		return ranked[i].order < ranked[j].order
	})
	out := make([]row, len(ranked))
	for i := range ranked {
		out[i] = ranked[i].row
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

func searchContext(r row, search *SearchClause, includeBinding bool) row {
	context := make(row, len(r))
	for key, value := range r {
		if (!includeBinding && key == search.Binding) || key == search.ScoreAlias {
			continue
		}
		context[key] = value
	}
	return context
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

func sameSearchContext(a, b row) bool {
	if len(a) != len(b) {
		return false
	}
	for key, left := range a {
		right, ok := b[key]
		if !ok || !reflect.DeepEqual(left, right) {
			return false
		}
	}
	return true
}

func searchCandidateLimit(g *graph.Graph, entity any, skip, limit int) int {
	count := g.NodeCount()
	if _, ok := entity.(*graph.Relationship); ok {
		count = g.RelCount()
	}
	if count < 1 {
		count = 1
	}
	if skip > int(^uint(0)>>1)-limit || skip+limit > int(^uint(0)>>1)-count {
		return int(^uint(0) >> 1)
	}
	return count + skip + limit
}

func searchBoundInt(ctx *EvalCtx, rows []row, expr Expr, name string) (int, error) {
	if expr == nil {
		if name == "SEARCH SKIP" {
			return 0, nil
		}
		return 0, fmt.Errorf("cypher: %s is required", name)
	}
	var base row
	if len(rows) > 0 {
		base = rows[0]
	}
	v, err := evalExpr(base, ctx, expr)
	if err != nil {
		return 0, err
	}
	i, ok := v.(int64)
	if !ok || i < 0 || uint64(i) > uint64(^uint(0)>>1) {
		return 0, fmt.Errorf("cypher: %s must evaluate to a non-negative integer", name)
	}
	return int(i), nil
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

func sameEntity(a, b any) bool {
	switch left := a.(type) {
	case *graph.Node:
		right, ok := b.(*graph.Node)
		return ok && left != nil && right != nil && left.ID == right.ID
	case *graph.Relationship:
		right, ok := b.(*graph.Relationship)
		return ok && left != nil && right != nil && left.ID == right.ID
	default:
		return false
	}
}
