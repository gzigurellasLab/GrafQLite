package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestFormatsDurations(t *testing.T) {
	for _, test := range []struct{ duration, pattern, want string }{
		// Letters without a meaning for a duration are text.
		{"P1Y5M10DT2H30M5.6S", "PyYMMdDTH", "P11051010T2"},
		{"P1Y5M10DT2H30M5.6S", "d EEE #{x}", "10 EEE #{x}"},
		{"P1Y5M10DT2H30M5.6S", "ppd", "pp10"},
		// Only the single quote marks text, and two of them are one in it.
		{"P1Y5M10DT2H30M5.6S", "y''M", "15"},
		{"P1Y5M10DT2H30M5.6S", "''''", "'"},
		{"P1Y5M10DT2H30M5.6S", "y 'year''s'", "1 year's"},
		{"P1Y5M10DT2H30M5.6S", `"d"`, `"10"`},
		// A field has any width.
		{"P1Y5M10DT2H30M5.6S", "dddd", "0010"},
		{"P1Y5M10DT2H30M5.6S", "qqqqqqqqq", "000000005"},
		// The seconds are rounded down, and the fraction is positive.
		{"-P1Y5M10DT2H30M5.6S", "s", "-9006"},
		{"-P1Y5M10DT2H30M5.6S", "m s S", "-150 -6 4"},
	} {
		query := "CYPHER 25 RETURN format(duration($duration), $pattern) AS x"
		result, err := ExecParams(graph.New(), mustParse(t, query), Params{"duration": test.duration, "pattern": test.pattern})
		if err != nil {
			t.Errorf("%s as %s: %v", test.duration, test.pattern, err)
		} else if got := result.Rows[0][0]; got != test.want {
			t.Errorf("%s as %s is %q, want %q", test.duration, test.pattern, got, test.want)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN format(duration('P1D'), "d'")`)); err == nil {
		t.Error("a quote without an end is not an error")
	}
}
