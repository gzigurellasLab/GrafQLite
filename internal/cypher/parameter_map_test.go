package cypher

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCreateWithParameterMap(t *testing.T) {
	params := Params{"props": map[string]any{"a": int64(1), "b": nil}, "": map[string]any{"a": int64(2)}}
	for query, want := range map[string]int64{
		"CREATE (n $props) RETURN n.a":                                        1,
		"CREATE (n:A&B $props) RETURN n.a":                                    1,
		"CREATE (n IS A $`props`) RETURN n.a":                                 1,
		"CREATE (n $``) RETURN n.a":                                           2,
		"CREATE ($props) WITH * MATCH (n) RETURN n.a":                         1,
		"CREATE ()-[r:R $props]->() RETURN r.a":                               1,
		"CREATE ()-[:R $props]->() WITH * MATCH ()-[r]->() RETURN r.a":        1,
		"CREATE (n $props) RETURN size(keys(n))":                              1,
		"FOREACH (i IN [1] | CREATE (:A $props)) WITH * MATCH (n) RETURN n.a": 1,
	} {
		result, err := ExecParams(graph.New(), mustParse(t, query), params)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if result.Rows[0][0] != want {
			t.Errorf("%s: got %v, want %d", query, result.Rows[0][0], want)
		}
	}
}

func TestParameterMapErrors(t *testing.T) {
	for _, query := range []string{
		"MATCH (n $props) RETURN n",
		"MATCH ()-[r:R $props]->() RETURN r",
		"MERGE (n:A $props) RETURN n",
		"INSERT (n:A $props) RETURN n",
		"RETURN EXISTS {(n $props)}",
		"CREATE (n {a: EXISTS {(m $props)}}) RETURN n",
		"CREATE (n $props {a: 1}) RETURN n",
		"CREATE (n) CREATE (n $props) RETURN n",
		"CREATE (n) CREATE (n $props)-[:R]->() RETURN n",
	} {
		parsed, err := Parse(query)
		if err == nil {
			_, err = ExecParams(graph.New(), parsed, Params{"props": map[string]any{"a": int64(1)}})
		}
		if syntax := new(*SyntaxError); !errors.As(err, syntax) {
			t.Errorf("%s: got %v, want a syntax error", query, err)
		}
	}
	for want, value := range map[string]any{
		"instead got NO_VALUE":                               nil,
		"expected Map, Node or Relationship but was Integer": int64(1),
	} {
		_, err := ExecParams(graph.New(), mustParse(t, "CREATE (n $props)"), Params{"props": value})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", value, err, want)
		}
		if syntax := new(*SyntaxError); errors.As(err, syntax) != (value != nil) {
			t.Errorf("%v: %T", value, err)
		}
	}
}

func TestWriteTokensOfParameterMap(t *testing.T) {
	for _, query := range []string{"CREATE (n:A $props)", "CREATE ()-[:R $props]->()"} {
		if tokens := WriteTokens(mustParse(t, query)); !tokens.DynamicPropertyKey {
			t.Errorf("%s: %+v", query, tokens)
		}
	}
	if tokens := WriteTokens(mustParse(t, "CREATE (n:A {a: 1})")); tokens.DynamicPropertyKey || !slices.Equal(tokens.Properties, []string{"a"}) {
		t.Errorf("%+v", tokens)
	}
}
