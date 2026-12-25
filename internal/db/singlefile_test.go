package db

import (
	"compress/gzip"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSingleFilePropertyListsMatchNeo4jStorageRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "property-lists.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:NumericList {values: [1, 2.5]})`); err != nil {
		t.Fatalf("store promotable mixed-numeric list: %v", err)
	}
	if _, err := d.Query(`CREATE ()-[:NumericListRel {values: [1, 2.5]}]->()`); err != nil {
		t.Fatalf("store promotable relationship list: %v", err)
	}
	rows, err := d.Query(`MATCH (n:NumericList) RETURN n.values`)
	want := [][]any{{[]any{float64(1), float64(2.5)}}}
	if err != nil || !reflect.DeepEqual(rows.Rows, want) {
		t.Fatalf("mixed-numeric list readback = %#v, want %#v; err=%v", rows.Rows, want, err)
	}
	for _, query := range []string{
		`CREATE (:InvalidList {values: [1, "two"]})`,
		`CREATE (:InvalidList {values: [1, null]})`,
		`CREATE (:InvalidList {values: [[1, 2]]})`,
		`CREATE ()-[:InvalidListRel {values: [1, "two"]}]->()`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("Neo4j-incompatible property list was accepted: %s", query)
		}
	}
	count, err := d.Query(`MATCH (n:InvalidList) RETURN count(n)`)
	if err != nil || !reflect.DeepEqual(count.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("rejected list writes left graph data behind: %#v, err=%v", count.Rows, err)
	}
	relCount, err := d.Query(`MATCH ()-[r:InvalidListRel]->() RETURN count(r)`)
	if err != nil || !reflect.DeepEqual(relCount.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("rejected relationship list write left graph data behind: %#v, err=%v", relCount.Rows, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err = d.Query(`MATCH (n:NumericList) RETURN n.values`)
	if err != nil || !reflect.DeepEqual(rows.Rows, want) {
		t.Fatalf("mixed-numeric list after reopen = %#v, want %#v; err=%v", rows.Rows, want, err)
	}
	relRows, err := d.Query(`MATCH ()-[r:NumericListRel]->() RETURN r.values`)
	if err != nil || !reflect.DeepEqual(relRows.Rows, want) {
		t.Fatalf("relationship list after reopen = %#v, want %#v; err=%v", relRows.Rows, want, err)
	}
}

func TestSingleFileTransactionTypePredicateAcceptsTypedGoListParameters(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "typed-list-predicate.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	tx := database.OpenTxn(ReadCommitted)
	for _, test := range []struct {
		name     string
		value    any
		typeName string
	}{
		{name: "integer slice", value: []int64{1, 2}, typeName: "LIST<INTEGER NOT NULL>"},
		{name: "text slice", value: []string{"one", "two"}, typeName: "LIST<STRING NOT NULL>"},
	} {
		result, err := tx.Query(`CYPHER 25 RETURN $value IS :: `+test.typeName, cypher.Params{"value": test.value})
		if err != nil {
			t.Fatalf("%s predicate: %v", test.name, err)
		}
		if got := result.Rows[0][0]; got != true {
			t.Errorf("%s type predicate = %#v, want true", test.name, got)
		}
	}
}

func TestSingleFileShowEntityExistenceIncludesPropertyConstraintsAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "show-existence.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE CONSTRAINT single_node_exists FOR (n:SingleNodeExists) REQUIRE n.value IS NOT NULL`,
		`CREATE CONSTRAINT single_rel_exists FOR ()-[r:SINGLE_REL_EXISTS]-() REQUIRE r.value IS NOT NULL`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("setup %q: %v", query, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	for _, test := range []struct {
		query string
		want  string
	}{
		{`SHOW NODE EXISTENCE CONSTRAINTS YIELD name WHERE name = 'single_node_exists' RETURN name`, "single_node_exists"},
		{`SHOW RELATIONSHIP EXISTENCE CONSTRAINTS YIELD name WHERE name = 'single_rel_exists' RETURN name`, "single_rel_exists"},
		{`SHOW REL EXISTENCE CONSTRAINTS YIELD name WHERE name = 'single_rel_exists' RETURN name`, "single_rel_exists"},
	} {
		result, err := database.Query(test.query)
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{test.want}}) {
			t.Errorf("%s = %#v, want [[%q]]; err=%v", test.query, result.Rows, test.want, err)
		}
	}
}

