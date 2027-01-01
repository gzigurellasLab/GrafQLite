package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// travelGraph is (Ann)-[:LIVES_IN]->(Malmo)-[:IS_IN]->(Sweden) and (Bob)-[:LIVES_IN]->(Lund).
func travelGraph(t *testing.T) *graph.Graph {
	g := graph.New()
	run(t, g, `CREATE (:P {n: 'Ann'})-[:LIVES_IN]->(:C {n: 'Malmo'})-[:IS_IN]->(:S {n: 'Sweden'}), (:P {n: 'Bob'})-[:LIVES_IN]->(:C {n: 'Lund'})`)
	return g
}

const travel = "CYPHER 25 MATCH p1 = (a {n: 'Ann'})-[r]->(c), p2 = (c)-[s]->(d), q = (b {n: 'Bob'})-[u]->(e) "

func TestPathValues(t *testing.T) {
	g := travelGraph(t)
	for expression, want := range map[string]string{
		"PATH [a, r, c] = p1":                                      "true",
		"path[a, r, c, s, d] = p1 || p2":                           "true",
		"[n IN nodes(PATH [d, s, c, r, a]) | n.n]":                 "[Sweden Malmo Ann]",
		"[x IN relationships(PATH [a, r, c, r, a]) | type(x)]":     "[LIVES_IN LIVES_IN]",
		"length(PATH [a, r, c, s, d])":                             "2",
		"valueType(PATH [a, r, c])":                                "PATH NOT NULL",
		"[n IN nodes(PATH [a, r, c] || p2) | n.n]":                 "[Ann Malmo Sweden]",
		"p1 || PATH [c, r, a] || p1 || p2 IS :: PATH":              "true",
		"length(p1 || null)":                                       "<nil>",
		"null || p1":                                               "<nil>",
		"size([PATH [nodes(p1)[0], relationships(p1)[0], c]])":     "1",
		"[PATH [a, r, c], 1][1]":                                   "1",
		"COLLECT { MATCH z = (c) RETURN length(z || p2) }":         "[1]",
		"COLLECT { MATCH z = (c) RETURN length(z || z) }":          "[0]",
		"COLLECT { MATCH z = (c) RETURN p1 || z = p1 }":            "[true]",
		"reduce(x = p1, y IN [p2] | x || y) = p1 || p2":            "true",
		"length(CASE WHEN a IS NULL THEN 1 ELSE PATH [a,r,c] END)": "1",
	} {
		if got := run(t, g, travel+"RETURN "+expression+" AS x"); len(got.Rows) != 1 || fmt.Sprint(got.Rows[0][0]) != want {
			t.Errorf("%s: got %v, want %s", expression, got.Rows, want)
		}
	}
	// A variable with this name can still have an index.
	for query, want := range map[string]string{
		"CYPHER 25 WITH [1, 2, 3] AS path RETURN path[0]":                          "[[1]]",
		"CYPHER 25 WITH [1, 2, 3] AS path RETURN path[1..] , path[size(path) - 1]": "[[[2 3] 3]]",
		"CYPHER 25 WITH [1, 2, 3] AS path RETURN path [coalesce(1, 2)]":            "[[2]]",
		"CYPHER 5 WITH [1, 2, 3] AS path RETURN path[0]":                           "[[1]]",
	} {
		if got := run(t, g, query); fmt.Sprint(got.Rows) != want {
			t.Errorf("%s: got %v, want %s", query, got.Rows, want)
		}
	}
	result := run(t, g, travel+"RETURN PATH [a, r, c], p1 || p2")
	if got := strings.Join(result.Columns, "; "); got != "PATH [a, r, c]; p1 || p2" {
		t.Errorf("columns %s", got)
	}
}

func TestMalformedPaths(t *testing.T) {
	g := travelGraph(t)
	for expression, want := range map[string]string{
		"PATH [a, r]":                          "42001 22G0Z",
		"PATH [a, r, c, s]":                    "42001 22G0Z",
		"PATH [r, a, r]":                       "42001 22G0Z",
		"PATH [a, c, r]":                       "42001 22G0Z",
		"PATH [a, 1, c]":                       "42001 22NB1",
		"PATH [a, r, p1]":                      "22G03 22N27",
		"PATH [a, null, c]":                    "22G0Z 22004",
		"PATH [a, r, nodes(p1)[7]]":            "22G0Z 22004",
		"PATH [a, r, c, u, b]":                 "22G0Z 22NDA The elements at positions 2 and 3 are not connected.",
		"PATH [a, r, e]":                       "22G0Z 22NDA The elements at positions 1 and 2 are not connected.",
		"PATH [b, r, c]":                       "22G0Z 22NDA The elements at positions 0 and 1 are not connected.",
		"PATH [a, r, [a, r][0], r, c]":         "22G0Z 22NDA The elements at positions 1 and 2 are not connected.",
		"PATH [a, r, [1, c][1], [c, 1][1], d]": "22G03 22N01",
		"PATH [a, r, [a, r][1]]":               "22G0Z",
		"p1 || q":                              "22G0Z 22NDA The elements at positions 2 and 3 are not connected.",
		"p1 || [1]":                            "42001 22NB1",
		"1 || p1":                              "42001 22NB1",
		"p1 + p2":                              "42001 22NB1",
		"[p1, 1][0] || [p1, 1][1]":             "22G03 22N01",
	} {
		_, err := Exec(g, mustParse(t, travel+"RETURN "+expression+" AS x"))
		if err == nil {
			t.Errorf("%s: no error", expression)
			continue
		}
		got := statusChain(err)
		if !strings.HasPrefix(got, want) {
			t.Errorf("%s: got %s (%v), want %s", expression, got, err, want)
		}
	}
	for _, expression := range []string{"PATH [a, r, c]", "p1 || p2"} {
		query := strings.Replace(travel, "CYPHER 25", "CYPHER 5", 1) + "RETURN " + expression + " AS x"
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(g, parsed)
		}
		if err == nil {
			t.Errorf("%s works in Cypher 5", expression)
		}
	}
}

// statusChain lists the GQL status of an error and of its causes.
func statusChain(err error) string {
	var codes []string
	for status := gqlstatus.Of(err); status != nil; status = status.Cause {
		codes = append(codes, status.Code)
		if status.Cause == nil && status.Code == "22NDA" {
			codes = append(codes, status.Message)
		}
	}
	return strings.Join(codes, " ")
}

func TestPathValueKeepsItsElements(t *testing.T) {
	rows := run(t, travelGraph(t), travel+"WITH PATH [a, r, c] AS p, coalesce(1, 2, 3) AS other RETURN [n IN nodes(p) | n.n] AS names, length(p) AS length").Rows
	if got := fmt.Sprint(rows); got != "[[[Ann Malmo] 1]]" {
		t.Error(got)
	}
}
