package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestVectorCoordinateTypeNames(t *testing.T) {
	for name, want := range map[string]string{
		"INTEGER": "INTEGER", "INT": "INTEGER", "SIGNED INTEGER": "INTEGER", "INT64": "INTEGER", "INTEGER64": "INTEGER", "integer!": "INTEGER",
		"INT32": "INTEGER32", "INT16": "INTEGER16", "INT8": "INTEGER8", "INTEGER8": "INTEGER8",
		"FLOAT": "FLOAT", "float64": "FLOAT", "FLOAT NOT NULL": "FLOAT", "FLOAT32": "FLOAT32",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN vector([1], 1, "+name+") IS :: VECTOR<"+want+">(1) AS x"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := result.Rows[0][0]; got != true {
			t.Errorf("a vector of %s does not have the coordinate type %s", name, want)
		}
	}
}

// The errors are those of Neo4j 2026.11.
func TestWrongVectorCoordinateTypes(t *testing.T) {
	const unknown = "Invalid vector inner type, expected INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, FLOAT32, FLOAT16 or BFLOAT16"
	for query, want := range map[string]string{
		"CYPHER 25 RETURN vector([1], 1, ^DOUBLE) AS x":   unknown,
		"CYPHER 25 RETURN vector([1], 1, ^FLOAT128) AS x": unknown,
		"CYPHER 25 RETURN vector([1], 1, ^FLOAT16) AS x":  "The FLOAT16 and BFLOAT16 coordinate types are not supported.",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		_, err := Parse(query)
		if err == nil || err.Error() != "cypher: "+want {
			t.Errorf("%s:\n got %v,\nwant %s", query, err, want)
		} else if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
	}
}