func TestSingleFileRowBoundDynamicLabelEstimateSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "row-bound-dynamic-label.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Rare {name:"rare-1"}), (:Rare {name:"rare-2"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`UNWIND range(1, 98) AS i CREATE (:Noise {name:"noise"})`); err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [{label:"Rare"}, {label:"Missing"}] AS selector MATCH (n:$(selector.label)) RETURN n.name ORDER BY n.name`
	check := func() {
		t.Helper()
		want := [][]any{{"rare-1"}, {"rare-2"}}
		find := func(root any) (float64, int64, bool) {
			var estimate float64
			var rows int64
			found := false
			var visit func(any)
			visit = func(value any) {
				node, ok := value.(map[string]any)
				if !ok {
					return
				}
				if node["operatorType"] == "DynamicLabelNodeLookup" {
					estimate, _ = node["estimatedRows"].(float64)
					rows, _ = node["rows"].(int64)
					found = true
					return
				}
				if children, ok := node["children"].([]any); ok {
					for _, child := range children {
						visit(child)
					}
				}
			}
			visit(root)
			return estimate, rows, found
		}
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("row-bound dynamic-label EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		if estimate, _, found := find(explained.Plan); !found || estimate != 150 {
			t.Fatalf("standalone EXPLAIN dynamic-label estimate=%v found=%v, want 150: %s", estimate, found, fmt.Sprint(explained.Plan))
		}
		profiled, err := database.Query("PROFILE " + query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("row-bound dynamic-label PROFILE rows=%#v want=%#v err=%v", profiled.Rows, want, err)
		}
		if estimate, rows, found := find(profiled.Profile); !found || estimate != 150 || rows != 2 {
			t.Fatalf("standalone PROFILE dynamic-label estimate=%v rows=%d found=%v, want estimate=150 rows=2: %s", estimate, rows, found, fmt.Sprint(profiled.Profile))
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileInteriorAnchorPlanEstimatesSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "interior-anchor-plan.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (r1:Root)-[:S]->(a1:Person {id: 1})-[:M]->(b1:Companion)-[:R]->(:Target), (r2:Root)-[:S]->(a2:Person {id: 2})-[:M]->(b2:Companion)-[:R]->(:Target), (b2)-[:R]->(:Target)`); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:Person)-[:M]->(b:Companion) WITH a,b MATCH (:Root)-[:S]->(a)-[:M]->(b)-[:R]->(:Target) RETURN a.id`
	var firstPlanEstimates []string
	planSummary := func(root any) ([]string, int) {
		var operators []string
		intoCount := 0
		var visit func(any)
		visit = func(value any) {
			node, ok := value.(map[string]any)
			if !ok {
				return
			}
			kind, _ := node["operatorType"].(string)
			if kind == "Expand(All)" || kind == "Expand(Into)" {
				operators = append(operators, fmt.Sprintf("%s:%v", kind, node["estimatedRows"]))
				if kind == "Expand(Into)" {
					intoCount++
				}
			}
			children, _ := node["children"].([]any)
			for _, child := range children {
				visit(child)
			}
		}
		visit(root)
		return operators, intoCount
	}
	check := func() {
		t.Helper()
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("single-file interior-anchor EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		operators, intoCount := planSummary(explained.Plan)
		if intoCount != 1 || len(operators) != 3 {
			t.Fatalf("single-file interior-anchor expansion plan=%v; want two endpoint expansions and one Expand(Into)", operators)
		}
		if firstPlanEstimates == nil {
			firstPlanEstimates = append([]string(nil), operators...)
		} else if !reflect.DeepEqual(operators, firstPlanEstimates) {
			t.Fatalf("single-file interior-anchor estimates after reopen=%v, want %v", operators, firstPlanEstimates)
		}
		for _, operator := range operators {
			if strings.HasSuffix(operator, ":0") || strings.HasSuffix(operator, ":<nil>") {
				t.Fatalf("single-file interior-anchor expansion has missing/zero estimate: %v", operators)
			}
		}
		profiled, err := database.Query("PROFILE " + query)
		wantRows := [][]any{{int64(1)}, {int64(2)}, {int64(2)}}
		if err != nil || !reflect.DeepEqual(profiled.Rows, wantRows) {
			t.Fatalf("single-file interior-anchor PROFILE rows=%#v want=%#v err=%v", profiled.Rows, wantRows, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileUndirectedInteriorAnchorEstimateSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "undirected-interior-anchor.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Root)-[:S]->(:Person {id: 1})-[:M]->(:Person {id: 2})-[:R]->(:Target)`); err != nil {
		t.Fatalf("create undirected interior-anchor fixture: %v", err)
	}
	query := `MATCH (a:Person), (b:Person) WITH a,b MATCH (:Root)-[:S]->(a)-[:M]-(b)-[:R]->(:Target) RETURN a.id`
	var firstEstimates []string
	check := func() {
		t.Helper()
		find := func(root any) ([]string, bool) {
			var estimates []string
			foundInto := false
			var visit func(any)
			visit = func(value any) {
				node, ok := value.(map[string]any)
				if !ok {
					return
				}
				kind, _ := node["operatorType"].(string)
				if kind == "Expand(All)" || kind == "Expand(Into)" {
					estimate, ok := node["estimatedRows"].(float64)
					if !ok || estimate <= 0 {
						t.Errorf("%s has invalid undirected interior estimate %v", kind, node["estimatedRows"])
					}
					estimates = append(estimates, fmt.Sprintf("%s:%v", kind, estimate))
					foundInto = foundInto || kind == "Expand(Into)"
				}
				if children, ok := node["children"].([]any); ok {
					for _, child := range children {
						visit(child)
					}
				}
			}
			visit(root)
			return estimates, foundInto
		}
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("single-file undirected interior EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		estimates, foundInto := find(explained.Plan)
		if !foundInto || len(estimates) != 3 {
			t.Fatalf("single-file undirected interior plan estimates=%v foundInto=%v; want two endpoint expansions and Expand(Into)", estimates, foundInto)
		}
		if firstEstimates == nil {
			firstEstimates = append([]string(nil), estimates...)
		} else if !reflect.DeepEqual(estimates, firstEstimates) {
			t.Fatalf("single-file undirected estimates after reopen=%v, want %v", estimates, firstEstimates)
		}
		profiled, err := database.Query("PROFILE " + query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, [][]any{{int64(1)}}) {
			t.Fatalf("single-file undirected interior PROFILE rows=%#v err=%v; want one root/target-consistent pair", profiled.Rows, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileExtendedWeekYearTemporalPatterns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extended-week-year.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 RETURN format(date('2024-01-02'), 'YYYYY') AS padded, format(date('+10000-01-02'), 'YYYY') AS signed, toString(date('10000-W01-1', "YYYYY-'W'ww-e")) AS parsed, toString(date('-00001-W01-1', "YYYYY-'W'ww-e")) AS negative, format(date({year: -1, month: 1, day: 4}), 'uuuu') AS proleptic, format(date('+10000-01-04'), 'uuuu') AS signedProleptic`
	check := func() {
		t.Helper()
		result, err := database.Query(query)
		want := [][]any{{"02024", "+10000", "9999-12-26", "-0002-12-27", "-0001", "+10000"}}
		if err != nil {
			t.Fatalf("single-file extended week-year temporal query failed: %v", err)
		}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file extended week-year temporal query rows=%#v want=%#v", result.Rows, want)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileUnboundSelectorQPPExplainAndProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selector-qpp-plan.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for anchorIndex := 0; anchorIndex < 8; anchorIndex++ {
		if _, err := database.Query(fmt.Sprintf(`CREATE (:SelectorQPPAnchor {id: %d})`, anchorIndex)); err != nil {
			t.Fatalf("create selector anchor %d: %v", anchorIndex, err)
		}
		for branch := 0; branch < 4; branch++ {
			if _, err := database.Query(fmt.Sprintf(`MATCH (x:SelectorQPPAnchor) WHERE x.id = %d CREATE (x)-[:COMMON_PREFIX]->()-[:COMMON]->(:SelectorQPPCommonEnd {id: %d})`, anchorIndex, anchorIndex*4+branch)); err != nil {
				t.Fatalf("create common selector branch %d/%d: %v", anchorIndex, branch, err)
			}
		}
		if _, err := database.Query(fmt.Sprintf(`MATCH (x:SelectorQPPAnchor) WHERE x.id = %d CREATE (x)-[:RARE_PREFIX]->()-[:RARE]->(:SelectorQPPRareEnd)`, anchorIndex)); err != nil {
			t.Fatalf("create rare selector branch %d: %v", anchorIndex, err)
		}
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH p = ANY SHORTEST (x:SelectorQPPAnchor)-[:COMMON_PREFIX]->() (()-[:COMMON]->(a:SelectorQPPCommonEnd)){1,2}, q = ANY SHORTEST (x:SelectorQPPAnchor)-[:RARE_PREFIX]->() (()-[r:RARE]->(b:SelectorQPPRareEnd)){1,2} RETURN x.id, size(a), size(r) ORDER BY x.id, size(a), size(r)`
	want := make([][]any, 0, 32)
	for anchorIndex := int64(0); anchorIndex < 8; anchorIndex++ {
		for range 4 {
			want = append(want, []any{anchorIndex, int64(1), int64(1)})
		}
	}
	operatorDetails := func(root any, operatorType string) []string {
		var details []string
		var visit func(any)
		visit = func(value any) {
			planNode, ok := value.(map[string]any)
			if !ok {
				return
			}
			if planNode["operatorType"] == operatorType {
				if args, ok := planNode["args"].(map[string]any); ok {
					if detail, ok := args["Details"].(string); ok {
						details = append(details, detail)
					}
				}
			}
			if children, ok := planNode["children"].([]any); ok {
				for _, child := range children {
					visit(child)
				}
			}
		}
		visit(root)
		return details
	}
	profiledOperatorRows := func(root any, operatorType string) []int64 {
		var rows []int64
		var visit func(any)
		visit = func(value any) {
			planNode, ok := value.(map[string]any)
			if !ok {
				return
			}
			if planNode["operatorType"] == operatorType {
				if count, ok := planNode["rows"].(int64); ok {
					rows = append(rows, count)
				} else {
					rows = append(rows, -1)
				}
			}
			if children, ok := planNode["children"].([]any); ok {
				for _, child := range children {
					visit(child)
				}
			}
		}
		visit(root)
		return rows
	}
	check := func() {
		t.Helper()
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("single-file selector QPP EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		plan := fmt.Sprint(explained.Plan)
		repeats := operatorDetails(explained.Plan, "Repeat(Trail)")
		selectors := operatorDetails(explained.Plan, "StatefulShortestPath(All)")
		if len(repeats) != 2 || !strings.Contains(repeats[0], "COMMON") || !strings.Contains(repeats[1], "RARE") ||
			len(selectors) != 2 || !strings.Contains(selectors[0], "COMMON") || !strings.Contains(selectors[1], "RARE") {
			t.Fatalf("single-file selector QPP EXPLAIN did not expose the selective-first operator chain: %s", plan)
		}
		profiled, err := database.Query("PROFILE " + query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("single-file selector QPP PROFILE rows=%#v want=%#v err=%v", profiled.Rows, want, err)
		}
		profile := fmt.Sprint(profiled.Profile)
		if len(operatorDetails(profiled.Profile, "StatefulShortestPath(All)")) != 2 || len(operatorDetails(profiled.Profile, "Repeat(Trail)")) != 2 {
			t.Fatalf("single-file selector QPP PROFILE omitted selected-path operators: %s", profile)
		}
		for _, operatorType := range []string{"StatefulShortestPath(All)", "Repeat(Trail)"} {
			rows := profiledOperatorRows(profiled.Profile, operatorType)
			if !reflect.DeepEqual(rows, []int64{32, 8}) {
				t.Fatalf("single-file selector QPP PROFILE %s rows=%#v want [32 8] measurements=%#v: %s", operatorType, rows, profiled.OperatorMeasurements, profile)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileSelectorQPPJoinUsesSharedSuffixAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selector-qpp-suffix.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for anchorIndex := 0; anchorIndex < 8; anchorIndex++ {
		if _, err := database.Query(fmt.Sprintf(`CREATE (:SelectorQPPSuffixAnchor {id: %d})`, anchorIndex)); err != nil {
			t.Fatalf("create suffix anchor %d: %v", anchorIndex, err)
		}
		for branchIndex := 0; branchIndex < 5; branchIndex++ {
			relationshipType := "COMMON"
			if branchIndex == 0 {
				relationshipType = "RARE"
			}
			if _, err := database.Query(fmt.Sprintf(`MATCH (z:SelectorQPPSuffixAnchor {id: %d}) CREATE (:SelectorQPPStart)-[:%s]->()-[:TAIL]->(z)`, anchorIndex, relationshipType)); err != nil {
				t.Fatalf("create %s suffix branch %d/%d: %v", relationshipType, anchorIndex, branchIndex, err)
			}
		}
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH p = ANY SHORTEST ((s:SelectorQPPStart)-[:COMMON]->()){1,2} ()-[:TAIL]->(z:SelectorQPPSuffixAnchor), q = ANY SHORTEST ((t:SelectorQPPStart)-[:RARE]->()){1,2} ()-[:TAIL]->(z:SelectorQPPSuffixAnchor) RETURN z.id, size(s), size(t) ORDER BY z.id`
	check := func() {
		t.Helper()
		want := make([][]any, 0, 32)
		for anchorIndex := int64(0); anchorIndex < 8; anchorIndex++ {
			for range 4 {
				want = append(want, []any{anchorIndex, int64(1), int64(1)})
			}
		}
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("suffix-anchored selector rows=%#v err=%v, want %#v", result.Rows, err, want)
		}
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("suffix-anchored EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		profiled, err := database.Query("PROFILE " + query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("suffix-anchored PROFILE rows=%#v err=%v, want %#v", profiled.Rows, err, want)
		}
		for name, plan := range map[string]any{"EXPLAIN": explained.Plan, "PROFILE": profiled.Profile} {
			serialized := fmt.Sprint(plan)
			if !strings.Contains(serialized, "ValueHashJoin") || !strings.Contains(serialized, "ANY_SHORTEST") || strings.Count(serialized, "StatefulShortestPath(All)") != 2 || strings.Count(serialized, "Repeat(Trail)") != 2 {
				t.Fatalf("%s omits suffix-key join/selector operators: %s", name, serialized)
			}
		}
		operatorRows := func(root any, operatorType string) []int64 {
			var rows []int64
			var visit func(any)
			visit = func(value any) {
				node, ok := value.(map[string]any)
				if !ok {
					return
				}
				if node["operatorType"] == operatorType {
					count, ok := node["rows"].(int64)
					if !ok {
						rows = append(rows, -1)
					} else {
						rows = append(rows, count)
					}
				}
				children, _ := node["children"].([]any)
				for _, child := range children {
					visit(child)
				}
			}
			visit(root)
			return rows
		}
		for _, operatorType := range []string{"StatefulShortestPath(All)", "Repeat(Trail)"} {
			if rows := operatorRows(profiled.Profile, operatorType); !reflect.DeepEqual(rows, []int64{8, 32}) {
				t.Fatalf("%s PROFILE rows=%v for %s, want rare/common branch rows [8 32]; plan=%s measurements=%#v", operatorType, rows, operatorType, fmt.Sprint(profiled.Profile), profiled.OperatorMeasurements)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileSelectorQPPJoinUsesSharedInteriorGroupAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selector-qpp-interior-group.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 4; index++ {
		for _, setup := range []string{
			fmt.Sprintf(`CREATE (:SelectorInteriorStart {id: %d})-[:COMMON_HEAD]->(:SelectorInteriorShared {id: %d})-[:COMMON_TAIL]->(:SelectorInteriorCommonEnd {id: %d})`, index*2, index, index*2),
			fmt.Sprintf(`MATCH (x:SelectorInteriorShared {id: %d}) CREATE (:SelectorInteriorStart {id: %d})-[:RARE_HEAD]->(x)-[:RARE_TAIL]->(:SelectorInteriorRareEnd {id: %d})`, index, index, index),
		} {
			if _, err := database.Query(setup); err != nil {
				t.Fatalf("seed shared group %d: %v", index, err)
			}
		}
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH p = ANY SHORTEST ((s:SelectorInteriorStart)-[:COMMON_HEAD]->(x:SelectorInteriorShared)-[:COMMON_TAIL]->(a:SelectorInteriorCommonEnd)){1,2}, q = ANY SHORTEST ((t:SelectorInteriorStart)-[:RARE_HEAD]->(x:SelectorInteriorShared)-[:RARE_TAIL]->(b:SelectorInteriorRareEnd)){1,2} RETURN size(x), size(s), size(t), a[0].id, b[0].id ORDER BY a[0].id`
	check := func() {
		t.Helper()
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("single-file interior-group selector EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		plan := fmt.Sprint(explained.Plan)
		if !strings.Contains(plan, "ValueHashJoin") || !strings.Contains(plan, "Details:x") ||
			strings.Count(plan, "StatefulShortestPath(All)") != 2 || strings.Count(plan, "Repeat(Trail)") != 2 {
			t.Fatalf("single-file EXPLAIN did not show selector branches joined by group list x: %s", plan)
		}
		profiled, err := database.Query("PROFILE " + query)
		want := [][]any{{int64(1), int64(1), int64(1), int64(0), int64(0)}, {int64(1), int64(1), int64(1), int64(2), int64(1)}, {int64(1), int64(1), int64(1), int64(4), int64(2)}, {int64(1), int64(1), int64(1), int64(6), int64(3)}}
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("single-file interior-group selector PROFILE rows=%#v want=%#v err=%v", profiled.Rows, want, err)
		}
		if !strings.Contains(fmt.Sprint(profiled.Profile), "ValueHashJoin") {
			t.Fatalf("single-file PROFILE omitted the shared-group ValueHashJoin: %#v", profiled.Profile)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen standalone database: %v", err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileThreeSelectorQPPJoinChainSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selector-qpp-chain.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, setup := range []string{
		`CREATE (:SelectorChainStart {id: 1})-[:CHAIN_A]->(:SelectorChainX {id: 1})-[:CHAIN_B]->(:SelectorChainEndA {id: 1})`,
		`MATCH (x:SelectorChainX {id: 1}) CREATE (:SelectorChainStartB {id: 2})-[:CHAIN_C]->(x)-[:CHAIN_D]->(:SelectorChainY {id: 1})-[:CHAIN_E]->(:SelectorChainEndB {id: 2})`,
		`MATCH (y:SelectorChainY {id: 1}) CREATE (:SelectorChainStartC {id: 3})-[:CHAIN_F]->(y)-[:CHAIN_G]->(:SelectorChainEndC {id: 3})`,
	} {
		if _, err := database.Query(setup); err != nil {
			t.Fatalf("seed three-selector single-file fixture: %v", err)
		}
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH p = ANY SHORTEST ((s:SelectorChainStart)-[:CHAIN_A]->(x:SelectorChainX)-[:CHAIN_B]->(a:SelectorChainEndA)){1,2}, q = ANY SHORTEST ((t:SelectorChainStartB)-[:CHAIN_C]->(x:SelectorChainX)-[:CHAIN_D]->(y:SelectorChainY)-[:CHAIN_E]->(b:SelectorChainEndB)){1,2}, r = ANY SHORTEST ((u:SelectorChainStartC)-[:CHAIN_F]->(y:SelectorChainY)-[:CHAIN_G]->(c:SelectorChainEndC)){1,2} RETURN size(x), size(y), size(s), size(t), size(u), a[0].id, b[0].id, c[0].id`
	check := func() {
		t.Helper()
		explained, err := database.Query("EXPLAIN " + query)
		if err != nil || len(explained.Rows) != 0 {
			t.Fatalf("single-file three-selector EXPLAIN rows=%#v err=%v", explained.Rows, err)
		}
		profiled, err := database.Query("PROFILE " + query)
		want := [][]any{{int64(1), int64(1), int64(1), int64(1), int64(1), int64(1), int64(2), int64(3)}}
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("single-file three-selector PROFILE rows=%#v want=%#v err=%v", profiled.Rows, want, err)
		}
		for mode, plan := range map[string]any{"EXPLAIN": explained.Plan, "PROFILE": profiled.Profile} {
			serialized := fmt.Sprint(plan)
			if strings.Count(serialized, "ValueHashJoin") != 2 ||
				strings.Count(serialized, "StatefulShortestPath(All)") != 3 ||
				strings.Count(serialized, "Repeat(Trail)") != 3 ||
				strings.Contains(serialized, "CartesianProduct") {
				t.Fatalf("single-file %s did not expose the complete three-branch group join: %s", mode, serialized)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen three-selector single-file fixture: %v", err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFilePropertyValuePredicateMatchesPersistedPropertyRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "property-value-predicate.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		value any
		want  bool
	}{
		{name: "null", value: nil, want: true},
		{name: "empty list", value: []any{}, want: true},
		{name: "homogeneous list", value: []any{int64(1), int64(2)}, want: true},
		{name: "mixed numeric list", value: []any{int64(1), float64(2)}, want: true},
		{name: "heterogeneous list", value: []any{int64(1), "two"}, want: false},
		{name: "list with null", value: []any{int64(1), nil}, want: false},
		{name: "nested list", value: []any{[]any{int64(1)}}, want: false},
	}
	check := func() {
		t.Helper()
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				result, err := database.QueryParams(
					`CYPHER 25 RETURN $value IS :: PROPERTY VALUE`,
					cypher.Params{"value": test.value},
				)
				want := [][]any{{test.want}}
				if err != nil || !reflect.DeepEqual(result.Rows, want) {
					t.Fatalf("PROPERTY VALUE for %#v = %#v, want %#v; err=%v", test.value, result.Rows, want, err)
				}
			})
		}
	}
	check()
	if _, err := database.Query(`CREATE (:PersistedPropertyValue {value: [1, 2]})`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after reopen: %v", err)
	}
	check()
	stored, err := database.Query(`MATCH (n:PersistedPropertyValue) RETURN n.value`)
	wantStored := [][]any{{[]any{int64(1), int64(2)}}}
	if err != nil || !reflect.DeepEqual(stored.Rows, wantStored) {
		t.Fatalf("stored property after reopen = %#v, want %#v; err=%v", stored.Rows, wantStored, err)
	}
}

func TestSingleFileCypher25LabeledPredicatesAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "labeled-predicates.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (a:PredicateNode:Employee {name: "Ada"}), (b:PredicateNode {name: "Lin"}), (a)-[:KNOWS]->(b)`); err != nil {
		t.Fatal(err)
	}

	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 MATCH (n:PredicateNode) RETURN n.name, n IS LABELED (PredicateNode&Employee), n IS NOT (PredicateNode&Employee), n IS NOT (PredicateNode&Missing), n IS NOT Missing ORDER BY n.name`)
		want := [][]any{
			{"Ada", true, false, true, true},
			{"Lin", false, true, true, true},
		}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file labeled predicate rows = %#v, want %#v; err=%v", result.Rows, want, err)
		}
		relationship, err := database.Query(`CYPHER 25 MATCH ()-[r:KNOWS]->() RETURN r IS LABELED KNOWS, r IS NOT KNOWS`)
		if err != nil || !reflect.DeepEqual(relationship.Rows, [][]any{{true, false}}) {
			t.Fatalf("single-file relationship label predicates = %#v; err=%v", relationship.Rows, err)
		}
		nullValue, err := database.Query(`CYPHER 25 OPTIONAL MATCH ()-[r:MissingPredicateRelationship]->() RETURN r IS NOT MissingPredicateRelationship`)
		if err != nil || !reflect.DeepEqual(nullValue.Rows, [][]any{{nil}}) {
			t.Fatalf("single-file null label predicate = %#v; err=%v", nullValue.Rows, err)
		}
		normalized, err := database.Query(`CYPHER 25 RETURN CASE "é" WHEN IS NORMALIZED THEN "nfc" WHEN IS NFD NORMALIZED THEN "nfd" ELSE "other" END, CASE "é" WHEN IS NOT NORMALIZED THEN "decomposed" ELSE "other" END, CASE "é" WHEN IS NFD NORMALIZED THEN "nfd" WHEN IS NFC NORMALIZED THEN "nfc" END`)
		wantNormalized := [][]any{{"nfc", "decomposed", "nfc"}}
		if err != nil || !reflect.DeepEqual(normalized.Rows, wantNormalized) {
			t.Fatalf("single-file normalized CASE comparators = %#v, want %#v; err=%v", normalized.Rows, wantNormalized, err)
		}
		extended, err := database.Query(`CYPHER 25 RETURN CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END, CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END, CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END`)
		wantExtended := [][]any{{"young", "unknown", "prefix"}}
		if err != nil || !reflect.DeepEqual(extended.Rows, wantExtended) {
			t.Fatalf("single-file extended CASE comparators = %#v, want %#v; err=%v", extended.Rows, wantExtended, err)
		}
	}
	check()
	if _, err := database.Query(`CYPHER 5 MATCH (n:PredicateNode) RETURN n IS NOT PredicateNode`); err == nil {
		t.Fatal("single-file database accepted the Cypher 25 abbreviated label predicate in Cypher 5")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after reopen: %v", err)
	}
	check()
}

func TestSingleFileCypher25ConcatenationSyntaxAndBehavior(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gql-concatenation.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 RETURN
			'Neo' || '4j', [1, 2] || [3, null],
			reduce(acc = '', value IN ['Cy', 'pher'] | acc || value),
			null || 'ignored'`)
		want := [][]any{{"Neo4j", []any{int64(1), int64(2), int64(3), nil}, "Cypher", nil}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file GQL concatenation rows = %#v, want %#v; err=%v", result.Rows, want, err)
		}
		for _, query := range []string{
			`CYPHER 25 RETURN 1 || 2`,
			`CYPHER 25 RETURN [1] || 2`,
		} {
			if _, err := database.Query(query); err == nil {
				t.Errorf("single-file concatenation accepted incompatible operands: %s", query)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileCypher25ModernClausesAndFinishSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cypher25-modern-clauses.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertClauses := func(db *DB) {
		t.Helper()
		result, err := db.Query(`CYPHER 25 FOR value IN [3, 1, 2]
			LET scaled = value * 10
			FILTER scaled > 10
			RETURN scaled ORDER BY scaled OFFSET 1 LIMIT 1`)
		want := [][]any{{int64(30)}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file FOR/LET/FILTER/OFFSET rows = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	assertClauses(database)
	finished, err := database.Query(`CYPHER 25 CREATE (:FinishedModernQuery {value: 25}) FINISH`)
	if err != nil {
		t.Fatalf("single-file FINISH query: %v", err)
	}
	if len(finished.Columns) != 0 || len(finished.Rows) != 0 {
		t.Fatalf("FINISH returned a result projection: columns=%#v rows=%#v", finished.Columns, finished.Rows)
	}
	stored, err := database.Query(`MATCH (n:FinishedModernQuery) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(25)}}) {
		t.Fatalf("write before FINISH = %#v, want [[25]]; err=%v", stored.Rows, err)
	}
	if _, err := database.Query(`CYPHER 5 FOR value IN [1] RETURN value`); err == nil {
		t.Fatal("single-file database accepted Cypher 25 FOR under CYPHER 5")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after reopening modern Cypher data: %v", err)
	}
	assertClauses(reopened)
	stored, err = reopened.Query(`MATCH (n:FinishedModernQuery) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(25)}}) {
		t.Fatalf("write before FINISH after reopen = %#v, want [[25]]; err=%v", stored.Rows, err)
	}
}

func TestSingleFileCypher25VectorTypePredicatesAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vector-type-predicates.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE
		(:VectorPredicate {name: "float32", embedding: vector([1.0, 2.0], 2, FLOAT32)}),
		(:VectorPredicate {name: "int8", embedding: vector([1, 2], 2, INTEGER8)})`); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 MATCH (n:VectorPredicate)
			RETURN n.name,
			       n.embedding IS :: VECTOR,
			       n.embedding IS :: VECTOR<FLOAT32>,
			       n.embedding IS :: VECTOR(2),
			       n.embedding IS :: VECTOR<FLOAT32>(2),
			       n.embedding IS NOT :: VECTOR<FLOAT64>,
			       [1.0, 2.0] IS NOT :: VECTOR
			ORDER BY n.name`)
		want := [][]any{
			{"float32", true, true, true, true, true, true},
			{"int8", true, false, true, false, true, true},
		}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file vector type predicate rows = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if _, err := database.Query(`CYPHER 5 RETURN vector([1.0, 2.0], 2, FLOAT32) IS :: VECTOR`); err == nil {
		t.Fatal("single-file database accepted Cypher 25 vector type predicate in Cypher 5")
	}
	if _, err := database.Query(`CYPHER 5 RETURN [1.0, 2.0] IS :: VECTOR`); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Fatalf("single-file database did not version-gate VECTOR independently of vector(): %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after reopen: %v", err)
	}
	check()
}

func TestSingleFileLoadCSVLegacyQuoteEscapingWithoutCatalog(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "quotes.gqlite")
	csvPath := filepath.Join(root, "quotes.csv")
	if err := os.WriteFile(csvPath, []byte("name\n\"The \\\"Symbol\\\"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `LOAD CSV WITH HEADERS FROM $file AS row CREATE (:CSVQuoteImport {name: row.name})`
	if _, err := database.QueryParams(query, cypher.Params{"file": csvPath}); err != nil {
		t.Fatalf("single-file LOAD CSV: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	rows, err := database.Query(`MATCH (n:CSVQuoteImport) RETURN n.name`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{`The "Symbol"`}}) {
		t.Fatalf("single-file imported quote after reopen = %#v err=%v", rows, err)
	}
	if _, err := database.QueryParams(`LOAD CSV WITH HEADERS FROM $file AS row CREATE (:CSVQuoteDisabled {name: row.name})`, cypher.Params{"file": csvPath}); err != nil {
		t.Fatalf("single-file import after reopen lost DBMS CSV setting default: %v", err)
	}
}

func TestSingleFileLoadCSVFromGzipPersistsWithoutCatalog(t *testing.T) {
	root := t.TempDir()
	databasePath := filepath.Join(root, "gzip-import.gqlite")
	archivePath := filepath.Join(root, "people.csv.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	writer := gzip.NewWriter(file)
	if _, err := writer.Write([]byte("name\nAda\nGrace\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := OpenSingleFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.QueryParams(`LOAD CSV WITH HEADERS FROM $file AS row CREATE (:GzipImportedPerson {name: row.name})`, cypher.Params{"file": archivePath}); err != nil {
		t.Fatalf("single-file gzip LOAD CSV: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	rows, err := database.Query(`MATCH (n:GzipImportedPerson) RETURN n.name ORDER BY n.name`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"Ada"}, {"Grace"}}) {
		t.Fatalf("single-file gzip import after reopen = %#v err=%v", rows.Rows, err)
	}
}

func TestSingleFileRemoteLoadCSVFileFunctionUsesAndCleansLocalSpool(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "name\nAda\n")
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "remote-loadcsv.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := database.QueryParams(`LOAD CSV WITH HEADERS FROM $source AS row CREATE (:RemoteCSVPerson {name: row.name}) RETURN file()`, cypher.Params{"source": server.URL + "/people.csv"})
	if err != nil || len(result.Rows) != 1 {
		t.Fatalf("single-file remote LOAD CSV = %#v err=%v", result.Rows, err)
	}
	spoolPath, ok := result.Rows[0][0].(string)
	if !ok || !filepath.IsAbs(spoolPath) || spoolPath == server.URL+"/people.csv" {
		t.Fatalf("single-file file() = %#v, want absolute staged local path", result.Rows[0][0])
	}
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Fatalf("remote CSV spool remains after query: stat err=%v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	rows, err := database.Query(`MATCH (n:RemoteCSVPerson) RETURN n.name`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("single-file remote CSV after reopen = %#v err=%v", rows.Rows, err)
	}
}

func TestSingleFileProfileSupportsMultiHopOptionalHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-hash-join.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE
		(:JoinChainScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinChainPaper {title: "Logic", score: 2})-[:JOIN_ABOUT {weight: 4}]->(:JoinChainTopic {name: "Computing", kind: "x"}),
		(:JoinChainScientist {name: "Grace"})-[:JOIN_AUTHORED]->(:JoinChainPaper {title: "Compilers", score: 2}),
		(:JoinChainScientist {name: "Edsger"})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (s:JoinChainScientist)
		OPTIONAL MATCH (s:JoinChainScientist)-[:JOIN_AUTHORED]->(p:JoinChainPaper {title: 'Logic'} WHERE p.score > 1)-[r:JOIN_ABOUT {weight: 4} WHERE r.weight > 0]->(t:JoinChainTopic {name: 'Computing', kind: 'x'} WHERE t.kind = 'x')
		USING JOIN ON s
		RETURN s.name, p.title, r.weight, t.name ORDER BY s.name, p.title, t.name`
	want := [][]any{{"Ada", "Logic", int64(4), "Computing"}, {"Edsger", nil, nil, nil}, {"Grace", nil, nil, nil}}
	result, err := d.Query(query)
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file multi-hop OPTIONAL JOIN rows = %#v, want %#v; err=%v", result.Rows, want, err)
	}
	profile := fmt.Sprint(result.Profile)
	if !strings.Contains(profile, "NodeRightOuterHashJoin") || strings.Count(profile, "Expand(All)") < 2 {
		t.Fatalf("single-file multi-hop OPTIONAL JOIN profile = %s", profile)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	result, err = d.Query(query)
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file multi-hop OPTIONAL JOIN after reopen = %#v, want %#v; err=%v", result.Rows, want, err)
	}
}

func TestSingleFileProfileSupportsDecoratedOptionalHashJoinAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-hash-join-anchor.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:SingleFileJoinAnchor {id: 1, active: true, score: 8})-[:ANCHOR_MENTORS]->(:SingleFileJoinAnchor {id: 2}),
		(:SingleFileJoinAnchor {id: 3, active: true, score: 1})-[:ANCHOR_MENTORS]->(:SingleFileJoinAnchor {id: 4}),
		(:SingleFileJoinAnchor {id: 5, active: false, score: 8})-[:ANCHOR_MENTORS]->(:SingleFileJoinAnchor {id: 6}),
		(:SingleFileJoinAnchor {id: 7, active: true, score: 8})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (s:SingleFileJoinAnchor)
		OPTIONAL MATCH (s:SingleFileJoinAnchor {active: true} WHERE s.score > 3)-[:ANCHOR_MENTORS]->(e:SingleFileJoinAnchor)
		USING JOIN ON s RETURN s.id, e.id ORDER BY s.id`
	want := [][]any{{int64(1), int64(2)}, {int64(2), nil}, {int64(3), nil}, {int64(4), nil}, {int64(5), nil}, {int64(6), nil}, {int64(7), nil}}
	check := func() {
		t.Helper()
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file decorated-anchor OPTIONAL JOIN rows=%#v want=%#v err=%v", result.Rows, want, err)
		}
		profile := fmt.Sprint(result.Profile)
		for _, fragment := range []string{"NodeRightOuterHashJoin", "Filter", "s.active = true", "s.score > 3"} {
			if !strings.Contains(profile, fragment) {
				t.Errorf("single-file decorated-anchor PROFILE omitted %q: %s", fragment, profile)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileProfilePreservesRangeOrderThroughOptionalQuantifiedExpansion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-quantified-range-order.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:RangePerson {age: 30}), (:RangePerson {age: 10}),
		(:RangePerson {age: 40}), (:RangePerson {age: 20}),
		(:RangeOther {id: 1})-[:RANGE_HOP]->(:RangeOther {id: 2})-[:RANGE_HOP]->(:RangeOther {id: 3})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX range_person_age IF NOT EXISTS FOR (n:RangePerson) ON (n.age)`); err != nil {
		t.Fatalf("create range index for standalone range-order query: %v", err)
	}
	cases := []struct {
		name, query string
		want        [][]any
	}{
		{
			name:  "matching expansion",
			query: `MATCH (n:RangePerson) WHERE n.age >= 0 OPTIONAL MATCH (x:RangeOther)-[:RANGE_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
			want: [][]any{
				{int64(10)}, {int64(10)}, {int64(10)},
				{int64(20)}, {int64(20)}, {int64(20)},
				{int64(30)}, {int64(30)}, {int64(30)},
				{int64(40)}, {int64(40)}, {int64(40)},
			},
		},
		{
			name:  "descending matching expansion",
			query: `MATCH (n:RangePerson) WHERE n.age >= 0 OPTIONAL MATCH (x:RangeOther)-[:RANGE_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age DESC`,
			want: [][]any{
				{int64(40)}, {int64(40)}, {int64(40)},
				{int64(30)}, {int64(30)}, {int64(30)},
				{int64(20)}, {int64(20)}, {int64(20)},
				{int64(10)}, {int64(10)}, {int64(10)},
			},
		},
		{
			name:  "null-extended expansion",
			query: `MATCH (n:RangePerson) WHERE n.age >= 0 OPTIONAL MATCH (x:MissingRangeOther)-[:RANGE_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
			want:  [][]any{{int64(10)}, {int64(20)}, {int64(30)}, {int64(40)}},
		},
	}
	check := func() {
		t.Helper()
		var countOperator func(any, string) int
		countOperator = func(value any, operator string) int {
			count := 0
			switch current := value.(type) {
			case map[string]any:
				if current["operatorType"] == operator {
					count++
				}
				for _, child := range current {
					count += countOperator(child, operator)
				}
			case []any:
				for _, child := range current {
					count += countOperator(child, operator)
				}
			}
			return count
		}
		for _, test := range cases {
			explained, err := database.Query("EXPLAIN " + test.query)
			if err != nil {
				t.Fatalf("EXPLAIN %s: %v", test.name, err)
			}
			if got := countOperator(explained.Plan, "Sort"); got != 0 {
				t.Errorf("EXPLAIN %s retained %d redundant Sort operators; plan=%#v", test.name, got, explained.Plan)
			}
			if got := countOperator(explained.Plan, "Apply"); got != 1 {
				t.Errorf("EXPLAIN %s Apply count = %d, want 1 to retain both query parts; plan=%#v", test.name, got, explained.Plan)
			}
			if got := countOperator(explained.Plan, "NodeIndexSeekByRange"); got != 1 {
				t.Errorf("EXPLAIN %s range-seek count = %d, want the preceding MATCH access to remain visible; plan=%#v", test.name, got, explained.Plan)
			}
			for _, prefix := range []string{"PROFILE ", ""} {
				result, err := database.Query(prefix + test.query)
				if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("%s%s rows=%#v, want %#v; err=%v", prefix, test.name, result.Rows, test.want, err)
				}
				if prefix == "PROFILE " {
					if got := countOperator(result.Profile, "Sort"); got != 0 {
						t.Errorf("PROFILE %s retained %d redundant Sort operators; profile=%#v", test.name, got, result.Profile)
					}
					if got := countOperator(result.Profile, "Apply"); got != 1 {
						t.Errorf("PROFILE %s Apply count = %d, want 1; profile=%#v", test.name, got, result.Profile)
					}
					if got := countOperator(result.Profile, "NodeIndexSeekByRange"); got != 1 {
						t.Errorf("PROFILE %s range-seek count = %d, want the preceding MATCH access to remain visible; profile=%#v", test.name, got, result.Profile)
					}
				}
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileOptionalExpandProfileMeasuresMatcherAdjacencyAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-expand-profile.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:ProfilePerson {name: "Ada"})-[:PROFILE_KNOWS]->(:ProfilePerson {name: "Grace"}), (:ProfilePerson {name: "Lin"})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (a:ProfilePerson) OPTIONAL MATCH (a)-[:PROFILE_KNOWS]->(b) RETURN a.name, b.name ORDER BY a.name`
	wantRows := [][]any{{"Ada", "Grace"}, {"Grace", nil}, {"Lin", nil}}
	check := func() {
		t.Helper()
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, wantRows) {
			t.Fatalf("single-file OPTIONAL PROFILE rows = %#v, want %#v; err=%v", result.Rows, wantRows, err)
		}
		var optionalHits int64
		for _, measurement := range result.OperatorMeasurements {
			for _, pattern := range measurement.MatchPatternHits {
				optionalHits += pattern.OptionalExpandDBHits
			}
		}
		if optionalHits != 1 {
			t.Fatalf("single-file OPTIONAL PROFILE measured matching relationship candidates = %d, want 1", optionalHits)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileVariableLengthProfileCountsMeasuredTraversalAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "variable-length-profile.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:VarLengthProfileNode)-[:VAR_LENGTH_PROFILE_EDGE]->(:VarLengthProfileNode)-[:VAR_LENGTH_PROFILE_EDGE]->(:VarLengthProfileNode)`); err != nil {
		t.Fatalf("create traversal chain: %v", err)
	}
	query := `PROFILE MATCH (a:VarLengthProfileNode)-[r:VAR_LENGTH_PROFILE_EDGE*1..2]->(b:VarLengthProfileNode) RETURN a, b`
	check := func() {
		t.Helper()
		result, err := database.Query(query)
		if err != nil || result.RowCount() != 3 {
			t.Fatalf("single-file variable-length PROFILE rows=%d err=%v", result.RowCount(), err)
		}
		expansion := findGraphTypePlanOperator(result.Profile, "VarLengthExpand(All)")
		if expansion == nil || expansion["rows"] != int64(3) || expansion["dbHits"] != int64(6) {
			t.Fatalf("variable-length PROFILE must count only candidate relationships and endpoint lookups: %#v", expansion)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileProfileSupportsBoundedVariableLengthOptionalHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-variable-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:VariableJoinScientist {name: "Ada"})-[:VARIABLE_MENTORS]->(:VariableJoinScientist {name: "Grace"})-[:VARIABLE_MENTORS]->(:VariableJoinScientist {name: "Edsger"}),
		(:VariableJoinScientist {name: "Lin"})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (s:VariableJoinScientist)
		OPTIONAL MATCH (s)-[r:VARIABLE_MENTORS]->{1,2}(e:VariableJoinScientist)
		USING JOIN ON s
		RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
	want := [][]any{{"Ada", int64(2), "Edsger"}, {"Ada", int64(1), "Grace"}, {"Edsger", nil, nil}, {"Grace", int64(1), "Edsger"}, {"Lin", nil, nil}}
	reversePlainQuery := `MATCH (e:VariableJoinScientist)
		OPTIONAL MATCH (s:VariableJoinScientist)-[r:VARIABLE_MENTORS]->{1,2}(e)
		RETURN e.name, s.name, size(r) ORDER BY e.name, s.name`
	reverseQuery := `PROFILE MATCH (e:VariableJoinScientist)
		OPTIONAL MATCH (s:VariableJoinScientist)-[r:VARIABLE_MENTORS]->{1,2}(e)
		USING JOIN ON e
		RETURN e.name, s.name, size(r) ORDER BY e.name, s.name`
	reverseWant := [][]any{{"Ada", nil, nil}, {"Edsger", "Ada", int64(2)}, {"Edsger", "Grace", int64(1)}, {"Grace", "Ada", int64(1)}, {"Lin", nil, nil}}
	for attempt := 0; attempt < 2; attempt++ {
		profiled, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("single-file bounded variable-length OPTIONAL JOIN rows=%#v err=%v, want %#v", profiled.Rows, err, want)
		}
		profile := fmt.Sprint(profiled.Profile)
		if !strings.Contains(profile, "NodeRightOuterHashJoin") || !strings.Contains(profile, "VarLengthExpand(All)") {
			t.Fatalf("single-file profile omitted bounded variable-length hash join: %s", profile)
		}
		reverseControl, err := database.Query(reversePlainQuery)
		if err != nil || !reflect.DeepEqual(reverseControl.Rows, reverseWant) {
			t.Fatalf("single-file unhinted terminal-anchor OPTIONAL rows=%#v err=%v, want %#v", reverseControl.Rows, err, reverseWant)
		}
		reverseProfiled, err := database.Query(reverseQuery)
		if err != nil || !reflect.DeepEqual(reverseProfiled.Rows, reverseWant) {
			t.Fatalf("single-file terminal-anchor bounded variable-length OPTIONAL JOIN rows=%#v err=%v, want %#v", reverseProfiled.Rows, err, reverseWant)
		}
		reversePlan := fmt.Sprint(reverseProfiled.Profile)
		if !strings.Contains(reversePlan, "NodeRightOuterHashJoin") || !strings.Contains(reversePlan, "VarLengthExpand(All)") {
			t.Fatalf("single-file terminal-anchor profile omitted bounded variable-length hash join: %s", reversePlan)
		}
		openBoundCases := []struct {
			name, input, pattern, joinVariable string
		}{
			{"outgoing plus", `(s:VariableJoinScientist)`, `(s)-[r:VARIABLE_MENTORS]->+(e:VariableJoinScientist)`, "s"},
			{"outgoing open upper bound", `(s:VariableJoinScientist)`, `(s)-[r:VARIABLE_MENTORS]->{1,}(e:VariableJoinScientist)`, "s"},
			{"legacy bounded", `(s:VariableJoinScientist)`, `(s)-[r:VARIABLE_MENTORS*1..2]->(e:VariableJoinScientist)`, "s"},
			{"legacy unbounded", `(s:VariableJoinScientist)`, `(s)-[r:VARIABLE_MENTORS*]->(e:VariableJoinScientist)`, "s"},
			{"incoming plus", `(s:VariableJoinScientist)`, `(s)<-[r:VARIABLE_MENTORS]-+(e:VariableJoinScientist)`, "s"},
			{"undirected plus", `(s:VariableJoinScientist)`, `(s)-[r:VARIABLE_MENTORS]-+(e:VariableJoinScientist)`, "s"},
			{"terminal anchor", `(e:VariableJoinScientist)`, `(s:VariableJoinScientist)-[r:VARIABLE_MENTORS]->+(e:VariableJoinScientist)`, "e"},
		}
		for _, test := range openBoundCases {
			openPlain := `MATCH ` + test.input + ` OPTIONAL MATCH ` + test.pattern + ` RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
			openHinted := `PROFILE MATCH ` + test.input + ` OPTIONAL MATCH ` + test.pattern + ` USING JOIN ON ` + test.joinVariable + ` RETURN s.name, size(r), e.name ORDER BY s.name, e.name`
			control, err := database.Query(openPlain)
			if err != nil {
				t.Fatalf("single-file unhinted %s OPTIONAL rows=%#v err=%v", test.name, control.Rows, err)
			}
			profiled, err := database.Query(openHinted)
			if err != nil || !reflect.DeepEqual(profiled.Rows, control.Rows) {
				t.Fatalf("single-file %s OPTIONAL JOIN rows=%#v err=%v, want ordinary rows %#v", test.name, profiled.Rows, err, control.Rows)
			}
			profile := fmt.Sprint(profiled.Profile)
			if !strings.Contains(profile, "NodeRightOuterHashJoin") || !strings.Contains(profile, "VarLengthExpand(All)") {
				t.Fatalf("single-file profile omitted %s hash join: %s", test.name, profile)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileProfileSupportsQuantifiedPathOptionalHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-qpp-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:QPPJoinPerson {name: "Ada"})-[:QPP_MENTORS]->(:QPPJoinPerson {name: "Grace"})-[:QPP_MENTORS]->(:QPPJoinPerson {name: "Edsger"}),
		(:QPPJoinPerson {name: "Lin"})`); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:QPPJoinPerson) OPTIONAL MATCH (s) ((a)-[r:QPP_MENTORS]->(e:QPPJoinPerson)){1,2} RETURN s.name, size(r), size(e) ORDER BY s.name`
	hinted := `MATCH (s:QPPJoinPerson) OPTIONAL MATCH (s) ((a)-[r:QPP_MENTORS]->(e:QPPJoinPerson)){1,2} USING JOIN ON s RETURN s.name, size(r), size(e) ORDER BY s.name`
	want := [][]any{{"Ada", int64(1), int64(1)}, {"Ada", int64(2), int64(2)}, {"Edsger", nil, nil}, {"Grace", int64(1), int64(1)}, {"Lin", nil, nil}}
	for attempt := 0; attempt < 2; attempt++ {
		control, err := database.Query(plain)
		if err != nil || !reflect.DeepEqual(control.Rows, want) {
			t.Fatalf("attempt %d single-file unhinted QPP OPTIONAL MATCH rows=%#v err=%v, want %#v", attempt, control.Rows, err, want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := database.Query(prefix + hinted)
			if err != nil {
				t.Fatalf("attempt %d %sQPP OPTIONAL JOIN: %v", attempt, prefix, err)
			}
			if prefix != "EXPLAIN " && (!reflect.DeepEqual(result.Rows, control.Rows) || !reflect.DeepEqual(result.Rows, want)) {
				t.Fatalf("attempt %d %sQPP OPTIONAL JOIN rows=%#v, want ordinary rows %#v", attempt, prefix, result.Rows, control.Rows)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
				t.Fatalf("attempt %d %sQPP plan omitted the hash join or repeat operator: %v", attempt, prefix, plan)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen single-file QPP fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileOptionalHashJoinOnQuantifiedRelationshipGroupSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-group-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:SingleFileGroupStart {name: "A"})-[:SINGLE_FILE_GROUP_R]->(:SingleFileGroupMiddle {name: "B"})-[:SINGLE_FILE_GROUP_R]->(:SingleFileGroupEnd {name: "C"}),
		(:SingleFileGroupStart {name: "D"})`); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH ((x)-[r:SINGLE_FILE_GROUP_R]->(y)){1,2}
		OPTIONAL MATCH (s:SingleFileGroupStart) ((a)-[r:SINGLE_FILE_GROUP_R]->(b)){1,2}
		RETURN size(r), coalesce(s.name, "none") ORDER BY 1 DESC, 2`
	hinted := `MATCH ((x)-[r:SINGLE_FILE_GROUP_R]->(y)){1,2}
		OPTIONAL MATCH (s:SingleFileGroupStart) ((a)-[r:SINGLE_FILE_GROUP_R]->(b)){1,2} USING JOIN ON r
		RETURN size(r), coalesce(s.name, "none") ORDER BY 1 DESC, 2`
	want := [][]any{{int64(1), "A"}, {int64(2), "A"}, {int64(1), "none"}}
	for _, prefix := range []string{"", "EXPLAIN ", "PROFILE "} {
		result, err := database.Query(prefix + hinted)
		if err != nil {
			t.Fatalf("single-file %sgroup-variable JOIN: %v", prefix, err)
		}
		if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file %sgroup-variable JOIN rows = %#v; want %#v", prefix, result.Rows, want)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
			t.Fatalf("single-file %splan omitted the group hash join or repeat: %#v", prefix, plan)
		}
	}
	control, err := database.Query(plain)
	if err != nil || !reflect.DeepEqual(control.Rows, want) {
		t.Fatalf("single-file ordinary group-variable optional match = %#v, err=%v; want %#v", control.Rows, err, want)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file group-variable join: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	for _, query := range []string{plain, hinted} {
		result, err := reopened.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file group-variable join after reopen for %q = %#v, err=%v; want %#v", query, result, err, want)
		}
	}
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("single-file group-variable join damaged database integrity: %v", err)
	}
}

func TestSingleFileOptionalHashJoinOnMultipleQuantifiedGroupsSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-multi-group-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:MultiGroupFilePrefixRoot {enabled: true})-[:MULTI_GROUP_FILE_PREFIX {weight: 1}]->(:MultiGroupFilePrefixMiddle)-[:MULTI_GROUP_FILE_PREFIX_2 {weight: 1}]->(:MultiGroupFileStart {name: "matched", enabled: true})-[:MULTI_GROUP_FILE_R]->(:MultiGroupFileMiddle)-[:MULTI_GROUP_FILE_S]->(:MultiGroupFileEnd),
		(:MultiGroupFileOther {name: "unmatched"})-[:MULTI_GROUP_FILE_R]->(:MultiGroupFileMiddle)-[:MULTI_GROUP_FILE_S]->(:MultiGroupFileEnd)`); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH ((a)-[first:MULTI_GROUP_FILE_R]->(m:MultiGroupFileMiddle)-[second:MULTI_GROUP_FILE_S]->(b)){1}
		OPTIONAL MATCH (root:MultiGroupFilePrefixRoot WHERE root.enabled = true)-[prefixOne:MULTI_GROUP_FILE_PREFIX]->(:MultiGroupFilePrefixMiddle)-[prefixTwo:MULTI_GROUP_FILE_PREFIX_2 WHERE prefixTwo.weight > 0]->(s:MultiGroupFileStart WHERE s.enabled = true) ((x)-[first:MULTI_GROUP_FILE_R]->(m:MultiGroupFileMiddle)-[second:MULTI_GROUP_FILE_S]->(y)){1}
		RETURN size(first), size(second), coalesce(s.name, "none") ORDER BY 1, 2, 3`
	hinted := strings.Replace(plain, "{1}\n\t\tRETURN", "{1} USING JOIN ON m, first, second\n\t\tRETURN", 1)
	want := [][]any{{int64(1), int64(1), "matched"}, {int64(1), int64(1), "none"}}
	for _, query := range []string{plain, hinted} {
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file multi-group OPTIONAL MATCH for %q = %#v, err=%v; want %#v", query, result, err, want)
		}
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
		result, err := database.Query(prefix + hinted)
		if err != nil {
			t.Fatalf("single-file %smulti-group OPTIONAL MATCH: %v", prefix, err)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		planText := fmt.Sprint(plan)
		if !strings.Contains(planText, "NodeRightOuterHashJoin") || !strings.Contains(planText, "m, first, second") ||
			!strings.Contains(planText, "Repeat(Trail)") || !strings.Contains(planText, "MULTI_GROUP_FILE_PREFIX") ||
			!strings.Contains(planText, "MULTI_GROUP_FILE_PREFIX_2") {
			t.Fatalf("single-file %splan omitted the composite group join: %#v", prefix, plan)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file multi-group join: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	for _, query := range []string{plain, hinted} {
		result, err := reopened.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("reopened single-file multi-group rows for %q = %#v, err=%v; want %#v", query, result, err, want)
		}
	}
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("multi-group optional join damaged single-file integrity: %v", err)
	}
}

func TestSingleFileOptionalHashJoinPreservesQuantifiedShortestPathSelection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-selected-qpp-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(s:SingleFileSelectedJoinStart {name: "Ada"})-[:SINGLE_FILE_SELECTED_JOIN]->(target:SingleFileSelectedJoinTarget {name: "Target"}),
		(s)-[:SINGLE_FILE_SELECTED_JOIN]->(:SingleFileSelectedJoinMiddle {name: "Middle"})-[:SINGLE_FILE_SELECTED_JOIN]->(target),
		(:SingleFileSelectedJoinStart {name: "Lin"})`); err != nil {
		t.Fatalf("create selected-QPP fixture: %v", err)
	}
	plain := `CYPHER 25 MATCH (s:SingleFileSelectedJoinStart) OPTIONAL MATCH p = SHORTEST 1 (s) ((a)-[:SINGLE_FILE_SELECTED_JOIN]->(b:SingleFileSelectedJoinTarget|SingleFileSelectedJoinMiddle)){1,2} RETURN s.name, length(p), b[0].name ORDER BY s.name, b[0].name, length(p)`
	hinted := `CYPHER 25 MATCH (s:SingleFileSelectedJoinStart) OPTIONAL MATCH p = SHORTEST 1 (s) ((a)-[:SINGLE_FILE_SELECTED_JOIN]->(b:SingleFileSelectedJoinTarget|SingleFileSelectedJoinMiddle)){1,2} USING JOIN ON s RETURN s.name, length(p), b[0].name ORDER BY s.name, b[0].name, length(p)`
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
	for attempt := 0; attempt < 2; attempt++ {
		for _, selector := range selectors {
			plainQuery := strings.Replace(plain, "SHORTEST 1", selector.name, 1)
			hintedQuery := strings.Replace(hinted, "SHORTEST 1", selector.name, 1)
			control, err := database.Query(plainQuery)
			if err != nil || !reflect.DeepEqual(control.Rows, selector.want) {
				t.Fatalf("attempt %d unhinted %s selected QPP rows=%#v err=%v, want %#v", attempt, selector.name, control.Rows, err, selector.want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := database.Query(prefix + hintedQuery)
				if err != nil {
					t.Fatalf("attempt %d %s%s selected QPP optional JOIN: %v", attempt, prefix, selector.name, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, selector.want) {
					t.Fatalf("attempt %d %s%s selected QPP rows=%#v, want %#v", attempt, prefix, selector.name, result.Rows, selector.want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") ||
					!strings.Contains(fmt.Sprint(plan), "Repeat(Trail)") ||
					!strings.Contains(fmt.Sprint(plan), "StatefulShortestPath(All)")) {
					t.Fatalf("attempt %d %s%s selected QPP plan omitted hash join, repeat, or selector: %v", attempt, prefix, selector.name, plan)
				}
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen selected-QPP fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileAcyclicQuantifiedPathOptionalHashJoinSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-acyclic-qpp-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a:AcyclicJoin {name: "A"}), (b:AcyclicJoin {name: "B"}), (c:AcyclicJoin {name: "isolated"}),
		(a)-[:ACYCLIC_JOIN]->(b), (b)-[:ACYCLIC_JOIN]->(a)`); err != nil {
		t.Fatalf("create single-file ACYCLIC QPP fixture: %v", err)
	}
	plain := `MATCH (s:AcyclicJoin) OPTIONAL MATCH ACYCLIC (s) ((a)-[:ACYCLIC_JOIN]->(b)){1,2} RETURN s.name, size(b) ORDER BY s.name`
	hinted := `MATCH (s:AcyclicJoin) OPTIONAL MATCH ACYCLIC (s) ((a)-[:ACYCLIC_JOIN]->(b)){1,2} USING JOIN ON s RETURN s.name, size(b) ORDER BY s.name`
	want := [][]any{{"A", int64(1)}, {"B", int64(1)}, {"isolated", nil}}
	for attempt := 0; attempt < 2; attempt++ {
		control, err := database.Query(plain)
		if err != nil || !reflect.DeepEqual(control.Rows, want) {
			t.Fatalf("attempt %d unhinted single-file ACYCLIC QPP rows=%#v err=%v, want %#v", attempt, control.Rows, err, want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := database.Query(prefix + hinted)
			if err != nil {
				t.Fatalf("attempt %d %sACYCLIC QPP JOIN: %v", attempt, prefix, err)
			}
			if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("attempt %d %sACYCLIC QPP JOIN rows=%#v, want %#v", attempt, prefix, result.Rows, want)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
				t.Fatalf("attempt %d %sACYCLIC QPP plan omitted hash join or repeat operator: %v", attempt, prefix, plan)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen single-file ACYCLIC QPP fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileTrailAndWalkQuantifiedOptionalHashJoinsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-trail-walk-qpp-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a:TrailWalkJoin {name: 'A'}), (b:TrailWalkJoin {name: 'B'}), (c:TrailWalkJoin {name: 'isolated'}),
		(a)-[:TRAIL_WALK_JOIN]->(b), (b)-[:TRAIL_WALK_JOIN]->(a)`); err != nil {
		t.Fatalf("create TRAIL/WALK single-file fixture: %v", err)
	}
	want := [][]any{{"A", int64(1)}, {"A", int64(2)}, {"B", int64(1)}, {"B", int64(2)}, {"isolated", nil}}
	for attempt := 0; attempt < 2; attempt++ {
		for _, mode := range []string{"TRAIL", "WALK"} {
			plain := fmt.Sprintf(`MATCH (s:TrailWalkJoin) OPTIONAL MATCH %s (s) ((a)-[:TRAIL_WALK_JOIN]->(b)){1,2} RETURN s.name, size(b) ORDER BY s.name, size(b)`, mode)
			hinted := fmt.Sprintf(`MATCH (s:TrailWalkJoin) OPTIONAL MATCH %s (s) ((a)-[:TRAIL_WALK_JOIN]->(b)){1,2} USING JOIN ON s RETURN s.name, size(b) ORDER BY s.name, size(b)`, mode)
			control, err := database.Query(plain)
			if err != nil || !reflect.DeepEqual(control.Rows, want) {
				t.Fatalf("attempt %d unhinted %s single-file QPP rows=%#v err=%v, want %#v", attempt, mode, control.Rows, err, want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := database.Query(prefix + hinted)
				if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
					t.Fatalf("attempt %d %s%s single-file JOIN rows=%#v err=%v, want %#v", attempt, prefix, mode, result.Rows, err, want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
					t.Fatalf("attempt %d %s%s single-file plan omitted hash join/repeat: %#v", attempt, prefix, mode, plan)
				}
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen TRAIL/WALK single-file fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileAcyclicFixedPathOptionalHashJoinSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-acyclic-fixed-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a:FixedAcyclicJoin {name: "A"}), (b:FixedAcyclicJoin {name: "B"}), (c:FixedAcyclicJoin {name: "C"}),
		(a)-[:FIXED_ACYCLIC_JOIN]->(b), (b)-[:FIXED_ACYCLIC_JOIN]->(a), (b)-[:FIXED_ACYCLIC_JOIN]->(c)`); err != nil {
		t.Fatalf("create fixed-path ACYCLIC single-file fixture: %v", err)
	}
	plain := `MATCH (s:FixedAcyclicJoin) OPTIONAL MATCH ACYCLIC (s)-[:FIXED_ACYCLIC_JOIN]->(m)-[:FIXED_ACYCLIC_JOIN]->(e) RETURN s.name, e.name ORDER BY s.name, e.name`
	hinted := `MATCH (s:FixedAcyclicJoin) OPTIONAL MATCH ACYCLIC (s)-[:FIXED_ACYCLIC_JOIN]->(m)-[:FIXED_ACYCLIC_JOIN]->(e) USING JOIN ON s RETURN s.name, e.name ORDER BY s.name, e.name`
	want := [][]any{{"A", "C"}, {"B", nil}, {"C", nil}}
	for attempt := 0; attempt < 2; attempt++ {
		control, err := database.Query(plain)
		if err != nil || !reflect.DeepEqual(control.Rows, want) {
			t.Fatalf("attempt %d unhinted single-file fixed ACYCLIC path rows=%#v err=%v, want %#v", attempt, control.Rows, err, want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := database.Query(prefix + hinted)
			if err != nil {
				t.Fatalf("attempt %d %sfixed ACYCLIC JOIN: %v", attempt, prefix, err)
			}
			if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("attempt %d %sfixed ACYCLIC JOIN rows=%#v, want %#v", attempt, prefix, result.Rows, want)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && !strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") {
				t.Fatalf("attempt %d %sfixed ACYCLIC plan omitted hash join: %v", attempt, prefix, plan)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen fixed-path ACYCLIC fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileProfileSupportsMultiHopQuantifiedPathOptionalHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-qpp-multihop-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(s:QPPMultiStart {name: "matched"})-[:QPP_MULTI_FIRST]->(:QPPMultiMiddle)-[:QPP_MULTI_SECOND]->(:QPPMultiEnd),
		(:QPPMultiStart {name: "unmatched"})`); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (s:QPPMultiStart) OPTIONAL MATCH (s) ((a)-[:QPP_MULTI_FIRST]->(m)-[:QPP_MULTI_SECOND]->(b:QPPMultiEnd)){1} RETURN s.name, size(m), size(b) ORDER BY s.name`
	hinted := `MATCH (s:QPPMultiStart) OPTIONAL MATCH (s) ((a)-[:QPP_MULTI_FIRST]->(m)-[:QPP_MULTI_SECOND]->(b:QPPMultiEnd)){1} USING JOIN ON s RETURN s.name, size(m), size(b) ORDER BY s.name`
	want := [][]any{{"matched", int64(1), int64(1)}, {"unmatched", nil, nil}}
	for attempt := 0; attempt < 2; attempt++ {
		control, err := database.Query(plain)
		if err != nil || !reflect.DeepEqual(control.Rows, want) {
			t.Fatalf("attempt %d single-file ordinary multi-hop QPP rows=%#v err=%v, want %#v", attempt, control.Rows, err, want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := database.Query(prefix + hinted)
			if err != nil || prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("attempt %d %smulti-hop QPP JOIN rows=%#v err=%v, want %#v", attempt, prefix, result.Rows, err, want)
			}
			plan := result.Plan
			if prefix == "PROFILE " {
				plan = result.Profile
			}
			if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
				t.Fatalf("attempt %d %smulti-hop QPP plan omitted hash join or repeat: %v", attempt, prefix, plan)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen single-file multi-hop QPP fixture: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileProfileSupportsMultiHopQuantifiedPathJoinPrefixAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-qpp-prefix-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(s:QPPPrefixStart {name: "Ada"})-[:QPP_PREFIX]->(a:QPPAnchor {name: "A"})-[:QPP_REPEAT]->(:QPPNode {name: "B"})-[:QPP_REPEAT]->(:QPPNode {name: "C"}),
		(:QPPPrefixStart {name: "Lin"}),
		(:QPPAnchor {name: "Lonely"})`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, left, joinVariable string
		want                     [][]any
	}{
		{
			name:         "first scalar-prefix node",
			left:         `MATCH (s:QPPPrefixStart)`,
			joinVariable: "s",
			want: [][]any{
				{"Ada", "A", int64(1)}, {"Ada", "A", int64(2)}, {"Lin", nil, nil},
			},
		},
		{
			name:         "terminal scalar-prefix node",
			left:         `MATCH (a:QPPAnchor)`,
			joinVariable: "a",
			want: [][]any{
				{"Ada", "A", int64(1)}, {"Ada", "A", int64(2)}, {nil, "Lonely", nil},
			},
		},
	}
	for attempt := 0; attempt < 2; attempt++ {
		for _, test := range cases {
			plain := test.left + ` OPTIONAL MATCH (s:QPPPrefixStart)-[:QPP_PREFIX]->(a:QPPAnchor) ((x)-[:QPP_REPEAT]->(y:QPPNode)){1,2} RETURN s.name, a.name, size(y) ORDER BY 1, 2, 3`
			hinted := test.left + ` OPTIONAL MATCH (s:QPPPrefixStart)-[:QPP_PREFIX]->(a:QPPAnchor) ((x)-[:QPP_REPEAT]->(y:QPPNode)){1,2} USING JOIN ON ` + test.joinVariable + ` RETURN s.name, a.name, size(y) ORDER BY 1, 2, 3`
			control, err := database.Query(plain)
			if err != nil || !reflect.DeepEqual(control.Rows, test.want) {
				t.Fatalf("attempt %d %s unhinted rows=%#v err=%v, want %#v", attempt, test.name, control.Rows, err, test.want)
			}
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := database.Query(prefix + hinted)
				if err != nil {
					t.Fatalf("attempt %d %s %sJOIN: %v", attempt, test.name, prefix, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("attempt %d %s %sJOIN rows=%#v, want %#v", attempt, test.name, prefix, result.Rows, test.want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), "Repeat(Trail)")) {
					t.Fatalf("attempt %d %s %splan omitted hash join/repeat: %#v", attempt, test.name, prefix, plan)
				}
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen QPP scalar-prefix file: %v", err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileProfileSupportsRepeatedNodeCycleHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-cycle-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a:CycleStart {name: "loop"}),
		(b:CycleMid {name: "middle"}),
		(open:CycleStart {name: "open"}),
		(a)-[:CYCLE_R]->(b),
		(b)-[:CYCLE_S]->(a)`); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:CycleStart)
		OPTIONAL MATCH p=(a)-[:CYCLE_R]->(b:CycleMid)-[:CYCLE_S]->(a)
		USING JOIN ON a
		RETURN a.name, b.name, p IS NULL, length(p) ORDER BY a.name`
	want := [][]any{{"loop", "middle", false, int64(2)}, {"open", nil, true, nil}}
	for attempt := 0; attempt < 2; attempt++ {
		for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
			result, err := database.Query(prefix + query)
			if err != nil {
				t.Fatalf("attempt %d %srepeated-node JOIN: %v", attempt, prefix, err)
			}
			if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("attempt %d %srepeated-node JOIN rows=%#v, want %#v", attempt, prefix, result.Rows, want)
			}
			if prefix == "EXPLAIN " && !strings.Contains(fmt.Sprint(result.Plan), "NodeRightOuterHashJoin") {
				t.Fatalf("EXPLAIN omitted repeated-node hash join: %v", result.Plan)
			}
			if prefix == "PROFILE " && !strings.Contains(fmt.Sprint(result.Profile), "NodeRightOuterHashJoin") {
				t.Fatalf("PROFILE omitted repeated-node hash join: %v", result.Profile)
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileOptionalHashJoinSupportsStaticLabelExpressions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-label-expression-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a:JoinExprA:JoinExprShared {name: "both"}),
		(b:JoinExprA {name: "a-only"}),
		(c:JoinExprB {name: "b-only"}),
		(d:JoinExprOther {name: "other"}),
		(a)-[:JOIN_EXPR_R]->(:JoinExprTarget {name: "matched"}),
		(source:JoinExprSource {name: "source"}),
		(:JoinExprSource {name: "unmatched"}),
		(source)-[:JOIN_EXPR_S]->(b)`); err != nil {
		t.Fatal(err)
	}
	queries := []struct {
		name, query, operator string
		want                  [][]any
	}{
		{name: "union", query: `MATCH (a:JoinExprA|JoinExprB) OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name`, operator: "UnionNodeByLabelsScan", want: [][]any{{"a-only", nil}, {"b-only", nil}, {"both", "matched"}}},
		{name: "subtraction", query: `MATCH (a:JoinExprA&!JoinExprShared) OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name`, operator: "SubtractionNodeByLabelsScan", want: [][]any{{"a-only", nil}}},
		{name: "standalone negation", query: `MATCH (a:!JoinExprB) OPTIONAL MATCH (a)-[:JOIN_EXPR_R]->(b:JoinExprTarget) USING JOIN ON a RETURN count(a), count(b)`, operator: "AllNodesScan", want: [][]any{{int64(6), int64(1)}}},
		{name: "non-anchor union", query: `MATCH (a:JoinExprSource) OPTIONAL MATCH (a)-[:JOIN_EXPR_S]->(b:JoinExprA|JoinExprB) USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name`, operator: "NodeRightOuterHashJoin", want: [][]any{{"source", "a-only"}, {"unmatched", nil}}},
	}
	for attempt := 0; attempt < 2; attempt++ {
		for _, test := range queries {
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := database.Query(prefix + test.query)
				if err != nil {
					t.Fatalf("attempt %d %s%s-label JOIN: %v", attempt, prefix, test.name, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("attempt %d %s%s-label JOIN rows=%#v, want %#v", attempt, prefix, test.name, result.Rows, test.want)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				if prefix != "" && (!strings.Contains(fmt.Sprint(plan), "NodeRightOuterHashJoin") || !strings.Contains(fmt.Sprint(plan), test.operator)) {
					t.Fatalf("%s omitted hash-join or %s: %v", prefix, test.operator, plan)
				}
			}
		}
		if attempt == 0 {
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = OpenSingleFile(path)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileOptionalHashJoinUsesCompositeKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-composite-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(a1:JoinPairA {id: 1}), (a2:JoinPairA {id: 2}),
		(b1:JoinPairB {id: 1}), (b2:JoinPairB {id: 2}), (b3:JoinPairB {id: 3}),
		(x1:JoinPairX {id: 11}), (x2:JoinPairX {id: 22}),
		(a1)-[:JOIN_PAIR_R]->(x1)-[:JOIN_PAIR_S]->(b1),
		(a1)-[:JOIN_PAIR_R]->(x2)-[:JOIN_PAIR_S]->(b2),
		(a2)-[:JOIN_PAIR_R]->(x2)-[:JOIN_PAIR_S]->(b2)`); err != nil {
		t.Fatal(err)
	}
	plain := `MATCH (a:JoinPairA), (b:JoinPairB)
		OPTIONAL MATCH (a:JoinPairA)-[:JOIN_PAIR_R]->(x:JoinPairX)-[:JOIN_PAIR_S]->(b:JoinPairB)
		RETURN a.id, b.id, x.id ORDER BY a.id, b.id, x.id`
	hintedQueries := []struct {
		query   string
		details string
	}{
		{query: strings.Replace(plain, `RETURN`, `USING JOIN ON a, b RETURN`, 1), details: "a, b"},
		{query: strings.Replace(plain, `RETURN`, `USING JOIN ON b, a RETURN`, 1), details: "b, a"},
	}
	findJoin := func(root any) map[string]any {
		var visit func(any) map[string]any
		visit = func(value any) map[string]any {
			planNode, ok := value.(map[string]any)
			if !ok {
				return nil
			}
			if planNode["operatorType"] == "NodeRightOuterHashJoin" {
				return planNode
			}
			children, _ := planNode["children"].([]any)
			for _, child := range children {
				if found := visit(child); found != nil {
					return found
				}
			}
			return nil
		}
		return visit(root)
	}
	want := [][]any{
		{int64(1), int64(1), int64(11)},
		{int64(1), int64(2), int64(22)},
		{int64(1), int64(2), int64(22)},
		{int64(1), int64(3), nil},
		{int64(2), int64(1), nil},
		{int64(2), int64(2), int64(22)},
		{int64(2), int64(2), int64(22)},
		{int64(2), int64(3), nil},
	}
	queries := []string{plain, hintedQueries[0].query, hintedQueries[1].query}
	for _, query := range queries {
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("optional multi-key join rows for %q = %#v, want %#v; err=%v", query, result.Rows, want, err)
		}
	}
	for _, test := range hintedQueries {
		explained, err := database.Query(`EXPLAIN ` + test.query)
		if err != nil {
			t.Fatal(err)
		}
		join := findJoin(explained.Plan)
		if join == nil || join["args"].(map[string]any)["Details"] != test.details {
			t.Fatalf("EXPLAIN did not retain hash-join keys %q: %#v", test.details, explained.Plan)
		}
		profiled, err := database.Query(`PROFILE ` + test.query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
			t.Fatalf("PROFILE multi-key join %q rows = %#v, err=%v", test.details, profiled.Rows, err)
		}
		join = findJoin(profiled.Profile)
		if join == nil || join["args"].(map[string]any)["Details"] != test.details {
			t.Fatalf("PROFILE did not retain hash-join keys %q: %#v", test.details, profiled.Profile)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	for _, test := range hintedQueries {
		profiled, err := database.Query(`PROFILE ` + test.query)
		if err != nil || !reflect.DeepEqual(profiled.Rows, want) || findJoin(profiled.Profile) == nil {
			t.Fatalf("reopened single-file multi-key hash join %q = %#v, err=%v", test.details, profiled.Rows, err)
		}
	}
}

func TestSingleFileProfileOptionalHashJoinFromBoundTerminalSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-hash-join-terminal.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:JoinReverseScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinReversePaper)-[:JOIN_ABOUT]->(:JoinReverseTopic {name: "Computing"}),
		(:JoinReverseTopic {name: "Unmatched"})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (t:JoinReverseTopic)
		OPTIONAL MATCH (s:JoinReverseScientist)-[:JOIN_AUTHORED]->(p:JoinReversePaper)-[:JOIN_ABOUT]->(t:JoinReverseTopic)
		USING JOIN ON t
		RETURN t.name, s.name, p IS NULL ORDER BY t.name`
	want := [][]any{{"Computing", "Ada", false}, {"Unmatched", nil, true}}
	check := func() {
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file terminal OPTIONAL JOIN rows=%#v want=%#v err=%v", result.Rows, want, err)
		}
		profile := fmt.Sprint(result.Profile)
		if !strings.Contains(profile, "NodeRightOuterHashJoin") || !strings.Contains(profile, "DirectedRelationshipTypeScan") || !strings.Contains(profile, "JOIN_ABOUT") {
			t.Fatalf("single-file terminal OPTIONAL JOIN profile does not show the measured selective relationship-scan branch: %s", profile)
		}
	}
	check()
	if _, err := database.Query("EXPLAIN " + strings.TrimPrefix(query, "PROFILE ")); err != nil {
		t.Fatalf("single-file terminal OPTIONAL JOIN EXPLAIN: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileOptionalHashJoinOnInteriorBoundNodeSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-hash-join-interior.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:JoinInteriorScientist {name: "Ada"})-[:JOIN_AUTHORED]->(:JoinInteriorPaper {title: "Logic"})-[:JOIN_ABOUT]->(:JoinInteriorTopic {name: "Computing"}),
		(:JoinInteriorScientist {name: "Grace"})-[:JOIN_AUTHORED]->(:JoinInteriorPaper {title: "Compiler"})-[:JOIN_ABOUT]->(:JoinInteriorTopic {name: "Language"}),
		(:JoinInteriorPaper {title: "Unmatched"})`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (p:JoinInteriorPaper)
		OPTIONAL MATCH (s:JoinInteriorScientist)-[:JOIN_AUTHORED]->(p:JoinInteriorPaper)-[:JOIN_ABOUT]->(t:JoinInteriorTopic)
		USING JOIN ON p
		RETURN p.title, s.name, t.name ORDER BY p.title`
	want := [][]any{{"Compiler", "Grace", "Language"}, {"Logic", "Ada", "Computing"}, {"Unmatched", nil, nil}}
	check := func() {
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file interior OPTIONAL JOIN rows=%#v want=%#v err=%v", result.Rows, want, err)
		}
		profile := fmt.Sprint(result.Profile)
		if !strings.Contains(profile, "NodeRightOuterHashJoin") || !strings.Contains(profile, "DirectedRelationshipTypeScan") || strings.Count(profile, "Expand(All)") != 1 {
			t.Fatalf("single-file interior OPTIONAL JOIN profile omitted the selective scan and suffix expansion: %s", profile)
		}
	}
	check()
	if _, err := database.Query("EXPLAIN " + strings.TrimPrefix(query, "PROFILE ")); err != nil {
		t.Fatalf("single-file interior OPTIONAL JOIN EXPLAIN: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileOptionalMultiInteriorAnchorProfileMeasuresExecutedWorkAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-multi-interior-profile.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	setup := []string{
		`CREATE (:PlannerMultiInteriorRoot), (:PlannerMultiInteriorPerson {age: 20}), (:PlannerMultiInteriorPerson {age: 30}), (:PlannerMultiInteriorPerson {age: 40}), (:PlannerMultiInteriorPerson {age: 25})`,
		`MATCH (a:PlannerMultiInteriorPerson) CREATE (a)-[:PlannerMultiInteriorM]->(:PlannerMultiInteriorCompanion)`,
		`MATCH (a:PlannerMultiInteriorPerson), (root:PlannerMultiInteriorRoot) WHERE a.age IN [20, 30, 40] CREATE (root)-[:PlannerMultiInteriorS]->(a)`,
		`MATCH (a:PlannerMultiInteriorPerson)-[:PlannerMultiInteriorM]->(b) WHERE a.age IN [20, 30, 40] CREATE (b)-[:PlannerMultiInteriorR]->(:PlannerMultiInteriorTarget), (b)-[:PlannerMultiInteriorR]->(:PlannerMultiInteriorTarget)`,
		`CREATE RANGE INDEX planner_multi_interior_age FOR (a:PlannerMultiInteriorPerson) ON (a.age)`,
	}
	for _, query := range setup {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("setup single-file OPTIONAL PROFILE fixture with %q: %v", query, err)
		}
	}
	query := `MATCH (a:PlannerMultiInteriorPerson) WHERE a.age >= 20 MATCH (a)-[:PlannerMultiInteriorM]->(b) WITH a,b ORDER BY a.age LIMIT 100 OPTIONAL MATCH (:PlannerMultiInteriorRoot)-[:PlannerMultiInteriorS]->(a)-[:PlannerMultiInteriorM]->(b)-[:PlannerMultiInteriorR]->(:PlannerMultiInteriorTarget) RETURN a.age ORDER BY a.age`
	want := [][]any{{int64(20)}, {int64(20)}, {int64(25)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}}
	coldProfile, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(coldProfile.Rows, want) || len(coldProfile.OperatorMeasurements) != 5 || len(coldProfile.OperatorMeasurements[3].MatchPatternHits) != 1 {
		t.Fatalf("single-file cold OPTIONAL interior-anchor PROFILE rows=%#v measurements=%#v err=%v", coldProfile.Rows, coldProfile.OperatorMeasurements, err)
	}
	coldExpansions := coldProfile.OperatorMeasurements[3].MatchPatternHits[0].RelationshipExpansions
	wantColdExpansions := map[int]cypher.RelationshipExpansionMeasurement{
		1: {Rows: 3, DBHits: 9, CandidateRelationships: 3, InputRows: 4, InputRowsConsumed: 4, DistinctInputNodes: 4, DistinctExpansionEndpoints: 3, RelationshipGroupProbes: 4, DistinctInputNodesWithPriorRelationshipGroups: 4, MatchedInputRows: 3, EndpointLabelHits: 3, EndpointNodeRecordHits: 3, AdjacencyReads: 11},
		3: {Rows: 6, DBHits: 12, CandidateRelationships: 6, InputRows: 6, InputRowsConsumed: 6, DistinctInputNodes: 6, DistinctExpansionEndpoints: 6, DistinctBoundPairs: 3, DistinctBoundPairRelations: 3, MatchedInputRows: 6},
		5: {Rows: 6, DBHits: 18, CandidateRelationships: 6, InputRows: 3, InputRowsConsumed: 3, DistinctInputNodes: 3, DistinctExpansionEndpoints: 6, RelationshipGroupProbes: 3, DistinctInputNodesWithPriorRelationshipGroups: 3, MatchedInputRows: 3, EndpointLabelHits: 6, EndpointNodeRecordHits: 6, AdjacencyReads: 12},
	}
	if !reflect.DeepEqual(coldExpansions, wantColdExpansions) {
		t.Fatalf("single-file cold OPTIONAL interior-anchor segment measurements=%#v want=%#v", coldExpansions, wantColdExpansions)
	}
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil || strings.Contains(fmt.Sprint(explained.Plan), "Sort") {
		t.Fatalf("single-file OPTIONAL interior-anchor plan=%s err=%v", fmt.Sprint(explained.Plan), err)
	}
	profiled, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
		t.Fatalf("single-file OPTIONAL interior-anchor rows=%#v want=%#v err=%v", profiled.Rows, want, err)
	}
	if len(profiled.OperatorMeasurements) != 5 || len(profiled.OperatorMeasurements[3].MatchPatternHits) != 1 {
		t.Fatalf("single-file OPTIONAL interior-anchor PROFILE measurements=%#v", profiled.OperatorMeasurements)
	}
	gotExpansions := profiled.OperatorMeasurements[3].MatchPatternHits[0].RelationshipExpansions
	wantExpansions := map[int]cypher.RelationshipExpansionMeasurement{
		1: {Rows: 3, DBHits: 9, CandidateRelationships: 3, InputRows: 4, InputRowsConsumed: 4, DistinctInputNodes: 4, DistinctExpansionEndpoints: 3, RelationshipGroupProbes: 4, DistinctInputNodesWithPriorRelationshipGroups: 4, MatchedInputRows: 3, EndpointLabelHits: 3, EndpointNodeRecordHits: 3, AdjacencyReads: 11},
		3: {Rows: 6, DBHits: 12, CandidateRelationships: 6, InputRows: 6, InputRowsConsumed: 6, DistinctInputNodes: 6, DistinctExpansionEndpoints: 6, DistinctBoundPairs: 3, DistinctBoundPairRelations: 3, MatchedInputRows: 6},
		5: {Rows: 6, DBHits: 18, CandidateRelationships: 6, InputRows: 3, InputRowsConsumed: 3, DistinctInputNodes: 3, DistinctExpansionEndpoints: 6, RelationshipGroupProbes: 3, DistinctInputNodesWithPriorRelationshipGroups: 3, MatchedInputRows: 3, EndpointLabelHits: 6, EndpointNodeRecordHits: 6, AdjacencyReads: 12},
	}
	if !reflect.DeepEqual(gotExpansions, wantExpansions) {
		t.Fatalf("single-file OPTIONAL interior-anchor segment measurements=%#v want=%#v", gotExpansions, wantExpansions)
	}
	namedPathQuery := strings.Replace(query, "OPTIONAL MATCH (:", "OPTIONAL MATCH path=(:", 1)
	namedPathQuery = strings.Replace(namedPathQuery, " RETURN a.age ORDER BY a.age", " RETURN a.age, length(path) ORDER BY a.age", 1)
	namedPathWant := [][]any{{int64(20), int64(3)}, {int64(20), int64(3)}, {int64(25), nil},
		{int64(30), int64(3)}, {int64(30), int64(3)}, {int64(40), int64(3)}, {int64(40), int64(3)}}
	namedExplained, err := database.Query("EXPLAIN " + namedPathQuery)
	if err != nil || strings.Contains(fmt.Sprint(namedExplained.Plan), "Sort") || !strings.Contains(fmt.Sprint(namedExplained.Plan), "Apply") {
		t.Fatalf("single-file OPTIONAL named-path plan=%s err=%v", fmt.Sprint(namedExplained.Plan), err)
	}
	countPlanOperator := func(root any, operator string) int {
		var count func(any) int
		count = func(current any) int {
			node, ok := current.(map[string]any)
			if !ok {
				return 0
			}
			matches := 0
			if node["operatorType"] == operator {
				matches++
			}
			children, _ := node["children"].([]any)
			for _, child := range children {
				matches += count(child)
			}
			return matches
		}
		return count(root)
	}
	if got := countPlanOperator(namedExplained.Plan, "Projection"); got != 1 {
		t.Fatalf("single-file OPTIONAL named-path EXPLAIN has %d Projection operators, want one combined output projection: %s", got, fmt.Sprint(namedExplained.Plan))
	}
	namedProfile, err := database.Query("PROFILE " + namedPathQuery)
	if err != nil || !reflect.DeepEqual(namedProfile.Rows, namedPathWant) || len(namedProfile.OperatorMeasurements) != 5 ||
		!reflect.DeepEqual(namedProfile.OperatorMeasurements[3].MatchPatternHits, profiled.OperatorMeasurements[3].MatchPatternHits) {
		t.Fatalf("single-file OPTIONAL named-path rows=%#v measurements=%#v want=%#v; err=%v",
			namedProfile.Rows, namedProfile.OperatorMeasurements, namedPathWant, err)
	}
	if got := countPlanOperator(namedProfile.Profile, "Projection"); got != 1 {
		t.Fatalf("single-file OPTIONAL named-path PROFILE has %d Projection operators, want one combined output projection: %s", got, fmt.Sprint(namedProfile.Profile))
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	reopened, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(reopened.Rows, want) || len(reopened.OperatorMeasurements) != 5 ||
		!reflect.DeepEqual(reopened.OperatorMeasurements[3].MatchPatternHits, coldProfile.OperatorMeasurements[3].MatchPatternHits) ||
		reopened.OperatorMeasurements[3].Rows != coldProfile.OperatorMeasurements[3].Rows ||
		reopened.OperatorMeasurements[3].DBHits != coldProfile.OperatorMeasurements[3].DBHits {
		t.Fatalf("single-file OPTIONAL interior-anchor PROFILE after reopen rows=%#v measurements=%#v err=%v", reopened.Rows, reopened.OperatorMeasurements, err)
	}
	if _, err := database.Query("EXPLAIN " + query); err != nil {
		t.Fatalf("single-file OPTIONAL interior-anchor EXPLAIN after reopen: %v", err)
	}
	reopenedWarm, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(reopenedWarm.OperatorMeasurements[3].MatchPatternHits, profiled.OperatorMeasurements[3].MatchPatternHits) {
		t.Fatalf("single-file OPTIONAL interior-anchor warmed PROFILE after reopen measurements=%#v err=%v", reopenedWarm.OperatorMeasurements, err)
	}
	if _, err := database.Query("EXPLAIN " + namedPathQuery); err != nil {
		t.Fatalf("single-file OPTIONAL named-path EXPLAIN after reopen: %v", err)
	}
	reopenedNamed, err := database.Query("PROFILE " + namedPathQuery)
	if err != nil || !reflect.DeepEqual(reopenedNamed.Rows, namedPathWant) || len(reopenedNamed.OperatorMeasurements) != 5 ||
		!reflect.DeepEqual(reopenedNamed.OperatorMeasurements[3].MatchPatternHits, namedProfile.OperatorMeasurements[3].MatchPatternHits) {
		t.Fatalf("single-file OPTIONAL named-path PROFILE after reopen rows=%#v measurements=%#v err=%v",
			reopenedNamed.Rows, reopenedNamed.OperatorMeasurements, err)
	}
}

func TestSingleFileThreeAnchorRangeAndBoundExpansionProfileCounters(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "three-anchor-range-profile.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck

	setup := []string{
		`CREATE RANGE INDEX person_age_profile FOR (a:ProfilePerson) ON (a.age)`,
		`CREATE (:ProfileRoot), (:ProfilePerson {age: 40}), (:ProfilePerson {age: 20}), (:ProfilePerson {age: 30}), (:ProfilePerson {age: 25})`,
		`MATCH (a:ProfilePerson), (root:ProfileRoot) WHERE a.age IN [20, 30, 40] CREATE (root)-[:ProfileS]->(a)`,
		`MATCH (a:ProfilePerson) WHERE a.age < 100 CREATE (a)-[:ProfileM]->(:ProfileCompanion)`,
		`MATCH (a:ProfilePerson)-[:ProfileM]->(b:ProfileCompanion) WHERE a.age IN [20, 30, 40] CREATE (b)-[:ProfileR]->(:ProfileTarget), (b)-[:ProfileR]->(:ProfileTarget)`,
		`MATCH (target:ProfileTarget) CREATE (target)-[:ProfileSinkEdge]->(:ProfileSink)`,
	}
	for _, statement := range setup {
		if _, err := database.Query(statement); err != nil {
			t.Fatalf("create three-anchor profile fixture with %q: %v", statement, err)
		}
	}
	if _, err := database.Query(`CALL db.awaitIndexes(30000)`); err != nil {
		t.Fatal(err)
	}
	query := `PROFILE MATCH (a:ProfilePerson) WHERE a.age >= 20 MATCH (a)-[:ProfileM]->(b) MATCH (b)-[:ProfileR]->(c:ProfileTarget) ` +
		`WITH a,b,c ORDER BY a.age LIMIT 100 MATCH (:ProfileRoot)-[:ProfileS]->(a)-[:ProfileM]->(b)-[:ProfileR]->(c)-[:ProfileSinkEdge]->(:ProfileSink) RETURN a.age ORDER BY a.age`
	profiled, err := database.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	wantRows := [][]any{{int64(20)}, {int64(20)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}}
	if !reflect.DeepEqual(profiled.Rows, wantRows) {
		t.Fatalf("three-anchor single-file PROFILE rows=%#v want=%#v", profiled.Rows, wantRows)
	}
	var rangeSeek, boundRExpansion map[string]any
	var findOperators func(map[string]any)
	findOperators = func(operator map[string]any) {
		if operator == nil {
			return
		}
		args, _ := operator["args"].(map[string]any)
		details, _ := args["Details"].(string)
		switch {
		case operator["operatorType"] == "NodeIndexSeekByRange":
			rangeSeek = operator
		case operator["operatorType"] == "Expand(All)" && strings.Contains(details, "(b)-[:ProfileR]->(c)"):
			boundRExpansion = operator
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				findOperators(nested)
			}
		}
	}
	findOperators(profiled.Profile)
	if rangeSeek == nil || rangeSeek["rows"] != int64(4) || rangeSeek["dbHits"] != int64(5) {
		t.Errorf("range seek PROFILE=%#v; want 4 rows/5 dbHits", rangeSeek)
	}
	if boundRExpansion == nil || boundRExpansion["rows"] != int64(6) || boundRExpansion["dbHits"] != int64(14) {
		t.Errorf("bound R expansion PROFILE=%#v; want 6 rows/14 dbHits", boundRExpansion)
	}
}

func TestSingleFileOptionalInteriorAnchorPreservesBranchVariablesAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-interior-branch-variables.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (root:BranchRoot {name: "root"}), (a:BranchA {name: "matched"}), (b:BranchB), (target:BranchTarget {name: "target"}), (root)-[:BRANCH_S]->(a)-[:BRANCH_M]->(b)-[:BRANCH_R]->(target), (unmatched:BranchA {name: "unmatched"})-[:BRANCH_M]->(:BranchB)`); err != nil {
		t.Fatalf("create single-file optional interior fixture: %v", err)
	}
	query := `MATCH (a:BranchA)-[:BRANCH_M]->(b:BranchB) OPTIONAL MATCH (root:BranchRoot)-[branchS:BRANCH_S]->(a)-[:BRANCH_M]->(b)-[:BRANCH_R]->(target:BranchTarget) RETURN a.name, root.name, type(branchS), target.name ORDER BY a.name`
	want := [][]any{{"matched", "root", "BRANCH_S", "target"}, {"unmatched", nil, nil, nil}}
	result, err := database.Query(query)
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file optional interior variables = %#v, want %#v; err=%v", result.Rows, want, err)
	}
	profile, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(profile.Rows, want) {
		t.Fatalf("profile single-file optional interior variable query = %#v, want %#v; err=%v", profile.Rows, want, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file optional interior fixture: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	reopenedResult, err := reopened.Query(query)
	if err != nil || !reflect.DeepEqual(reopenedResult.Rows, want) {
		t.Fatalf("reopened single-file optional interior variables = %#v, want %#v; err=%v", reopenedResult.Rows, want, err)
	}
}

func TestSingleFileFixedPathJoinHintExecutesAndProfilesHashJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixed-path-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:FixedJoinStart {name: "Ada"})-[:FIXED_JOIN_FIRST]->(:FixedJoinMiddle {name: "logic"})-[:FIXED_JOIN_SECOND]->(:FixedJoinEnd {name: "proof"}),
		(:FixedJoinStart {name: "Grace"})-[:FIXED_JOIN_FIRST]->(:FixedJoinMiddle {name: "compilers"})-[:FIXED_JOIN_SECOND]->(:FixedJoinEnd {name: "machines"}),
		(:FixedJoinStart {name: "Edsger"})`); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (s:FixedJoinStart)-[:FIXED_JOIN_FIRST]->(m:FixedJoinMiddle)-[:FIXED_JOIN_SECOND]->(e:FixedJoinEnd)
		USING JOIN ON m
		RETURN s.name, m.name, e.name ORDER BY s.name`
	want := [][]any{{"Ada", "logic", "proof"}, {"Grace", "compilers", "machines"}}
	plainQuery := strings.Replace(query, "\n\t\tUSING JOIN ON m", "", 1)
	plain, err := database.Query(plainQuery)
	if err != nil || !reflect.DeepEqual(plain.Rows, want) {
		t.Fatalf("unhinted two-hop control = %#v, want %#v; err=%v", plain.Rows, want, err)
	}
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("EXPLAIN fixed-path JOIN: %v", err)
	}
	plan := fmt.Sprint(explained.Plan)
	if !strings.Contains(plan, "NodeHashJoin") || strings.Count(plan, "Expand(All)") != 2 {
		t.Fatalf("EXPLAIN did not expose the fixed-path hash join branches: %s", plan)
	}
	profiled, err := database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(profiled.Rows, want) {
		t.Fatalf("PROFILE fixed-path JOIN rows = %#v, want %#v; err=%v", profiled.Rows, want, err)
	}
	profile := fmt.Sprint(profiled.Profile)
	if !strings.Contains(profile, "NodeHashJoin") || strings.Count(profile, "Expand(All)") != 2 || strings.Count(profile, "NodeByLabelScan") < 2 {
		t.Fatalf("PROFILE did not measure both fixed-path hash-join branches: %s", profile)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	profiled, err = database.Query("PROFILE " + query)
	if err != nil || !reflect.DeepEqual(profiled.Rows, want) || !strings.Contains(fmt.Sprint(profiled.Profile), "NodeHashJoin") {
		t.Fatalf("single-file fixed-path JOIN after reopen = %#v, profile=%#v, err=%v", profiled.Rows, profiled.Profile, err)
	}
	if _, err := database.Query(`CREATE
		(:DeepFixedJoinStart {name: "Ada"})-[:DEEP_FIXED_FIRST]->(:DeepFixedJoinAnchor {name: "logic"})-[:DEEP_FIXED_SECOND]->(:DeepFixedJoinMiddle {name: "proof"})-[:DEEP_FIXED_THIRD]->(:DeepFixedJoinEnd {name: "theorem"}),
		(:DeepFixedJoinStart {name: "Grace"})-[:DEEP_FIXED_FIRST]->(:DeepFixedJoinAnchor {name: "compilers"})-[:DEEP_FIXED_SECOND]->(:DeepFixedJoinMiddle {name: "parsing"})-[:DEEP_FIXED_THIRD]->(:DeepFixedJoinEnd {name: "language"})`); err != nil {
		t.Fatal(err)
	}
	deepPlain := `MATCH (s:DeepFixedJoinStart)-[:DEEP_FIXED_FIRST]->(a:DeepFixedJoinAnchor)-[:DEEP_FIXED_SECOND]->(m:DeepFixedJoinMiddle)-[:DEEP_FIXED_THIRD]->(e:DeepFixedJoinEnd) RETURN s.name, a.name, m.name, e.name ORDER BY s.name`
	deepHinted := strings.Replace(deepPlain, ` RETURN`, ` USING JOIN ON a RETURN`, 1)
	deepExpected, err := database.Query(deepPlain)
	if err != nil || len(deepExpected.Rows) != 2 {
		t.Fatalf("unhinted three-hop control = %#v; err=%v", deepExpected.Rows, err)
	}
	deepPlan, err := database.Query("EXPLAIN " + deepHinted)
	if err != nil || !strings.Contains(fmt.Sprint(deepPlan.Plan), "NodeHashJoin") || strings.Count(fmt.Sprint(deepPlan.Plan), "Expand(All)") != 3 {
		t.Fatalf("single-file three-hop JOIN EXPLAIN = %#v, err=%v", deepPlan.Plan, err)
	}
	deepProfile, err := database.Query("PROFILE " + deepHinted)
	if err != nil || !reflect.DeepEqual(deepProfile.Rows, deepExpected.Rows) || !strings.Contains(fmt.Sprint(deepProfile.Profile), "NodeHashJoin") {
		t.Fatalf("single-file three-hop JOIN PROFILE rows=%#v, want=%#v, profile=%#v, err=%v", deepProfile.Rows, deepExpected.Rows, deepProfile.Profile, err)
	}
}

func TestOpenSingleFilePersistsCypherAndSchemaMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "embedded.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (n:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatal(err)
	}
	hinted, err := d.Query(`CYPHER 25 MATCH (n:Person) USING INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`)
	if err != nil || !reflect.DeepEqual(hinted.Rows, [][]any{{"Alice"}}) {
		t.Fatalf("single-file query with Cypher 25 index-seek hint = %#v, err=%v", hinted, err)
	}
	scanned, err := d.Query(`PROFILE CYPHER 25 MATCH (n:Person) USING SCAN n:Person WHERE n.name = "Alice" RETURN n.name`)
	if err != nil || !reflect.DeepEqual(scanned.Rows, hinted.Rows) {
		t.Fatalf("single-file hinted label scan = %#v, err=%v", scanned, err)
	}
	scanProfile := fmt.Sprint(scanned.Profile)
	if !strings.Contains(scanProfile, "NodeByLabelScan") || strings.Contains(scanProfile, "NodeIndexSeek") {
		t.Fatalf("single-file USING SCAN profile = %s", scanProfile)
	}
	if _, err := d.Query(`CREATE (:JoinScientist {name: "Ada"})-[:RESEARCHED]->(:JoinScience {name: "Logic"}), (:JoinScientist {name: "Grace"})`); err != nil {
		t.Fatal(err)
	}
	joinProfile, err := d.Query(`PROFILE MATCH (s:JoinScientist) OPTIONAL MATCH (s)-[:RESEARCHED]->(sc:JoinScience) USING JOIN ON s RETURN s.name, sc.name ORDER BY s.name`)
	if err != nil || !reflect.DeepEqual(joinProfile.Rows, [][]any{{"Ada", "Logic"}, {"Grace", nil}}) {
		t.Fatalf("single-file OPTIONAL USING JOIN result = %#v, err=%v", joinProfile, err)
	}
	if !strings.Contains(fmt.Sprint(joinProfile.Profile), "NodeRightOuterHashJoin") {
		t.Fatalf("single-file USING JOIN profile = %#v", joinProfile.Profile)
	}
	if _, err := d.Query(`CREATE (a:ScanHintStart {key: 0}), (b:ScanHintStart {key: 1}), (x:ScanHintEnd), (y:ScanHintEnd), (a)-[:SCAN_HINT_REL {selected: true, weight: 1}]->(x), (a)-[:SCAN_HINT_REL {selected: false, weight: 2}]->(y), (b)-[:SCAN_HINT_REL {selected: true, weight: 3}]->(x), (b)-[:SCAN_HINT_REL {selected: false, weight: 4}]->(y)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX scan_hint_start_key FOR (n:ScanHintStart) ON (n.key)`); err != nil {
		t.Fatal(err)
	}
	relationshipScan, err := d.Query(`PROFILE MATCH (a:ScanHintStart)-[r:SCAN_HINT_REL]->(b:ScanHintEnd) USING SCAN r:SCAN_HINT_REL WHERE a.key >= 1 RETURN a.key`)
	if err != nil || !reflect.DeepEqual(relationshipScan.Rows, [][]any{{int64(1)}, {int64(1)}}) {
		t.Fatalf("single-file relationship scan hint = %#v, err=%v", relationshipScan, err)
	}
	if !strings.Contains(fmt.Sprint(relationshipScan.Profile), "DirectedRelationshipTypeScan") || strings.Contains(fmt.Sprint(relationshipScan.Profile), "NodeIndexSeekByRange") {
		t.Fatalf("single-file relationship SCAN did not override the node index: %#v", relationshipScan.Profile)
	}
	filteredRelationshipScan, err := d.Query(`PROFILE MATCH (a:ScanHintStart)-[r:SCAN_HINT_REL {selected: true} WHERE r.weight >= 2]->(b:ScanHintEnd) USING SCAN r:SCAN_HINT_REL RETURN r.weight ORDER BY r.weight`)
	if err != nil || !reflect.DeepEqual(filteredRelationshipScan.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("single-file relationship SCAN with relationship filters = %#v, err=%v; want [[3]]", filteredRelationshipScan.Rows, err)
	}
	if !strings.Contains(fmt.Sprint(filteredRelationshipScan.Profile), "DirectedRelationshipTypeScan") || !strings.Contains(fmt.Sprint(filteredRelationshipScan.Profile), "Filter") {
		t.Fatalf("single-file relationship SCAN profile omitted the scan/filter plan: %#v", filteredRelationshipScan.Profile)
	}
	if _, err := d.Query(`CREATE (:ScanHintThreshold {key: "low", wanted: 2, minimum: 1}), (:ScanHintThreshold {key: "high", wanted: 4, minimum: 3})`); err != nil {
		t.Fatal(err)
	}
	correlatedScanQuery := `PROFILE MATCH (p:ScanHintThreshold) WITH p MATCH (a:ScanHintStart)-[r:SCAN_HINT_REL {weight: p.wanted} WHERE r.weight >= p.minimum]->(b:ScanHintEnd) USING SCAN r:SCAN_HINT_REL RETURN p.key, r.weight ORDER BY p.key`
	correlatedScan, err := d.Query(correlatedScanQuery)
	correlatedWant := [][]any{{"high", int64(4)}, {"low", int64(2)}}
	if err != nil || !reflect.DeepEqual(correlatedScan.Rows, correlatedWant) {
		t.Fatalf("single-file correlated relationship SCAN = %#v, err=%v; want %#v", correlatedScan.Rows, err, correlatedWant)
	}
	correlatedScanOperator := findGraphTypePlanOperator(correlatedScan.Profile, "DirectedRelationshipTypeScan")
	correlatedFilter := findGraphTypePlanOperator(correlatedScan.Profile, "Filter")
	if correlatedScanOperator == nil || correlatedScanOperator["rows"] != int64(8) || correlatedScanOperator["dbHits"] != int64(9) || correlatedFilter == nil || correlatedFilter["rows"] != int64(2) {
		t.Fatalf("single-file correlated relationship SCAN profile = %#v", correlatedScan.Profile)
	}
	if _, err := d.Query(`CREATE (:PointHintPlace {name: "origin", location: point({x: 0.0, y: 0.0})}), (:PointHintPlace {name: "near", location: point({x: 0.5, y: 0.0})}), (:PointHintPlace {name: "far", location: point({x: 10.0, y: 0.0})})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE POINT INDEX point_hint_location FOR (n:PointHintPlace) ON (n.location)`); err != nil {
		t.Fatal(err)
	}
	pointHint, err := d.Query(`PROFILE CYPHER 25 MATCH (n:PointHintPlace) USING POINT INDEX SEEK n:PointHintPlace(location) WHERE point.distance(n.location, point({x: 0.0, y: 0.0})) < 1 RETURN n.name ORDER BY n.name`)
	if err != nil || !reflect.DeepEqual(pointHint.Rows, [][]any{{"near"}, {"origin"}}) {
		t.Fatalf("single-file POINT INDEX SEEK result = %#v, err=%v", pointHint, err)
	}
	if !strings.Contains(fmt.Sprint(pointHint.Profile), "point index point_hint_location") {
		t.Fatalf("single-file POINT INDEX SEEK profile = %#v", pointHint.Profile)
	}
	localizedTime, err := d.Query(`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 GMT+1', 'yyyy-MM-dd HH:mm:ss O'))`)
	if err != nil {
		t.Fatalf("single-file Cypher 25 localized temporal pattern: %v", err)
	}
	if localizedTime.RowCount() != 1 || localizedTime.Rows[0][0] != "2024-01-01T12:34:56+01:00" {
		t.Fatalf("single-file localized temporal result = %#v", localizedTime.Rows)
	}
	twelveHourTime, err := d.Query(`CYPHER 25 RETURN toString(datetime('2024-01-02 11:05 PM Europe/Rome', 'yyyy-MM-dd hh:mm a VV'))`)
	if err != nil {
		t.Fatalf("single-file Cypher 25 12-hour temporal pattern: %v", err)
	}
	if twelveHourTime.RowCount() != 1 || twelveHourTime.Rows[0][0] != "2024-01-02T23:05:00+01:00[Europe/Rome]" {
		t.Fatalf("single-file 12-hour temporal result = %#v", twelveHourTime.Rows)
	}
	zoneNameTime, err := d.Query(`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z')), toString(datetime('2024-01-15 12:00:00 Pacific Time', 'yyyy-MM-dd HH:mm:ss vvvv'))`)
	if err != nil || zoneNameTime.RowCount() != 1 || !reflect.DeepEqual(zoneNameTime.Rows[0], []any{
		"2024-01-15T12:00:00-08:00[America/Los_Angeles]",
		"2024-01-15T12:00:00-08:00[America/Los_Angeles]",
	}) {
		t.Fatalf("single-file named temporal zone pattern = %#v, err=%v", zoneNameTime, err)
	}
	if _, err := d.Query(`CREATE (a:SingleFileProfileStart {id: 1})-[:SINGLE_FILE_PROFILE_LINK]->(:SingleFileProfileEnd {id: 1}), (b:SingleFileProfileStart {id: 2})-[:SINGLE_FILE_PROFILE_LINK]->(:SingleFileProfileEnd {id: 2})`); err != nil {
		t.Fatal(err)
	}
	subqueryProfile, err := d.Query(`PROFILE UNWIND [1, 2] AS id CALL (id) { MATCH (a:SingleFileProfileStart {id: id}), (a)-[r:SINGLE_FILE_PROFILE_LINK]->(b:SingleFileProfileEnd) RETURN a, r, b } RETURN id, a, r, b ORDER BY id`)
	if err != nil || subqueryProfile.RowCount() != 2 {
		t.Fatalf("single-file correlated multi-pattern PROFILE rows = %#v, err=%v", subqueryProfile, err)
	}
	subqueryScan := findGraphTypePlanOperator(subqueryProfile.Profile, "NodeByLabelScan")
	subqueryExpand := findGraphTypePlanOperator(subqueryProfile.Profile, "Expand(All)")
	if subqueryScan == nil || subqueryScan["dbHits"] == int64(0) || subqueryExpand == nil || subqueryExpand["dbHits"] == int64(0) {
		t.Fatalf("single-file correlated multi-pattern PROFILE counters = %#v", subqueryProfile.Profile)
	}
	separateMatchProfile, err := d.Query(`PROFILE UNWIND [1, 2] AS id CALL (id) { MATCH (a:SingleFileProfileStart {id: id}) MATCH (a)-[r:SINGLE_FILE_PROFILE_LINK]->(b:SingleFileProfileEnd) RETURN a, r, b } RETURN id, a, r, b ORDER BY id`)
	if err != nil || separateMatchProfile.RowCount() != 2 {
		t.Fatalf("single-file correlated separate-MATCH PROFILE rows = %#v, err=%v", separateMatchProfile, err)
	}
	separateMatchScan := findGraphTypePlanOperator(separateMatchProfile.Profile, "NodeByLabelScan")
	separateMatchExpand := findGraphTypePlanOperator(separateMatchProfile.Profile, "Expand(All)")
	if separateMatchScan == nil || separateMatchScan["dbHits"] == int64(0) || separateMatchExpand == nil || separateMatchExpand["dbHits"] == int64(0) {
		t.Fatalf("single-file correlated separate-MATCH PROFILE counters = %#v", separateMatchProfile.Profile)
	}
	weekdayDate, err := d.Query(`CYPHER 25 RETURN toString(date('Tuesday, 2024-01-02', 'EEEE, yyyy-MM-dd'))`)
	if err != nil || weekdayDate.RowCount() != 1 || weekdayDate.Rows[0][0] != "2024-01-02" {
		t.Fatalf("single-file day-of-week temporal pattern = %#v, err=%v", weekdayDate, err)
	}
	narrowWeekday, err := d.Query(`CYPHER 25 RETURN toString(date('T, 2024-01-04', 'EEEEE, yyyy-MM-dd')), format(date('2024-01-04'), 'EEEEE')`)
	if err != nil || narrowWeekday.RowCount() != 1 || !reflect.DeepEqual(narrowWeekday.Rows[0], []any{"2024-01-04", "T"}) {
		t.Fatalf("single-file narrow weekday pattern = %#v, err=%v", narrowWeekday, err)
	}
	localizedWeekdays, err := d.Query(`CYPHER 25 RETURN toString(date('3, 2024-01-02', 'e, yyyy-MM-dd')), toString(date('03, 2024-01-02', 'ee, yyyy-MM-dd')), toString(date('Tuesday, 2024-01-02', 'cccc, yyyy-MM-dd'))`)
	if err != nil || localizedWeekdays.RowCount() != 1 || !reflect.DeepEqual(localizedWeekdays.Rows[0], []any{"2024-01-02", "2024-01-02", "2024-01-02"}) {
		t.Fatalf("single-file localized day-of-week pattern = %#v, err=%v", localizedWeekdays, err)
	}
	dayTimeFields, err := d.Query(`CYPHER 25 RETURN toString(time('45296123456789', 'N')), toString(localdatetime('2024-01-02T45296123', "yyyy-MM-dd'T'A")), toString(localtime('12:34:56 123456789', 'HH:mm:ss n')), toString(time(' 6:04', 'ppH:mm'))`)
	if err != nil || dayTimeFields.RowCount() != 1 || !reflect.DeepEqual(dayTimeFields.Rows[0], []any{"12:34:56.123456789Z", "2024-01-02T12:34:56.123", "12:34:56.123456789", "06:04:00Z"}) {
		t.Fatalf("single-file milli/nano-of-day temporal patterns = %#v, err=%v", dayTimeFields, err)
	}
	modifiedJulianDay, err := d.Query(`CYPHER 25 RETURN toString(date('40587', 'g')), toString(datetime('40587 12:34', 'g HH:mm')), toString(date('  123', 'pppppg')), format(date('9999-12-31'), 'g')`)
	if err != nil || modifiedJulianDay.RowCount() != 1 || !reflect.DeepEqual(modifiedJulianDay.Rows[0], []any{"1970-01-01", "1970-01-01T12:34:00Z", "1859-03-20", "2973483"}) {
		t.Fatalf("single-file modified-Julian-day temporal pattern = %#v, err=%v", modifiedJulianDay, err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:WideMJD {date: date('2973484', 'g'), datetime: datetime('2973484 12:34:56Z', 'g HH:mm:ssX'), localdatetime: localdatetime('2973484 12:34:56', 'g HH:mm:ss')})`); err != nil {
		t.Fatalf("persist extended-year MJD temporal values: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 RETURN date('Monday, 2024-01-02', 'EEEE, yyyy-MM-dd')`); err == nil {
		t.Fatal("single-file temporal pattern accepted a weekday inconsistent with its date")
	}
	if _, err := d.Query(`CYPHER 25 RETURN date('F, 2024-01-02', 'EEEEE, yyyy-MM-dd')`); err == nil {
		t.Fatal("single-file narrow weekday pattern accepted an inconsistent weekday")
	}
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".meta"); !os.IsNotExist(err) {
		t.Fatalf("single-file open created a sidecar metadata path: %v", err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if !reopened.ReadOnly() {
		t.Fatal("read-only metadata was not persisted in single file")
	}
	res, err := reopened.Query(`MATCH (n:Person) RETURN n.name`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" {
		t.Fatalf("single-file graph after reopen = %+v", res.Rows)
	}
	reopenedRelationshipScan, err := reopened.Query(`PROFILE MATCH (a:ScanHintStart)-[r:SCAN_HINT_REL {selected: true} WHERE r.weight >= 2]->(b:ScanHintEnd) USING SCAN r:SCAN_HINT_REL RETURN r.weight ORDER BY r.weight`)
	if err != nil || !reflect.DeepEqual(reopenedRelationshipScan.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("single-file relationship SCAN with property and inline filters after reopen = %#v, err=%v", reopenedRelationshipScan.Rows, err)
	}
	if !strings.Contains(fmt.Sprint(reopenedRelationshipScan.Profile), "DirectedRelationshipTypeScan") || !strings.Contains(fmt.Sprint(reopenedRelationshipScan.Profile), "Filter") {
		t.Fatalf("reopened single-file relationship SCAN profile omitted scan/filter plan: %#v", reopenedRelationshipScan.Profile)
	}
	reopenedCorrelatedScan, err := reopened.Query(correlatedScanQuery)
	if err != nil || !reflect.DeepEqual(reopenedCorrelatedScan.Rows, correlatedWant) {
		t.Fatalf("single-file correlated relationship SCAN after reopen = %#v, err=%v", reopenedCorrelatedScan.Rows, err)
	}
	extendedTemporal, err := reopened.Query(`CYPHER 25 MATCH (n:WideMJD) RETURN format(n.date, 'g'), format(n.datetime, 'g'), format(n.localdatetime, 'g')`)
	if err != nil || extendedTemporal.RowCount() != 1 || !reflect.DeepEqual(extendedTemporal.Rows[0], []any{"2973484", "2973484", "2973484"}) {
		t.Fatalf("single-file extended-year temporal values after reopen = %#v, err=%v", extendedTemporal, err)
	}
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileInlineParameterizedPatternProfileSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inline-parameter-profile.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`UNWIND range(1, 300) AS id CREATE (:InlineParameterProfile {id: id})`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck

	for _, ids := range [][]any{
		{int64(1)},
		{int64(1), int64(2)},
		{int64(1), int64(2), int64(3), int64(4), int64(5)},
	} {
		profiled, err := database.QueryParams(
			`PROFILE MATCH (n:InlineParameterProfile WHERE n.id IN $ids) RETURN count(n) AS count`,
			cypher.Params{"ids": ids},
		)
		if err != nil {
			t.Fatalf("PROFILE inline parameter list %#v: %v", ids, err)
		}
		if !reflect.DeepEqual(profiled.Rows, [][]any{{int64(len(ids))}}) {
			t.Fatalf("inline parameter list %#v returned %#v, want count %d", ids, profiled.Rows, len(ids))
		}
		find := func(root any, operator string) map[string]any {
			var visit func(any) map[string]any
			visit = func(value any) map[string]any {
				node, ok := value.(map[string]any)
				if !ok {
					return nil
				}
				if node["operatorType"] == operator {
					return node
				}
				children, _ := node["children"].([]any)
				for _, child := range children {
					if found := visit(child); found != nil {
						return found
					}
				}
				return nil
			}
			return visit(root)
		}
		scan := find(profiled.Profile, "NodeByLabelScan")
		filter := find(profiled.Profile, "Filter")
		if scan == nil || filter == nil || scan["rows"] != int64(300) || filter["rows"] != int64(len(ids)) {
			t.Fatalf("PROFILE inline parameter list %#v scan/filter rows: scan=%#v filter=%#v plan=%#v", ids, scan, filter, profiled.Profile)
		}
		wantFilterEstimate := 300 * 0.32566077995
		if len(ids) == 1 {
			wantFilterEstimate = 15
		}
		if estimate, ok := filter["estimatedRows"].(float64); !ok || math.Abs(estimate-wantFilterEstimate) > 1e-9 {
			t.Fatalf("PROFILE inline parameter list %#v filter estimate=%#v, want %g", ids, filter["estimatedRows"], wantFilterEstimate)
		}
	}
}

func TestSingleFileTextIndexPredicatesSurviveReopenAndMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "text-index.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE (:Doc {title: "GraphQLite guide"}), (:Doc {title: "A graph database"}), (:Doc {title: "Lite graph"}), (:Doc {title: "unrelated"})`,
		`CREATE (:Src)-[:MENTIONS {body: "GraphQLite is a graph database"}]->(:Dst), (:Src)-[:MENTIONS {body: "graph  database"}]->(:Dst), (:Other)-[:MENTIONS {body: "graph database"}]->(:Dst)`,
		`CREATE TEXT INDEX doc_title_text FOR (n:Doc) ON (n.title)`,
		`CREATE TEXT INDEX mentions_body_text FOR ()-[r:MENTIONS]-() ON (r.body)`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("setup %q: %v", query, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	for _, test := range []struct {
		query string
		want  [][]any
	}{
		{`PROFILE CYPHER 25 MATCH (n:Doc) USING TEXT INDEX SEEK n:Doc(title) WHERE n.title CONTAINS "raphQ" RETURN n.title`, [][]any{{"GraphQLite guide"}}},
		{`MATCH (n:Doc) WHERE n.title STARTS WITH "Graph" RETURN n.title ORDER BY n.title`, [][]any{{"GraphQLite guide"}}},
		{`MATCH (n:Doc) WHERE n.title ENDS WITH "graph" RETURN n.title ORDER BY n.title`, [][]any{{"Lite graph"}}},
	} {
		result, err := database.Query(test.query)
		if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
			t.Errorf("%s returned %#v, %v; want %#v", test.query, result.Rows, err, test.want)
		}
		if strings.Contains(test.query, "PROFILE") && !strings.Contains(fmt.Sprint(result.Profile), "TEXT INDEX n:Doc(title)") {
			t.Errorf("PROFILE does not identify the selected TEXT index: %#v", result.Profile)
		}
	}
	relationshipProfile, err := database.Query(`PROFILE CYPHER 25 MATCH (:Src)-[r:MENTIONS]->(:Dst) USING TEXT INDEX SEEK r:MENTIONS(body) WHERE r.body CONTAINS "graph database" RETURN r.body`)
	if err != nil || !reflect.DeepEqual(relationshipProfile.Rows, [][]any{{"GraphQLite is a graph database"}}) {
		t.Fatalf("single-file relationship TEXT seek = %#v, err=%v", relationshipProfile.Rows, err)
	}
	var relationshipSeek map[string]any
	var visitProfile func(any)
	visitProfile = func(value any) {
		switch current := value.(type) {
		case map[string]any:
			if current["operatorType"] == "DirectedRelationshipIndexSeekByRange" {
				relationshipSeek = current
			}
			if children, ok := current["children"].([]any); ok {
				for _, child := range children {
					visitProfile(child)
				}
			}
		case []any:
			for _, child := range current {
				visitProfile(child)
			}
		}
	}
	visitProfile(relationshipProfile.Profile)
	if relationshipSeek == nil || !strings.Contains(fmt.Sprint(relationshipSeek["args"]), "TEXT INDEX r:MENTIONS(body)") {
		t.Fatalf("single-file relationship TEXT PROFILE did not retain the selected index: %#v", relationshipProfile.Profile)
	}
	if dbHits, ok := relationshipSeek["dbHits"].(int64); !ok || dbHits < 20 {
		t.Fatalf("single-file relationship TEXT PROFILE omitted measured posting work: %#v", relationshipSeek)
	}
	if _, err := database.Query(`MATCH (n:Doc {title: "unrelated"}) SET n.title = "GraphQLite updated"`); err != nil {
		t.Fatal(err)
	}
	updated, err := database.Query(`MATCH (n:Doc) WHERE n.title STARTS WITH "Graph" RETURN n.title ORDER BY n.title`)
	if err != nil || !reflect.DeepEqual(updated.Rows, [][]any{{"GraphQLite guide"}, {"GraphQLite updated"}}) {
		t.Fatalf("text index candidates after property update = %#v, err=%v", updated.Rows, err)
	}
}

func TestSingleFileCypher25FormatZoneIdentifier(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "format-zone.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	result, err := database.Query(`CYPHER 25 RETURN format(datetime('2024-01-02T12:00:00+01:00[Europe/Rome]'), 'VV'), format(datetime('2024-01-02T12:00:00Z'), 'VV'), format(datetime('2024-01-02T12:00:00+05:30'), 'VV'), format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzz'), format(datetime('2024-07-15T12:00:00-07:00[America/Los_Angeles]'), 'zzzz'), format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'v'), format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'vvvv'), format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'A'), format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'N'), format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'n')`)
	want := []any{"Europe/Rome", "Z", "+05:30", "Pacific Standard Time", "Pacific Daylight Time", "PT", "Pacific Time", "21885123", "21885123456789", "123456789"}
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("single-file V zone identifiers = %#v, err=%v; want %#v", result, err, want)
	}
	for _, pattern := range []string{"V", "VVV", "OOO", "vv", "zzzzz", "XXXXXX"} {
		if _, err := database.Query(`CYPHER 25 RETURN format(datetime('2024-01-02T12:00:00Z'), '` + pattern + `')`); err == nil {
			t.Errorf("single-file format() accepted invalid zone pattern %q", pattern)
		}
	}
}

func TestSingleFileCypher25StringInterpolationSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "string-interpolation.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Interpolation {name: 'Mia', age: 23})`); err != nil {
		t.Fatalf("create interpolation fixture: %v", err)
	}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 MATCH (n:Interpolation) RETURN s"Hello, {n.name}! Age: {n.age}." AS greeting, S'Use \{braces\}' AS escaped, s"Nested: {s'Inner, {n.name}!'}" AS nested`)
		want := [][]any{{"Hello, Mia! Age: 23.", "Use {braces}", "Nested: Inner, Mia!"}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file interpolated string = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileCypher25FormatNumericWidths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "format-widths.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		valid, err := database.Query(`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyyyyyyyyyyyyyyyyy'), format(duration({nanoseconds: 1}), 'NNNNNNNNNNNNNNNNNNN')`)
		if err != nil || valid.RowCount() != 1 {
			t.Fatalf("single-file format() valid maximum numeric widths = %#v, err=%v", valid, err)
		}
		for column, suffix := range []string{"2024", "1"} {
			formatted, ok := valid.Rows[0][column].(string)
			if !ok || len(formatted) != 19 || !strings.HasSuffix(formatted, suffix) {
				t.Fatalf("single-file format() width-19 result %d = %#v", column, valid.Rows[0][column])
			}
		}
		for _, query := range []string{
			`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyyyyyyyyyyyyyyyyyy')`,
			`CYPHER 25 RETURN format(date('2024-01-02'), 'gggggggggggggggggggg')`,
			`CYPHER 25 RETURN format(localtime('12:34'), 'NNNNNNNNNNNNNNNNNNNN')`,
			`CYPHER 25 RETURN format(duration({nanoseconds: 1}), 'NNNNNNNNNNNNNNNNNNNN')`,
			`CYPHER 25 RETURN format(duration({nanoseconds: 1}), 'SSSSSSSSSS')`,
		} {
			if _, err := database.Query(query); err == nil {
				t.Errorf("single-file format() accepted an out-of-range numeric pattern: %s", query)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileCypher25FormatDayOfYearWidthsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "format-day-of-year.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 RETURN format(date('2024-01-04'), 'D'), format(date('2024-01-04'), 'DD'), format(date('2024-01-04'), 'DDD')`)
		want := [][]any{{"4", "04", "004"}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file day-of-year formatting = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileCypher25FlexibleDayPeriodSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-day-period.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Clock {midnight: time('00:00'), noon: time('12:00'), morning: time('09:00'), evening: time('19:00')})`); err != nil {
		t.Fatalf("store times for flexible day-period formatting: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen temporal day-period database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`CYPHER 25 MATCH (n:Clock) RETURN format(n.midnight, 'B'), format(n.noon, 'BBBB'), format(n.morning, 'BBBBB'), format(n.evening, 'BBBB')`)
	want := [][]any{{"midnight", "noon", "in the morning", "in the evening"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file flexible day-period formatting after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileCypher25TemporalEraAndCalendarFieldsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-calendar-fields.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Calendar {ad: date('AD 2024-01-15 3 3', 'G yyyy-MM-dd W F'), bc: date('Before Christ 0001-02-08 2 2', 'GGGG yyyy-MM-dd W F')})`); err != nil {
		t.Fatalf("store dates parsed from era/week fields in one file: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file calendar database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`CYPHER 25 MATCH (n:Calendar) RETURN toString(n.ad), toString(n.bc), format(n.bc, 'G|GGGG|GGGGG|y|u|W|F'), format(date('2024-10-15'), 'Q|QQ|QQQ|QQQQ|QQQQQ')`)
	want := [][]any{{"2024-01-15", "0000-02-08", "BC|Before Christ|B|1|0|2|2", "4|04|Q4|4th quarter|4"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file temporal calendar fields after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileCypher25NarrowMonthPatternsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-narrow-month.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:NarrowMonth {date: date('2024 O 7', 'yyyy MMMMM d'), local: localdatetime('2024 A 7 12:34', 'yyyy LLLLL d HH:mm')})`); err != nil {
		t.Fatalf("store narrow-month temporal values in one file: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file narrow-month database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`CYPHER 25 MATCH (n:NarrowMonth) RETURN toString(n.date), toString(n.local)`)
	want := [][]any{{"2024-10-07", "2024-08-07T12:34:00"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file narrow-month values after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileCypher25FormatDurationComponentConversions(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "duration-format.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	result, err := database.Query(`CYPHER 25 RETURN
		format(duration({seconds: 18367, nanoseconds: 8009010}), 'A'),
		format(duration({seconds: 18367, nanoseconds: 8009010}), 'N'),
		format(duration({seconds: 18367, nanoseconds: 8009010}), 'SSS'),
		format(duration({seconds: 18367, nanoseconds: 8009010}), 'h/s'),
		format(duration({months: 16}), 'pppM'),
		format(duration({years: 1, months: 4}), "y['-'[M]]")`)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"18367008", "18367008009010", "008", "5/367", " 16", "1[-[4]]"}}; !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file duration format = %#v, want %#v", result.Rows, want)
	}
	if _, err := database.Query(`CYPHER 25 RETURN format(duration({months: 1}), 'pMM')`); err == nil {
		t.Fatal("single-file duration format accepted a field wider than its pad width")
	}
}

func TestSingleFileCypher25FormatLargeDurationComponentsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-duration-format.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:LargeDuration {positive: duration({seconds: 10000000000}), negative: duration({seconds: -10000000000}), minimum: duration('-PT9223372036854775808S')})`); err != nil {
		t.Fatalf("store large durations in the standalone file: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen large-duration database: %v", err)
	}
	defer database.Close() //nolint:errcheck
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("large-duration file integrity after reopen: %v", err)
	}
	result, err := database.Query(`CYPHER 25 MATCH (n:LargeDuration) RETURN n.positive.seconds, n.negative.seconds, n.minimum.seconds, toString(n.minimum), format(n.positive, 'A'), format(n.positive, 'N'), format(n.negative, 'A'), format(n.negative, 'N'), format(n.minimum, 'N')`)
	want := [][]any{{int64(10_000_000_000), int64(-10_000_000_000), int64(-1 << 63), "PT-2562047788015215H-30M-8S", "10000000000000", "10000000000000000000", "-10000000000000", "-10000000000000000000", "-9223372036854775808000000000"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("large duration component formatting after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileCypher25NarrowMonthFormattingSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-narrow-month-format.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:NarrowMonthFormat {months: [date('2024-01-01'), date('2024-02-01'), date('2024-03-01'), date('2024-04-01'), date('2024-05-01'), date('2024-06-01'), date('2024-07-01'), date('2024-08-01'), date('2024-09-01'), date('2024-10-01'), date('2024-11-01'), date('2024-12-01')]})`); err != nil {
		t.Fatalf("store narrow-month formatting values in one file: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file narrow-month formatting database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`CYPHER 25 MATCH (n:NarrowMonthFormat) RETURN [date IN n.months | format(date, 'MMMMM')], [date IN n.months | format(date, 'LLLLL')]`)
	wantGlyphs := []any{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"}
	want := [][]any{{wantGlyphs, wantGlyphs}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file narrow-month formatting after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileNestedUseRoutesToCurrentFileWithoutCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested-use.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck

	for _, test := range []struct {
		query  string
		params cypher.Params
		want   int64
	}{
		{query: `CALL { USE gql RETURN 7 AS value } RETURN value`, want: 7},
		{query: `CALL { USE $database RETURN 8 AS value } RETURN value`, params: cypher.Params{"database": "gql"}, want: 8},
	} {
		result, err := database.QueryParams(test.query, test.params)
		if err != nil || result == nil || !reflect.DeepEqual(result.Rows, [][]any{{test.want}}) {
			t.Fatalf("nested USE of current single-file database for %q = %#v, err=%v; want [[%d]]", test.query, result, err, test.want)
		}
	}
	optional, err := database.Query(`CYPHER 25 OPTIONAL CALL { USE gql MATCH (n:MissingNestedUse) RETURN n AS value } RETURN value`)
	if err != nil || optional == nil || !reflect.DeepEqual(optional.Rows, [][]any{{nil}}) {
		t.Fatalf("optional nested USE of current single-file database = %#v, err=%v; want [[nil]]", optional, err)
	}
	if _, err := database.Query(`CALL { USE another RETURN 1 AS value } RETURN value`); err == nil {
		t.Fatal("nested USE silently routed a different database to the current file")
	}

	committed, err := database.Query(`CYPHER 25 UNWIND [1, 2, 3] AS value CALL (value) { USE gql CREATE (:NestedUseBatch {value: value}) RETURN value AS written } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN written, status.committed ORDER BY written`)
	want := [][]any{{int64(1), true}, {int64(2), true}, {int64(3), true}}
	if err != nil || committed == nil || !reflect.DeepEqual(committed.Rows, want) {
		t.Fatalf("single-file nested USE transaction rows = %#v, err=%v; want %#v", committed, err, want)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file nested USE database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	rows, err := reopened.Query(`MATCH (n:NestedUseBatch) RETURN n.value ORDER BY n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(1)}, {int64(2)}, {int64(3)}}) {
		t.Fatalf("nested USE independently committed batches after reopen = %#v, err=%v", rows.Rows, err)
	}
}

func TestSingleFileTemporalDSTGapResolutionsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-dst-gaps.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:DSTGapValues {
		rome: datetime('2024-03-31T02:30:00.123[Europe/Rome]'),
		lordHowe: datetime('2024-10-06T02:15:00[Australia/Lord_Howe]'),
		apia: datetime('2011-12-30T12:00:00[Pacific/Apia]'),
		pattern: datetime('2024-03-31 02:30:00 Europe/Rome', 'yyyy-MM-dd HH:mm:ss VV')
	})`); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		"2024-03-31T03:30:00.123+02:00[Europe/Rome]",
		"2024-10-06T02:45:00+11:00[Australia/Lord_Howe]",
		"2011-12-31T12:00:00+14:00[Pacific/Apia]",
		"2024-03-31T03:30:00+02:00[Europe/Rome]",
	}}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 MATCH (n:DSTGapValues) RETURN toString(n.rome), toString(n.lordHowe), toString(n.apia), toString(n.pattern)`)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file temporal DST gaps = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileWGS84PointLongitudeWrappingAndLatitudeValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wgs84-normalization.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:SpatialRange {east: point({longitude: 181.0, latitude: 45.0}), west: point({x: -181.0, y: -45.0, srid: 4326}), turns: point({longitude: 540.0, latitude: 0.0, height: 12.0})})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:InvalidSpatialRange {location: point({longitude: 0.0, latitude: 90.1})})`); err == nil {
		t.Fatal("WGS-84 point accepted latitude outside [-90, 90]")
	}
	want := [][]any{{float64(-179), float64(45), float64(179), float64(-45), float64(180), float64(0), float64(12), "wgs-84-3d", int64(4979)}}
	check := func() {
		t.Helper()
		result, err := database.Query(`MATCH (n:SpatialRange) RETURN n.east.longitude, n.east.latitude, n.west.x, n.west.y, n.turns.longitude, n.turns.latitude, n.turns.height, n.turns.crs, n.turns.srid`)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file normalized WGS-84 points = %#v, want %#v; err=%v", result.Rows, want, err)
		}
		invalid, err := database.Query(`MATCH (n:InvalidSpatialRange) RETURN count(n)`)
		if err != nil || !reflect.DeepEqual(invalid.Rows, [][]any{{int64(0)}}) {
			t.Fatalf("rejected point write left data behind: %#v; err=%v", invalid.Rows, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileCypher25TemporalLocaleWeekPatternsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temporal-locale-week.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:LocaleWeek {monday: date('2020-W01-2', "YYYY-'W'ww-e"), sunday: date('2022-W53-1', "YYYY-'W'ww-e"), at: datetime('2020-W01-2 12:34', "YYYY-'W'ww-e HH:mm"), redundant: date('2019-12-30 2020 01', 'uuuu-MM-dd YYYY ww')})`); err != nil {
		t.Fatalf("store locale week-pattern temporal values in one file: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 RETURN date('2020-W53-2', "YYYY-'W'ww-e")`); err == nil {
		t.Fatal("single-file Cypher accepted a nonexistent week 53")
	}
	fields, err := database.Query(`CYPHER 25 RETURN format(date('2024-01-16'), 'W-F'), format(date('2024-01-07'), 'W-F')`)
	if err != nil || !reflect.DeepEqual(fields.Rows, [][]any{{"3-3", "2-1"}}) {
		t.Fatalf("single-file locale week fields W/F = %#v, err=%v; want [[3-3 2-1]]", fields.Rows, err)
	}
	if _, err := database.Query(`CYPHER 25 RETURN date('2019-12-30 2020 02', 'uuuu-MM-dd YYYY ww')`); err == nil {
		t.Fatal("single-file Cypher accepted inconsistent calendar and ISO week fields")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file ISO week database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`CYPHER 25 MATCH (n:LocaleWeek) RETURN toString(n.monday), toString(n.sunday), toString(n.at), format(n.sunday, 'YYYY-ww-e'), toString(n.redundant)`)
	want := [][]any{{"2019-12-30", "2022-12-25", "2019-12-30T12:34:00Z", "2022-53-1", "2019-12-30"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file locale week values after reopen = %#v, err=%v; want %#v", result.Rows, err, want)
	}
}

func TestSingleFileQuantifiedPathEstimateUsesStablePropertyMaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qpp-property-estimate.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE
		(:EstimateStart {tier: 'hot', slot: 1})-[:EstimateHop {weight: 1}]->(:EstimateEnd {region: 'east', slot: 1}),
		(:EstimateStart {tier: 'hot', slot: 2})-[:EstimateHop {weight: 1}]->(:EstimateEnd {region: 'east', slot: 2}),
		(:EstimateStart {tier: 'hot', slot: 3})-[:EstimateHop {weight: 2}]->(:EstimateEnd {region: 'east', slot: 3}),
		(:EstimateStart {tier: 'cold', slot: 4})-[:EstimateHop {weight: 1}]->(:EstimateEnd {region: 'east', slot: 4}),
		(:EstimateStart {tier: 'hot', slot: 5})-[:EstimateHop {weight: 1}]->(:EstimateEnd {region: 'west', slot: 5})`); err != nil {
		t.Fatal(err)
	}
	query := `MATCH ((a:EstimateStart {tier: $tier} WHERE a.slot <= $maxSlot)-
		[r:EstimateHop {weight: $weight} WHERE r.weight >= $minimum]->
		(b:EstimateEnd {region: $region} WHERE b.slot > 0)){1}
		RETURN a[0].slot, b[0].slot ORDER BY a[0].slot`
	params := cypher.Params{"tier": "hot", "region": "east", "maxSlot": int64(3), "minimum": int64(1)}
	profiles := make([]*cypher.Result, 0, 2)
	for _, weight := range []int64{1, 2} {
		queryParams := cypher.Params{
			"tier": params["tier"], "region": params["region"], "weight": weight,
			"maxSlot": params["maxSlot"], "minimum": params["minimum"],
		}
		plan, err := database.QueryParams("EXPLAIN "+query, queryParams)
		if err != nil || plan.Plan == nil {
			t.Fatalf("EXPLAIN weight=%d: plan=%#v err=%v", weight, plan, err)
		}
		profile, err := database.QueryParams("PROFILE "+query, queryParams)
		if err != nil {
			t.Fatalf("PROFILE weight=%d: %v", weight, err)
		}
		profiles = append(profiles, profile)
	}
	if profiles[0].RowCount() != 2 || profiles[1].RowCount() != 1 {
		t.Fatalf("single-file QPP property-map results = %d / %d, want 2 / 1", profiles[0].RowCount(), profiles[1].RowCount())
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	reopened, err := database.QueryParams("PROFILE "+query, cypher.Params{"tier": "hot", "weight": int64(1), "region": "east", "maxSlot": int64(3), "minimum": int64(1)})
	if err != nil || reopened.RowCount() != 2 {
		t.Fatalf("reopened single-file QPP property-map query = %#v, err=%v; want two rows", reopened, err)
	}
}

func TestSingleFileCypher25AllReduceOverQuantifiedPathAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "all-reduce.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada", age: 10})-[:KNOWS]->(:Person {name: "Bea", age: 20})-[:KNOWS]->(:Person {name: "Cy", age: 30})-[:KNOWS]->(:Person {name: "Dee", age: 40})`); err != nil {
		t.Fatalf("create single-file quantified-path fixture: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	query := `CYPHER 25 MATCH ((a:Person)-[:KNOWS]->(b:Person)){2} WHERE allReduce(total = 0, node IN b | total + node.age, total < 60) RETURN a[0].name, [node IN b | node.name] ORDER BY a[0].name`
	result, err := reopened.Query(query)
	if err != nil {
		t.Fatalf("execute allReduce over a quantified path after reopen: %v", err)
	}
	want := [][]any{{"Ada", []any{"Bea", "Cy"}}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("single-file allReduce quantified-path rows = %#v, want %#v", result.Rows, want)
	}
	if _, err := reopened.Query(`CYPHER 25 RETURN allReduce(acc = 0, value IN [1] | 'wrong type', true)`); err == nil {
		t.Fatal("single-file allReduce accepted a reducer result with a different type from its initial accumulator")
	}
	if _, err := reopened.Query(`CYPHER 25 RETURN allReduce(acc = [0], value IN [] | [item IN [value] | toString(item)], true)`); err == nil {
		t.Fatal("single-file allReduce accepted a list-comprehension reducer with a statically incompatible element type")
	}
	if _, err := reopened.Query(`CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, value IN [] | toString(value), true)`); err == nil {
		t.Fatal("single-file allReduce lost the accumulator type projected through WITH")
	}
	comprehension, err := reopened.Query(`CYPHER 25 RETURN allReduce(acc = [''], value IN [] | [item IN [value] | toString(item)], true)`)
	if err != nil || !reflect.DeepEqual(comprehension.Rows, [][]any{{true}}) {
		t.Fatalf("single-file allReduce with typed list-comprehension reducer = %#v, err=%v", comprehension, err)
	}
	aliased, err := reopened.Query(`CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, value IN [] | seed, true)`)
	if err != nil || !reflect.DeepEqual(aliased.Rows, [][]any{{true}}) {
		t.Fatalf("single-file allReduce with a typed WITH alias = %#v, err=%v", aliased, err)
	}
}

func TestSingleFileQuantifiedRelationshipFormsExecuteAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quantified-relationships.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:QuantifiedPerson {name: "A"})-[:QUANTIFIED_KNOWS]->(:QuantifiedPerson {name: "B"})-[:QUANTIFIED_KNOWS]->(:QuantifiedPerson {name: "C"})`); err != nil {
		t.Fatalf("create single-file quantified relationship fixture: %v", err)
	}

	assertForms := func(db *DB) {
		t.Helper()
		for _, test := range []struct {
			name, query string
			want        [][]any
		}{
			{
				name:  "undirected open lower bound",
				query: `CYPHER 25 MATCH (a:QuantifiedPerson)-[:QUANTIFIED_KNOWS]-+(b:QuantifiedPerson) RETURN a.name, b.name ORDER BY a.name, b.name`,
				want:  [][]any{{"A", "B"}, {"A", "C"}, {"B", "A"}, {"B", "C"}, {"C", "A"}, {"C", "B"}},
			},
			{
				name:  "undirected bounded",
				query: `CYPHER 25 MATCH (a:QuantifiedPerson)-[:QUANTIFIED_KNOWS]-{1,3}(b:QuantifiedPerson) RETURN a.name, b.name ORDER BY a.name, b.name`,
				want:  [][]any{{"A", "B"}, {"A", "C"}, {"B", "A"}, {"B", "C"}, {"C", "A"}, {"C", "B"}},
			},
			{
				name:  "directed bounded",
				query: `CYPHER 25 MATCH (a:QuantifiedPerson)-[:QUANTIFIED_KNOWS]->{1,2}(b:QuantifiedPerson) RETURN a.name, b.name ORDER BY a.name, b.name`,
				want:  [][]any{{"A", "B"}, {"A", "C"}, {"B", "C"}},
			},
		} {
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := db.Query(prefix + test.query)
				if err != nil {
					t.Fatalf("%s single-file %s: %v", prefix, test.name, err)
				}
				if prefix != "EXPLAIN " && !reflect.DeepEqual(result.Rows, test.want) {
					t.Errorf("%s single-file %s rows = %#v, want %#v", prefix, test.name, result.Rows, test.want)
				}
			}
		}
	}
	assertForms(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen quantified relationship database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertForms(reopened)
}

func TestSingleFileNodeCompositeRangeLimitStopsAtOrderedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node-composite-range-limit.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`UNWIND range(0, 99) AS age CREATE (:Person {tenant: CASE WHEN age % 2 = 0 THEN 'acme' ELSE 'other' END, age: age})`); err != nil {
		t.Fatalf("create node composite range-limit fixture: %v", err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX person_tenant_age FOR (n:Person) ON (n.tenant, n.age)`); err != nil {
		t.Fatalf("create composite node range index: %v", err)
	}
	check := func() {
		t.Helper()
		for _, test := range []struct {
			query  string
			params cypher.Params
		}{
			{`PROFILE MATCH (n:Person {tenant: 'acme'}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age DESC LIMIT 2`, nil},
			{`PROFILE MATCH (n:Person {tenant: $tenant}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age DESC LIMIT 2`, cypher.Params{"tenant": "acme"}},
		} {
			result, err := database.QueryParams(test.query, test.params)
			want := [][]any{{int64(98)}, {int64(96)}}
			if err != nil || !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("single-file composite node range rows = %#v, err=%v; want %#v", result.Rows, err, want)
			}
			var seek map[string]any
			hasTop := false
			var visit func(any)
			visit = func(value any) {
				switch node := value.(type) {
				case map[string]any:
					if node["operatorType"] == "Top" {
						hasTop = true
					}
					if node["operatorType"] == "NodeIndexSeek" {
						seek = node
					}
					if children, ok := node["children"].([]any); ok {
						for _, child := range children {
							visit(child)
						}
					}
				case []any:
					for _, child := range node {
						visit(child)
					}
				}
			}
			visit(result.Profile)
			if seek == nil || seek["rows"] != int64(50) || seek["dbHits"] != int64(51) || !hasTop {
				t.Fatalf("single-file composite node PROFILE seek = %#v; want full 50-row read/51 hits under Top", seek)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen node composite range-limit file: %v", err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileRelationshipRangeLimitStopsAtOrderedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relationship-range-limit.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`UNWIND range(0, 99) AS weight CREATE ()-[:LINK {tenant: CASE WHEN weight % 2 = 0 THEN 'acme' ELSE 'other' END, weight: weight}]->()`); err != nil {
		t.Fatalf("create relationship range-limit fixture: %v", err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX link_weight FOR ()-[r:LINK]-() ON (r.weight)`); err != nil {
		t.Fatalf("create relationship range index: %v", err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX link_tenant_weight FOR ()-[r:LINK]-() ON (r.tenant, r.weight)`); err != nil {
		t.Fatalf("create composite relationship range index: %v", err)
	}
	check := func() {
		t.Helper()
		for _, test := range []struct {
			query  string
			want   [][]any
			rows   int64
			hits   int64
			params cypher.Params
		}{
			{`PROFILE MATCH (a)-[r:LINK]->(b) WHERE r.weight >= 0 RETURN r.weight ORDER BY r.weight DESC SKIP 1 LIMIT 2`, [][]any{{int64(98)}, {int64(97)}}, 3, 4, nil},
			{`PROFILE MATCH (a)-[r:LINK {tenant: 'acme'}]->(b) WHERE r.weight >= 0 RETURN r.weight ORDER BY r.weight DESC LIMIT 2`, [][]any{{int64(98)}, {int64(96)}}, 2, 3, nil},
			{`PROFILE MATCH (a)-[r:LINK {tenant: $tenant}]->(b) WHERE r.weight >= 0 RETURN r.weight ORDER BY r.weight DESC LIMIT 2`, [][]any{{int64(98)}, {int64(96)}}, 2, 3, cypher.Params{"tenant": "acme"}},
		} {
			result, err := database.QueryParams(test.query, test.params)
			if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("single-file ordered relationship range rows = %#v, err=%v; want %#v", result.Rows, err, test.want)
			}
			var seek map[string]any
			hasSort := false
			var visit func(any)
			visit = func(value any) {
				switch node := value.(type) {
				case map[string]any:
					if node["operatorType"] == "Sort" {
						hasSort = true
					}
					if node["operatorType"] == "DirectedRelationshipIndexSeekByRange" || node["operatorType"] == "DirectedRelationshipIndexSeek" {
						seek = node
					}
					if children, ok := node["children"].([]any); ok {
						for _, child := range children {
							visit(child)
						}
					}
				case []any:
					for _, child := range node {
						visit(child)
					}
				}
			}
			visit(result.Profile)
			if seek == nil || seek["rows"] != test.rows || seek["dbHits"] != test.hits || hasSort {
				t.Fatalf("single-file relationship range PROFILE prefix rows/dbHits = %#v; want %d/%d", seek, test.rows, test.hits)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileGraphTypeAlterReplacesRelationshipPropertyType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-alter-property.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:Person => {name :: STRING}), (:City => {name :: STRING}),
		(:Person)-[:LIVES_IN => {since :: DATE NOT NULL}]->(:City)
	}`); err != nil {
		t.Fatalf("set graph type with required DATE relationship property: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Person {name: 'p1'})-[:LIVES_IN {since: date('2025-01-01')}]->(:City {name: 'c1'})`); err != nil {
		t.Fatalf("create relationship with original DATE type: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER {
		(:Person)-[:LIVES_IN => {since :: ANY NOT NULL}]->(:City)
	}`); err != nil {
		t.Fatalf("replace relationship property type with ANY: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 MATCH ()-[r:LIVES_IN]->() SET r.since = 'tomorrow'`); err != nil {
		t.Fatalf("old relationship property-type constraint remained after ALTER: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Person {name: 'p2'})-[:LIVES_IN {since: 42}]->(:City {name: 'c2'})`); err != nil {
		t.Fatalf("ANY relationship property type rejected INTEGER: %v", err)
	}
	for _, invalid := range []string{
		`CYPHER 25 CREATE (:Person {name: 'p3'})-[:LIVES_IN]->(:City {name: 'c3'})`,
		`CYPHER 25 CREATE (:Person {name: 'p4'})-[:LIVES_IN {since: null}]->(:City {name: 'c4'})`,
	} {
		if _, err := database.Query(invalid); err == nil {
			t.Errorf("ALTER removed the required-property constraint: %s", invalid)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen graph-type ALTER database: %v", err)
	}
	defer database.Close() //nolint:errcheck
	shown, err := database.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "`since` :: ANY NOT NULL") {
		t.Fatalf("reopened graph type did not retain the altered ANY NOT NULL constraint: %#v, err=%v", shown, err)
	}
	result, err := database.Query(`CYPHER 25 MATCH ()-[r:LIVES_IN]->() RETURN r.since ORDER BY toString(r.since)`)
	want := [][]any{{int64(42)}, {"tomorrow"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("reopened graph type rejected altered property values: %#v, err=%v; want %#v", result.Rows, err, want)
	}
	counts, err := database.Query(`MATCH (n) RETURN count(n) AS nodes`)
	if err != nil || !reflect.DeepEqual(counts.Rows, [][]any{{int64(4)}}) {
		t.Fatalf("rejected graph-type writes left partial nodes: %#v, err=%v; want 4 original nodes", counts.Rows, err)
	}
	relationships, err := database.Query(`MATCH ()-[r:LIVES_IN]->() RETURN count(r) AS relationships`)
	if err != nil || !reflect.DeepEqual(relationships.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("rejected graph-type writes left partial relationships: %#v, err=%v; want 2 valid relationships", relationships.Rows, err)
	}
}

func TestSingleFileTransactionalSubqueryCommitsBatchesIndependently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transaction-batches.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [1, 0, 2] AS value CALL (value) { CREATE (:BatchRecord {value: value}) RETURN 1 / value AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed ORDER BY value`
	result, err := d.Query(query)
	if err != nil {
		t.Fatalf("execute independent single-file batches: %v", err)
	}
	wantStatuses := [][]any{{int64(0), false}, {int64(1), true}, {int64(2), true}}
	if !reflect.DeepEqual(result.Rows, wantStatuses) {
		t.Fatalf("single-file batch status rows = %#v, want %#v", result.Rows, wantStatuses)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	committed, err := reopened.Query(`MATCH (n:BatchRecord) RETURN n.value ORDER BY n.value`)
	if err != nil {
		t.Fatalf("read committed batches after reopen: %v", err)
	}
	wantCommitted := [][]any{{int64(1)}, {int64(2)}}
	if !reflect.DeepEqual(committed.Rows, wantCommitted) {
		t.Fatalf("single-file committed batch rows = %#v, want %#v", committed.Rows, wantCommitted)
	}
}

func TestSingleFileDisjointByAutoExplainsAndSchedulesUniqueMergeKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-inference.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE CONSTRAINT auto_person_name IF NOT EXISTS FOR (p:AutoPerson) REQUIRE p.name IS UNIQUE`,
		`CREATE CONSTRAINT auto_movie_title IF NOT EXISTS FOR (m:AutoMovie) REQUIRE m.title IS KEY`,
	} {
		if _, err := database.Query(statement); err != nil {
			t.Fatalf("create AUTO-disjoint uniqueness constraint: %v", err)
		}
	}
	query := `CYPHER 25 UNWIND [
		{person: 'Ada', movie: 'Graph'},
		{person: 'Grace', movie: 'Graph'},
		{person: 'Ada', movie: 'Compiler'},
		{person: 'Lin', movie: 'Logic'}
	] AS item
	CALL (item) {
		MERGE (p:AutoPerson {name: item.person})
		MERGE (m:AutoMovie {title: item.movie})
		CREATE (p)-[:AUTO_ACTS_IN]->(m)
	} IN 3 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	RETURN item.person, item.movie ORDER BY item.person, item.movie`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain AUTO-disjoint single-file batch query: %v", err)
	}
	planText := fmt.Sprint(explained.Plan)
	if !strings.Contains(planText, "TransactionForeach") {
		t.Fatalf("EXPLAIN omitted TransactionForeach: %#v", explained.Plan)
	}
	wantDetails := "IN 3 CONCURRENT TRANSACTIONS OF 1 ROWS DISJOINT BY (item.person, item.movie) ON ERROR FAIL"
	if !strings.Contains(planText, wantDetails) {
		t.Fatalf("EXPLAIN AUTO-inferred keys missing %q: %#v", wantDetails, explained.Plan)
	}
	result, err := database.Query(query)
	wantRows := [][]any{
		{"Ada", "Compiler"}, {"Ada", "Graph"},
		{"Grace", "Graph"}, {"Lin", "Logic"},
	}
	if err != nil || !reflect.DeepEqual(result.Rows, wantRows) {
		t.Fatalf("AUTO-disjoint file-backed rows = %#v, err=%v; want %#v", result.Rows, err, wantRows)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen AUTO-disjoint single-file database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check AUTO-disjoint database integrity: %v", err)
	}
	for _, check := range []struct {
		query string
		want  [][]any
	}{
		{`MATCH (p:AutoPerson) RETURN count(p)`, [][]any{{int64(3)}}},
		{`MATCH (m:AutoMovie) RETURN count(m)`, [][]any{{int64(3)}}},
		{`MATCH (:AutoPerson)-[r:AUTO_ACTS_IN]->(:AutoMovie) RETURN count(r)`, [][]any{{int64(4)}}},
	} {
		stored, err := reopened.Query(check.query)
		if err != nil || !reflect.DeepEqual(stored.Rows, check.want) {
			t.Fatalf("AUTO-disjoint persisted query %q = %#v, err=%v; want %#v", check.query, stored.Rows, err, check.want)
		}
	}
}

func TestSingleFileDisjointByAutoTraversesNestedCallWritesAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-nested-call.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:NestedAutoTarget {id: 1, value: 0})`); err != nil {
		t.Fatalf("create nested-call scheduling fixture: %v", err)
	}
	query := `CYPHER 25 MATCH (node:NestedAutoTarget {id: 1})
	UNWIND [node, node] AS target
	CALL (target) { CALL (target) { SET target.value = target.value + 1 } }
	IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	RETURN target.id`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain nested-call AUTO scheduling: %v", err)
	}
	plan := fmt.Sprint(explained.Plan)
	if !strings.Contains(plan, "DISJOINT BY (target)") {
		t.Fatalf("EXPLAIN omitted nested imported write target from AUTO lock keys: %#v", explained.Plan)
	}
	result, err := database.Query(query)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}, {int64(1)}}) {
		t.Fatalf("nested-call AUTO transactional rows=%#v err=%v", result.Rows, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen nested-call AUTO fixture: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check nested-call AUTO file integrity: %v", err)
	}
	stored, err := reopened.Query(`MATCH (n:NestedAutoTarget {id: 1}) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("nested-call AUTO repeated updates = %#v, err=%v; want serialized value 2", stored.Rows, err)
	}
}

func TestSingleFileDisjointByAutoSchedulesUniqueCreateKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-create-keys.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE CONSTRAINT disjoint_auto_create_email FOR (n:DisjointAutoCreate) REQUIRE n.email IS UNIQUE`); err != nil {
		t.Fatalf("create unique-key fixture constraint: %v", err)
	}
	query := `CYPHER 25 UNWIND [
		{id: 1, email: 'shared'},
		{id: 2, email: 'other'},
		{id: 3, email: 'shared'}
	] AS item
	CALL (item) {
		CREATE (n:DisjointAutoCreate {id: item.id, email: item.email})
		RETURN n.id AS created
	} IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	ON ERROR CONTINUE REPORT STATUS AS status
	RETURN item.id, status.started, status.committed, status.errorMessage ORDER BY item.id`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain AUTO-disjoint constrained CREATE: %v", err)
	}
	plan := fmt.Sprint(explained.Plan)
	if !strings.Contains(plan, "DISJOINT BY (item.email)") {
		t.Fatalf("EXPLAIN did not infer the unique CREATE key: %#v", explained.Plan)
	}
	result, err := database.Query(query)
	if err != nil {
		t.Fatalf("execute AUTO-disjoint constrained CREATE: %v", err)
	}
	if result.RowCount() != 3 {
		t.Fatalf("AUTO-disjoint constrained CREATE returned %d status rows: %#v", result.RowCount(), result.Rows)
	}
	for index, wantCommitted := range []bool{true, true, false} {
		row := result.Rows[index]
		if row[0] != int64(index+1) || row[1] != true || row[2] != wantCommitted {
			t.Fatalf("AUTO-disjoint constrained CREATE status row %d = %#v; want id=%d started=true committed=%v", index, row, index+1, wantCommitted)
		}
		if wantCommitted && row[3] != nil {
			t.Fatalf("successful AUTO-disjoint CREATE batch %d reported error %#v", index+1, row[3])
		}
		if !wantCommitted && row[3] == nil {
			t.Fatalf("rejected duplicate AUTO-disjoint CREATE batch %d omitted its error", index+1)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen AUTO-disjoint CREATE file: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check AUTO-disjoint CREATE file integrity: %v", err)
	}
	stored, err := reopened.Query(`MATCH (n:DisjointAutoCreate) RETURN n.id, n.email ORDER BY n.id`)
	wantStored := [][]any{{int64(1), "shared"}, {int64(2), "other"}}
	if err != nil || !reflect.DeepEqual(stored.Rows, wantStored) {
		t.Fatalf("AUTO-disjoint CREATE persisted rows = %#v, err=%v; want %#v", stored.Rows, err, wantStored)
	}
}

func TestSingleFileDisjointByAutoSerializesUniqueMatchedWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-matched-writes.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE CONSTRAINT disjoint_auto_matched_email FOR (n:DisjointAutoMatched) REQUIRE n.email IS UNIQUE`); err != nil {
		t.Fatalf("create unique-key fixture constraint: %v", err)
	}
	if _, err := database.Query(`CREATE (:DisjointAutoMatched {email: 'alice', value: 0}), (:DisjointAutoMatched {email: 'bob', value: 0})`); err != nil {
		t.Fatalf("create matched-write fixture: %v", err)
	}
	query := `CYPHER 25 UNWIND [
		{email: 'alice', delta: 1},
		{email: 'bob', delta: 10},
		{email: 'alice', delta: 1}
	] AS item
	CALL (item) {
		MATCH (n:DisjointAutoMatched) WHERE n.email = item.email
		SET n.value = n.value + item.delta
	} IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	ON ERROR CONTINUE REPORT STATUS AS status
	RETURN item.email, status.started, status.committed ORDER BY item.email, status.committed`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain AUTO-disjoint matched writes: %v", err)
	}
	if plan := fmt.Sprint(explained.Plan); !strings.Contains(plan, "DISJOINT BY (item.email)") {
		t.Fatalf("EXPLAIN did not infer the unique MATCH key: %#v", explained.Plan)
	}
	result, err := database.Query(query)
	if err != nil {
		t.Fatalf("execute AUTO-disjoint matched writes: %v", err)
	}
	if result.RowCount() != 3 {
		t.Fatalf("AUTO-disjoint matched writes returned %d status rows: %#v", result.RowCount(), result.Rows)
	}
	for _, row := range result.Rows {
		if row[1] != true || row[2] != true {
			t.Fatalf("AUTO-disjoint matched-write status = %#v; want started and committed", row)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen matched-write database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check matched-write database integrity: %v", err)
	}
	stored, err := reopened.Query(`MATCH (n:DisjointAutoMatched) RETURN n.email, n.value ORDER BY n.email`)
	want := [][]any{{"alice", int64(2)}, {"bob", int64(10)}}
	if err != nil || !reflect.DeepEqual(stored.Rows, want) {
		t.Fatalf("AUTO-disjoint matched-write values after reopen = %#v, err=%v; want %#v", stored.Rows, err, want)
	}
}

func TestSingleFileDisjointByAutoSchedulesComputedUniqueCreateKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-computed-create-keys.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE CONSTRAINT disjoint_auto_computed_create_email FOR (n:DisjointAutoComputedCreate) REQUIRE n.email IS UNIQUE`); err != nil {
		t.Fatalf("create unique-key fixture constraint: %v", err)
	}
	query := `CYPHER 25 UNWIND [
		{id: 1, email: 'Ada'},
		{id: 2, email: 'BOB'},
		{id: 3, email: 'ADA'}
	] AS item
	CALL (item) {
		CREATE (n:DisjointAutoComputedCreate {id: item.id, email: toLower(item.email)})
		RETURN n.id AS created
	} IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	ON ERROR CONTINUE REPORT STATUS AS status
	RETURN item.id, status.started, status.committed, status.errorMessage ORDER BY item.id`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain AUTO-disjoint computed CREATE key: %v", err)
	}
	plan := fmt.Sprint(explained.Plan)
	if !strings.Contains(plan, "DISJOINT BY (tolower(item.email))") {
		t.Fatalf("EXPLAIN did not infer the computed unique CREATE key: %#v", explained.Plan)
	}
	result, err := database.Query(query)
	if err != nil {
		t.Fatalf("execute AUTO-disjoint computed CREATE key: %v", err)
	}
	if result.RowCount() != 3 {
		t.Fatalf("AUTO-disjoint computed CREATE returned %d status rows: %#v", result.RowCount(), result.Rows)
	}
	for index, wantCommitted := range []bool{true, true, false} {
		row := result.Rows[index]
		if row[0] != int64(index+1) || row[1] != true || row[2] != wantCommitted {
			t.Fatalf("AUTO-disjoint computed CREATE status row %d = %#v; want id=%d started=true committed=%v", index, row, index+1, wantCommitted)
		}
		if wantCommitted && row[3] != nil {
			t.Fatalf("successful AUTO-disjoint computed CREATE batch %d reported error %#v", index+1, row[3])
		}
		if !wantCommitted && row[3] == nil {
			t.Fatalf("rejected normalized duplicate batch %d omitted its error", index+1)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen computed-key database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check computed-key database integrity: %v", err)
	}
	stored, err := reopened.Query(`MATCH (n:DisjointAutoComputedCreate) RETURN n.id, n.email ORDER BY n.id`)
	wantStored := [][]any{{int64(1), "ada"}, {int64(2), "bob"}}
	if err != nil || !reflect.DeepEqual(stored.Rows, wantStored) {
		t.Fatalf("computed-key CREATE persisted rows = %#v, err=%v; want %#v", stored.Rows, err, wantStored)
	}
}

func TestSingleFileDisjointByAutoSerializesSharedCreateEndpoints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disjoint-auto-endpoints.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:DisjointEndpoint {key: 'shared'}), (:DisjointEndpoint {key: 'other'})`); err != nil {
		t.Fatalf("create endpoint fixture: %v", err)
	}
	query := `CYPHER 25 UNWIND ['shared', 'other', 'shared'] AS key
	MATCH (node:DisjointEndpoint {key: key})
	CALL (node) { CREATE (node)-[:DISJOINT_LINK]->(:DisjointTarget) }
	IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	RETURN key ORDER BY key`
	explained, err := database.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("explain endpoint-scheduled single-file batches: %v", err)
	}
	if plan := fmt.Sprint(explained.Plan); !strings.Contains(plan, "DISJOINT BY (node)") {
		t.Fatalf("EXPLAIN did not expose the imported endpoint lock key: %#v", explained.Plan)
	}
	result, err := database.Query(query)
	wantRows := [][]any{{"other"}, {"shared"}, {"shared"}}
	if err != nil || !reflect.DeepEqual(result.Rows, wantRows) {
		t.Fatalf("endpoint-scheduled rows = %#v, err=%v; want %#v", result.Rows, err, wantRows)
	}
	setQuery := `CYPHER 25 UNWIND ['shared', 'other', 'shared'] AS key
	MATCH (node:DisjointEndpoint {key: key})
	CALL (node) { SET node.counter = coalesce(node.counter, 0) + 1 RETURN node.counter AS counter }
	IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
	RETURN key, counter ORDER BY key, counter`
	setPlan, err := database.Query("EXPLAIN " + setQuery)
	if err != nil {
		t.Fatalf("explain endpoint-scheduled SET batches: %v", err)
	}
	if plan := fmt.Sprint(setPlan.Plan); !strings.Contains(plan, "DISJOINT BY (node)") {
		t.Fatalf("EXPLAIN omitted the SET target lock key: %#v", setPlan.Plan)
	}
	setResult, err := database.Query(setQuery)
	wantSetRows := [][]any{{"other", int64(1)}, {"shared", int64(1)}, {"shared", int64(2)}}
	if err != nil || !reflect.DeepEqual(setResult.Rows, wantSetRows) {
		t.Fatalf("endpoint-scheduled SET rows = %#v, err=%v; want %#v", setResult.Rows, err, wantSetRows)
	}
	serialSetQuery := `UNWIND ['shared', 'shared', 'other'] AS key
	MATCH (node:DisjointEndpoint {key: key})
	CALL (node) { SET node.counter = coalesce(node.counter, 0) + 1 RETURN node.counter AS counter }
	IN TRANSACTIONS OF 3 ROWS
	RETURN key, counter ORDER BY key, counter`
	serialResult, err := database.Query(serialSetQuery)
	wantSerialRows := [][]any{{"other", int64(2)}, {"shared", int64(3)}, {"shared", int64(4)}}
	if err != nil || !reflect.DeepEqual(serialResult.Rows, wantSerialRows) {
		t.Fatalf("single-batch SET rows = %#v, err=%v; want %#v", serialResult.Rows, err, wantSerialRows)
	}
	for _, variant := range []struct {
		name      string
		callScope string
		relType   string
	}{
		{name: "wildcard scope", callScope: `CALL (*) { CREATE (node)-[:DISJOINT_WILDCARD_LINK]->(:DisjointTarget) }`, relType: "DISJOINT_WILDCARD_LINK"},
		{name: "legacy importing WITH", callScope: `CALL { WITH node CREATE (node)-[:DISJOINT_LEGACY_LINK]->(:DisjointTarget) }`, relType: "DISJOINT_LEGACY_LINK"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			variantQuery := `CYPHER 25 UNWIND ['shared', 'other', 'shared'] AS key
			MATCH (node:DisjointEndpoint {key: key})
			` + variant.callScope + `
			IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
			RETURN key ORDER BY key`
			variantPlan, err := database.Query("EXPLAIN " + variantQuery)
			if err != nil {
				t.Fatalf("explain %s transaction batches: %v", variant.name, err)
			}
			if plan := fmt.Sprint(variantPlan.Plan); !strings.Contains(plan, "DISJOINT BY (node)") {
				t.Fatalf("EXPLAIN omitted the imported endpoint lock key for %s: %#v", variant.name, variantPlan.Plan)
			}
			variantResult, err := database.Query(variantQuery)
			if err != nil || !reflect.DeepEqual(variantResult.Rows, wantRows) {
				t.Fatalf("%s endpoint-scheduled rows = %#v, err=%v; want %#v", variant.name, variantResult.Rows, err, wantRows)
			}
		})
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen endpoint-scheduled database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check endpoint-scheduled database integrity: %v", err)
	}
	count, err := reopened.Query(`MATCH (:DisjointEndpoint)-[r:DISJOINT_LINK]->(:DisjointTarget) RETURN count(r)`)
	if err != nil || !reflect.DeepEqual(count.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("persisted endpoint writes = %#v, err=%v; want three committed relationships", count.Rows, err)
	}
	for _, relType := range []string{"DISJOINT_WILDCARD_LINK", "DISJOINT_LEGACY_LINK"} {
		persisted, err := reopened.Query(`MATCH (:DisjointEndpoint)-[r:` + relType + `]->(:DisjointTarget) RETURN count(r)`)
		if err != nil || !reflect.DeepEqual(persisted.Rows, [][]any{{int64(3)}}) {
			t.Fatalf("persisted %s endpoint writes = %#v, err=%v; want three committed relationships", relType, persisted.Rows, err)
		}
	}
	updated, err := reopened.Query(`MATCH (node:DisjointEndpoint) RETURN node.key, node.counter ORDER BY node.key`)
	if err != nil || !reflect.DeepEqual(updated.Rows, [][]any{{"other", int64(2)}, {"shared", int64(4)}}) {
		t.Fatalf("persisted endpoint SETs = %#v, err=%v; want shared=4, other=2", updated.Rows, err)
	}
}

func TestSingleFileConcurrentLabelCommitsRebaseAndSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent-label-rebase.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:ConcurrentLabelBase {id: 1})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:ConcurrentLabelBase {id: 2})`); err != nil {
		t.Fatal(err)
	}

	first := database.BeginWorking()
	second := database.BeginWorking()
	firstQuery, err := cypher.Parse(`MATCH (n:ConcurrentLabelBase {id: 1}) SET n:ConcurrentLabelFirst`)
	if err != nil {
		t.Fatal(err)
	}
	secondQuery, err := cypher.Parse(`MATCH (n:ConcurrentLabelBase {id: 2}) SET n:ConcurrentLabelSecond`)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		work  *WorkingTxn
		query *cypher.Query
	}{
		"first":  {work: first, query: firstQuery},
		"second": {work: second, query: secondQuery},
	} {
		if _, err := cypher.Exec(test.work.Work, test.query); err != nil {
			t.Fatalf("execute %s snapshot label write: %v", name, err)
		}
	}
	if err := database.CommitWorking(first); err != nil {
		t.Fatalf("commit first label write: %v", err)
	}
	if err := database.CommitWorking(second); err != nil {
		t.Fatalf("rebase and commit second label write: %v", err)
	}

	check := func() {
		t.Helper()
		result, err := database.Query(`MATCH (n:ConcurrentLabelBase) RETURN labels(n), n.id`)
		want := [][]any{
			{[]any{"ConcurrentLabelBase", "ConcurrentLabelFirst"}, int64(1)},
			{[]any{"ConcurrentLabelBase", "ConcurrentLabelSecond"}, int64(2)},
		}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("rebased single-file labels = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check()
}

func TestSingleFileTransactionalSubqueryAcceptsMaxIntBatchSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transaction-max-batch.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [1, 2] AS value CALL (value) { CREATE (:MaxBatchRecord {value: value}) RETURN value AS written } IN TRANSACTIONS OF 9223372036854775807 ROWS RETURN written ORDER BY written`
	result, err := database.Query(query)
	want := [][]any{{int64(1)}, {int64(2)}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("max-int single-file transaction batch rows = %#v, err=%v; want %#v", result.Rows, err, want)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database after max-int batch: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after max-int batch: %v", err)
	}
	stored, err := reopened.Query(`MATCH (n:MaxBatchRecord) RETURN n.value ORDER BY n.value`)
	if err != nil || !reflect.DeepEqual(stored.Rows, want) {
		t.Fatalf("max-int batch persisted rows = %#v, err=%v; want %#v", stored.Rows, err, want)
	}
}

func TestSingleFileTransactionalSubqueryFailPreservesOnlyCommittedBatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transaction-failure.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [1, 0, 2] AS value CALL (value) { CREATE (:BatchFailure {value: value}) RETURN 1 / value AS quotient } IN TRANSACTIONS OF 1 ROW RETURN value`
	if _, err := d.Query(query); err == nil || !strings.Contains(strings.ToLower(err.Error()), "division by zero") {
		t.Fatalf("failing batch query error = %v, want division by zero", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database after batch failure: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	committed, err := reopened.Query(`MATCH (n:BatchFailure) RETURN n.value ORDER BY n.value`)
	if err != nil {
		t.Fatalf("read committed batches after reopen: %v", err)
	}
	want := [][]any{{int64(1)}}
	if !reflect.DeepEqual(committed.Rows, want) {
		t.Fatalf("single-file rows after failed transactional batch = %#v, want only prior committed batch %#v", committed.Rows, want)
	}
}

func TestSingleFileTransactionalSubqueryBreakPersistsStatusAndCommittedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transaction-break.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [1, 0, 2] AS value CALL (value) { CREATE (:BatchBreak {value: value}) RETURN 1 / value AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN value, status.started, status.committed ORDER BY value`
	result, err := d.Query(query)
	if err != nil {
		t.Fatalf("execute BREAK batches on a single-file database: %v", err)
	}
	wantStatuses := [][]any{{int64(0), true, false}, {int64(1), true, true}, {int64(2), false, false}}
	if !reflect.DeepEqual(result.Rows, wantStatuses) {
		t.Fatalf("single-file BREAK status rows = %#v, want %#v", result.Rows, wantStatuses)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database after BREAK: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	committed, err := reopened.Query(`MATCH (n:BatchBreak) RETURN n.value ORDER BY n.value`)
	if err != nil {
		t.Fatalf("read committed prefix after reopen: %v", err)
	}
	wantCommitted := [][]any{{int64(1)}}
	if !reflect.DeepEqual(committed.Rows, wantCommitted) {
		t.Fatalf("single-file rows after BREAK = %#v, want only committed prefix %#v", committed.Rows, wantCommitted)
	}
}

func TestSingleFileCompositeRangeSeekIntersectsBothBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "composite-bounds.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX record_tenant_score FOR (n:RangeRecord) ON (n.tenant, n.score)`,
		`CREATE RANGE INDEX route_tenant_score FOR ()-[r:RangeRoute]-() ON (r.tenant, r.score)`,
		`CREATE (:RangeRecord {tenant: "wanted", score: 1}), (:RangeRecord {tenant: "wanted", score: 2}), (:RangeRecord {tenant: "wanted", score: 3}), (:RangeRecord {tenant: "other", score: 2})`,
		`CREATE (a:RangeAnchor {id: 1}), (b:RangeTarget {id: 1}), (c:RangeTarget {id: 2}), (e:RangeTarget {id: 3}), (a)-[:RangeRoute {tenant: "wanted", score: 1}]->(b), (a)-[:RangeRoute {tenant: "wanted", score: 2}]->(c), (a)-[:RangeRoute {tenant: "wanted", score: 3}]->(e)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("setup query %q: %v", query, err)
		}
	}
	assertQueries := func(db *DB) {
		t.Helper()
		for _, test := range []struct {
			query, property, wantDetails string
			want                         [][]any
		}{
			{`PROFILE MATCH (n:RangeRecord) WHERE n.tenant = "wanted" AND n.score >= 1 AND n.score <= 2 RETURN n.score ORDER BY n.score`, "n.score", "score >= 1, score <= 2", [][]any{{int64(1)}, {int64(2)}}},
			{`PROFILE MATCH (:RangeAnchor)-[r:RangeRoute]->(:RangeTarget) WHERE r.tenant = "wanted" AND r.score >= 1 AND r.score <= 2 RETURN r.score ORDER BY r.score`, "r.score", "score >= 1, score <= 2", [][]any{{int64(1)}, {int64(2)}}},
		} {
			result, err := db.Query(test.query)
			if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("single-file composite bounded result = %#v, err=%v; want %#v", result.Rows, err, test.want)
			}
			plan := result.Profile
			if plan == nil || !strings.Contains(fmt.Sprint(plan), test.wantDetails) || strings.Contains(fmt.Sprint(plan), "Filter") {
				t.Fatalf("single-file composite plan for %s did not apply both bounds in the seek: %#v", test.property, plan)
			}
		}
	}
	assertQueries(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer d.Close() //nolint:errcheck
	assertQueries(d)
}

func TestSingleFileOrderedRangeExpandsFromInteriorNode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "interior-range-order.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX person_age FOR (n:Person) ON (n.age)`,
		`CREATE (:Person {age: 40}), (:Person {age: 20}), (:Person {age: 30}), (:Person {age: 25}), (:Root)`,
		`MATCH (root:Root), (n:Person) WHERE n.age IN [20, 30, 40] CREATE (root)-[:S]->(n)-[:R]->(:Target), (n)-[:R]->(:Target)`,
		`MATCH (a:Person {age: 20}) CREATE (a)-[:M]->(b:Companion), (b)-[:R]->(:Target), (b)-[:R]->(:Target)`,
		`MATCH (a:Person {age: 25}) CREATE (a)-[:M]->(:Companion)`,
		`MATCH (a:Person {age: 30}) CREATE (a)-[:M]->(b:Companion), (b)-[:R]->(:Target), (b)-[:R]->(:Target)`,
		`MATCH (a:Person {age: 40}) CREATE (a)-[:M]->(b:Companion), (b)-[:R]->(:Target), (b)-[:R]->(:Target)`,
		`CREATE (:InteriorRoot)-[:S {weight: 7}]->(:InteriorLeft {name: 'left', active: true})-[:M {kind: 'center'}]->(:InteriorMid {name: 'middle'})-[:R]->(:InteriorTarget)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("single-file setup query %q: %v", query, err)
		}
	}
	assertPlansAndRows := func(database *DB) {
		t.Helper()
		for _, tc := range []struct {
			name          string
			query         string
			want          [][]any
			optionalCount int
			wantInto      bool
		}{
			{
				name: "MATCH",
				query: `MATCH (n:Person) WHERE n.age >= 20 WITH n ORDER BY n.age LIMIT 100 ` +
					`MATCH (:Root)-[:S]->(n)-[:R]->(:Target) RETURN n.age ORDER BY n.age`,
				want: [][]any{{int64(20)}, {int64(20)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}},
			},
			{
				name: "OPTIONAL MATCH",
				query: `MATCH (n:Person) WHERE n.age >= 20 WITH n ORDER BY n.age LIMIT 100 ` +
					`OPTIONAL MATCH (:Root)-[:S]->(n)-[:R]->(:Target) RETURN n.age ORDER BY n.age`,
				want:          [][]any{{int64(20)}, {int64(20)}, {int64(25)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}},
				optionalCount: 1,
			},
			{
				name: "two bound interior nodes",
				query: `MATCH (a:Person) WHERE a.age >= 20 MATCH (a)-[:M]->(b) ` +
					`WITH a,b ORDER BY a.age LIMIT 100 ` +
					`MATCH (:Root)-[:S]->(a)-[:M]->(b)-[:R]->(:Target) RETURN a.age ORDER BY a.age`,
				want:     [][]any{{int64(20)}, {int64(20)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}},
				wantInto: true,
			},
			{
				name: "OPTIONAL MATCH with two bound interior nodes",
				query: `MATCH (a:Person) WHERE a.age >= 20 MATCH (a)-[:M]->(b) ` +
					`WITH a,b ORDER BY a.age LIMIT 100 ` +
					`OPTIONAL MATCH (:Root)-[:S]->(a)-[:M]->(b)-[:R]->(:Target) RETURN a.age ORDER BY a.age`,
				want:          [][]any{{int64(20)}, {int64(20)}, {int64(25)}, {int64(30)}, {int64(30)}, {int64(40)}, {int64(40)}},
				optionalCount: 1,
				wantInto:      true,
			},
		} {
			explained, err := database.Query("EXPLAIN " + tc.query)
			if err != nil {
				t.Fatalf("single-file EXPLAIN %s: %v", tc.name, err)
			}
			if plan := fmt.Sprint(explained.Plan); strings.Contains(plan, "Sort") || !strings.Contains(plan, "NodeIndexSeekByRange") || !strings.Contains(plan, "Limit") || tc.wantInto && !strings.Contains(plan, "Expand(Into)") {
				t.Errorf("single-file EXPLAIN %s lost ordered range expansion or retained Sort: %s", tc.name, plan)
			}
			profiled, err := database.Query("PROFILE " + tc.query)
			if err != nil || !reflect.DeepEqual(profiled.Rows, tc.want) {
				t.Errorf("single-file PROFILE %s rows = %#v, err=%v; want %#v", tc.name, profiled.Rows, err, tc.want)
			}
			profile := fmt.Sprint(profiled.Profile)
			if strings.Contains(profile, "Sort") || !strings.Contains(profile, "NodeIndexSeekByRange") || !strings.Contains(profile, "Limit") || strings.Count(profile, "operatorType:Optional") != tc.optionalCount || tc.wantInto && !strings.Contains(profile, "Expand(Into)") {
				t.Errorf("single-file PROFILE %s plan mismatch: %s", tc.name, profile)
			}
		}
	}
	assertAnchoredPropertyMaps := func(database *DB) {
		t.Helper()
		query := `MATCH (a:InteriorLeft {name: "left"}), (b:InteriorMid {name: "middle"}) ` +
			`MATCH (:InteriorRoot)-[:S {weight: $weight}]->(a:InteriorLeft {active: true})-[:M {kind: "center"}]->(b:InteriorMid)-[:R]->(:InteriorTarget) ` +
			`RETURN a.name, b.name`
		params := cypher.Params{"weight": int64(7)}
		explained, err := database.QueryParams("EXPLAIN "+query, params)
		if err != nil || !strings.Contains(fmt.Sprint(explained.Plan), "Expand(Into)") {
			t.Fatalf("single-file EXPLAIN for anchored literal/parameter maps = %v, err=%v", explained.Plan, err)
		}
		profiled, err := database.QueryParams("PROFILE "+query, params)
		if err != nil || !reflect.DeepEqual(profiled.Rows, [][]any{{"left", "middle"}}) || !strings.Contains(fmt.Sprint(profiled.Profile), "Expand(Into)") {
			t.Fatalf("single-file PROFILE for anchored literal/parameter maps rows=%#v plan=%v err=%v", profiled.Rows, profiled.Profile, err)
		}
	}
	assertPlansAndRows(d)
	assertAnchoredPropertyMaps(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer d.Close() //nolint:errcheck
	assertPlansAndRows(d)
	assertAnchoredPropertyMaps(d)
}

func TestSingleFileRangeOrderThroughOptionalQuantifiedExpansionIsFramed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-quantified-order.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX optional_order_age FOR (n:OptionalOrderPerson) ON (n.age)`,
		`CREATE (:OptionalOrderPerson {age: 30}), (:OptionalOrderPerson {age: 10}), (:OptionalOrderPerson {age: 40}), (:OptionalOrderPerson {age: 20})`,
		`MATCH (a:OptionalOrderPerson {age: 10}), (b:OptionalOrderPerson {age: 30}), (c:OptionalOrderPerson {age: 40}) CREATE (a)-[:OPTIONAL_ORDER_HOP]->(b)-[:OPTIONAL_ORDER_HOP]->(c)`,
		`CREATE (:OptionalOrderOther)-[:OPTIONAL_ORDER_HOP]->(:OptionalOrderOther)-[:OPTIONAL_ORDER_HOP]->(:OptionalOrderOther)`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("single-file optional quantified order setup %q: %v", query, err)
		}
	}
	assertPlansAndRows := func(db *DB) {
		t.Helper()
		for _, test := range []struct {
			name, query string
			wantSorts   int
			wantRows    [][]any
		}{
			{
				name:  "optional QPP anchored to indexed input",
				query: `MATCH (n:OptionalOrderPerson) WHERE n.age >= 0 OPTIONAL MATCH (n)-[:OPTIONAL_ORDER_HOP]->{1,2}(m) RETURN n.age AS age ORDER BY age`,
				wantRows: [][]any{
					{int64(10)}, {int64(10)}, {int64(20)}, {int64(30)}, {int64(40)},
				},
			},
			{
				name:  "disconnected simple optional QPP preserves order",
				query: `MATCH (n:OptionalOrderPerson) WHERE n.age >= 0 OPTIONAL MATCH (x:OptionalOrderOther)-[:OPTIONAL_ORDER_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
				wantRows: [][]any{
					{int64(10)}, {int64(10)}, {int64(10)},
					{int64(20)}, {int64(20)}, {int64(20)},
					{int64(30)}, {int64(30)}, {int64(30)},
					{int64(40)}, {int64(40)}, {int64(40)},
				},
			},
			{
				name:     "disconnected optional QPP null extension preserves order",
				query:    `MATCH (n:OptionalOrderPerson) WHERE n.age >= 0 OPTIONAL MATCH (x:AbsentOptionalOrderOther)-[:OPTIONAL_ORDER_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
				wantRows: [][]any{{int64(10)}, {int64(20)}, {int64(30)}, {int64(40)}},
			},
		} {
			for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
				result, err := db.Query(prefix + test.query)
				if err != nil {
					t.Fatalf("single-file %s %s: %v", test.name, prefix, err)
				}
				plan := result.Plan
				if prefix == "PROFILE " {
					plan = result.Profile
				}
				planText := fmt.Sprint(plan)
				if prefix != "" && strings.Count(planText, "operatorType:Sort") != test.wantSorts {
					t.Errorf("single-file %s %s Sort count = %d, want %d: %s", test.name, prefix, strings.Count(planText, "operatorType:Sort"), test.wantSorts, planText)
				}
				if prefix != "EXPLAIN " && test.wantRows != nil && !reflect.DeepEqual(result.Rows, test.wantRows) {
					t.Errorf("single-file %s %s rows = %#v, want %#v", test.name, prefix, result.Rows, test.wantRows)
				}
			}
		}
	}
	assertPlansAndRows(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen optional quantified order database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertPlansAndRows(reopened)
}

func TestSingleFileCompositeRangeSeekUsesMultipleEqualityPrefixProperties(t *testing.T) {
	path := filepath.Join(t.TempDir(), "composite-multi-prefix.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX multi_record_region_tenant_score FOR (n:MultiRangeRecord) ON (n.region, n.tenant, n.score)`,
		`CREATE RANGE INDEX multi_route_region_tenant_score FOR ()-[r:MULTI_RANGE_ROUTE]-() ON (r.region, r.tenant, r.score)`,
		`UNWIND ["north", "south"] AS region UNWIND ["wanted", "other"] AS tenant UNWIND range(0, 7) AS score CREATE (:MultiRangeRecord {region: region, tenant: tenant, score: score})`,
		`CREATE (a:MultiRangeAnchor {id: 1}) WITH a UNWIND ["north", "south"] AS region UNWIND ["wanted", "other"] AS tenant UNWIND range(0, 7) AS score CREATE (a)-[:MULTI_RANGE_ROUTE {region: region, tenant: tenant, score: score}]->(:MultiRangeTarget)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("single-file composite prefix setup %q: %v", query, err)
		}
	}

	assertQueries := func(database *DB) {
		t.Helper()
		for _, test := range []struct {
			name, query, indexName string
		}{
			{
				name:      "node",
				query:     `PROFILE MATCH (n:MultiRangeRecord) WHERE n.region = "north" AND n.tenant = "wanted" AND n.score >= 3 AND n.score <= 6 RETURN n.score ORDER BY n.score`,
				indexName: "multi_record_region_tenant_score",
			},
			{
				name:      "relationship",
				query:     `PROFILE MATCH (:MultiRangeAnchor {id: 1})-[r:MULTI_RANGE_ROUTE]->(:MultiRangeTarget) WHERE r.region = "north" AND r.tenant = "wanted" AND r.score >= 3 AND r.score <= 6 RETURN r.score ORDER BY r.score`,
				indexName: "multi_route_region_tenant_score",
			},
		} {
			result, err := database.Query(test.query)
			want := [][]any{{int64(3)}, {int64(4)}, {int64(5)}, {int64(6)}}
			if err != nil || !reflect.DeepEqual(result.Rows, want) {
				t.Fatalf("single-file %s composite prefix rows = %#v, err=%v; want %#v", test.name, result.Rows, err, want)
			}
			profile := fmt.Sprint(result.Profile)
			if !strings.Contains(profile, test.indexName) || !strings.Contains(profile, "region = north") || !strings.Contains(profile, "tenant = wanted") || !strings.Contains(profile, "score >= 3") || !strings.Contains(profile, "score <= 6") || strings.Contains(profile, "Filter") {
				t.Fatalf("single-file %s composite plan did not use the complete two-field prefix and both range bounds: %s", test.name, profile)
			}
		}
		for _, query := range []string{
			`EXPLAIN MATCH (n:MultiRangeRecord) WHERE n.region = "north" AND n.score >= 3 RETURN n.score`,
			`EXPLAIN MATCH ()-[r:MULTI_RANGE_ROUTE]->() WHERE r.region = "north" AND r.score >= 3 RETURN r.score`,
		} {
			result, err := database.Query(query)
			if err != nil {
				t.Fatalf("single-file incomplete composite prefix EXPLAIN %q: %v", query, err)
			}
			if strings.Contains(fmt.Sprint(result.Plan), "multi_record_region_tenant_score") || strings.Contains(fmt.Sprint(result.Plan), "multi_route_region_tenant_score") {
				t.Fatalf("single-file planner skipped an unconstrained composite-prefix property: %s", fmt.Sprint(result.Plan))
			}
		}
	}
	assertQueries(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file multi-prefix database: %v", err)
	}
	defer d.Close() //nolint:errcheck
	assertQueries(d)
}

func TestOpenAutomaticallySelectsGqliteBackend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "automatic.gqlite")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Automatic)`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		t.Fatal("Open(.gqlite) created a directory instead of a file")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Stats().Nodes != 1 {
		t.Fatalf("automatic .gqlite reopen stats = %+v", reopened.Stats())
	}
}

func TestSingleFileStatsGraphCountsReportIndexCardinality(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats-index-cardinality.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX stats_person_name FOR (n:StatsPerson) ON (n.name)`,
		`CREATE RANGE INDEX stats_person_name_age FOR (n:StatsPerson) ON (n.name, n.age)`,
		`CREATE RANGE INDEX stats_link_weight FOR ()-[r:STATS_LINK]-() ON (r.weight)`,
		`CREATE RANGE INDEX stats_link_weight_kind FOR ()-[r:STATS_LINK]-() ON (r.weight, r.kind)`,
		`CREATE (a:StatsPerson {name: 'Ada', age: 36}), (b:StatsPerson {name: 'Ada', age: 36}), (c:StatsPerson {name: 'Bob', age: 35}), (:StatsPerson)`,
		`CREATE (:StatsLinkStart)-[:STATS_LINK {weight: 1, kind: 'reply'}]->(:StatsLinkEnd), (:StatsLinkStart)-[:STATS_LINK {weight: 1, kind: 'reply'}]->(:StatsLinkEnd), (:StatsLinkStart)-[:STATS_LINK]->(:StatsLinkEnd)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("single-file index-stat fixture query %q: %v", query, err)
		}
	}
	_, graphSnapshot := d.ds.Snapshot()
	for _, input := range []struct {
		name       string
		graph      *graph.Graph
		indexType  string
		tokens     any
		properties any
	}{
		{name: "nil graph", graph: nil, indexType: "RANGE", tokens: []string{"StatsPerson"}, properties: []string{"name"}},
		{name: "lookup index", graph: graphSnapshot, indexType: "LOOKUP", tokens: []string{"StatsPerson"}, properties: []string{"name"}},
		{name: "no properties", graph: graphSnapshot, indexType: "RANGE", tokens: []string{"StatsPerson"}, properties: []string{}},
		{name: "no schema tokens", graph: graphSnapshot, indexType: "RANGE", tokens: []string{}, properties: []string{"name"}},
	} {
		t.Run(input.name, func(t *testing.T) {
			if total, unique := graphIndexCardinality(input.graph, input.indexType, "NODE", input.tokens, input.properties); total != 0 || unique != 0 {
				t.Fatalf("empty index cardinality = (%d, %d), want (0, 0)", total, unique)
			}
		})
	}
	if total, unique := graphIndexCardinality(graphSnapshot, "RANGE", "NODE", []string{"StatsPerson", "StatsPerson"}, []string{"name"}); total != 3 || unique != 2 {
		t.Fatalf("duplicate schema-token index cardinality = (%d, %d), want (3, 2)", total, unique)
	}
	if got := statsStringSlice([]any{"name", 1, "age"}); !reflect.DeepEqual(got, []string{"name", "age"}) {
		t.Fatalf("filtered statistics strings = %#v, want [name age]", got)
	}
	if got := statsStringSlice(42); got != nil {
		t.Fatalf("unsupported statistics string slice = %#v, want nil", got)
	}
	assertIndexCounts := func(database *DB) {
		t.Helper()
		result, queryErr := database.Query(`CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data`)
		if queryErr != nil || result.RowCount() != 1 {
			t.Fatalf("GRAPH COUNTS result=%#v err=%v", result, queryErr)
		}
		indexes := result.Rows[0][0].(map[string]any)["indexes"].([]any)
		want := map[string][2]int64{
			"StatsPerson|name":       {3, 2},
			"StatsPerson|name,age":   {3, 2},
			"STATS_LINK|weight":      {2, 1},
			"STATS_LINK|weight,kind": {2, 1},
		}
		for _, raw := range indexes {
			index := raw.(map[string]any)
			if index["indexType"] != "RANGE" {
				continue
			}
			tokens, _ := index["labels"].([]any)
			if relationshipTypes, ok := index["relationshipTypes"].([]any); ok {
				tokens = relationshipTypes
			}
			properties, _ := index["properties"].([]any)
			if len(tokens) == 0 || len(properties) == 0 {
				continue
			}
			key := fmt.Sprint(tokens[0]) + "|" + strings.Join(statsStringSlice(properties), ",")
			if expected, ok := want[key]; ok {
				if index["totalSize"] != expected[0] || index["estimatedUniqueSize"] != expected[1] {
					t.Errorf("index stats for %s = (%v, %v), want (%d, %d)", key, index["totalSize"], index["estimatedUniqueSize"], expected[0], expected[1])
				}
				delete(want, key)
			}
		}
		if len(want) != 0 {
			t.Errorf("missing index statistics: %v; rows=%#v", want, indexes)
		}
	}
	assertIndexCounts(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen stats index database: %v", err)
	}
	defer d.Close() //nolint:errcheck
	assertIndexCounts(d)
}

func TestSingleFilePointIndexesSeekAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "point-indexes.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE POINT INDEX place_location FOR (n:PointPlace) ON (n.location)`,
		`CREATE POINT INDEX route_location FOR ()-[r:POINT_ROUTE]-() ON (r.location)`,
		`CREATE (anchor:PointAnchor {id: 1}), (p0:PointPlace {id: -2, location: point({x: -2.0, y: 0.0})}), (p1:PointPlace {id: -1, location: point({x: -1.0, y: 0.0})}), (p2:PointPlace {id: 0, location: point({x: 0.0, y: 0.0})}), (p3:PointPlace {id: 1, location: point({x: 1.0, y: 0.0})}), (p4:PointPlace {id: 2, location: point({x: 2.0, y: 0.0})})`,
		`MATCH (anchor:PointAnchor), (place:PointPlace) CREATE (anchor)-[:POINT_ROUTE {location: place.location}]->(place)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("single-file POINT setup query %q: %v", query, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file POINT indexes: %v", err)
	}
	defer d.Close() //nolint:errcheck
	for _, test := range []struct {
		name, query, index string
		want               [][]any
	}{
		{
			name:  "node",
			query: `PROFILE MATCH (n:PointPlace) WHERE point.distance(n.location, point({x: 0.0, y: 0.0})) < 2 RETURN n.id ORDER BY n.id`,
			index: "point index place_location",
			want:  [][]any{{int64(-1)}, {int64(0)}, {int64(1)}},
		},
		{
			name:  "relationship",
			query: `PROFILE MATCH (:PointAnchor)-[r:POINT_ROUTE]->(n:PointPlace) WHERE point.distance(r.location, point({x: 0.0, y: 0.0})) < 2 RETURN n.id ORDER BY n.id`,
			index: "point index route_location",
			want:  [][]any{{int64(-1)}, {int64(0)}, {int64(1)}},
		},
	} {
		result, err := d.Query(test.query)
		if err != nil {
			t.Fatalf("single-file %s POINT query: %v", test.name, err)
		}
		if !reflect.DeepEqual(result.Rows, test.want) {
			t.Errorf("single-file %s POINT rows = %#v, want %#v", test.name, result.Rows, test.want)
		}
		if plan := fmt.Sprint(result.Profile); !strings.Contains(plan, test.index) || !strings.Contains(plan, "IndexSeekByRange") {
			t.Errorf("single-file %s POINT profile did not use rebuilt index %q: %s", test.name, test.index, plan)
		}
	}
}

func TestOpenSingleFilePersistsFulltextAndVectorCatalogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalogs.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`SHOW INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range result.Rows {
		if len(row) > 1 {
			if name, ok := row[1].(string); ok {
				seen[name] = true
			}
		}
	}
	if !seen["docs"] || !seen["embeddings"] {
		t.Fatalf("reopened catalog names = %#v, rows=%#v", seen, result.Rows)
	}
}

func TestSingleFileSearchIndexesAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parameterized-search.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE (:SearchDoc {title: "graph alpha", embedding: [1.0, 0.0]})`,
		`CREATE FULLTEXT INDEX search_text FOR (n:SearchDoc) ON EACH [n.title]`,
		`CREATE VECTOR INDEX search_vector FOR (n:SearchDoc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("single-file setup %q: %v", query, err)
		}
	}
	check := func() {
		t.Helper()
		for _, test := range []struct {
			name, query, index string
		}{
			{name: "fulltext", query: `CYPHER 25 MATCH (n:SearchDoc) SEARCH n IN (FULLTEXT INDEX $index FOR "alpha" LIMIT 1) RETURN n.title`, index: "search_text"},
			{name: "vector", query: `CYPHER 25 MATCH (n:SearchDoc) SEARCH n IN (VECTOR INDEX search_vector FOR [1.0, 0.0] LIMIT 1) RETURN n.title`, index: "search_vector"},
		} {
			result, err := database.QueryParams(test.query, cypher.Params{"index": test.index})
			if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"graph alpha"}}) {
				t.Errorf("standalone-file %s SEARCH = %#v, want graph alpha; err=%v", test.name, result, err)
			}
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen standalone SEARCH file: %v", err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileBinaryVectorExpansionControlsRescoringAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary-vector-expansion.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE VECTOR INDEX binary_embeddings FOR (n:BinaryExpansion) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine', 'vector.quantization.type': 'binary', 'vector.default_search_expansion_factor': 1.0}}`,
		`CREATE (:BinaryExpansion {name: 'sign-first', embedding: [0.1, 1.0]}), (:BinaryExpansion {name: 'sign-second', embedding: [0.2, 1.0]}), (:BinaryExpansion {name: 'exact-first', embedding: [1.0, 0.1]}), (:BinaryExpansion {name: 'exact-second', embedding: [1.0, 0.2]})`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("seed single-file binary vector query: %v", err)
		}
	}
	assertExactResult := func(db *DB) {
		t.Helper()
		result, err := db.Query(`CALL db.index.vector.queryNodes('binary_embeddings', 1, [1.0, 0.0]) YIELD node, score RETURN node.name, score`)
		if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != "exact-first" {
			t.Fatalf("binary factor=1 result = %#v, err=%v; want exact-first", result.Rows, err)
		}
		if score, ok := result.Rows[0][1].(float64); !ok || score < 0.99 || score >= 1 {
			t.Fatalf("binary factor=1 score = %#v; want exact original-vector score", result.Rows[0][1])
		}
	}
	assertExactResult(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen binary-vector file: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertExactResult(reopened)
}

