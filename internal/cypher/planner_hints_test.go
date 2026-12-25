package cypher

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestPlannerIndexHintValidationPaths(t *testing.T) {
	if err := validatePlannerIndexHints(nil, nil); err != nil {
		t.Fatalf("nil query validation = %v", err)
	}
	if err := validatePlannerIndexHints(nil, &Query{Clauses: []Clause{ReturnClause{}}}); err != nil {
		t.Fatalf("query without a MATCH hint validation = %v", err)
	}

	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "person_name", Label: "Person", Property: "name"},
		{Name: "knows_since", RelationshipType: "KNOWS", Property: "since", EntityType: "RELATIONSHIP", Type: "RANGE"},
	})
	graphWithCatalog := graph.New()
	graphWithCatalog.SetIndexCatalog(catalog)
	pattern := Pattern{Elements: []PatternElem{NodeElem{Var: "n", Labels: []string{"Person"}}}}
	hint := PlannerHint{Kind: "INDEX", Variable: "n", Token: "Person", Properties: []string{"name"}}
	equality := BinExpr{Op: "=", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "name"}, R: LitExpr{Val: "Alice"}}
	makeQuery := func(match MatchClause) *Query { return &Query{Clauses: []Clause{match}} }
	valid := MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{hint}, Where: equality}
	if err := validatePlannerIndexHints(graphWithCatalog, makeQuery(valid)); err != nil {
		t.Fatalf("usable index hint validation = %v", err)
	}
	if err := validatePlannerIndexHints(graphWithCatalog, makeQuery(MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"n"}}}})); err != nil {
		t.Fatalf("non-index hint validation = %v", err)
	}
	if statuses := missingHintedIndexStatuses(graphWithCatalog, makeQuery(valid)); len(statuses) != 0 {
		t.Fatalf("usable index hint statuses = %#v, want none", statuses)
	}
	// Neo4j 5.26 runs a query whose hinted index does not exist and warns.
	for name, g := range map[string]*graph.Graph{"nil graph": nil, "graph without a schema catalog": graph.New()} {
		if err := validatePlannerIndexHints(g, makeQuery(valid)); err != nil {
			t.Fatalf("missing-index hint validation with %s = %v", name, err)
		}
		if statuses := missingHintedIndexStatuses(g, makeQuery(valid)); len(statuses) != 1 {
			t.Fatalf("missing-index hint statuses with %s = %#v, want one", name, statuses)
		}
	}
	for _, test := range []struct {
		name  string
		match MatchClause
	}{
		{name: "unknown variable", match: MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{{Kind: "INDEX", Variable: "missing", Token: "Person", Properties: []string{"name"}}}, Where: equality}},
		{name: "unknown label", match: MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{{Kind: "INDEX", Variable: "n", Token: "Other", Properties: []string{"name"}}}, Where: equality}},
		{name: "missing index without a predicate on its property", match: MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{{Kind: "INDEX", Variable: "n", Token: "Person", Properties: []string{"age"}}}, Where: equality}},
		{name: "unconstrained property", match: MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{hint}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validatePlannerIndexHints(graphWithCatalog, makeQuery(test.match)); err == nil {
				t.Fatal("invalid hint unexpectedly passed validation")
			}
		})
	}

	// The parser represents a hinted MATCH as a path that may be nested inside a
	// quantified pattern. Both target lookup and property constraints recurse.
	nested := Pattern{Prefix: &Pattern{Elements: []PatternElem{NodeElem{
		Var: "n", Labels: []string{"Person"}, Props: map[string]Expr{"name": LitExpr{Val: "Alice"}},
	}}}}
	if entity, token, ok := plannerHintTarget([]Pattern{nested}, hint); !ok || entity != "NODE" || token != "Person" {
		t.Fatalf("prefix planner-hint target = %q, %q, %v", entity, token, ok)
	}
	quantified := Pattern{Quantified: &QuantifiedPattern{Pattern: Pattern{Elements: []PatternElem{NodeElem{
		Var: "n", Labels: []string{"Person"}, Props: map[string]Expr{"name": LitExpr{Val: "Alice"}},
	}}}}}
	if err := validatePlannerIndexHints(graphWithCatalog, makeQuery(MatchClause{Patterns: []Pattern{quantified}, PlannerHints: []PlannerHint{hint}})); err != nil {
		t.Fatalf("quantified planner-hint validation = %v", err)
	}
	if _, _, found := plannerHintTarget([]Pattern{pattern}, PlannerHint{Variable: "missing", Token: "Person"}); found {
		t.Fatal("nonexistent planner-hint target was found")
	}
	relationship := Pattern{Elements: []PatternElem{
		NodeElem{Var: "a", Labels: []string{"Person"}},
		RelElem{Var: "r", Types: []string{"KNOWS"}, Props: map[string]Expr{"since": LitExpr{Val: int64(2020)}}},
		NodeElem{Var: "b", Labels: []string{"Person"}},
	}}
	relationshipHint := PlannerHint{Kind: "INDEX", Variable: "r", Token: "KNOWS", Properties: []string{"since"}}
	if entity, token, found := plannerHintTarget([]Pattern{relationship}, relationshipHint); !found || entity != "RELATIONSHIP" || token != "KNOWS" {
		t.Fatalf("relationship planner-hint target = %q, %q, %v", entity, token, found)
	}
	if err := validatePlannerIndexHints(graphWithCatalog, makeQuery(MatchClause{Patterns: []Pattern{relationship}, PlannerHints: []PlannerHint{relationshipHint}})); err != nil {
		t.Fatalf("relationship property-map planner-hint validation = %v", err)
	}
	for _, nestedMismatch := range []Pattern{
		{Prefix: &Pattern{Elements: []PatternElem{NodeElem{Var: "other", Labels: []string{"Person"}}}}},
		{Quantified: &QuantifiedPattern{Pattern: Pattern{Elements: []PatternElem{NodeElem{Var: "other", Labels: []string{"Person"}}}}}},
	} {
		if _, _, found := plannerHintTarget([]Pattern{nestedMismatch}, hint); found {
			t.Fatal("mismatched nested planner-hint target was found")
		}
	}

	for name, predicate := range map[string]Expr{
		"equality":   equality,
		"membership": BinExpr{Op: "IN", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "name"}, R: ListExpr{Elems: []Expr{LitExpr{Val: "Alice"}}}},
		"range":      BinExpr{Op: ">", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "name"}, R: LitExpr{Val: "A"}},
		"spatial":    BinExpr{Op: "<", L: CallExpr{Name: "point.distance", Args: []Expr{PropExpr{Target: VarExpr{Name: "n"}, Key: "name"}, LitExpr{Val: "point"}}}, R: LitExpr{Val: 1}},
	} {
		if !plannerHintPropertyConstrained(MatchClause{Patterns: []Pattern{pattern}, Where: predicate}, "n", "name") {
			t.Errorf("%s predicate did not cover hinted property", name)
		}
	}
	if !plannerHintPropertyConstrained(MatchClause{Patterns: []Pattern{nested}}, "n", "name") {
		t.Fatal("pattern property did not cover hinted property")
	}
	if plannerHintPropertyConstrained(MatchClause{Patterns: []Pattern{pattern}}, "n", "name") {
		t.Fatal("unconstrained property was treated as seekable")
	}

	nestedQuery := makeQuery(valid)
	if err := validatePlannerIndexHints(graphWithCatalog, &Query{UnionLeft: nestedQuery, Union: nestedQuery, NextQuery: nestedQuery}); err != nil {
		t.Errorf("nested query planner hint: %v", err)
	}
	invalidNested := makeQuery(MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{hint}})
	invalidNested.Clauses[0] = MatchClause{Patterns: []Pattern{pattern}, PlannerHints: []PlannerHint{PlannerHint{Kind: "INDEX", Variable: "absent", Token: "Person", Properties: []string{"name"}}}}
	for _, outer := range []*Query{
		{UnionLeft: invalidNested},
		{Union: invalidNested},
		{NextQuery: invalidNested},
	} {
		if err := validatePlannerIndexHints(graphWithCatalog, outer); err == nil {
			t.Error("invalid nested planner hint unexpectedly passed validation")
		}
	}
}

// The expected texts were read from Neo4j Community 5.26 over Bolt.
func TestMissingHintedIndexRunsQueryAndWarns(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "hp_text", Label: "HP", Property: "t", Type: "TEXT"}})
	g.SetIndexCatalog(catalog)
	if _, err := Exec(g, mustParse(t, `CREATE (:HP {a: 1, t: "abc"})-[:HR {w: 1}]->(:HP {a: 2})`)); err != nil {
		t.Fatal(err)
	}
	const rangeOnA = "RANGE INDEX FOR (`n`:`HP`) ON (`n`.`a`)"
	for _, test := range []struct {
		query string
		rows  [][]any
		plans []string
		specs []string
	}{
		{"MATCH (n:HP) USING RANGE INDEX n:HP(a) WHERE n.a >= 0 RETURN n.a ORDER BY n.a", [][]any{{int64(1)}, {int64(2)}}, []string{"RANGE INDEX :HP(a)"}, []string{rangeOnA}},
		{"PROFILE MATCH (n:HP) USING RANGE INDEX n:HP(a) WHERE n.a >= 0 RETURN n.a ORDER BY n.a", [][]any{{int64(1)}, {int64(2)}}, []string{"RANGE INDEX :HP(a)"}, []string{rangeOnA}},
		{"EXPLAIN MATCH (n:HP) USING RANGE INDEX n:HP(a) WHERE n.a >= 0 RETURN n.a", nil, []string{"RANGE INDEX :HP(a)"}, []string{rangeOnA}},
		{"MATCH (n:HP) USING INDEX n:HP(a) WHERE n.a = 1 RETURN n.a", [][]any{{int64(1)}}, []string{"INDEX :HP(a)"}, []string{"INDEX FOR (`n`:`HP`) ON (`n`.`a`)"}},
		{"MATCH (n:HP) USING TEXT INDEX n:HP(a) WHERE n.a STARTS WITH 'x' RETURN n.a", [][]any{}, []string{"TEXT INDEX :HP(a)"}, []string{"TEXT INDEX FOR (`n`:`HP`) ON (`n`.`a`)"}},
		{"MATCH (n:HP)-[r:HR]->() USING RANGE INDEX r:HR(w, a) WHERE r.w = 1 AND r.a = 2 RETURN n.a", [][]any{}, []string{"RANGE INDEX :HR(w, a)"}, []string{"RANGE INDEX FOR ()-[`r`:`HR`]-() ON (`r`.`w`, `r`.`a`)"}},
		{"MATCH (n:HP) USING RANGE INDEX n:HP(a) WHERE n.a = 1 CALL () { MATCH (m:HP) USING RANGE INDEX m:HP(a) WHERE m.a >= 0 RETURN count(m) AS c } RETURN n.a, c", [][]any{{int64(1), int64(2)}}, []string{"RANGE INDEX :HP(a)", "RANGE INDEX :HP(a)"}, []string{rangeOnA, "RANGE INDEX FOR (`m`:`HP`) ON (`m`.`a`)"}},
		// A hint without an index type is satisfied by any property index.
		{"MATCH (n:HP) USING INDEX n:HP(t) WHERE n.t STARTS WITH 'a' RETURN n.a", [][]any{{int64(1)}}, nil, nil},
	} {
		result, err := Exec(g, mustParse(t, test.query))
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		if len(result.Rows) != len(test.rows) || len(test.rows) != 0 && !reflect.DeepEqual(result.Rows, test.rows) {
			t.Errorf("%s rows = %#v, want %#v", test.query, result.Rows, test.rows)
		}
		if len(result.Statuses) != len(test.specs) {
			t.Errorf("%s statuses = %#v, want %d", test.query, result.Statuses, len(test.specs))
			continue
		}
		for index, spec := range test.specs {
			want := map[string]any{
				"gql_status":         "01N31",
				"neo4j_code":         "Neo.ClientNotification.Schema.HintedIndexNotFound",
				"title":              "The request (directly or indirectly) referred to an index that does not exist.",
				"description":        "The hinted index does not exist, please check the schema (index is: " + spec + ")",
				"status_description": "warn: hinted index does not exist. Unable to create a plan with '" + test.plans[index] + "' because the index does not exist.",
				"diagnostic_record": map[string]any{
					"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
					"_classification": "HINT", "_severity": "WARNING",
				},
			}
			if !reflect.DeepEqual(result.Statuses[index], want) {
				t.Errorf("%s status %d = %#v, want %#v", test.query, index, result.Statuses[index], want)
			}
		}
	}
}

func TestOptionalJoinHintBuildsIndependentHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Scientist {name: "Ada"})-[:RESEARCHED]->(:Science {name: "Logic"}), (:Scientist {name: "Grace"}), (:Scientist {name: "Edsger"})-[:RESEARCHED]->(:Science {name: "Algorithms"})`)); err != nil {
		t.Fatal(err)
	}
	unhinted := `MATCH (s:Scientist) OPTIONAL MATCH (s)-[:RESEARCHED]->(sc:Science) RETURN s.name, sc.name ORDER BY s.name, sc.name`
	hinted := `MATCH (s:Scientist) OPTIONAL MATCH (s)-[:RESEARCHED]->(sc:Science) USING JOIN ON s RETURN s.name, sc.name ORDER BY s.name, sc.name`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("USING JOIN rows = %#v, want OPTIONAL MATCH rows %#v", got.Rows, want.Rows)
	}
	if want := [][]any{{"Ada", "Logic"}, {"Edsger", "Algorithms"}, {"Grace", nil}}; !reflect.DeepEqual(got.Rows, want) {
		t.Fatalf("joined optional rows = %#v, want %#v", got.Rows, want)
	}
	explained, err := Exec(g, mustParse(t, `EXPLAIN `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	if join := findPlanOperatorByType(explained.Plan, "NodeRightOuterHashJoin"); join == nil {
		t.Fatalf("EXPLAIN did not honor USING JOIN ON: %#v", explained.Plan)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	join := findPlanOperatorByType(profiled.Profile, "NodeRightOuterHashJoin")
	typeScan := findPlanOperatorByType(profiled.Profile, "DirectedRelationshipTypeScan")
	access := findPlanOperatorByType(profiled.Profile, "NodeByLabelScan")
	if join == nil || typeScan == nil {
		t.Fatalf("PROFILE omitted hash-join branch: %#v", profiled.Profile)
	}
	if access == nil || join["dbHits"] != int64(0) || typeScan["rows"] != int64(2) || typeScan["dbHits"].(int64) <= 0 {
		t.Fatalf("PROFILE join branch counters are not measured: join=%#v access=%#v typeScan=%#v measurements=%#v", join, access, typeScan, profiled.OperatorMeasurements)
	}
	measuredBranchHits := typeScan["dbHits"].(int64)
	if filter := profileParentOfOperatorType(profiled.Profile, "DirectedRelationshipTypeScan"); filter != nil && filter["operatorType"] == "Filter" {
		measuredBranchHits += filter["dbHits"].(int64)
	}
	if len(profiled.OperatorMeasurements) < 2 || len(profiled.OperatorMeasurements[1].MatchPatternHits) != 1 {
		t.Fatalf("PROFILE RHS was not measured: %#v", profiled.OperatorMeasurements)
	}
	// SLOTTED does not report the label-token lookups in the raw measurement.
	measuredBranchHits += profiled.OperatorMeasurements[1].MatchPatternHits[0].TypeScanEndpointLabelTokenHits
	if measuredBranchHits != profiled.OperatorMeasurements[1].DBHits {
		t.Fatalf("PROFILE RHS dbHits %d do not reconcile with measured MATCH work: %#v", measuredBranchHits, profiled.OperatorMeasurements)
	}
}

func TestOptionalHashJoinUsesSelectiveRelationshipScan(t *testing.T) {
	g := graph.New()
	for _, setup := range []string{
		`UNWIND range(1, 10) AS i CREATE (:JoinTypeScanA {id: i})`,
		`UNWIND range(11, 20) AS i CREATE (:JoinTypeScanB {id: i})`,
		`MATCH (a:JoinTypeScanA {id: 1}) CREATE (a)-[:JOIN_TYPE_SCAN_R]->(:JoinTypeScanTarget {id: 101})`,
	} {
		if _, err := Exec(g, mustParse(t, setup)); err != nil {
			t.Fatal(err)
		}
	}
	plain := `MATCH (a:JoinTypeScanA|JoinTypeScanB) OPTIONAL MATCH (a)-[:JOIN_TYPE_SCAN_R]->(b:JoinTypeScanTarget) RETURN a.id, b.id ORDER BY a.id, b.id`
	hinted := `MATCH (a:JoinTypeScanA|JoinTypeScanB) OPTIONAL MATCH (a)-[:JOIN_TYPE_SCAN_R]->(b:JoinTypeScanTarget) USING JOIN ON a RETURN a.id, b.id ORDER BY a.id, b.id`
	want, err := Exec(g, mustParse(t, plain))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, want.Rows) || len(got.Rows) != 20 || !reflect.DeepEqual(got.Rows[0], []any{int64(1), int64(101)}) {
		t.Fatalf("relationship-scan hash join rows = %#v, want the ordinary OPTIONAL result beginning %#v", got.Rows, want.Rows[:1])
	}
	explained, err := Exec(g, mustParse(t, `EXPLAIN `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	join := findPlanOperatorByType(explained.Plan, "NodeRightOuterHashJoin")
	scan := findPlanOperatorByType(join, "DirectedRelationshipTypeScan")
	if join == nil || scan == nil || findPlanOperatorByType(explained.Plan, "UnionNodeByLabelsScan") == nil {
		t.Fatalf("EXPLAIN omitted the independent relationship scan or preserved label-union input: %#v", explained.Plan)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	join = findPlanOperatorByType(profiled.Profile, "NodeRightOuterHashJoin")
	scan = findPlanOperatorByType(profiled.Profile, "DirectedRelationshipTypeScan")
	filter := profileParentOfOperatorType(profiled.Profile, "DirectedRelationshipTypeScan")
	cache := findPlanOperatorByType(profiled.Profile, "CacheProperties")
	if join == nil || scan == nil || filter == nil || cache == nil || join["dbHits"] != int64(0) ||
		scan["rows"] != int64(1) || filter["rows"] != int64(1) || cache["rows"] != int64(1) {
		t.Fatalf("PROFILE failed to distribute the measured optional relationship-scan work: %#v", profiled.Profile)
	}
	if filter["operatorType"] != "Filter" {
		t.Fatalf("PROFILE filter/cache order = %s > %s, want CacheProperties > Filter > DirectedRelationshipTypeScan: %#v", cache["operatorType"], filter["operatorType"], profiled.Profile)
	}
	cacheChildren, _ := cache["children"].([]any)
	cacheChild, _ := cacheChildren[0].(map[string]any)
	if cacheChild["operatorType"] != "Filter" {
		t.Fatalf("PROFILE did not keep CacheProperties above the simple endpoint filter: %#v", profiled.Profile)
	}
	match := mustParse(t, `OPTIONAL MATCH (a)-[:JOIN_TYPE_SCAN_R]->(b:JoinTypeScanTarget) USING JOIN ON a RETURN a`).Clauses[0].(MatchClause)
	if rows, handled, err := optionalHashJoinRowsFromRelationshipTypeScan(g, nil, nil, match.Patterns[0], []string{"a"}); rows != nil || handled || err != nil {
		t.Fatalf("nil context relationship scan = rows:%#v handled:%v err:%v", rows, handled, err)
	}
	ctx := NewEvalCtx(g, Params{"__gql.cancel": &cancellationProbe{limit: -1}})
	previousIndexes := map[int]int{9: 3}
	ctx.matchPatternRelationshipIndexes = previousIndexes
	_, handled, err := optionalHashJoinRowsFromRelationshipTypeScan(g, ctx, []row{{"a": g.NodesByLabel("JoinTypeScanA")[0]}}, match.Patterns[0], []string{"a"})
	if !handled || !errors.Is(err, ErrQueryTerminated) || ctx.allowRelationshipTypeScan || !reflect.DeepEqual(ctx.matchPatternRelationshipIndexes, previousIndexes) {
		t.Fatalf("cancelled independent relationship scan = handled:%v err:%v context:%#v", handled, err, ctx)
	}
	ctx = NewEvalCtx(g, nil)
	start := g.NodesByLabel("JoinTypeScanA")[0]
	prebound := g.NodesByLabel("JoinTypeScanB")[0]
	rows, handled, err := optionalHashJoinRowsFromRelationshipTypeScan(g, ctx, []row{{"a": start, "b": prebound}}, match.Patterns[0], []string{"a"})
	if err != nil || !handled || len(rows) != 1 || rows[0]["a"] != start || rows[0]["b"] != prebound {
		t.Fatalf("conflicting pre-bound endpoint should be preserved by OPTIONAL null extension: rows=%#v handled=%v err=%v", rows, handled, err)
	}
}

func TestOptionalHashJoinScansTypedRelationshipsForStaticEndpointLabelUnion(t *testing.T) {
	g := graph.New()
	for _, setup := range []string{
		`CREATE (:UnionJoinSource {id: 1}), (:UnionJoinSource {id: 2}), (:UnionJoinTargetA {id: 10}), (:UnionJoinTargetB {id: 20}), (:UnionJoinOther {id: 30})`,
		`MATCH (a:UnionJoinSource {id: 1}), (b:UnionJoinTargetA) CREATE (a)-[:UNION_JOIN_EDGE]->(b)`,
		`MATCH (a:UnionJoinSource {id: 2}), (b:UnionJoinOther) CREATE (a)-[:UNION_JOIN_EDGE]->(b)`,
	} {
		if _, err := Exec(g, mustParse(t, setup)); err != nil {
			t.Fatal(err)
		}
	}
	query := `MATCH (a:UnionJoinSource) OPTIONAL MATCH (a)-[:UNION_JOIN_EDGE]->(b:UnionJoinTargetA|UnionJoinTargetB) USING JOIN ON a RETURN a.id, b.id ORDER BY a.id`
	result, err := Exec(g, mustParse(t, `PROFILE `+query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(1), int64(10)}, {int64(2), nil}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("optional label-union hash-join rows = %#v, want %#v", result.Rows, want)
	}
	join := findPlanOperatorByType(result.Profile, "NodeRightOuterHashJoin")
	scan := findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan")
	filter := findPlanOperatorByType(result.Profile, "Filter")
	cache := findPlanOperatorByType(result.Profile, "CacheProperties")
	if join == nil || scan == nil || filter == nil || cache == nil {
		t.Fatalf("optional label-union join omitted a planned operator: %#v", result.Profile)
	}
	filterChildren, _ := filter["children"].([]any)
	cacheChildren, _ := cache["children"].([]any)
	if len(filterChildren) != 1 || len(cacheChildren) != 1 {
		t.Fatalf("optional label-union filter/cache children are missing: %#v", result.Profile)
	}
	filterChild, _ := filterChildren[0].(map[string]any)
	cacheChild, _ := cacheChildren[0].(map[string]any)
	if filterChild["operatorType"] != "CacheProperties" ||
		cacheChild["operatorType"] != "DirectedRelationshipTypeScan" ||
		findPlanOperatorByType(result.Profile, "AllNodesScan") != nil ||
		!strings.Contains(filter["args"].(map[string]any)["Details"].(string), "UnionJoinTargetA|UnionJoinTargetB") {
		t.Fatalf("optional label-union join did not use typed relationship scan/filter: %#v", result.Profile)
	}
	if scan["rows"] != int64(2) || filter["rows"] != int64(1) {
		t.Fatalf("optional label-union scan/filter rows = %v/%v, want 2/1: %#v", scan["rows"], filter["rows"], result.Profile)
	}
}

func TestOptionalHashJoinRelationshipTypeScanEligibility(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `
		CREATE (a:JoinTypeEligibilityA)-[:JOIN_TYPE_ELIGIBILITY]->(b:JoinTypeEligibilityB),
		       (:JoinTypeEligibilityOther), (:JoinTypeEligibilityOther), (:JoinTypeEligibilityOther)`)); err != nil {
		t.Fatal(err)
	}
	parsed := mustParse(t, `OPTIONAL MATCH (a)-[:JOIN_TYPE_ELIGIBILITY]->(b) USING JOIN ON a RETURN a`)
	match := parsed.Clauses[0].(MatchClause)
	pattern := match.Patterns[0]
	largeGraph := graph.New()
	if _, err := Exec(largeGraph, mustParse(t, `CREATE (:JoinTypeScanLargeAnchor)`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(largeGraph, mustParse(t, `MATCH (a:JoinTypeScanLargeAnchor) UNWIND range(1, 30) AS i CREATE (a)-[:JOIN_TYPE_SCAN_LARGE]->(:JoinTypeScanLargeTarget {id: i})`)); err != nil {
		t.Fatal(err)
	}
	largePattern := Pattern{Elements: []PatternElem{
		NodeElem{Var: "a", Labels: []string{"JoinTypeScanLargeAnchor"}},
		RelElem{Types: []string{"JOIN_TYPE_SCAN_LARGE"}},
		NodeElem{Var: "b"},
	}}
	cases := []struct {
		name     string
		graph    *graph.Graph
		pattern  Pattern
		joinVars []string
		want     bool
	}{
		{name: "start endpoint is cheaper", graph: g, pattern: pattern, joinVars: []string{"a"}, want: true},
		{name: "terminal endpoint is join key", graph: g, pattern: pattern, joinVars: []string{"b"}, want: true},
		{name: "nil graph", pattern: pattern, joinVars: []string{"a"}},
		{name: "multiple join keys", graph: g, pattern: pattern, joinVars: []string{"a", "b"}},
		{name: "unbound join key", graph: g, pattern: pattern, joinVars: []string{"missing"}},
		{name: "path variable", graph: g, pattern: Pattern{Elements: pattern.Elements, PathVar: "p"}, joinVars: []string{"a"}},
		{name: "selector", graph: g, pattern: Pattern{Elements: pattern.Elements, PathSelector: "ANY"}, joinVars: []string{"a"}},
		{name: "quantified", graph: g, pattern: Pattern{Elements: pattern.Elements, Quantified: &QuantifiedPattern{}}, joinVars: []string{"a"}},
		{name: "no relationship type", graph: g, pattern: Pattern{Elements: []PatternElem{pattern.Elements[0].(NodeElem), RelElem{}, pattern.Elements[2].(NodeElem)}}, joinVars: []string{"a"}},
		{name: "dynamic relationship type", graph: g, pattern: Pattern{Elements: []PatternElem{pattern.Elements[0].(NodeElem), RelElem{Types: []string{"JOIN_TYPE_ELIGIBILITY"}, DynamicTypes: []Expr{LitExpr{Val: "JOIN_TYPE_ELIGIBILITY"}}}, pattern.Elements[2].(NodeElem)}}, joinVars: []string{"a"}},
		{name: "relationship property", graph: g, pattern: Pattern{Elements: []PatternElem{pattern.Elements[0].(NodeElem), RelElem{Types: []string{"JOIN_TYPE_ELIGIBILITY"}, Props: map[string]Expr{"rank": LitExpr{Val: int64(1)}}}, pattern.Elements[2].(NodeElem)}}, joinVars: []string{"a"}},
		{name: "dynamic endpoint label", graph: g, pattern: Pattern{Elements: []PatternElem{NodeElem{Var: "a", DynamicLabels: []Expr{LitExpr{Val: "JoinTypeEligibilityA"}}}, pattern.Elements[1], pattern.Elements[2]}}, joinVars: []string{"a"}},
		{name: "static label expression endpoint", graph: g, pattern: Pattern{Elements: []PatternElem{NodeElem{Var: "a", LabelExpr: &LabelExpr{Op: "name", Name: "JoinTypeEligibilityA"}}, pattern.Elements[1], pattern.Elements[2]}}, joinVars: []string{"a"}, want: true},
		{name: "empty relationship type uses fallback estimate", graph: g, pattern: Pattern{Elements: []PatternElem{pattern.Elements[0], RelElem{Types: []string{"MISSING_TYPE"}}, pattern.Elements[2]}}, joinVars: []string{"a"}, want: true},
		{name: "relationship scan not selective", graph: largeGraph, pattern: largePattern, joinVars: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := optionalHashJoinRelationshipTypeScan(tc.graph, nil, tc.pattern, tc.joinVars); got != tc.want {
				t.Fatalf("relationship-type-scan eligibility = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDescribeOptionalHashJoinFromRelationshipTypeScanValidatesInput(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:JoinPlanScanA)-[:JOIN_PLAN_SCAN_R]->(:JoinPlanScanB), (:JoinPlanScanOther), (:JoinPlanScanOther)`)); err != nil {
		t.Fatal(err)
	}
	match := mustParse(t, `OPTIONAL MATCH (a)-[:JOIN_PLAN_SCAN_R]->(b:JoinPlanScanB) USING JOIN ON a RETURN a`).Clauses[0].(MatchClause)
	pattern := match.Patterns[0]
	input := map[string]any{"operatorType": "NodeByLabelScan", "identifiers": []any{"a"}}
	plan := describeOptionalHashJoinFromRelationshipTypeScan(g, nil, pattern, []string{"a"}, input, 3, true)
	if plan == nil || plan["operatorType"] != "NodeRightOuterHashJoin" || findPlanOperatorByType(plan, "DirectedRelationshipTypeScan") == nil {
		t.Fatalf("relationship-type-scan plan = %#v", plan)
	}
	for name, args := range map[string]struct {
		g        *graph.Graph
		pattern  Pattern
		joinVars []string
		input    any
	}{
		"nil graph":            {pattern: pattern, joinVars: []string{"a"}, input: input},
		"ineligible pattern":   {g: g, pattern: Pattern{Elements: pattern.Elements, PathVar: "p"}, joinVars: []string{"a"}, input: input},
		"non-map input":        {g: g, pattern: pattern, joinVars: []string{"a"}, input: "bad"},
		"missing join binding": {g: g, pattern: pattern, joinVars: []string{"a"}, input: map[string]any{"identifiers": []any{"other"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := describeOptionalHashJoinFromRelationshipTypeScan(args.g, nil, args.pattern, args.joinVars, args.input, 3, false); got != nil {
				t.Fatalf("invalid relationship-scan plan = %#v", got)
			}
		})
	}
}

