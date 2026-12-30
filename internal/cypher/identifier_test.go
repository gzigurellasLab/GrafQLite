package cypher

import (
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected results come from a scan of all characters up to U+FFFF with
// Neo4j 5.26 and 2026.11.
func TestIdentifierCharacters(t *testing.T) {
	for name, want := range map[string]bool{
		"é": true, "中文": true, "ª": true, "Ⅷ": true, "_a": true, "‿b": true,
		"a1": true, "a‿b": true, "a٣": true, "a€": true, "a£b": true, "a$b": true, "e\u0301": true,
		"نمی\u200cخواهم": true, // the zero width non-joiner is a part of Persian words
		"℮":              false, "℘": false, "a·b": false, "€a": false, "1a": false, "a²": false, "a@b": false, "\u0301a": false,
	} {
		_, err := Parse("WITH 1 AS " + name + " RETURN " + name)
		if (err == nil) != want {
			t.Errorf("%q: got %v, want accepted = %v", name, err, want)
		}
	}
}

func TestWhitespaceCharacters(t *testing.T) {
	for _, space := range []string{" ", "\t", "\n", "\v", "\f", "\r", "\x1c", "\u00a0", "\u2003", "\u2028", "\u3000"} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN"+space+"1"+space+"AS"+space+"r"))
		if err != nil || !slices.Equal(result.Columns, []string{"r"}) {
			t.Errorf("%q: got %v, %v", space, result, err)
		}
	}
}
