package cypher

import (
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNeo4jPipelinedPartialTopDemand(t *testing.T) {
	for _, test := range []struct {
		window int
		want   int
	}{
		{window: 0, want: neo4jPipelinedPartialTopPrefetch},
		{window: 1, want: neo4jPipelinedPartialTopPrefetch},
		{window: neo4jPipelinedPartialTopPrefetch - 1, want: neo4jPipelinedPartialTopPrefetch},
		{window: neo4jPipelinedPartialTopPrefetch, want: 2 * neo4jPipelinedPartialTopPrefetch},
		{window: 20, want: 30},
		{window: 127, want: 137},
		{window: 128, want: 138},
		{window: 129, want: 138},
		{window: 137, want: 138},
		{window: 138, want: 139},
		{window: 150, want: 151},
		{window: 200, want: 201},
	} {
		got, ok := neo4jPipelinedPartialTopDemand(test.window)
		if !ok || got != test.want {
			t.Errorf("neo4jPipelinedPartialTopDemand(%d) = %d, %t; want %d, true", test.window, got, ok, test.want)
		}
	}
	if _, ok := neo4jPipelinedPartialTopDemand(-1); ok {
		t.Fatal("negative ordered window must be rejected")
	}
	if _, ok := neo4jPipelinedPartialTopDemand(int(^uint(0)>>1) - neo4jPipelinedPartialTopPrefetch); ok {
		t.Fatal("overflowing lookahead window must be rejected")
	}
}

func TestAdaptiveOrderedLimitContinuesPastInsufficientFirstSource(t *testing.T) {
	g := graph.New()
	personOne, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	personTwo, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	companionOne, err := g.AddNode([]string{"Companion"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	companionTwo, err := g.AddNode([]string{"Companion"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range []uint64{personOne, personTwo} {
		if _, err := g.AddRel("M", person, map[uint64]uint64{personOne: companionOne, personTwo: companionTwo}[person], nil); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < 2; index++ {
		node, err := g.AddNode([]string{"Other"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", companionOne, node, nil); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < 2; index++ {
		node, err := g.AddNode([]string{"Target"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", companionOne, node, nil); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < 3; index++ {
		node, err := g.AddNode([]string{"Target"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", companionTwo, node, nil); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "person_age", Label: "Person", Property: "age", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	g.BuildIndex()

	query := mustParse(t, `PROFILE MATCH (a:Person) WHERE a.age >= 1
		MATCH (a)-[:M]->(b) MATCH (b)-[:R]->(c:Target)
		WITH a,b,c ORDER BY a.age LIMIT 3 RETURN a.age AS age`)
	result, err := Exec(g, query)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(1)}, {int64(1)}, {int64(2)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("ordered limited rows = %#v, want %#v", result.Rows, want)
	}
	if len(result.OperatorMeasurements) != 5 || result.OperatorMeasurements[2].OrderedOutputLimit != 3 ||
		result.OperatorMeasurements[2].OrderedOutputLimitReadAhead != 0 {
		t.Fatalf("ordered terminal MATCH measurement = %#v; want a three-row SLOTTED cap with iterator probing tracked separately", result.OperatorMeasurements)
	}
}

func TestAdaptiveOrderedLimitSlottedSeparatesOutputCapFromIteratorProbe(t *testing.T) {
	g := graph.New()
	person, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	companion, err := g.AddNode([]string{"Companion"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("M", person, companion, nil); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		target, addErr := g.AddNode([]string{"Target"}, nil)
		if addErr != nil {
			t.Fatal(addErr)
		}
		if _, addErr = g.AddRel("R", companion, target, nil); addErr != nil {
			t.Fatal(addErr)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "person_age", Label: "Person", Property: "age", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	g.BuildIndex()

	query := mustParse(t, `PROFILE CYPHER runtime=slotted MATCH (a:Person) WHERE a.age >= 1
		MATCH (a)-[:M]->(b) MATCH (b)-[:R]->(c:Target)
		WITH a,b,c ORDER BY a.age LIMIT 3 RETURN a.age AS age`)
	result, err := Exec(g, query)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 3 || len(result.OperatorMeasurements) < 3 {
		t.Fatalf("slotted ordered result rows/measurements = %d/%d, want 3 and at least 3", result.RowCount(), len(result.OperatorMeasurements))
	}
	terminal := result.OperatorMeasurements[2]
	if terminal.OrderedOutputLimit != 3 || terminal.OrderedOutputLimitReadAhead != 0 ||
		len(terminal.MatchPatternHits) != 1 || terminal.MatchPatternHits[0].OrderedOutputLimitProbeHits != 1 {
		t.Fatalf("slotted terminal MATCH measurement = %#v; want exact LIMIT 3 plus one separately measured iterator probe", terminal)
	}
}

func TestAdaptivePartialTopSlottedProbeIsMeasuredAtTerminalExpansion(t *testing.T) {
	g := graph.New()
	firstPerson, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	secondPerson, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	firstCompanion, err := g.AddNode([]string{"Companion"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	secondCompanion, err := g.AddNode([]string{"Companion"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]uint64{{firstPerson, firstCompanion}, {secondPerson, secondCompanion}} {
		if _, err := g.AddRel("M", pair[0], pair[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, companion := range []uint64{firstCompanion, secondCompanion} {
		for range 4 {
			target, addErr := g.AddNode([]string{"Target"}, nil)
			if addErr != nil {
				t.Fatal(addErr)
			}
			if _, addErr = g.AddRel("R", companion, target, nil); addErr != nil {
				t.Fatal(addErr)
			}
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "person_age", Label: "Person", Property: "age", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	g.BuildIndex()

	query := mustParse(t, `PROFILE CYPHER runtime=slotted MATCH (a:Person) WHERE a.age >= 1
		MATCH (a)-[:M]->(b) MATCH (b)-[r:R]->(c:Target)
		WITH a,b,c,r ORDER BY a.age, id(a), id(b), id(c), id(r) LIMIT 3 RETURN a.age AS age`)
	result, err := Exec(g, query)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 3 || len(result.OperatorMeasurements) < 3 {
		t.Fatalf("partial-top ordered result rows/measurements = %d/%d, want 3 and at least 3", result.RowCount(), len(result.OperatorMeasurements))
	}
	terminal := result.OperatorMeasurements[2]
	if terminal.OrderedOutputLimit != 5 || len(terminal.MatchPatternHits) != 1 ||
		terminal.MatchPatternHits[0].OrderedOutputLimitProbeHits != 1 {
		t.Fatalf("slotted partial-top terminal measurement = %#v; want cap 5 with one separately measured iterator probe", terminal)
	}
}

func TestOrderedLimitGroupTrackerOnlyUsesObservedBoundaries(t *testing.T) {
	for _, test := range []struct {
		name   string
		groups []int64
		limit  int64
		want   bool
	}{
		{name: "boundary at uniform groups", groups: []int64{20, 0, 20, 20}, limit: 40, want: true},
		{name: "boundary at nonuniform groups", groups: []int64{17, 0, 23, 2}, limit: 40, want: true},
		{name: "limit inside group", groups: []int64{20, 0, 20, 20}, limit: 39},
		{name: "adjacent limit after boundary", groups: []int64{20, 0, 20, 20}, limit: 41},
		{name: "no observed extra output", groups: []int64{20, 0, 20}, limit: 40},
	} {
		t.Run(test.name, func(t *testing.T) {
			tracker := &orderedLimitGroupTracker{groups: append([]int64(nil), test.groups...)}
			if got := tracker.reachesBoundary(test.limit); got != test.want {
				t.Fatalf("boundary = %v, want %v for groups %v and LIMIT %d", got, test.want, test.groups, test.limit)
			}
		})
	}
}

func TestOrderedOutputLimitReadAheadCountsEndOfStreamProbe(t *testing.T) {
	g := graph.New()
	frames := make([]matchFrame, 1)
	for index := range frames {
		start, err := g.AddNode([]string{"Start"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		end, err := g.AddNode([]string{"End"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", start, end, nil); err != nil {
			t.Fatal(err)
		}
		frames[index] = matchFrame{path: []any{g.Node(start)}, r: row{"s": g.Node(start)}}
	}
	ctx := NewEvalCtx(g, nil)
	ctx.dbHits = &atomic.Int64{}
	patternHits := MatchPatternHits{}
	ctx.matchPatternHits = &patternHits
	ctx.matchOutputLimit = 1
	ctx.probeOrderedOutputLimitReadAhead = true
	pattern := mustParse(t, `MATCH (s:Start)-[:R]->(e:End) RETURN e`).Clauses[0].(MatchClause).Patterns[0]
	rows, err := matchPattern(g, ctx, []row{frames[0].r}, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("capped expansion returned %d rows, want one", len(rows))
	}
	expansion := patternHits.RelationshipExpansions[1]
	if expansion.Rows != 1 || expansion.DBHits != 3 || expansion.OrderedOutputLimitProbeHits != 1 ||
		patternHits.OrderedOutputLimitProbeHits != 1 {
		t.Fatalf("capped expansion measurement = %#v, probes=%d; want 3 dbHits and exactly one end-of-stream probe", expansion, patternHits.OrderedOutputLimitProbeHits)
	}
}

func TestApplyOrderedOutputLimitProbeProfileRequiresUniqueMeasuredExpansion(t *testing.T) {
	makePlan := func(duplicateMatch bool) map[string]any {
		expansion := func(dbHits int64) map[string]any {
			return map[string]any{"operatorType": "Expand(All)", "rows": int64(43), "dbHits": dbHits}
		}
		children := []any{expansion(46), expansion(86)}
		if duplicateMatch {
			children = append(children, expansion(46))
		}
		return map[string]any{"operatorType": "ProduceResults", "children": children}
	}
	measurements := []OperatorMeasurement{{
		OrderedOutputLimit: 43,
		MatchPatternHits: []MatchPatternHits{{
			OrderedOutputLimitProbeHits: 1,
			RelationshipExpansions: map[int]RelationshipExpansionMeasurement{1: {
				Rows: 43, DBHits: 87, OrderedOutputLimitProbeHits: 1,
				BoundInputRows: 3, EndpointNodeRecordHits: 43,
			}},
		}},
	}}
	t.Run("multi-expansion signature is not provenance", func(t *testing.T) {
		plan := makePlan(false)
		applyOrderedOutputLimitProbeProfile(plan, measurements)
		children := plan["children"].([]any)
		got := []int64{children[0].(map[string]any)["dbHits"].(int64), children[1].(map[string]any)["dbHits"].(int64)}
		if !reflect.DeepEqual(got, []int64{46, 86}) {
			t.Fatalf("unproven expansion PROFILE dbHits = %v, want unchanged [46 86]", got)
		}
	})
	t.Run("single expansion permits measured fallback", func(t *testing.T) {
		expansion := map[string]any{"operatorType": "Expand(All)", "rows": int64(43), "dbHits": int64(46)}
		plan := map[string]any{"operatorType": "ProduceResults", "children": []any{expansion}}
		applyOrderedOutputLimitProbeProfile(plan, measurements)
		if got := expansion["dbHits"]; got != int64(47) {
			t.Fatalf("single expansion PROFILE dbHits = %v, want 47", got)
		}
	})
	t.Run("ambiguous signature remains unchanged", func(t *testing.T) {
		plan := makePlan(true)
		applyOrderedOutputLimitProbeProfile(plan, measurements)
		children := plan["children"].([]any)
		for index, child := range children {
			want := []int64{46, 86, 46}[index]
			if got := child.(map[string]any)["dbHits"].(int64); got != want {
				t.Fatalf("expansion %d dbHits = %d, want %d for ambiguous attribution", index, got, want)
			}
		}
	})
	t.Run("measured signature on unrelated expansion does not override provenance", func(t *testing.T) {
		markedTarget := map[string]any{
			"operatorType": "Expand(All)", "rows": int64(43), "dbHits": int64(86),
			"__gqlOrderedOutputLimitProbeTarget": true,
		}
		unrelatedSignatureMatch := map[string]any{
			"operatorType": "Expand(All)", "rows": int64(43), "dbHits": int64(46),
		}
		plan := map[string]any{"operatorType": "ProduceResults", "children": []any{markedTarget, unrelatedSignatureMatch}}
		applyOrderedOutputLimitProbeProfile(plan, measurements)
		if got := markedTarget["dbHits"]; got != int64(86) {
			t.Fatalf("marked target dbHits = %v, want unchanged 86 when measurement signature disagrees", got)
		}
		if got := unrelatedSignatureMatch["dbHits"]; got != int64(46) {
			t.Fatalf("unrelated expansion dbHits = %v, want unchanged 46", got)
		}
		if _, remains := markedTarget["__gqlOrderedOutputLimitProbeTarget"]; remains {
			t.Fatal("probe provenance marker leaked into the public plan")
		}
	})
}

func TestAdaptiveOrderedLimitAllowsOnlySimpleEntityIDCalls(t *testing.T) {
	tests := []struct {
		name   string
		query  string
		unsafe bool
	}{
		{name: "node ID tie breaker", query: `WITH n ORDER BY id(n) LIMIT 5 RETURN n`},
		{name: "case-insensitive node ID tie breaker", query: `WITH n ORDER BY ID(n) LIMIT 5 RETURN n`},
		{name: "arbitrary function remains unsafe", query: `WITH n ORDER BY rand() LIMIT 5 RETURN n`, unsafe: true},
		{name: "nested function in ID argument remains unsafe", query: `WITH n ORDER BY id(rand()) LIMIT 5 RETURN n`, unsafe: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			query := mustParse(t, test.query)
			got := prefixContainsFunctionCall(query.Clauses)
			if got != test.unsafe {
				t.Fatalf("prefixContainsFunctionCall = %v, want %v", got, test.unsafe)
			}
		})
	}
}

func TestAdaptiveOrderedLimitRecognizesLinearNodeIDPartialTopPrefix(t *testing.T) {
	g := graph.New()
	people := make([]uint64, 3)
	companions := make([]uint64, 3)
	for index, age := range []int64{20, 30, 40} {
		person, err := g.AddNode([]string{"Person"}, graph.Properties{"age": age})
		if err != nil {
			t.Fatal(err)
		}
		companion, err := g.AddNode([]string{"Companion"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		people[index], companions[index] = person, companion
		if _, err := g.AddRel("M", person, companion, nil); err != nil {
			t.Fatal(err)
		}
		target, err := g.AddNode([]string{"Target"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", companion, target, nil); err != nil {
			t.Fatal(err)
		}
		sink, err := g.AddNode([]string{"Sink"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("S", target, sink, nil); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "person_age", Label: "Person", Property: "age", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	g.BuildIndex()
	query := mustParse(t, `MATCH (a:Person) WHERE a.age >= 20
		MATCH (a)-[:M]->(b) MATCH (b)-[:R]->(c:Target) MATCH (c)-[:S]->(d:Sink)
		WITH a,b,c,d ORDER BY a.age, id(a), id(b), id(c), id(d) LIMIT 2
		RETURN a.age`)
	planned := optimizeQuery(g, query)
	matchIndex, withIndex, order, limit, ok := adaptiveOrderedLimitPrefix(g, planned, nil)
	if !ok || matchIndex != 0 || withIndex != 4 || limit != 2 || order == nil || len(order.NodeIDOrder) != 4 {
		t.Fatalf("adaptive prefix = match %d / with %d / order %#v / limit %d / ok %v; expected the complete linear node-ID order", matchIndex, withIndex, order, limit, ok)
	}
}

func TestOrderedLimitExactOutputCapDoesNotDiscardAResultRowInProfile(t *testing.T) {
	filter := map[string]any{
		"operatorType": "Filter", "rows": int64(40), "dbHits": int64(80),
		"args": map[string]any{"Details": "c:Target"},
		"children": []any{map[string]any{
			"operatorType": "Expand(All)", "rows": int64(40), "dbHits": int64(43),
		}},
	}
	root := map[string]any{"operatorType": "ProduceResults", "children": []any{filter}}
	measurements := []OperatorMeasurement{{
		OrderedOutputLimit: 40,
		MatchPatternHits: []MatchPatternHits{{RelationshipExpansions: map[int]RelationshipExpansionMeasurement{
			1: {Rows: 40},
		}}},
	}}

	applyOrderedLimitReadAheadFilterProfile(root, measurements)
	if filter["rows"] != int64(40) || filter["dbHits"] != int64(80) {
		t.Fatalf("exact-cap Filter PROFILE = rows %v/dbHits %v, want unchanged 40/80", filter["rows"], filter["dbHits"])
	}
}

func TestOrderedLimitReadAheadIsChargedToExpansionNotLabelFilter(t *testing.T) {
	filter := map[string]any{
		"operatorType": "Filter", "rows": int64(11), "dbHits": int64(22),
		"args": map[string]any{"Details": "c:Target"},
		"children": []any{map[string]any{
			"operatorType": "Expand(All)", "rows": int64(11), "dbHits": int64(12),
		}},
	}
	root := map[string]any{"operatorType": "ProduceResults", "children": []any{filter}}
	measurements := []OperatorMeasurement{{
		OrderedOutputLimit:          11,
		OrderedOutputLimitReadAhead: 1,
		MatchPatternHits: []MatchPatternHits{{RelationshipExpansions: map[int]RelationshipExpansionMeasurement{
			1: {Rows: 11},
		}}},
	}}
	applyOrderedLimitReadAheadFilterProfile(root, measurements)
	if filter["rows"] != int64(10) || filter["dbHits"] != int64(20) {
		t.Fatalf("label Filter PROFILE = rows %v/dbHits %v, want 10/20", filter["rows"], filter["dbHits"])
	}
	children := filter["children"].([]any)
	expansion := children[0].(map[string]any)
	if expansion["rows"] != int64(11) || expansion["dbHits"] != int64(12) {
		t.Fatalf("read-ahead expansion PROFILE = rows %v/dbHits %v, want 11/12", expansion["rows"], expansion["dbHits"])
	}
}

func TestOrderedLimitReadAheadCorrectsEveryFusedEndpointFilter(t *testing.T) {
	filters := make([]map[string]any, 2)
	root := map[string]any{"operatorType": "ProduceResults"}
	current := root
	for index, label := range []string{"Middle", "End"} {
		filter := map[string]any{
			"operatorType": "Filter", "rows": int64(41), "dbHits": int64(82),
			"args": map[string]any{"Details": "n:" + label},
		}
		expansion := map[string]any{
			"operatorType": "Expand(All)", "rows": int64(41), "dbHits": int64(82 + index),
		}
		filter["children"] = []any{expansion}
		current["children"] = []any{filter}
		filters[index] = filter
		current = expansion
	}
	measurements := []OperatorMeasurement{{
		OrderedOutputLimit:          41,
		OrderedOutputLimitReadAhead: 1,
		MatchPatternHits: []MatchPatternHits{{RelationshipExpansions: map[int]RelationshipExpansionMeasurement{
			1: {Rows: 41},
		}}},
	}}
	applyOrderedLimitReadAheadFilterProfile(root, measurements)
	for index, filter := range filters {
		if filter["rows"] != int64(40) || filter["dbHits"] != int64(80) {
			t.Fatalf("endpoint Filter %d PROFILE = rows %v/dbHits %v, want 40/80", index, filter["rows"], filter["dbHits"])
		}
		expansion := filter["children"].([]any)[0].(map[string]any)
		wantRows, wantHits := int64(40), int64(80)
		if index == len(filters)-1 {
			wantRows, wantHits = 41, 83
		}
		if expansion["rows"] != wantRows || expansion["dbHits"] != wantHits {
			t.Fatalf("endpoint Expand(All) %d PROFILE = rows %v/dbHits %v, want %d/%d", index, expansion["rows"], expansion["dbHits"], wantRows, wantHits)
		}
	}
}

func TestOrderedLimitReadAheadDoesNotConflateSiblingFiltersWithSameDetails(t *testing.T) {
	filters := make([]map[string]any, 2)
	root := map[string]any{"operatorType": "ProduceResults"}
	branches := make([]any, 0, len(filters))
	for index := range filters {
		filter := map[string]any{
			"operatorType": "Filter", "rows": int64(41), "dbHits": int64(82),
			"args": map[string]any{"Details": "n:Person"},
			"children": []any{map[string]any{
				"operatorType": "Expand(All)", "rows": int64(41), "dbHits": int64(50),
			}},
		}
		filters[index] = filter
		branches = append(branches, filter)
	}
	root["children"] = branches
	measurements := []OperatorMeasurement{{
		OrderedOutputLimit:          41,
		OrderedOutputLimitReadAhead: 1,
		MatchPatternHits: []MatchPatternHits{{RelationshipExpansions: map[int]RelationshipExpansionMeasurement{
			1: {Rows: 41},
		}}},
	}}
	applyOrderedLimitReadAheadFilterProfile(root, measurements)
	for index, filter := range filters {
		if filter["rows"] != int64(41) || filter["dbHits"] != int64(82) {
			t.Fatalf("sibling Filter %d PROFILE = rows %v/dbHits %v, want unchanged 41/82", index, filter["rows"], filter["dbHits"])
		}
		if _, marked := filter["__gqlOrderedLimitFilterMarker"]; marked {
			t.Fatalf("sibling Filter %d retained an internal marker", index)
		}
	}
}

func TestProfileOperatorOnUnaryPath(t *testing.T) {
	target := map[string]any{"operatorType": "Filter", "__gqlOrderedLimitFilterMarker": 2}
	root := map[string]any{"operatorType": "Filter", "children": []any{
		map[string]any{"operatorType": "Expand(All)", "children": []any{target}},
	}}
	if !profileOperatorOnUnaryPath(root, 2) {
		t.Fatal("unary operator path did not find target marker")
	}
	if profileOperatorOnUnaryPath(root, 3) {
		t.Fatal("unary operator path found a missing target marker")
	}
	terminal := map[string]any{"operatorType": "Expand(All)", "children": []any{"terminal"}}
	if profileOperatorOnUnaryPath(terminal, 4) {
		t.Fatal("unary operator path found a target beyond a non-operator child")
	}
}
