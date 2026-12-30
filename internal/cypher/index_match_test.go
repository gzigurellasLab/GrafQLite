package cypher

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/diskstorage"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func mustParse(t *testing.T, src string) *Query {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return q
}

func seedPeople(t *testing.T, g *graph.Graph) {
	t.Helper()
	for _, q := range []string{
		`CREATE (:Person {name: "Alice", age: 30})`,
		`CREATE (:Person {name: "Bob", age: 41})`,
	} {
		if _, err := ExecParams(g, mustParse(t, q), nil); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
}

func TestMatchUsesIndexPointLookup(t *testing.T) {
	g := graph.New()
	seedPeople(t, g)

	res := runP(t, g, `MATCH (n:Person {name: "Alice"}) RETURN n.name AS name, n.age AS age`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" || res.Rows[0][1] != int64(30) {
		t.Fatalf("index-backed match returned %+v", res.Rows)
	}

	// A second equality constraint that the index cannot use alone (age) must still narrow correctly.
	res = runP(t, g, `MATCH (n:Person {name: "Bob", age: 41}) RETURN n.name AS name`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Bob" {
		t.Fatalf("two-constraint index match returned %+v", res.Rows)
	}
}

func TestMatchIndexFallbackOnEmptyProbe(t *testing.T) {
	g := graph.New()
	seedPeople(t, g)

	// No Person has age 999: the point lookup comes back empty and must fall back to a full label scan,
	// which then filters everything out. Result is simply no rows (no error).
	res := runP(t, g, `MATCH (n:Person {age: 999}) RETURN n.name AS name`, nil)
	if res.RowCount() != 0 {
		t.Fatalf("expected no matches for age 999, got %+v", res.Rows)
	}

	// A present value still resolves through the same code path.
	res = runP(t, g, `MATCH (n:Person {age: 41}) RETURN n.name AS name`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Bob" {
		t.Fatalf("index fallback match for age 41 returned %+v", res.Rows)
	}
}

func TestMatchNumericCoercionStillMatches(t *testing.T) {
	g := graph.New()
	if _, err := ExecParams(g, mustParse(t, `CREATE (:Num {v: 5})`), nil); err != nil {
		t.Fatal(err)
	}
	// Stored as int64; querying with an equivalent integer literal resolves via the index.
	res := runP(t, g, `MATCH (n:Num {v: 5}) RETURN n.v AS v`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != int64(5) {
		t.Fatalf("int equality match returned %+v", res.Rows)
	}
}

func TestTextIndexPredicatesUseTextIndexCandidatesAcrossStorageEngines(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(t *testing.T) (graph.StorageEngine, func())
	}{
		{"memory", func(*testing.T) (graph.StorageEngine, func()) { return graph.NewEngine(), func() {} }},
		{"dense", func(*testing.T) (graph.StorageEngine, func()) { return graph.NewDense(), func() {} }},
		{"disk", func(t *testing.T) (graph.StorageEngine, func()) {
			engine, err := diskstorage.NewDiskStorage(t.TempDir(), 8)
			if err != nil {
				t.Fatal(err)
			}
			return engine, func() { _ = engine.Close() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, closeEngine := tc.new(t)
			defer closeEngine()
			g := graph.NewWithEngine(engine)
			for _, seed := range []string{
				`CREATE (:Doc {title: "GraphQLite guide"}), (:Doc {title: "A graph database"}), (:Doc {title: "Lite graph"}), (:Doc {title: "unrelated"})`,
				`CREATE (:Src)-[:MENTIONS {body: "GraphQLite is a graph database"}]->(:Dst), (:Src)-[:MENTIONS {body: "ordinary text"}]->(:Dst), (:Other)-[:MENTIONS {body: "graph  database"}]->(:Dst)`,
			} {
				if _, err := Exec(g, mustParse(t, seed)); err != nil {
					t.Fatal(err)
				}
			}
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{
				{Name: "doc_title_text", Label: "Doc", Property: "title", Type: "TEXT"},
				{Name: "mentions_body_text", RelationshipType: "MENTIONS", Property: "body", Type: "TEXT", EntityType: "RELATIONSHIP"},
			})
			g.SetIndexCatalog(catalog)
			for _, test := range []struct {
				query string
				want  []any
			}{
				{`MATCH (n:Doc) WHERE n.title STARTS WITH "Graph" RETURN n.title ORDER BY n.title`, []any{"GraphQLite guide"}},
				{`MATCH (n:Doc) WHERE n.title ENDS WITH "graph" RETURN n.title ORDER BY n.title`, []any{"Lite graph"}},
				{`CYPHER 25 MATCH (n:Doc) USING TEXT INDEX SEEK n:Doc(title) WHERE n.title CONTAINS "raphQ" RETURN n.title`, []any{"GraphQLite guide"}},
				{`MATCH (:Src)-[r:MENTIONS]->(:Dst) WHERE r.body CONTAINS "graph database" RETURN r.body`, []any{"GraphQLite is a graph database"}},
			} {
				result, err := Exec(g, mustParse(t, test.query))
				if err != nil || !reflect.DeepEqual(col(result, 0), test.want) {
					t.Errorf("%s returned %#v, %v; want %#v", test.query, col(result, 0), err, test.want)
				}
			}
			profiled, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (n:Doc) USING TEXT INDEX SEEK n:Doc(title) WHERE n.title CONTAINS "raphQ" RETURN n.title`))
			if err != nil || !reflect.DeepEqual(col(profiled, 0), []any{"GraphQLite guide"}) {
				t.Fatalf("PROFILEd %s TEXT seek rows=%#v err=%v", tc.name, col(profiled, 0), err)
			}
			seek := findPlanOperatorByType(profiled.Profile, "NodeIndexSeekByRange")
			if seek == nil || seek["dbHits"].(int64) <= 0 {
				t.Fatalf("%s PROFILE did not account for its TEXT index access: %#v", tc.name, profiled.Profile)
			}
			if tc.name == "disk" && seek["dbHits"].(int64) < 10 {
				t.Fatalf("Disk PROFILE omitted measured posting lookups/comparisons: %#v", profiled.Profile)
			}
			if tc.name == "disk" {
				relationshipProfile, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (:Src)-[r:MENTIONS]->(:Dst) USING TEXT INDEX SEEK r:MENTIONS(body) WHERE r.body CONTAINS "graph database" RETURN r.body`))
				if err != nil || !reflect.DeepEqual(col(relationshipProfile, 0), []any{"GraphQLite is a graph database"}) {
					t.Fatalf("PROFILEd relationship TEXT seek rows=%#v err=%v", col(relationshipProfile, 0), err)
				}
				seek := findPlanOperatorByType(relationshipProfile.Profile, "DirectedRelationshipIndexSeekByRange")
				if seek == nil || seek["dbHits"].(int64) < 20 {
					t.Fatalf("relationship PROFILE omitted measured TEXT posting work: %#v", relationshipProfile.Profile)
				}
			}
			if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) USING TEXT INDEX SEEK n:Doc(title) WHERE n.title > "GraphQLite guide" RETURN n.title`)); err == nil {
				t.Fatal("TEXT hint with a range predicate was accepted")
			}
			if _, err := Exec(g, mustParse(t, `MATCH (n:Doc {title: "unrelated"}) SET n.title = "GraphQLite updated"`)); err != nil {
				t.Fatal(err)
			}
			updated, err := Exec(g, mustParse(t, `MATCH (n:Doc) WHERE n.title STARTS WITH "Graph" RETURN n.title ORDER BY n.title`))
			if err != nil || !reflect.DeepEqual(col(updated, 0), []any{"GraphQLite guide", "GraphQLite updated"}) {
				t.Fatalf("text candidates after mutation = %#v, err=%v", col(updated, 0), err)
			}
		})
	}
}

func TestNumericEqualityFallbackDetectsNestedAndTypedNumericValues(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  bool
	}{
		{name: "int", value: int(1), want: true},
		{name: "int8", value: int8(1), want: true},
		{name: "int16", value: int16(1), want: true},
		{name: "int32", value: int32(1), want: true},
		{name: "int64", value: int64(1), want: true},
		{name: "uint", value: uint(1), want: true},
		{name: "uint8", value: uint8(1), want: true},
		{name: "uint16", value: uint16(1), want: true},
		{name: "uint32", value: uint32(1), want: true},
		{name: "uint64", value: uint64(1), want: true},
		{name: "float32", value: float32(1), want: true},
		{name: "float64", value: float64(1), want: true},
		{name: "nested list", value: []any{"x", []any{int64(1)}}, want: true},
		{name: "nested membership", value: indexMembershipValues{values: []any{"x", float64(1)}}, want: true},
		{name: "nested map", value: map[string]any{"outer": map[string]any{"n": int32(1)}}, want: true},
		{name: "typed int slice", value: []int64{1}, want: true},
		{name: "empty typed int slice", value: []int64{}},
		{name: "typed float slice", value: []float64{1}, want: true},
		{name: "empty typed float slice", value: []float64{}},
		{name: "typed float32 slice", value: []float32{1}, want: true},
		{name: "empty typed float32 slice", value: []float32{}},
		{name: "empty list", value: []any{}},
		{name: "empty membership", value: indexMembershipValues{}},
		{name: "string", value: "1"},
		{name: "boolean", value: true},
		{name: "nil", value: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containsNumericEqualityValue(tt.value); got != tt.want {
				t.Fatalf("containsNumericEqualityValue(%#v) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}

	if !hasNumericEqualityValue(map[string]any{"first": "none", "nested": []any{map[string]any{"value": int64(2)}}}) {
		t.Fatal("hasNumericEqualityValue missed a nested numeric value")
	}
	if hasNumericEqualityValue(map[string]any{"first": "none", "second": nil, "empty": []float64{}}) {
		t.Fatal("hasNumericEqualityValue reported a non-numeric value")
	}
}

func TestIndexedEqualityMatchesCypherNumericAndListSemanticsAcrossEngines(t *testing.T) {
	engines := []struct {
		name string
		new  func(t *testing.T) (graph.StorageEngine, func())
	}{
		{"memory", func(*testing.T) (graph.StorageEngine, func()) { return graph.NewEngine(), func() {} }},
		{"dense", func(*testing.T) (graph.StorageEngine, func()) { return graph.NewDense(), func() {} }},
		{"disk", func(t *testing.T) (graph.StorageEngine, func()) {
			engine, err := diskstorage.NewDiskStorage(t.TempDir(), 8)
			if err != nil {
				t.Fatal(err)
			}
			return engine, func() { _ = engine.Close() }
		}},
	}
	queries := []string{
		`MATCH (n:Num {v: 5.0}) RETURN count(n)`,
		`MATCH (n:Num) WHERE n.v = 5.0 RETURN count(n)`,
		`MATCH (n:Num {values: [5.0]}) RETURN count(n)`,
		`MATCH (n:Num) WHERE n.values = [5.0] RETURN count(n)`,
		`MATCH (:Src)-[r:R {v: 5.0}]->(:Dst) RETURN count(r)`,
		`MATCH (:Src)-[r:R]->(:Dst) WHERE r.v = 5.0 RETURN count(r)`,
		`MATCH (:Src)-[r:R {values: [5.0]}]->(:Dst) RETURN count(r)`,
		`MATCH (:Src)-[r:R]->(:Dst) WHERE r.values = [5.0] RETURN count(r)`,
	}
	for _, engineCase := range engines {
		t.Run(engineCase.name, func(t *testing.T) {
			engine, closeEngine := engineCase.new(t)
			defer closeEngine()
			g := graph.NewWithEngine(engine)
			for _, seed := range []string{
				`CREATE (:Num {v: 5, values: [5]}), (:Num {v: 5.0, values: [5.0]})`,
				`CREATE (:Src)-[:R {v: 5, values: [5]}]->(:Dst), (:Src)-[:R {v: 5.0, values: [5.0]}]->(:Dst)`,
			} {
				if _, err := Exec(g, mustParse(t, seed)); err != nil {
					t.Fatalf("seed graph: %v", err)
				}
			}
			if dense, ok := engine.(*graph.DenseStorage); ok {
				dense.BuildCSR()
			}
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{
				{Name: "num_v", Label: "Num", Property: "v", Type: "RANGE"},
				{Name: "num_values", Label: "Num", Property: "values", Type: "RANGE"},
				{Name: "r_v", RelationshipType: "R", Property: "v", Type: "RANGE", EntityType: "RELATIONSHIP"},
				{Name: "r_values", RelationshipType: "R", Property: "values", Type: "RANGE", EntityType: "RELATIONSHIP"},
			})
			g.SetIndexCatalog(catalog)
			for _, query := range queries {
				result, err := Exec(g, mustParse(t, query))
				if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != int64(2) {
					t.Errorf("numeric equality query %q returned %#v, %v; want count=2", query, result.Rows, err)
				}
			}
		})
	}
}

func TestNodeIndexProbeSelection(t *testing.T) {
	g := graph.New()
	cases := []struct {
		name string
		ne   NodeElem
		want bool
	}{
		{"no props", NodeElem{Labels: []string{"A"}}, false},
		{"multi label", NodeElem{Labels: []string{"A", "B"}, Props: map[string]Expr{"k": LitExpr{Val: 1}}}, false},
		{"param not literal", NodeElem{Labels: []string{"A"}, Props: map[string]Expr{"k": ParamExpr{Name: "$p"}}}, false},
		{"literal probe", NodeElem{Labels: []string{"A"}, Props: map[string]Expr{"k": LitExpr{Val: 1}}}, true},
	}
	for _, c := range cases {
		_, _, _, ok := nodeIndexProbe(g, c.ne)
		if ok != c.want {
			t.Errorf("nodeIndexProbe(%s) = %v, want %v", c.name, ok, c.want)
		}
	}
}

func TestNodeIndexProbePrefersMostSelective(t *testing.T) {
	g := graph.New()
	// Two constraints on the same label; "rare" matches one node, "common" matches two. The probe should
	// pick "rare" (lower cardinality).
	for _, q := range []string{
		`CREATE (:P {rare: "x", common: "a"})`,
		`CREATE (:P {rare: "y", common: "b"})`,
		`CREATE (:P {rare: "z", common: "a"})`, // makes common="a" match two nodes
	} {
		if _, err := ExecParams(g, mustParse(t, q), nil); err != nil {
			t.Fatal(err)
		}
	}
	ne := NodeElem{Labels: []string{"P"}, Props: map[string]Expr{
		"common": LitExpr{Val: "a"}, // cardinality 2
		"rare":   LitExpr{Val: "x"}, // cardinality 1
	}}
	label, key, val, ok := nodeIndexProbe(g, ne)
	if !ok || label != "P" || key != "rare" || val != "x" {
		t.Fatalf("nodeIndexProbe picked (%s,%s=%v), want (P,rare=x)", label, key, val)
	}
}

func TestNodeSchemaIndexProbeSelectsCompositeEqualityPrefix(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{
		Name: "person_tenant_email", Label: "Person", Properties: []string{"tenant", "email"}, Type: "RANGE",
	}})
	g.SetIndexCatalog(catalog)
	pattern := NodeElem{Var: "n", Labels: []string{"Person"}, Props: map[string]Expr{
		"tenant": LitExpr{Val: "acme"},
		"email":  LitExpr{Val: "ada@example.com"},
	}}
	label, values, ok := nodeSchemaIndexProbeForRow(g, NewEvalCtx(g, nil), nil, pattern)
	if !ok || label != "Person" || len(values) != 2 || values["tenant"] != "acme" || values["email"] != "ada@example.com" {
		t.Fatalf("composite schema-index probe = %q, %#v, %v", label, values, ok)
	}
}

func TestRelationshipCompositeIndexMatchAcrossStorageEngines(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(t *testing.T) (*graph.Graph, func())
	}{
		{"in-memory", func(t *testing.T) (*graph.Graph, func()) { return graph.New(), func() {} }},
		{"dense", func(t *testing.T) (*graph.Graph, func()) {
			engine := graph.NewDense()
			return graph.NewWithEngine(engine), func() {}
		}},
		{"disk", func(t *testing.T) (*graph.Graph, func()) {
			engine, err := diskstorage.NewDiskStorage(t.TempDir(), 8)
			if err != nil {
				t.Fatal(err)
			}
			return graph.NewWithEngine(engine), func() { _ = engine.Close() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, closeEngine := tc.new(t)
			defer closeEngine()
			start, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Start"})
			if err != nil {
				t.Fatal(err)
			}
			match, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Match"})
			if err != nil {
				t.Fatal(err)
			}
			decoy, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Decoy"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("KNOWS", start, match, graph.Properties{"tenant": "acme", "email": "ada@example.com"}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("KNOWS", start, decoy, graph.Properties{"tenant": "other", "email": "ada@example.com"}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 32; i++ {
				endpoint, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Noise"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("KNOWS", start, endpoint, graph.Properties{"tenant": "other", "email": "noise@example.com"}); err != nil {
					t.Fatal(err)
				}
			}
			if dense, ok := g.Engine().(*graph.DenseStorage); ok {
				dense.BuildCSR()
			}
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{{
				Name: "knows_tenant_email", RelationshipType: "KNOWS", Properties: []string{"tenant", "email"}, Type: "RANGE", EntityType: "RELATIONSHIP",
			}})
			g.SetIndexCatalog(catalog)
			query := `PROFILE MATCH (a:Person {name: "Start"})-[r:KNOWS {tenant: "acme", email: "ada@example.com"}]->(b) RETURN b.name`
			result, err := Exec(g, mustParse(t, query))
			if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != "Match" {
				t.Fatalf("relationship indexed MATCH = %#v, err=%v", result, err)
			}
			profiledOperator := findPlanOperatorByType(result.Profile, "RelationshipIndexSeek")
			indexedHits, ok := profiledOperator["dbHits"].(int64)
			if !ok || indexedHits == 0 {
				t.Fatalf("relationship index PROFILE dbHits = %#v", result.Profile)
			}
			if !planOperatorMatchesExpected(profiledOperator["operatorType"], "RelationshipIndexSeek") || !strings.Contains(profiledOperator["args"].(map[string]any)["Details"].(string), "knows_tenant_email") {
				t.Fatalf("relationship index missing from PROFILE plan: %#v", profiledOperator)
			}
			indexedEstimate, ok := profiledOperator["estimatedRows"].(float64)
			if !ok {
				t.Fatalf("relationship index estimatedRows = %#v", profiledOperator)
			}
			g.SetIndexCatalog(nil)
			scanned, err := Exec(g, mustParse(t, query))
			if err != nil || len(scanned.Rows) != 1 || scanned.Rows[0][0] != "Match" {
				t.Fatalf("relationship scan MATCH = %#v, err=%v", scanned, err)
			}
			scannedOperator := findPlanOperatorByType(scanned.Profile, "Expand(All)")
			scanHits, ok := scannedOperator["dbHits"].(int64)
			if !ok || indexedHits >= scanHits {
				t.Fatalf("relationship property index did not reduce PROFILE dbHits: indexed=%#v scan=%#v", result.Profile, scanned.Profile)
			}
			if scannedOperator["operatorType"] != "Expand(All)" {
				t.Fatalf("unindexed relationship query plan = %#v", scannedOperator)
			}
			scanEstimate, ok := scannedOperator["estimatedRows"].(float64)
			if !ok || indexedEstimate >= scanEstimate {
				t.Fatalf("relationship property index did not improve cardinality estimate: indexed=%v scan=%v", indexedEstimate, scanEstimate)
			}
		})
	}
}

func TestWhereEqualityUsesCompositeRelationshipRangeIndexInPlanAndExecution(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Start"})
	if err != nil {
		t.Fatal(err)
	}
	wanted, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Wanted"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("KNOWS", start, wanted, graph.Properties{"tenant": "acme", "email": "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		endpoint, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Noise"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("KNOWS", start, endpoint, graph.Properties{"tenant": "other", "email": "noise-" + strconv.Itoa(i) + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{
		Name: "knows_tenant_email", RelationshipType: "KNOWS", Properties: []string{"tenant", "email"}, Type: "RANGE", EntityType: "RELATIONSHIP",
	}})
	g.SetIndexCatalog(catalog)
	query := `MATCH (a:Person {name: "Start"})-[r:KNOWS]->(b) WHERE r.tenant = $tenant AND r.email = "ada@example.com" RETURN b.name`
	params := Params{"tenant": "acme"}
	profiled, err := ExecParams(g, mustParse(t, "PROFILE "+query), params)
	if err != nil || !reflect.DeepEqual(profiled.Rows, [][]any{{"Wanted"}}) {
		t.Fatalf("relationship WHERE index result = %#v, err=%v", profiled.Rows, err)
	}
	matchPlan := findPlanOperatorByType(profiled.Profile, "RelationshipIndexSeek")
	if !planOperatorMatchesExpected(matchPlan["operatorType"], "RelationshipIndexSeek") || !strings.Contains(matchPlan["args"].(map[string]any)["Details"].(string), "knows_tenant_email") {
		t.Fatalf("relationship WHERE predicate did not select the composite index: %#v", matchPlan)
	}
	indexedHits := matchPlan["dbHits"].(int64)
	g.SetIndexCatalog(nil)
	scanned, err := ExecParams(g, mustParse(t, "PROFILE "+query), params)
	if err != nil || !reflect.DeepEqual(scanned.Rows, [][]any{{"Wanted"}}) {
		t.Fatalf("relationship WHERE scan result = %#v, err=%v", scanned.Rows, err)
	}
	scanPlan := findPlanOperatorByType(scanned.Profile, "Expand(All)")
	if scanPlan["operatorType"] != "Expand(All)" || indexedHits >= scanPlan["dbHits"].(int64) {
		t.Fatalf("relationship property index did not lower execution work: indexed=%#v scanned=%#v", matchPlan, scanPlan)
	}
}

func TestCompositeRangeIndexUsesEqualityPrefixAndRangePredicate(t *testing.T) {
	t.Run("node", func(t *testing.T) {
		g := graph.New()
		for score := int64(0); score < 1000; score++ {
			tenant := "other"
			if score >= 990 {
				tenant = "wanted"
			}
			if _, err := g.AddNode([]string{"Record"}, graph.Properties{"tenant": tenant, "score": score}); err != nil {
				t.Fatal(err)
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "record_tenant_score", Label: "Record", Properties: []string{"tenant", "score"}, Type: "RANGE"}})
		g.SetIndexCatalog(catalog)
		query := `PROFILE MATCH (n:Record) WHERE n.tenant = "wanted" AND n.score >= 995 RETURN n.score ORDER BY n.score`
		indexed, err := Exec(g, mustParse(t, query))
		if err != nil || !reflect.DeepEqual(col(indexed, 0), []any{int64(995), int64(996), int64(997), int64(998), int64(999)}) {
			t.Fatalf("composite node range seek rows=%#v err=%v", indexed.Rows, err)
		}
		plan := findPlanOperatorByType(indexed.Profile, "NodeIndexSeek")
		if plan["operatorType"] != "NodeIndexSeek" || !strings.Contains(plan["args"].(map[string]any)["Details"].(string), "record_tenant_score") {
			t.Fatalf("composite node range plan = %#v", plan)
		}
		if plan["estimatedRows"] != 1.9186832980505137 {
			t.Fatalf("composite node range estimate = %#v, want Neo4j composite-statistics estimate 1.9186832980505137", plan["estimatedRows"])
		}
		indexedHits := plan["dbHits"].(int64)
		if _, err := g.AddNode([]string{"Record"}, graph.Properties{"tenant": int64(1), "score": int64(1001)}); err != nil {
			t.Fatal(err)
		}
		coerced, err := Exec(g, mustParse(t, `MATCH (n:Record) WHERE n.tenant = 1.0 AND n.score >= 1000 RETURN n.score`))
		if err != nil || !reflect.DeepEqual(col(coerced, 0), []any{int64(1001)}) {
			t.Fatalf("composite numeric-coercion fallback rows=%#v err=%v", coerced.Rows, err)
		}
		g.SetIndexCatalog(nil)
		scanned, err := Exec(g, mustParse(t, query))
		if err != nil || !reflect.DeepEqual(scanned.Rows, indexed.Rows) {
			t.Fatalf("composite node range scan rows=%#v err=%v", scanned.Rows, err)
		}
		scan := findPlanOperatorByType(scanned.Profile, "NodeByLabelScan")
		if scan == nil {
			t.Fatalf("unindexed node plan = %#v", scanned.Profile)
		}
		if indexedHits >= scan["dbHits"].(int64) {
			t.Fatalf("composite node seek did not reduce dbHits: indexed=%d scan=%d", indexedHits, scan["dbHits"])
		}
	})

	t.Run("relationship", func(t *testing.T) {
		g := graph.New()
		start, err := g.AddNode([]string{"Anchor"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for score := int64(0); score < 1000; score++ {
			tenant := "other"
			if score >= 990 {
				tenant = "wanted"
			}
			end, err := g.AddNode([]string{"Target"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("ROUTE", start, end, graph.Properties{"tenant": tenant, "score": score}); err != nil {
				t.Fatal(err)
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "route_tenant_score", RelationshipType: "ROUTE", Properties: []string{"tenant", "score"}, Type: "RANGE", EntityType: "RELATIONSHIP"}})
		g.SetIndexCatalog(catalog)
		query := `PROFILE MATCH (:Anchor)-[r:ROUTE]->(:Target) WHERE r.tenant = "wanted" AND r.score >= 995 RETURN r.score ORDER BY r.score`
		indexed, err := Exec(g, mustParse(t, query))
		if err != nil || !reflect.DeepEqual(col(indexed, 0), []any{int64(995), int64(996), int64(997), int64(998), int64(999)}) {
			t.Fatalf("composite relationship range seek rows=%#v err=%v", indexed.Rows, err)
		}
		plan := findPlanOperatorByType(indexed.Profile, "RelationshipIndexSeek")
		if !planOperatorMatchesExpected(plan["operatorType"], "RelationshipIndexSeek") || !strings.Contains(plan["args"].(map[string]any)["Details"].(string), "route_tenant_score") {
			t.Fatalf("composite relationship range plan = %#v", plan)
		}
		if plan["estimatedRows"] != float64(5) {
			t.Fatalf("composite relationship range estimate = %#v, want 5", plan["estimatedRows"])
		}
		indexedHits := plan["dbHits"].(int64)
		g.SetIndexCatalog(nil)
		scanned, err := Exec(g, mustParse(t, query))
		if err != nil || !reflect.DeepEqual(scanned.Rows, indexed.Rows) {
			t.Fatalf("composite relationship range scan rows=%#v err=%v", scanned.Rows, err)
		}
		scan := findPlanOperatorByType(scanned.Profile, "Expand(All)")
		if indexedHits >= scan["dbHits"].(int64) {
			t.Fatalf("composite relationship seek did not reduce dbHits: indexed=%d scan=%d", indexedHits, scan["dbHits"])
		}
	})
}

func TestRelationshipRangeIndexSeekGuardAndTwoSidedPredicate(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Src)-[:SCORED {score: 3}]->(:Dst), (:Src)-[:SCORED {score: 9}]->(:Dst)`)); err != nil {
		t.Fatal(err)
	}
	g.SetIndexCatalog(graph.NewIndexCatalog())
	g.IndexCatalog().SetPropertyIndexes([]graph.PropertyIndex{{
		Name: "scored_score_range", RelationshipType: "SCORED", Property: "score", Type: "RANGE", EntityType: "RELATIONSHIP",
	}})
	pattern := Pattern{Elements: []PatternElem{
		NodeElem{Var: "a"},
		RelElem{Var: "r", Types: []string{"SCORED"}},
		NodeElem{Var: "b"},
	}}
	ctx := &EvalCtx{
		g: g,
		rangeIndexPredicates: map[string]map[string]IndexRangePredicate{
			"r": {"score": {Operator: ">=", Value: LitExpr{Val: int64(1)}, SecondOperator: "<=", SecondValue: LitExpr{Val: int64(4)}}},
		},
	}
	matched, eligible, err := matchSingleRelationshipRangeIndexSeek(g, ctx, []matchFrame{{r: row{}}}, pattern)
	if err != nil || !eligible || len(matched) != 1 {
		t.Fatalf("two-sided relationship range seek = rows %d, eligible %v, err %v", len(matched), eligible, err)
	}
	ctx.indexPredicates = map[string]map[string]Expr{"r": {"score": VarExpr{Name: "outerValue"}}}
	if _, eligible, err := matchSingleRelationshipRangeIndexSeek(g, ctx, []matchFrame{{r: row{}}}, pattern); err != nil || eligible {
		t.Fatalf("correlated relationship index predicate should fall back, eligible %v, err %v", eligible, err)
	}
}

