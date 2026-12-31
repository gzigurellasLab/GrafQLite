package db

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// Neo4j 2026.11 stores lists of vectors, also of several types and dimensions.
func TestListsOfVectorsAreStored(t *testing.T) {
	path := t.TempDir() + "/vectors.db"
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const list = "[vector([1, 2], 2, INTEGER8), vector([1.5], 1, FLOAT32)]"
	for _, query := range []string{
		"CREATE INDEX FOR (n:A) ON (n.p)",
		"CREATE (:A {k: 1, p: " + list + "}), (:A {k: 2, p: [vector([1, 2], 2, INTEGER8)]})-[:R {p: " + list + "}]->()",
	} {
		if _, err := d.Query("CYPHER 25 " + query); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		for query, want := range map[string]string{
			"MATCH (n:A {p: " + list + "}) RETURN collect(n.k) AS x":                        "List{Long(1)}",
			"MATCH (n:A) WHERE vector([1.5], 1, FLOAT32) IN n.p RETURN collect(n.k) AS x":   "List{Long(1)}",
			"MATCH (n:A {k: 1}) WITH n.p[1] AS p RETURN p = vector([1.5], 1, FLOAT32) AS x": "Boolean('true')",
			"MATCH ()-[r:R]->() RETURN r.p = " + list + " AS x":                             "Boolean('true')",
			"MATCH (n:A {k: 1}) RETURN valueType(n.p[1]) AS x":                              `String("VECTOR<FLOAT32 NOT NULL>(1) NOT NULL")`,
			"MATCH (n:A {k: 2}) RETURN n.p IS :: LIST<VECTOR> AS x":                         "Boolean('true')",
		} {
			result, err := d.Query("CYPHER 25 " + query)
			if err != nil {
				t.Errorf("%s: %v", query, err)
			} else if got := cypher.ValueText(result.RawRows[0][0]); got != want {
				t.Errorf("%s: %s, want %s", query, got, want)
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
}
