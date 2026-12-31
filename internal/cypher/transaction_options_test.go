package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTransactionOptionsInAnyOrder(t *testing.T) {
	for _, options := range []string{
		"IN TRANSACTIONS ON ERROR CONTINUE OF 1 ROW REPORT STATUS AS s",
		"IN TRANSACTIONS REPORT STATUS AS s OF 1 ROW ON ERROR BREAK",
		"IN CONCURRENT TRANSACTIONS DISJOINT BY (x) OF 1 ROW REPORT STATUS AS s ON ERROR CONTINUE",
		"IN 1 - 1 CONCURRENT TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS s",
		// Neo4j does not accept this one.
		"IN TRANSACTIONS ON ERROR RETRY REPORT STATUS AS s",
	} {
		for _, body := range []string{"CREATE (:A)", "CREATE (:A) UNION CREATE (:B)"} {
			query := "CYPHER 25 UNWIND [1, 2] AS x CALL (x) { " + body + " } " + options + " RETURN x, s.committed ORDER BY x"
			result, err := Exec(graph.New(), mustParse(t, query))
			if err != nil {
				t.Errorf("%s: %v", query, err)
			} else if got := fmt.Sprint(result.Rows); got != "[[1 true] [2 true]]" {
				t.Errorf("%s: %s", query, got)
			}
		}
	}
}

// The errors were observed on Neo4j 2026.11.
func TestWrongTransactionOptions(t *testing.T) {
	const call = "MATCH (n) CALL (n) { SET n.a = 1 } "
	limits := func(value, rule string) string {
		return "Invalid input. '" + value + "' is not a valid value. Must be a " + rule + "."
	}
	constant := func(reads, option string) string {
		return "It is not allowed to " + reads + " " + option + ", so that the value for " + option + " can be statically calculated."
	}
	const status = "REPORT STATUS can only be used when specifying ON ERROR CONTINUE or ON ERROR BREAK"
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{call + "IN TRANSACTIONS OF 0 ROWS", limits("0", "positive integer"), "42N31", 54},
		{call + "IN TRANSACTIONS OF -1 ROWS", limits("-1", "positive integer"), "42N31", 54},
		{call + "IN TRANSACTIONS OF 1.0 ROWS", limits("1.0", "positive integer"), "42N31", 54},
		{call + "IN TRANSACTIONS OF 'a' ROWS", limits("a", "positive integer"), "42N31", 54},
		{call + "IN TRANSACTIONS OF null ROWS", limits("NULL", "positive integer"), "42N31", 54},
		{call + "IN TRANSACTIONS OF 0x0 ROWS", limits("0x0", "positive integer"), "42N31", 54},
		{call + "IN 0 CONCURRENT TRANSACTIONS", limits("0", "positive integer"), "42N31", 38},
		{call + "IN TRANSACTIONS ON ERROR RETRY FOR -0.5 SECONDS", limits("-0.5", "non-negative number"), "42N31", 70},
		{call + "IN TRANSACTIONS OF [1] ROWS", "Type mismatch: expected Integer but was List<Integer>", "22NB1", 54},
		{call + "IN TRANSACTIONS OF 1 + n.a ROWS", constant("refer to variables in", "OF ... ROWS"), "42N28", 58},
		{call + "IN TRANSACTIONS OF x ROWS", constant("refer to variables in", "OF ... ROWS"), "42N28", 54},
		{call + "IN n.a CONCURRENT TRANSACTIONS", constant("refer to variables in", "IN ... CONCURRENT"), "42N28", 38},
		{call + "IN TRANSACTIONS OF n.a + COUNT { MATCH (n) } ROWS", constant("use patterns in the expression for", "OF ... ROWS"), "42N28", 58},
		{call + "IN TRANSACTIONS ON ERROR RETRY FOR COUNT { () } SECONDS", constant("use patterns in the expression for", "RETRY ... SECONDS"), "42N28", 70},

		{call + "IN TRANSACTIONS REPORT STATUS AS s RETURN s", status, "42I36", 51},
		{call + "IN TRANSACTIONS ON ERROR FAIL REPORT STATUS AS s RETURN s", status, "42I36", 65},
		{call + "IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS n RETURN n", "Variable `n` already declared", "42N59", 86},
		{call + "IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS s", "Query cannot conclude with CALL (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD).", "42N71", 10},
		{call + "IN TRANSACTIONS ON ERROR FAIL ON ERROR FAIL", "Duplicated ON ERROR parameters", "42N19", 65},
		{call + "IN TRANSACTIONS OF 1 ROWS OF 2 ROWS", "Duplicated OF ROWS parameters", "42N19", 61},
		{call + "IN TRANSACTIONS DISJOINT BY (n) RETURN 1", "DISJOINT BY can only be used in CALL { ... } IN CONCURRENT TRANSACTIONS", "42N7A", 51},
		{call + "IN CONCURRENT TRANSACTIONS DISJOINT BY (COUNT { (n) }) RETURN 1", "DISJOINT BY expressions must not contain subquery expressions", "42N7C", 75},
		{call + "IN TRANSACTIONS OF 1 LINES", "Invalid input 'LINES': expected an expression, 'ROW' or 'ROWS'", "42I06", 56},
		{call + "IN TRANSACTIONS ON ERROR CONTINUE REPORT s RETURN s", "Invalid input 's': expected 'STATUS AS'", "42I06", 76},

		{"MATCH (n) CALL (n) { CALL (n) { SET n.a = 1 } IN TRANSACTIONS }", "CALL { ... } IN TRANSACTIONS nested in a regular CALL is not supported", "42N58", 21},
		{"MATCH (n) CALL (n) { CALL (n) { SET n.a = 1 } IN TRANSACTIONS } IN TRANSACTIONS", "Nested CALL { ... } IN TRANSACTIONS is not supported", "42N58", 21},
		{"MATCH (n) SET n.a = 1 WITH n CALL (n) { SET n.a = 1 } IN TRANSACTIONS", "CALL { ... } IN TRANSACTIONS after a write clause is not supported", "42I25", 29},
		{call + "IN TRANSACTIONS RETURN 1 AS a UNION RETURN 1 AS a", "CALL { ... } IN TRANSACTIONS in a UNION is not supported", "42N47", 10},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Cause == nil || status.Cause.Code != tc.code {
			t.Errorf("%s: status %+v, want %s", tc.query, status, tc.code)
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, fmt.Sprintf("(offset: %d)", tc.offset)) {
			t.Errorf("%s: place %q, want %d", tc.query, place, tc.offset)
		}
	}
}

func TestWrongValuesOfTransactionOptions(t *testing.T) {
	for option, want := range map[string]string{
		"IN TRANSACTIONS OF $p ROWS":                        "OF ... ROWS: Invalid input. '0' is not a valid value. Must be a positive integer. (Transactions committed: 0)",
		"IN TRANSACTIONS ON ERROR RETRY FOR $p - 1 SECONDS": "FOR ... SECONDS: Invalid input. '-1' is not a valid value. (Transactions committed: 0)",
	} {
		_, err := ExecParams(graph.New(), mustParse(t, "MATCH (n) CALL { CREATE () } "+option), Params{"p": int64(0)})
		if err == nil || strings.TrimPrefix(err.Error(), "cypher: ") != want {
			t.Errorf("%s: %v, want %s", option, err, want)
		} else if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != "22N03" {
			t.Errorf("%s: status %+v", option, status)
		}
	}
}
