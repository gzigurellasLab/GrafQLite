package cypher

import (
	"strings"
	"testing"
)

// The messages are those of Neo4j 5.26.31, and of 2026.11 for Cypher 25.
func TestWrongTargetsOfUpdates(t *testing.T) {
	const (
		property = "Invalid input none property access expression, expected: static property access or dynamic property access."
		label    = "DELETE doesn't support removing labels from a node. Try REMOVE."
		labels   = "It is not supported to use the `IS` keyword together with multiple labels in "
	)
	for query, want := range map[string]string{
		"MATCH (n) SET n^":                        "Invalid input '': expected an expression, '+=', '.', ':', '=', 'IS' or '['",
		"MATCH (n) SET 1 ^= 2":                    "Invalid input '=': expected '.' or '['",
		"MATCH (n) SET labels(n) ^= 2":            "Invalid input '=': expected '.' or '['",
		"MATCH (n) SET (n)^:A":                    "Invalid input ':': expected an expression, '.' or '['",
		"MATCH (n) SET n.a ^+= 1":                 "Invalid input '+=': expected an expression, '.' or '='",
		"MATCH (n) SET n['a'] ^1":                 "Invalid input '1': expected '='",
		"MATCH (n) SET n.^":                       "Invalid input '': expected an expression or an identifier",
		"MATCH (n) SET n:^!A":                     "Invalid input '!': expected an identifier or '$'",
		"MATCH (n) REMOVE n ^= 1":                 "Invalid input '=': expected an expression, '.', ':', 'IS' or '['",
		"MATCH (n) REMOVE n ^+= 1":                "Invalid input '+=': expected an expression, '.', ':', 'IS' or '['",
		"MATCH (n) REMOVE 1^":                     "Invalid input '': expected '.' or '['",
		"MATCH (n) REMOVE (n)^":                   "Invalid input '': expected an expression, '.' or '['",
		"MATCH (n) DELETE n^:A":                   label,
		"MATCH (n) DELETE n, (n^:A:B)":            label,
		"MATCH (n) ^SET n.b = 1, n IS A:$(\"x\")": labels + "`SET`. Rewrite the expression as `n.b = 1, n IS A, n IS $(\"x\")`.",
		"MATCH (n) ^REMOVE n IS A:B":              labels + "`REMOVE`. Rewrite the expression as `n IS A, n IS B`.",
		"CYPHER 25 MATCH (n) SET n^":              "Invalid input '': expected an expression, '+=', ':', '=' or 'IS'",
		"CYPHER 25 MATCH (n) SET (n)^:A":          "Invalid input ':': expected an expression or '='",
		"CYPHER 25 MATCH (n) SET (^n) = 1":        property,
		"CYPHER 25 MATCH (n) SET ^1 = 2":          property,
		"CYPHER 25 MATCH (n) REMOVE ^n":           property,
		"CYPHER 25 MATCH (n) REMOVE (^n)":         property,
		"CYPHER 25 MATCH (n) SET n.a = 1, ^":      "Invalid input '': expected a variable name or an expression",
		"CYPHER 25 MATCH (n) REMOVE ^":            "Invalid input '': expected a variable name or an expression",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		parsed, err := Parse(query)
		if err == nil {
			err = AnalyzeQuery(parsed)
		}
		if err == nil || err.Error() != "cypher: "+want {
			t.Errorf("%s:\n got %v,\nwant %s", query, err, want)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
	}
}
