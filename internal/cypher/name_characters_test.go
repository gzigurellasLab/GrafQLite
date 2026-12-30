package cypher

import (
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDeprecatedCharactersInNames(t *testing.T) {
	const dollar = ". The character with the Unicode representation `\\u0024` is deprecated for unescaped identifiers"
	for query, want := range map[string][]string{
		"WITH 1 AS a$b RETURN a$b AS `c$d`":  {"01N00 10 " + dollar, "01N00 21 " + dollar},
		"MATCH (n:L$ {k$$y: 1}) RETURN n.x$": {"01N00 9 " + dollar, "01N00 13 " + dollar, "01N00 32 " + dollar},
		"RETURN 1 AS a\u00a3":                {"01N00 12 " + strings.Replace(dollar, "0024", "00a3", 1)},
		"RETURN 1 AS a\u00a3b$c$":            {"01N00 12 " + dollar, "01N00 12 " + strings.Replace(dollar, "0024", "00a3", 1)},
		"RETURN 1 AS a\u200db":               {"01N00 12 " + strings.Replace(dollar, "0024", "200d", 1)},
		"RETURN $a$b AS a€, 'a$b' AS `$`":    nil,
		"MATCH (n), (m$) SET n = m$":         {"01N00 12 " + dollar, "01N00 24 " + dollar, "01N01 24  with replacement. 'SET n = m$' is deprecated. It is replaced by 'SET n = properties(m$)'."},
	} {
		var got []string
		for _, warning := range deprecationsIn(t, query, "5") {
			warning, _, _ = strings.Cut(warning, " and will not be supported")
			got = append(got, warning)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestCypher25RejectsDeprecatedCharactersInNames(t *testing.T) {
	for _, query := range []string{"RETURN 1 AS a$b", "RETURN 1 AS a\u00a3", "RETURN $a$b AS x", "CALL () { RETURN 1 AS a$ } RETURN 1 AS x"} {
		if err := runErr(t, graph.New(), "CYPHER 25 "+query); err == nil || !strings.Contains(err.Error(), "invalid input") {
			t.Errorf("%s: got %v", query, err)
		}
	}
	run(t, graph.New(), "CYPHER 25 RETURN 1 AS `a$b`, 2 AS a€")
	run(t, graph.New(), "RETURN 1 AS a$b")
}