func TestProjectedIntersectionReturnProjectionLooksThroughOptionalHashJoin(t *testing.T) {
	query := mustParse(t, `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-[:LOOKAHEAD_R]->(b) USING JOIN ON a RETURN a.id, b.id`)
	plan := BuildPlan(query)
	projection, ok := projectedIntersectionReturnProjection(plan.Ops, 0)
	if !ok || len(projection.Items) != 2 {
		t.Fatalf("projection after optional hash join = %#v, found=%v", projection, ok)
	}
	noJoin := mustParse(t, `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-[:LOOKAHEAD_R]->(b) RETURN a.id`)
	if _, ok := projectedIntersectionReturnProjection(BuildPlan(noJoin).Ops, 0); ok {
		t.Fatal("ordinary OPTIONAL MATCH should not opt into projected intersection access selection")
	}
	if _, ok := projectedIntersectionReturnProjection(plan.Ops, 1); ok {
		t.Fatal("OPTIONAL MATCH itself is not the preceding label-intersection input")
	}
	if _, ok := projectedIntersectionReturnProjection(plan.Ops, -1); ok {
		t.Fatal("negative plan index should not resolve a return projection")
	}
	if _, ok := projectedIntersectionReturnProjection(plan.Ops, len(plan.Ops)); ok {
		t.Fatal("out-of-range plan index should not resolve a return projection")
	}
	for name, text := range map[string]string{
		"optional input":               `OPTIONAL MATCH (a:LookaheadA&LookaheadB) RETURN a.id`,
		"clause interrupts lookahead":  `MATCH (a:LookaheadA&LookaheadB) WITH a RETURN a.id`,
		"unhinted optional join":       `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-->(b) RETURN a.id`,
		"unsupported match interrupts": `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-[:LOOKAHEAD_R]->(b) USING JOIN ON a MATCH (c) RETURN a.id`,
		"no return":                    `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-[:LOOKAHEAD_R]->(b) USING JOIN ON a`,
	} {
		t.Run(name, func(t *testing.T) {
			ops := BuildPlan(mustParse(t, text)).Ops
			if _, ok := projectedIntersectionReturnProjection(ops, 0); ok {
				t.Fatalf("unsupported projection lookahead accepted: %s", text)
			}
		})
	}
	multipleOptional := BuildPlan(mustParse(t, `MATCH (a:LookaheadA&LookaheadB) OPTIONAL MATCH (a)-[:LOOKAHEAD_R]->(b) USING JOIN ON a OPTIONAL MATCH (a)-[:LOOKAHEAD_S]->(c) USING JOIN ON a RETURN a.id`))
	if _, ok := projectedIntersectionReturnProjection(multipleOptional.Ops, 0); !ok {
		t.Fatal("projection lookahead should continue across multiple supported optional hash joins")
	}
}

func TestOptionalJoinHintSupportsStaticLabelExpressions(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(a:JoinExprA:JoinExprShared {name: "both"}),
		(b:JoinExprA {name: "a-only"}),
		(c:JoinExprB {name: "b-only"}),
		(d:JoinExprOther {name: "other"}),
		(a)-[:JOIN_EXPR_R]->(:JoinExprTarget {name: "matched"}),
		(source:JoinExprSource {name: "source"}),
		(:JoinExprSource {name: "unmatched"}),
		(source)-[:JOIN_EXPR_S]->(b)`)); err != nil {
		t.Fatal(err)
	}
	queries := []struct {
		name, pattern, operator, details string
		projectedIntersection            bool
		want                             [][]any
	}{
		{name: "union", pattern: "(a:JoinExprA|JoinExprB)", operator: "UnionNodeByLabelsScan", details: "JoinExprA|JoinExprB", want: [][]any{{"a-only", nil}, {"b-only", nil}, {"both", "matched"}}},
		{name: "intersection", pattern: "(a:JoinExprA&JoinExprShared)", operator: "Filter", details: "a:JoinExprShared", projectedIntersection: true, want: [][]any{{"both", "matched"}}},
		{name: "subtraction", pattern: "(a:JoinExprA&!JoinExprShared)", operator: "SubtractionNodeByLabelsScan", details: "JoinExprA&!JoinExprShared", want: [][]any{{"a-only", nil}}},
	}
	for _, test := range queries {
		t.Run(test.name, func(t *testing.T) {
			plain := `MATCH ` + test.pattern + ` OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) RETURN a.name, b.name ORDER BY a.name, b.name`
			hinted := `MATCH ` + test.pattern + ` OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name`
			control, err := Exec(g, mustParse(t, plain))
			if err != nil || control == nil || !reflect.DeepEqual(control.Rows, test.want) {
				t.Fatalf("unhinted %s-label OPTIONAL rows/result=%#v err=%v, want %#v", test.name, control, err, test.want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := Exec(g, mustParse(t, prefix+hinted))
				if err != nil {
					t.Fatalf("%s%s-label JOIN: %v", prefix, test.name, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("%s%s-label JOIN rows=%#v, want %#v", prefix, test.name, result.Rows, test.want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" {
					join := findPlanOperatorByType(plan, "NodeRightOuterHashJoin")
					if join == nil {
						t.Fatalf("%s did not expose the label-expression hash join: %#v", prefix, plan)
					}
					if test.projectedIntersection {
						children := join["children"].([]any)
						input := children[1].(map[string]any)
						scan := findPlanOperatorByType(input, "NodeByLabelScan")
						if input["operatorType"] != "Filter" || !strings.Contains(fmt.Sprint(input["args"]), "a:JoinExprShared") || scan == nil ||
							scan["args"].(map[string]any)["Details"] != "a:JoinExprA" {
							t.Fatalf("%s omitted the selective-label scan plus intersection filter: %#v", prefix, input)
						}
						if prefix == "EXPLAIN " && (scan["rows"] != nil || scan["dbHits"] != nil) {
							t.Fatalf("EXPLAIN label scan unexpectedly contains runtime counters: %#v", scan)
						}
					} else {
						scan := findPlanOperatorByType(plan, test.operator)
						if scan == nil || !strings.Contains(fmt.Sprint(scan["args"]), test.details) {
							t.Fatalf("%s omitted %s(%s): %#v", prefix, test.operator, test.details, plan)
						}
					}
				}
			}
		})
	}
	plainNegation := `MATCH (a:!JoinExprB) OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) RETURN count(a), count(b)`
	hintedNegation := `MATCH (a:!JoinExprB) OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) USING JOIN ON a RETURN count(a), count(b)`
	negationWant := [][]any{{int64(6), int64(1)}}
	plainResult, err := Exec(g, mustParse(t, plainNegation))
	if err != nil || plainResult == nil || !reflect.DeepEqual(plainResult.Rows, negationWant) {
		t.Fatalf("unhinted standalone-negation OPTIONAL rows/result=%#v err=%v, want %#v", plainResult, err, negationWant)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hintedNegation))
		if err != nil {
			t.Fatalf("%sstandalone-negation JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, negationWant) {
			t.Fatalf("%sstandalone-negation JOIN rows=%#v, want %#v", prefix, result.Rows, negationWant)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "AllNodesScan") == nil) {
			t.Fatalf("%s did not expose the AllNodesScan hash-join branch: %#v", prefix, plan)
		}
	}
	plain := `MATCH (a:JoinExprSource) OPTIONAL MATCH (a)-[:JOIN_EXPR_S]->(b:JoinExprA|JoinExprB) RETURN a.name, b.name ORDER BY a.name, b.name`
	hinted := `MATCH (a:JoinExprSource) OPTIONAL MATCH (a)-[:JOIN_EXPR_S]->(b:JoinExprA|JoinExprB) USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name`
	want := [][]any{{"source", "a-only"}, {"unmatched", nil}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || control == nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted non-anchor label-expression rows/result=%#v err=%v, want %#v", control, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%snon-anchor label-expression JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%snon-anchor label-expression JOIN rows=%#v, want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil {
			t.Fatalf("%s did not expose non-anchor label-expression hash join: %#v", prefix, plan)
		}
	}
}

func TestOptionalHashJoinAnchorScanPlansStaticLabelExpressions(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinScanA:JoinScanShared), (:JoinScanA), (:JoinScanB), (:JoinScanOther)`)); err != nil {
		t.Fatal(err)
	}
	name := func(value string) *LabelExpr { return &LabelExpr{Op: "name", Name: value} }
	and := LabelExpr{Op: "and", Left: name("JoinScanA"), Right: name("JoinScanShared")}
	or := LabelExpr{Op: "or", Left: name("JoinScanA"), Right: name("JoinScanB")}
	subtraction := LabelExpr{Op: "and", Left: name("JoinScanA"), Right: &LabelExpr{Op: "not", Left: name("JoinScanShared")}}
	negated := LabelExpr{Op: "not", Left: name("JoinScanA")}
	for _, test := range []struct {
		name, operator, details string
		anchor                  NodeElem
		rows                    float64
	}{
		{name: "all nodes", operator: "AllNodesScan", details: "a", anchor: NodeElem{Var: "a"}, rows: 4},
		{name: "label list", operator: "NodeByLabelScan", details: "a:JoinScanA:JoinScanShared", anchor: NodeElem{Var: "a", Labels: []string{"JoinScanA", "JoinScanShared"}}, rows: 2},
		{name: "label expression name", operator: "NodeByLabelScan", details: "a:JoinScanA", anchor: NodeElem{Var: "a", LabelExpr: name("JoinScanA")}, rows: 10},
		{name: "label expression intersection", operator: "IntersectionNodeByLabelsScan", details: "a:JoinScanA&JoinScanShared", anchor: NodeElem{Var: "a", LabelExpr: &and}, rows: 10},
		{name: "label expression union", operator: "UnionNodeByLabelsScan", details: "a:JoinScanA|JoinScanB", anchor: NodeElem{Var: "a", LabelExpr: &or}, rows: 10},
		{name: "label expression subtraction", operator: "SubtractionNodeByLabelsScan", details: "a:JoinScanA&!JoinScanShared", anchor: NodeElem{Var: "a", LabelExpr: &subtraction}, rows: 0},
		{name: "standalone negation all-nodes scan", operator: "AllNodesScan", details: "a", anchor: NodeElem{Var: "a", LabelExpr: &negated}, rows: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			operator, details, rows := optionalHashJoinAnchorScan(g, nil, test.anchor)
			if operator != test.operator || details != test.details || rows != test.rows {
				t.Fatalf("anchor scan=(%s,%s,%g), want (%s,%s,%g)", operator, details, rows, test.operator, test.details, test.rows)
			}
		})
	}
}

func TestOptionalHashJoinAnchorScanUsesSmallLabelEstimateFallback(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:OptionalEstimateLabel), (:OptionalEstimateLabel), (:OtherLabel)`)); err != nil {
		t.Fatal(err)
	}
	operator, details, rows := optionalHashJoinAnchorScan(g, nil, NodeElem{Var: "n", Labels: []string{"OptionalEstimateLabel"}})
	if operator != "NodeByLabelScan" || details != "n:OptionalEstimateLabel" || rows != 10 {
		t.Fatalf("small static-label hash-join scan = (%q, %q, %v), want (NodeByLabelScan, n:OptionalEstimateLabel, 10)", operator, details, rows)
	}
}

func TestOptionalHashJoinLabelExpressionEligibility(t *testing.T) {
	name := func(label string) *LabelExpr { return &LabelExpr{Op: "name", Name: label} }
	positiveAndNot := &LabelExpr{Op: "and", Left: name("A"), Right: &LabelExpr{Op: "not", Left: name("B")}}
	for _, test := range []struct {
		name       string
		expression *LabelExpr
		want       bool
	}{
		{name: "no expression", want: true},
		{name: "single label", expression: name("A"), want: true},
		{name: "positive intersection", expression: &LabelExpr{Op: "and", Left: name("A"), Right: name("B")}, want: true},
		{name: "positive union", expression: &LabelExpr{Op: "or", Left: name("A"), Right: name("B")}, want: true},
		{name: "label subtraction", expression: positiveAndNot, want: true},
		{name: "standalone negation", expression: &LabelExpr{Op: "not", Left: name("A")}, want: true},
		{name: "negation inside union", expression: &LabelExpr{Op: "or", Left: name("A"), Right: &LabelExpr{Op: "not", Left: name("B")}}, want: true},
		{name: "dynamic token", expression: &LabelExpr{Op: "dynamic", Dynamic: LitExpr{Val: "A"}}, want: false},
		{name: "malformed intersection", expression: &LabelExpr{Op: "and", Left: name("A")}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := optionalHashJoinLabelExpressionSupported(test.expression); got != test.want {
				t.Fatalf("optionalHashJoinLabelExpressionSupported(%#v) = %v, want %v", test.expression, got, test.want)
			}
		})
	}
}

func TestOptionalJoinHintBuildsRepeatedNodeCycle(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(a:CycleStart {name: "loop"}),
		(b:CycleMid {name: "middle"}),
		(open:CycleStart {name: "open"}),
		(a)-[:CYCLE_R]->(b),
		(b)-[:CYCLE_S]->(a)`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (a:CycleStart)
		OPTIONAL MATCH (a)-[:CYCLE_R]->(b:CycleMid)-[:CYCLE_S]->(a)
		RETURN a.name, b.name ORDER BY a.name`
	hinted := `MATCH (a:CycleStart)
		OPTIONAL MATCH (a)-[:CYCLE_R]->(b:CycleMid)-[:CYCLE_S]->(a)
		USING JOIN ON a
		RETURN a.name, b.name ORDER BY a.name`
	want := [][]any{{"loop", "middle"}, {"open", nil}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted cycle rows=%#v err=%v, want %#v", control.Rows, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%srepeated-node JOIN query: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%srepeated-node JOIN rows=%#v, want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil {
			t.Fatalf("%s did not expose the cycle hash join: %#v", prefix, plan)
		}
	}
	pathPlain := `MATCH (a:CycleStart)
		OPTIONAL MATCH p=(a)-[:CYCLE_R]->(b:CycleMid)-[:CYCLE_S]->(a)
		RETURN a.name, p IS NULL, length(p) ORDER BY a.name`
	pathHinted := `MATCH (a:CycleStart)
		OPTIONAL MATCH p=(a)-[:CYCLE_R]->(b:CycleMid)-[:CYCLE_S]->(a)
		USING JOIN ON a
		RETURN a.name, p IS NULL, length(p) ORDER BY a.name`
	pathWant := [][]any{{"loop", false, int64(2)}, {"open", true, nil}}
	pathControl, err := Exec(g, mustParse(t, pathPlain))
	if err != nil || !reflect.DeepEqual(pathControl.Rows, pathWant) {
		t.Fatalf("unhinted named-path cycle rows=%#v err=%v, want %#v", pathControl.Rows, err, pathWant)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+pathHinted))
		if err != nil {
			t.Fatalf("%snamed-path cycle JOIN query: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, pathWant) {
			t.Fatalf("%snamed-path cycle JOIN rows=%#v, want %#v", prefix, result.Rows, pathWant)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil {
			t.Fatalf("%s did not expose the named-path hash join: %#v", prefix, plan)
		}
	}
}

func TestOptionalJoinHintDoesNotBypassRepeatedRelationshipSemanticError(t *testing.T) {
	base := `MATCH (a:RepeatedRelStart)
		OPTIONAL MATCH (a)-[r:REPEATED_REL]->(b:RepeatedRelMid)-[r:REPEATED_REL]->(c)
		%s
		RETURN a, r, b, c`
	for _, hint := range []string{"", "USING JOIN ON a"} {
		query, err := Parse(fmt.Sprintf(base, hint))
		if err != nil {
			t.Fatalf("parse repeated relationship query with hint %q: %v", hint, err)
		}
		if _, err := Exec(graph.New(), query); err == nil || !strings.Contains(err.Error(), `variable "r" already bound (relationship reused)`) {
			t.Errorf("repeated relationship query with hint %q error = %v, want semantic rebinding error", hint, err)
		}
	}
}

func TestOptionalJoinHintBuildsBoundedVariableLengthHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:Scientist {name: "Ada"})-[:MENTORS]->(:Scientist {name: "Grace"})-[:MENTORS]->(:Scientist {name: "Edsger"}),
		(:Scientist {name: "Lin"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:Scientist) OPTIONAL MATCH (s)-[r:MENTORS]->{1,2}(e:Scientist) RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
	hinted := `MATCH (s:Scientist) OPTIONAL MATCH (s)-[r:MENTORS]->{1,2}(e:Scientist) USING JOIN ON s RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
	want := [][]any{{"Ada", int64(2), "Edsger"}, {"Ada", int64(1), "Grace"}, {"Edsger", nil, nil}, {"Grace", int64(1), "Edsger"}, {"Lin", nil, nil}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted bounded variable-length OPTIONAL rows=%#v err=%v, want %#v", control.Rows, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%sbounded variable-length JOIN rows=%#v err=%v, want %#v", prefix, result.Rows, err, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" {
			if findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "VarLengthExpand(All)") == nil {
				t.Fatalf("%s did not expose the bounded variable-length hash-join branch: %#v", prefix, plan)
			}
		}
	}
	reversePlain := `MATCH (e:Scientist) OPTIONAL MATCH (s:Scientist)-[r:MENTORS]->{1,2}(e:Scientist) RETURN e.name, s.name, size(r) ORDER BY e.name, s.name`
	reverseHint := `MATCH (e:Scientist) OPTIONAL MATCH (s:Scientist)-[r:MENTORS]->{1,2}(e:Scientist) USING JOIN ON e RETURN e.name, s.name, size(r) ORDER BY e.name, s.name`
	reverseWant := [][]any{{"Ada", nil, nil}, {"Edsger", "Ada", int64(2)}, {"Edsger", "Grace", int64(1)}, {"Grace", "Ada", int64(1)}, {"Lin", nil, nil}}
	reverseControl, err := Exec(g, mustParse(t, reversePlain))
	if err != nil || !reflect.DeepEqual(reverseControl.Rows, reverseWant) {
		t.Fatalf("unhinted terminal-anchor bounded variable-length rows=%#v err=%v, want %#v", reverseControl.Rows, err, reverseWant)
	}
	reversed, err := Exec(g, mustParse(t, reverseHint))
	if err != nil || !reflect.DeepEqual(reversed.Rows, reverseControl.Rows) {
		t.Fatalf("bounded variable-length JOIN on terminal anchor rows=%#v err=%v, want %#v", reversed.Rows, err, reverseWant)
	}
	reverseProfile, err := Exec(g, mustParse(t, `PROFILE `+reverseHint))
	if err != nil || !reflect.DeepEqual(reverseProfile.Rows, reverseWant) ||
		findPlanOperatorByType(reverseProfile.Profile, "NodeRightOuterHashJoin") == nil ||
		findPlanOperatorByType(reverseProfile.Profile, "VarLengthExpand(All)") == nil {
		t.Fatalf("bounded variable-length terminal-anchor PROFILE rows=%#v err=%v profile=%#v", reverseProfile.Rows, err, reverseProfile.Profile)
	}
}

