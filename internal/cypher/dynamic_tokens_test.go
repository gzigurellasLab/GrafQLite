package cypher

import (
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDynamicLabelsAndRelationshipTypes(t *testing.T) {
	g := graph.New()
	create, err := Parse(`WITH $label AS label, $typ AS typ CREATE (a:$(label) {name: "a"}), (b {name: "b"}), (a)-[r:$(typ)]->(b) RETURN labels(a) AS labels, type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, create, Params{"label": "DynamicLabel", "typ": "DynamicType"})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got == nil {
		t.Fatalf("dynamic labels = %#v", got)
	}
	if got := result.Rows[0][1]; got != "DynamicType" {
		t.Fatalf("dynamic relationship type = %#v", got)
	}

	match, err := Parse(`WITH $label AS label MATCH (n:$(label)) RETURN n.name AS name`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = ExecParams(g, match, Params{"label": "DynamicLabel"})
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != "a" {
		t.Fatalf("dynamic label match = %#v", result.Rows)
	}

	listLabels, err := Parse(`WITH $labels AS labels CREATE (n:$(labels)) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = ExecParams(g, listLabels, Params{"labels": []any{"ListLabelA", "ListLabelB"}})
	if err != nil || result.RowCount() != 1 {
		t.Fatalf("dynamic label list = rows=%#v err=%v", result.Rows, err)
	}

	set, err := Parse(`WITH $label AS label MATCH (n {name: "b"}) SET n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, set, Params{"label": "SetLabel"}); err != nil {
		t.Fatal(err)
	}
	if !dynamicHasLabel(g, "SetLabel") {
		t.Fatal("dynamic SET label was not applied")
	}
}

func TestDynamicPatternTokensAcceptValueExpressions(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:NorthPerson {name: "north"})-[:KNOWS]->(:NorthPerson {name: "north-target"}), (:SouthPerson {name: "south"})-[:VISITS]->(:SouthPerson {name: "south-target"})`)); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `UNWIND [{prefix: "North", relationship: "knows"}, {prefix: "South", relationship: "visits"}] AS selector
		MATCH (start:$(selector.prefix + "Person"))-[relationship:$(toUpper(selector.relationship))]->(target:$(selector.prefix + "Person"))
		RETURN start.name, type(relationship), target.name
		ORDER BY type(relationship)`)
	result, err := Exec(g, query)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"north", "KNOWS", "north-target"}, {"south", "VISITS", "south-target"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("expression-valued dynamic pattern tokens = %#v, want %#v", result.Rows, want)
	}
}

