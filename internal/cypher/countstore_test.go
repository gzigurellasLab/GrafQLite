package cypher

import (
	"fmt"
	"strings"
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

func TestCountsComeFromTheGraph(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	for query, want := range map[string]string{
		"MATCH (a:A) RETURN count(a) + 1 AS n":                                         "[[5001]]",
		"MATCH (a:A) RETURN count(a) AS n, count(*) * 2 AS m":                          "[[5000 10000]]",
		"MATCH (a:A), (b:B) RETURN count(*)":                                           "[[2500000]]",
		"MATCH (a:A) MATCH (b:B) RETURN [count(*), {n: count(b)}] AS c":                "[[[2500000 map[n:2500000]]]]",
		"MATCH (a:Missing) RETURN count(a), 1 + count(*)":                              "[[0 1]]",
		"MATCH ()-[r]->() RETURN toString(count(r)) AS n":                              "[[5000]]",
		"MATCH ()<-[r:N|Missing|N]-(b) RETURN count(b) + 1":                            "[[5001]]",
		"MATCH (a:A) WITH count(a) AS c RETURN c":                                      "[[5000]]",
		"MATCH (a:A) WITH count(a) AS c WHERE c > 5000 RETURN c":                       "[]",
		"MATCH (a:A) RETURN count(a) AS n ORDER BY n DESC LIMIT 1":                     "[[5000]]",
		"MATCH (a:A) RETURN DISTINCT count(a) AS n SKIP 1":                             "[]",
		"MATCH (a:A) WITH count(a) AS c MATCH (b:B) RETURN c, count(b) + 1":            "[[5000 501]]",
		"UNWIND [1, 2] AS i CALL (i) { MATCH (a:A) RETURN count(a) AS c } RETURN i, c": "[[1 5000] [2 5000]]",
		"RETURN COUNT { MATCH (a:A) } AS c":                                            "[[5000]]",
		"RETURN COUNT { (:A) } + COUNT { ()-[:N]->() } AS c":                           "[[10000]]",
		"MATCH (b:B {id: 10}) RETURN COUNT { MATCH (a:A) RETURN a } AS c":              "[[5000]]",
		"RETURN EXISTS { MATCH (a:A) } AS e, EXISTS { ()-[:M]->() } AS f":              "[[true false]]",
		"MATCH (a:A) RETURN count(a) AS n UNION ALL MATCH (a:B) RETURN count(a) AS n":  "[[5000] [500]]",
	} {
		engine.reads = 0
		result := runP(t, g, query, nil)
		if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if limit := 10; engine.reads > limit && !strings.Contains(query, "(b:B) RETURN c,") {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

func TestCountsThatNeedTheirMatches(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:A {k: 1})-[:N]->(b:A)-[:N]->(b), (:B)")
	for query, want := range map[string]string{
		"MATCH (n:A) WHERE n.k = 1 RETURN count(n)":                                                      "[[1]]",
		"MATCH (n:A {k: 1}) RETURN count(n) + 1":                                                         "[[2]]",
		"MATCH (n:A) RETURN count(n.k) + 1":                                                              "[[2]]",
		"MATCH (n:A) RETURN count(DISTINCT n)":                                                           "[[2]]",
		"MATCH (n:A) RETURN n.k AS k, count(n) ORDER BY k":                                               "[[1 1] [<nil> 1]]",
		"MATCH (n:C) RETURN 1 AS one, count(n)":                                                          "[]",
		"MATCH (n:C) RETURN collect(n), count(n)":                                                        "[[[] 0]]",
		"MATCH (n:A) RETURN count(n) + sum(n.k)":                                                         "[[3]]",
		"OPTIONAL MATCH (n:C) RETURN count(*)":                                                           "[[1]]",
		"MATCH (a)-[r]->(a) RETURN count(r)":                                                             "[[1]]",
		"MATCH (a)-[r]-(b) RETURN count(r)":                                                              "[[3]]",
		"MATCH (:A)-[r]->(:B) RETURN count(r)":                                                           "[[0]]",
		"MATCH ()-[r]->(), ()-[q]->() RETURN count(*)":                                                   "[[2]]",
		"MATCH ()-[r]->() MATCH ()-[q]->() RETURN count(*)":                                              "[[4]]",
		"MATCH (a:A) MATCH (a:B) RETURN count(*)":                                                        "[[0]]",
		"MATCH (n:A) CALL (n) { MATCH (n) RETURN count(n) AS c } RETURN c":                               "[[1] [1]]",
		"CYPHER 25 UNWIND [1, 2] AS x RETURN x NEXT MATCH (n:A) RETURN count(n) AS c":                    "[[4]]",
		"CYPHER 25 MATCH (n:A) RETURN n NEXT MATCH (n) RETURN count(n) AS c":                             "[[2]]",
		"CYPHER 25 UNWIND [1, 2] AS x RETURN x NEXT RETURN x UNION ALL MATCH (n:A) RETURN count(n) AS x": "[[1] [2] [4]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}

func TestPlansOfStoredCounts(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	for query, want := range map[string]string{
		"MATCH (a:A) RETURN count(a)":                  "NodeCountFromCountStore count( (:A) ) AS `count(a)`",
		"MATCH (a:A) RETURN count(a) + 1 AS n":         "Projection (anon_0 + 1) AS n; NodeCountFromCountStore count( (:A) ) AS anon_0",
		"MATCH (a:A), (b) RETURN count(*) AS n":        "NodeCountFromCountStore count( (:A), () ) AS n",
		"MATCH ()-[r:N]->() RETURN count(r) AS n":      "RelationshipCountFromCountStore count( ()-[:N]->() ) AS n",
		"MATCH ()<-[r]-() WITH count(*) AS n RETURN n": "RelationshipCountFromCountStore count( ()-[]->() ) AS n",
	} {
		for _, mode := range []string{"EXPLAIN ", "PROFILE "} {
			result := run(t, g, mode+query)
			plan := result.Plan
			if plan == nil {
				plan = result.Profile
			}
			if got := belowResults(plan); got != want {
				t.Errorf("%s%s\n got %s\nwant %s", mode, query, got, want)
			}
		}
	}
}
