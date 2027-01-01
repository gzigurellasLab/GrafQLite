package cypher

import "testing"

func TestPathModesWithVariableLength(t *testing.T) {
	const (
		unbounded = "The quantified path pattern may yield an infinite number of rows under match mode 'REPEATABLE ELEMENTS'. Add an upper bound to the quantified path pattern."
		length    = "Using a variable-length relationship such as `"
	)
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 MATCH REPEATABLE ELEMENTS (x), q = (a)-->+(b) RETURN 1", "syntax", unbounded, "42001", "42N53 The quantified path pattern"},
		{"CYPHER 25 MATCH REPEATABLE ELEMENTS (a)(()-->()){2,}(b) RETURN 1", "syntax", unbounded, "42001", "42N53 "},
		{"CYPHER 25 MATCH TRAIL (a)-[*0..]-(b) RETURN a", "syntax", length + "-[*0..]-` together with explicit path mode `TRAIL` is not available.", "42001", "51N26 Using explicit path modes"},
		{"CYPHER 25 MATCH ACYCLIC (a)-->(c)<-[r:X|`Y y`*2 {k: 1}]-(b) RETURN a", "syntax", length + "<-[r:X|`Y y`*2..2 {k: 1}]-` together with explicit path mode `ACYCLIC` is not available.", "42001", "51N26 "},
	})
	for query, want := range map[string]int64{
		"CYPHER 25 MATCH REPEATABLE ELEMENTS (x), q = (a)-->+(b) RETURN 1": 41,
		"CYPHER 25 MATCH REPEATABLE ELEMENTS (x), (a)-->+(b) RETURN 1":     41,
		"CYPHER 25 MATCH REPEATABLE ELEMENTS ((a)-->(b))+ RETURN 1":        36,
		"CYPHER 25 MATCH WALK (a)-[*1..2]->(b) RETURN a":                   24,
	} {
		if _, position := ErrorPlace(runErr(t, fixture(t), query), query); position["offset"] != want {
			t.Errorf("%s: the error is at %v, want %d", query, position, want)
		}
	}
}

func TestInvalidGroupingKeys(t *testing.T) {
	invalid := func(key, alias string) string {
		return "The grouping element '" + key + "' is not a valid grouping key. A grouping element that references the projection item alias `" + alias + "` must be a simple variable reference."
	}
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 MATCH (m) RETURN m AS a GROUP BY a.year", "syntax", invalid("a.year", "a"), "42001", "42I80 The grouping element 'a.year'"},
		{"CYPHER 25 MATCH (m) RETURN m.x AS a GROUP BY a + 1", "syntax", invalid("a + 1", "a"), "42001", "42I80 "},
		{"CYPHER 25 MATCH (m) WITH m GROUP BY m.x RETURN m", "syntax", invalid("m.x", "m"), "42001", "42I80 "},
		{"CYPHER 25 MATCH (m) RETURN m.x AS a GROUP BY b.x", "syntax", "Variable `b` not defined", "42001", "42N62 "},
		{"CYPHER 25 MATCH (m) RETURN m.x AS a GROUP BY a, count(*)", "syntax", "Invalid use of aggregating function count(...) in this context", "42001", "42I"},
	})
	// Neo4j rejects this one.
	run(t, fixture(t), "CYPHER 25 MATCH (a) RETURN a.name AS a GROUP BY a.name")
}