func TestBoundDynamicRelationshipTypeNarrowsFixedExpansion(t *testing.T) {
	g := graph.New()
	anchor, err := g.AddNode([]string{"DynamicTypeAnchor"}, graph.Properties{"name": "A"})
	if err != nil {
		t.Fatal(err)
	}
	rares, err := g.AddNode([]string{"DynamicTypeTarget"}, graph.Properties{"name": "rare"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("RARE", anchor, rares, nil); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 24; index++ {
		target, err := g.AddNode([]string{"DynamicTypeTarget"}, graph.Properties{"name": "noise"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("NOISE", anchor, target, nil); err != nil {
			t.Fatal(err)
		}
	}

	query := `UNWIND [{kind: "RARE"}] AS selector
		MATCH (a:DynamicTypeAnchor)-[r:$(selector.kind)]->(b:DynamicTypeTarget)
		RETURN type(r), b.name ORDER BY type(r), b.name`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"RARE", "rare"}}; !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("row-bound dynamic relationship types = %#v, want %#v", result.Rows, want)
	}

	pattern := mustParse(t, query).Clauses[1].(MatchClause).Patterns[0]
	relationship := pattern.Elements[1].(RelElem)
	lookup := relTypeLookupForRow(NewEvalCtx(g, nil), row{"selector": map[string]any{"kind": "RARE"}}, relationship)
	if lookup != "RARE" {
		t.Fatalf("resolved dynamic relationship lookup type = %q, want RARE", lookup)
	}
	if got := relationshipTypeForLookup(relationship, lookup); got != "RARE" {
		t.Fatalf("relationship adjacency lookup type = %q, want RARE", got)
	}
	ctx := NewEvalCtx(g, nil)
	ctx.dbHits = &atomic.Int64{}
	frames, _, _, err := expandRel(g, ctx, []matchFrame{{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{g.Node(anchor)}}}, relationship, NodeElem{Var: "target"})
	if err != nil || len(frames) != 1 {
		t.Fatalf("row-bound relationship expansion = %d frames, err=%v; want one (relationship=%#v, rare=%#v)", len(frames), err, relationship, g.Neighbors(anchor, graph.Outgoing, "RARE"))
	}
	optimizedHits := ctx.dbHits.Load()
	withoutTypeFilter := relationship
	withoutTypeFilter.DynamicTypes = nil
	baselineCtx := NewEvalCtx(g, nil)
	baselineCtx.dbHits = &atomic.Int64{}
	baselineFrames, _, _, err := expandRel(g, baselineCtx, []matchFrame{{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{g.Node(anchor)}}}, withoutTypeFilter, NodeElem{Var: "target"})
	if err != nil || len(baselineFrames) != 25 {
		t.Fatalf("unfiltered relationship expansion = %d frames, err=%v; want 25", len(baselineFrames), err)
	}
	if optimizedHits >= baselineCtx.dbHits.Load() {
		t.Fatalf("typed adjacency lookup recorded %d dbHits; unfiltered expansion recorded %d", optimizedHits, baselineCtx.dbHits.Load())
	}

	variableQuery := `UNWIND [{kind: "RARE"}] AS selector
		MATCH (a:DynamicTypeAnchor)-[r:$(selector.kind)*1..2]->(b:DynamicTypeTarget)
		RETURN type(head(r)), b.name`
	variableResult, err := Exec(g, mustParse(t, variableQuery))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"RARE", "rare"}}; !reflect.DeepEqual(variableResult.Rows, want) {
		t.Fatalf("row-bound variable-length relationship types = %#v, want %#v", variableResult.Rows, want)
	}
	variablePattern := mustParse(t, variableQuery).Clauses[1].(MatchClause).Patterns[0]
	variableRelationship := variablePattern.Elements[1].(RelElem)
	variableEnd := variablePattern.Elements[2].(NodeElem)
	variableCtx := NewEvalCtx(g, nil)
	variableCtx.dbHits = &atomic.Int64{}
	variableFrames, err := expandVarLength(g, variableCtx, matchFrame{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{g.Node(anchor)}}, g.Node(anchor), variableRelationship, variableEnd)
	if err != nil || len(variableFrames) != 1 {
		t.Fatalf("row-bound variable-length expansion = %d frames, err=%v; want one", len(variableFrames), err)
	}
	variableBaseline := variableRelationship
	variableBaseline.DynamicTypes = nil
	variableBaselineCtx := NewEvalCtx(g, nil)
	variableBaselineCtx.dbHits = &atomic.Int64{}
	variableBaselineFrames, err := expandVarLength(g, variableBaselineCtx, matchFrame{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{g.Node(anchor)}}, g.Node(anchor), variableBaseline, variableEnd)
	if err != nil || len(variableBaselineFrames) != 25 {
		t.Fatalf("unfiltered variable-length expansion = %d frames, err=%v; want 25", len(variableBaselineFrames), err)
	}
	if variableCtx.dbHits.Load() >= variableBaselineCtx.dbHits.Load() {
		t.Fatalf("typed variable-length expansion recorded %d dbHits; unfiltered expansion recorded %d", variableCtx.dbHits.Load(), variableBaselineCtx.dbHits.Load())
	}

	quantifiedQuery := `CYPHER 25 UNWIND [{kind: "RARE"}] AS selector
		MATCH ((a:DynamicTypeAnchor)-[r:$(selector.kind)]->(b:DynamicTypeTarget)){1,1}
		RETURN a[0].name, type(r[0]), b[0].name`
	quantifiedResult, err := Exec(g, mustParse(t, quantifiedQuery))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"A", "RARE", "rare"}}; !reflect.DeepEqual(quantifiedResult.Rows, want) {
		t.Fatalf("row-bound quantified relationship types = %#v, want %#v", quantifiedResult.Rows, want)
	}
	quantifiedPattern := mustParse(t, quantifiedQuery).Clauses[1].(MatchClause).Patterns[0]
	quantifiedCtx := NewEvalCtx(g, nil)
	quantifiedCtx.dbHits = &atomic.Int64{}
	quantifiedFrames, err := matchQuantifiedPattern(g, quantifiedCtx, []row{{"selector": map[string]any{"kind": "RARE"}}}, quantifiedPattern)
	if err != nil || len(quantifiedFrames) != 1 {
		t.Fatalf("row-bound quantified expansion = %d frames, err=%v; want one", len(quantifiedFrames), err)
	}
	quantifiedBaseline := quantifiedPattern
	quantifiedInner := *quantifiedBaseline.Quantified
	quantifiedInnerPattern := quantifiedInner.Pattern
	quantifiedRel := quantifiedInnerPattern.Elements[1].(RelElem)
	quantifiedRel.DynamicTypes = nil
	quantifiedInnerPattern.Elements[1] = quantifiedRel
	quantifiedInner.Pattern = quantifiedInnerPattern
	quantifiedBaseline.Quantified = &quantifiedInner
	quantifiedBaselineCtx := NewEvalCtx(g, nil)
	quantifiedBaselineCtx.dbHits = &atomic.Int64{}
	quantifiedBaselineFrames, err := matchQuantifiedPattern(g, quantifiedBaselineCtx, []row{{"selector": map[string]any{"kind": "RARE"}}}, quantifiedBaseline)
	if err != nil || len(quantifiedBaselineFrames) != 25 {
		t.Fatalf("unfiltered quantified expansion = %d frames, err=%v; want 25", len(quantifiedBaselineFrames), err)
	}
	if quantifiedCtx.dbHits.Load() >= quantifiedBaselineCtx.dbHits.Load() {
		t.Fatalf("typed quantified expansion recorded %d dbHits; unfiltered expansion recorded %d", quantifiedCtx.dbHits.Load(), quantifiedBaselineCtx.dbHits.Load())
	}

	startNode := g.Node(anchor)
	endNode := variablePattern.Elements[2].(NodeElem)
	rankedCtx := NewEvalCtx(g, nil)
	rankedCtx.dbHits = &atomic.Int64{}
	rankedCtx.pathSelector = "SHORTEST"
	rankedCtx.pathSelectorCount = 2
	rankedFrames, handled, err := expandRankedShortestToUnboundTargets(g, rankedCtx, matchFrame{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{startNode}}, startNode, variableRelationship, endNode, 1, 2)
	if err != nil || !handled || len(rankedFrames) != 1 {
		t.Fatalf("row-bound ranked shortest expansion = %d frames, handled=%t err=%v; want one", len(rankedFrames), handled, err)
	}
	rankedBaselineRel := variableRelationship
	rankedBaselineRel.DynamicTypes = nil
	rankedBaselineCtx := NewEvalCtx(g, nil)
	rankedBaselineCtx.dbHits = &atomic.Int64{}
	rankedBaselineCtx.pathSelector = "SHORTEST"
	rankedBaselineCtx.pathSelectorCount = 2
	rankedBaselineFrames, handled, err := expandRankedShortestToUnboundTargets(g, rankedBaselineCtx, matchFrame{r: row{"selector": map[string]any{"kind": "RARE"}}, path: []any{startNode}}, startNode, rankedBaselineRel, endNode, 1, 2)
	if err != nil || !handled || len(rankedBaselineFrames) != 25 {
		t.Fatalf("unfiltered ranked shortest expansion = %d frames, handled=%t err=%v; want 25", len(rankedBaselineFrames), handled, err)
	}
	if rankedCtx.dbHits.Load() >= rankedBaselineCtx.dbHits.Load() {
		t.Fatalf("typed ranked-shortest expansion recorded %d dbHits; unfiltered expansion recorded %d", rankedCtx.dbHits.Load(), rankedBaselineCtx.dbHits.Load())
	}

	boundCtx := NewEvalCtx(g, nil)
	boundCtx.dbHits = &atomic.Int64{}
	boundCtx.pathSelector = "SHORTEST"
	boundCtx.pathSelectorCount = 1
	boundCtx.pathSelectorBoundTarget = true
	boundBindings := row{"selector": map[string]any{"kind": "RARE"}, endNode.Var: g.Node(rares)}
	boundFrames, handled, err := expandShortestPathToBoundTarget(g, boundCtx, matchFrame{r: boundBindings, path: []any{startNode}}, startNode, variableRelationship, endNode, 1, 2)
	if err != nil || !handled || len(boundFrames) != 1 {
		t.Fatalf("row-bound target-guided shortest expansion = %d frames, handled=%t err=%v; want one", len(boundFrames), handled, err)
	}
	boundBaselineCtx := NewEvalCtx(g, nil)
	boundBaselineCtx.dbHits = &atomic.Int64{}
	boundBaselineCtx.pathSelector = "SHORTEST"
	boundBaselineCtx.pathSelectorCount = 1
	boundBaselineCtx.pathSelectorBoundTarget = true
	boundBaselineBindings := row{"selector": map[string]any{"kind": "RARE"}, endNode.Var: g.Node(rares)}
	boundBaselineRel := variableRelationship
	boundBaselineRel.DynamicTypes = nil
	boundBaselineFrames, handled, err := expandShortestPathToBoundTarget(g, boundBaselineCtx, matchFrame{r: boundBaselineBindings, path: []any{startNode}}, startNode, boundBaselineRel, endNode, 1, 2)
	if err != nil || !handled || len(boundBaselineFrames) != 1 {
		t.Fatalf("unfiltered target-guided shortest expansion = %d frames, handled=%t err=%v; want one", len(boundBaselineFrames), handled, err)
	}
	if boundCtx.dbHits.Load() >= boundBaselineCtx.dbHits.Load() {
		t.Fatalf("typed target-guided shortest expansion recorded %d dbHits; unfiltered expansion recorded %d", boundCtx.dbHits.Load(), boundBaselineCtx.dbHits.Load())
	}
}