func TestRestoreSingleFileRoundTrip(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.gqlite")
	d, err := OpenSingleFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Restored {ok: true})`); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.gqlite")
	if err := d.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "destination.gqlite")
	if err := RestoreSingleFile(backup, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenSingleFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	res, err := restored.Query(`MATCH (n:Restored) RETURN n.ok`)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != true {
		t.Fatalf("restored single-file result=%+v err=%v", res.Rows, err)
	}
}

func TestSingleFileLocalTimePatternLocalizedZoneNames(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "local-time-zones.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	result, err := database.Query(`CYPHER 25 RETURN
		toString(localtime('12:34:56 PST', 'HH:mm:ss z')),
		toString(localtime('12:34:56 PDT', 'HH:mm:ss z')),
		toString(localtime('12:34:56 Pacific Time', 'HH:mm:ss vvvv'))`)
	if err != nil {
		t.Fatalf("localtime localized zone-name query on standalone file: %v", err)
	}
	want := [][]any{{"12:34:56", "12:34:56", "12:34:56"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("localtime localized zone-name rows = %#v, want %#v", result.Rows, want)
	}
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(location)
	expectedOffset := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, location).Format("-07:00")
	zoned, err := database.Query(`CYPHER 25 RETURN
		toString(time({hour: 12, timezone: 'America/Los_Angeles'})),
		toString(time('12:34:56 Pacific Time', 'HH:mm:ss vvvv')),
		toString(time('12:34:56 PST', 'HH:mm:ss z'))`)
	if err != nil {
		t.Fatalf("zoned time timezone query on standalone file: %v", err)
	}
	wantZoned := [][]any{{"12:00:00" + expectedOffset, "12:34:56Z", "12:34:56Z"}}
	if !reflect.DeepEqual(zoned.Rows, wantZoned) {
		t.Fatalf("zoned time timezone rows = %#v, want %#v", zoned.Rows, wantZoned)
	}
	if _, err := database.Query(`CYPHER 25 RETURN localtime('12:34:56 Not A Zone', 'HH:mm:ss zzzz')`); err == nil {
		t.Fatal("localtime accepted an unknown localized timezone name")
	}
}

func TestSingleFileDynamicLabelLookupSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dynamic-label-lookup.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		labels []any
		name   string
	}{{[]any{"Person", "Member"}, "both"}, {[]any{"Person"}, "person-only"}, {[]any{"Member"}, "member-only"}} {
		if _, err := database.QueryParams(`CYPHER 25 CREATE (n:$($labels) {name: $name})`, cypher.Params{"labels": row.labels, "name": row.name}); err != nil {
			t.Fatalf("create dynamic-label node %q: %v", row.name, err)
		}
	}
	query := `CYPHER 25 MATCH (n:$($wanted)) RETURN n.name ORDER BY n.name`
	params := cypher.Params{"wanted": []any{"Person", "Member"}}
	assertLookup := func(db *DB) {
		t.Helper()
		profile, err := db.QueryParams("PROFILE "+query, params)
		if err != nil {
			t.Fatalf("profile dynamic labels on single file: %v", err)
		}
		if want := [][]any{{"both"}}; !reflect.DeepEqual(profile.Rows, want) {
			t.Fatalf("dynamic label rows = %#v, want %#v", profile.Rows, want)
		}
		if !strings.Contains(fmt.Sprint(profile.Profile), "DynamicLabelNodeLookup") {
			t.Fatalf("PROFILE omitted dynamic label lookup: %#v", profile.Profile)
		}
	}
	assertLookup(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	assertLookup(reopened)
}

func TestSingleFileRowBoundDynamicLabelLookupProfileSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "row-bound-dynamic-label.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`UNWIND range(1, 2) AS i CREATE (:Rare {name: 'rare-' + toString(i)})`); err != nil {
		t.Fatalf("create rare-label fixtures: %v", err)
	}
	if _, err := database.Query(`UNWIND range(1, 98) AS i CREATE (:Noise {name: 'noise-' + toString(i)})`); err != nil {
		t.Fatalf("create noise-label fixtures: %v", err)
	}
	query := `UNWIND [{label: 'Rare'}, {label: 'Missing'}] AS selector
		MATCH (n:$(selector.label)) RETURN n.name ORDER BY n.name`
	assertLookup := func(db *DB) {
		t.Helper()
		plan, err := db.Query("EXPLAIN " + query)
		if err != nil {
			t.Fatalf("explain row-bound dynamic label lookup: %v", err)
		}
		if !strings.Contains(fmt.Sprint(plan.Plan), "DynamicLabelNodeLookup") {
			t.Fatalf("EXPLAIN omitted row-bound dynamic label lookup: %#v", plan.Plan)
		}
		profile, err := db.Query("PROFILE " + query)
		if err != nil {
			t.Fatalf("profile row-bound dynamic label lookup: %v", err)
		}
		if want := [][]any{{"rare-1"}, {"rare-2"}}; !reflect.DeepEqual(profile.Rows, want) {
			t.Fatalf("row-bound dynamic label results = %#v, want %#v", profile.Rows, want)
		}
		if !strings.Contains(fmt.Sprint(profile.Profile), "DynamicLabelNodeLookup") {
			t.Fatalf("PROFILE omitted row-bound dynamic label lookup: %#v", profile.Profile)
		}
		filteredQuery := `UNWIND [{label: 'Rare'}, {label: 'Missing'}] AS selector
			MATCH (n:$(selector.label)) WHERE n.name <> 'rare-2' RETURN n.name ORDER BY n.name`
		filteredPlan, err := db.Query("EXPLAIN " + filteredQuery)
		if err != nil {
			t.Fatalf("explain filtered row-bound dynamic label lookup: %v", err)
		}
		filteredProfile, err := db.Query("PROFILE " + filteredQuery)
		if err != nil {
			t.Fatalf("profile filtered row-bound dynamic label lookup: %v", err)
		}
		if want := [][]any{{"rare-1"}}; !reflect.DeepEqual(filteredProfile.Rows, want) {
			t.Fatalf("filtered row-bound dynamic label results = %#v, want %#v", filteredProfile.Rows, want)
		}
		findOperator := func(root map[string]any, name string) map[string]any {
			var visit func(map[string]any) map[string]any
			visit = func(current map[string]any) map[string]any {
				if current == nil {
					return nil
				}
				if current["operatorType"] == name {
					return current
				}
				children, _ := current["children"].([]any)
				for _, child := range children {
					if nested, ok := child.(map[string]any); ok {
						if found := visit(nested); found != nil {
							return found
						}
					}
				}
				return nil
			}
			return visit(root)
		}
		if findOperator(filteredPlan.Plan, "Apply") == nil {
			t.Fatalf("filtered EXPLAIN omitted correlated Apply: %#v", filteredPlan.Plan)
		}
		filteredApply := findOperator(filteredProfile.Profile, "Apply")
		if filteredApply == nil || filteredApply["rows"] != int64(2) || filteredApply["dbHits"] != int64(0) {
			t.Fatalf("filtered Apply PROFILE = %#v; want two pre-filter rows and zero storage hits", filteredApply)
		}
		filteredOperator := findOperator(filteredProfile.Profile, "Filter")
		if filteredOperator == nil || filteredOperator["rows"] != int64(1) {
			t.Fatalf("filtered PROFILE operator = %#v; want one post-filter row", filteredOperator)
		}
	}
	assertLookup(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	assertLookup(reopened)
}

func TestSingleFileExpressionDynamicPatternTokensSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "expression-dynamic-pattern-tokens.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE
		(north:$(toUpper('north') + 'Person') {name: 'north'})-[:$(toUpper('knows'))]->(:$(toUpper('north') + 'Target') {name: 'north-target'}),
		(south:$(toUpper('south') + 'Person') {name: 'south'})-[:$(toUpper('visits'))]->(:$(toUpper('south') + 'Target') {name: 'south-target'})`); err != nil {
		t.Fatalf("create nodes and relationships with expression-valued dynamic tokens: %v", err)
	}
	query := `CYPHER 25 UNWIND [
		{prefix: 'NORTH', relationship: 'knows'},
		{prefix: 'SOUTH', relationship: 'visits'}
	] AS selector
	MATCH (start:$(selector.prefix + 'Person'))-[relationship:$(toUpper(selector.relationship))]->(target:$(selector.prefix + 'Target'))
	RETURN start.name, type(relationship), target.name ORDER BY start.name`
	want := [][]any{{"north", "KNOWS", "north-target"}, {"south", "VISITS", "south-target"}}
	assertMatches := func(db *DB) {
		t.Helper()
		result, err := db.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			stored, storedErr := db.Query(`MATCH (n) RETURN labels(n), n.name ORDER BY n.name`)
			t.Fatalf("expression-valued dynamic pattern tokens = %#v, want %#v; err=%v; stored=%#v (err=%v)", result.Rows, want, err, stored.Rows, storedErr)
		}
	}
	assertMatches(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after expression-valued dynamic token writes: %v", err)
	}
	assertMatches(reopened)
}

