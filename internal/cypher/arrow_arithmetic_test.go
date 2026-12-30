package cypher

import (
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The characters of an arrow are also operators. The expected values come from
// Neo4j 5.26 and 2026.11.
func TestArithmeticThatLooksLikeAPattern(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, "CREATE (:N)-[:R]->(:M)")); err != nil {
		t.Fatal(err)
	}
	for expression, want := range map[string]any{
		"(x) - 1":                   int64(4),
		"(x)-(y)":                   int64(3),
		"(x)-y-(y)":                 int64(1),
		"((x)-(y))-1":               int64(2),
		"(x)--1":                    int64(6),
		"(x)-[1][0]":                int64(4),
		"[(x)-1, (x)+1]":            []any{int64(4), int64(6)},
		"[(x)]":                     []any{int64(5)},
		"[(x), y]":                  []any{int64(5), int64(2)},
		"[(1)]":                     []any{int64(1)},
		"[(1+x)*2]":                 []any{int64(12)},
		"[y=(x), 1]":                []any{false, int64(1)},
		"[y=(x)-3]":                 []any{true},
		"[p=(:N)-->() | length(p)]": []any{int64(1)},
		"[(a:N)-->(b) WHERE true | size([(a)-->(c) | 1])]": []any{int64(1)},
		"x<-1":                                    false,
		"1<-x+20":                                 true,
		"(x)<-(y)":                                false,
		"(x)<-[1][0]":                             false,
		"-9<-x<-1":                                true,
		"x<-x IS NULL":                            nil,
		"CASE -x WHEN <-1 THEN 1 ELSE 2 END":      int64(1),
		"COUNT { (:N)-->(:M) }":                   int64(1),
		"COUNT { MATCH (n) WHERE (n)<--(:N) }":    int64(1),
		"[(n:N)-->(m) | labels(m)[0]]":            []any{"M"},
		"COUNT { MATCH (n) WHERE (n)--() }":       int64(2),
		"COUNT { MATCH (n) WHERE NOT (n)-[]-() }": int64(0),
	} {
		result, err := Exec(g, mustParse(t, "WITH 5 AS x, 2 AS y RETURN "+expression))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
	for _, query := range []string{"RETURN (a)-[:R]->", "RETURN [(a)-->(b) WHERE true]"} {
		if _, err := Parse("MATCH (a) " + query); err == nil {
			t.Errorf("%s was accepted", query)
		}
	}
	nested := "1"
	for range 60 {
		nested = "[({a: " + nested + "})-->() , 1]"
	}
	start := time.Now()
	if _, err := Parse("RETURN " + nested); err != nil || time.Since(start) > 5*time.Second {
		t.Errorf("nested patterns: %v after %s", err, time.Since(start))
	}
}