func TestDynamicRelationshipTypeLookupFallsBackForUnsafeShapes(t *testing.T) {
	ctx := NewEvalCtx(graph.New(), nil)
	cases := []struct {
		name       string
		rel        RelElem
		bindings   row
		wantLookup string
	}{
		{name: "unbound", rel: RelElem{DynamicTypes: []Expr{PropExpr{Target: VarExpr{Name: "selector"}, Key: "kind"}}}},
		{name: "non-string", rel: RelElem{DynamicTypes: []Expr{LitExpr{Val: int64(1)}}}},
		{name: "multiple", rel: RelElem{DynamicTypes: []Expr{LitExpr{Val: []any{"A", "B"}}}}},
		{name: "static-or-dynamic", rel: RelElem{Types: []string{"STATIC"}, DynamicTypes: []Expr{LitExpr{Val: "DYNAMIC"}}}},
		{name: "reads its own relationship variable", rel: RelElem{Var: "r", DynamicTypes: []Expr{PropExpr{Target: VarExpr{Name: "r"}, Key: "kind"}}}, bindings: row{"r": &graph.Relationship{Type: "TYPE"}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := relTypeLookupForRow(ctx, test.bindings, test.rel); got != test.wantLookup {
				t.Fatalf("lookup type = %q, want %q", got, test.wantLookup)
			}
		})
	}
	if got := relationshipTypeForLookup(RelElem{Types: []string{"STATIC"}}, ""); got != "STATIC" {
		t.Fatalf("static relationship lookup type = %q, want STATIC", got)
	}
	if got := relTypeLookupForRow(nil, nil, RelElem{DynamicTypes: []Expr{LitExpr{Val: "TYPE"}}}); got != "" {
		t.Fatalf("nil-context dynamic relationship lookup = %q, want fallback", got)
	}
}

