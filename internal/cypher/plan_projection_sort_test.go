package cypher

import "testing"

func TestSortProjectedUsesOrderedPrefixGroups(t *testing.T) {
	order := &OrderClause{Items: []OrderItem{{Expr: VarExpr{Name: "key"}}, {Expr: VarExpr{Name: "suffix"}}}}
	rows := []projRow{
		{src: row{"key": int64(1), "suffix": int64(3)}},
		{src: row{"key": int64(1), "suffix": int64(1)}},
		{src: row{"key": int64(2), "suffix": int64(2)}},
		{src: row{"key": int64(2), "suffix": int64(1)}},
	}
	if err := sortProjected(NewEvalCtx(nil, nil), rows, Projection{Order: order}, nil, 0); err != nil {
		t.Fatal(err)
	}
	want := [][2]int64{{1, 1}, {1, 3}, {2, 1}, {2, 2}}
	for index, expected := range want {
		if got := [2]int64{rows[index].src["key"].(int64), rows[index].src["suffix"].(int64)}; got != expected {
			t.Fatalf("ordered-prefix row %d = %v, want %v", index, got, expected)
		}
	}
}

func TestSortProjectedFallsBackWhenLeadingPrefixIsNotOrdered(t *testing.T) {
	order := &OrderClause{Items: []OrderItem{{Expr: VarExpr{Name: "key"}}, {Expr: VarExpr{Name: "suffix"}}}}
	rows := []projRow{
		{src: row{"key": int64(2), "suffix": int64(1)}},
		{src: row{"key": int64(1), "suffix": int64(2)}},
		{src: row{"key": int64(1), "suffix": int64(1)}},
	}
	if err := sortProjected(NewEvalCtx(nil, nil), rows, Projection{Order: order}, nil, 0); err != nil {
		t.Fatal(err)
	}
	want := [][2]int64{{1, 1}, {1, 2}, {2, 1}}
	for index, expected := range want {
		if got := [2]int64{rows[index].src["key"].(int64), rows[index].src["suffix"].(int64)}; got != expected {
			t.Fatalf("fallback row %d = %v, want %v", index, got, expected)
		}
	}
}

