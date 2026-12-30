package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCreateBindsItsPath(t *testing.T) {
	for query, want := range map[string][][]any{
		"CREATE p=()-[:R]->() RETURN length(p)":                                                                   {{int64(1)}},
		"CREATE p=(a:A) RETURN length(p), nodes(p) = [a]":                                                         {{int64(0), true}},
		"CREATE p=(a)-[:R]->(b)<-[:S]-(c) RETURN [r IN relationships(p) | type(r)], nodes(p) = [a, b, c]":         {{[]any{"R", "S"}, true}},
		"CREATE p=(a)-[:R]->(b), q=(b)-[:S]->(c) RETURN length(p), length(q), nodes(p)[1] = nodes(q)[0]":          {{int64(1), int64(1), true}},
		"UNWIND [1, 2] AS i CREATE p=({i: i})-[:R]->() RETURN nodes(p)[0].i":                                      {{int64(1)}, {int64(2)}},
		"CREATE p=(a)-[:R]->(b) SET a.x = 1 RETURN nodes(p)[0].x":                                                 {{int64(1)}},
		"CREATE p=()-[:R]->() WITH p MATCH (x) WHERE x IN nodes(p) RETURN count(x)":                               {{int64(2)}},
		"CREATE p=()-[:R]->() DELETE p RETURN count(*)":                                                           {{int64(1)}},
		"CALL () { CREATE p=()-[:R]->() RETURN p } RETURN length(p)":                                              {{int64(1)}},
		"CREATE (a:A), (b:B) WITH a, b CREATE p=(a)-[:R]->(b) RETURN labels(nodes(p)[0]), labels(nodes(p)[1])[0]": {{[]any{"A"}, "B"}},
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("%s\n got %#v\nwant %#v", query, result.Rows, want)
		}
	}

	result, err := Exec(graph.New(), mustParse(t, "CREATE p=(a)-[:R]->(b) RETURN *"))
	if err != nil || !reflect.DeepEqual(result.Columns, []string{"a", "b", "p"}) {
		t.Errorf("RETURN * = %v, %v", result, err)
	}
}

func TestInsertRejectsNamedPatterns(t *testing.T) {
	_, err := Parse("MATCH (n) INSERT p=(n)-[:R]->() RETURN length(p)")
	if err == nil || !strings.Contains(err.Error(), "Named patterns are not allowed in `INSERT`. Use `CREATE` instead or remove the name.") {
		t.Fatalf("got %v", err)
	}
}