func TestCompositeRangeIndexUsesMultipleEqualityPrefixProperties(t *testing.T) {
	t.Run("node", func(t *testing.T) {
		g := graph.New()
		for _, region := range []string{"north", "south"} {
			for _, tenant := range []string{"wanted", "other"} {
				for score := int64(0); score < 8; score++ {
					if _, err := g.AddNode([]string{"MultiPrefixRecord"}, graph.Properties{
						"region": region, "tenant": tenant, "score": score,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{
			Name: "multi_prefix_record", Label: "MultiPrefixRecord",
			Properties: []string{"region", "tenant", "score"}, Type: "RANGE",
		}})
		g.SetIndexCatalog(catalog)

		query := `PROFILE MATCH (n:MultiPrefixRecord) WHERE n.region = "north" AND n.tenant = "wanted" AND n.score >= 3 AND n.score <= 6 RETURN n.score ORDER BY n.score`
		result, err := Exec(g, mustParseT(t, query))
		if err != nil || !reflect.DeepEqual(col(result, 0), []any{int64(3), int64(4), int64(5), int64(6)}) {
			t.Fatalf("three-property node index result = %#v, err=%v", result.Rows, err)
		}
		seek := findPlanOperatorByType(result.Profile, "NodeIndexSeek")
		if seek == nil || !strings.Contains(seek["args"].(map[string]any)["Details"].(string), "multi_prefix_record") {
			t.Fatalf("three-property node index was not used: %#v", result.Profile)
		}
		for _, predicate := range []string{"region = north", "tenant = wanted", "score >= 3", "score <= 6"} {
			if !strings.Contains(seek["args"].(map[string]any)["Details"].(string), predicate) {
				t.Errorf("node composite seek details omit %q: %#v", predicate, seek)
			}
		}

		gap, err := Exec(g, mustParseT(t, `EXPLAIN MATCH (n:MultiPrefixRecord) WHERE n.region = "north" AND n.score >= 3 RETURN n.score`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprint(gap.Plan), "multi_prefix_record") {
			t.Fatalf("node composite index crossed an unconstrained prefix property: %#v", gap.Plan)
		}
	})

	t.Run("relationship", func(t *testing.T) {
		g := graph.New()
		start, err := g.AddNode([]string{"MultiPrefixAnchor"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, region := range []string{"north", "south"} {
			for _, tenant := range []string{"wanted", "other"} {
				for score := int64(0); score < 8; score++ {
					end, err := g.AddNode([]string{"MultiPrefixTarget"}, nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := g.AddRel("MULTI_PREFIX_ROUTE", start, end, graph.Properties{
						"region": region, "tenant": tenant, "score": score,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{
			Name: "multi_prefix_route", RelationshipType: "MULTI_PREFIX_ROUTE",
			Properties: []string{"region", "tenant", "score"}, Type: "RANGE", EntityType: "RELATIONSHIP",
		}})
		g.SetIndexCatalog(catalog)

		query := `PROFILE MATCH (:MultiPrefixAnchor)-[r:MULTI_PREFIX_ROUTE]->(:MultiPrefixTarget) WHERE r.region = "north" AND r.tenant = "wanted" AND r.score >= 3 AND r.score <= 6 RETURN r.score ORDER BY r.score`
		result, err := Exec(g, mustParseT(t, query))
		if err != nil || !reflect.DeepEqual(col(result, 0), []any{int64(3), int64(4), int64(5), int64(6)}) {
			t.Fatalf("three-property relationship index result = %#v, err=%v", result.Rows, err)
		}
		seek := findPlanOperatorByType(result.Profile, "RelationshipIndexSeek")
		if seek == nil || !strings.Contains(seek["args"].(map[string]any)["Details"].(string), "multi_prefix_route") {
			t.Fatalf("three-property relationship index was not used: %#v", result.Profile)
		}
		for _, predicate := range []string{"region = north", "tenant = wanted", "score >= 3", "score <= 6"} {
			if !strings.Contains(seek["args"].(map[string]any)["Details"].(string), predicate) {
				t.Errorf("relationship composite seek details omit %q: %#v", predicate, seek)
			}
		}

		gap, err := Exec(g, mustParseT(t, `EXPLAIN MATCH (:MultiPrefixAnchor)-[r:MULTI_PREFIX_ROUTE]->(:MultiPrefixTarget) WHERE r.region = "north" AND r.score >= 3 RETURN r.score`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprint(gap.Plan), "multi_prefix_route") {
			t.Fatalf("relationship composite index crossed an unconstrained prefix property: %#v", gap.Plan)
		}
	})
}

func TestCompositeRangeIndexUsesBothBoundsAfterEqualityPrefix(t *testing.T) {
	t.Run("node", func(t *testing.T) {
		g := graph.New()
		for score := int64(0); score < 10; score++ {
			for _, tenant := range []string{"wanted", "other"} {
				if _, err := g.AddNode([]string{"BoundedRecord"}, graph.Properties{"tenant": tenant, "score": score}); err != nil {
					t.Fatal(err)
				}
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "bounded_record_tenant_score", Label: "BoundedRecord", Properties: []string{"tenant", "score"}, Type: "RANGE"}})
		g.SetIndexCatalog(catalog)
		predicate := IndexRangePredicate{Operator: ">=", Value: LitExpr{Val: int64(3)}, SecondOperator: "<=", SecondValue: LitExpr{Val: int64(6)}}
		if got := nodeCompositeRangeCandidatesForPredicate(g, "BoundedRecord", "score", predicate, int64(3), map[string]any{"tenant": "wanted"}, nil, nil); len(got) != 4 {
			t.Fatalf("two-bound node composite candidates = %v, want four", got)
		}
		query := `MATCH (n:BoundedRecord) WHERE n.tenant = "wanted" AND n.score >= 3 AND n.score <= 6 RETURN n.score AS score ORDER BY score`
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := Exec(g, mustParseT(t, prefix+query))
			if err != nil {
				t.Fatalf("%s%s: %v", prefix, query, err)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" {
				seek := findPlanOperatorByType(plan, "NodeIndexSeek")
				if seek == nil || seek["estimatedRows"].(float64) <= 0 {
					t.Fatalf("%s composite range seek/estimate = %#v", prefix, seek)
				}
				details := seek["args"].(map[string]any)["Details"].(string)
				for _, bound := range []string{"tenant = wanted", "score >= 3", "score <= 6"} {
					if !strings.Contains(details, bound) {
						t.Errorf("%s composite range seek details %q omit %q", prefix, details, bound)
					}
				}
			}
			if prefix != "EXPLAIN " {
				if got, want := col(result, 0), []any{int64(3), int64(4), int64(5), int64(6)}; !reflect.DeepEqual(got, want) {
					t.Fatalf("%s composite bounded node results = %#v, want %#v", prefix, got, want)
				}
			}
		}
	})

	t.Run("relationship", func(t *testing.T) {
		g := graph.New()
		start, err := g.AddNode([]string{"BoundedAnchor"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for score := int64(0); score < 10; score++ {
			for _, tenant := range []string{"wanted", "other"} {
				end, err := g.AddNode([]string{"BoundedTarget"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("BOUNDED_ROUTE", start, end, graph.Properties{"tenant": tenant, "score": score}); err != nil {
					t.Fatal(err)
				}
			}
		}
		catalog := graph.NewIndexCatalog()
		catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "bounded_route_tenant_score", RelationshipType: "BOUNDED_ROUTE", Properties: []string{"tenant", "score"}, Type: "RANGE", EntityType: "RELATIONSHIP"}})
		g.SetIndexCatalog(catalog)
		predicate := IndexRangePredicate{Operator: ">=", Value: LitExpr{Val: int64(3)}, SecondOperator: "<=", SecondValue: LitExpr{Val: int64(6)}}
		if got := relationshipCompositeRangeCandidatesForPredicate(g, "BOUNDED_ROUTE", "score", predicate, int64(3), map[string]any{"tenant": "wanted"}, nil, nil); len(got) != 4 {
			t.Fatalf("two-bound relationship composite candidates = %v, want four", got)
		}
		query := `MATCH (:BoundedAnchor)-[r:BOUNDED_ROUTE]->(:BoundedTarget) WHERE r.tenant = "wanted" AND r.score >= 3 AND r.score <= 6 RETURN r.score AS score ORDER BY score`
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := Exec(g, mustParseT(t, prefix+query))
			if err != nil {
				t.Fatalf("%s%s: %v", prefix, query, err)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" {
				seek := findPlanOperatorByType(plan, "RelationshipIndexSeek")
				if seek == nil || seek["estimatedRows"].(float64) <= 0 {
					t.Fatalf("%s composite relationship range seek/estimate = %#v", prefix, seek)
				}
				details := seek["args"].(map[string]any)["Details"].(string)
				for _, bound := range []string{"tenant = wanted", "score >= 3", "score <= 6"} {
					if !strings.Contains(details, bound) {
						t.Errorf("%s composite relationship range seek details %q omit %q", prefix, details, bound)
					}
				}
			}
			if prefix != "EXPLAIN " {
				if got, want := col(result, 0), []any{int64(3), int64(4), int64(5), int64(6)}; !reflect.DeepEqual(got, want) {
					t.Fatalf("%s composite bounded relationship results = %#v, want %#v", prefix, got, want)
				}
			}
		}
		unboundQuery := `MATCH ()-[r:BOUNDED_ROUTE]->() WHERE r.tenant = "wanted" AND r.score >= 3 AND r.score <= 6 RETURN r.score`
		unbound, err := Exec(g, mustParseT(t, "PROFILE "+unboundQuery))
		if err != nil || !reflect.DeepEqual(col(unbound, 0), []any{int64(3), int64(4), int64(5), int64(6)}) {
			t.Fatalf("unbound composite relationship range rows=%#v err=%v", unbound.Rows, err)
		}
		seek := findPlanOperatorByType(unbound.Profile, "DirectedRelationshipIndexSeek")
		if seek == nil || seek["rows"] != int64(4) || seek["dbHits"] != int64(5) {
			t.Fatalf("unbound composite relationship PROFILE seek = %#v", unbound.Profile)
		}
	})
}

func TestCompositeRangeIndexProbesFallBackForInvalidValues(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "node_tenant_score", Label: "ProbeNode", Properties: []string{"tenant", "score"}, Type: "RANGE"},
		{Name: "rel_tenant_score", RelationshipType: "PROBE_REL", Properties: []string{"tenant", "score"}, Type: "RANGE", EntityType: "RELATIONSHIP"},
	})
	g.SetIndexCatalog(catalog)
	node := NodeElem{Labels: []string{"ProbeNode"}}
	relationship := RelElem{Types: []string{"PROBE_REL"}}
	equalities := map[string]Expr{"tenant": LitExpr{Val: "wanted"}}
	valid := IndexRangePredicate{Operator: ">=", Value: LitExpr{Val: int64(1)}}
	badMembership := map[string]Expr{"tenant": VarExpr{Name: "missing"}}
	badPrimary := map[string]IndexRangePredicate{"score": {Operator: ">=", Value: VarExpr{Name: "missing"}}}
	nullPrimary := map[string]IndexRangePredicate{"score": {Operator: ">=", Value: LitExpr{Val: nil}}}
	unsupportedPrimary := map[string]IndexRangePredicate{"score": {Operator: ">=", Value: LitExpr{Val: []any{int64(1)}}}}

	if _, _, _, _, _, ok := nodeSchemaCompositeRangeIndexProbeForRow(g, nil, nil, node, nil, badMembership, map[string]IndexRangePredicate{"score": valid}); ok {
		t.Fatal("node composite probe accepted an unevaluable membership expression")
	}
	for name, predicates := range map[string]map[string]IndexRangePredicate{
		"error": badPrimary, "null": nullPrimary, "unsupported": unsupportedPrimary,
	} {
		t.Run("node/"+name, func(t *testing.T) {
			if _, _, _, _, _, ok := nodeSchemaCompositeRangeIndexProbeForRow(g, nil, nil, node, equalities, nil, predicates); ok {
				t.Fatalf("node composite probe accepted %s primary bound", name)
			}
		})
	}
	if _, _, _, _, _, ok := relationshipSchemaCompositeRangeIndexProbeForRow(g, nil, nil, relationship, nil, badMembership, map[string]IndexRangePredicate{"score": valid}); ok {
		t.Fatal("relationship composite probe accepted an unevaluable membership expression")
	}
	for name, predicates := range map[string]map[string]IndexRangePredicate{
		"error": badPrimary, "null": nullPrimary, "unsupported": unsupportedPrimary,
	} {
		t.Run("relationship/"+name, func(t *testing.T) {
			if _, _, _, _, _, ok := relationshipSchemaCompositeRangeIndexProbeForRow(g, nil, nil, relationship, equalities, nil, predicates); ok {
				t.Fatalf("relationship composite probe accepted %s primary bound", name)
			}
		})
	}
}

func TestPointIndexBoundsAndDistanceCandidatesInMatch(t *testing.T) {
	for _, engineName := range []string{"memory", "dense", "disk"} {
		t.Run(engineName, func(t *testing.T) {
			var engine graph.StorageEngine
			if engineName == "dense" {
				engine = graph.NewDense()
			} else if engineName == "disk" {
				disk, err := diskstorage.NewDiskStorage(t.TempDir(), 8)
				if err != nil {
					t.Fatal(err)
				}
				defer disk.Close()
				engine = disk
			} else {
				engine = graph.NewEngine()
			}
			g := graph.NewWithEngine(engine)
			for i := -50; i <= 50; i++ {
				if _, err := g.AddNode([]string{"Place"}, graph.Properties{
					"id": int64(i), "location": NewPointValue(float64(i), 0),
				}); err != nil {
					t.Fatal(err)
				}
			}
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "place_location", Label: "Place", Property: "location", Type: "POINT"}})
			g.SetIndexCatalog(catalog)

			query := `PROFILE MATCH (n:Place) WHERE point.distance(n.location, point({x: 0.0, y: 0.0})) < 2 RETURN n.id ORDER BY n.id`
			indexed, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := col(indexed, 0), []any{int64(-1), int64(0), int64(1)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("point-distance indexed results = %#v, want %#v", got, want)
			}
			indexedScan := findPlanOperatorByType(indexed.Profile, "NodeIndexSeekByRange")
			if indexedScan["operatorType"] != "NodeIndexSeekByRange" || !strings.Contains(indexedScan["args"].(map[string]any)["Details"].(string), "point index place_location") {
				t.Fatalf("point-distance profile did not report its point index: %#v", indexedScan)
			}
			hinted, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (n:Place) USING POINT INDEX SEEK n:Place(location) WHERE point.distance(n.location, point({x: 0.0, y: 0.0})) < 2 RETURN n.id ORDER BY n.id`))
			if err != nil || !reflect.DeepEqual(hinted.Rows, indexed.Rows) {
				t.Fatalf("hinted point-index rows = %#v, want %#v; err=%v", hinted.Rows, indexed.Rows, err)
			}
			hintedSeek := findPlanOperatorByType(hinted.Profile, "NodeIndexSeekByRange")
			if hintedSeek == nil || !strings.Contains(hintedSeek["args"].(map[string]any)["Details"].(string), "point index place_location") {
				t.Fatalf("USING POINT INDEX SEEK did not select the point index: %#v", hinted.Profile)
			}
			equality, err := Exec(g, mustParse(t, `PROFILE MATCH (n:Place) WHERE n.location = point({x: 7.0, y: 0.0}) RETURN n.id`))
			if err != nil || !reflect.DeepEqual(col(equality, 0), []any{int64(7)}) {
				t.Fatalf("point equality indexed result = %#v, err=%v", equality.Rows, err)
			}
			equalitySeek := findPlanOperatorByType(equality.Profile, "NodeIndexSeekByRange")
			if equalitySeek["operatorType"] != "NodeIndexSeekByRange" || !strings.Contains(equalitySeek["args"].(map[string]any)["Details"].(string), "point index place_location") {
				t.Fatalf("point equality did not use its point index: %#v", equalitySeek)
			}
			indexedHits := indexedScan["dbHits"].(int64)

			g.SetIndexCatalog(nil)
			scanned, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatal(err)
			}
			scan := findPlanOperatorByType(scanned.Profile, "NodeByLabelScan")
			if !reflect.DeepEqual(indexed.Rows, scanned.Rows) || indexedHits >= scan["dbHits"].(int64) {
				t.Fatalf("point index mismatch or no reduction: indexed rows/hits=%#v/%d scan rows/hits=%#v/%v", indexed.Rows, indexedHits, scanned.Rows, scan["dbHits"])
			}
			g.SetIndexCatalog(catalog)
			bbox, err := Exec(g, mustParse(t, `MATCH (n:Place) WHERE point.withinBBox(n.location, point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) RETURN n.id ORDER BY n.id`))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := col(bbox, 0), []any{int64(-2), int64(-1), int64(0), int64(1), int64(2)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("point bounding-box results = %#v, want %#v", got, want)
			}
			if err := g.SetNodeProp(52, "location", NewPointValue(100, 0)); err != nil {
				t.Fatal(err)
			}
			updated, err := Exec(g, mustParse(t, `MATCH (n:Place) WHERE point.withinBBox(n.location, point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) RETURN n.id ORDER BY n.id`))
			if err != nil || !reflect.DeepEqual(col(updated, 0), []any{int64(-2), int64(-1), int64(0), int64(1)}) {
				t.Fatalf("point index after property mutation = %#v, err=%v", updated.Rows, err)
			}
		})
	}
}

func TestWGS84PointIndexKeepsDatelineDistanceAndBBoxMatches(t *testing.T) {
	g := graph.New()
	for i, longitude := range []float64{179.9, -179.9, 0} {
		if _, err := g.AddNode([]string{"Place"}, graph.Properties{
			"id": int64(i), "location": NewPointValueWithSRID(longitude, 0, 4326),
		}); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "place_location", Label: "Place", Property: "location", Type: "POINT"}})
	g.SetIndexCatalog(catalog)
	params := Params{"center": NewPointValueWithSRID(179.9, 0, 4326)}
	distance, err := ExecParams(g, mustParse(t, `MATCH (n:Place) WHERE point.distance(n.location, $center) < 30000 RETURN n.id ORDER BY n.id`), params)
	if err != nil || !reflect.DeepEqual(col(distance, 0), []any{int64(0), int64(1)}) {
		t.Fatalf("WGS-84 indexed distance across dateline = %#v, err=%v", distance.Rows, err)
	}
	bbox, err := Exec(g, mustParse(t, `MATCH (n:Place) WHERE point.withinBBox(n.location, point({longitude: 179.8, latitude: -1.0}), point({longitude: -179.8, latitude: 1.0})) RETURN n.id ORDER BY n.id`))
	if err != nil || !reflect.DeepEqual(col(bbox, 0), []any{int64(0), int64(1)}) {
		t.Fatalf("WGS-84 indexed bounding box across dateline = %#v, err=%v", bbox.Rows, err)
	}
}

func TestRelationshipPointIndexDistanceCandidatesInMatch(t *testing.T) {
	for _, engineName := range []string{"memory", "dense", "disk"} {
		t.Run(engineName, func(t *testing.T) {
			var engine graph.StorageEngine
			if engineName == "dense" {
				engine = graph.NewDense()
			} else if engineName == "disk" {
				disk, err := diskstorage.NewDiskStorage(t.TempDir(), 8)
				if err != nil {
					t.Fatal(err)
				}
				defer disk.Close()
				engine = disk
			} else {
				engine = graph.NewEngine()
			}
			g := graph.NewWithEngine(engine)
			start, err := g.AddNode([]string{"Anchor"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for i := -50; i <= 50; i++ {
				end, err := g.AddNode([]string{"Place"}, graph.Properties{"id": int64(i)})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AddRel("ROUTE", start, end, graph.Properties{"location": NewPointValue(float64(i), 0)}); err != nil {
					t.Fatal(err)
				}
			}
			if dense, ok := engine.(*graph.DenseStorage); ok {
				dense.BuildCSR()
			}
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "route_location", RelationshipType: "ROUTE", Property: "location", Type: "POINT", EntityType: "RELATIONSHIP"}})
			g.SetIndexCatalog(catalog)
			query := `PROFILE MATCH (:Anchor)-[r:ROUTE]->(n:Place) WHERE point.distance(r.location, point({x: 0.0, y: 0.0})) < 2 RETURN n.id ORDER BY n.id`
			indexed, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := col(indexed, 0), []any{int64(-1), int64(0), int64(1)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("relationship point-distance results = %#v, want %#v", got, want)
			}
			indexedPlan := findPlanOperatorByType(indexed.Profile, "RelationshipIndexSeekByRange")
			if indexedPlan["operatorType"] != "DirectedRelationshipIndexSeekByRange" || !strings.Contains(indexedPlan["args"].(map[string]any)["Details"].(string), "point index route_location") {
				t.Fatalf("relationship point seek missing from PROFILE: %#v", indexedPlan)
			}
			equality, err := Exec(g, mustParse(t, `PROFILE MATCH (:Anchor)-[r:ROUTE]->(n:Place) WHERE r.location = point({x: 7.0, y: 0.0}) RETURN n.id`))
			if err != nil || !reflect.DeepEqual(col(equality, 0), []any{int64(7)}) {
				t.Fatalf("relationship point equality indexed result = %#v, err=%v", equality.Rows, err)
			}
			equalitySeek := findPlanOperatorByType(equality.Profile, "RelationshipIndexSeekByRange")
			if equalitySeek["operatorType"] != "DirectedRelationshipIndexSeekByRange" || !strings.Contains(equalitySeek["args"].(map[string]any)["Details"].(string), "point index route_location") {
				t.Fatalf("relationship point equality did not use its point index: %#v", equalitySeek)
			}
			g.SetIndexCatalog(nil)
			scanned, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatal(err)
			}
			scanPlan := findPlanOperatorByType(scanned.Profile, "Expand(All)")
			if !reflect.DeepEqual(indexed.Rows, scanned.Rows) || indexedPlan["dbHits"].(int64) >= scanPlan["dbHits"].(int64) {
				t.Fatalf("relationship point index mismatch/no reduction: indexed=%#v scanned=%#v", indexedPlan, scanPlan)
			}
			g.SetIndexCatalog(catalog)
			bbox, err := Exec(g, mustParse(t, `PROFILE MATCH (:Anchor)-[r:ROUTE]->(n:Place) WHERE point.withinBBox(r.location, point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) RETURN n.id ORDER BY n.id`))
			if err != nil || !reflect.DeepEqual(col(bbox, 0), []any{int64(-2), int64(-1), int64(0), int64(1), int64(2)}) {
				t.Fatalf("relationship point bounding-box result = %#v, err=%v", bbox.Rows, err)
			}
			bboxPlan := findPlanOperatorByType(bbox.Profile, "RelationshipIndexSeekByRange")
			if bboxPlan["operatorType"] != "DirectedRelationshipIndexSeekByRange" {
				t.Fatalf("relationship bounding-box plan did not use point index: %#v", bboxPlan)
			}
			if err := g.SetRelProp(50, "location", NewPointValue(100, 0)); err != nil {
				t.Fatal(err)
			}
			updated, err := Exec(g, mustParse(t, `MATCH (:Anchor)-[r:ROUTE]->(n:Place) WHERE point.withinBBox(r.location, point({x: -2.0, y: -1.0}), point({x: 2.0, y: 1.0})) RETURN n.id ORDER BY n.id`))
			if err != nil || !reflect.DeepEqual(col(updated, 0), []any{int64(-2), int64(-1), int64(1), int64(2)}) {
				t.Fatalf("relationship point index after property mutation = %#v, err=%v", updated.Rows, err)
			}
		})
	}
}

func TestDiskPointIndexCandidateCachesRebuildAfterReopen(t *testing.T) {
	dir := t.TempDir()
	engine, err := diskstorage.NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	engineClosed := false
	t.Cleanup(func() {
		if !engineClosed {
			_ = engine.Close()
		}
	})
	g := graph.NewWithEngine(engine)
	start, err := g.AddNode([]string{"Anchor"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := -2; i <= 2; i++ {
		end, err := g.AddNode([]string{"Place"}, graph.Properties{
			"location": NewPointValue(float64(i), 0),
			"geo":      NewPoint3DValue(float64(i), 0, 7.5, 4979),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("ROUTE", start, end, graph.Properties{"location": NewPointValue(float64(i), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if ids, supported := g.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, -1, 1, -1, 1, 0, 0); !supported || !reflect.DeepEqual(ids, []uint64{2, 3, 4}) {
		t.Fatalf("initial disk node candidates = %v, supported=%v", ids, supported)
	}
	if ids, supported := g.RelIDsByTypePropSpatialBox("ROUTE", "location", 7203, false, -1, 1, -1, 1, 0, 0); !supported || !reflect.DeepEqual(ids, []uint64{1, 2, 3}) {
		t.Fatalf("initial disk relationship candidates = %v, supported=%v", ids, supported)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engineClosed = true
	reopened, err := diskstorage.NewDiskStorage(dir, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	g = graph.NewWithEngine(reopened)
	if ids, supported := g.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, -1, 1, -1, 1, 0, 0); !supported || !reflect.DeepEqual(ids, []uint64{2, 3, 4}) {
		t.Fatalf("reopened disk node candidates = %v, supported=%v", ids, supported)
	}
	if ids, supported := g.RelIDsByTypePropSpatialBox("ROUTE", "location", 7203, false, -1, 1, -1, 1, 0, 0); !supported || !reflect.DeepEqual(ids, []uint64{1, 2, 3}) {
		t.Fatalf("reopened disk relationship candidates = %v, supported=%v", ids, supported)
	}
	point, ok := g.Node(3).Props["geo"].(PointValue)
	if !ok || point.SRID != 4979 || !point.HasZ || point.X != 0 || point.Y != 0 || point.Z != 7.5 {
		t.Fatalf("reopened 3D point = %#v, typed=%v", g.Node(3).Props["geo"], ok)
	}
}
