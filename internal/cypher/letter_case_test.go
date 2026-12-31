package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j: one letter can become several, and the small
// sigma has another form at the end of a word.
func TestLettersThatChangeTheirNumber(t *testing.T) {
	for expression, want := range map[string]string{
		"toUpper('straße')":      "STRASSE",
		"upper('ﬁ ŉ ẞ \u0390')":  "FI ʼN ẞ \u0399\u0308\u0301",
		"toLower('İ ΑΣ ΑΣΑ Σ')":  "i̇ ας ασα σ",
		"lower('ÀB')":            "àb",
		"toUpper('ı i ǆ ǅ abc')": "I I Ǆ Ǆ ABC",
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %q, want %q", expression, got, want)
		}
	}
}
