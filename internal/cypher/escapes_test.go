package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26 and 2026.11.
func TestEscapesMatchNeo4j(t *testing.T) {
	for query, want := range map[string]any{
		`RETURN 'a1' =~ '\w\d'`:          true,
		`RETURN 'C:\dir\x'`:              `C:\dir\x`,
		`RETURN "\a\c\0\/\ \%\_"`:        `\a\c\0\/\ \%\_`,
		`RETURN '\t\b\n\r\f\\\'\"'`:      "\t\b\n\r\f\\'\"",
		`RETURN '\\\d'`:                  `\\d`,
		`RETURN '\u00e9\u00E9'`:          "éé",
		`RETURN '\uD83D\uDE00'`:          "😀",
		`RETURN '\\u0041'`:               `\u0041`,
		`RETURN '\U0041'`:                `\U0041`,
		`RETURN 'a\u0027`:                "a",
		"WITH 1 AS `a\\n` RETURN `a\\n`": int64(1),
		// A Unicode escape works everywhere in a query, not only in a string.
		"WITH 1 AS `a\\u0041` RETURN `aA`": int64(1),
		`WITH 1 AS \u0061b RETURN ab`:      int64(1),
		`RETURN \u0031 + 1`:                int64(2),
		`CYPHER 25 RETURN s'\d\{a\}\b{1}'`: "\\d{a}\b1",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}

	for _, query := range []string{`RETURN '\u12'`, `RETURN '\uZZZZ'`, `RETURN '\u`} {
		if _, err := Parse(query); err == nil || !strings.Contains(err.Error(), "expected four hexadecimal digits specifying a unicode character") {
			t.Errorf("%s: got %v", query, err)
		}
	}
}

func TestUnicodeEscapeCannotProduceAnother(t *testing.T) {
	if _, err := Parse(`RETURN '\u005Cu0041'`); err == nil {
		t.Fatal("the text of the query would depend on how often it is decoded")
	}
}
