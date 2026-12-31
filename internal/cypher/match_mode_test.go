package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestMatchAndPathModeNames(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a)-[:R]->(a)")
	for pattern, want := range map[string]int64{
		"REPEATABLE ELEMENTS (a)-->{1,2}(b)":             2,
		"REPEATABLE ELEMENT (a)-->{1,2}(b)":              2,
		"REPEATABLE ELEMENT BINDINGS (a)-->{1,2}(b)":     2,
		"REPEATABLE ELEMENT BINDINGS = (a)-->{1,2}(b)":   2, // a path with the name BINDINGS
		"DIFFERENT RELATIONSHIPS (a)-->{1,2}(b)":         1,
		"DIFFERENT RELATIONSHIP (a)-->{1,2}(b)":          1,
		"DIFFERENT RELATIONSHIP BINDINGS (a)-->{1,2}(b)": 1,
		"WALK (a)-->{1,2}(b)":                            1,
		"WALK PATHS (a)-->{1,2}(b)":                      1,
		"TRAIL PATH (a)-->{1,2}(b)":                      1,
	} {
		result, err := Exec(g, mustParse(t, "CYPHER 25 MATCH "+pattern+" RETURN count(*) AS x"))
		if err != nil {
			t.Errorf("%s: %v", pattern, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s has %v rows, want %d", pattern, got, want)
		}
	}
}

// The errors are those of Neo4j 2026.11.
func TestWrongMatchModes(t *testing.T) {
	for query, want := range map[string]string{
		"CYPHER 25 MATCH REPEATABLE ^FOO (a) RETURN a":  "Invalid input 'FOO': expected a graph pattern, 'ELEMENT' or 'ELEMENTS'",
		"CYPHER 25 MATCH DIFFERENT ^NODES (a) RETURN a": "Invalid input 'NODES': expected a graph pattern, 'RELATIONSHIP' or 'RELATIONSHIPS'",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		_, err := Parse(query)
		if err == nil || err.Error() != "cypher: "+want {
			t.Errorf("%s:\n got %v,\nwant %s", query, err, want)
		} else if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
	}
}