func TestDynamicTokenExpressionPurityWhitelist(t *testing.T) {
	safe := LitExpr{Val: "TYPE"}
	for _, test := range []struct {
		name string
		expr Expr
		want bool
	}{
		{name: "literal", expr: safe, want: true},
		{name: "parameter", expr: ParamExpr{Name: "type"}, want: true},
		{name: "row variable", expr: VarExpr{Name: "type"}, want: true},
		{name: "property", expr: PropExpr{Target: VarExpr{Name: "selector"}, Key: "kind"}, want: true},
		{name: "index", expr: IndexExpr{Target: VarExpr{Name: "types"}, Index: safe}, want: true},
		{name: "slice", expr: SliceExpr{Target: VarExpr{Name: "types"}, From: safe, To: safe}, want: true},
		{name: "list", expr: ListExpr{Elems: []Expr{safe}}, want: true},
		{name: "map", expr: MapExpr{Keys: []string{"type"}, Vals: []Expr{safe}}, want: true},
		{name: "binary", expr: BinExpr{Op: "+", L: safe, R: safe}, want: true},
		{name: "unary", expr: UnExpr{Op: "-", X: safe}, want: true},
		{name: "pure string function", expr: CallExpr{Name: "toUpper", Args: []Expr{safe}}, want: true},
		{name: "random", expr: CallExpr{Name: "rand"}},
		{name: "random UUID", expr: CallExpr{Name: "randomUUID"}},
		{name: "user callback", expr: CallExpr{Name: "tests.dynamicType"}},
		{name: "unsupported", expr: MapProjectionExpr{}},
		{name: "nil", expr: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := dynamicTokenExpressionIsPure(test.expr); got != test.want {
				t.Fatalf("dynamicTokenExpressionIsPure(%T) = %t, want %t", test.expr, got, test.want)
			}
		})
	}
}

func TestDynamicNodeLabelLookupUsesRarestLabelAndPlansAccess(t *testing.T) {
	g := graph.New()
	for _, item := range []struct {
		labels []string
		name   string
	}{{[]string{"A", "B"}, "both"}, {[]string{"A"}, "only-a"}, {[]string{"B"}, "only-b"}, {nil, "none"}} {
		if _, err := g.AddNode(item.labels, graph.Properties{"name": item.name}); err != nil {
			t.Fatal(err)
		}
	}
	query := `CYPHER 25 MATCH (n:$($labels)) RETURN n.name ORDER BY n.name`
	params := Params{"labels": []any{"A", "B"}}
	candidates, _, supported := dynamicNodeLabelCandidates(g, NewEvalCtx(g, params), nil, NodeElem{DynamicLabels: []Expr{ParamExpr{Name: "labels"}}})
	if !supported || len(candidates) != 2 {
		t.Fatalf("dynamic label candidate lookup = %v, supported=%t; want two candidates", candidates, supported)
	}

	explained, err := ExecParams(g, mustParse(t, "EXPLAIN "+query), params)
	if err != nil {
		t.Fatal(err)
	}
	lookup := findPlanOperatorByType(explained.Plan, "DynamicLabelNodeLookup")
	if lookup == nil {
		t.Fatalf("dynamic label query did not plan a token lookup: %#v", explained.Plan)
	}
	if details := lookup["args"].(map[string]any)["Details"]; details != "n:$all($labels)" {
		t.Fatalf("dynamic label lookup details = %#v, want n:$all($labels)", details)
	}
	if got := lookup["estimatedRows"]; got != float64(2) {
		t.Fatalf("dynamic label lookup estimate = %#v, want rarest-label population 2; plan=%#v", got, explained.Plan)
	}

	profiled, err := ExecParams(g, mustParse(t, "PROFILE "+query), params)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"both"}}; !reflect.DeepEqual(profiled.Rows, want) {
		t.Fatalf("dynamic all-label match rows = %#v, want %#v", profiled.Rows, want)
	}
	if findPlanOperatorByType(profiled.Profile, "DynamicLabelNodeLookup") == nil {
		t.Fatalf("PROFILE omitted the dynamic label access operator: %#v", profiled.Profile)
	}
}

