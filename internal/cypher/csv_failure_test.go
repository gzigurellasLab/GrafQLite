package cypher

import (
	"strings"
	"testing"
)

// Neo4j 2026.11 gives these errors for a file with two lines.
func TestErrorsNameTheLineOfTheCSVFile(t *testing.T) {
	path := writeCSV(t, "a\n1\n")
	params := Params{"file": path, "files": []any{path}}
	const (
		load   = "CYPHER 25 LOAD CSV FROM $file AS r "
		parsed = "cypher: Text cannot be parsed to a Date\n\"a\"\n ^"
		first  = " (Failure when processing file 'FILE' on line 1.)"
		last   = " (Failure when processing file 'FILE' on line 2 (which is the last row in the file).)"
	)
	for query, want := range map[string]string{
		load + "RETURN 1 / 0 AS x":                                                         "cypher: / by zero" + first,
		load + "RETURN toInteger(r[0]) / 0 AS x":                                           "cypher: / by zero" + last,
		load + "WITH r[0] AS q RETURN date(q) AS x":                                        parsed + first,
		load + "RETURN r[0] AS x NEXT RETURN date(x) AS y":                                 parsed + first,
		load + "WITH collect(r[0]) AS q RETURN date(q[0]) AS x":                            parsed,
		load + "RETURN date(head(collect(r[0]))) AS x":                                     parsed,
		load + "RETURN count(date(r[0])) AS x":                                             parsed + first,
		load + "WITH r ORDER BY r[0] DESC RETURN date(r[0]) AS x":                          parsed + first,
		load + "WITH r WHERE date(r[0]) = 1 RETURN r":                                      parsed + first,
		load + "UNWIND date(r[0]) AS x RETURN x":                                           parsed + first,
		load + "CALL (r) { RETURN date(r[0]) AS x } RETURN x":                              parsed + first,
		load + "LOAD CSV FROM $file AS q RETURN date(q[0]) AS x":                           parsed + first,
		load + "CREATE (n {a: date(r[0])})":                                                parsed + first,
		load + "MERGE (n:N {a: null})":                                                     "cypher: Cannot merge the following node because of null property value for 'a': (:N {a: null})" + first,
		load + "CREATE (n) SET n.a = date(r[0])":                                           parsed + first,
		load + "CREATE (n) SET n.a = {b: 1}":                                               "cypher: Property values can only be of primitive types or arrays thereof. Encountered: Map{b -> Long(1)}." + first,
		load + "FOREACH (x IN r | CREATE (n {a: date(x)}))":                                parsed + first,
		load + "CALL (r) { CREATE (n {a: date(r[0])}) } IN TRANSACTIONS OF 1 ROW":          parsed + " (Failure when processing file 'FILE' on line 1., Transactions committed: 0)",
		load + "CALL (r) { CREATE (n {a: toInteger(r[0]) / 0}) } IN TRANSACTIONS OF 1 ROW": "cypher: / by zero (Failure when processing file 'FILE' on line 2 (which is the last row in the file)., Transactions committed: 1)",
		load + "WITH linenumber() AS l, r WHERE l = 2 RETURN date(r[0]) AS x":              "cypher: Text cannot be parsed to a Date\n\"1\"\n ^" + last,
		"CYPHER 25 UNWIND [1] AS r RETURN date('a') AS x":                                  parsed,
	} {
		_, err := ExecParams(fixture(t), mustParse(t, query), params)
		if want := strings.ReplaceAll(want, "FILE", path); err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %s", query, err, want)
		}
	}
	for source, want := range map[string]string{
		"file:///a%20b/c.csv":            "///a b/c.csv",
		"file:/c.csv":                    "/c.csv",
		"http://127.0.0.1/a/c.csv?d=e/f": "c.csv",
	} {
		if got := csvNameInErrors(source); got != want {
			t.Errorf("errors name %s as %s, want %s", source, got, want)
		}
	}
}

func TestStatusOfFailedTransactionNamesTheLine(t *testing.T) {
	path := writeCSV(t, "a\n")
	const report = "CALL (r) { RETURN date(r[0]) AS x } IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS s RETURN s.errorMessage AS m"
	const parsed = "Text cannot be parsed to a Date\n\"a\"\n ^"
	for query, want := range map[string]string{
		"CYPHER 25 UNWIND [['a']] AS r " + report:      parsed,
		"CYPHER 25 LOAD CSV FROM $file AS r " + report: parsed + " (Failure when processing file '" + path + "' on line 1 (which is the last row in the file).)",
	} {
		result, err := ExecParams(fixture(t), mustParse(t, query), Params{"file": path})
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s reports %q, want %q", query, got, want)
		}
	}
}