func TestOptionalJoinHintBuildsOpenBoundVariableLengthHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:Scientist {name: "Ada"})-[:MENTORS]->(:Scientist {name: "Grace"})-[:MENTORS]->(:Scientist {name: "Edsger"}),
		(:Scientist {name: "Lin"})`)); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Ada", int64(2), "Edsger"}, {"Ada", int64(1), "Grace"}, {"Edsger", nil, nil}, {"Grace", int64(1), "Edsger"}, {"Lin", nil, nil}}
	cases := []struct {
		name, input, pattern, joinVariable string
	}{
		{"outgoing plus", `(s:Scientist)`, `(s)-[r:MENTORS]->+(e:Scientist)`, "s"},
		{"outgoing open upper bound", `(s:Scientist)`, `(s)-[r:MENTORS]->{1,}(e:Scientist)`, "s"},
		{"legacy bounded", `(s:Scientist)`, `(s)-[r:MENTORS*1..2]->(e:Scientist)`, "s"},
		{"legacy unbounded", `(s:Scientist)`, `(s)-[r:MENTORS*]->(e:Scientist)`, "s"},
		{"incoming plus", `(s:Scientist)`, `(s)<-[r:MENTORS]-+(e:Scientist)`, "s"},
		{"undirected plus", `(s:Scientist)`, `(s)-[r:MENTORS]-+(e:Scientist)`, "s"},
		{"terminal anchor", `(e:Scientist)`, `(s:Scientist)-[r:MENTORS]->+(e:Scientist)`, "e"},
	}
	for _, test := range cases {
		plain := `MATCH ` + test.input + ` OPTIONAL MATCH ` + test.pattern + ` RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
		hinted := `MATCH ` + test.input + ` OPTIONAL MATCH ` + test.pattern + ` USING JOIN ON ` + test.joinVariable + ` RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
		control, err := Exec(g, mustParse(t, plain))
		if err != nil {
			t.Fatalf("unhinted %s rows=%#v err=%v", test.name, control.Rows, err)
		}
		if test.name == "outgoing plus" || test.name == "outgoing open upper bound" {
			if !reflect.DeepEqual(control.Rows, want) {
				t.Fatalf("unhinted %s rows=%#v, want %#v", test.name, control.Rows, want)
			}
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := Exec(g, mustParse(t, prefix+hinted))
			if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, control.Rows) {
				t.Fatalf("%s%s JOIN rows=%#v err=%v, want ordinary rows %#v", prefix, test.name, result.Rows, err, control.Rows)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "VarLengthExpand(All)") == nil) {
				t.Fatalf("%s%s plan omitted the hash-join or quantified expansion: %#v", prefix, test.name, plan)
			}
		}
	}
}

func TestOptionalJoinHintBuildsQuantifiedPathHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:Scientist {name: "Ada"})-[:MENTORS]->(:Scientist {name: "Grace"})-[:MENTORS]->(:Scientist {name: "Edsger"}),
		(:Scientist {name: "Lin"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:Scientist) OPTIONAL MATCH (s) ((a)-[r:MENTORS]->(e:Scientist)){1,2} RETURN s.name, size(r), size(e) ORDER BY s.name`
	hinted := `MATCH (s:Scientist) OPTIONAL MATCH (s) ((a)-[r:MENTORS]->(e:Scientist)){1,2} USING JOIN ON s RETURN s.name, size(r), size(e) ORDER BY s.name`
	control, err := Exec(g, mustParse(t, plain))
	if err != nil {
		t.Fatalf("unhinted QPP OPTIONAL MATCH: %v", err)
	}
	want := [][]any{{"Ada", int64(1), int64(1)}, {"Ada", int64(2), int64(2)}, {"Edsger", nil, nil}, {"Grace", int64(1), int64(1)}, {"Lin", nil, nil}}
	if !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted QPP OPTIONAL MATCH rows=%#v, want %#v", control.Rows, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%sQPP OPTIONAL JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && (!reflect.DeepEqual(result.Rows, control.Rows) || !reflect.DeepEqual(result.Rows, want)) {
			t.Fatalf("%sQPP OPTIONAL JOIN rows=%#v, want ordinary rows %#v", prefix, result.Rows, control.Rows)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "Repeat(Trail)") == nil) {
			t.Fatalf("%sQPP OPTIONAL JOIN omitted hash join or repeat operator: %#v", prefix, plan)
		}
	}
}

func TestOptionalJoinHintBuildsQuantifiedPathHashJoinWithMultiHopScalarPrefix(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(s:QPPPrefixStart {name: "Ada"})-[:QPP_PREFIX]->(a:QPPAnchor {name: "A"})-[:QPP_REPEAT]->(:QPPNode {name: "B"})-[:QPP_REPEAT]->(:QPPNode {name: "C"}),
		(:QPPPrefixStart {name: "Lin"}),
		(:QPPAnchor {name: "Lonely"})`)); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, left, optional, joinVariable string
		want                               [][]any
	}{
		{
			name:         "join on first scalar-prefix node",
			left:         `MATCH (s:QPPPrefixStart)`,
			optional:     `(s:QPPPrefixStart)-[:QPP_PREFIX]->(a:QPPAnchor) ((x)-[:QPP_REPEAT]->(y:QPPNode)){1,2}`,
			joinVariable: "s",
			want: [][]any{
				{"Ada", "A", int64(1)}, {"Ada", "A", int64(2)}, {"Lin", nil, nil},
			},
		},
		{
			name:         "join on terminal scalar-prefix node",
			left:         `MATCH (a:QPPAnchor)`,
			optional:     `(s:QPPPrefixStart)-[:QPP_PREFIX]->(a:QPPAnchor) ((x)-[:QPP_REPEAT]->(y:QPPNode)){1,2}`,
			joinVariable: "a",
			want: [][]any{
				{"Ada", "A", int64(1)}, {"Ada", "A", int64(2)}, {nil, "Lonely", nil},
			},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			plain := test.left + ` OPTIONAL MATCH ` + test.optional + ` RETURN s.name, a.name, size(y) ORDER BY 1, 2, 3`
			hinted := test.left + ` OPTIONAL MATCH ` + test.optional + ` USING JOIN ON ` + test.joinVariable + ` RETURN s.name, a.name, size(y) ORDER BY 1, 2, 3`
			control, err := Exec(g, mustParse(t, plain))
			if err != nil || !reflect.DeepEqual(control.Rows, test.want) {
				t.Fatalf("unhinted scalar-prefix QPP rows=%#v err=%v, want %#v", control.Rows, err, test.want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := Exec(g, mustParse(t, prefix+hinted))
				if err != nil {
					t.Fatalf("%sscalar-prefix QPP JOIN: %v", prefix, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("%sscalar-prefix QPP JOIN rows=%#v, want %#v", prefix, result.Rows, test.want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "Repeat(Trail)") == nil) {
					t.Fatalf("%sscalar-prefix QPP plan omitted hash join or repeat operator: %#v", prefix, plan)
				}
			}
		})
	}
}

func TestOptionalJoinHintHashesQuantifiedRelationshipGroupVariables(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:GroupJoinStart {name: "A"})-[:GROUP_JOIN_R]->(:GroupJoinMiddle {name: "B"})-[:GROUP_JOIN_R]->(:GroupJoinEnd {name: "C"}),
		(:GroupJoinStart {name: "D"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH ((x)-[r:GROUP_JOIN_R]->(y)){1,2}
		OPTIONAL MATCH (s:GroupJoinStart) ((a)-[r:GROUP_JOIN_R]->(b)){1,2}
		RETURN size(r), coalesce(s.name, "none") ORDER BY 1 DESC, 2`
	hinted := `MATCH ((x)-[r:GROUP_JOIN_R]->(y)){1,2}
		OPTIONAL MATCH (s:GroupJoinStart) ((a)-[r:GROUP_JOIN_R]->(b)){1,2} USING JOIN ON r
		RETURN size(r), coalesce(s.name, "none") ORDER BY 1 DESC, 2`
	want := [][]any{{int64(1), "A"}, {int64(2), "A"}, {int64(1), "none"}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("ordinary relationship-group optional match = %#v, err=%v; want %#v", control.Rows, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%srelationship-group optional join: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%srelationship-group optional rows = %#v; want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "Repeat(Trail)") == nil) {
			t.Fatalf("%srelationship-group join plan omitted its hash join or repeat: %#v", prefix, plan)
		}
	}
	nodeA, err := g.AddNode([]string{"NodeGroupStart"}, graph.Properties{"name": "node-a"})
	if err != nil {
		t.Fatal(err)
	}
	nodeB, err := g.AddNode([]string{"NodeGroupMiddle"}, graph.Properties{"name": "B"})
	if err != nil {
		t.Fatal(err)
	}
	nodeC, err := g.AddNode([]string{"NodeGroupEnd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherA, err := g.AddNode([]string{"NodeGroupOther"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherB, err := g.AddNode([]string{"NodeGroupMiddle"}, graph.Properties{"name": "other-b"})
	if err != nil {
		t.Fatal(err)
	}
	otherC, err := g.AddNode([]string{"NodeGroupEnd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range []struct {
		start, end uint64
		typ        string
	}{{nodeA, nodeB, "NODE_GROUP_R"}, {nodeB, nodeC, "NODE_GROUP_S"}, {otherA, otherB, "NODE_GROUP_R"}, {otherB, otherC, "NODE_GROUP_S"}} {
		if _, err := g.AddRel(edge.typ, edge.start, edge.end, nil); err != nil {
			t.Fatal(err)
		}
	}
	nodeGroupCypher := func(hint string) string {
		return `MATCH ((x)-[:NODE_GROUP_R]->(n:NodeGroupMiddle)-[:NODE_GROUP_S]->(y)){1}
			OPTIONAL MATCH (s:NodeGroupStart) ((a)-[:NODE_GROUP_R]->(n:NodeGroupMiddle)-[:NODE_GROUP_S]->(b)){1}` + hint + `
			RETURN [node IN n | node.name], coalesce(s.name, "none") ORDER BY 1, 2`
	}
	plainNodeGroups, err := Exec(g, mustParse(t, nodeGroupCypher("")))
	if err != nil {
		t.Fatalf("ordinary node-group OPTIONAL MATCH: %v", err)
	}
	wantNodeGroups := [][]any{{[]any{"B"}, "node-a"}, {[]any{"other-b"}, "none"}}
	if !reflect.DeepEqual(plainNodeGroups.Rows, wantNodeGroups) {
		t.Fatalf("ordinary node-group OPTIONAL MATCH rows = %#v; want %#v", plainNodeGroups.Rows, wantNodeGroups)
	}
	hintedNodeGroups, err := Exec(g, mustParse(t, nodeGroupCypher(" USING JOIN ON n")))
	if err != nil || !reflect.DeepEqual(hintedNodeGroups.Rows, wantNodeGroups) {
		var hintedRows [][]any
		if hintedNodeGroups != nil {
			hintedRows = hintedNodeGroups.Rows
		}
		t.Fatalf("node-group hash join rows = %#v, err=%v; ordinary rows %#v", hintedRows, err, plainNodeGroups.Rows)
	}
	nodeGroupPattern := Pattern{
		Prefix: &Pattern{Elements: []PatternElem{NodeElem{Var: "s", Labels: []string{"NodeGroupStart"}}}},
		Quantified: &QuantifiedPattern{Min: 1, Max: 1, Pattern: Pattern{Elements: []PatternElem{
			NodeElem{Var: "a"}, RelElem{Types: []string{"NODE_GROUP_R"}, Dir: DirOutgoing},
			NodeElem{Var: "n", Labels: []string{"NodeGroupMiddle"}}, RelElem{Types: []string{"NODE_GROUP_S"}, Dir: DirOutgoing}, NodeElem{Var: "b"},
		}}},
	}
	nodeInputs := []row{
		{"n": []any{g.Node(nodeB)}},
		{"n": []any{g.Node(otherB)}},
	}
	nodeRows, err := optionalHashJoinRowsOnGroupVariables(g, NewEvalCtx(g, nil), nodeInputs, nodeGroupPattern, []string{"n"})
	if err != nil || len(nodeRows) != 2 || nodeRows[0]["s"].(*graph.Node).ID != nodeA || nodeRows[1]["s"] != nil {
		t.Fatalf("node-group hash join = %#v, err=%v; want matching and null-extended group rows", nodeRows, err)
	}
	if _, err := Exec(g, mustParse(t, `CREATE
		(:MultiGroupPrefixRoot {enabled: true})-[:MULTI_GROUP_PREFIX {weight: 1}]->(:MultiGroupPrefixMiddle)-[:MULTI_GROUP_PREFIX_2 {weight: 1}]->(:MultiGroupJoinStart {name: "matched", enabled: true})-[:MULTI_GROUP_R]->(:MultiGroupJoinMiddle)-[:MULTI_GROUP_S]->(:MultiGroupJoinEnd),
		(:MultiGroupJoinOther {name: "unmatched"})-[:MULTI_GROUP_R]->(:MultiGroupJoinMiddle)-[:MULTI_GROUP_S]->(:MultiGroupJoinEnd)`)); err != nil {
		t.Fatal(err)
	}
	multiGroupQuery := func(hint string) string {
		return `MATCH ((a)-[first:MULTI_GROUP_R]->(m:MultiGroupJoinMiddle)-[second:MULTI_GROUP_S]->(b)){1}
			OPTIONAL MATCH (root:MultiGroupPrefixRoot WHERE root.enabled = true)-[prefixOne:MULTI_GROUP_PREFIX]->(:MultiGroupPrefixMiddle)-[prefixTwo:MULTI_GROUP_PREFIX_2 WHERE prefixTwo.weight > 0]->(s:MultiGroupJoinStart WHERE s.enabled = true) ((x)-[first:MULTI_GROUP_R]->(m:MultiGroupJoinMiddle)-[second:MULTI_GROUP_S]->(y)){1}` + hint + `
			RETURN size(first), size(second), coalesce(s.name, "none") ORDER BY 1, 2, 3`
	}
	multiGroupWant := [][]any{{int64(1), int64(1), "matched"}, {int64(1), int64(1), "none"}}
	plainMultiGroups, err := Exec(g, mustParse(t, multiGroupQuery("")))
	if err != nil || !reflect.DeepEqual(plainMultiGroups.Rows, multiGroupWant) {
		t.Fatalf("ordinary multi-group OPTIONAL MATCH rows = %#v, err=%v; want %#v", plainMultiGroups.Rows, err, multiGroupWant)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+multiGroupQuery(" USING JOIN ON m, first, second")))
		if err != nil {
			t.Fatalf("%smulti-group optional join: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, multiGroupWant) {
			t.Fatalf("%smulti-group rows = %#v; want %#v", prefix, result.Rows, multiGroupWant)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" {
			join := findPlanOperatorByType(plan, "NodeRightOuterHashJoin")
			planText := fmt.Sprint(plan)
			if join == nil || !strings.Contains(fmt.Sprint(join["args"]), "m, first, second") ||
				findPlanOperatorByType(plan, "Repeat(Trail)") == nil || !strings.Contains(planText, "MULTI_GROUP_PREFIX") ||
				!strings.Contains(planText, "MULTI_GROUP_PREFIX_2") {
				t.Fatalf("%smulti-group plan omitted composite hash join or repeat: %#v", prefix, plan)
			}
		}
	}
}

func TestQuantifiedGroupHashJoinHelpersValidateBindings(t *testing.T) {
	node := &graph.Node{ID: 7}
	relationship := &graph.Relationship{ID: 11}
	for _, test := range []struct {
		name     string
		bindings row
		want     bool
	}{
		{name: "ordered relationship group", bindings: row{"group": []any{relationship}}, want: true},
		{name: "ordered node group", bindings: row{"group": []any{node}}, want: true},
		{name: "empty group", bindings: row{"group": []any{}}, want: true},
		{name: "missing group", bindings: row{}, want: false},
		{name: "null group", bindings: row{"group": []any(nil)}, want: false},
		{name: "nil node element", bindings: row{"group": []any{(*graph.Node)(nil)}}, want: false},
		{name: "nil relationship element", bindings: row{"group": []any{(*graph.Relationship)(nil)}}, want: false},
		{name: "scalar element", bindings: row{"group": []any{int64(7)}}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, ok := hashJoinGroupTuple(test.bindings, []string{"group"})
			if ok != test.want || ok && key == "" && len(test.bindings["group"].([]any)) != 0 {
				t.Fatalf("group tuple = %q, %v; want valid=%v", key, ok, test.want)
			}
		})
	}
	firstRel := &graph.Relationship{ID: 20}
	secondRel := &graph.Relationship{ID: 21}
	composite, validComposite := hashJoinGroupTuple(row{
		"first": []any{firstRel}, "second": []any{secondRel},
	}, []string{"first", "second"})
	reordered, validReordered := hashJoinGroupTuple(row{
		"first": []any{secondRel}, "second": []any{firstRel},
	}, []string{"first", "second"})
	mixed, validMixed := hashJoinGroupTuple(row{
		"first": []any{node}, "second": []any{firstRel},
	}, []string{"first", "second"})
	if !validComposite || !validReordered || composite == reordered || !validMixed || mixed == composite {
		t.Fatalf("composite group keys failed to preserve variable order and entity kind: %q/%q/%q (%v/%v/%v)", composite, reordered, mixed, validComposite, validReordered, validMixed)
	}
	if rowsHaveBoundGroupVariables(nil, []string{"group"}) || rowsHaveBoundGroupVariables([]row{{"group": []any{node}}}, nil) ||
		rowsHaveBoundGroupVariables([]row{{"group": []any{node}}, {}}, []string{"group"}) ||
		!rowsHaveBoundGroupVariables([]row{{"group": []any{node}}, {"group": []any{relationship}}}, []string{"group"}) {
		t.Fatal("group-variable row binding validation returned an unexpected result")
	}
	pattern := Pattern{
		Prefix: &Pattern{Elements: []PatternElem{NodeElem{Var: "start"}}},
		Quantified: &QuantifiedPattern{Min: 1, Max: 2, Pattern: Pattern{Elements: []PatternElem{
			NodeElem{Var: "left"}, RelElem{Var: "group"}, NodeElem{Var: "right"},
		}}},
	}
	if !plannerOptionalHashJoinGroupVariable(pattern, "group") || plannerOptionalHashJoinGroupVariable(pattern, "missing") ||
		plannerOptionalHashJoinGroupVariables(pattern, []string{"group", "missing"}) ||
		plannerOptionalHashJoinGroupVariables(pattern, []string{"group", "group"}) ||
		plannerOptionalHashJoinGroupVariables(pattern, nil) ||
		plannerOptionalHashJoinGroupVariables(Pattern{
			Prefix: &Pattern{Elements: []PatternElem{NodeElem{}}}, Quantified: pattern.Quantified,
		}, []string{"group"}) ||
		plannerOptionalHashJoinGroupVariable(Pattern{}, "group") ||
		plannerOptionalHashJoinGroupVariable(Pattern{
			Prefix: &Pattern{Elements: []PatternElem{RelElem{Var: "notNode"}}}, Quantified: pattern.Quantified,
		}, "group") {
		t.Fatal("quantified group-variable planner eligibility returned an unexpected result")
	}
	ctx := NewEvalCtx(graph.New(), nil)
	for _, test := range []struct {
		name      string
		g         *graph.Graph
		ctx       *EvalCtx
		pattern   Pattern
		variables []string
	}{
		{name: "nil graph", ctx: ctx, pattern: pattern, variables: []string{"group"}},
		{name: "nil context", g: ctx.g, pattern: pattern, variables: []string{"group"}},
		{name: "no keys", g: ctx.g, ctx: ctx, pattern: pattern},
		{name: "non-group key", g: ctx.g, ctx: ctx, pattern: pattern, variables: []string{"start"}},
		{name: "unnamed prefix", g: ctx.g, ctx: ctx, pattern: Pattern{
			Prefix: &Pattern{Elements: []PatternElem{NodeElem{}}}, Quantified: pattern.Quantified,
		}, variables: []string{"group"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := optionalHashJoinRowsOnGroupVariables(test.g, test.ctx, nil, test.pattern, test.variables); err == nil {
				t.Fatal("invalid group-variable hash join did not return an error")
			}
		})
	}
	graphValue := graph.New()
	startID, err := graphValue.AddNode([]string{"GroupJoinStart"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	endID, err := graphValue.AddNode([]string{"GroupJoinEnd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relationshipID, err := graphValue.AddRel("GroupJoinRel", startID, endID, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherStartID, err := graphValue.AddNode([]string{"GroupJoinStart"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conflicting := Pattern{
		Prefix: &Pattern{Elements: []PatternElem{NodeElem{Var: "start", Labels: []string{"GroupJoinStart"}}}},
		Quantified: &QuantifiedPattern{Min: 1, Max: 2, Pattern: Pattern{Elements: []PatternElem{
			NodeElem{Var: "left"}, RelElem{Var: "group", Types: []string{"GroupJoinRel"}}, NodeElem{Var: "right"},
		}}}, PathVar: "path",
	}
	result, err := optionalHashJoinRowsOnGroupVariables(graphValue, NewEvalCtx(graphValue, nil), []row{{
		"group": []any{graphValue.Rel(relationshipID)}, "start": graphValue.Node(otherStartID),
	}}, conflicting, []string{"group"})
	if err != nil || len(result) != 1 || result[0]["left"] != nil || result[0]["right"] != nil {
		t.Fatalf("conflicting overlapping binding did not null-extend the optional QPP: %#v, err=%v", result, err)
	}
}

func TestOptionalJoinQuantifiedPrefixRejectsCorrelatedAndAmbiguousShapes(t *testing.T) {
	basePattern := func() Pattern {
		return Pattern{
			Prefix: &Pattern{Elements: []PatternElem{
				NodeElem{Var: "start"}, RelElem{Var: "prefixRel"}, NodeElem{Var: "anchor"},
			}},
			Quantified: &QuantifiedPattern{Min: 1, Max: 2, Pattern: Pattern{Elements: []PatternElem{
				NodeElem{Var: "innerStart"}, RelElem{Var: "repeatRel"}, NodeElem{Var: "innerEnd"},
			}}},
		}
	}
	baseMatch := func() MatchClause {
		return MatchClause{PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"start"}}}}
	}
	tests := []struct {
		name   string
		mutate func(*MatchClause, *Pattern)
	}{
		{
			name: "correlated selector count",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				expression := VarExpr{Name: "outer"}
				pattern.PathSelectorCountExpr = expression
				pattern.Prefix.PathSelectorCountExpr = expression
			},
		},
		{
			name: "duplicate scalar-prefix variable",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[2] = NodeElem{Var: "start"}
			},
		},
		{
			name: "correlated node property map",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[0] = NodeElem{Var: "start", Props: map[string]Expr{"key": VarExpr{Name: "outer"}}}
			},
		},
		{
			name: "correlated node inline predicate",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[0] = NodeElem{Var: "start", Where: VarExpr{Name: "outer"}}
			},
		},
		{
			name: "relationship variable collides with node",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[1] = RelElem{Var: "start"}
			},
		},
		{
			name: "variable-length scalar prefix relationship",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[1] = RelElem{Var: "prefixRel", VarLength: true}
			},
		},
		{
			name: "dynamic scalar-prefix relationship type",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[1] = RelElem{DynamicTypes: []Expr{LitExpr{Val: "R"}}}
			},
		},
		{
			name: "correlated relationship property map",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[1] = RelElem{Var: "prefixRel", Props: map[string]Expr{"key": VarExpr{Name: "outer"}}}
			},
		},
		{
			name: "correlated relationship inline predicate",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[1] = RelElem{Var: "prefixRel", Where: VarExpr{Name: "outer"}}
			},
		},
		{
			name: "malformed scalar-prefix path",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements = pattern.Prefix.Elements[:2]
			},
		},
		{
			name: "non-node scalar-prefix start",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Prefix.Elements[0] = RelElem{}
			},
		},
		{
			name: "nested or decorated repeated body",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.PathVar = "nested"
			},
		},
		{
			name: "dynamic repeated-body label",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[0] = NodeElem{Var: "innerStart", DynamicLabels: []Expr{LitExpr{Val: "Label"}}}
			},
		},
		{
			name: "repeated-body variable collides with prefix",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[0] = NodeElem{Var: "start"}
			},
		},
		{
			name: "correlated repeated-body node property",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[0] = NodeElem{Var: "innerStart", Props: map[string]Expr{"key": VarExpr{Name: "outer"}}}
			},
		},
		{
			name: "correlated repeated-body node predicate",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[0] = NodeElem{Var: "innerStart", Where: VarExpr{Name: "outer"}}
			},
		},
		{
			name: "variable-length repeated-body relationship",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[1] = RelElem{Var: "repeatRel", VarLength: true}
			},
		},
		{
			name: "repeated-body relationship collides with prefix",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[1] = RelElem{Var: "start"}
			},
		},
		{
			name: "correlated repeated-body relationship property",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[1] = RelElem{Var: "repeatRel", Props: map[string]Expr{"key": VarExpr{Name: "outer"}}}
			},
		},
		{
			name: "correlated repeated-body relationship predicate",
			mutate: func(_ *MatchClause, pattern *Pattern) {
				pattern.Quantified.Pattern.Elements[1] = RelElem{Var: "repeatRel", Where: VarExpr{Name: "outer"}}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			match, pattern := baseMatch(), basePattern()
			test.mutate(&match, &pattern)
			if _, _, ok := plannerOptionalHashJoinQuantifiedPattern(match, pattern); ok {
				t.Fatal("unsafe scalar-prefix QPP shape was selected for hash join")
			}
		})
	}
}

