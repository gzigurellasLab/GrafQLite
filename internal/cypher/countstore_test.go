package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNodeCountStoreExecutionAndPlan(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:Person), (:Person), (:Animal)`)

	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`MATCH (n) RETURN count(n)`, 3},
		{`MATCH () RETURN count(*)`, 3},
		{`MATCH (n:Person) RETURN count(n) AS total`, 2},
		{`MATCH (n:Missing) RETURN count(*) AS total`, 0},
	} {
		result := run(t, g, tc.query)
		if len(result.Rows) != 1 || result.Rows[0][0] != tc.want {
			t.Fatalf("%s returned %#v, want count %d", tc.query, result.Rows, tc.want)
		}
		planResult, err := Exec(g, mustParseT(t, "EXPLAIN "+tc.query))
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", tc.query, err)
		}
		children, _ := planResult.Plan["children"].([]any)
		child, _ := children[0].(map[string]any)
		if child["operatorType"] != "NodeCountFromCountStore" {
			t.Fatalf("EXPLAIN %s used %#v, want NodeCountFromCountStore", tc.query, child["operatorType"])
		}
	}
}

func TestNodeCountStoreProfile(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:Person), (:Person)`)
	result := run(t, g, `PROFILE MATCH (n:Person) RETURN count(n) AS total`)
	if len(result.OperatorMeasurements) != 2 || result.OperatorMeasurements[0].DBHits != 1 {
		t.Fatalf("count-store measurements = %#v", result.OperatorMeasurements)
	}
	children, _ := result.Profile["children"].([]any)
	countStore, _ := children[0].(map[string]any)
	if countStore["operatorType"] != "NodeCountFromCountStore" || countStore["dbHits"] != int64(1) || countStore["rows"] != int64(1) {
		t.Fatalf("PROFILE count-store node = %#v", countStore)
	}
	if got := result.Profile["dbHits"]; got != int64(0) {
		t.Fatalf("PROFILE ProduceResults dbHits = %#v, want 0", got)
	}
}

func TestNodeCountStoreHonorsEntityAuthorizationFilters(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:Person), (:Person)`)
	query := mustParseT(t, `MATCH (n:Person) RETURN count(n) AS total`)
	denyEntity := EntityAccessFilter(func(string, any, *graph.Graph) (bool, error) { return false, nil })
	params := Params{EntityAccessFilterParam: denyEntity}
	result, err := ExecParams(g, query, params)
	if err != nil {
		t.Fatalf("entity-filtered count: %v", err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != int64(0) {
		t.Errorf("entity-filtered count = %#v, want [[0]]", result.Rows)
	}
	plan, err := ExecParams(g, mustParseT(t, `EXPLAIN MATCH (n:Person) RETURN count(n) AS total`), params)
	if err != nil {
		t.Fatalf("EXPLAIN with entity filter: %v", err)
	}
	children, _ := plan.Plan["children"].([]any)
	child, _ := children[0].(map[string]any)
	if child["operatorType"] == "NodeCountFromCountStore" {
		t.Error("EXPLAIN with entity filter selected count-store")
	}
}

func TestNodeCountStoreRejectsQueriesNeedingGeneralSemantics(t *testing.T) {
	for _, source := range []string{
		`MATCH (n) WHERE n.active RETURN count(n)`,
		`MATCH (n), (m) RETURN count(n)`,
		`OPTIONAL MATCH (n) RETURN count(n)`,
		`MATCH (n) RETURN count(DISTINCT n)`,
		`MATCH (n) RETURN count(n) + 1`,
		`MATCH (n) RETURN n, count(n)`,
	} {
		query := mustParseT(t, source)
		if _, ok := nodeCountStoreQuery(query); ok {
			t.Errorf("unexpected count-store eligibility: %s", source)
		}
	}
}

func TestNodeCountStoreResultColumnMatchesProjection(t *testing.T) {
	query := mustParseT(t, "MATCH (n) RETURN count(n) AS `a``b`")
	spec, ok := nodeCountStoreQuery(query)
	if !ok || !reflect.DeepEqual(queryOutputColumns(query), []string{"a`b"}) || spec.column != "a`b" {
		t.Fatalf("count-store alias: spec=%#v eligible=%v output=%#v", spec, ok, queryOutputColumns(query))
	}
}
