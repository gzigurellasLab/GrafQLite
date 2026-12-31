package cypher

import (
	"fmt"
	"testing"
)

// Neo4j 2026.11 returns these rows for a file with two lines.
func TestLinenumberAfterOtherClauses(t *testing.T) {
	file := Params{"file": writeCSV(t, "a\nb\n")}
	const load, inner = "CYPHER 25 LOAD CSV FROM $file AS r ", "LOAD CSV FROM $file AS q RETURN q[0] AS q"
	for query, want := range map[string]string{
		load + "RETURN *": "[r] [[[a]] [[b]]]",
		load + "WITH *, linenumber() AS l RETURN DISTINCT *":                                              "[l r] [[1 [a]] [2 [b]]]",
		load + "CALL (*) { RETURN r[0] AS q } RETURN *":                                                   "[q r] [[a [a]] [b [b]]]",
		load + "CALL { RETURN linenumber() AS l } RETURN l":                                               "[l] [[<nil>] [<nil>]]",
		load + "CALL () { RETURN linenumber() AS l } RETURN l":                                            "[l] [[<nil>] [<nil>]]",
		load + "CALL { WITH r RETURN linenumber() AS l } RETURN l":                                        "[l] [[1] [2]]",
		load + "CALL (r) { RETURN linenumber() AS l } RETURN l":                                           "[l] [[1] [2]]",
		load + "CALL (r) { WITH 1 AS o RETURN linenumber() AS l } RETURN l":                               "[l] [[1] [2]]",
		load + "CALL (r) { RETURN 1 AS l UNION RETURN linenumber() AS l } RETURN l":                       "[l] [[1] [1] [2]]",
		load + "CALL (r) { CREATE (x {l: linenumber()}) RETURN x.l AS l } IN TRANSACTIONS RETURN l":       "[l] [[1] [2]]",
		load + "CALL (r) { " + inner + " } RETURN q, linenumber() AS l":                                   "[q l] [[a 1] [b 2] [a 1] [b 2]]",
		load + "CALL () { " + inner + " } RETURN q, linenumber() AS l":                                    "[q l] [[a 1] [b 1] [a 2] [b 2]]",
		load + "WITH r[0] AS a, count(*) AS c RETURN a, linenumber() AS l":                                "[a l] [[a <nil>] [b <nil>]]",
		load + "WITH DISTINCT r[0] AS a RETURN a, linenumber() AS l":                                      "[a l] [[a 1] [b 2]]",
		load + "RETURN r[0] AS a NEXT RETURN a, linenumber() AS l":                                        "[a l] [[a 1] [b 2]]",
		"CYPHER 25 CALL () { " + inner + " } RETURN q, linenumber() AS l":                                 "[q l] [[a 1] [b 2]]",
		"CYPHER 25 WITH 1 AS x CALL (x) { " + inner + " } IN TRANSACTIONS RETURN q, linenumber() AS l":    "[q l] [[a 1] [b 2]]",
		"CYPHER 25 CALL () { LOAD CSV FROM $file AS q RETURN count(*) AS q } RETURN q, linenumber() AS l": "[q l] [[2 <nil>]]",
	} {
		result, err := ExecParams(fixture(t), mustParse(t, query), file)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Columns, " ", result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}