func TestOptionalJoinHintPreservesQuantifiedShortestPathSelection(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(s:OptionalSelectedJoinStart {name: "Ada"})-[:OPTIONAL_SELECTED_JOIN]->(target:OptionalSelectedJoinTarget {name: "Target"}),
		(s)-[:OPTIONAL_SELECTED_JOIN]->(:OptionalSelectedJoinMiddle {name: "Middle"})-[:OPTIONAL_SELECTED_JOIN]->(target),
		(:OptionalSelectedJoinStart {name: "Lin"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `CYPHER 25 MATCH (s:OptionalSelectedJoinStart) OPTIONAL MATCH p = SHORTEST 1 (s) ((a)-[:OPTIONAL_SELECTED_JOIN]->(b:OptionalSelectedJoinTarget|OptionalSelectedJoinMiddle)){1,2} RETURN s.name, length(p), b[0].name ORDER BY s.name, b[0].name, length(p)`
	hinted := `CYPHER 25 MATCH (s:OptionalSelectedJoinStart) OPTIONAL MATCH p = SHORTEST 1 (s) ((a)-[:OPTIONAL_SELECTED_JOIN]->(b:OptionalSelectedJoinTarget|OptionalSelectedJoinMiddle)){1,2} USING JOIN ON s RETURN s.name, length(p), b[0].name ORDER BY s.name, b[0].name, length(p)`
	selectors := []struct {
		name string
		want [][]any
	}{
		{"SHORTEST 1", [][]any{{"Ada", int64(1), "Middle"}, {"Ada", int64(1), "Target"}, {"Lin", nil, nil}}},
		{"ALL SHORTEST", [][]any{{"Ada", int64(1), "Middle"}, {"Ada", int64(1), "Target"}, {"Lin", nil, nil}}},
		{"ANY SHORTEST", [][]any{{"Ada", int64(1), "Middle"}, {"Ada", int64(1), "Target"}, {"Lin", nil, nil}}},
		{"SHORTEST 1 GROUPS", [][]any{{"Ada", int64(1), "Middle"}, {"Ada", int64(1), "Target"}, {"Lin", nil, nil}}},
		{"SHORTEST 2 GROUPS", [][]any{{"Ada", int64(1), "Middle"}, {"Ada", int64(2), "Middle"}, {"Ada", int64(1), "Target"}, {"Lin", nil, nil}}},
	}
	for _, selector := range selectors {
		plainQuery := strings.Replace(plain, "SHORTEST 1", selector.name, 1)
		hintedQuery := strings.Replace(hinted, "SHORTEST 1", selector.name, 1)
		control, err := Exec(g, mustParse(t, plainQuery))
		if err != nil || !reflect.DeepEqual(control.Rows, selector.want) {
			t.Fatalf("unhinted %s selected QPP rows=%#v err=%v, want %#v", selector.name, control.Rows, err, selector.want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := Exec(g, mustParse(t, prefix+hintedQuery))
			if err != nil {
				t.Fatalf("%s%s selected QPP optional JOIN: %v", prefix, selector.name, err)
			}
			if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, selector.want) {
				t.Fatalf("%s%s selected QPP rows=%#v, want %#v", prefix, selector.name, result.Rows, selector.want)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil ||
				findPlanOperatorByType(plan, "Repeat(Trail)") == nil ||
				findPlanOperatorByType(plan, "StatefulShortestPath(All)") == nil) {
				t.Fatalf("%s%s selected QPP plan omitted hash join, repeat, or selector operator: %#v", prefix, selector.name, plan)
			}
		}
	}
	parameterized := strings.Replace(hinted, "SHORTEST 1", "SHORTEST $k", 1)
	result, err := ExecParams(g, mustParse(t, parameterized), Params{"k": int64(1)})
	if err != nil || !reflect.DeepEqual(result.Rows, selectors[0].want) {
		t.Fatalf("parameterized selected QPP optional JOIN rows=%#v err=%v, want %#v", result.Rows, err, selectors[0].want)
	}
}

func TestSameOptionalHashJoinSelectorExpression(t *testing.T) {
	tests := []struct {
		name        string
		left, right Expr
		want        bool
	}{
		{name: "both absent", want: true},
		{name: "left absent", right: LitExpr{Val: int64(1)}},
		{name: "right absent", left: LitExpr{Val: int64(1)}},
		{name: "same expression", left: BinExpr{L: LitExpr{Val: int64(1)}, Op: "+", R: LitExpr{Val: int64(1)}}, right: BinExpr{L: LitExpr{Val: int64(1)}, Op: "+", R: LitExpr{Val: int64(1)}}, want: true},
		{name: "different expression", left: LitExpr{Val: int64(1)}, right: LitExpr{Val: int64(2)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sameOptionalHashJoinSelectorExpression(test.left, test.right); got != test.want {
				t.Fatalf("sameOptionalHashJoinSelectorExpression(%#v, %#v)=%t, want %t", test.left, test.right, got, test.want)
			}
		})
	}
}

func TestOptionalJoinHintPreservesAcyclicQuantifiedPathMode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(a:JoinAcyclic {name: "A"}), (b:JoinAcyclic {name: "B"}), (c:JoinAcyclic {name: "isolated"}),
		(a)-[:JOIN_ACYCLIC]->(b), (b)-[:JOIN_ACYCLIC]->(a)`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:JoinAcyclic) OPTIONAL MATCH ACYCLIC (s) ((a)-[:JOIN_ACYCLIC]->(b)){1,2} RETURN s.name, size(b) ORDER BY s.name`
	hinted := `MATCH (s:JoinAcyclic) OPTIONAL MATCH ACYCLIC (s) ((a)-[:JOIN_ACYCLIC]->(b)){1,2} USING JOIN ON s RETURN s.name, size(b) ORDER BY s.name`
	control, err := Exec(g, mustParse(t, plain))
	if err != nil {
		t.Fatalf("unhinted ACYCLIC QPP OPTIONAL MATCH: %v", err)
	}
	want := [][]any{{"A", int64(1)}, {"B", int64(1)}, {"isolated", nil}}
	if !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted ACYCLIC QPP rows=%#v, want %#v", control.Rows, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%sACYCLIC QPP OPTIONAL JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%sACYCLIC QPP OPTIONAL JOIN rows=%#v, want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "Repeat(Trail)") == nil) {
			t.Fatalf("%sACYCLIC QPP plan omitted hash join or repeat operator: %#v", prefix, plan)
		}
	}

}

func TestOptionalJoinHintPreservesTrailAndWalkPathModes(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(a:TrailWalkJoin {name: "A"}), (b:TrailWalkJoin {name: "B"}), (c:TrailWalkJoin {name: "isolated"}),
		(a)-[:TRAIL_WALK_JOIN]->(b), (b)-[:TRAIL_WALK_JOIN]->(a)`)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"TRAIL", "WALK"} {
		t.Run(mode, func(t *testing.T) {
			plain := fmt.Sprintf(`MATCH (s:TrailWalkJoin) OPTIONAL MATCH %s (s) ((a)-[:TRAIL_WALK_JOIN]->(b)){1,2} RETURN s.name, size(b) ORDER BY s.name, size(b)`, mode)
			hinted := fmt.Sprintf(`MATCH (s:TrailWalkJoin) OPTIONAL MATCH %s (s) ((a)-[:TRAIL_WALK_JOIN]->(b)){1,2} USING JOIN ON s RETURN s.name, size(b) ORDER BY s.name, size(b)`, mode)
			want := [][]any{{"A", int64(1)}, {"A", int64(2)}, {"B", int64(1)}, {"B", int64(2)}, {"isolated", nil}}
			control, err := Exec(g, mustParse(t, plain))
			if err != nil || !reflect.DeepEqual(control.Rows, want) {
				t.Fatalf("unhinted %s QPP OPTIONAL rows=%#v err=%v, want %#v", mode, control.Rows, err, want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := Exec(g, mustParse(t, prefix+hinted))
				if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
					t.Fatalf("%s%s QPP OPTIONAL JOIN rows=%#v err=%v, want %#v", prefix, mode, result.Rows, err, want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil || findPlanOperatorByType(plan, "Repeat(Trail)") == nil) {
					t.Fatalf("%s%s QPP OPTIONAL JOIN omitted hash join or repeat operator: %#v", prefix, mode, plan)
				}
			}
		})
	}
	// WALK is the only explicit path mode that can combine with REPEATABLE
	// ELEMENTS. The repeated self-loop relationship must survive the independent
	// hash-join branch.
	if _, err := Exec(g, mustParse(t, `CREATE (n:WalkRepeatJoin {name: "loop"})-[:WALK_REPEAT_JOIN]->(n)`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH REPEATABLE ELEMENTS (s:WalkRepeatJoin) OPTIONAL MATCH WALK (s)-[:WALK_REPEAT_JOIN]->(s)-[:WALK_REPEAT_JOIN]->(s) RETURN s.name`
	hinted := `MATCH REPEATABLE ELEMENTS (s:WalkRepeatJoin) OPTIONAL MATCH WALK (s)-[:WALK_REPEAT_JOIN]->(s)-[:WALK_REPEAT_JOIN]->(s) USING JOIN ON s RETURN s.name`
	want := [][]any{{"loop"}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted repeatable WALK rows=%#v err=%v, want %#v", control.Rows, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%srepeatable WALK JOIN rows=%#v err=%v, want %#v", prefix, result.Rows, err, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil {
			t.Fatalf("%srepeatable WALK JOIN omitted hash join: %#v", prefix, plan)
		}
	}
}

func TestOptionalJoinHintPreservesAcyclicFixedPathMode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(a:FixedAcyclicJoin {name: "A"}), (b:FixedAcyclicJoin {name: "B"}), (c:FixedAcyclicJoin {name: "C"}),
		(a)-[:FIXED_ACYCLIC_JOIN]->(b), (b)-[:FIXED_ACYCLIC_JOIN]->(a), (b)-[:FIXED_ACYCLIC_JOIN]->(c)`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:FixedAcyclicJoin) OPTIONAL MATCH ACYCLIC (s)-[:FIXED_ACYCLIC_JOIN]->(m)-[:FIXED_ACYCLIC_JOIN]->(e) RETURN s.name, e.name ORDER BY s.name, e.name`
	hinted := `MATCH (s:FixedAcyclicJoin) OPTIONAL MATCH ACYCLIC (s)-[:FIXED_ACYCLIC_JOIN]->(m)-[:FIXED_ACYCLIC_JOIN]->(e) USING JOIN ON s RETURN s.name, e.name ORDER BY s.name, e.name`
	control, err := Exec(g, mustParse(t, plain))
	if err != nil {
		t.Fatalf("unhinted ACYCLIC fixed-path OPTIONAL MATCH: %v", err)
	}
	want := [][]any{{"A", "C"}, {"B", nil}, {"C", nil}}
	if !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted ACYCLIC fixed-path rows=%#v, want %#v", control.Rows, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil {
			t.Fatalf("%sACYCLIC fixed-path OPTIONAL JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%sACYCLIC fixed-path OPTIONAL JOIN rows=%#v, want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil {
			t.Fatalf("%sACYCLIC fixed-path plan omitted the hash join: %#v", prefix, plan)
		}
	}
}

func TestOptionalJoinHintBuildsMultiHopQuantifiedPathHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(s:QPPStart {name: "matched"})-[:QPP_FIRST]->(:QPPMiddle)-[:QPP_SECOND]->(:QPPEnd),
		(:QPPStart {name: "unmatched"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:QPPStart) OPTIONAL MATCH (s) ((a)-[:QPP_FIRST]->(m)-[:QPP_SECOND]->(b:QPPEnd)){1} RETURN s.name, size(m), size(b) ORDER BY s.name`
	hinted := `MATCH (s:QPPStart) OPTIONAL MATCH (s) ((a)-[:QPP_FIRST]->(m)-[:QPP_SECOND]->(b:QPPEnd)){1} USING JOIN ON s RETURN s.name, size(m), size(b) ORDER BY s.name`
	want := [][]any{{"matched", int64(1), int64(1)}, {"unmatched", nil, nil}}
	control, err := Exec(g, mustParse(t, plain))
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("unhinted multi-hop QPP rows=%#v err=%v, want %#v", control.Rows, err, want)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(g, mustParse(t, prefix+hinted))
		if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%smulti-hop QPP JOIN rows=%#v err=%v, want %#v", prefix, result.Rows, err, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (findPlanOperatorByType(plan, "NodeRightOuterHashJoin") == nil ||
			findPlanOperatorByType(plan, "Repeat(Trail)") == nil ||
			len(findPlanOperatorsByType(plan, "Expand(All)")) < 2) {
			t.Fatalf("%smulti-hop QPP plan omitted the hash join or repeated expansions: %#v", prefix, plan)
		}
	}
}

func TestOptionalJoinHintBuildsMultiHopHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:Scientist {name: "Ada"})-[:AUTHORED]->(:Paper {title: "Logic"})-[:ABOUT]->(:Topic {name: "Computing"}),
		(:Scientist {name: "Grace"})-[:AUTHORED]->(:Paper {title: "Compiler"}),
		(:Scientist {name: "Edsger"})`)); err != nil {
		t.Fatal(err)
	}
	unhinted := `MATCH (s:Scientist) OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) RETURN s.name, p.title, t.name ORDER BY s.name, p.title, t.name`
	hinted := `MATCH (s:Scientist) OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON s RETURN s.name, p.title, t.name ORDER BY s.name, p.title, t.name`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("two-hop USING JOIN rows = %#v, want ordinary OPTIONAL MATCH rows %#v", got.Rows, want.Rows)
	}
	wantRows := [][]any{{"Ada", "Logic", "Computing"}, {"Edsger", nil, nil}, {"Grace", nil, nil}}
	if !reflect.DeepEqual(got.Rows, wantRows) {
		t.Fatalf("two-hop optional rows = %#v, want %#v", got.Rows, wantRows)
	}

	explained, err := Exec(g, mustParse(t, `EXPLAIN `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	join := findPlanOperatorByType(explained.Plan, "NodeRightOuterHashJoin")
	if join == nil {
		t.Fatalf("EXPLAIN did not select the multi-hop hash join: %#v", explained.Plan)
	}
	var planExpansions int
	var countExpansions func(map[string]any)
	countExpansions = func(operator map[string]any) {
		if operator["operatorType"] == "Expand(All)" {
			planExpansions++
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				countExpansions(nested)
			}
		}
	}
	countExpansions(join)
	if planExpansions != 2 {
		t.Fatalf("EXPLAIN emitted %d fixed-path expansions, want 2: %#v", planExpansions, join)
	}

	// SLOTTED charges whole relationship chains (checked below), so only the
	// PIPELINED counters reconcile with the raw measurement.
	profiled, err := Exec(g, mustParse(t, `PROFILE CYPHER runtime=pipelined `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	profileJoin := findPlanOperatorByType(profiled.Profile, "NodeRightOuterHashJoin")
	if profileJoin == nil {
		t.Fatalf("PROFILE omitted multi-hop hash join: %#v", profiled.Profile)
	}
	var expansions []map[string]any
	var collectExpansions func(map[string]any)
	collectExpansions = func(operator map[string]any) {
		if operator["operatorType"] == "Expand(All)" {
			expansions = append(expansions, operator)
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				collectExpansions(nested)
			}
		}
	}
	collectExpansions(profileJoin)
	if len(expansions) != 2 {
		t.Fatalf("PROFILE emitted %d fixed-path expansions, want 2: %#v", len(expansions), profileJoin)
	}
	var expansionHits int64
	for _, expansion := range expansions {
		dbHits, ok := expansion["dbHits"].(int64)
		if !ok {
			t.Fatalf("multi-hop PROFILE expansion lacks measured dbHits: %#v", expansion)
		}
		expansionHits += dbHits
	}
	children, _ := profileJoin["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("PROFILE hash join children = %#v", children)
	}
	right, _ := children[0].(map[string]any)
	for right != nil && right["operatorType"] != "AllNodesScan" && right["operatorType"] != "NodeByLabelScan" {
		nested, _ := right["children"].([]any)
		if len(nested) != 1 {
			break
		}
		right, _ = nested[0].(map[string]any)
	}
	if right == nil {
		t.Fatalf("PROFILE hash join omitted its start-node scan: %#v", profileJoin)
	}
	scanHits, ok := right["dbHits"].(int64)
	scanRows, rowsOK := right["rows"].(int64)
	if !ok || !rowsOK || scanRows != 3 || scanHits != 3 {
		t.Fatalf("PROFILE scan did not use the 3-node start label population: rows=%d dbHits=%d operator=%#v", scanRows, scanHits, right)
	}
	if !ok || len(profiled.OperatorMeasurements) < 2 || scanHits+expansionHits != profiled.OperatorMeasurements[1].DBHits {
		var optionalHits int64 = -1
		if len(profiled.OperatorMeasurements) > 1 {
			optionalHits = profiled.OperatorMeasurements[1].DBHits
		}
		t.Fatalf("PROFILE branch dbHits do not reconcile: scan=%d expansions=%d optional=%d (scan=%#v expansions=%#v)", scanHits, expansionHits, optionalHits, right, expansions)
	}

	slotted, err := Exec(g, mustParse(t, `PROFILE CYPHER runtime=slotted `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	// Paper chains: 1+2 and 1+1. Scientist chains: 1+1, 1+1 and 1.
	about, authored := findPlanOperatorsByType(slotted.Profile, "Expand(All)")[0], findPlanOperatorsByType(slotted.Profile, "Expand(All)")[1]
	if about["dbHits"] != int64(5) || authored["dbHits"] != int64(5) {
		t.Fatalf("SLOTTED multi-hop chain reads = %v/%v, want 5/5", about["dbHits"], authored["dbHits"])
	}
}

func TestOptionalJoinHintSeedsFromSelectiveFirstRelationship(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:Scientist {name: "Ada"})-[:AUTHORED]->(:Paper {title: "Logic"})-[:ABOUT]->(:Topic {name: "Computing"}),
		(:Scientist {name: "Grace"})-[:AUTHORED]->(:Paper {title: "Compiler"})-[:ABOUT]->(:Topic {name: "Language"}),
		(:Scientist {name: "Grace"}), (:Scientist {name: "Edsger"}),
		(:Topic {name: "Unmatched"})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (t:Topic) OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t.name, s.name, p.title ORDER BY t.name`
	result, err := Exec(g, mustParse(t, `PROFILE `+query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Computing", "Ada", "Logic"}, {"Language", "Grace", "Compiler"}, {"Unmatched", nil, nil}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("selective first-edge optional hash join rows = %#v, want %#v", result.Rows, want)
	}
	if len(result.OperatorMeasurements) < 2 {
		t.Fatalf("PROFILE measurements = %#v, want the input and OPTIONAL MATCH", result.OperatorMeasurements)
	}
	hits := result.OperatorMeasurements[1].MatchPatternHits
	if len(hits) != 1 || hits[0].TypeScanRows != 2 || hits[0].MatchedRows != 2 {
		t.Fatalf("selective first-edge scan was not measured as the independent RHS: %#v", hits)
	}
	if findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan") == nil || findPlanOperatorByType(result.Profile, "Expand(All)") == nil {
		t.Fatalf("PROFILE plan omitted the measured first-edge relationship scan and suffix expansion: %#v", result.Profile)
	}
	cache := findPlanOperatorByType(result.Profile, "CacheProperties")
	if cache == nil || cache["args"].(map[string]any)["Details"] != "cache[t.name], cache[s.name], cache[p.title]" || cache["rows"] != int64(2) || cache["dbHits"] != int64(6) {
		t.Fatalf("PROFILE optional-branch property cache = %#v; want pattern-endpoint cache order, two rows, and one read per cached property", cache)
	}
	projections := findPlanOperatorsByType(result.Profile, "Projection")
	if len(projections) != 2 || projections[0]["dbHits"] != int64(0) || projections[1]["dbHits"] != int64(1) {
		t.Fatalf("PROFILE should separate the output projection from Neo4j's sort-key property hit for the unmatched row: %#v", projections)
	}
	scan := findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan")
	if scan == nil || scan["args"].(map[string]any)["Details"] != "(p)-[:ABOUT]->(t)" {
		t.Fatalf("selective optional hash join should seed from the final relationship: %#v", scan)
	}
	expansion := findPlanOperatorByType(result.Profile, "Expand(All)")
	if expansion == nil || expansion["args"].(map[string]any)["Details"] != "(p)<-[:AUTHORED]-(s)" {
		t.Fatalf("selective optional hash join should expand the prefix from its join node: %#v", expansion)
	}
	filters := findPlanOperatorsByType(result.Profile, "Filter")
	if len(filters) != 2 || filters[0]["rows"] != int64(2) || filters[0]["dbHits"] != int64(2) || filters[1]["rows"] != int64(2) || filters[1]["dbHits"] != int64(4) {
		t.Fatalf("optional hash-join endpoint label filters = %#v, want two source-label hits and four scan endpoint hits", filters)
	}
	if expansion["rows"] != int64(2) || expansion["dbHits"] != int64(6) || scan["rows"] != int64(2) || scan["dbHits"] != int64(3) {
		t.Fatalf("optional hash-join measured scan/expansion counters: scan=%#v expansion=%#v", scan, expansion)
	}
}

type alwaysCancelledPlannerHint struct{}

func (alwaysCancelledPlannerHint) IsCancelled() bool { return true }

func TestOptionalJoinHintPropagatesCancellationDuringPrefixExpansion(t *testing.T) {
	g := graph.New()
	scientist, err := g.AddNode([]string{"Scientist"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	paper, err := g.AddNode([]string{"Paper"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := g.AddNode([]string{"Topic"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("AUTHORED", scientist, paper, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("ABOUT", paper, topic, nil); err != nil {
		t.Fatal(err)
	}
	pattern := mustParseT(t, `OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t`).Clauses[0].(MatchClause).Patterns[0]
	ctx := &EvalCtx{params: Params{"__gql.cancel": &optionalInteriorCancelAfter{after: 1}}, matchPatternHits: &MatchPatternHits{}}
	_, handled, err := optionalHashJoinRowsFromSelectiveFirstRelationship(g, ctx, []row{{"t": g.Node(topic)}}, pattern, []string{"t"})
	if !handled || !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("cancelled optional hash-join expansion = handled %v, error %v; want query termination", handled, err)
	}
	if ctx.allowRelationshipTypeScan || ctx.optionalHashJoinPrefixLabelProfile || ctx.matchPatternRelationshipIndexes != nil {
		t.Fatalf("cancelled hash join leaked temporary matcher state: %#v", ctx)
	}
}

func TestOptionalJoinHintPropagatesCancellationDuringSeedScan(t *testing.T) {
	g := graph.New()
	scientist, err := g.AddNode([]string{"Scientist"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	paper, err := g.AddNode([]string{"Paper"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := g.AddNode([]string{"Topic"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("AUTHORED", scientist, paper, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("ABOUT", paper, topic, nil); err != nil {
		t.Fatal(err)
	}
	pattern := mustParseT(t, `OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t`).Clauses[0].(MatchClause).Patterns[0]
	ctx := &EvalCtx{
		params:                             Params{"__gql.cancel": alwaysCancelledPlannerHint{}},
		allowRelationshipTypeScan:          false,
		optionalHashJoinPrefixLabelProfile: false,
		matchPatternHits:                   &MatchPatternHits{},
	}
	ctx.matchPatternRelationshipIndexes = map[int]int{7: 9}
	previousIndexes := ctx.matchPatternRelationshipIndexes
	_, handled, err := optionalHashJoinRowsFromSelectiveFirstRelationship(g, ctx, []row{{"t": g.Node(topic)}}, pattern, []string{"t"})
	if !handled || !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("cancelled optional hash-join seed scan = handled %v, error %v; want query termination", handled, err)
	}
	if ctx.allowRelationshipTypeScan || ctx.optionalHashJoinPrefixLabelProfile || !reflect.DeepEqual(ctx.matchPatternRelationshipIndexes, previousIndexes) {
		t.Fatalf("cancelled seed scan leaked temporary matcher state: %#v", ctx)
	}
}

func TestOptionalHashJoinSelectiveRelationshipUsesWholeGraphForMultiLabelStart(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Scientist", "Human"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.AddNode([]string{"Other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	third, err := g.AddNode([]string{"Other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("AUTHORED", start, other, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("AUTHORED", other, third, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("ABOUT", start, other, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("ABOUT", other, third, nil); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `OPTIONAL MATCH (s:Scientist:Human)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t`)
	match, ok := query.Clauses[0].(MatchClause)
	if !ok || len(match.Patterns) != 1 {
		t.Fatalf("parsed optional join = %#v", query.Clauses)
	}
	if !optionalHashJoinSelectiveFirstRelationship(g, match.Patterns[0], []string{"t"}) {
		t.Fatal("multi-label start should compare relationship candidates with whole-graph node count")
	}
}

func TestOptionalHashJoinSelectiveRelationshipNullExtendsWhenSeedDoesNotMatch(t *testing.T) {
	g := graph.New()
	startID, err := g.AddNode([]string{"Scientist"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	endID, err := g.AddNode([]string{"Other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topicID, err := g.AddNode([]string{"Topic"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("AUTHORED", startID, endID, nil); err != nil {
		t.Fatal(err)
	}
	wrongTargetID, err := g.AddNode([]string{"Other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("ABOUT", endID, wrongTargetID, nil); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t`)
	match := query.Clauses[0].(MatchClause)
	inputs := []row{{"t": g.Node(topicID)}}
	if _, handled, err := optionalHashJoinRowsFromSelectiveFirstRelationship(g, nil, inputs, match.Patterns[0], []string{"t"}); handled || err != nil {
		t.Fatalf("nil execution context handled=%v err=%v; want unhandled without error", handled, err)
	}
	rows, handled, err := optionalHashJoinRowsFromSelectiveFirstRelationship(g, NewEvalCtx(g, nil), inputs, match.Patterns[0], []string{"t"})
	if err != nil || !handled || len(rows) != 1 || rows[0]["t"] != g.Node(topicID) || rows[0]["s"] != nil || rows[0]["p"] != nil {
		t.Fatalf("empty selective branch rows=%#v handled=%v err=%v; want preserved topic and null pattern variables", rows, handled, err)
	}
}

func TestOptionalJoinHintBuildsDecoratedMultiHopHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinDecoratedScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinDecoratedPaper {title: "Logic", score: 2})-[:JOIN_ABOUT {weight: 4}]->(:JoinDecoratedTopic {name: "Computing", kind: "x"}),
		(:JoinDecoratedScientist {name: "Grace"})-[:JOIN_AUTHORED]->(:JoinDecoratedPaper {title: "Compilers", score: 0})-[:JOIN_ABOUT {weight: 4}]->(:JoinDecoratedTopic {name: "Computing", kind: "x"}),
		(:JoinDecoratedScientist {name: "Edsger"})-[:JOIN_AUTHORED]->(:JoinDecoratedPaper {title: "Logic", score: 2})-[:JOIN_ABOUT {weight: 0}]->(:JoinDecoratedTopic {name: "Computing", kind: "x"}),
		(:JoinDecoratedScientist {name: "Barbara"})-[:JOIN_AUTHORED]->(:JoinDecoratedPaper {title: "Logic", score: 2})-[:JOIN_ABOUT {weight: 4}]->(:JoinDecoratedTopic {name: "Computing", kind: "other"}),
		(:JoinDecoratedScientist {name: "Donald"})`)); err != nil {
		t.Fatal(err)
	}
	decorated := `(s:JoinDecoratedScientist)-[:JOIN_AUTHORED]->(p:JoinDecoratedPaper {title: 'Logic'} WHERE p.score > 1)-[r:JOIN_ABOUT {weight: 4} WHERE r.weight > 0]->(t:JoinDecoratedTopic {name: 'Computing', kind: 'x'} WHERE t.kind = 'x')`
	unhinted := `MATCH (s:JoinDecoratedScientist) OPTIONAL MATCH ` + decorated + ` RETURN s.name, p.title, r.weight, t.name ORDER BY s.name`
	hinted := `MATCH (s:JoinDecoratedScientist) OPTIONAL MATCH ` + decorated + ` USING JOIN ON s RETURN s.name, p.title, r.weight, t.name ORDER BY s.name`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("decorated USING JOIN rows = %#v, want ordinary OPTIONAL rows %#v", got.Rows, want.Rows)
	}
	wantRows := [][]any{{"Ada", "Logic", int64(4), "Computing"}, {"Barbara", nil, nil, nil}, {"Donald", nil, nil, nil}, {"Edsger", nil, nil, nil}, {"Grace", nil, nil, nil}}
	if !reflect.DeepEqual(got.Rows, wantRows) {
		t.Fatalf("decorated optional rows = %#v, want %#v", got.Rows, wantRows)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE `+hinted))
	if err != nil {
		t.Fatal(err)
	}
	join := findPlanOperatorByType(profiled.Profile, "NodeRightOuterHashJoin")
	if join == nil {
		t.Fatalf("PROFILE omitted decorated hash join: %#v", profiled.Profile)
	}
	var details []string
	var collectDetails func(map[string]any)
	collectDetails = func(operator map[string]any) {
		if args, ok := operator["args"].(map[string]any); ok {
			if value, ok := args["Details"].(string); ok {
				details = append(details, value)
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				collectDetails(nested)
			}
		}
	}
	collectDetails(join)
	joinedDetails := strings.Join(details, " ")
	for _, fragment := range []string{"score", "weight", "kind", "WHERE"} {
		if !strings.Contains(joinedDetails, fragment) {
			t.Errorf("PROFILE omitted decorated pattern fragment %q: %s", fragment, joinedDetails)
		}
	}
}

