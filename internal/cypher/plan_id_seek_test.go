package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The plans of Neo4j 2026.11 for the same queries, with our text for values.
func TestPlansShowSeeksByIdentifier(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	for query, want := range map[string]string{
		"MATCH (a) WHERE id(a) = 5 RETURN a":                                 "NodeByIdSeek a WHERE id(a) = 5",
		"MATCH (a WHERE elementId(a) IN $ids) RETURN a":                      "NodeByElementIdSeek a WHERE elementId(a) IN $ids",
		"MATCH (a:A) WHERE id(a) = 5 AND a.id > 3 RETURN a":                  "Filter a:A AND (a.id > 3); NodeByIdSeek a WHERE id(a) = 5",
		"MATCH (a)-[r]->() WHERE elementId(a) = $id RETURN r":                "Expand(All) (a)-[r]->(); NodeByElementIdSeek a WHERE elementId(a) = $id",
		"MATCH (a:A)-[r:N]->(b) WHERE elementId(r) = $id RETURN a":           `Filter type(r) IN "N" AND a:A; DirectedRelationshipByElementIdSeek (a)-[r]->(b) WHERE elementId(r) = $id`,
		"MATCH (a)<-[r:N|M]-(b) WHERE id(r) = 5 RETURN a":                    `Filter type(r) IN ["N", "M"]; DirectedRelationshipByIdSeek (a)<-[r]-(b) WHERE id(r) = 5`,
		"MATCH (a)-[r]-(b) WHERE id(r) = 5 RETURN a":                         "UndirectedRelationshipByIdSeek (a)-[r]-(b) WHERE id(r) = 5",
		"MATCH (a) WHERE id(a) > 5 RETURN a":                                 "Filter id(a) > 5; AllNodesScan a",
		"UNWIND $rows AS row MATCH (a) WHERE elementId(a) = row.id RETURN a": "NodeByElementIdSeek a WHERE elementId(a) = row.id; Unwind $rows AS row",
		"OPTIONAL MATCH (a) WHERE id(a) = 5 RETURN a":                        "Optional; NodeByIdSeek a WHERE id(a) = 5",
	} {
		if got := planBelowResults(t, g, query); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

// planBelowResults returns the operators of a plan without branches.
func planBelowResults(t *testing.T, g *graph.Graph, query string) string {
	t.Helper()
	result := runP(t, g, "EXPLAIN "+query, Params{"id": "5", "ids": []any{"5"}, "rows": []any{}})
	return belowResults(result.Plan)
}

func belowResults(plan map[string]any) string {
	var operators []string
	for children := planChildren(plan); len(children) == 1; children = planChildren(children[0]) {
		operator, _ := children[0]["operatorType"].(string)
		operators = append(operators, strings.TrimSpace(operator+" "+planDetails(children[0])))
	}
	return strings.Join(operators, "; ")
}

func TestPlansOfSubqueriesStartAtOuterVariables(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	plan := runP(t, g, "EXPLAIN MATCH (a:A {id: 5}) CALL (a) { MATCH (b)-[:N]->(a) RETURN b } RETURN b", nil).Plan
	apply := planChildren(plan)[0]
	subquery := planChildren(apply)[1]
	if got := planDetails(subquery); subquery["operatorType"] != "Expand(All)" || got != "(a)<-[:N]-(b)" {
		t.Errorf("subquery = %v %s", subquery["operatorType"], got)
	}
	if input := planChildren(subquery)[0]; input["operatorType"] != "Argument" {
		t.Errorf("input of the subquery = %v", input["operatorType"])
	}
}

func TestPlansShowSeeksForValuesOfRows(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	for query, want := range map[string]string{
		"UNWIND $rows AS row MATCH (a:A) WHERE a.id = row.id RETURN a":   "NodeIndexSeek a:A(id = row.id) range index ids; Unwind $rows AS row",
		"UNWIND $rows AS row MATCH (a:A {id: row.id})-[r]->() RETURN r":  "Expand(All) (a)-[r]->(); NodeIndexSeek a:A(id = row.id) range index ids; Unwind $rows AS row",
		"UNWIND $rows AS row MATCH ()-[r]->(a:A {id: row.id}) RETURN r":  "Expand(All) (a)<-[r]-(); NodeIndexSeek a:A(id = row.id) range index ids; Unwind $rows AS row",
		"UNWIND $rows AS row MATCH (a:A) WHERE a.id > row.id RETURN a":   "NodeIndexSeekByRange RANGE INDEX a:A(id) WHERE id > row.id; Unwind $rows AS row",
		"UNWIND $rows AS row MATCH (a:A) WHERE a.id IN row.ids RETURN a": "NodeIndexSeek a:A(id IN [row.ids]) range index ids; Unwind $rows AS row",
		"OPTIONAL MATCH (a:A) WHERE a.id = 5 RETURN a":                   "Optional; NodeIndexSeek a:A(id = 5) range index ids",
	} {
		if got := planBelowResults(t, g, query); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

func TestPlansStartAtRelationshipsOfAnIndex(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	for query, want := range map[string]string{
		"MATCH (a)-[r:N {w: 5}]->(b) RETURN a":                   "DirectedRelationshipIndexSeek r:N(w = 5) range index weights",
		"MATCH (a)-[q:N]->(b)-[r:N {w: 5}]->(c) RETURN a":        "Expand(All) (b)<-[q:N]-(a); DirectedRelationshipIndexSeek r:N(w = 5) range index weights",
		"MATCH (a)-[q:N]->(b)-[r]->(c) WHERE id(r) = 5 RETURN a": "Expand(All) (b)<-[q:N]-(a); DirectedRelationshipByIdSeek (b)-[r]->(c) WHERE id(r) = 5",
		"MATCH (a:A {id: 5})-[r:N {w: 5}]->(b) RETURN b":         "Expand(All) (a)-[r:N]->(b); NodeIndexSeek a:A(id = 5) range index ids",
	} {
		if got := planBelowResults(t, g, query); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}
