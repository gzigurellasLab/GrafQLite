package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestTypesInTypePredicates(t *testing.T) {
	for predicate, want := range map[string]bool{
		"time() IS :: TIME WITH TIMEZONE":                                    true,
		"localtime() IS :: TIME WITHOUT TIMEZONE":                            true,
		"datetime() IS :: TIMESTAMP WITH TIMEZONE":                           true,
		"[localdatetime()] IS :: LIST<TIMESTAMP WITHOUT TIMEZONE NOT NULL>":  true,
		"{} IS :: ANY MAP":                                                   true,
		"null IS :: ANY MAP NOT NULL":                                        false,
		"1 IS :: PATHS":                                                      false,
		"null IS :: PATHS":                                                   true,
		"'a' IS :: ANY VALUE<INTEGER | STRING>":                              true,
		"1.5 IS :: ANY VALUE<INTEGER NOT NULL | STRING NOT NULL>":            false,
		"date() IS :: ANY VALUE<ANY<INTEGER | STRING> | DATE>":               true,
		"[1, null] IS :: INTEGER LIST NOT NULL":                              true,
		"null IS :: INTEGER LIST NOT NULL":                                   false,
		"[[1], null] IS :: INTEGER ARRAY NOT NULL LIST":                      false,
		"[[1], []] IS :: INTEGER! LIST! LIST!":                               true,
		"vector([1], 1, INTEGER64) IS :: VECTOR<INT>(1)":                     true,
		"vector([1], 1, INTEGER64) IS :: VECTOR<SIGNED INTEGER NOT NULL>(1)": true,
		"vector([1], 1, FLOAT64) IS :: VECTOR<FLOAT64>":                      true,
		"vector([1], 1, INTEGER8) IS :: VECTOR<INT8>(1) NOT NULL":            true,
		"vector([1], 1, INTEGER8) IS :: VECTOR<INT16>":                       false,
		"null IS :: INTEGER NOT NULL | NOTHING":                              false,
		"1 IS NOT :: INTEGER | FLOAT":                                        false,
		"CASE 1 WHEN IS :: ANY VALUE<INTEGER> THEN true ELSE false END":      true,
		"1 IS :: INTEGER = true":                                             true,
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN "+predicate+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", predicate, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %v", predicate, got, want)
		}
	}
}

func TestWrongTypesInTypePredicates(t *testing.T) {
	const nullable = "All types in a Closed Dynamic Union must be nullable, or be appended with `NOT NULL`"
	const union = "Closed Dynamic Union Types can not be appended with `NOT NULL`, specify `NOT NULL` on all inner types instead."
	for query, want := range map[string]string{
		"RETURN 1 IS :: ^INTEGER | STRING! AS x":               nullable,
		"RETURN 1 IS :: LIST<^INTEGER NOT NULL | STRING> AS x": nullable,
		"RETURN 1 IS :: ANY<INTEGER | STRING> ^NOT NULL AS x":  union,
		"RETURN 1 IS :: SIGNED ^INT AS x":                      "Invalid input 'INT': expected 'INTEGER'",
		"RETURN 1 IS :: ^FOO AS x":                             "Invalid input 'FOO': expected 'ARRAY', 'LIST', 'ANY', 'BOOL', 'BOOLEAN', 'DATE', 'DURATION', 'EDGE', 'FLOAT', 'INT', 'INTEGER', 'LOCAL', 'MAP', 'NODE', 'NOTHING', 'NULL', 'PATH', 'PATHS', 'POINT', 'RELATIONSHIP', 'SIGNED', 'STRING', 'TIME', 'TIMESTAMP', 'PROPERTY VALUE', 'VARCHAR', 'VERTEX' or 'ZONED'",
		"RETURN 1 IS :: TIME ^AS x":                            "Invalid input 'AS': expected 'WITH' or 'WITHOUT'",
		"RETURN 1 IS :: ZONED ^DATE AS x":                      "Invalid input 'DATE': expected 'DATETIME' or 'TIME'",
		"RETURN 1 IS :: LIST<INTEGER ^AS x":                    "Invalid input 'AS': expected '!', '>', 'ARRAY', 'LIST', 'NOT NULL' or '|'",
		"CYPHER 25 RETURN 1 IS :: VECTOR<^FLOAT16>(3) AS x":    "The FLOAT16 and BFLOAT16 coordinate types are not supported.",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		_, err := Parse(query)
		if err == nil || err.Error() != "cypher: "+want {
			t.Errorf("%s:\n got %v,\nwant %s", query, err, want)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
	}
}
