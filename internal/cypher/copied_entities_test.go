package cypher

import (
	"errors"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSetWithAnEntityAsMapIsDeprecated(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH (n), (m) SET n = m":                                       {"SET n = m"},
		"MATCH (n), (m) SET n += (m), m = n":                             {"SET n += m", "SET m = n"},
		"MATCH (n)-[r]->() SET n = r":                                    {"SET n = r"},
		"MATCH (n), (m) WITH n, m AS o SET n = o":                        {"SET n = o"},
		"MATCH (n), (m) UNWIND [m] AS o SET n = o":                       {"SET n = o"},
		"MATCH (n), (m) CALL (n, m) { SET n = m }":                       {"SET n = m"},
		"MATCH (n), (m) FOREACH (x IN [1] | SET n = m)":                  {"SET n = m"},
		"MATCH (m) MERGE (n:A) ON CREATE SET n = m ON MATCH SET n += m":  {"SET n = m", "SET n += m"},
		"MATCH (n), (m) SET n = m RETURN 1 AS a UNION RETURN 2 AS a":     {"SET n = m"},
		"MATCH (n), (m) SET n = properties(m)":                           nil,
		"MATCH (n)-[r]->() SET n = startNode(r)":                         nil,
		"MATCH (n), (m) SET n = [m][0]":                                  nil,
		"MATCH (n), (m) WITH n, {a: 1} AS m SET n = m":                   nil,
		"MATCH (n), (m) SET n.a = m.b":                                   nil,
		"CYPHER 25 MATCH (n), (m) WITH n, properties(m) AS m SET n += m": nil,
	} {
		var got []string
		for _, warning := range DeprecationWarnings(mustParse(t, query), "5") {
			status := warning.(map[string]any)["status_description"].(string)
			for _, form := range []string{"SET n = m", "SET n += m", "SET m = n", "SET n = r", "SET n = o"} {
				if status == "warn: feature deprecated with replacement. '"+form+"' is deprecated. It is replaced by '"+form[:len(form)-1]+"properties("+form[len(form)-1:]+")'." {
					got = append(got, form)
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
}

func TestSetWithAnEntityAsMapIsAnErrorInCypher25(t *testing.T) {
	for query, actual := range map[string]string{
		"MATCH (n), (m) SET n = m":                      "Node",
		"MATCH (n)-[r]->() SET n += r":                  "Relationship",
		"MATCH (n)-[r]->() SET n = startNode(r)":        "Node",
		"MATCH (n), (m) SET n = [m][0]":                 "Node",
		"MATCH (m) MERGE (n:A) ON CREATE SET n = m":     "Node",
		"MATCH (n), (m) FOREACH (x IN [1] | SET n = m)": "Node",
	} {
		_, err := Exec(graph.New(), mustParse(t, "CYPHER 25 "+query))
		if want := "cypher: Type mismatch: expected Map but was " + actual; !errors.As(err, new(*SyntaxError)) || err.Error() != want {
			t.Errorf("%s: got %v, want %s", query, err, want)
		}
		if _, err := Exec(graph.New(), mustParse(t, "CYPHER 5 "+query)); err != nil {
			t.Errorf("CYPHER 5 %s: %v", query, err)
		}
	}
}