func TestReturnProjectionNeedsSortOnlyWithoutAnExistingOrderSource(t *testing.T) {
	orderedQuery := mustParseT(t, `MATCH (n) RETURN n.age ORDER BY n.age`)
	orderedReturn := orderedQuery.Clauses[len(orderedQuery.Clauses)-1]
	unorderedQuery := mustParseT(t, `MATCH (n) RETURN n.age`)
	unorderedReturn := unorderedQuery.Clauses[len(unorderedQuery.Clauses)-1]

	for _, test := range []struct {
		name              string
		clause            Clause
		rangeOrder        *IndexOrder
		orderedProjection []string
		want              bool
	}{
		{name: "needs sort", clause: orderedReturn, want: true},
		{name: "no order clause", clause: unorderedReturn, want: false},
		{name: "range index supplies order", clause: orderedReturn, rangeOrder: &IndexOrder{Variable: "n", Property: "age"}, want: false},
		{name: "early-stop range order", clause: orderedReturn, rangeOrder: &IndexOrder{Variable: "n", Property: "age", EarlyStopAfter: 2}, want: false},
		{name: "prior projection supplies order", clause: orderedReturn, orderedProjection: []string{"n.age ASC"}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := returnProjectionNeedsSort(test.clause, test.rangeOrder, test.orderedProjection, nil); got != test.want {
				t.Fatalf("returnProjectionNeedsSort() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestPartialTopRequiresPlannerProvenRangeAndNodeIDOrder(t *testing.T) {
	query := mustParseT(t, `WITH a,b ORDER BY a.age, id(a), id(b) LIMIT 2 RETURN a`)
	with := query.Clauses[0]
	order := &IndexOrder{
		Variable: "a", Property: "age",
		NodeIDOrder: []IndexOrderTieBreaker{{Variable: "a"}, {Variable: "b"}},
	}
	if !partialTopFromRangeNodeIDOrder(with, order, nil) {
		t.Fatal("planner-proven range order with node-ID tie-breakers did not select PartialTop")
	}
	for name, test := range map[string]struct {
		clause Clause
		order  *IndexOrder
		want   bool
	}{
		"no range order":          {clause: with},
		"no node-ID tie-breakers": {clause: with, order: &IndexOrder{Variable: "a", Property: "age"}},
		"ordinary property sort": {
			clause: mustParseT(t, `WITH a,b ORDER BY a.age, b.age LIMIT 2 RETURN a`).Clauses[0],
			order:  order,
		},
		"skip and limit use a bounded partial top": {
			clause: mustParseT(t, `WITH a,b ORDER BY a.age, id(a), id(b) SKIP 1 LIMIT 2 RETURN a`).Clauses[0],
			order:  order,
			want:   true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := partialTopFromRangeNodeIDOrder(test.clause, test.order, nil); got != test.want {
				t.Fatalf("PartialTop selection = %t, want %t", got, test.want)
			}
		})
	}
}

func TestPartialTopAcceptsRelationshipIDAsDeterministicTieBreaker(t *testing.T) {
	query := mustParseT(t, `WITH a,b,c,r ORDER BY a.age, id(a), id(b), id(c), id(r) LIMIT 2 RETURN a`)
	with, ok := query.Clauses[0].(WithClause)
	if !ok {
		t.Fatalf("first clause = %T, want WITH", query.Clauses[0])
	}
	order := &IndexOrder{
		Variable: "a", Property: "age",
		NodeIDOrder: []IndexOrderTieBreaker{
			{Variable: "a"}, {Variable: "b"}, {Variable: "c"}, {Variable: "r", Relationship: true},
		},
	}
	if !partialTopFromRangeNodeIDOrder(with, order, nil) {
		t.Fatal("planner-proven relationship-ID tie-break order did not select PartialTop")
	}
	order.NodeIDOrder[len(order.NodeIDOrder)-1].Variable = "x"
	if partialTopFromRangeNodeIDOrder(with, order, nil) {
		t.Fatal("unbound entity ID tie-breaker was accepted as planner-proven")
	}
}

func TestPartialTopAcceptsNonIndexedSecondaryKeys(t *testing.T) {
	query := mustParseT(t, `WITH n ORDER BY n.age, n.score DESC LIMIT 2 RETURN n`)
	order := &IndexOrder{
		Variable: "n", Property: "age", Properties: []string{"age"},
		Directions: []bool{false}, PartialTop: true,
	}
	clause := query.Clauses[0]
	if !projectionHasPartialRangeOrder(clause, order, nil) {
		t.Fatal("range-index leading key with a non-indexed secondary key was not recognized as partial order")
	}
	if !projectionOrderProvidedByRangeIndex(clause, order) {
		t.Fatal("planner did not accept PartialTop as completing the index-provided order prefix")
	}
	if !partialTopFromRangeOrder(clause, order, nil) {
		t.Fatal("WITH LIMIT over an index-provided prefix did not select PartialTop")
	}

	for name, candidate := range map[string]*IndexOrder{
		"missing partial-order proof": {Variable: "n", Property: "age", Properties: []string{"age"}, Directions: []bool{false}},
		"different leading key":       {Variable: "n", Property: "other", Properties: []string{"other"}, Directions: []bool{false}, PartialTop: true},
	} {
		t.Run(name, func(t *testing.T) {
			if projectionHasPartialRangeOrder(clause, candidate, nil) {
				t.Fatalf("unproven order prefix accepted: %#v", candidate)
			}
		})
	}
}

func TestPartialTopProfileMeasurementsDoNotLeakIntoSubqueryBranch(t *testing.T) {
	partialTop := func(rows, inputRows int64) map[string]any {
		return map[string]any{
			"operatorType":            "PartialTop",
			"__gqlProfileClauseIndex": 0,
			"__gqlProfileTopWindow":   int64(5),
			"rows":                    rows,
			"children":                []any{map[string]any{"operatorType": "Projection", "rows": inputRows}},
		}
	}
	left, right := partialTop(9, 8), partialTop(7, 6)
	apply := map[string]any{"operatorType": "Apply", "children": []any{left, right}}

	applyPartialTopProfileWindows(apply, []OperatorMeasurement{{
		OrderedTopRows: 3,
		ProjectionRows: 5,
		TimeMicros:     8,
	}})

	if left["rows"] != int64(3) || left["children"].([]any)[0].(map[string]any)["rows"] != int64(5) {
		t.Fatalf("outer PartialTop PROFILE = %#v; want 3 rows over a measured 5-row Projection", left)
	}
	if right["rows"] != int64(7) || right["children"].([]any)[0].(map[string]any)["rows"] != int64(6) {
		t.Fatalf("subquery PartialTop was overwritten by outer measurements: %#v", right)
	}
}

func TestPartialTopProfileMapsMeasuredNodeIndexAccess(t *testing.T) {
	seek := map[string]any{"operatorType": "NodeIndexSeekByRange"}
	partialTop := map[string]any{
		"operatorType":            "PartialTop",
		"__gqlProfileClauseIndex": 1,
		"__gqlProfileTopWindow":   int64(3),
		"children": []any{map[string]any{
			"operatorType": "Projection",
			"children":     []any{seek},
		}},
	}
	measurements := []OperatorMeasurement{
		{
			Rows:   4,
			DBHits: 6,
			MatchPatternHits: []MatchPatternHits{{
				NodeRows: 4,
				NodeScan: 6,
			}},
		},
		{ProjectionRows: 4, OrderedTopRows: 3},
	}

	applyPartialTopProfileWindows(partialTop, measurements)

	if seek["rows"] != int64(4) || seek["dbHits"] != int64(6) {
		t.Fatalf("PartialTop source seek PROFILE = %#v; want four measured rows and six measured hits", seek)
	}
}