func TestOptionalJoinHintFiltersDecoratedAnchorInsideHashJoinRHS(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinAnchorPredicate {id: 1, active: true, score: 8})-[:ANCHOR_MENTORS]->(:JoinAnchorPredicate {id: 2}),
		(:JoinAnchorPredicate {id: 3, active: true, score: 1})-[:ANCHOR_MENTORS]->(:JoinAnchorPredicate {id: 4}),
		(:JoinAnchorPredicate {id: 5, active: false, score: 8})-[:ANCHOR_MENTORS]->(:JoinAnchorPredicate {id: 6}),
		(:JoinAnchorPredicate {id: 7, active: true, score: 8})`)); err != nil {
		t.Fatal(err)
	}
	pattern := `(s:JoinAnchorPredicate {active: true} WHERE s.score > 3)-[:ANCHOR_MENTORS]->(e:JoinAnchorPredicate)`
	unhinted := `MATCH (s:JoinAnchorPredicate) OPTIONAL MATCH ` + pattern + ` RETURN s.id, e.id ORDER BY s.id`
	hinted := `MATCH (s:JoinAnchorPredicate) OPTIONAL MATCH ` + pattern + ` USING JOIN ON s RETURN s.id, e.id ORDER BY s.id`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil || !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("decorated-anchor OPTIONAL JOIN rows=%#v want=%#v err=%v", got.Rows, want.Rows, err)
	}
	wantRows := [][]any{{int64(1), int64(2)}, {int64(2), nil}, {int64(3), nil}, {int64(4), nil}, {int64(5), nil}, {int64(6), nil}, {int64(7), nil}}
	if !reflect.DeepEqual(got.Rows, wantRows) {
		t.Fatalf("decorated-anchor OPTIONAL JOIN rows=%#v want=%#v", got.Rows, wantRows)
	}
	for _, mode := range []string{"EXPLAIN", "PROFILE"} {
		result, err := Exec(g, mustParse(t, mode+" "+hinted))
		if err != nil {
			t.Fatalf("%s decorated-anchor OPTIONAL JOIN: %v", mode, err)
		}
		join := findPlanOperatorByType(result.Plan, "NodeRightOuterHashJoin")
		if mode == "PROFILE" {
			join = findPlanOperatorByType(result.Profile, "NodeRightOuterHashJoin")
		}
		if join == nil {
			t.Fatalf("%s omitted optional hash join: %#v", mode, result)
		}
		children, _ := join["children"].([]any)
		if len(children) != 2 {
			t.Fatalf("%s hash join children=%#v", mode, children)
		}
		right, _ := children[0].(map[string]any)
		filters := findPlanOperatorsByType(right, "Filter")
		if len(filters) == 0 {
			t.Fatalf("%s omitted anchor Filter inside the optional RHS: %#v", mode, right)
		}
		var details []string
		for _, filter := range filters {
			args, _ := filter["args"].(map[string]any)
			if text, _ := args["Details"].(string); text != "" {
				details = append(details, text)
			}
		}
		allFilterDetails := strings.Join(details, " AND ")
		if !strings.Contains(allFilterDetails, "s.active = true") || !strings.Contains(allFilterDetails, "s.score > 3") {
			t.Errorf("%s anchor Filters details=%q; want property-map and inline predicates", mode, allFilterDetails)
		}
		preservedInput, _ := children[1].(map[string]any)
		if findPlanOperatorByType(preservedInput, "Filter") != nil {
			t.Errorf("%s placed the OPTIONAL anchor filter on the preserved input branch", mode)
		}
	}
}

func TestOptionalJoinHintBuildsHashJoinFromBoundTerminalNode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinReverseScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinReversePaper)-[:JOIN_ABOUT]->(:JoinReverseTopic {name: "Computing"}),
		(:JoinReverseTopic {name: "Unmatched"})`)); err != nil {
		t.Fatal(err)
	}
	unhinted := `MATCH (t:JoinReverseTopic) OPTIONAL MATCH (s:JoinReverseScientist)-[:JOIN_AUTHORED]->(p:JoinReversePaper)-[:JOIN_ABOUT]->(t:JoinReverseTopic) RETURN t.name, s.name, p IS NULL ORDER BY t.name`
	hinted := `MATCH (t:JoinReverseTopic) OPTIONAL MATCH (s:JoinReverseScientist)-[:JOIN_AUTHORED]->(p:JoinReversePaper)-[:JOIN_ABOUT]->(t:JoinReverseTopic) USING JOIN ON t RETURN t.name, s.name, p IS NULL ORDER BY t.name`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil || !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("terminal-anchored OPTIONAL JOIN rows=%#v want=%#v err=%v", got.Rows, want.Rows, err)
	}
	wantRows := [][]any{{"Computing", "Ada", false}, {"Unmatched", nil, true}}
	if !reflect.DeepEqual(got.Rows, wantRows) {
		t.Fatalf("terminal-anchored OPTIONAL JOIN rows=%#v want=%#v", got.Rows, wantRows)
	}
	for _, mode := range []string{"EXPLAIN", "PROFILE"} {
		result, err := Exec(g, mustParse(t, mode+" "+hinted))
		if err != nil {
			t.Fatalf("%s terminal-anchored OPTIONAL JOIN: %v", mode, err)
		}
		plan := result.Plan
		if mode == "PROFILE" {
			plan = result.Profile
		}
		join := findPlanOperatorByType(plan, "NodeRightOuterHashJoin")
		if join == nil {
			t.Fatalf("%s omitted terminal-anchored hash join: %#v", mode, plan)
		}
		if findPlanOperatorByType(join, "DirectedRelationshipTypeScan") == nil {
			t.Fatalf("%s did not use the selective first-edge scan for the independent RHS: %#v", mode, join)
		}
	}
}