func TestRowBoundDynamicNodeLabelsExposeLookupPlan(t *testing.T) {
	g := graph.New()
	for index := 0; index < 100; index++ {
		labels := []string{"Noise"}
		name := "noise"
		if index < 2 {
			labels = []string{"Rare"}
			name = "rare-" + string(rune('1'+index))
		}
		if _, err := g.AddNode(labels, graph.Properties{"name": name, "id": int64(index), "id2": int64(index)}); err != nil {
			t.Fatal(err)
		}
	}
	query := `UNWIND [{label: "Rare"}, {label: "Missing"}] AS selector
		MATCH (n:$(selector.label)) RETURN n.name ORDER BY n.name`
	parsed := mustParse(t, query)
	if got := estimateNodeCandidates(g, parsed.Clauses[1].(MatchClause).Patterns[0].Elements[0].(NodeElem)); got != 30 {
		t.Fatalf("row-bound dynamic label candidate estimate = %v, want 30", got)
	}
	explained, err := Exec(g, mustParse(t, "EXPLAIN "+query))
	if err != nil {
		t.Fatal(err)
	}
	lookup := findPlanOperatorByType(explained.Plan, "DynamicLabelNodeLookup")
	if lookup == nil {
		t.Fatalf("row-bound dynamic label was misreported as a generic scan: %#v", explained.Plan)
	}
	wantIdentifiers := []string{"selector", "n", "n.name"}
	if got := planIdentifiers(explained.Plan["identifiers"]); !reflect.DeepEqual(got, wantIdentifiers) {
		t.Fatalf("row-bound dynamic-label ProduceResults identifiers = %v, want correlated inputs and projection %v", got, wantIdentifiers)
	}
	projectionPlan := findPlanOperatorByType(explained.Plan, "Projection")
	if got := planIdentifiers(projectionPlan["identifiers"]); !reflect.DeepEqual(got, wantIdentifiers) {
		t.Fatalf("row-bound dynamic-label Projection identifiers = %v, want correlated inputs and projection %v", got, wantIdentifiers)
	}
	if got := lookup["estimatedRows"]; got != float64(150) {
		t.Fatalf("row-bound label estimate = %#v, want two literal selectors times 75%% of the 100-node graph; plan=%#v", got, explained.Plan)
	}
	apply := findPlanOperatorByType(explained.Plan, "Apply")
	if apply == nil || apply["estimatedRows"] != float64(150) {
		t.Fatalf("row-bound dynamic label plan omitted Apply with the correlated estimate: %#v", explained.Plan)
	}
	applyChildren, _ := apply["children"].([]any)
	if len(applyChildren) != 2 || applyChildren[0].(map[string]any)["operatorType"] != "Unwind" ||
		applyChildren[1].(map[string]any)["operatorType"] != "DynamicLabelNodeLookup" {
		t.Fatalf("row-bound dynamic label Apply children = %#v; want Unwind input and DynamicLabelNodeLookup RHS", applyChildren)
	}
	forQuery := `CYPHER 25 FOR selector IN [{label: "Rare"}, {label: "Missing"}] MATCH (n:$(selector.label)) RETURN count(n) AS count`
	forPlan, err := Exec(g, mustParse(t, "EXPLAIN "+forQuery))
	if err != nil {
		t.Fatal(err)
	}
	forLookup := findPlanOperatorByType(forPlan.Plan, "DynamicLabelNodeLookup")
	if forLookup == nil || forLookup["estimatedRows"] != float64(150) {
		t.Fatalf("row-bound dynamic label after FOR estimate = %#v; want 150", forLookup)
	}
	profiled, err := Exec(g, mustParse(t, "PROFILE "+query))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"rare-1"}, {"rare-2"}}; !reflect.DeepEqual(profiled.Rows, want) {
		t.Fatalf("row-bound dynamic label results = %#v, want %#v", profiled.Rows, want)
	}
	profileLookup := findPlanOperatorByType(profiled.Profile, "DynamicLabelNodeLookup")
	if profileLookup == nil {
		t.Fatalf("PROFILE omitted DynamicLabelNodeLookup: %#v", profiled.Profile)
	}
	if got := profileLookup["rows"]; got != int64(2) {
		t.Fatalf("dynamic lookup candidate rows = %#v, want 2", got)
	}
	if got := profileLookup["dbHits"]; got != int64(4) {
		t.Fatalf("dynamic lookup dbHits = %#v, want two input token lookups plus two candidate reads", got)
	}
	profileApply := findPlanOperatorByType(profiled.Profile, "Apply")
	if profileApply == nil || profileApply["rows"] != int64(2) || profileApply["dbHits"] != int64(0) {
		t.Fatalf("row-bound dynamic label Apply PROFILE = %#v; want 2 rows and no storage hits", profileApply)
	}
	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`PROFILE UNWIND [{label: "Rare"}, {label: "Missing"}] AS selector MATCH (n:$(selector.label)) RETURN n.name AS value ORDER BY value`, 4},
		{`PROFILE UNWIND [{label: "Rare"}, {label: "Missing"}] AS selector MATCH (n:$(selector.label)) RETURN labels(n) AS value ORDER BY value`, 2},
	} {
		projected, err := Exec(g, mustParse(t, tc.query))
		if err != nil {
			t.Fatal(err)
		}
		projection := findProfileOperatorByType(projected.Profile, "Projection")
		if projection == nil || projection["dbHits"] != tc.want {
			t.Fatalf("dynamic-label projection PROFILE for %q = %#v; want Projection dbHits=%d", tc.query, projection, tc.want)
		}
	}
	filteredQuery := `PROFILE UNWIND [{label: "Rare"}, {label: "Missing"}] AS selector
		MATCH (n:$(selector.label)) WHERE n.name > "rare-1"
		RETURN labels(n) AS labels, n.name AS name ORDER BY labels, name`
	filtered, err := Exec(g, mustParse(t, filteredQuery))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{[]any{"Rare"}, "rare-2"}}; !reflect.DeepEqual(filtered.Rows, want) {
		t.Fatalf("filtered row-bound dynamic-label result = %#v, want %#v", filtered.Rows, want)
	}
	filterProfile := findProfileOperatorByType(filtered.Profile, "Filter")
	if filterProfile == nil || filterProfile["rows"] != int64(1) || filterProfile["dbHits"] != int64(4) {
		t.Fatalf("filtered row-bound dynamic-label Filter PROFILE = %#v, want 1 row/4 hits", filterProfile)
	}
	projectionProfile := findProfileOperatorByType(filtered.Profile, "Projection")
	if projectionProfile == nil || projectionProfile["rows"] != int64(1) || projectionProfile["dbHits"] != int64(1) {
		t.Fatalf("filtered row-bound dynamic-label Projection PROFILE = %#v, want 1 row/1 hit", projectionProfile)
	}
	multiPropertyQuery := `PROFILE UNWIND [{label: "Rare"}, {label: "Missing"}] AS selector
		MATCH (n:$(selector.label)) WHERE n.id > 0 AND n.id2 > 0
		RETURN labels(n) AS labels, n.id AS id, n.id2 AS id2 ORDER BY labels, id, id2`
	multiProperty, err := Exec(g, mustParse(t, multiPropertyQuery))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{[]any{"Rare"}, int64(1), int64(1)}}; !reflect.DeepEqual(multiProperty.Rows, want) {
		t.Fatalf("multi-property filtered row-bound dynamic-label result = %#v, want %#v", multiProperty.Rows, want)
	}
	filteredExplain, err := Exec(g, mustParse(t, "EXPLAIN "+multiPropertyQuery[len("PROFILE "):]))
	if err != nil {
		t.Fatal(err)
	}
	filteredPlan := findPlanOperatorByType(filteredExplain.Plan, "Filter")
	if filteredPlan == nil || filteredPlan["estimatedRows"] != float64(13.5) {
		t.Fatalf("two-predicate row-bound dynamic-label filter estimate = %#v, want 13.5", filteredPlan)
	}
	multiFilter := findProfileOperatorByType(multiProperty.Profile, "Filter")
	if multiFilter == nil || multiFilter["rows"] != int64(1) || multiFilter["dbHits"] != int64(6) {
		t.Fatalf("multi-property row-bound dynamic-label Filter PROFILE = %#v, want 1 row/6 hits after AND short-circuit", multiFilter)
	}
	multiProjection := findProfileOperatorByType(multiProperty.Profile, "Projection")
	if multiProjection == nil || multiProjection["rows"] != int64(1) || multiProjection["dbHits"] != int64(1) {
		t.Fatalf("multi-property row-bound dynamic-label Projection PROFILE = %#v, want 1 row/1 hit", multiProjection)
	}
	if !dynamicNodeLabelDependsOnInput(NodeElem{Var: "n", DynamicLabels: []Expr{PropExpr{Target: VarExpr{Name: "selector"}, Key: "label"}}}) {
		t.Fatal("row-bound dynamic label expression was not recognized")
	}
	if dynamicNodeLabelDependsOnInput(NodeElem{Var: "n", DynamicLabels: []Expr{PropExpr{Target: VarExpr{Name: "n"}, Key: "label"}}}) {
		t.Fatal("the node being matched was incorrectly treated as a bound input")
	}
	if dynamicNodeLabelDependsOnInput(NodeElem{Var: "n", DynamicLabels: []Expr{LitExpr{Val: "Rare"}}}) {
		t.Fatal("constant dynamic label was incorrectly treated as row-bound")
	}
	if got := rowBoundDynamicNodeLabelEstimate(g); got != 30 {
		t.Fatalf("row-bound dynamic label selectivity estimate = %v, want 30 of 100 nodes", got)
	}
	for _, tc := range []struct {
		rows float64
		want float64
	}{{2, 150}, {3, 225}, {4, 300}} {
		if got := rowBoundDynamicNodeLabelEstimateForRows(g, tc.rows); got != tc.want {
			t.Fatalf("row-bound dynamic-label estimate for %g selectors = %g, want %g", tc.rows, got, tc.want)
		}
	}
	if got := rowBoundDynamicNodeLabelEstimate(nil); got != 3 {
		t.Fatalf("row-bound dynamic label estimate without graph statistics = %v, want 30%% of the ten-row planner floor", got)
	}
	small := graph.New()
	if _, err := small.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := rowBoundDynamicNodeLabelEstimateForRows(small, 2); got != 15 {
		t.Fatalf("row-bound estimate on one-node graph = %g, want 15 using Neo4j's ten-row floor", got)
	}
	if got := estimateNodeCandidates(small, parsed.Clauses[1].(MatchClause).Patterns[0].Elements[0].(NodeElem)); got != 3 {
		t.Fatalf("one-node graph row-bound dynamic-label candidates = %v, want 30%% of the ten-row planner floor", got)
	}
	match := mustParse(t, `CYPHER 25 MATCH (n:$(selector.label)) RETURN n`).Clauses[0].(MatchClause)
	if operator, _, _ := describePlanOp(nil, match); operator != "DynamicLabelNodeLookup" {
		t.Fatalf("row-bound dynamic label without graph statistics planned as %q", operator)
	}
	if got, want := dynamicNodeLabelLookupDetails(NodeElem{Var: "n", DynamicLabels: []Expr{VarExpr{Name: "label"}, VarExpr{Name: "fallback"}}}), "n:$all(label), $all(fallback)"; got != want {
		t.Fatalf("multiple dynamic-label details = %q, want %q", got, want)
	}
}