func TestSingleFileDynamicRelationshipTypeLookupSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dynamic-relationship-type-lookup.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Station {name: 'A'})-[:KNOWS]->(:Station {name: 'B'})`); err != nil {
		t.Fatalf("create relationship in standalone file: %v", err)
	}
	query := `CYPHER 25 MATCH (a:Station)-[r:$(toUpper($wanted))]->(b:Station) RETURN a.name, b.name`
	assertLookup := func(db *DB) {
		t.Helper()
		profile, err := db.QueryParams("PROFILE "+query, cypher.Params{"wanted": "knows"})
		if err != nil {
			t.Fatalf("profile dynamic relationship types on single file: %v", err)
		}
		if want := [][]any{{"A", "B"}}; !reflect.DeepEqual(profile.Rows, want) {
			t.Fatalf("dynamic relationship-type rows = %#v, want %#v", profile.Rows, want)
		}
		if !strings.Contains(fmt.Sprint(profile.Profile), "DirectedRelationshipTypeScan") {
			t.Fatalf("PROFILE omitted dynamic relationship type scan: %#v", profile.Profile)
		}
	}
	assertLookup(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	assertLookup(reopened)
}

func TestSingleFileRowBoundDynamicRelationshipTypeLookupSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "row-bound-dynamic-relationship-type.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:DynamicAnchor {name: 'A'})-[:RARE]->(:DynamicTarget {name: 'rare'})`); err != nil {
		t.Fatalf("create rare relationship in standalone file: %v", err)
	}
	for index := 0; index < 20; index++ {
		if _, err := database.QueryParams(`MATCH (a:DynamicAnchor), (b:DynamicTarget) CREATE (a)-[:NOISE]->(b)`, nil); err != nil {
			t.Fatalf("create noise relationship %d in standalone file: %v", index, err)
		}
	}
	queries := []struct {
		query string
		want  [][]any
	}{
		{
			query: `UNWIND [{kind: 'RARE'}] AS selector MATCH (a:DynamicAnchor)-[r:$(selector.kind)]->(b:DynamicTarget) RETURN a.name, type(r), b.name`,
			want:  [][]any{{"A", "RARE", "rare"}},
		},
		{
			query: `UNWIND [{kind: 'RARE'}] AS selector MATCH (a:DynamicAnchor)-[r:$(selector.kind)*1..2]->(b:DynamicTarget) RETURN a.name, type(head(r)), b.name`,
			want:  [][]any{{"A", "RARE", "rare"}},
		},
		{
			query: `CYPHER 25 UNWIND [{kind: 'RARE'}] AS selector MATCH (a:DynamicAnchor)-[r:$(selector.kind)]->{1,2}(b:DynamicTarget) RETURN a.name, b.name, size(r)`,
			want:  [][]any{{"A", "rare", int64(1)}},
		},
		{
			query: `CYPHER 25 UNWIND [{kind: 'RARE'}] AS selector MATCH ((a:DynamicAnchor)-[r:$(selector.kind)]->(b:DynamicTarget)){1,1} RETURN a[0].name, type(r[0]), b[0].name`,
			want:  [][]any{{"A", "RARE", "rare"}},
		},
		{
			query: `CYPHER 25 UNWIND [{kind: 'RARE'}] AS selector MATCH p = SHORTEST 2 (a:DynamicAnchor)-[r:$(selector.kind)]->+(b:DynamicTarget) RETURN a.name, b.name, size(r)`,
			want:  [][]any{{"A", "rare", int64(1)}},
		},
		{
			query: `CYPHER 25 UNWIND [{kind: 'RARE'}] AS selector MATCH (a:DynamicAnchor), (b:DynamicTarget {name: 'rare'}) MATCH p = SHORTEST 1 (a)-[r:$(selector.kind)]->+(b) RETURN a.name, b.name, size(r)`,
			want:  [][]any{{"A", "rare", int64(1)}},
		},
	}
	assertLookup := func(db *DB) {
		t.Helper()
		for _, test := range queries {
			profile, err := db.Query("PROFILE " + test.query)
			if err != nil {
				t.Fatalf("profile row-bound dynamic relationship type on standalone file: %v", err)
			}
			if !reflect.DeepEqual(profile.Rows, test.want) {
				t.Fatalf("row-bound dynamic relationship-type rows = %#v, want %#v", profile.Rows, test.want)
			}
		}
	}
	assertLookup(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	assertLookup(reopened)
}

