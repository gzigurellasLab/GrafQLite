package cypher

import "testing"

func FuzzParseNeverPanics(f *testing.F) {
	for _, seed := range []string{
		"RETURN 1",
		"MATCH (n:Person)-[:KNOWS*1..3]->(m) RETURN n, m",
		"CALL { WITH $x AS x RETURN x + 1 AS y } RETURN y",
		"CREATE (n {text: \"unicode €\", list: [null, true, 1.5]})",
		"SHOW INDEXES YIELD name WHERE name = 'x' RETURN name",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		_, _ = Parse(source)
	})
}