func TestOptionalJoinHintBuildsHashJoinFromBoundInteriorNode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinInteriorScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinInteriorPaper {title: "Logic"})-[:JOIN_ABOUT]->(:JoinInteriorTopic {name: "Computing"}),
		(:JoinInteriorScientist {name: "Grace"})-[:JOIN_AUTHORED]->(:JoinInteriorPaper {title: "Compiler"})-[:JOIN_ABOUT]->(:JoinInteriorTopic {name: "Language"}),
		(:JoinInteriorPaper {title: "Unmatched"})`)); err != nil {
		t.Fatal(err)
	}
	unhinted := `MATCH (p:JoinInteriorPaper) OPTIONAL MATCH (s:JoinInteriorScientist)-[:JOIN_AUTHORED]->(p:JoinInteriorPaper)-[:JOIN_ABOUT]->(t:JoinInteriorTopic) RETURN p.title, s.name, t.name ORDER BY p.title`
	hinted := `MATCH (p:JoinInteriorPaper) OPTIONAL MATCH (s:JoinInteriorScientist)-[:JOIN_AUTHORED]->(p:JoinInteriorPaper)-[:JOIN_ABOUT]->(t:JoinInteriorTopic) USING JOIN ON p RETURN p.title, s.name, t.name ORDER BY p.title`
	want, err := Exec(g, mustParse(t, unhinted))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil || !reflect.DeepEqual(got.Rows, want.Rows) {
		t.Fatalf("interior-anchored OPTIONAL JOIN rows=%#v want=%#v err=%v", got.Rows, want.Rows, err)
	}
	wantRows := [][]any{{"Compiler", "Grace", "Language"}, {"Logic", "Ada", "Computing"}, {"Unmatched", nil, nil}}
	if !reflect.DeepEqual(got.Rows, wantRows) {
		t.Fatalf("interior-anchored OPTIONAL JOIN rows=%#v want=%#v", got.Rows, wantRows)
	}
	for _, mode := range []string{"EXPLAIN", "PROFILE"} {
		result, err := Exec(g, mustParse(t, mode+" "+hinted))
		if err != nil {
			t.Fatalf("%s interior-anchored OPTIONAL JOIN: %v", mode, err)
		}
		plan := result.Plan
		if mode == "PROFILE" {
			plan = result.Profile
		}
		join := findPlanOperatorByType(plan, "NodeRightOuterHashJoin")
		if join == nil {
			t.Fatalf("%s omitted interior-anchored hash join: %#v", mode, plan)
		}
		branch := join["children"].([]any)[0].(map[string]any)
		if findPlanOperatorByType(branch, "DirectedRelationshipTypeScan") == nil ||
			strings.Count(fmt.Sprint(branch), "operatorType:Expand(All)") != 1 {
			t.Fatalf("%s did not plan a selective relationship scan plus one suffix expansion: %#v", mode, branch)
		}
	}
}

func TestFixedPathJoinHintExecutesHashJoinOnInteriorNode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:JoinStart {name: "Ada"})-[:AUTHORED]->(:JoinAnchor {name: "Graph Theory"})-[:TAGGED]->(:JoinEnd {name: "Algorithms"}),
		(:JoinStart {name: "Grace"})-[:AUTHORED]->(:JoinAnchor {name: "Compilers"})-[:TAGGED]->(:JoinEnd {name: "Parsing"}),
		(:JoinStart {name: "Edsger"})-[:AUTHORED]->(:JoinAnchor {name: "Shortest Paths"})`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(g, mustParse(t, `CREATE
		(:DeepJoinStart {name: "Ada"})-[:DEEP_FIRST]->(:DeepJoinAnchor {name: "logic"})-[:DEEP_SECOND]->(:DeepJoinMiddle {name: "proof"})-[:DEEP_THIRD]->(:DeepJoinEnd {name: "theorem"}),
		(:DeepJoinStart {name: "Grace"})-[:DEEP_FIRST]->(:DeepJoinAnchor {name: "compilers"})-[:DEEP_SECOND]->(:DeepJoinMiddle {name: "parsing"})-[:DEEP_THIRD]->(:DeepJoinEnd {name: "language"})`)); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (a:JoinStart)-[:AUTHORED]->(b:JoinAnchor)-[:TAGGED]->(c:JoinEnd) RETURN a.name, b.name, c.name ORDER BY a.name, b.name, c.name`
	hinted := `MATCH (a:JoinStart)-[:AUTHORED]->(b:JoinAnchor)-[:TAGGED]->(c:JoinEnd) USING JOIN ON b RETURN a.name, b.name, c.name ORDER BY a.name, b.name, c.name`
	want, err := Exec(g, mustParse(t, plain))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(g, mustParse(t, hinted))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, want.Rows) || !reflect.DeepEqual(got.Rows, [][]any{
		{"Ada", "Graph Theory", "Algorithms"}, {"Grace", "Compilers", "Parsing"},
	}) {
		t.Fatalf("fixed-path JOIN ON rows = %#v, want %#v", got.Rows, want.Rows)
	}
	explained, err := Exec(g, mustParse(t, "EXPLAIN "+hinted))
	if err != nil || !strings.Contains(fmt.Sprint(explained.Plan), "NodeHashJoin") || strings.Count(fmt.Sprint(explained.Plan), "Expand(All)") != 2 {
		t.Fatalf("fixed-path JOIN EXPLAIN = %#v, err=%v", explained.Plan, err)
	}
	profiled, err := Exec(g, mustParse(t, "PROFILE "+hinted))
	if err != nil || !reflect.DeepEqual(profiled.Rows, want.Rows) || !strings.Contains(fmt.Sprint(profiled.Profile), "NodeHashJoin") {
		t.Fatalf("fixed-path JOIN PROFILE = rows %#v, profile %#v, err=%v", profiled.Rows, profiled.Profile, err)
	}
	if strings.Count(fmt.Sprint(profiled.Profile), "NodeByLabelScan") < 2 || strings.Count(fmt.Sprint(profiled.Profile), "Expand(All)") != 2 {
		t.Fatalf("fixed-path JOIN PROFILE omitted a measured branch: %#v", profiled.Profile)
	}
	profileJoin := findPlanOperatorByType(profiled.Profile, "NodeHashJoin")
	if profileJoin == nil || profileJoin["rows"] != int64(2) || len(profiled.OperatorMeasurements) == 0 || profileJoin["dbHits"] != profiled.OperatorMeasurements[0].DBHits {
		t.Fatalf("fixed-path JOIN did not retain measured aggregate PROFILE counters: join=%#v measurements=%#v", profileJoin, profiled.OperatorMeasurements)
	}
	deepPlain := `MATCH (a:DeepJoinStart)-[:DEEP_FIRST]->(b:DeepJoinAnchor)-[:DEEP_SECOND]->(m:DeepJoinMiddle)-[:DEEP_THIRD]->(c:DeepJoinEnd) RETURN a.name, b.name, m.name, c.name ORDER BY a.name`
	deepHinted := strings.Replace(deepPlain, ` RETURN`, ` USING JOIN ON b RETURN`, 1)
	deepExpected, err := Exec(g, mustParse(t, deepPlain))
	if err != nil {
		t.Fatal(err)
	}
	deepResult, err := Exec(g, mustParse(t, deepHinted))
	if err != nil || !reflect.DeepEqual(deepResult.Rows, deepExpected.Rows) || len(deepResult.Rows) != 2 {
		t.Fatalf("three-hop fixed-path JOIN results = %#v, want %#v; err=%v", deepResult.Rows, deepExpected.Rows, err)
	}
	deepPlan, err := Exec(g, mustParse(t, "EXPLAIN "+deepHinted))
	if err != nil || findPlanOperatorByType(deepPlan.Plan, "NodeHashJoin") == nil || strings.Count(fmt.Sprint(deepPlan.Plan), "Expand(All)") != 3 {
		t.Fatalf("three-hop fixed-path JOIN plan = %#v, err=%v", deepPlan.Plan, err)
	}
	deepProfile, err := Exec(g, mustParse(t, "PROFILE "+deepHinted))
	if err != nil || !reflect.DeepEqual(deepProfile.Rows, deepExpected.Rows) || findPlanOperatorByType(deepProfile.Profile, "NodeHashJoin") == nil {
		t.Fatalf("three-hop fixed-path JOIN PROFILE = %#v, err=%v", deepProfile, err)
	}
	deepOtherAnchor := strings.Replace(deepHinted, "USING JOIN ON b", "USING JOIN ON m", 1)
	otherAnchor, err := Exec(g, mustParse(t, deepOtherAnchor))
	if err != nil || !reflect.DeepEqual(otherAnchor.Rows, deepExpected.Rows) {
		t.Fatalf("three-hop fixed-path JOIN at the other interior node = %#v, want %#v; err=%v", otherAnchor.Rows, deepExpected.Rows, err)
	}

	// A pre-bound variable makes this two-branch hash join ineligible; the
	// ordinary matcher remains responsible for correlated scope semantics.
	correlated := `WITH "Graph Theory" AS expected MATCH (a:JoinStart)-[:AUTHORED]->(b:JoinAnchor)-[:TAGGED]->(c:JoinEnd) USING JOIN ON b WHERE b.name = expected RETURN a.name, b.name, c.name`
	correlatedResult, err := Exec(g, mustParse(t, correlated))
	if err != nil || !reflect.DeepEqual(correlatedResult.Rows, [][]any{{"Ada", "Graph Theory", "Algorithms"}}) {
		t.Fatalf("correlated JOIN fallback rows = %#v, err=%v", correlatedResult.Rows, err)
	}
}

func TestPlannerFixedPathHashJoinHintEligibility(t *testing.T) {
	valid, err := Parse(`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON b RETURN a`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerFixedPathHashJoinHint(valid.Clauses[0].(MatchClause)); !ok || variable != "b" {
		t.Fatalf("fixed-path JOIN eligibility = %q, %v", variable, ok)
	}
	validLong, err := Parse(`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C)-[:T]->(d:D) USING JOIN ON c RETURN a`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerFixedPathHashJoinHint(validLong.Clauses[0].(MatchClause)); !ok || variable != "c" {
		t.Fatalf("three-hop fixed-path JOIN eligibility = %q, %v", variable, ok)
	}
	for _, source := range []string{
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON a RETURN a`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON c RETURN a`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON missing RETURN a`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C)-[:T]->(d:D) USING JOIN ON a RETURN a`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C)-[:T]->(d:D) USING JOIN ON d RETURN a`,
		`MATCH (a:A {id: 1})-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON b RETURN a`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) WHERE c.ok = true USING JOIN ON b RETURN a`,
		`OPTIONAL MATCH (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON b RETURN a`,
		`MATCH p = (a:A)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON b RETURN p`,
		`MATCH (a:A)-[:R]->(b:B)-[:S]->(b) USING JOIN ON b RETURN a`,
	} {
		query, parseErr := Parse(source)
		if parseErr != nil {
			continue
		}
		for _, clause := range query.Clauses {
			if match, ok := clause.(MatchClause); ok {
				if _, _, eligible := plannerFixedPathHashJoinHint(match); eligible {
					t.Errorf("unsupported fixed-path JOIN shape selected: %s", source)
				}
			}
		}
	}
}

func TestDescribeFixedPathHashJoinHintSupportsLabelIntersections(t *testing.T) {
	g := graph.New()
	valid, err := Parse(`MATCH (a:A:AlsoA)-[:R]->(b:B)-[:S]->(c:C) USING JOIN ON b RETURN a`)
	if err != nil {
		t.Fatal(err)
	}
	match := valid.Clauses[0].(MatchClause)
	plan := describeFixedPathHashJoinHint(g, nil, match, true)
	if plan == nil || plan["operatorType"] != "NodeHashJoin" {
		t.Fatalf("fixed-path join plan rejected a valid multi-label scan: %#v", plan)
	}
	if unsupported := describeFixedPathHashJoinHint(g, nil, MatchClause{}, true); unsupported != nil {
		t.Fatalf("fixed-path join planner accepted an unsupported shape: %#v", unsupported)
	}
	combinedHint, err := Parse(`MATCH (a:A)-[r:R]->(b:B)-[:S]->(c:C) USING SCAN r:R USING JOIN ON b RETURN a`)
	if err != nil {
		t.Fatal(err)
	}
	if supported := describeFixedPathHashJoinHint(g, nil, combinedHint.Clauses[0].(MatchClause), true); supported == nil || supported["operatorType"] != "NodeHashJoin" {
		t.Fatalf("fixed-path join planner did not retain the hash join with an additional relationship scan hint: %#v", supported)
	}
	if index := fixedPathHashJoinAnchorIndex(Pattern{}, ""); index != -1 {
		t.Fatalf("empty fixed-path join variable resolved to element %d", index)
	}
	malformed := MatchClause{
		Patterns:     []Pattern{{Elements: []PatternElem{NodeElem{Var: "a"}, NodeElem{Var: "notARelationship"}, NodeElem{Var: "b"}, RelElem{}, NodeElem{Var: "c"}}}},
		PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"b"}}},
	}
	if _, _, supported := plannerFixedPathHashJoinHint(malformed); supported {
		t.Fatal("fixed-path join eligibility accepted a non-alternating AST")
	}
}

func TestPlannerOptionalHashJoinHintSupportedShape(t *testing.T) {
	base, err := Parse(`OPTIONAL MATCH (s:Scientist)-[:RESEARCHED]->(sc:Science) USING JOIN ON s RETURN sc`)
	if err != nil {
		t.Fatal(err)
	}
	match := base.Clauses[0].(MatchClause)
	if _, variable, ok := plannerOptionalHashJoinHint(match); !ok || variable != "s" {
		t.Fatalf("eligible optional JOIN hint = %q, %v", variable, ok)
	}
	namedPath, err := Parse(`OPTIONAL MATCH p=(s:Scientist)-[:RESEARCHED]->(sc:Science) USING JOIN ON s RETURN p`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(namedPath.Clauses[0].(MatchClause)); !ok || variable != "s" {
		t.Fatalf("eligible named-path optional JOIN hint = %q, %v", variable, ok)
	}
	multiHop, err := Parse(`OPTIONAL MATCH (s:A)-[:R]->(m:B)-[:S]->(e:C) USING JOIN ON s RETURN e`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(multiHop.Clauses[0].(MatchClause)); !ok || variable != "s" {
		t.Fatalf("eligible fixed multi-hop optional JOIN hint = %q, %v", variable, ok)
	}
	decorated, err := Parse(`OPTIONAL MATCH (s:A)-[:R]->(m:B {score: 2} WHERE m.score > 1)-[r:S {weight: 4} WHERE r.weight > 0]->(e:C {kind: 'x'} WHERE e.kind = 'x') USING JOIN ON s RETURN e`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(decorated.Clauses[0].(MatchClause)); !ok || variable != "s" {
		t.Fatalf("eligible predicate/property-map optional JOIN hint = %q, %v", variable, ok)
	}
	decoratedAnchor, err := Parse(`OPTIONAL MATCH (s:A {active: true} WHERE s.score > 3)-[:R]->(e:B) USING JOIN ON s RETURN e`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(decoratedAnchor.Clauses[0].(MatchClause)); !ok || variable != "s" {
		t.Fatalf("eligible decorated-anchor optional JOIN hint = %q, %v", variable, ok)
	}
	terminal, err := Parse(`OPTIONAL MATCH (s:A)-[:R]->(m:B)-[:S]->(e:C) USING JOIN ON e RETURN s`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(terminal.Clauses[0].(MatchClause)); !ok || variable != "e" {
		t.Fatalf("eligible terminal-node optional JOIN hint = %q, %v", variable, ok)
	}
	interior, err := Parse(`OPTIONAL MATCH (s:A)-[:R]->(m:B)-[:S]->(e:C) USING JOIN ON m RETURN s`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(interior.Clauses[0].(MatchClause)); !ok || variable != "m" {
		t.Fatalf("eligible interior-node optional JOIN hint = %q, %v", variable, ok)
	}
	quantified, err := Parse(`OPTIONAL MATCH (s:A)-[r:R]->{1,3}(e:B) USING JOIN ON s RETURN e`)
	if err != nil {
		t.Fatal(err)
	}
	if _, variable, ok := plannerOptionalHashJoinHint(quantified.Clauses[0].(MatchClause)); !ok || variable != "s" {
		t.Fatalf("eligible bounded variable-length optional JOIN hint = %q, %v", variable, ok)
	}
	quantifiedPattern, joinVariables, supported := plannerOptionalHashJoinHints(quantified.Clauses[0].(MatchClause))
	if !supported {
		t.Fatal("bounded variable-length JOIN hint did not produce its pattern")
	}
	for _, joinVariable := range []string{"s", "e"} {
		scanNode, ok := plannerOptionalHashJoinVariableLengthScanNode(quantifiedPattern, []string{joinVariable})
		if !ok || scanNode.Var != "s" {
			t.Errorf("variable-length join key %q scan node = %#v, %v; want canonical start node s", joinVariable, scanNode, ok)
		}
	}
	if _, ok := plannerOptionalHashJoinVariableLengthScanNode(quantifiedPattern, joinVariables[:0]); ok {
		t.Fatal("variable-length scan selector accepted an empty join-key list")
	}
	for _, source := range []string{
		`OPTIONAL MATCH (s:A)-[r:R]->+(e:B) USING JOIN ON s RETURN e`,
		`OPTIONAL MATCH (s:A)-[r:R]->{1,}(e:B) USING JOIN ON s RETURN e`,
		`OPTIONAL MATCH (s:A)-[r:R*1..3]->(e:B) USING JOIN ON s RETURN e`,
		`OPTIONAL MATCH (s:A)-[r:R*]->(e:B) USING JOIN ON s RETURN e`,
		`OPTIONAL MATCH (s)-[r*]->(e) USING JOIN ON s RETURN e`,
	} {
		openBound, err := Parse(source)
		if err != nil {
			t.Fatalf("parse open-bound optional JOIN hint %q: %v", source, err)
		}
		if _, variable, ok := plannerOptionalHashJoinHint(openBound.Clauses[0].(MatchClause)); !ok || variable != "s" {
			t.Errorf("eligible open-bound optional JOIN hint %q = %q, %v", source, variable, ok)
		}
	}
	for _, source := range []string{
		`OPTIONAL MATCH (s)-[:R]->(m)-[:S]->(e) USING JOIN ON missing RETURN e`,
		`OPTIONAL MATCH (s)-[:R]->(sc) WHERE sc.name = "x" USING JOIN ON s RETURN sc`,
		`OPTIONAL MATCH (s)-[r:R]->(m)-[r:S]->(e) USING JOIN ON s RETURN e`,
		`MATCH (p:Parent) OPTIONAL MATCH (s:S)-[:R]->(m:M WHERE m.owner = p.name) USING JOIN ON s RETURN m`,
		`OPTIONAL MATCH (s:S)-[:R]->(m:M {owner: p.name}) USING JOIN ON s RETURN m`,
		`OPTIONAL MATCH (s:S)-[r:R {owner: p.name}]->(m:M) USING JOIN ON s RETURN m`,
		`OPTIONAL MATCH (s:S)-[:R]->(m:M WHERE rand() > 0) USING JOIN ON s RETURN m`,
		`MATCH (s)-[:R]->(sc) USING JOIN ON s RETURN sc`,
	} {
		query, parseErr := Parse(source)
		if parseErr != nil {
			continue // Invalid scope/order forms are already covered by parser tests.
		}
		for _, clause := range query.Clauses {
			if candidate, ok := clause.(MatchClause); ok {
				if _, _, eligible := plannerOptionalHashJoinHint(candidate); eligible {
					t.Errorf("unsupported shape unexpectedly selected hash join: %s", source)
				}
			}
		}
	}
}

func TestPlannerOptionalHashJoinQuantifiedPatternEligibility(t *testing.T) {
	parsed, err := Parse(`OPTIONAL MATCH (s:A) ((a)-[r:R]->(b:B)){1,2} USING JOIN ON s RETURN s`)
	if err != nil {
		t.Fatal(err)
	}
	base := parsed.Clauses[0].(MatchClause)
	clonePattern := func(pattern Pattern) Pattern { return pattern }
	clonePattern = func(pattern Pattern) Pattern {
		pattern.Elements = append([]PatternElem(nil), pattern.Elements...)
		if pattern.Prefix != nil {
			prefix := clonePattern(*pattern.Prefix)
			pattern.Prefix = &prefix
		}
		if pattern.Quantified != nil {
			quantified := *pattern.Quantified
			quantified.Pattern = clonePattern(quantified.Pattern)
			pattern.Quantified = &quantified
		}
		return pattern
	}
	clone := func() MatchClause {
		candidate := base
		candidate.Patterns = []Pattern{clonePattern(base.Patterns[0])}
		candidate.PlannerHints = append([]PlannerHint(nil), base.PlannerHints...)
		return candidate
	}
	if _, keys, ok := plannerOptionalHashJoinHints(base); !ok || !reflect.DeepEqual(keys, []string{"s"}) {
		t.Fatalf("eligible scalar-prefix QPP keys=%#v ok=%v", keys, ok)
	}
	multiHop, err := Parse(`OPTIONAL MATCH (s:S) ((a)-[:R]->(m)-[:T]->(b)){1,2} USING JOIN ON s RETURN s`)
	if err != nil {
		t.Fatal(err)
	}
	if _, keys, ok := plannerOptionalHashJoinHints(multiHop.Clauses[0].(MatchClause)); !ok || !reflect.DeepEqual(keys, []string{"s"}) {
		t.Fatalf("eligible multi-hop scalar-prefix QPP keys=%#v ok=%v", keys, ok)
	}
	selected, err := Parse(`CYPHER 25 OPTIONAL MATCH p = SHORTEST 1 (s:S) ((a)-[:R]->(b:B)){1,2} USING JOIN ON s RETURN p`)
	if err != nil {
		t.Fatalf("parse selected-path optional JOIN: %v", err)
	}
	if _, keys, ok := plannerOptionalHashJoinHints(selected.Clauses[0].(MatchClause)); !ok || !reflect.DeepEqual(keys, []string{"s"}) {
		t.Fatalf("eligible selected-path scalar-prefix QPP keys=%#v ok=%v", keys, ok)
	}
	mutations := []struct {
		name   string
		mutate func(*MatchClause)
	}{
		{"missing prefix", func(m *MatchClause) { m.Patterns[0].Prefix = nil }},
		{"outer elements", func(m *MatchClause) { m.Patterns[0].Elements = []PatternElem{NodeElem{Var: "x"}} }},
		{"repetition predicate", func(m *MatchClause) { m.Patterns[0].Quantified.Where = LitExpr{Val: true} }},
		{"negative minimum", func(m *MatchClause) { m.Patterns[0].Quantified.Min = -1 }},
		{"inverted bounds", func(m *MatchClause) { m.Patterns[0].Quantified.Max = 0 }},
		{"nested prefix", func(m *MatchClause) { m.Patterns[0].Prefix.Prefix = &Pattern{} }},
		{"prefix QPP", func(m *MatchClause) { m.Patterns[0].Prefix.Quantified = &QuantifiedPattern{} }},
		{"prefix predicate", func(m *MatchClause) { m.Patterns[0].Prefix.Where = LitExpr{Val: true} }},
		{"prefix path variable", func(m *MatchClause) { m.Patterns[0].Prefix.PathVar = "p" }},
		{"prefix path selector", func(m *MatchClause) { m.Patterns[0].Prefix.PathSelector = "SHORTEST" }},
		{"prefix selector count", func(m *MatchClause) { m.Patterns[0].Prefix.PathSelectorCount = 2 }},
		{"prefix selector expression", func(m *MatchClause) { m.Patterns[0].Prefix.PathSelectorCountExpr = LitExpr{Val: int64(2)} }},
		{"prefix subpath variable", func(m *MatchClause) { m.Patterns[0].Prefix.SubpathVar = "p" }},
		{"anchor wrong element", func(m *MatchClause) { m.Patterns[0].Prefix.Elements[0] = RelElem{} }},
		{"anchor missing variable", func(m *MatchClause) {
			n := m.Patterns[0].Prefix.Elements[0].(NodeElem)
			n.Var = ""
			m.Patterns[0].Prefix.Elements[0] = n
		}},
		{"anchor dynamic label", func(m *MatchClause) {
			n := m.Patterns[0].Prefix.Elements[0].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "A"}}
			m.Patterns[0].Prefix.Elements[0] = n
		}},
		{"anchor dynamic label expression", func(m *MatchClause) {
			n := m.Patterns[0].Prefix.Elements[0].(NodeElem)
			n.LabelExpr = &LabelExpr{Op: "dynamic", Dynamic: LitExpr{Val: "A"}}
			m.Patterns[0].Prefix.Elements[0] = n
		}},
		{"inner prefix", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Prefix = &Pattern{} }},
		{"nested QPP", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Quantified = &QuantifiedPattern{} }},
		{"inner predicate", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Where = LitExpr{Val: true} }},
		{"inner path mode", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.PathMode = "WALK" }},
		{"inner path selector", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.PathSelector = "SHORTEST" }},
		{"inner selector count", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.PathSelectorCount = 2 }},
		{"inner selector expression", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.PathSelectorCountExpr = LitExpr{Val: int64(2)} }},
		{"outer selector count without selector", func(m *MatchClause) { m.Patterns[0].PathSelectorCount = 1 }},
		{"correlated selector count", func(m *MatchClause) { m.Patterns[0].PathSelectorCountExpr = VarExpr{Name: "outerCount"} }},
		{"inner subpath variable", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.SubpathVar = "p" }},
		{"short body", func(m *MatchClause) {
			m.Patterns[0].Quantified.Pattern.Elements = m.Patterns[0].Quantified.Pattern.Elements[:1]
		}},
		{"invalid start", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Elements[0] = RelElem{} }},
		{"invalid relationship", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Elements[1] = NodeElem{} }},
		{"invalid end", func(m *MatchClause) { m.Patterns[0].Quantified.Pattern.Elements[2] = RelElem{} }},
		{"variable-length inner relationship", func(m *MatchClause) {
			r := m.Patterns[0].Quantified.Pattern.Elements[1].(RelElem)
			r.VarLength = true
			m.Patterns[0].Quantified.Pattern.Elements[1] = r
		}},
		{"dynamic relationship type", func(m *MatchClause) {
			r := m.Patterns[0].Quantified.Pattern.Elements[1].(RelElem)
			r.DynamicTypes = []Expr{LitExpr{Val: "R"}}
			m.Patterns[0].Quantified.Pattern.Elements[1] = r
		}},
		{"dynamic start label", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[0].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "A"}}
			m.Patterns[0].Quantified.Pattern.Elements[0] = n
		}},
		{"dynamic end label", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[2].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "B"}}
			m.Patterns[0].Quantified.Pattern.Elements[2] = n
		}},
		{"start collides with anchor", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[0].(NodeElem)
			n.Var = "s"
			m.Patterns[0].Quantified.Pattern.Elements[0] = n
		}},
		{"relationship collides with anchor", func(m *MatchClause) {
			r := m.Patterns[0].Quantified.Pattern.Elements[1].(RelElem)
			r.Var = "s"
			m.Patterns[0].Quantified.Pattern.Elements[1] = r
		}},
		{"end collides with anchor", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[2].(NodeElem)
			n.Var = "s"
			m.Patterns[0].Quantified.Pattern.Elements[2] = n
		}},
		{"node correlated property", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[0].(NodeElem)
			n.Props = map[string]Expr{"x": VarExpr{Name: "outer"}}
			m.Patterns[0].Quantified.Pattern.Elements[0] = n
		}},
		{"node correlated predicate", func(m *MatchClause) {
			n := m.Patterns[0].Quantified.Pattern.Elements[0].(NodeElem)
			n.Where = BinExpr{L: VarExpr{Name: "outer"}, Op: "=", R: LitExpr{Val: true}}
			m.Patterns[0].Quantified.Pattern.Elements[0] = n
		}},
		{"relationship correlated property", func(m *MatchClause) {
			r := m.Patterns[0].Quantified.Pattern.Elements[1].(RelElem)
			r.Props = map[string]Expr{"x": VarExpr{Name: "outer"}}
			m.Patterns[0].Quantified.Pattern.Elements[1] = r
		}},
		{"relationship correlated predicate", func(m *MatchClause) {
			r := m.Patterns[0].Quantified.Pattern.Elements[1].(RelElem)
			r.Where = BinExpr{L: VarExpr{Name: "outer"}, Op: "=", R: LitExpr{Val: true}}
			m.Patterns[0].Quantified.Pattern.Elements[1] = r
		}},
		{"wrong join key", func(m *MatchClause) { m.PlannerHints[0].JoinVars = []string{"missing"} }},
		{"wrong hint kind", func(m *MatchClause) { m.PlannerHints[0].Kind = "SCAN" }},
	}
	for _, test := range mutations {
		t.Run(test.name, func(t *testing.T) {
			candidate := clone()
			test.mutate(&candidate)
			if _, _, ok := plannerOptionalHashJoinHints(candidate); ok {
				t.Fatal("ineligible quantified path was selected for an optional hash join")
			}
		})
	}
}

func TestPlannerOptionalHashJoinHintSupportsCompositeNodeKeys(t *testing.T) {
	valid, err := Parse(`MATCH (a:A), (b:B) OPTIONAL MATCH (a:A)-[:R]->(x:X)-[:S]->(b:B) USING JOIN ON a, b RETURN x`)
	if err != nil {
		t.Fatal(err)
	}
	match := valid.Clauses[1].(MatchClause)
	_, variables, ok := plannerOptionalHashJoinHints(match)
	if !ok || !reflect.DeepEqual(variables, []string{"a", "b"}) {
		t.Fatalf("composite optional JOIN keys = %#v, ok=%v", variables, ok)
	}
	if _, _, ok := plannerOptionalHashJoinHint(match); ok {
		t.Fatal("single-key eligibility helper accepted a composite-key hint")
	}
	for _, source := range []string{
		`MATCH (a:A), (b:B) OPTIONAL MATCH (a:A)-[:R]->(x:X)-[:S]->(b:B) USING JOIN ON a, missing RETURN x`,
		`MATCH (a:A), (b:B) OPTIONAL MATCH (a:A)-[:R]->(x:X)-[:S]->(b:B) USING JOIN ON a, a RETURN x`,
		`MATCH (a:A), (b:B) OPTIONAL MATCH (a:A)-[r:R]->(x:X)-[:S]->(b:B) USING JOIN ON a, r RETURN x`,
	} {
		query, parseErr := Parse(source)
		if parseErr != nil {
			continue
		}
		matchClause := query.Clauses[1].(MatchClause)
		if _, _, supported := plannerOptionalHashJoinHints(matchClause); supported {
			t.Errorf("unsupported composite JOIN keys were eligible: %s", source)
		}
	}
}

func TestOptionalHashJoinPathModeSupportMatchesUniquenessRules(t *testing.T) {
	for _, test := range []struct {
		mode       string
		repeatable bool
		want       bool
	}{
		{mode: "", want: true},
		{mode: "ACYCLIC", want: true},
		{mode: "ACYCLIC", repeatable: true},
		{mode: "TRAIL", want: true},
		{mode: "TRAIL", repeatable: true},
		{mode: "WALK", want: true},
		{mode: "WALK", repeatable: true, want: true},
		{mode: "UNKNOWN"},
	} {
		if got := optionalHashJoinPathModeSupported(test.mode, test.repeatable); got != test.want {
			t.Errorf("path mode %q with repeatable=%t supported=%t, want %t", test.mode, test.repeatable, got, test.want)
		}
	}
}

func TestOptionalHashJoinCachesProjectedPropertiesOnQuantifiedBranch(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE
		(:QPPJoinPerson {name: "A"})-[:QPPJoinEdge]->(:QPPJoinPerson {name: "B"}),
		(:QPPJoinPerson {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `PROFILE MATCH (s:QPPJoinPerson)
		OPTIONAL MATCH (s:QPPJoinPerson)-[r:QPPJoinEdge]->{1,2}(e:QPPJoinPerson)
		USING JOIN ON s RETURN s.name, e.name, size(r) ORDER BY s.name, e.name`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 3 {
		t.Fatalf("optional quantified rows=%#v; want 3", result.Rows)
	}
	join := findPlanOperatorByType(result.Profile, "NodeRightOuterHashJoin")
	if join == nil {
		t.Fatalf("PROFILE omitted optional hash join: %#v", result.Profile)
	}
	children, _ := join["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("hash-join children=%#v; want two", children)
	}
	branch, _ := children[0].(map[string]any)
	if branch == nil || branch["operatorType"] != "CacheProperties" {
		t.Fatalf("quantified branch root=%#v; want CacheProperties", branch)
	}
	if rows, _ := branch["rows"].(int64); rows != 1 {
		t.Fatalf("CacheProperties rows=%d; want 1 matched path row", rows)
	}
	if hits, _ := branch["dbHits"].(int64); hits == 0 {
		t.Fatalf("CacheProperties dbHits=%d; want projected property reads", hits)
	}
	filter := findPlanOperatorByType(branch, "Filter")
	expansion := findPlanOperatorByType(branch, "VarLengthExpand(All)")
	scan := findPlanOperatorByType(branch, "NodeByLabelScan")
	if filter == nil || filter["rows"] != int64(1) || filter["dbHits"] != int64(1) {
		t.Fatalf("terminal-label Filter PROFILE = %#v; want one row and one label hit", filter)
	}
	if expansion == nil || expansion["rows"] != int64(1) || expansion["dbHits"] != int64(3) {
		t.Fatalf("VarLengthExpand PROFILE = %#v; want one cursor, relationship, and endpoint hit", expansion)
	}
	if scan == nil || scan["rows"] != int64(3) || scan["dbHits"] != int64(4) {
		t.Fatalf("hash-join branch NodeByLabelScan PROFILE = %#v; want three rows and token+row hits", scan)
	}
	if scan["estimatedRows"] != float64(10) || expansion["estimatedRows"] != filter["estimatedRows"] || branch["estimatedRows"] != filter["estimatedRows"] {
		t.Fatalf("QPP estimates scan=%v expansion=%v filter=%v cache=%v; want the shared path estimate and Neo4j small-label fallback", scan["estimatedRows"], expansion["estimatedRows"], filter["estimatedRows"], branch["estimatedRows"])
	}
	var propertyProjection map[string]any
	for _, candidate := range findPlanOperatorsByType(result.Profile, "Projection") {
		args, _ := candidate["args"].(map[string]any)
		details, _ := args["Details"].(string)
		if strings.Contains(details, "cache[s.name]") {
			propertyProjection = candidate
			break
		}
	}
	if propertyProjection == nil || propertyProjection["dbHits"] != int64(2) {
		t.Fatalf("cached property Projection PROFILE = %#v; want one hit per cached property", propertyProjection)
	}
}

func TestProfileOptionalHashJoinVariableLengthBranch(t *testing.T) {
	makeBranch := func(withFilter, withScan bool, expressions []string) map[string]any {
		var child map[string]any
		if withScan {
			child = map[string]any{"operatorType": "NodeByLabelScan", "children": []any{}}
		}
		child = map[string]any{"operatorType": "VarLengthExpand(All)", "children": []any{child}}
		if withFilter {
			child = map[string]any{
				"operatorType": "Filter", "__gqlProfileInlineExpressions": expressions,
				"children": []any{child},
			}
		}
		return map[string]any{"operatorType": "CacheProperties", "children": []any{child}}
	}
	hits := MatchPatternHits{
		MatchedRows: 6, Expand: 20, NodeRows: 4, NodeScan: 5,
		RelationshipExpansions: map[int]RelationshipExpansionMeasurement{1: {Rows: 6}},
	}
	inlineFilters := map[string]InlineFilterMeasurement{
		"e:Person": {InputRows: 6, Rows: 6, DBHits: 6},
	}
	valid := makeBranch(true, true, []string{"unmeasured predicate", "e:Person"})
	if !profileOptionalHashJoinVariableLengthBranch(valid, hits, inlineFilters, false) {
		t.Fatal("profile helper rejected a measured variable-length branch")
	}
	filter := findPlanOperatorByType(valid, "Filter")
	expansion := findPlanOperatorByType(valid, "VarLengthExpand(All)")
	scan := findPlanOperatorByType(valid, "NodeByLabelScan")
	if filter["rows"] != int64(6) || filter["dbHits"] != int64(6) ||
		expansion["rows"] != int64(6) || expansion["dbHits"] != int64(14) ||
		scan["rows"] != int64(4) || scan["dbHits"] != int64(5) {
		t.Fatalf("profiled branch = %#v", valid)
	}
	for _, test := range []struct {
		name    string
		root    map[string]any
		hits    MatchPatternHits
		filters map[string]InlineFilterMeasurement
	}{
		{name: "nil root", hits: hits},
		{name: "no variable expansion", root: map[string]any{"operatorType": "NodeByLabelScan"}, hits: hits},
		{name: "no relationship measurements", root: makeBranch(true, true, []string{"e:Person"})},
		{name: "no direct filter", root: makeBranch(false, true, nil), hits: hits},
		{name: "no scan", root: makeBranch(true, false, []string{"e:Person"}), hits: hits},
		{name: "no inline measurements", root: makeBranch(true, true, []string{"e:Person"}), hits: hits, filters: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			filters := test.filters
			if filters == nil && test.name != "no inline measurements" {
				filters = inlineFilters
			}
			if profileOptionalHashJoinVariableLengthBranch(test.root, test.hits, filters, false) {
				t.Fatal("profile helper accepted an incomplete branch")
			}
		})
	}
	tooFewHits := hits
	tooFewHits.Expand = 1
	if profileOptionalHashJoinVariableLengthBranch(makeBranch(true, true, []string{"e:Person"}), tooFewHits, inlineFilters, false) {
		t.Fatal("profile helper accepted filter work greater than measured expansion work")
	}
}

func TestOptionalHashJoinProjectionCacheReadMarker(t *testing.T) {
	if optionalHashJoinProjectionCacheRead(nil, nil) {
		t.Fatal("nil plan unexpectedly reported a projection cache read")
	}
	marked := map[string]any{
		"__gqlProfileOptionalHashJoinProjectionCacheRead": true,
		"__gqlProfileOptionalHashJoinCacheMatchIndex":     0,
	}
	measurements := []OperatorMeasurement{{Rows: 2, MatchPatternHits: []MatchPatternHits{{MatchedRows: 1}}}}
	if !optionalHashJoinProjectionCacheRead(marked, measurements) {
		t.Fatal("an unmatched preserved row did not require a projection-side property read")
	}
	nested := map[string]any{"children": []any{nil, map[string]any{"children": []any{marked}}}}
	if !optionalHashJoinProjectionCacheRead(nested, measurements) {
		t.Fatal("nested projection-cache marker was not found")
	}
	matchedOnly := []OperatorMeasurement{{Rows: 1, MatchPatternHits: []MatchPatternHits{{MatchedRows: 1}}}}
	if optionalHashJoinProjectionCacheRead(marked, matchedOnly) {
		t.Fatal("fully matched rows unexpectedly required a projection-side cache read")
	}
	if optionalHashJoinProjectionCacheRead(map[string]any{"children": []any{nil, map[string]any{}}}, measurements) {
		t.Fatal("unmarked plan unexpectedly reported a projection cache read")
	}
}

func TestPlannerOptionalHashJoinAnchorAndBoundRows(t *testing.T) {
	pattern := Pattern{Elements: []PatternElem{
		NodeElem{Var: "left", Labels: []string{"Left"}},
		RelElem{Types: []string{"R"}},
		NodeElem{Var: "right", Labels: []string{"Right"}},
	}}
	if anchor, ok := plannerOptionalHashJoinAnchor(pattern, "right"); !ok || anchor.Var != "right" {
		t.Fatalf("right optional-join anchor = %#v, %v", anchor, ok)
	}
	for _, variable := range []string{"", "missing"} {
		if _, ok := plannerOptionalHashJoinAnchor(pattern, variable); ok {
			t.Errorf("unknown optional-join anchor %q was found", variable)
		}
	}
	if got := fixedPatternNodeIndex(pattern, "right"); got != 2 {
		t.Fatalf("terminal pattern node index = %d, want 2", got)
	}
	if fixedPatternNodeIndex(pattern, "missing") != -1 || fixedPatternNodeIndex(pattern, "") != -1 {
		t.Fatal("missing fixed-pattern node variable returned a node index")
	}
	var node *graph.Node
	bound := &graph.Node{ID: 1}
	if rowsHaveBoundNode(nil, "right") || rowsHaveBoundNode([]row{{}}, "right") ||
		rowsHaveBoundNode([]row{{"right": nil}}, "right") || rowsHaveBoundNode([]row{{"right": int64(1)}}, "right") ||
		rowsHaveBoundNode([]row{{"right": node}}, "right") || !rowsHaveBoundNode([]row{{"right": bound}}, "right") {
		t.Fatal("bound-node row eligibility did not distinguish empty, nil, wrong-type, and valid bindings")
	}
	left := &graph.Node{ID: 3}
	other := &graph.Node{ID: 8}
	bindings := row{"left": left, "right": bound}
	key, ok := hashJoinNodeTuple(bindings, []string{"left", "right"})
	if !ok || key == "" || !rowsHaveBoundNodes([]row{bindings}, []string{"left", "right"}) {
		t.Fatalf("valid composite bound-node tuple = %q, %v", key, ok)
	}
	otherKey, ok := hashJoinNodeTuple(row{"left": other, "right": bound}, []string{"left", "right"})
	if !ok || otherKey == key {
		t.Fatalf("composite hash keys did not distinguish the first node identity: %q / %q", key, otherKey)
	}
	if _, ok := hashJoinNodeTuple(row{"left": left}, []string{"left", "right"}); ok ||
		rowsHaveBoundNodes(nil, []string{"left", "right"}) || rowsHaveBoundNodes([]row{bindings}, nil) ||
		rowsHaveBoundNodes([]row{row{"left": left}}, []string{"left", "right"}) {
		t.Fatal("incomplete composite node bindings were treated as hashable")
	}
}

func TestPlannerOptionalHashJoinHintEligibilityBranches(t *testing.T) {
	valid := MatchClause{
		Optional: true,
		Patterns: []Pattern{{Elements: []PatternElem{
			NodeElem{Var: "s", Labels: []string{"Scientist"}},
			RelElem{Types: []string{"RESEARCHED"}},
			NodeElem{Var: "sc", Labels: []string{"Science"}},
		}}},
		PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"s"}}},
	}
	if _, _, ok := plannerOptionalHashJoinHint(valid); !ok {
		t.Fatal("valid base JOIN shape was rejected")
	}
	mutations := []func(*MatchClause){
		func(m *MatchClause) { m.Optional = false },
		func(m *MatchClause) { m.Where = LitExpr{Val: true} },
		func(m *MatchClause) { m.Search = &SearchClause{} },
		func(m *MatchClause) { m.Patterns = append(m.Patterns, m.Patterns[0]) },
		func(m *MatchClause) { m.Patterns[0].PathSelector = "SHORTEST" },
		func(m *MatchClause) { m.Patterns[0].Prefix = &Pattern{} },
		func(m *MatchClause) { m.Patterns[0].Quantified = &QuantifiedPattern{} },
		func(m *MatchClause) { m.Patterns[0].Elements[0] = RelElem{} },
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[0].(NodeElem)
			n.Var = ""
			m.Patterns[0].Elements[0] = n
		},
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[0].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "X"}}
			m.Patterns[0].Elements[0] = n
		},
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[0].(NodeElem)
			n.LabelExpr = &LabelExpr{Op: "dynamic", Dynamic: LitExpr{Val: "X"}}
			m.Patterns[0].Elements[0] = n
		},
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[0].(NodeElem)
			n.LabelExpr = &LabelExpr{Op: "and", Left: &LabelExpr{Op: "name", Name: "X"}, Right: &LabelExpr{Op: "dynamic", Dynamic: LitExpr{Val: "Y"}}}
			m.Patterns[0].Elements[0] = n
		},
		func(m *MatchClause) { m.Patterns[0].Elements[1] = NodeElem{} },
		func(m *MatchClause) {
			r := m.Patterns[0].Elements[1].(RelElem)
			r.DynamicTypes = []Expr{LitExpr{Val: "R"}}
			m.Patterns[0].Elements[1] = r
		},
		func(m *MatchClause) {
			r := m.Patterns[0].Elements[1].(RelElem)
			r.Where = CallExpr{Name: "rand"}
			m.Patterns[0].Elements[1] = r
		},
		func(m *MatchClause) { m.Patterns[0].Elements[2] = RelElem{} },
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[2].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "X"}}
			m.Patterns[0].Elements[2] = n
		},
		func(m *MatchClause) {
			n := m.Patterns[0].Elements[2].(NodeElem)
			n.LabelExpr = &LabelExpr{Op: "dynamic", Dynamic: LitExpr{Val: "X"}}
			m.Patterns[0].Elements[2] = n
		},
		func(m *MatchClause) { m.PlannerHints[0].Kind = "INDEX" },
		func(m *MatchClause) { m.PlannerHints[0].JoinVars = nil },
		func(m *MatchClause) { m.PlannerHints[0].JoinVars = []string{"unknown"} },
		func(m *MatchClause) { m.PlannerHints = nil },
	}
	for index, mutate := range mutations {
		candidate := valid
		candidate.Patterns = append([]Pattern(nil), valid.Patterns...)
		candidate.Patterns[0].Elements = append([]PatternElem(nil), valid.Patterns[0].Elements...)
		candidate.PlannerHints = append([]PlannerHint(nil), valid.PlannerHints...)
		mutate(&candidate)
		if _, _, ok := plannerOptionalHashJoinHint(candidate); ok {
			t.Errorf("mutation %d unexpectedly remained eligible: %+v", index, candidate)
		}
	}
}

func TestPlannerHashJoinExpressionPurityAndBindings(t *testing.T) {
	for _, test := range []struct {
		name       string
		expression Expr
		allowed    map[string]bool
		want       bool
	}{
		{name: "nil inline predicate", expression: nil, want: true},
		{name: "constant property", expression: LitExpr{Val: int64(3)}, want: true},
		{name: "parameter property", expression: ParamExpr{Name: "wanted"}, want: true},
		{name: "self-bound scalar", expression: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, allowed: map[string]bool{"n": true}, want: true},
		{name: "deterministic self-bound call", expression: CallExpr{Name: "toUpper", Args: []Expr{PropExpr{Target: VarExpr{Name: "r"}, Key: "kind"}}}, allowed: map[string]bool{"r": true}, want: true},
		{name: "unrelated outer variable", expression: PropExpr{Target: VarExpr{Name: "outer"}, Key: "value"}, allowed: map[string]bool{"n": true}, want: false},
		{name: "volatile function", expression: CallExpr{Name: "rand"}, want: false},
		{name: "unknown function", expression: CallExpr{Name: "custom", Args: []Expr{LitExpr{Val: 1}}}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := plannerHashJoinExpressionIsIndependent(test.expression, test.allowed); got != test.want {
				t.Fatalf("plannerHashJoinExpressionIsIndependent() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestOptionalHashJoinRowsAndBindingMergeBranches(t *testing.T) {
	g := graph.New()
	nodeID, err := g.AddNode([]string{"JoinScan"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	node := g.Node(nodeID)
	pattern := Pattern{PathVar: "p", Elements: []PatternElem{NodeElem{Var: "s"}}}
	ctx := NewEvalCtx(g, nil)
	rows, err := optionalHashJoinRows(g, ctx, []row{{"s": node}}, pattern, "s")
	if err != nil || len(rows) != 1 || rows[0]["p"] == nil {
		t.Fatalf("direct hash-join path binding = %#v, err=%v", rows, err)
	}
	if _, err := optionalHashJoinRows(nil, ctx, nil, pattern, "s"); err == nil {
		t.Fatal("nil graph accepted by hash-join executor")
	}
	if _, err := optionalHashJoinRows(g, nil, nil, pattern, "s"); err == nil {
		t.Fatal("nil evaluation context accepted by hash-join executor")
	}
	if _, err := optionalHashJoinRows(g, ctx, nil, pattern, ""); err == nil {
		t.Fatal("empty join variable accepted by hash-join executor")
	}
	if got, err := optionalHashJoinRows(g, ctx, nil, pattern, "s"); err != nil || len(got) != 0 {
		t.Fatalf("empty left input produced rows %#v, err=%v", got, err)
	}
	measurement := MatchPatternHits{}
	ctx.matchPatternHits = &measurement
	errorPattern := Pattern{Elements: []PatternElem{NodeElem{Var: "s", DynamicLabels: []Expr{LitExpr{Val: nil}}}}}
	if _, err := optionalHashJoinRows(g, ctx, []row{{"s": node}}, errorPattern, "s"); err == nil {
		t.Fatal("invalid dynamic label did not report its matcher error")
	}
	ctx.matchPatternHits = nil
	ctx.matchErr = nil
	wrongNode := &graph.Node{ID: nodeID + 10}
	rows, err = optionalHashJoinRows(g, ctx, []row{{"s": wrongNode}}, pattern, "s")
	if err != nil || len(rows) != 1 || rows[0]["p"] != nil {
		t.Fatalf("unmatched join key was not null-extended: %#v, err=%v", rows, err)
	}
	g2 := graph.New()
	startID, _ := g2.AddNode([]string{"S"}, nil)
	endID, _ := g2.AddNode([]string{"E"}, nil)
	wrongEndID, _ := g2.AddNode([]string{"E"}, nil)
	if _, err := g2.AddRel("R", startID, endID, nil); err != nil {
		t.Fatal(err)
	}
	conflictingPattern := Pattern{Elements: []PatternElem{
		NodeElem{Var: "s"}, RelElem{Types: []string{"R"}}, NodeElem{Var: "e"},
	}}
	rows, err = optionalHashJoinRows(g2, NewEvalCtx(g2, nil), []row{{"s": g2.Node(startID), "e": g2.Node(wrongEndID)}}, conflictingPattern, "s")
	if err != nil || len(rows) != 1 || rows[0]["e"] != g2.Node(wrongEndID) {
		t.Fatalf("incompatible RHS binding was not null-extended: %#v, err=%v", rows, err)
	}

	state := map[uint64]struct{}{7: {}}
	merged, compatible := mergeHashJoinRows(row{"a": node, matchUsedRelationshipsBinding: state}, row{"a": node, "b": int64(1), matchUsedRelationshipsBinding: map[uint64]struct{}{8: {}}})
	if !compatible || merged["b"] != int64(1) || !reflect.DeepEqual(merged[matchUsedRelationshipsBinding], state) {
		t.Fatalf("compatible hash-join merge = %#v, %v", merged, compatible)
	}
	if _, compatible := mergeHashJoinRows(row{"a": int64(1)}, row{"a": int64(2)}); compatible {
		t.Fatal("incompatible scalar binding merged")
	}
	if !hashJoinValuesEqual(node, &graph.Node{ID: node.ID}) || hashJoinValuesEqual(node, wrongNode) || hashJoinValuesEqual(node, int64(1)) {
		t.Fatal("node identity compatibility was incorrect")
	}
	relationship := &graph.Relationship{ID: 4}
	if !hashJoinValuesEqual(relationship, &graph.Relationship{ID: 4}) || hashJoinValuesEqual(relationship, &graph.Relationship{ID: 5}) || !hashJoinValuesEqual([]int{1}, []int{1}) {
		t.Fatal("relationship or scalar compatibility was incorrect")
	}
}

func TestDescribeOptionalHashJoinHintBranches(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"JoinScan"}, nil)
	makeMatch := func(labels []string) MatchClause {
		return MatchClause{
			Optional: true,
			Patterns: []Pattern{{Elements: []PatternElem{
				NodeElem{Var: "s", Labels: labels}, RelElem{Types: []string{"R"}}, NodeElem{Var: "e"},
			}}},
			PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"s"}}},
		}
	}
	input := map[string]any{"operatorType": "Argument", "identifiers": []any{"s"}}
	if describeOptionalHashJoinHint(g, nil, makeMatch([]string{"JoinScan"}), nil, 1, false) != nil {
		t.Fatal("hash-join plan accepted no children")
	}
	if describeOptionalHashJoinHint(g, nil, makeMatch([]string{"JoinScan"}), []any{"not-a-plan"}, 1, false) != nil {
		t.Fatal("hash-join plan accepted a non-map input")
	}
	if describeOptionalHashJoinHint(g, nil, makeMatch([]string{"JoinScan"}), []any{map[string]any{"identifiers": []any{"other"}}}, 1, false) != nil {
		t.Fatal("hash-join plan accepted an unbound key")
	}
	withLabel := describeOptionalHashJoinHint(g, nil, makeMatch([]string{"JoinScan"}), []any{input}, 1, false)
	if withLabel == nil || withLabel["operatorType"] != "NodeRightOuterHashJoin" {
		t.Fatalf("label-scanned hash-join plan = %#v", withLabel)
	}
	children := withLabel["children"].([]any)
	branch := children[0].(map[string]any)
	if findPlanOperatorByType(branch, "DirectedRelationshipTypeScan") == nil {
		t.Fatalf("labeled RHS did not select the estimated-cheaper relationship type scan: %#v", branch)
	}
	withoutLabel := describeOptionalHashJoinHint(g, nil, makeMatch(nil), []any{input}, 1, false)
	if withoutLabel["children"].([]any)[0].(map[string]any)["children"].([]any)[0].(map[string]any)["operatorType"] != "AllNodesScan" {
		t.Fatalf("unlabeled RHS did not plan AllNodesScan: %#v", withoutLabel)
	}
	explainedOrder := describeOptionalHashJoinHint(g, Params{ExplainedQueryPlanParam: true}, makeMatch(nil), []any{input}, 1, false)
	if explainedOrder == nil {
		t.Fatal("EXPLAIN did not build the optional hash-join plan")
	}
	interior := MatchClause{Optional: true, Patterns: []Pattern{{Elements: []PatternElem{
		NodeElem{Var: "left", Labels: []string{"Left"}}, RelElem{Types: []string{"R"}},
		NodeElem{Var: "middle", Labels: []string{"Middle"}}, RelElem{Types: []string{"S"}},
		NodeElem{Var: "right", Labels: []string{"Right"}},
	}}}, PlannerHints: []PlannerHint{{Kind: "JOIN", JoinVars: []string{"middle"}}}}
	input = map[string]any{"operatorType": "Argument", "identifiers": []any{"middle"}}
	plan := describeOptionalHashJoinHint(g, nil, interior, []any{input}, 1, true)
	if plan == nil || plan["operatorType"] != "NodeRightOuterHashJoin" {
		t.Fatalf("interior hash-join plan = %#v", plan)
	}
	composite := makeMatch([]string{"JoinScan"})
	composite.Patterns[0].Elements[2] = NodeElem{Var: "other", Labels: []string{"JoinOther"}}
	composite.PlannerHints[0].JoinVars = []string{"s", "other"}
	if describeOptionalHashJoinHint(g, nil, composite, []any{input}, 1, false) != nil {
		t.Fatal("composite hash-join plan accepted an unbound second key")
	}
	compositeInput := map[string]any{"operatorType": "Argument", "identifiers": []any{"s", "other"}}
	compositePlan := describeOptionalHashJoinHint(g, nil, composite, []any{compositeInput}, 1, false)
	if compositePlan == nil || compositePlan["args"].(map[string]any)["Details"] != "s, other" {
		t.Fatalf("composite hash-join plan did not retain both keys: %#v", compositePlan)
	}
	joinBranch := plan["children"].([]any)[0].(map[string]any)
	if findPlanOperatorByType(joinBranch, "NodeByLabelScan") == nil ||
		strings.Count(fmt.Sprint(joinBranch), "operatorType:Expand(All)") != 2 || !strings.Contains(fmt.Sprint(joinBranch), "middle:Middle") {
		t.Fatalf("interior hash-join plan did not anchor at middle and expand both sides: %#v", joinBranch)
	}
}

func TestOptionalHashJoinMatchesCompositeNodeKeys(t *testing.T) {
	query := `CREATE (s:CompositeJoinStart {name: "matched"})-[:COMPOSITE_JOIN_R]->(m:CompositeJoinMiddle {name: "middle"})-[:COMPOSITE_JOIN_S]->(e:CompositeJoinEnd {name: "target"}),
		(:CompositeJoinStart {name: "unmatched"})`
	g := graph.New()
	if _, err := Exec(g, mustParse(t, query)); err != nil {
		t.Fatal(err)
	}
	cypher := `PROFILE MATCH (s:CompositeJoinStart), (e:CompositeJoinEnd)
		OPTIONAL MATCH (s:CompositeJoinStart)-[:COMPOSITE_JOIN_R]->(m:CompositeJoinMiddle)-[:COMPOSITE_JOIN_S]->(e:CompositeJoinEnd)
		USING JOIN ON s, e
		RETURN s.name, e.name, m.name ORDER BY s.name, e.name, m.name`
	result, err := Exec(g, mustParse(t, cypher))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 2 || result.Rows[0][0] != "matched" || result.Rows[1][0] != "unmatched" {
		t.Fatalf("composite-key optional join rows = %#v; want two ordered start rows", result.Rows)
	}
	if result.Rows[0][2] != "middle" || result.Rows[0][1] != "target" {
		t.Fatalf("composite-key join discarded its valid relationship match: %#v", result.Rows)
	}
	if result.Rows[1][2] != nil {
		t.Fatalf("composite-key join did not null-extend the unmatched row: %#v", result.Rows)
	}
	if findPlanOperatorByType(result.Profile, "NodeRightOuterHashJoin") == nil {
		t.Fatalf("composite-key PROFILE did not execute the hinted hash join: %#v", result.Profile)
	}
	if findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan") == nil {
		t.Fatalf("composite-key PROFILE did not seed its independent branch from the selective suffix relationship: %#v", result.Profile)
	}
	if projection := findPlanOperatorByType(result.Profile, "Projection"); projection == nil || projection["dbHits"] != int64(2) {
		t.Fatalf("composite-key projection PROFILE dbHits = %#v; want the two bound keys read only for the null-extended row", projection)
	}
}

func TestOptionalHashJoinPrefixExpansionDetails(t *testing.T) {
	cases := []struct {
		name         string
		relationship RelElem
		from, to     NodeElem
		want         string
	}{
		{"incoming traversal", RelElem{Dir: DirIncoming, Types: []string{"R"}}, NodeElem{Var: "m"}, NodeElem{Var: "s"}, "(m)<-[:R]-(s)"},
		{"outgoing traversal", RelElem{Dir: DirOutgoing, Types: []string{"R"}}, NodeElem{Var: "m"}, NodeElem{Var: "s"}, "(m)-[:R]->(s)"},
		{"escaped undirected identifiers", RelElem{Dir: DirEither, Types: []string{"REL-TYPE"}}, NodeElem{Var: "middle node"}, NodeElem{Var: "start"}, "(`middle node`)-[:`REL-TYPE`]-(start)"},
		{"untyped relationship", RelElem{Dir: DirIncoming}, NodeElem{Var: "m"}, NodeElem{Var: "s"}, "(m)<-[]-(s)"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := optionalHashJoinPrefixExpansionDetails(test.from, test.relationship, test.to); got != test.want {
				t.Fatalf("prefix expansion details = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOptionalHashJoinSelectiveFirstRelationshipPredicateBranches(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"SelectiveStart"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	middle, err := g.AddNode([]string{"SelectiveMiddle"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode([]string{"SelectiveEnd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"SelectiveStart"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("SELECTIVE_PREFIX", start, middle, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("SELECTIVE_SUFFIX", middle, end, nil); err != nil {
		t.Fatal(err)
	}
	base := Pattern{Elements: []PatternElem{
		NodeElem{Var: "s", Labels: []string{"SelectiveStart"}},
		RelElem{Types: []string{"SELECTIVE_PREFIX"}, Dir: DirOutgoing},
		NodeElem{Var: "m", Labels: []string{"SelectiveMiddle"}},
		RelElem{Types: []string{"SELECTIVE_SUFFIX"}, Dir: DirOutgoing},
		NodeElem{Var: "e", Labels: []string{"SelectiveEnd"}},
	}}
	if !optionalHashJoinSelectiveFirstRelationship(g, base, []string{"s", "e"}) ||
		!optionalHashJoinSelectiveFirstRelationship(g, base, []string{"e"}) {
		t.Fatal("eligible composite and legacy suffix keys were rejected")
	}
	clone := func() Pattern {
		candidate := base
		candidate.Elements = append([]PatternElem(nil), base.Elements...)
		return candidate
	}
	mutations := []struct {
		name string
		edit func(*Pattern)
	}{
		{"wrong pattern length", func(p *Pattern) { p.Elements = p.Elements[:3] }},
		{"start element type", func(p *Pattern) { p.Elements[0] = RelElem{} }},
		{"prefix relationship type", func(p *Pattern) { p.Elements[1] = NodeElem{} }},
		{"middle element type", func(p *Pattern) { p.Elements[2] = RelElem{} }},
		{"suffix relationship type", func(p *Pattern) { p.Elements[3] = NodeElem{} }},
		{"end element type", func(p *Pattern) { p.Elements[4] = RelElem{} }},
		{"unnamed start", func(p *Pattern) { n := p.Elements[0].(NodeElem); n.Var = ""; p.Elements[0] = n }},
		{"duplicate node names", func(p *Pattern) { n := p.Elements[4].(NodeElem); n.Var = "s"; p.Elements[4] = n }},
		{"start properties", func(p *Pattern) {
			n := p.Elements[0].(NodeElem)
			n.Props = map[string]Expr{"x": LitExpr{Val: 1}}
			p.Elements[0] = n
		}},
		{"middle predicate", func(p *Pattern) { n := p.Elements[2].(NodeElem); n.Where = LitExpr{Val: true}; p.Elements[2] = n }},
		{"end dynamic labels", func(p *Pattern) {
			n := p.Elements[4].(NodeElem)
			n.DynamicLabels = []Expr{LitExpr{Val: "SelectiveEnd"}}
			p.Elements[4] = n
		}},
		{"prefix relationship variable length", func(p *Pattern) { r := p.Elements[1].(RelElem); r.VarLength = true; p.Elements[1] = r }},
		{"suffix relationship properties", func(p *Pattern) {
			r := p.Elements[3].(RelElem)
			r.Props = map[string]Expr{"x": LitExpr{Val: 1}}
			p.Elements[3] = r
		}},
		{"undirected suffix", func(p *Pattern) { r := p.Elements[3].(RelElem); r.Dir = DirEither; p.Elements[3] = r }},
		{"same relationship types", func(p *Pattern) {
			r := p.Elements[3].(RelElem)
			r.Types = []string{"SELECTIVE_PREFIX"}
			p.Elements[3] = r
		}},
		{"unlabeled start", func(p *Pattern) { n := p.Elements[0].(NodeElem); n.Labels = nil; p.Elements[0] = n }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			candidate := clone()
			mutation.edit(&candidate)
			if optionalHashJoinSelectiveFirstRelationship(g, candidate, []string{"s", "e"}) {
				t.Fatal("ineligible shape was accepted")
			}
		})
	}
	for _, keys := range [][]string{nil, {""}, {"s", "s"}, {"s", "unknown"}, {"m", "e"}, {"s"}} {
		if optionalHashJoinSelectiveFirstRelationship(g, base, keys) {
			t.Errorf("ineligible composite keys %#v were accepted", keys)
		}
	}
	if optionalHashJoinSelectiveFirstRelationship(nil, base, []string{"s", "e"}) ||
		optionalHashJoinSelectiveFirstRelationship(g, Pattern{}, []string{"s", "e"}) {
		t.Fatal("missing graph or pattern was accepted")
	}
	tooManyEdges := graph.New()
	for i := 0; i < 3; i++ {
		a, _ := tooManyEdges.AddNode([]string{"SelectiveStart"}, nil)
		b, _ := tooManyEdges.AddNode(nil, nil)
		c, _ := tooManyEdges.AddNode([]string{"SelectiveEnd"}, nil)
		if _, err := tooManyEdges.AddRel("SELECTIVE_SUFFIX", b, c, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := tooManyEdges.AddRel("SELECTIVE_PREFIX", a, b, nil); err != nil {
			t.Fatal(err)
		}
	}
	extraMiddle, _ := tooManyEdges.AddNode(nil, nil)
	extraEnd, _ := tooManyEdges.AddNode([]string{"SelectiveEnd"}, nil)
	if _, err := tooManyEdges.AddRel("SELECTIVE_SUFFIX", extraMiddle, extraEnd, nil); err != nil {
		t.Fatal(err)
	}
	if optionalHashJoinSelectiveFirstRelationship(tooManyEdges, base, []string{"s", "e"}) {
		t.Fatal("relationship scan larger than the start-label scan was selected")
	}
}

func TestProfileOptionalHashJoinChainBranchRejectsInconsistentPlans(t *testing.T) {
	hits := MatchPatternHits{NodeRows: 3, NodeScan: 4, RelationshipExpansions: map[int]RelationshipExpansionMeasurement{
		1: {Rows: 2, DBHits: 5},
		3: {Rows: 1, DBHits: 2},
	}}
	makeRoot := func(firstIndex, secondIndex any, scan bool) map[string]any {
		var child map[string]any
		if scan {
			child = map[string]any{"operatorType": "AllNodesScan", "children": []any{}}
		} else {
			child = map[string]any{"operatorType": "Argument", "children": []any{}}
		}
		first := map[string]any{"operatorType": "Expand(All)", "__gqlProfileRelationshipIndex": firstIndex, "children": []any{child}}
		second := map[string]any{"operatorType": "Expand(All)", "__gqlProfileRelationshipIndex": secondIndex, "children": []any{first}}
		return map[string]any{"operatorType": "NodeRightOuterHashJoin", "children": []any{second, map[string]any{"operatorType": "Input"}}}
	}
	wrongRight := makeRoot(1, 3, true)
	wrongRight["children"] = []any{"not-a-plan", map[string]any{"operatorType": "Input"}}
	missingScan := makeRoot(1, 3, false)
	missingTag := map[string]any{"operatorType": "NodeRightOuterHashJoin", "children": []any{
		map[string]any{"operatorType": "AllNodesScan", "children": []any{}}, map[string]any{"operatorType": "Input"},
	}}
	tests := []struct {
		name string
		root map[string]any
		hits MatchPatternHits
	}{
		{"nil root", nil, hits},
		{"wrong root operator", map[string]any{"operatorType": "Argument"}, hits},
		{"one expansion", makeRoot(1, 3, true), MatchPatternHits{RelationshipExpansions: map[int]RelationshipExpansionMeasurement{1: {}}}},
		{"wrong child count", map[string]any{"operatorType": "NodeRightOuterHashJoin", "children": []any{}}, hits},
		{"wrong left child type", wrongRight, hits},
		{"missing expansion tag", missingTag, hits},
		{"duplicate expansion index", makeRoot(1, 1, true), hits},
		{"missing expansion measurement", makeRoot(1, 5, true), hits},
		{"missing scan", missingScan, hits},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if profileOptionalHashJoinChainBranch(test.root, test.hits, 7, true) {
				t.Fatal("inconsistent plan was accepted for PROFILE assignment")
			}
		})
	}
}

func TestRelationshipScanHintForcesSupportedSingleFileAccess(t *testing.T) {
	g := graph.New()
	starts := make([]uint64, 4)
	ends := make([]uint64, 4)
	for index := range starts {
		id, err := g.AddNode([]string{"ScanStart"}, graph.Properties{"key": int64(index)})
		if err != nil {
			t.Fatal(err)
		}
		starts[index] = id
		id, err = g.AddNode([]string{"ScanEnd"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ends[index] = id
	}
	for index := 0; index < 12; index++ {
		if _, err := g.AddRel("SCAN_REL", starts[index%len(starts)], ends[(index/len(starts))%len(ends)], graph.Properties{
			"selected": index%2 == 0, "weight": int64(index),
		}); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "scan_start_key", Label: "ScanStart", Property: "key", Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	hintedText := `PROFILE MATCH (a:ScanStart)-[r:SCAN_REL]->(b:ScanEnd) USING SCAN r:SCAN_REL WHERE a.key >= 1 RETURN a.key ORDER BY a.key`
	plainText := `MATCH (a:ScanStart)-[r:SCAN_REL]->(b:ScanEnd) WHERE a.key >= 1 RETURN a.key ORDER BY a.key`
	parsedHint, parseErr := Parse(hintedText)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	if len(plannerRelationshipScanHintVariables(parsedHint.Clauses[0].(MatchClause))) == 0 {
		t.Fatalf("relationship scan hint did not survive parsing: %#v", parsedHint.Clauses)
	}
	optimizedHint := OptimizeClausesWithPlanner(g, parsedHint.Clauses, "cost")
	if len(optimizedHint) == 0 || len(plannerRelationshipScanHintVariables(optimizedHint[0].(MatchClause))) == 0 {
		t.Fatalf("relationship scan hint did not survive clause optimization: %#v", optimizedHint)
	}
	hinted, err := Exec(g, mustParse(t, hintedText))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Exec(g, mustParse(t, plainText))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hinted.Rows, plain.Rows) || hinted.RowCount() != 9 {
		t.Fatalf("relationship scan hint rows = %#v, unhinted = %#v", hinted.Rows, plain.Rows)
	}
	relationshipScan := findPlanOperatorByType(hinted.Profile, "DirectedRelationshipTypeScan")
	if relationshipScan == nil || findPlanOperatorByType(hinted.Profile, "NodeIndexSeekByRange") != nil {
		t.Fatalf("USING SCAN on relationship did not force the type scan: %#v", hinted.Profile)
	}
	if relationshipScan["rows"] != int64(12) || relationshipScan["dbHits"].(int64) <= 0 {
		t.Fatalf("relationship type scan PROFILE counters are not measured: %#v", relationshipScan)
	}
	filteredHintText := `PROFILE MATCH (a:ScanStart)-[r:SCAN_REL {selected: true} WHERE r.weight >= 4]->(b:ScanEnd) USING SCAN r:SCAN_REL RETURN r.weight ORDER BY r.weight`
	filteredPlainText := `MATCH (a:ScanStart)-[r:SCAN_REL {selected: true} WHERE r.weight >= 4]->(b:ScanEnd) RETURN r.weight ORDER BY r.weight`
	filteredHint, err := Exec(g, mustParse(t, filteredHintText))
	if err != nil {
		t.Fatalf("relationship scan with relationship property map and inline predicate: %v", err)
	}
	filteredPlain, err := Exec(g, mustParse(t, filteredPlainText))
	wantFiltered := [][]any{{int64(4)}, {int64(6)}, {int64(8)}, {int64(10)}}
	if err != nil || !reflect.DeepEqual(filteredHint.Rows, wantFiltered) || !reflect.DeepEqual(filteredHint.Rows, filteredPlain.Rows) {
		t.Fatalf("filtered relationship scan hint rows=%#v plain=%#v err=%v, want %#v", filteredHint.Rows, filteredPlain.Rows, err, wantFiltered)
	}
	if findPlanOperatorByType(filteredHint.Profile, "DirectedRelationshipTypeScan") == nil || findPlanOperatorByType(filteredHint.Profile, "Filter") == nil {
		t.Fatalf("relationship type scan plan omitted the scan or relationship filters: %#v", filteredHint.Profile)
	}

	parsed, err := Parse(`MATCH (a:ScanStart)-[r:SCAN_REL]->(b:ScanEnd) USING SCAN r:SCAN_REL RETURN r`)
	if err != nil {
		t.Fatal(err)
	}
	match := parsed.Clauses[0].(MatchClause)
	if err := validatePlannerIndexHints(g, parsed); err != nil {
		t.Fatalf("supported relationship scan hint validation: %v", err)
	}
	if variables := plannerRelationshipScanHintVariables(match); !variables["r"] {
		t.Fatalf("relationship scan hint variables = %#v", variables)
	}
	for _, match := range []MatchClause{
		{Patterns: []Pattern{{Elements: []PatternElem{NodeElem{Var: "a"}, RelElem{Var: "r", Types: []string{"SCAN_REL"}, VarLength: true}, NodeElem{Var: "b"}}}}, PlannerHints: []PlannerHint{{Kind: "SCAN", Variable: "r", Token: "SCAN_REL"}}},
		{Patterns: []Pattern{{Elements: []PatternElem{NodeElem{Var: "a"}, RelElem{Var: "r", Types: []string{"SCAN_REL"}, Props: map[string]Expr{"x": VarExpr{Name: "a"}}}, NodeElem{Var: "b"}}}}, PlannerHints: []PlannerHint{{Kind: "SCAN", Variable: "r", Token: "SCAN_REL"}}},
	} {
		query := &Query{Clauses: []Clause{match}}
		if err := validatePlannerIndexHints(g, query); err == nil {
			t.Errorf("unsupported relationship scan hint was accepted: %+v", match)
		}
	}
}

func TestRelationshipScanHintEvaluatesCorrelatedFiltersPerInputRow(t *testing.T) {
	g := graph.New()
	var thresholdNodes []*graph.Node
	for _, values := range []graph.Properties{
		{"key": "low", "wanted": int64(2), "minimum": int64(1)},
		{"key": "high", "wanted": int64(4), "minimum": int64(3)},
	} {
		id, err := g.AddNode([]string{"ScanThreshold"}, values)
		if err != nil {
			t.Fatal(err)
		}
		thresholdNodes = append(thresholdNodes, g.Node(id))
	}
	for _, weight := range []int64{1, 2, 3, 4} {
		start, err := g.AddNode([]string{"ScanStart"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		end, err := g.AddNode([]string{"ScanEnd"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("SCAN_REL", start, end, graph.Properties{"weight": weight}); err != nil {
			t.Fatal(err)
		}
	}
	query := `PROFILE MATCH (p:ScanThreshold) WITH p MATCH (a:ScanStart)-[r:SCAN_REL {weight: p.wanted} WHERE r.weight >= p.minimum]->(b:ScanEnd) USING SCAN r:SCAN_REL RETURN p.key, r.weight ORDER BY p.key`
	result, err := Exec(g, mustParse(t, query))
	want := [][]any{{"high", int64(4)}, {"low", int64(2)}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("correlated relationship SCAN rows=%#v err=%v, want %#v", result.Rows, err, want)
	}
	if findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan") == nil || findPlanOperatorByType(result.Profile, "Filter")["rows"] != int64(2) {
		t.Fatalf("correlated relationship SCAN did not retain its scan/filter plan: %#v", result.Profile)
	}
	scan := findPlanOperatorByType(result.Profile, "DirectedRelationshipTypeScan")
	if scan["rows"] != int64(8) || scan["dbHits"] != int64(9) {
		t.Fatalf("correlated relationship SCAN PROFILE rows/dbHits = %v/%v, want 8/9", scan["rows"], scan["dbHits"])
	}
	parsed := mustParse(t, query)
	var pattern Pattern
	var relationship RelElem
	for _, clause := range parsed.Clauses {
		if match, ok := clause.(MatchClause); ok && len(plannerRelationshipScanHintVariables(match)) != 0 {
			pattern = match.Patterns[0]
			relationship = pattern.Elements[1].(RelElem)
			break
		}
	}
	correlatedPredicateOnly := relationship
	correlatedPredicateOnly.Props = nil
	if !plannerRelationshipScanExpressionsHaveOuterReferences(correlatedPredicateOnly, pattern) {
		t.Fatal("inline predicate's outer variable was not classified as correlated")
	}
	localPredicateOnly := relationship
	localPredicateOnly.Props = nil
	localPredicateOnly.Where = VarExpr{Name: "r"}
	if plannerRelationshipScanExpressionsHaveOuterReferences(localPredicateOnly, pattern) {
		t.Fatal("relationship-local predicate was classified as an outer reference")
	}
	ctx := NewEvalCtx(g, Params{})
	ctx.allowRelationshipTypeScan = true
	ctx.scanHintRelationshipVars = map[string]bool{"r": true}
	var measurements MatchPatternHits
	ctx.matchPatternHits = &measurements
	frames := []matchFrame{{r: row{"p": thresholdNodes[0]}}, {r: row{"p": thresholdNodes[1]}}}
	matched, eligible, err := matchSingleRelationshipTypeScan(g, ctx, frames, pattern)
	if err != nil || !eligible || len(matched) != 2 || measurements.TypeScanRows != 8 {
		t.Fatalf("correlated forced relationship scan returned %d frames, eligible=%t, hits=%+v, err=%v", len(matched), eligible, measurements, err)
	}
}

func TestPlannerRelationshipScanHintShapeGuards(t *testing.T) {
	valid := MatchClause{Patterns: []Pattern{{Elements: []PatternElem{
		NodeElem{Var: "a"}, RelElem{Var: "r", Types: []string{"R"}}, NodeElem{Var: "b"},
	}}}, PlannerHints: []PlannerHint{{Kind: "SCAN", Variable: "r", Token: "R"}}}
	hint := valid.PlannerHints[0]
	if !plannerRelationshipScanHintUsable(valid, hint) {
		t.Fatal("valid relationship scan shape was rejected")
	}
	if variables := plannerRelationshipScanHintVariables(valid); !variables["r"] {
		t.Fatalf("valid scan variable not collected: %#v", variables)
	}
	unrelatedHint := valid
	unrelatedHint.PlannerHints = []PlannerHint{{Kind: "INDEX", Variable: "r", Token: "R"}}
	if got := plannerRelationshipScanHintVariables(unrelatedHint); len(got) != 0 {
		t.Fatalf("non-SCAN planner hint produced relationship scan variables: %#v", got)
	}
	mixedHints := valid
	mixedHints.PlannerHints = append([]PlannerHint{{Kind: "INDEX", Variable: "r", Token: "R"}}, valid.PlannerHints...)
	if got := plannerScanHintVariables(mixedHints); !got["r"] {
		t.Fatalf("mixed planner hints lost SCAN variable: %#v", got)
	}
	invalid := []MatchClause{
		{Optional: true, Patterns: valid.Patterns, PlannerHints: valid.PlannerHints},
		{Patterns: append(append([]Pattern(nil), valid.Patterns...), valid.Patterns[0]), PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{PathVar: "p", Elements: valid.Patterns[0].Elements}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{PathSelector: "SHORTEST", Elements: valid.Patterns[0].Elements}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Prefix: &Pattern{}, Elements: valid.Patterns[0].Elements}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Quantified: &QuantifiedPattern{}, Elements: valid.Patterns[0].Elements}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: valid.Patterns[0].Elements[:2]}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{RelElem{}, valid.Patterns[0].Elements[1], valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], NodeElem{}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "other", Types: []string{"R"}}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "r", Types: []string{"OTHER"}}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "r", Types: []string{"R"}, VarLength: true}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "r", Types: []string{"R"}, Props: map[string]Expr{"x": VarExpr{Name: "a"}}}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "r", Types: []string{"R"}, Where: VarExpr{Name: "a"}}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], RelElem{Var: "r", Types: []string{"R"}, Where: CallExpr{Name: "rand"}}, valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{valid.Patterns[0].Elements[0], valid.Patterns[0].Elements[1], NodeElem{Var: "a"}}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{NodeElem{Var: "a", DynamicLabels: []Expr{LitExpr{Val: "X"}}}, valid.Patterns[0].Elements[1], valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
		{Patterns: []Pattern{{Elements: []PatternElem{NodeElem{Var: "a", LabelExpr: &LabelExpr{Op: "name", Name: "X"}}, valid.Patterns[0].Elements[1], valid.Patterns[0].Elements[2]}}}, PlannerHints: valid.PlannerHints},
	}
	for index, match := range invalid {
		if plannerRelationshipScanHintUsable(match, hint) {
			t.Errorf("invalid relationship scan shape %d was accepted: %+v", index, match)
		}
		if got := plannerRelationshipScanHintVariables(match); len(got) != 0 {
			t.Errorf("invalid shape %d produced scan variables: %#v", index, got)
		}
	}
	nodeHint := MatchClause{PlannerHints: []PlannerHint{{Kind: "SCAN", Variable: "n", Token: "N"}}}
	if got := plannerScanHintVariables(nodeHint); !got["n"] {
		t.Fatalf("node scan hint variable = %#v", got)
	}
}

func TestRelationshipScanPropertyAndInlinePredicateEvaluationErrorsRejectCandidate(t *testing.T) {
	divisionByZero := BinExpr{Op: "/", L: LitExpr{Val: int64(1)}, R: LitExpr{Val: int64(0)}}
	relationship := &graph.Relationship{ID: 1, Type: "R", Props: graph.Properties{"value": int64(1)}}

	t.Run("property map expression", func(t *testing.T) {
		ctx := NewEvalCtx(graph.New(), Params{})
		pattern := RelElem{Var: "r", Props: map[string]Expr{"value": divisionByZero}}
		if relMatchesProperties(relationship, pattern, row{}, ctx) {
			t.Fatal("relationship with an invalid property-map expression matched")
		}
	})

	t.Run("inline predicate expression", func(t *testing.T) {
		ctx := NewEvalCtx(graph.New(), Params{})
		pattern := RelElem{Var: "r", Where: BinExpr{Op: ">", L: divisionByZero, R: LitExpr{Val: int64(0)}}}
		if relMatchesProperties(relationship, pattern, row{}, ctx) {
			t.Fatal("relationship with an invalid inline predicate matched")
		}
		if ctx.matchErr == nil {
			t.Fatal("inline predicate evaluation error was not recorded")
		}
	})
}

func TestPlannerSchemaIndexAllowedRespectsScanHint(t *testing.T) {
	if plannerSchemaIndexAllowed(nil, "n") {
		t.Fatal("nil execution context allowed a schema-index probe")
	}
	if !plannerSchemaIndexAllowed(&EvalCtx{}, "n") {
		t.Fatal("unhinted binding unexpectedly disabled schema-index probes")
	}
	if plannerSchemaIndexAllowed(&EvalCtx{scanHintVariables: map[string]bool{"n": true}}, "n") {
		t.Fatal("USING SCAN binding allowed a schema-index probe")
	}
	if !plannerSchemaIndexAllowed(&EvalCtx{scanHintVariables: map[string]bool{"n": true}}, "m") {
		t.Fatal("scan hint disabled probes for an unrelated binding")
	}
}

func TestOptionalJoinWithLabelIntersectionMatchesRightOuterHashPlan(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (a:ProfileJoinIntersectionA:ProfileJoinIntersectionBoth {name: 'both'}), (:ProfileJoinIntersectionA {name: 'a-only'}), (:ProfileJoinIntersectionA {name: 'a-only-2'}), (:ProfileJoinIntersectionB {name: 'b-only'}) CREATE (a)-[:PROFILE_JOIN_INTERSECTION_R]->(:ProfileJoinIntersectionTarget {name: 'matched'})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `PROFILE MATCH (a:ProfileJoinIntersectionA&ProfileJoinIntersectionBoth) OPTIONAL MATCH (a)-[:PROFILE_JOIN_INTERSECTION_R]->(b:ProfileJoinIntersectionTarget) USING JOIN ON a RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{"both", "matched"}}) {
		t.Fatalf("label-intersection OPTIONAL rows = %#v", result.Rows)
	}
	join := findPlanOperatorByType(result.Profile, "NodeRightOuterHashJoin")
	if join == nil {
		t.Fatalf("label-intersection OPTIONAL plan should build from the smaller optional branch: %#v", result.Profile)
	}
	children, _ := join["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("label-intersection hash-join children = %#v", children)
	}
	branch, _ := children[0].(map[string]any)
	input, _ := children[1].(map[string]any)
	if findPlanOperatorByType(input, "NodeByLabelScan") == nil || findPlanOperatorByType(input, "Filter") == nil || findPlanOperatorByType(branch, "DirectedRelationshipTypeScan") == nil {
		t.Fatalf("label-intersection hash-join branches = %#v", children)
	}
	scan := findPlanOperatorByType(input, "NodeByLabelScan")
	if scan["rows"] != int64(3) || scan["dbHits"] != int64(4) {
		t.Fatalf("selective label scan counters = %#v, want rows 3/dbHits 4", scan)
	}
	projection := findPlanOperatorByType(result.Profile, "Projection")
	if projection == nil || projection["rows"] != int64(1) || projection["dbHits"] != int64(0) {
		t.Fatalf("label-intersection output projection = %#v, want rows 1 and cached properties", projection)
	}
}