func TestSingleFileFormatDoubleQuotedLiteralsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "format-double-quoted-literals.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:PatternFormatting {
		when: date('2024-01-02'),
		instant: datetime('2024-01-02T03:04:05Z'),
		local_time: localtime('03:04'),
		zoned_time: time('03:04Z'),
		span: duration({months: 16})
	})`); err != nil {
		t.Fatalf("create temporal values in standalone file: %v", err)
	}
	query := `CYPHER 25 MATCH (n:PatternFormatting) RETURN format(n.when, '"year" yyyy "month" MM'), format(n.span, '"years" M'), format(n.when, '"day ""quoted"""'), format(n.instant, "yyyy-MM-dd['T'HH:mm[:ss]]"), format(n.when, "yyyy-MM-dd['T'HH:mm]"), format(n.local_time, 'HH:mm[XXX]'), format(n.zoned_time, 'HH:mm[XXX]')`
	assertFormats := func(db *DB) {
		t.Helper()
		result, err := db.Query(query)
		if err != nil {
			t.Fatalf("format double-quoted temporal literals on single file: %v", err)
		}
		want := [][]any{{"year 2024 month 01", "years 16", `day "quoted"`, "2024-01-02T03:04:05", "2024-01-02", "03:04", "03:04Z"}}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("double-quoted temporal format rows = %#v, want %#v", result.Rows, want)
		}
	}
	assertFormats(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	assertFormats(reopened)
}

func TestSingleFileRangeOrderRetainsNeo4jInverseTrigSort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inverse-trig-range-order.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE RANGE INDEX unit_value_order FOR (n:UnitValue) ON (n.value)`,
		`CREATE (:UnitValue {value: -1.0}), (:UnitValue {value: -0.5}), (:UnitValue {value: 0.0}), (:UnitValue {value: 0.5}), (:UnitValue {value: 1.0})`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("create single-file inverse-trig fixture: %v", err)
		}
	}
	assertPlansAndRows := func(db *DB) {
		t.Helper()
		for _, test := range []struct {
			name, query string
			want        [][]any
		}{
			{"asin", `MATCH (n:UnitValue) WHERE n.value >= -1 AND n.value <= 1 RETURN asin(n.value) AS value ORDER BY value`, [][]any{{math.Asin(-1)}, {math.Asin(-0.5)}, {0.0}, {math.Asin(0.5)}, {math.Asin(1)}}},
			{"acos reversed", `MATCH (n:UnitValue) WHERE n.value >= -1 AND n.value <= 1 RETURN acos(n.value) AS value ORDER BY value DESC`, [][]any{{math.Pi}, {2.0943951023931957}, {math.Pi / 2}, {1.0471975511965979}, {0.0}}},
		} {
			explained, err := db.Query("EXPLAIN " + test.query)
			if err != nil || !strings.Contains(fmt.Sprint(explained.Plan), "Sort") || !strings.Contains(fmt.Sprint(explained.Plan), "NodeIndexSeekByRange") {
				t.Fatalf("single-file EXPLAIN %s plan=%v err=%v; want range index seek plus Neo4j-compatible Sort", test.name, explained.Plan, err)
			}
			for _, prefix := range []string{"PROFILE ", ""} {
				result, err := db.Query(prefix + test.query)
				if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
					t.Fatalf("single-file %s %s rows=%#v err=%v; want %#v", test.name, prefix, result.Rows, err, test.want)
				}
				if prefix == "PROFILE " && !strings.Contains(fmt.Sprint(result.Profile), "Sort") {
					t.Fatalf("single-file PROFILE %s omitted Neo4j-compatible Sort: %v", test.name, result.Profile)
				}
			}
		}
		outsideDomain, err := db.Query(`EXPLAIN MATCH (n:UnitValue) WHERE n.value >= -2 AND n.value <= 2 RETURN asin(n.value) AS value ORDER BY value`)
		if err != nil || !strings.Contains(fmt.Sprint(outsideDomain.Plan), "Sort") {
			t.Fatalf("single-file EXPLAIN outside inverse-trig domain plan=%v err=%v; want Sort", outsideDomain.Plan, err)
		}
	}
	assertPlansAndRows(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen inverse-trig range-order file: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertPlansAndRows(reopened)
}

