package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestFormatsOpenSectionsAndQuotes(t *testing.T) {
	for _, test := range []struct{ value, pattern, want string }{
		// The end of the pattern closes a section.
		{"date('2020-08-09')", "yyyy[-MM[-dd", "2020-08-09"},
		{"localtime('04:05')", "HH[:mm[ dd", "04:05"},
		{"localtime('04:05')", "HH[ dd", "04"},
		{"date('2020-08-09')", "[d'x]'", "9x]"},
		// The double quote is a character like others.
		{"localtime('14:05')", `"a"`, `"PM"`},
		{"date('2020-08-09')", `d"M`, `9"8`},
		{"date('2020-08-09')", "''''", "'"},
		{"date('2020-08-09')", "d''M", "9'8"},
	} {
		result, err := ExecParams(graph.New(), mustParse(t, "CYPHER 25 RETURN format("+test.value+", $pattern) AS x"), Params{"pattern": test.pattern})
		if err != nil {
			t.Errorf("%s as %s: %v", test.value, test.pattern, err)
		} else if got := result.Rows[0][0]; got != test.want {
			t.Errorf("%s as %s is %q, want %q", test.value, test.pattern, got, test.want)
		}
	}
}
