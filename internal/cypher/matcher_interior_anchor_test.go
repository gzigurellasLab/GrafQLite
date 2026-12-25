package cypher

import (
	"errors"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestInteriorRuntimeBranchOrderUsesProfileOperatorEstimates(t *testing.T) {
	query := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	anchors := []int{2, 4}
	operator := func(index int, typ string, estimate float64) map[string]any {
		return map[string]any{
			"operatorType":                  "Expand(All)",
			"__gqlProfileRelationshipIndex": index,
			"estimatedRows":                 estimate,
			"args":                          map[string]any{"Details": "(x)-[:" + typ + "]->(y)"},
		}
	}
	linearPlan := func(operators ...map[string]any) map[string]any {
		for index := len(operators) - 2; index >= 0; index-- {
			operators[index]["children"] = []any{operators[index+1]}
		}
		return map[string]any{"operatorType": "ProduceResults", "children": []any{operators[0]}}
	}
	plan := linearPlan(operator(1, "S", 0.0327), operator(5, "R", 0.01308))
	if rightFirst, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); !ok || rightFirst {
		t.Fatalf("lower suffix endpoint estimate should select prefix-first: rightFirst=%t found=%t", rightFirst, ok)
	}
	plan = linearPlan(operator(1, "S", 0.0001512722), operator(5, "R", 0.0005042406))
	if rightFirst, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); !ok || !rightFirst {
		t.Fatalf("lower prefix endpoint estimate should select suffix-first: rightFirst=%t found=%t", rightFirst, ok)
	}
	plan = linearPlan(operator(5, "R", 0.9), operator(1, "S", 0.1))
	if rightFirst, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); !ok || !rightFirst {
		t.Fatalf("lower suffix endpoint estimate should select suffix-first: rightFirst=%t found=%t", rightFirst, ok)
	}
	plan = linearPlan(operator(1, "S2", 1), operator(5, "R", 2))
	if _, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); ok {
		t.Fatal("plan operators with a relationship-type prefix collision matched the pattern")
	}
}

func TestInteriorRuntimeBranchOrderUsesEndpointEstimatesForLongerPaths(t *testing.T) {
	query := mustParseT(t, `MATCH (:Start)-[:S]->(:X)-[:P]->(a:A)-[:M]->(b:B)-[:R]->(:Y)-[:T]->(:Target) RETURN a`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	anchors := []int{4, 6}
	operator := func(index int, typ string, estimate float64) map[string]any {
		return map[string]any{
			"operatorType":                  "Expand(All)",
			"__gqlProfileRelationshipIndex": index,
			"estimatedRows":                 estimate,
			"args":                          map[string]any{"Details": "(x)-[:" + typ + "]->(y)"},
		}
	}
	plan := map[string]any{"operatorType": "ProduceResults", "children": []any{
		operator(1, "S", 0.1), operator(3, "P", 100), operator(7, "R", 0.0001), operator(9, "T", 0.2),
	}}
	if rightFirst, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); !ok || !rightFirst {
		t.Fatalf("lower suffix endpoint estimate should select suffix-first for longer path: rightFirst=%t found=%t", rightFirst, ok)
	}
	plan = map[string]any{"operatorType": "ProduceResults", "children": []any{
		operator(1, "S", 0.3), operator(3, "P", 0.0001), operator(7, "R", 100), operator(9, "T", 0.2),
	}}
	if rightFirst, ok := interiorRuntimeRightFirstFromPlan(plan, pattern, anchors); !ok || rightFirst {
		t.Fatalf("higher suffix endpoint estimate should select prefix-first for longer path: rightFirst=%t found=%t", rightFirst, ok)
	}

	g := graph.New()
	aID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundQuery := mustParseT(t, `MATCH (:Start)-[:S]->(:X)-[:P]->(a:A)-[:M]->(b:B)-[:R]->(:Y)-[:T]->(:Target) RETURN a`)
	boundClause := boundQuery.Clauses[0].(MatchClause)
	boundPattern := boundClause.Patterns[0]
	profileOperators := []map[string]any{
		operator(1, "S", 0.1), operator(3, "P", 100), operator(7, "R", 0.0001), operator(9, "T", 0.2),
	}
	profilePlan := map[string]any{"operatorType": "ProduceResults", "children": profileOperators}
	profileParams := Params{profilePlanForMatchExecutionParam: profilePlan}
	if rightFirst, ok := runtimeInteriorPrefixFirst(g, profileParams, boundClause, boundPattern, row{
		"a": g.Node(aID), "b": g.Node(bID),
	}); !ok || !rightFirst {
		t.Fatalf("runtime selector did not follow endpoint estimates for longer bound-interior path: rightFirst=%t found=%t", rightFirst, ok)
	}
}