func TestOptionalHashJoinQPPDistinctEndpointProfileDiagnostics(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParseT(t, `CREATE
		(s1:ProfileQPPSource {name: 'source-a'})-[:PROFILE_QPP]->(t1:ProfileQPPTarget {name: 'target-a'})-[:PROFILE_QPP]->(t2:ProfileQPPTarget {name: 'target-b'}),
		(s2:ProfileQPPSource {name: 'source-b'})-[:PROFILE_QPP]->(t2)-[:PROFILE_QPP]->(t3:ProfileQPPTarget {name: 'target-c'})`)); err != nil {
		t.Fatal(err)
	}
	profiled, err := Exec(g, mustParseT(t, `PROFILE MATCH (e:ProfileQPPTarget)
		OPTIONAL MATCH (s:ProfileQPPSource)-[r:PROFILE_QPP]->{1,2}(e:ProfileQPPTarget)
		USING JOIN ON e RETURN e.name, s.name, size(r) ORDER BY e.name, s.name`))
	if err != nil {
		t.Fatal(err)
	}
	if len(profiled.OperatorMeasurements) < 2 {
		t.Fatalf("operator measurements = %#v", profiled.OperatorMeasurements)
	}
	if got, want := profiled.Rows, [][]any{{"target-a", "source-a", int64(1)}, {"target-b", "source-a", int64(2)}, {"target-b", "source-b", int64(1)}, {"target-c", "source-b", int64(2)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("optional QPP rows = %#v, want %#v", got, want)
	}
	measurement := profiled.OperatorMeasurements[1]
	if measurement.Rows != 4 || measurement.DBHits != 19 || len(measurement.MatchPatternHits) != 1 {
		t.Fatalf("optional QPP branch measurement = %#v, want four rows, 19 DB hits, and one pattern", measurement)
	}
	hits := measurement.MatchPatternHits[0]
	if hits.NodeScan != 3 || hits.NodeRows != 2 || hits.MatchedRows != 4 || hits.OptionalJoinMatchedRows != 4 || hits.VariableLengthAdjacencyOpens != 4 {
		t.Fatalf("optional QPP scan/join measurements = %#v", hits)
	}
	if got, ok := measurement.InlineFilters["e:ProfileQPPTarget"]; !ok || got.InputRows != 4 || got.Rows != 4 || got.DBHits != 4 {
		t.Fatalf("optional QPP endpoint-label filter = %#v, present=%v", got, ok)
	}
	expansion, ok := hits.RelationshipExpansions[1]
	if !ok || expansion.Rows != 4 || expansion.DBHits != 16 || expansion.InputRows != 2 || expansion.EndpointLabelHits != 4 {
		t.Fatalf("optional QPP expansion = %#v, present=%v", expansion, ok)
	}
}