func TestDynamicNodeLabelCandidateFallbacksAndStaticAnchor(t *testing.T) {
	g := graph.New()
	keep, err := g.AddNode([]string{"A", "B", "Rare"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"A"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"B"}, nil); err != nil {
		t.Fatal(err)
	}
	common, err := g.AddNode([]string{"C"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	node := NodeElem{DynamicLabels: []Expr{ParamExpr{Name: "labels"}}}
	ctx := NewEvalCtx(g, Params{"labels": []any{"A", "B"}})
	candidates, labels, ok := dynamicNodeLabelCandidates(g, ctx, nil, node)
	if !ok || len(labels) != 2 || len(candidates) != 2 {
		t.Fatalf("dynamic multi-label candidates = %v, labels=%v, supported=%t", candidates, labels, ok)
	}
	node.Labels = []string{"Rare"}
	candidates, _, ok = dynamicNodeLabelCandidates(g, ctx, nil, node)
	if !ok || !reflect.DeepEqual(candidates, []uint64{keep}) {
		t.Fatalf("static rare-label anchor = %v, supported=%t; want [%d]", candidates, ok, keep)
	}
	candidates, _, ok = dynamicNodeLabelCandidates(g, NewEvalCtx(g, Params{"labels": []any{"A", "C"}}), nil, NodeElem{DynamicLabels: node.DynamicLabels})
	if !ok || !reflect.DeepEqual(candidates, []uint64{common}) {
		t.Fatalf("rarest dynamic-label anchor = %v, supported=%t; want [%d]", candidates, ok, common)
	}
	if _, _, ok := dynamicNodeLabelCandidates(g, NewEvalCtx(g, Params{"labels": []any{}}), nil, NodeElem{DynamicLabels: node.DynamicLabels}); !ok {
		t.Fatal("empty dynamic-label list was not recognized as a valid empty access")
	}
	if _, _, ok := dynamicNodeLabelCandidates(g, NewEvalCtx(g, Params{"labels": int64(1)}), nil, NodeElem{DynamicLabels: node.DynamicLabels}); ok {
		t.Fatal("invalid dynamic-label value unexpectedly produced an indexed candidate set")
	}
	if _, _, ok := dynamicNodeLabelCandidates(g, nil, nil, node); ok {
		t.Fatal("nil evaluator context unexpectedly produced candidates")
	}
	if _, _, ok := dynamicNodeLabelCandidates(nil, ctx, nil, node); ok {
		t.Fatal("nil graph unexpectedly produced candidates")
	}
	if _, _, ok := dynamicNodeLabelCandidates(g, ctx, nil, NodeElem{}); ok {
		t.Fatal("static-only pattern unexpectedly used dynamic token lookup")
	}
}

func TestDynamicLabelLookupDoesNotDuplicateUserFunctionCalls(t *testing.T) {
	const functionName = "tests.dynamicLabelLookupCounter"
	UnregisterUserFunction(functionName)
	t.Cleanup(func() { UnregisterUserFunction(functionName) })
	var calls atomic.Int32
	if err := RegisterUserFunction(functionName, "Counts dynamic label evaluations.", "tests.dynamicLabelLookupCounter() :: STRING", "STRING", 0, 0, nil, func([]any) (any, error) {
		calls.Add(1)
		return "A", nil
	}); err != nil {
		t.Fatal(err)
	}
	g := graph.New()
	if _, err := g.AddNode([]string{"A"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"B"}, nil); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `CYPHER 25 MATCH (n:$(tests.dynamicLabelLookupCounter())) RETURN count(n)`)
	if _, err := Exec(g, mustParse(t, `EXPLAIN CYPHER 25 MATCH (n:$(tests.dynamicLabelLookupCounter())) RETURN n`)); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("EXPLAIN evaluated dynamic-label user function %d times, want 0", got)
	}
	result, err := Exec(g, query)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("dynamic-label user function query = %#v, err=%v", result.Rows, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("dynamic-label user function calls = %d, want once per scanned node (2)", got)
	}
}