func TestLongInteriorProfilePlanSelectsTaggedEndpointExpansions(t *testing.T) {
	g := graph.New()
	anchorAID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	anchorBID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 3; index++ {
		start, err := g.AddNode([]string{"Start"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		middle, err := g.AddNode([]string{"X"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("S", start, middle, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("P", middle, anchorAID, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.AddRel("M", anchorAID, anchorBID, nil); err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode([]string{"Y"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("R", anchorBID, end, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("T", end, target, nil); err != nil {
		t.Fatal(err)
	}

	query := mustParseT(t, `PROFILE MATCH (a:A), (b:B)
		OPTIONAL MATCH (:Start)-[:S]->(:X)-[:P]->(a:A)-[:M]->(b:B)-[:R]->(:Y)-[:T]->(:Target)
		RETURN count(*) AS paths`)
	planned := optimizeQuery(g, query, nil)
	plan := describeQueryProfilePlan(g, planned, nil)
	var optional MatchClause
	var path Pattern
	for _, clause := range planned.Clauses {
		match, ok := clause.(MatchClause)
		if !ok || !match.Optional {
			continue
		}
		for _, candidate := range match.Patterns {
			if len(candidate.Elements) == 11 {
				optional, path = match, candidate
				break
			}
		}
	}
	if len(path.Elements) != 11 {
		t.Fatalf("planned query lost the five-edge optional path: %#v", planned.Clauses)
	}
	input := row{"a": g.Node(anchorAID), "b": g.Node(anchorBID)}
	wantRightFirst, found := interiorRuntimeRightFirstFromPlan(plan, path, []int{4, 6})
	if !found {
		t.Fatalf("profile plan omitted tagged endpoint Expand(All) estimates: %#v", plan)
	}
	gotRightFirst, selected := runtimeInteriorPrefixFirst(g, Params{profilePlanForMatchExecutionParam: plan}, optional, path, input)
	if !selected || gotRightFirst != wantRightFirst {
		t.Fatalf("runtime branch order = %t/%t, endpoint-plan order = %t/%t", gotRightFirst, selected, wantRightFirst, found)
	}
	result, err := Exec(g, query)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("long interior PROFILE rows=%#v err=%v, want one aggregate row with three paths", result.Rows, err)
	}
}

type optionalInteriorCancelAfter struct {
	checks int
	after  int
}

func (p *optionalInteriorCancelAfter) IsCancelled() bool {
	p.checks++
	return p.checks > p.after
}

type invalidMatcherPatternElem struct{}

func (invalidMatcherPatternElem) isElem() {}

func TestFixedPathInteriorMatcherGuards(t *testing.T) {
	g := graph.New()
	anchorID, err := g.AddNode([]string{"N"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	input := row{"a": g.Node(anchorID)}
	base := Pattern{Elements: []PatternElem{
		NodeElem{}, RelElem{}, NodeElem{Var: "a"}, RelElem{}, NodeElem{},
	}}
	clone := func(pattern Pattern) Pattern {
		pattern.Elements = append([]PatternElem(nil), pattern.Elements...)
		return pattern
	}
	guarded := []struct {
		name    string
		pattern Pattern
	}{
		{"path variable", func() Pattern { p := clone(base); p.PathVar = "p"; return p }()},
		{"path mode", func() Pattern { p := clone(base); p.PathMode = "TRAIL"; return p }()},
		{"path selector", func() Pattern { p := clone(base); p.PathSelector = "SHORTEST"; return p }()},
		{"path selector count", func() Pattern { p := clone(base); p.PathSelectorCount = 1; return p }()},
		{"path selector expression", func() Pattern { p := clone(base); p.PathSelectorCountExpr = LitExpr{Val: int64(1)}; return p }()},
		{"prefix", func() Pattern { p := clone(base); p.Prefix = &Pattern{}; return p }()},
		{"quantified", func() Pattern { p := clone(base); p.Quantified = &QuantifiedPattern{}; return p }()},
		{"whole-pattern predicate", func() Pattern { p := clone(base); p.Where = LitExpr{Val: true}; return p }()},
		{"too few elements", Pattern{Elements: base.Elements[:3]}},
		{"even number of elements", Pattern{Elements: base.Elements[:4]}},
		{"malformed node element", func() Pattern { p := clone(base); p.Elements[0] = invalidMatcherPatternElem{}; return p }()},
		{"dynamic node labels", func() Pattern {
			p := clone(base)
			p.Elements[0] = NodeElem{DynamicLabels: []Expr{LitExpr{Val: "N"}}}
			return p
		}()},
		{"node label expression", func() Pattern {
			p := clone(base)
			p.Elements[0] = NodeElem{LabelExpr: &LabelExpr{Op: "name", Name: "N"}}
			return p
		}()},
		{"computed node property", func() Pattern {
			p := clone(base)
			p.Elements[0] = NodeElem{Props: map[string]Expr{"id": VarExpr{Name: "outer"}}}
			return p
		}()},
		{"node predicate", func() Pattern { p := clone(base); p.Elements[0] = NodeElem{Where: LitExpr{Val: true}}; return p }()},
		{"malformed relationship element", func() Pattern { p := clone(base); p.Elements[1] = invalidMatcherPatternElem{}; return p }()},
		{"variable-length relationship", func() Pattern { p := clone(base); p.Elements[1] = RelElem{VarLength: true}; return p }()},
		{"dynamic relationship types", func() Pattern {
			p := clone(base)
			p.Elements[1] = RelElem{DynamicTypes: []Expr{LitExpr{Val: "R"}}}
			return p
		}()},
		{"computed relationship property", func() Pattern {
			p := clone(base)
			p.Elements[1] = RelElem{Props: map[string]Expr{"weight": VarExpr{Name: "outer"}}}
			return p
		}()},
		{"relationship predicate", func() Pattern { p := clone(base); p.Elements[1] = RelElem{Where: LitExpr{Val: true}}; return p }()},
	}
	for _, test := range guarded {
		t.Run(test.name, func(t *testing.T) {
			frames, handled, err := matchFromBoundInteriorFixedNode(g, NewEvalCtx(g, nil), []row{input}, test.pattern)
			if err != nil || handled || frames != nil {
				t.Fatalf("guard result = frames %#v, handled %t, err %v; want unhandled", frames, handled, err)
			}
		})
	}
	for _, test := range []struct {
		name string
		rows []row
	}{
		{"no input rows", nil},
		{"no bound interior node", []row{{}}},
		{"mixed bound and unbound rows", []row{input, {}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			frames, handled, err := matchFromBoundInteriorFixedNode(g, NewEvalCtx(g, nil), test.rows, base)
			if err != nil || handled || frames != nil {
				t.Fatalf("guard result = frames %#v, handled %t, err %v; want unhandled", frames, handled, err)
			}
		})
	}
	anonymousInterior := Pattern{Elements: []PatternElem{
		NodeElem{}, RelElem{}, NodeElem{}, RelElem{}, NodeElem{Var: "a"}, RelElem{}, NodeElem{},
	}}
	if frames, handled, err := matchFromBoundInteriorFixedNode(g, NewEvalCtx(g, nil), []row{input}, anonymousInterior); err != nil || !handled || len(frames) != 0 {
		t.Fatalf("anonymous interior node should be skipped while selecting a bound anchor: frames=%#v handled=%t err=%v", frames, handled, err)
	}
}

func TestFixedPathMatchingFromBoundInteriorNodePreservesRelationshipUniqueness(t *testing.T) {
	g := graph.New()
	left, err := g.AddNode([]string{"N"}, graph.Properties{"name": "left"})
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := g.AddNode([]string{"N"}, graph.Properties{"name": "anchor"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("R", left, anchor, nil); err != nil {
		t.Fatal(err)
	}

	parsed := mustParseT(t, `MATCH (x:N)-[:R]-(b:N)-[:R]-(y:N) RETURN x, b, y`)
	clause := parsed.Clauses[0].(MatchClause)
	input := row{"b": g.Node(anchor)}
	ctx := NewEvalCtx(g, nil)
	frames, handled, err := matchFromBoundInteriorFixedNode(g, ctx, []row{input}, clause.Patterns[0])
	if err != nil {
		t.Fatal(err)
	}
	if !handled {
		t.Fatal("fixed path with a bound interior node was not handled by the anchored matcher")
	}
	if len(frames) != 0 {
		t.Fatalf("anchored matcher reused one relationship on both path arms: %#v", frames)
	}
}

func TestFixedPathMatchingFromBoundInteriorNodeReducesMeasuredWork(t *testing.T) {
	g := graph.New()
	root, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := g.AddNode([]string{"A"}, graph.Properties{"name": "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.AddNode([]string{"B"}, graph.Properties{"name": "b"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("S", root, a, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("M", a, b, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("R", b, target, nil); err != nil {
		t.Fatal(err)
	}
	for range 32 {
		if _, err := g.AddNode([]string{"Decoy"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	parsed := mustParseT(t, `MATCH ()-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a, b`)
	pattern := parsed.Clauses[0].(MatchClause).Patterns[0]
	input := row{"a": g.Node(a)}

	var anchoredHits atomic.Int64
	anchoredCtx := NewEvalCtx(g, nil)
	anchoredCtx.dbHits = &anchoredHits
	anchored, err := matchPattern(g, anchoredCtx, []row{input}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(anchored) != 1 || len(anchored[0].path) != 7 {
		t.Fatalf("anchored result = %#v, want one complete seven-element path", anchored)
	}

	var generalHits atomic.Int64
	generalCtx := NewEvalCtx(g, nil)
	generalCtx.dbHits = &generalHits
	generalCtx.matchingInteriorFixedPattern = true
	general, err := matchPattern(g, generalCtx, []row{input}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(general) != len(anchored) || generalHits.Load() <= anchoredHits.Load() {
		t.Fatalf("measured work/result mismatch: anchored rows=%d hits=%d, general rows=%d hits=%d", len(anchored), anchoredHits.Load(), len(general), generalHits.Load())
	}

	var profileHits atomic.Int64
	profileCtx := NewEvalCtx(g, Params{
		profileMeasurementsParam: true,
		profileDBHitsParam:       &profileHits,
	})
	profileCtx.matchingInteriorFixedPattern = true
	profiled, err := matchPattern(g, profileCtx, []row{input}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(profiled) != len(general) || profileHits.Load() != generalHits.Load() {
		t.Fatalf("PROFILE did not measure the plan-shaped traversal: rows=%d hits=%d; general traversal rows=%d hits=%d", len(profiled), profileHits.Load(), len(general), generalHits.Load())
	}
}

func TestExpandRelReusesBoundEndpointAndSkipsInvalidBindings(t *testing.T) {
	for _, test := range []struct {
		name       string
		binding    any
		deleted    bool
		wantFrames int
		wantDBHits int64
	}{
		{name: "matching node", wantFrames: 1, wantDBHits: 2},
		{name: "different node", wantFrames: 0, wantDBHits: 1},
		{name: "non-node binding", binding: "not a node", wantFrames: 0, wantDBHits: 13},
		{name: "nil node binding", binding: (*graph.Node)(nil), wantFrames: 0, wantDBHits: 13},
		{name: "deleted matching node", deleted: true, wantFrames: 0, wantDBHits: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := graph.New()
			start, err := g.AddNode([]string{"Start"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			end, err := g.AddNode([]string{"End"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			other, err := g.AddNode([]string{"Other"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("R", start, end, nil); err != nil {
				t.Fatal(err)
			}
			for index := 0; index < 12; index++ {
				noise, err := g.AddNode([]string{"Noise"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("R", start, noise, nil); err != nil {
					t.Fatal(err)
				}
			}
			endNode := g.Node(end)
			if test.deleted {
				endNode.Deleted = true
			}
			binding := test.binding
			if test.name == "matching node" || test.deleted {
				binding = endNode
			}
			if test.name == "different node" {
				binding = g.Node(other)
			}

			query := mustParseT(t, `MATCH (a:Start)-[:R]->(b:End) RETURN b`)
			pattern := query.Clauses[0].(MatchClause).Patterns[0]
			ctx := NewEvalCtx(g, nil)
			ctx.dbHits = &atomic.Int64{}
			ctx.matchPatternHits = &MatchPatternHits{}
			frames, err := matchPattern(g, ctx, []row{{"a": g.Node(start), "b": binding}}, pattern)
			if err != nil {
				t.Fatal(err)
			}
			if len(frames) != test.wantFrames {
				t.Fatalf("bound-endpoint matches = %d, want %d", len(frames), test.wantFrames)
			}
			measurement := ctx.matchPatternHits.RelationshipExpansions[1]
			wantRows := int64(test.wantFrames)
			if measurement.Rows != wantRows || measurement.DBHits != test.wantDBHits {
				t.Fatalf("bound-endpoint expansion = %#v, want rows=%d and %d index/relationship reads", measurement, wantRows, test.wantDBHits)
			}
		})
	}
}

func TestExpandRelMeasuresDistinctBoundPairsAndRelationshipCandidates(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		name := "unique pairs"
		if parallel {
			name = "parallel relationship candidate"
		}
		t.Run(name, func(t *testing.T) {
			g := graph.New()
			priorRoot, err := g.AddNode([]string{"PriorRoot"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var rows []row
			for index := range 4 {
				startID, err := g.AddNode([]string{"Start"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				endID, err := g.AddNode([]string{"End"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if index < 2 {
					if _, err := g.AddRel("Prior", priorRoot, startID, nil); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := g.AddRel("R", startID, endID, nil); err != nil {
					t.Fatal(err)
				}
				if parallel && index == 0 {
					if _, err := g.AddRel("R", startID, endID, nil); err != nil {
						t.Fatal(err)
					}
				}
				input := row{"a": g.Node(startID), "b": g.Node(endID)}
				rows = append(rows, input, input)
			}
			query := mustParseT(t, `MATCH (a:Start)-[:R]->(b:End) RETURN b`)
			ctx := NewEvalCtx(g, nil)
			ctx.dbHits = &atomic.Int64{}
			ctx.matchPatternHits = &MatchPatternHits{}
			frames, err := matchPattern(g, ctx, rows, query.Clauses[0].(MatchClause).Patterns[0])
			if err != nil {
				t.Fatal(err)
			}
			measurement := ctx.matchPatternHits.RelationshipExpansions[1]
			wantRelations, wantRows, wantHits := int64(4), int64(8), int64(16)
			if parallel {
				wantRelations, wantRows, wantHits = 5, 10, 18
			}
			if int64(len(frames)) != wantRows || measurement.InputRows != 8 || measurement.DistinctBoundPairs != 4 ||
				measurement.DistinctBoundPairRelations != wantRelations ||
				measurement.DistinctBoundPairsWithPriorRelationshipGroups != 2 ||
				measurement.DistinctInputNodesWithPriorRelationshipGroups != 2 || measurement.DBHits != wantHits {
				t.Fatalf("bound-pair measurement = %#v frames=%d, want input=8 pairs=4 candidate-relationships=%d raw-hits=%d frames=%d",
					measurement, len(frames), wantRelations, wantHits, wantRows)
			}
			frames, err = matchPattern(g, ctx, rows, query.Clauses[0].(MatchClause).Patterns[0])
			if err != nil {
				t.Fatal(err)
			}
			repeated := ctx.matchPatternHits.RelationshipExpansions[1]
			if int64(len(frames)) != wantRows || repeated.DistinctBoundPairs != 4 ||
				repeated.DistinctBoundPairRelations != wantRelations ||
				repeated.DistinctBoundPairsWithPriorRelationshipGroups != 2 ||
				repeated.DistinctInputNodesWithPriorRelationshipGroups != 4 {
				t.Fatalf("repeated bound-pair measurement = %#v frames=%d, want the same four distinct pairs and candidates",
					repeated, len(frames))
			}
		})
	}
}

func TestFixedPathMatchingFromBoundInteriorNodePreservesIncomingDirections(t *testing.T) {
	g := graph.New()
	root, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := g.AddNode([]string{"A"}, graph.Properties{"name": "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.AddNode([]string{"B"}, graph.Properties{"name": "b"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typeName string
		from     uint64
		to       uint64
	}{{"S", root, a}, {"M", a, b}, {"R", b, target}} {
		if _, err := g.AddRel(relationship.typeName, relationship.from, relationship.to, nil); err != nil {
			t.Fatal(err)
		}
	}
	query := `MATCH (a:A), (b:B) MATCH (:Target)<-[:R]-(b:B)<-[:M]-(a:A)<-[:S]-(:Root) RETURN a.name, b.name`
	result, err := Exec(g, mustParseT(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 {
		t.Fatalf("incoming interior-anchored path produced %d rows, want one: %#v", len(result.Rows), result.Rows)
	}
	if result.Rows[0][0] != "a" || result.Rows[0][1] != "b" {
		t.Fatalf("incoming path values = %#v, want [a b] for nodes %d and %d", result.Rows[0], a, b)
	}
}

func TestFixedPathMatchingFromBoundInteriorNodeSupportsLiteralAndParameterMaps(t *testing.T) {
	g := graph.New()
	root, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := g.AddNode([]string{"A"}, graph.Properties{"active": true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typeName string
		from     uint64
		to       uint64
		props    graph.Properties
	}{{"S", root, a, graph.Properties{"weight": int64(2)}}, {"M", a, b, graph.Properties{"kind": "middle"}}, {"R", b, target, nil}} {
		if _, err := g.AddRel(relationship.typeName, relationship.from, relationship.to, relationship.props); err != nil {
			t.Fatal(err)
		}
	}
	parsed := mustParseT(t, `MATCH ()-[r:S {weight: $weight}]->(a:A {active: true})-[:M {kind: "middle"}]->(b:B)-[:R]->(:Target) RETURN a, b`)
	pattern := parsed.Clauses[0].(MatchClause).Patterns[0]
	ctx := NewEvalCtx(g, Params{"weight": int64(2)})
	frames, handled, err := matchFromBoundInteriorFixedNode(g, ctx, []row{{"a": g.Node(a), "b": g.Node(b)}}, pattern)
	if err != nil || !handled || len(frames) != 1 || len(frames[0].path) != 7 {
		t.Fatalf("literal/parameter property-map match = frames:%#v handled:%t err:%v; want one complete anchored path", frames, handled, err)
	}
}

func TestFixedPathMatchingFromBoundInteriorNodeFallsBackForPredicates(t *testing.T) {
	g := graph.New()
	parsed := mustParseT(t, `MATCH (x:N)-[r:R WHERE r.weight > 1]->(b:N)-[:R]->(y:N) RETURN x, b, y`)
	clause := parsed.Clauses[0].(MatchClause)
	input := row{"b": &graph.Node{ID: 1}}
	frames, handled, err := matchFromBoundInteriorFixedNode(g, NewEvalCtx(g, nil), []row{input}, clause.Patterns[0])
	if err != nil {
		t.Fatal(err)
	}
	if handled || frames != nil {
		t.Fatalf("expression-bearing pattern should use the general matcher: handled=%t frames=%#v", handled, frames)
	}
}

func TestOptionalInteriorPairExecutionGuardsAndCancellation(t *testing.T) {
	g := graph.New()
	rootID, _ := g.AddNode([]string{"Root"}, nil)
	aID, _ := g.AddNode([]string{"A"}, nil)
	bID, _ := g.AddNode([]string{"B"}, nil)
	targetID, _ := g.AddNode([]string{"Target"}, nil)
	if _, err := g.AddRel("S", rootID, aID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("M", aID, bID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("R", bID, targetID, nil); err != nil {
		t.Fatal(err)
	}
	query := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a, b`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	input := row{"a": g.Node(aID), "b": g.Node(bID)}
	dynamicLabelPattern := pattern
	dynamicLabelPattern.Elements = append([]PatternElem(nil), pattern.Elements...)
	firstNode := dynamicLabelPattern.Elements[0].(NodeElem)
	firstNode.DynamicLabels = []Expr{LitExpr{Val: "DynamicRoot"}}
	dynamicLabelPattern.Elements[0] = firstNode
	variableRelationshipPattern := pattern
	variableRelationshipPattern.Elements = append([]PatternElem(nil), pattern.Elements...)
	middleRelationship := variableRelationshipPattern.Elements[3].(RelElem)
	middleRelationship.VarLength = true
	variableRelationshipPattern.Elements[3] = middleRelationship
	call := func(candidateGraph *graph.Graph, ctx *EvalCtx, candidate Pattern, bindings row) ([]matchFrame, bool, error) {
		return matchPathThroughBoundInteriorPair(candidateGraph, ctx, bindings, candidate)
	}
	for _, test := range []struct {
		name    string
		graph   *graph.Graph
		ctx     *EvalCtx
		pattern Pattern
		input   row
	}{
		{name: "nil graph", ctx: NewEvalCtx(g, nil), pattern: pattern, input: input},
		{name: "nil context", graph: g, pattern: pattern, input: input},
		{name: "short path", graph: g, ctx: NewEvalCtx(g, nil), pattern: mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B) RETURN a`).Clauses[0].(MatchClause).Patterns[0], input: input},
		{name: "dynamic node labels", graph: g, ctx: NewEvalCtx(g, nil), pattern: dynamicLabelPattern, input: input},
		{name: "variable relationship", graph: g, ctx: NewEvalCtx(g, nil), pattern: variableRelationshipPattern, input: input},
		{name: "no adjacent bound pair", graph: g, ctx: NewEvalCtx(g, nil), pattern: pattern, input: row{"a": g.Node(aID)}},
		{name: "non-node bound value", graph: g, ctx: NewEvalCtx(g, nil), pattern: pattern, input: row{"a": "not a node", "b": g.Node(bID)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			frames, handled, err := call(test.graph, test.ctx, test.pattern, test.input)
			if err != nil || handled || frames != nil {
				t.Fatalf("ineligible case = frames:%#v handled:%t err:%v; want fallback", frames, handled, err)
			}
		})
	}

	for _, test := range []struct {
		name  string
		after int
	}{
		{name: "left branch", after: 0},
		{name: "right branch", after: 1},
		{name: "middle expansion", after: 2},
	} {
		t.Run("cancellation in "+test.name, func(t *testing.T) {
			probe := &optionalInteriorCancelAfter{after: test.after}
			ctx := NewEvalCtx(g, Params{"__gql.cancel": probe})
			if _, handled, err := call(g, ctx, pattern, input); !handled || !errors.Is(err, ErrQueryTerminated) {
				t.Fatalf("cancelled branch = handled:%t err:%v; want handled and ErrQueryTerminated", handled, err)
			}
		})
	}
}

func TestInteriorPairKeepsConservativeOrderWithEntityAccessFilter(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	aID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range []struct {
		typ      string
		from, to uint64
	}{
		{typ: "S", from: rootID, to: aID},
		{typ: "M", from: aID, to: bID},
		{typ: "R", from: bID, to: targetID},
	} {
		if _, err := g.AddRel(edge.typ, edge.from, edge.to, nil); err != nil {
			t.Fatal(err)
		}
	}
	pattern := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a, b`).Clauses[0].(MatchClause).Patterns[0]
	var visitedNodes, visitedRelationships int
	filter := EntityAccessFilter(func(kind string, _ any, _ *graph.Graph) (bool, error) {
		switch kind {
		case "NODE":
			visitedNodes++
		case "RELATIONSHIP":
			visitedRelationships++
		default:
			t.Fatalf("unexpected entity kind %q", kind)
		}
		return true, nil
	})
	ctx := NewEvalCtx(g, Params{EntityAccessFilterParam: filter})
	frames, handled, err := matchPathThroughBoundInteriorPair(g, ctx, row{"a": g.Node(aID), "b": g.Node(bID)}, pattern)
	if err != nil || !handled || len(frames) != 1 {
		t.Fatalf("filtered interior pair = frames:%#v handled:%t err:%v; want one match", frames, handled, err)
	}
	if visitedNodes == 0 || visitedRelationships == 0 {
		t.Fatalf("entity filter visits = %d nodes, %d relationships; want both entity kinds", visitedNodes, visitedRelationships)
	}

	denyTarget := EntityAccessFilter(func(kind string, entity any, _ *graph.Graph) (bool, error) {
		if kind == "NODE" {
			return entity.(*graph.Node).ID != targetID, nil
		}
		return true, nil
	})
	ctx = NewEvalCtx(g, Params{EntityAccessFilterParam: denyTarget})
	frames, handled, err = matchPathThroughBoundInteriorPair(g, ctx, row{"a": g.Node(aID), "b": g.Node(bID)}, pattern)
	if err != nil || !handled || len(frames) != 0 {
		t.Fatalf("entity-denied interior pair = frames:%#v handled:%t err:%v; want no visible match", frames, handled, err)
	}
}

func TestOptionalInteriorPairRejectsRelationshipReuse(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	aID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("S", rootID, aID, nil); err != nil {
		t.Fatal(err)
	}
	_, err = g.AddRel("R", aID, bID, nil)
	if err != nil {
		t.Fatal(err)
	}
	query := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:R]->(b:B)<-[:R]-() RETURN a, b`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	frames, handled, err := matchPathThroughBoundInteriorPair(g, NewEvalCtx(g, nil), row{"a": g.Node(aID), "b": g.Node(bID)}, pattern)
	if err != nil || !handled || len(frames) != 0 {
		t.Fatalf("relationship-reusing optional path = frames:%#v handled:%t err:%v; want no trail", frames, handled, err)
	}
	ctx := NewEvalCtx(g, nil)
	ctx.repeatableElements = true
	frames, handled, err = matchPathThroughBoundInteriorPair(g, ctx, row{"a": g.Node(aID), "b": g.Node(bID)}, pattern)
	if err != nil || !handled || len(frames) != 1 || len(frames[0].path) != 7 {
		t.Fatalf("REPEATABLE ELEMENTS path = frames:%#v handled:%t err:%v; want one seven-element path", frames, handled, err)
	}
}

func TestInteriorPairMatcherAcceptsAdditionalBoundAnchors(t *testing.T) {
	g := graph.New()
	rootID, _ := g.AddNode([]string{"Root"}, nil)
	aID, _ := g.AddNode([]string{"A"}, nil)
	bID, _ := g.AddNode([]string{"B"}, nil)
	cID, _ := g.AddNode([]string{"C"}, nil)
	sinkID, _ := g.AddNode([]string{"Sink"}, nil)
	for _, relationship := range []struct {
		typ        string
		start, end uint64
	}{{"S", rootID, aID}, {"M", aID, bID}, {"R", bID, cID}, {"T", cID, sinkID}} {
		if _, err := g.AddRel(relationship.typ, relationship.start, relationship.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	pattern := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(c:C)-[:T]->(:Sink) RETURN a, b, c`).Clauses[0].(MatchClause).Patterns[0]
	input := row{"a": g.Node(aID), "b": g.Node(bID), "c": g.Node(cID)}
	want, err := matchPattern(g, NewEvalCtx(g, nil), []row{cloneRow(input)}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	got, handled, err := matchRequiredPathThroughBoundInteriorPair(g, NewEvalCtx(g, nil), []row{cloneRow(input)}, pattern)
	if err != nil || !handled {
		t.Fatalf("required path with three bound anchors = handled:%t err:%v; want optimized match", handled, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("required path with three bound anchors = %#v, want general matcher %#v", got, want)
	}
	if len(got) != 1 || len(got[0].path) != 9 {
		t.Fatalf("path with three bound anchors = %#v; want one nine-element path", got)
	}
	measurements := MatchPatternHits{}
	profileCtx := NewEvalCtx(g, Params{profileDBHitsParam: &atomic.Int64{}, profileMeasurementsParam: true})
	profileCtx.matchPatternHits = &measurements
	if _, handled, err := matchRequiredPathThroughBoundInteriorPair(g, profileCtx, []row{cloneRow(input)}, pattern); err != nil || !handled {
		t.Fatalf("profile path with three bound anchors = handled:%t err:%v", handled, err)
	}
	if len(measurements.RelationshipExpansions) != 4 {
		t.Fatalf("three-anchor path measurements = %#v; want all four path segments", measurements.RelationshipExpansions)
	}
}

func TestThreeAnchorProfileCapturesBoundInputExpansionProbes(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	people := make(map[int64]uint64)
	for _, age := range []int64{40, 20, 30, 25} {
		aID, err := g.AddNode([]string{"Person"}, graph.Properties{"age": age})
		if err != nil {
			t.Fatal(err)
		}
		people[age] = aID
	}
	companions := make(map[int64]uint64)
	for _, age := range []int64{40, 20, 30, 25} {
		bID, err := g.AddNode([]string{"Companion"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		companions[age] = bID
	}
	for _, age := range []int64{20, 30, 40} {
		if _, err := g.AddRel("S", rootID, people[age], nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, age := range []int64{40, 20, 30, 25} {
		if _, err := g.AddRel("M", people[age], companions[age], nil); err != nil {
			t.Fatal(err)
		}
		if age != 25 {
			for range 2 {
				cID, err := g.AddNode([]string{"Target"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				sinkID, err := g.AddNode([]string{"Sink"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("R", companions[age], cID, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("SinkEdge", cID, sinkID, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "person_age_profile", Label: "Person", Property: "age", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	query := mustParseT(t, `PROFILE MATCH (a:Person) WHERE a.age >= 20 MATCH (a)-[:M]->(b) MATCH (b)-[:R]->(c:Target) WITH a,b,c ORDER BY a.age LIMIT 100 MATCH (:Root)-[:S]->(a)-[:M]->(b)-[:R]->(c)-[:SinkEdge]->(:Sink) RETURN a.age`)
	result, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 6 {
		t.Fatalf("three-anchor PROFILE rows = %d; want 6", result.RowCount())
	}
	seek := findPlanOperatorByType(result.Profile, "NodeIndexSeekByRange")
	if seek == nil || seek["rows"] != int64(4) || seek["dbHits"] != int64(5) {
		t.Fatalf("three-anchor range seek PROFILE = %#v; want four rows/five dbHits", seek)
	}
	var found bool
	for _, measurement := range result.OperatorMeasurements {
		for _, patternHits := range measurement.MatchPatternHits {
			for _, expansion := range patternHits.RelationshipExpansions {
				if expansion.BoundInputRows == 0 {
					continue
				}
				if expansion.Rows != 6 || expansion.DBHits != 12 || expansion.InputRows != 4 || expansion.InputRowsConsumed != 4 ||
					expansion.BoundInputRows != 4 || expansion.EndpointNodeRecordHits != 6 {
					t.Fatalf("bound-source R expansion measurement = %#v; want 6 rows, 12 raw hits, 4 bound inputs, and 6 endpoint record hits", expansion)
				}
				found = true
			}
		}
	}
	if !found {
		t.Fatal("PROFILE did not retain bound-input provenance for the R expansion")
	}
}

func TestRequiredInteriorPairPropagatesCancellation(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	aID, err := g.AddNode([]string{"A"}, graph.Properties{"age": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typ        string
		start, end uint64
	}{{"S", rootID, aID}, {"M", aID, bID}, {"R", bID, targetID}} {
		if _, err := g.AddRel(relationship.typ, relationship.start, relationship.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	query := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	ctx := NewEvalCtx(g, Params{"__gql.cancel": &optionalInteriorCancelAfter{after: 0}})
	frames, handled, err := matchRequiredPathThroughBoundInteriorPair(g, ctx,
		[]row{{"a": g.Node(aID), "b": g.Node(bID)}}, pattern)
	if !handled || !errors.Is(err, ErrQueryTerminated) || frames != nil {
		t.Fatalf("required pair cancellation = frames:%#v handled:%t err:%v; want handled, nil frames, and ErrQueryTerminated", frames, handled, err)
	}
}

func TestRequiredInteriorPairRechecksLabelsOnBoundAnchors(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrongAnchorID, err := g.AddNode([]string{"WrongA"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundAnchorID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typ        string
		start, end uint64
	}{{"S", rootID, wrongAnchorID}, {"M", wrongAnchorID, boundAnchorID}, {"R", boundAnchorID, targetID}} {
		if _, err := g.AddRel(relationship.typ, relationship.start, relationship.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	query := mustParseT(t, `MATCH (:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN a`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	frames, handled, err := matchRequiredPathThroughBoundInteriorPair(g, NewEvalCtx(g, nil),
		[]row{{"a": g.Node(wrongAnchorID), "b": g.Node(boundAnchorID)}}, pattern)
	if err != nil || !handled || len(frames) != 0 {
		t.Fatalf("bound-anchor label check returned %#v handled=%t err=%v; want handled with no rows", frames, handled, err)
	}
}

func TestOptionalInteriorPairPreservesNamedPath(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	aID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := g.AddNode([]string{"Target"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typ        string
		start, end uint64
	}{{"S", rootID, aID}, {"M", aID, bID}, {"R", bID, targetID}} {
		if _, err := g.AddRel(relationship.typ, relationship.start, relationship.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	query := mustParseT(t, `OPTIONAL MATCH path=(:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(:Target) RETURN path`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	input := row{"a": g.Node(aID), "b": g.Node(bID)}
	want, err := matchPattern(g, NewEvalCtx(g, nil), []row{cloneRow(input)}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	got, handled, err := matchPathThroughBoundInteriorPair(g, NewEvalCtx(g, nil), cloneRow(input), pattern)
	if err != nil || !handled {
		t.Fatalf("named-path optional matcher = handled:%t err:%v; want optimized match", handled, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("named-path optional match = %#v, want general matcher %#v", got, want)
	}
	if len(got) != 1 || len(got[0].path) != 7 {
		t.Fatalf("named path elements = %#v; want one seven-element path", got)
	}
	queryText := `MATCH (a:A)-[:M]->(b:B) OPTIONAL MATCH path=(:Root)-[:S]->(a)-[:M]->(b)-[:R]->(:Target) RETURN path`
	result, err := Exec(g, mustParseT(t, queryText))
	if err != nil || len(result.Rows) != 1 {
		t.Fatalf("named OPTIONAL path query rows=%#v err=%v; want one row", result.Rows, err)
	}
	path, ok := result.Rows[0][0].([]any)
	if !ok || len(path) != 7 {
		t.Fatalf("named OPTIONAL path value = %#v; want a seven-element path", result.Rows[0][0])
	}
	labelsAt := func(index int) []string {
		element, ok := path[index].(map[string]any)
		if !ok {
			return nil
		}
		labels, _ := element["labels"].([]string)
		return labels
	}
	typeAt := func(index int) string {
		element, ok := path[index].(map[string]any)
		if !ok {
			return ""
		}
		typ, _ := element["type"].(string)
		return typ
	}
	if !reflect.DeepEqual(labelsAt(0), []string{"Root"}) || typeAt(1) != "S" ||
		!reflect.DeepEqual(labelsAt(2), []string{"A"}) || typeAt(3) != "M" ||
		!reflect.DeepEqual(labelsAt(4), []string{"B"}) || typeAt(5) != "R" ||
		!reflect.DeepEqual(labelsAt(6), []string{"Target"}) {
		t.Fatalf("named OPTIONAL path order = %#v; want Root-S-A-M-B-R-Target", path)
	}
	profiled, err := Exec(g, mustParseT(t, `PROFILE `+queryText))
	if err != nil || !reflect.DeepEqual(profiled.Rows, result.Rows) {
		t.Fatalf("named OPTIONAL path PROFILE rows=%#v err=%v; want query rows %#v", profiled.Rows, err, result.Rows)
	}
}

func TestOptionalInteriorPairPreservesVariablesFromBothBranches(t *testing.T) {
	g := graph.New()
	rootID, err := g.AddNode([]string{"Root"}, graph.Properties{"name": "root"})
	if err != nil {
		t.Fatal(err)
	}
	aID, err := g.AddNode([]string{"A"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := g.AddNode([]string{"B"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targetID, err := g.AddNode([]string{"Target"}, graph.Properties{"name": "target"})
	if err != nil {
		t.Fatal(err)
	}
	for _, relationship := range []struct {
		typ        string
		start, end uint64
	}{{"S", rootID, aID}, {"M", aID, bID}, {"R", bID, targetID}} {
		if _, err := g.AddRel(relationship.typ, relationship.start, relationship.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	queryText := `MATCH (a:A)-[:M]->(b:B) OPTIONAL MATCH (root:Root)-[:S]->(a)-[:M]->(b)-[:R]->(target:Target) RETURN root.name, target.name`
	queryResult, err := Exec(g, mustParseT(t, queryText))
	if err != nil {
		t.Fatal(err)
	}
	wantValues := [][]any{{"root", "target"}}
	if !reflect.DeepEqual(queryResult.Rows, wantValues) {
		t.Fatalf("optional interior-pair query results = %#v, want %#v", queryResult.Rows, wantValues)
	}
	requiredText := `MATCH (a:A)-[:M]->(b:B) MATCH (root:Root)-[:S]->(a)-[:M]->(b)-[:R]->(target:Target) RETURN root.name, target.name`
	requiredResult, err := Exec(g, mustParseT(t, requiredText))
	if err != nil || !reflect.DeepEqual(requiredResult.Rows, wantValues) {
		t.Fatalf("required interior-pair query results = %#v, want %#v; err=%v", requiredResult.Rows, wantValues, err)
	}

	query := mustParseT(t, `OPTIONAL MATCH (root:Root)-[:S]->(a:A)-[:M]->(b:B)-[:R]->(target:Target) RETURN root, target`)
	pattern := query.Clauses[0].(MatchClause).Patterns[0]
	result, err := optionalMatchRows(g, NewEvalCtx(g, nil), []row{{"a": g.Node(aID), "b": g.Node(bID)}}, pattern, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 {
		t.Fatalf("optional interior-pair result rows = %#v, want one", result)
	}
	for name, want := range map[string]*graph.Node{"root": g.Node(rootID), "target": g.Node(targetID)} {
		got, ok := result[0][name].(*graph.Node)
		if !ok || got.ID != want.ID {
			t.Errorf("optional interior-pair variable %s = %#v, want node %d", name, result[0][name], want.ID)
		}
	}
}
