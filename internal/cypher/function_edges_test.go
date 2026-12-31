package cypher

import "testing"

// Results at the edges of functions, compared with Neo4j 5.26 and 2026.11.
func TestFunctionsAtTheEdges(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]string{
		"split('', '')":                  "['']",
		"split('', ['a', ''])":           "['']",
		"split('', [])":                  "['']",
		"split('abc', '')":               "['a', 'b', 'c']",
		"split('aa', 'a')":               "['', '', '']",
		"split('abcab', ['', 'b'])":      "['a', 'c', 'a']",
		"split('bab', ['', 'b'])":        "['a']",
		"split('a', ['', 'a'])":          "['', '']",
		"split('aa', ['', 'a'])":         "[]",
		"split('xaay', ['a', 'aa'])":     "['x', '', 'y']",
		"split('xaay', ['aa', 'a'])":     "['x', 'y']",
		"split('aé𝒳b', '')":              "['a', 'é', '𝒳', 'b']",
		"coll.sort(coll.sort([]))":       "[]",
		"coll.distinct(coll.sort([]))":   "[]",
		"coll.sort(tail([1]))":           "[]",
		"coll.sort([1][0..0])":           "[]",
		"coll.sort([x IN [] | x])":       "[]",
		"toString(-(0.0))":               "'0.0'",
		"toString(-0.0)":                 "'-0.0'",
		"toString(0.0 * -1)":             "'-0.0'",
		"[x IN [0.0] | toString(-x)][0]": "'0.0'",
		"-(1.5)":                         "-1.5",
	} {
		query := "CYPHER 25 RETURN " + expression + " AS got, " + want + " AS want"
		row := run(t, g, query).Rows[0]
		if got, want := ValueText(row[0]), ValueText(row[1]); got != want {
			t.Errorf("%s gives %s, want %s", expression, got, want)
		}
	}
}