func TestSingleFileLongQuantifiedPathGroupVariablesSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long-quantified-path.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture strings.Builder
	fixture.WriteString(`CYPHER 25 CREATE `)
	for index := 0; index <= 22; index++ {
		if index != 0 {
			fixture.WriteString(", ")
		}
		fixture.WriteString(fmt.Sprintf(`(long%d:LongQPPNode {seq: %d})`, index, index))
	}
	fixture.WriteString(` CREATE `)
	for index := 0; index < 22; index++ {
		if index != 0 {
			fixture.WriteString(", ")
		}
		fixture.WriteString(fmt.Sprintf(`(long%d)-[:LONG_QPP_REL]->(long%d)`, index, index+1))
	}
	if _, err := database.Query(fixture.String()); err != nil {
		t.Fatalf("create eleven-segment path fixture in single file: %v", err)
	}

	var pattern strings.Builder
	pattern.WriteString(`PROFILE CYPHER 25 MATCH (`)
	for segment := 0; segment <= 11; segment++ {
		if segment > 0 {
			pattern.WriteString(fmt.Sprintf(`-[r%d:LONG_QPP_REL]->`, segment-1))
		}
		pattern.WriteString(fmt.Sprintf(`(n%d:LongQPPNode)`, segment))
	}
	pattern.WriteString(`){2} RETURN size(n0) AS starts, size(r0) AS relationships, `)
	pattern.WriteString(`allReduce(total = 0, node IN n0 | total + node.seq + 1, total > 0) AS accepted`)
	query := pattern.String()

	assertPath := func(db *DB) {
		t.Helper()
		result, err := db.Query(query)
		if err != nil {
			t.Fatalf("PROFILE eleven-segment quantified path with group variables: %v", err)
		}
		want := [][]any{{int64(2), int64(2), true}}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("long quantified-path group-variable rows = %#v, want %#v", result.Rows, want)
		}
		if !strings.Contains(fmt.Sprint(result.Profile), "Repeat") {
			t.Fatalf("long quantified-path PROFILE omitted Repeat operator: %#v", result.Profile)
		}
		var expansions []map[string]any
		var visitProfile func(any)
		visitProfile = func(value any) {
			switch current := value.(type) {
			case map[string]any:
				if current["operatorType"] == "Expand(All)" {
					expansions = append(expansions, current)
				}
				for _, child := range current {
					visitProfile(child)
				}
			case []any:
				for _, child := range current {
					visitProfile(child)
				}
			}
		}
		visitProfile(result.Profile)
		if len(expansions) != 11 || len(result.OperatorMeasurements) == 0 || len(result.OperatorMeasurements[0].MatchPatternHits) == 0 {
			t.Fatalf("long quantified-path PROFILE expansions/measurements = %d/%#v; profile=%#v", len(expansions), result.OperatorMeasurements, result.Profile)
		}
		measurementByPosition := result.OperatorMeasurements[0].MatchPatternHits[0].RelationshipExpansions
		positions := make([]int, 0, len(measurementByPosition))
		for position := range measurementByPosition {
			positions = append(positions, position)
		}
		sort.Ints(positions)
		if len(positions) != 11 {
			t.Fatalf("long quantified-path runtime measurements = %#v; want 11 segments", measurementByPosition)
		}
		var measuredHits int64
		for sourceSegment := 0; sourceSegment < 11; sourceSegment++ {
			operator := expansions[10-sourceSegment]
			rows, rowsOK := operator["rows"].(int64)
			dbHits, hitsOK := operator["dbHits"].(int64)
			measurement := measurementByPosition[positions[sourceSegment]]
			// Each input row charges its node record and relationship chain.
			profileHits := measurement.AdjacencyReads
			if !rowsOK || !hitsOK || rows != measurement.Rows || dbHits != profileHits {
				t.Fatalf("long quantified-path PROFILE segment %d rows/dbHits=%#v/%#v, runtime measurement=%#v; operator=%#v", sourceSegment, operator["rows"], operator["dbHits"], measurement, operator)
			}
			measuredHits += dbHits
		}
		if measuredHits == 0 {
			t.Fatalf("long quantified-path PROFILE reported no measured expansion work: %#v", expansions)
		}
	}
	assertPath(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen long quantified-path file: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertPath(reopened)
}

