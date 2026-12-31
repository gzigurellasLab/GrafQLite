package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026.11 commits as many batches: a full one waits for the next line.
func TestWrongLineKeepsCommittedBatches(t *testing.T) {
	const load = "CYPHER 25 LOAD CSV WITH HEADERS FROM $file AS line "
	file := Params{"file": brokenAfter(t, 25)}
	for query, want := range map[string]int64{
		load + "CALL (line) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 10 ROWS":                                                                             20,
		load + "CALL (line) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 5 ROWS":                                                                              20,
		load + "WITH toInteger(line.id) AS id WHERE id % 2 = 0 CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS OF 5 ROWS":                                      10,
		load + "CALL (line) { CREATE (:New {id: 1 / (toInteger(line.id) - 12)}) } IN TRANSACTIONS OF 5 ROWS ON ERROR BREAK":                                         10,
		load + "CALL (line) { CREATE (:New {id: 1 / (toInteger(line.id) - 12)}) } IN TRANSACTIONS OF 5 ROWS ON ERROR CONTINUE":                                      15,
		load + "CALL (line) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 10 ROWS REPORT STATUS AS s ON ERROR CONTINUE RETURN s.committed AS c, count(*) AS n": 20,
		load + "CALL (line) { CREATE (n:New {id: line.id}) RETURN n } IN TRANSACTIONS OF 10 ROWS RETURN n.id AS id":                                                 20,
		load + "MATCH (n:Start) CALL (line, n) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 10 ROWS":                                                          0,
		load + "WITH line, COUNT { (:New) } AS c CALL (line) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 10 ROWS":                                            0,
	} {
		g := graph.New()
		run(t, g, "CREATE (:Start)")
		if _, err := ExecParams(g, mustParse(t, query), file); err == nil {
			t.Errorf("%s: no error", query)
		}
		if got := run(t, g, "MATCH (n:New) RETURN count(n)").Rows[0][0]; got != want {
			t.Errorf("%s: %v new nodes, want %d", query, got, want)
		}
	}
}

func TestTransactionsForLinesOfCSV(t *testing.T) {
	const lines = 5_000
	var content strings.Builder
	content.WriteString("id\n")
	for i := range lines {
		fmt.Fprintln(&content, i)
	}
	file := Params{"file": writeCSV(t, content.String())}
	const load = "CYPHER 25 LOAD CSV WITH HEADERS FROM $file AS line WITH toInteger(line.id) AS id "
	for query, want := range map[string]string{
		"CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS":                                                                                                                              "[]",
		"CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS OF 2000 ROWS RETURN count(*) AS c, sum(id) AS s":                                                                              "[[5000 12497500]]",
		"CALL (id) { CREATE (:New {id: id}) } IN 3 CONCURRENT TRANSACTIONS OF 60 ROWS RETURN count(*) AS c":                                                                                 "[[5000]]",
		"CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS OF 100 ROWS RETURN id ORDER BY id DESC LIMIT 2":                                                                               "[[4999] [4998]]",
		"CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS OF 100 ROWS WITH count(*) AS c MATCH (n:New) RETURN count(n) AS n":                                                            "[[5000]]",
		"CALL (id) { CREATE (:New {id: id}) } IN TRANSACTIONS OF 100 ROWS RETURN sum(COUNT { (:New) }) / 5000 AS c":                                                                         "[[5000]]",
		"CALL (id) { MERGE (s:Sum) SET s.n = coalesce(s.n, 0) + 1 RETURN s } IN TRANSACTIONS OF 100 ROWS RETURN min(s.n) AS n":                                                              "[[5000]]",
		"CALL (id) { CREATE (:New {id: id / (id - 150)}) } IN TRANSACTIONS OF 100 ROWS ON ERROR CONTINUE REPORT STATUS AS s RETURN s.committed AS c, count(*) AS n ORDER BY c":              "[[false 100] [true 4900]]",
		"CALL (id) { CREATE (:New {id: id / (id - 150)}) } IN TRANSACTIONS OF 100 ROWS ON ERROR BREAK REPORT STATUS AS s RETURN s.started AS a, s.committed AS c, count(*) AS n ORDER BY n": "[[true true 100] [true false 100] [false false 4800]]",
	} {
		g := graph.New()
		result, err := ExecParams(g, mustParse(t, load+query), file)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}
