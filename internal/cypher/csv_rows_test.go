package cypher

import (
	"fmt"
	"strings"
	"testing"
)

// brokenAfter returns the path of a CSV file with lines from 0 on, and one that
// is an error after them.
func brokenAfter(t *testing.T, lines int) string {
	t.Helper()
	var content strings.Builder
	content.WriteString("id\n")
	for i := range lines {
		fmt.Fprintln(&content, i)
	}
	content.WriteString("\"\n")
	return writeCSV(t, content.String())
}

func TestLimitsStopReadingCSV(t *testing.T) {
	file := Params{"file": brokenAfter(t, 20), "files": []any{brokenAfter(t, 20)}}
	const load = "CYPHER 25 LOAD CSV WITH HEADERS FROM $file AS line "
	for query, want := range map[string]string{
		load + "RETURN line.id LIMIT 3": "[[0] [1] [2]]",
		load + "RETURN * LIMIT 1":       "[[map[id:0]]]",
		load + "RETURN line LIMIT 0":    "[]",
		load + "WITH line.id AS id WHERE id > '1' RETURN id, linenumber() LIMIT 2":                                 "[[2 4] [3 5]]",
		load + "WITH line LIMIT 4 RETURN count(line)":                                                              "[[4]]",
		load + "WITH line LIMIT 2 CREATE (n:New {id: line.id}) RETURN n.id":                                        "[[0] [1]]",
		load + "RETURN DISTINCT toInteger(line.id) / 3 AS third LIMIT 3":                                           "[[0] [1] [2]]",
		load + "UNWIND [1, 2] AS i RETURN line.id, i SKIP 1 LIMIT 2":                                               "[[0 2] [1 1]]",
		"CYPHER 25 WITH $file AS file, 7 AS x LOAD CSV FROM file AS line RETURN x, line[0], linenumber() LIMIT 2":  "[[7 id 1] [7 0 2]]",
		"CYPHER 25 UNWIND $files + $files AS file LOAD CSV FROM file AS line RETURN * LIMIT 1":                     "[[" + fmt.Sprint(file["files"].([]any)[0]) + " [id]]]",
		"CYPHER 25 UNWIND [1, 2] AS x CALL (x) { LOAD CSV FROM $file AS line RETURN line LIMIT 2 } RETURN x, line": "[[1 [id]] [1 [0]] [2 [id]] [2 [0]]]",
		"CYPHER 25 RETURN EXISTS { LOAD CSV FROM $file AS line RETURN line } AS found":                             "[[true]]",
	} {
		result, err := ExecParams(fixture(t), mustParse(t, query), file)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
	for _, query := range []string{load + "RETURN line.id", load + "RETURN line.id ORDER BY line.id LIMIT 1", load + "RETURN line.id LIMIT 21"} {
		if _, err := ExecParams(fixture(t), mustParse(t, query), file); err == nil {
			t.Errorf("%s does not find the wrong line", query)
		}
	}
}

func TestStarOfNoLines(t *testing.T) {
	result, err := ExecParams(fixture(t), mustParse(t, "CYPHER 25 WITH 1 AS x LOAD CSV FROM $file AS line LET y = x RETURN * LIMIT 3"), Params{"file": writeCSV(t, "")})
	if err != nil || fmt.Sprint(result.Columns, result.Rows) != "[line x y] []" {
		t.Errorf("got %v, %v", result, err)
	}
}