func TestSingleFileExactQuantifiedPathProfileMeasuresBranchingSegmentsAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "branching-quantified-profile.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture strings.Builder
	fixture.WriteString("CREATE ")
	for id := 0; id < 12; id++ {
		if id > 0 {
			fixture.WriteString(", ")
		}
		fixture.WriteString(fmt.Sprintf("(n%d:FanoutQPP {id: %d})", id, id))
	}
	fixture.WriteString(" CREATE ")
	edges := []struct {
		from, to int
		typ      string
	}{
		{0, 1, "FANOUT_R"}, {0, 4, "FANOUT_R"}, {0, 10, "FANOUT_R"},
		{1, 2, "FANOUT_S"}, {4, 5, "FANOUT_S"}, {10, 11, "FANOUT_S"},
		{2, 3, "FANOUT_R"}, {5, 6, "FANOUT_R"},
		{3, 7, "FANOUT_S"}, {6, 8, "FANOUT_S"},
	}
	for index, edge := range edges {
		if index > 0 {
			fixture.WriteString(", ")
		}
		fixture.WriteString(fmt.Sprintf("(n%d)-[:%s]->(n%d)", edge.from, edge.typ, edge.to))
	}
	if _, err := database.Query(fixture.String()); err != nil {
		t.Fatalf("create branching quantified-path fixture: %v", err)
	}

	query := `PROFILE OPTIONAL MATCH ((a:FanoutQPP)-[:FANOUT_R]->(b:FanoutQPP)-[:FANOUT_S]->(c:FanoutQPP)){2} RETURN a[0].id, c[-1].id ORDER BY a[0].id, c[-1].id`
	assertProfile := func(db *DB) {
		t.Helper()
		result, err := db.Query(query)
		want := [][]any{{int64(0), int64(7)}, {int64(0), int64(8)}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("branching exact QPP rows = %#v, want %#v; err=%v", result.Rows, want, err)
		}
		var expansions []map[string]any
		hasOptional := false
		var visit func(any)
		visit = func(value any) {
			switch current := value.(type) {
			case map[string]any:
				if current["operatorType"] == "Optional" {
					hasOptional = true
				}
				if current["operatorType"] == "Expand(All)" {
					expansions = append(expansions, current)
				}
				for _, child := range current {
					visit(child)
				}
			case []any:
				for _, child := range current {
					visit(child)
				}
			}
		}
		visit(result.Profile)
		if !hasOptional || len(expansions) != 2 || len(result.OperatorMeasurements) == 0 || len(result.OperatorMeasurements[0].MatchPatternHits) == 0 {
			t.Fatalf("branching exact QPP profile operators/measurements = %d/%#v; profile=%#v", len(expansions), result.OperatorMeasurements, result.Profile)
		}
		hitsByPosition := result.OperatorMeasurements[0].MatchPatternHits[0].RelationshipExpansions
		positions := make([]int, 0, len(hitsByPosition))
		for position := range hitsByPosition {
			positions = append(positions, position)
		}
		sort.Ints(positions)
		if len(positions) != len(expansions) {
			t.Fatalf("branching exact QPP runtime segment measurements = %#v; profile=%#v", hitsByPosition, result.Profile)
		}
		for sourceSegment, position := range positions {
			operator := expansions[len(expansions)-1-sourceSegment]
			measurement := hitsByPosition[position]
			// Each input row charges its node record and relationship chain.
			profileHits := measurement.AdjacencyReads
			if operator["rows"] != measurement.Rows || operator["dbHits"] != profileHits {
				t.Fatalf("branching exact QPP segment %d counters = %v/%v, runtime measurement=%#v", sourceSegment, operator["rows"], operator["dbHits"], measurement)
			}
		}
	}
	assertProfile(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen branching quantified-path file: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	assertProfile(reopened)
}

