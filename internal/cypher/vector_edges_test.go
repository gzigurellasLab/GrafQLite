package cypher

import "testing"

// Compared with Neo4j 2026.11.
func TestVectorsAtTheEdges(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]any{
		"WITH vector([1, 2.5], 2, FLOAT) AS v RETURN v < v":                        nil,
		"WITH vector([1, 2.5], 2, FLOAT) AS v RETURN v > v":                        nil,
		"WITH vector([1, 2.5], 2, FLOAT) AS v RETURN v <= v":                       true,
		"WITH vector([1, 2.5], 2, FLOAT) AS v RETURN v >= v":                       true,
		"RETURN toIntegerList(vector([0.0/0, 1], 2, INTEGER))[0]":                  int64(0),
		"RETURN toIntegerList(vector([0.0/0, 1], 2, INTEGER8))[0]":                 int64(0),
		"RETURN toIntegerList(vector([9223372036854775807.0, 1], 2, INTEGER))[0]":  int64(9223372036854775807),
		"RETURN toIntegerList(vector([-9223372036854775808.0, 1], 2, INTEGER))[0]": int64(-9223372036854775808),
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != want {
			t.Errorf("%s gives %v, want %v", query, got, want)
		}
	}
	for _, number := range []string{"1.0/0", "1e19", "-1e300"} {
		runErr(t, g, "CYPHER 25 RETURN vector(["+number+", 1], 2, INTEGER)")
		runErr(t, g, "CYPHER 25 RETURN vector(["+number+", 1], 2, INTEGER8)")
	}
}