func TestIsNodeAccessOperator(t *testing.T) {
	for _, operator := range []string{"AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange"} {
		if !isNodeAccessOperator(operator) {
			t.Errorf("%q was not recognized as a node access operator", operator)
		}
	}
	if isNodeAccessOperator("RelationshipTypeScan") {
		t.Error("relationship scan was recognized as a node access operator")
	}
}

func TestDynamicRelationshipTypeList(t *testing.T) {
	g := graph.New()
	q, err := Parse(`CREATE (:DynRelList)-[:LIST_TYPE]->(:DynRelList) WITH ['LIST_TYPE'] AS types MATCH (a:DynRelList)-[r:$(types)]->(b:DynRelList) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, q, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "LIST_TYPE" {
		t.Fatalf("dynamic relationship type list = %#v, want LIST_TYPE", res.Rows)
	}
	q, err = Parse(`CREATE (:DynRelList)-[r:$(types)]->(:DynRelList)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, q, map[string]any{"types": []any{"A", "B"}}); err == nil {
		t.Fatal("multi-type dynamic CREATE unexpectedly succeeded")
	}
	q, err = Parse(`CREATE (:DynRelList)-[:LIST_TYPE]->(:DynRelList) WITH $types AS types MATCH (a:DynRelList)-[r:$(types)]->(b:DynRelList) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, q, map[string]any{"types": nil}); err == nil {
		t.Fatal("null dynamic relationship type silently became an empty match")
	}
}

func TestDynamicTokenNativeStringLists(t *testing.T) {
	g := graph.New()
	q, err := Parse(`WITH $labels AS labels CREATE (n:NativeKeep) SET n:$(labels) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, q, map[string]any{"labels": []string{"NativeA", "NativeB"}})
	if err != nil {
		t.Fatalf("native dynamic label list: %v", err)
	}
	if res.RowCount() != 1 || !dynamicResultHasLabel(res.Rows[0][0], "NativeA") || !dynamicResultHasLabel(res.Rows[0][0], "NativeB") {
		t.Fatalf("native dynamic label list = %#v", res.Rows)
	}
	q, err = Parse(`WITH $types AS types CREATE (:NativeRel)-[r:$(types)]->(:NativeRel) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	res, err = ExecParams(g, q, map[string]any{"types": []string{"NativeType"}})
	if err != nil {
		t.Fatalf("native dynamic relationship list: %v", err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "NativeType" {
		t.Fatalf("native dynamic relationship list = %#v", res.Rows)
	}
}

func TestDynamicTokenValidation(t *testing.T) {
	for _, query := range []string{
		"CREATE (n:$(label)",
	} {
		if _, err := Parse(query); err == nil {
			t.Fatalf("Parse(%q) unexpectedly succeeded", query)
		}
	}
	parsed, err := Parse("CREATE (n:$(1))")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), parsed, nil); err == nil {
		t.Fatal("non-string dynamic expression unexpectedly executed")
	}
	for _, query := range []string{
		"WITH $label AS label CREATE (n:$(label))",
		"WITH $typ AS typ CREATE ()-[r:$(typ)]->()",
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ExecParams(graph.New(), parsed, Params{"label": int64(1), "typ": int64(1)}); err == nil {
			t.Fatalf("ExecParams(%q) unexpectedly accepted a non-string token", query)
		}
	}
	for _, params := range []Params{
		{"labels": ""},
		{"labels": []any{int64(1)}},
	} {
		query, err := Parse(`WITH $labels AS labels CREATE (n:$(labels))`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ExecParams(graph.New(), query, params); err == nil {
			t.Fatalf("ExecParams(%#v) unexpectedly accepted an invalid dynamic label", params)
		}
	}
}

func TestEvaluateConstantExpressionForDynamicTokenAuthorization(t *testing.T) {
	parseExpression := func(t *testing.T, text string) Expr {
		t.Helper()
		query, err := Parse("RETURN " + text)
		if err != nil {
			t.Fatal(err)
		}
		return query.Clauses[0].(ReturnClause).Projection.Items[0].Expr
	}

	value, constant, err := EvaluateConstantExpression(parseExpression(t, `toUpper(trim($label))`), Params{"label": " person "})
	if err != nil || !constant || value != "PERSON" {
		t.Fatalf("constant expression = %#v, constant=%v, err=%v", value, constant, err)
	}
	value, constant, err = EvaluateConstantExpression(parseExpression(t, `[$first, $second]`), Params{"first": "Person", "second": "Employee"})
	if err != nil || !constant || !reflect.DeepEqual(value, []any{"Person", "Employee"}) {
		t.Fatalf("constant token list = %#v, constant=%v, err=%v", value, constant, err)
	}
	if _, constant, err = EvaluateConstantExpression(parseExpression(t, `n.label`), Params{}); err != nil || constant {
		t.Fatalf("row-dependent expression marked constant: constant=%v err=%v", constant, err)
	}
	if _, constant, err = EvaluateConstantExpression(parseExpression(t, `labels(n)`), Params{}); err != nil || constant {
		t.Fatalf("graph-dependent function marked constant: constant=%v err=%v", constant, err)
	}
}

func TestDynamicTokenNullMatchSurfacesTypeError(t *testing.T) {
	g := graph.New()
	query, err := Parse(`CREATE (:Known) WITH $label AS label MATCH (n:$(label)) RETURN count(n) AS c`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, query, Params{"label": nil}); err == nil {
		t.Fatal("null dynamic label silently became an empty match")
	}
}

func TestDynamicLabelInMergeOnCreate(t *testing.T) {
	g := graph.New()
	query, err := Parse(`WITH $label AS label MERGE (n:MergeDynamic) ON CREATE SET n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, query, Params{"label": "CreatedDynamically"}); err != nil {
		t.Fatal(err)
	}
	if !dynamicHasLabel(g, "CreatedDynamically") {
		t.Fatal("dynamic ON CREATE label was not applied")
	}
}

func TestDynamicRemoveLabel(t *testing.T) {
	g := graph.New()
	query, err := Parse(`WITH $label AS label CREATE (n:Keep:Drop) REMOVE n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, Params{"label": "Drop"})
	if err != nil || result.RowCount() != 1 {
		t.Fatalf("dynamic REMOVE = rows=%#v err=%v", result.Rows, err)
	}
	if dynamicHasLabel(g, "Drop") {
		t.Fatal("dynamic REMOVE left the label on the node")
	}
}

func dynamicHasLabel(g *graph.Graph, want string) bool {
	for _, node := range g.Nodes() {
		for _, label := range node.Labels {
			if label == want {
				return true
			}
		}
	}
	return false
}

func dynamicResultHasLabel(value any, want string) bool {
	labels, ok := value.([]any)
	if !ok {
		return false
	}
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}