func TestSingleFileGraphTypeAlterIgnoresConstraintKeywordsInQuotedNamesAndComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-quoted-constraint-word.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => {`IS UNIQUE` :: STRING, `IS NODE KEY` :: INTEGER}) }"); err != nil {
		t.Fatalf("set graph type with quoted constraint keywords: %v", err)
	}
	if _, err := database.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {`IS UNIQUE` :: STRING}) } /* IS NODE KEY */"); err != nil {
		t.Fatalf("ALTER mistook a quoted property or comment for a constraint: %v", err)
	}
	if _, err := database.Query("CYPHER 25 CREATE (:Person {`IS UNIQUE`: 'ordinary value', `IS NODE KEY`: 7})"); err != nil {
		t.Fatalf("graph type rejected properties whose names contain constraint keywords: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen graph type file: %v", err)
	}
	defer database.Close() //nolint:errcheck
	result, err := database.Query("CYPHER 25 MATCH (n:Person) RETURN n.`IS UNIQUE` AS uniqueText, n.`IS NODE KEY` AS keyText")
	if err != nil {
		t.Fatalf("read quoted properties after reopen: %v", err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "ordinary value" || result.Rows[0][1] != int64(7) {
		t.Fatalf("quoted properties after reopen = %#v, want ordinary value and 7", result.Rows)
	}
}

func TestSingleFileCypher25FormatNegativeDurationPaddingSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "format-negative-duration.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		result, err := database.Query(`CYPHER 25 RETURN format(duration({seconds: -1}), 'ss'), format(duration({nanoseconds: -8}), 'NNN')`)
		want := [][]any{{"-1", "0-8"}}
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file negative duration padding = %#v, want %#v; err=%v", result.Rows, want, err)
		}
	}
	check()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	check()
}

func TestSingleFileGraphTypeOneSidedRelationshipEndpointsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-one-sided-endpoints.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:EndpointSource => {id :: INTEGER}),
		(:EndpointTarget => {id :: INTEGER}),
		(:EndpointSource)-[:SOURCE_ONLY =>]->(),
		()-[:TARGET_ONLY =>]->(:EndpointTarget)
	}`); err != nil {
		t.Fatalf("set graph type with one-sided relationship endpoints: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE
		(:EndpointSource {id: 1})-[:SOURCE_ONLY]->(:Unconstrained),
		(:Unconstrained)-[:TARGET_ONLY]->(:EndpointTarget {id: 2})`); err != nil {
		t.Fatalf("create relationships with the required endpoint labels: %v", err)
	}
	for _, invalid := range []string{
		`CYPHER 25 CREATE (:Unconstrained)-[:SOURCE_ONLY]->(:Unconstrained)`,
		`CYPHER 25 CREATE (:Unconstrained)-[:TARGET_ONLY]->(:Unconstrained)`,
	} {
		if _, err := database.Query(invalid); err == nil {
			t.Errorf("one-sided graph-type endpoint constraint accepted invalid relationship: %s", invalid)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen one-sided relationship graph type: %v", err)
	}
	defer database.Close() //nolint:errcheck
	for _, valid := range []string{
		`CYPHER 25 CREATE (:EndpointSource {id: 3})-[:SOURCE_ONLY]->(:Unconstrained)`,
		`CYPHER 25 CREATE (:Unconstrained)-[:TARGET_ONLY]->(:EndpointTarget {id: 4})`,
	} {
		if _, err := database.Query(valid); err != nil {
			t.Errorf("reopened graph type rejected valid one-sided endpoint relationship %s: %v", valid, err)
		}
	}
	for _, invalid := range []string{
		`CYPHER 25 CREATE (:Unconstrained)-[:SOURCE_ONLY]->(:Unconstrained)`,
		`CYPHER 25 CREATE (:Unconstrained)-[:TARGET_ONLY]->(:Unconstrained)`,
	} {
		if _, err := database.Query(invalid); err == nil {
			t.Errorf("reopened graph type accepted invalid one-sided endpoint relationship: %s", invalid)
		}
	}
	result, err := database.Query(`MATCH ()-[r:SOURCE_ONLY|TARGET_ONLY]->() RETURN count(r)`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(4)}}) {
		t.Fatalf("one-sided endpoint relationships after reopen = %#v, err=%v; want four valid relationships", result.Rows, err)
	}
}

func TestSingleFileOptionalHashJoinUsesSelectiveRelationshipScanAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "optional-relationship-hash-join.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE (:Scientist {name: "Ada"})-[:AUTHORED]->(:Paper {title: "Logic"})-[:ABOUT]->(:Topic {name: "Computing"}), (:Scientist {name: "Grace"}), (:Scientist {name: "Edsger"}), (:Topic {name: "Unmatched"})`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatal(err)
		}
	}
	query := `MATCH (t:Topic) OPTIONAL MATCH (s:Scientist)-[:AUTHORED]->(p:Paper)-[:ABOUT]->(t:Topic) USING JOIN ON t RETURN t.name, s.name, p.title ORDER BY t.name`
	assertSingleFileProfile := func(db *DB) {
		t.Helper()
		result, err := db.Query("PROFILE " + query)
		if err != nil {
			t.Fatal(err)
		}
		want := [][]any{{"Computing", "Ada", "Logic"}, {"Unmatched", nil, nil}}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("single-file hinted OPTIONAL MATCH rows = %#v, want %#v", result.Rows, want)
		}
		if !strings.Contains(fmt.Sprint(result.Profile), "DirectedRelationshipTypeScan") || !strings.Contains(fmt.Sprint(result.Profile), "Expand(All)") {
			t.Fatalf("single-file PROFILE did not expose the measured relationship-scan branch: %#v", result.Profile)
		}
	}
	assertSingleFileProfile(database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file optional hash-join fixture: %v", err)
	}
	defer database.Close() //nolint:errcheck
	assertSingleFileProfile(database)
}

func TestSingleFileConstraintCreationFailuresAreAtomicAcrossReopen(t *testing.T) {
	cases := []struct {
		name       string
		seed       string
		constraint string
		countQuery string
		wantCount  int64
	}{
		{
			name:       "duplicate node uniqueness",
			seed:       `CREATE (:FileUniqueProbe {key: 'same'}), (:FileUniqueProbe {key: 'same'})`,
			constraint: `CREATE CONSTRAINT file_unique_probe FOR (n:FileUniqueProbe) REQUIRE n.key IS UNIQUE`,
			countQuery: `MATCH (n:FileUniqueProbe) RETURN count(n)`,
			wantCount:  2,
		},
		{
			name:       "missing required property",
			seed:       `CREATE (:FileExistenceProbe {})`,
			constraint: `CREATE CONSTRAINT file_existence_probe FOR (n:FileExistenceProbe) REQUIRE n.key IS NOT NULL`,
			countQuery: `MATCH (n:FileExistenceProbe) RETURN count(n)`,
			wantCount:  1,
		},
		{
			name:       "wrong property type",
			seed:       `CREATE (:FileTypeProbe {key: 'wrong'})`,
			constraint: `CYPHER 25 CREATE CONSTRAINT file_type_probe FOR (n:FileTypeProbe) REQUIRE n.key IS :: INTEGER`,
			countQuery: `MATCH (n:FileTypeProbe) RETURN count(n)`,
			wantCount:  1,
		},
		{
			name:       "duplicate relationship key",
			seed:       `CREATE ()-[:FileRelKeyProbe {key: 'same'}]->(), ()-[:FileRelKeyProbe {key: 'same'}]->()`,
			constraint: `CREATE CONSTRAINT file_rel_key_probe FOR ()-[r:FileRelKeyProbe]-() REQUIRE r.key IS RELATIONSHIP KEY`,
			countQuery: `MATCH ()-[r:FileRelKeyProbe]->() RETURN count(r)`,
			wantCount:  2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "constraint-create-failure.gqlite")
			database, err := OpenSingleFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Query(tc.seed); err != nil {
				t.Fatalf("seed existing data: %v", err)
			}
			before, err := database.Query(`SHOW CONSTRAINTS`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Query(tc.constraint); err == nil || !strings.Contains(err.Error(), "constraint validation during schema creation:") {
				t.Fatalf("CREATE CONSTRAINT error = %v; want schema-creation validation failure", err)
			}
			after, err := database.Query(`SHOW CONSTRAINTS`)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before.Rows, after.Rows) {
				t.Fatalf("rejected CREATE CONSTRAINT changed the catalog: before=%#v after=%#v", before.Rows, after.Rows)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}

			reopened, err := OpenSingleFile(path)
			if err != nil {
				t.Fatalf("reopen after rejected CREATE CONSTRAINT: %v", err)
			}
			defer reopened.Close() //nolint:errcheck
			if err := reopened.CheckIntegrity(); err != nil {
				t.Fatalf("check file integrity after rejected CREATE CONSTRAINT: %v", err)
			}
			afterReopen, err := reopened.Query(`SHOW CONSTRAINTS`)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before.Rows, afterReopen.Rows) {
				t.Fatalf("rejected CREATE CONSTRAINT left catalog data after reopen: before=%#v after=%#v", before.Rows, afterReopen.Rows)
			}
			count, err := reopened.Query(tc.countQuery)
			if err != nil || !reflect.DeepEqual(count.Rows, [][]any{{tc.wantCount}}) {
				t.Fatalf("seed data after rejected CREATE CONSTRAINT = %#v, err=%v; want count %d", count.Rows, err, tc.wantCount)
			}
		})
	}
}
