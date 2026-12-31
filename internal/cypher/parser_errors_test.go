package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestErrorsOfTheParser(t *testing.T) {
	const (
		clauses = "'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', " +
			"'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE', "
		selectors  = "Multiple path patterns cannot be used in the same clause in combination with a selective path selector."
		expression = "Variable length relationships must not use relationship type expressions."
		colon      = "The semantics of using colon in the separation of alternative relationship types in conjunction with\nthe use of variable binding, inlined property predicates, or variable length is no longer supported.\nPlease separate the relationships types using `:X|Y|`a b`` instead."
	)
	for _, tc := range []struct {
		query, message string
		offset         int
		cause          string
	}{
		{"MATCH (n:$()) RETURN n", "Invalid input ')': expected an expression", 11, "42I06"},
		{"MATCH (n:$(1 2)) RETURN n", "Invalid input '2': expected an expression or ')'", 13, "42I06"},
		{"MATCH (n:$) RETURN n", "Invalid input ')': expected '(', 'ALL' or 'ANY'", 10, "42I06"},
		{"MATCH (n:$any) RETURN n", "Invalid input ')': expected '('", 13, "42I06"},
		{"MATCH (n:$foo(['A'])) RETURN n", "Invalid input 'foo': expected '(', 'ALL' or 'ANY'", 10, "42I06"},
		{"MATCH (n:A RETURN n", "Invalid input 'RETURN': expected a parameter, '&', ')', ':', 'WHERE', '{' or '|'", 11, "42I06"},
		{"INSERT (n:$('A'))", "Invalid input '$': expected an identifier", 10, "42I06"},
		{"INSERT (a), p = (n)", "Named patterns are not allowed in `INSERT`. Use `CREATE` instead or remove the name.", 12, "42I54"},
		{"CYPHER 25 RETURN 1 AS x NEXT", "Invalid input '': expected " + clauses + "'WHEN', 'WITH' or '{'", 28, "42I06"},
		{"CYPHER 25 WHEN true THEN ELSE RETURN 1", "Invalid input 'ELSE': expected " + clauses + "'WITH' or '{'", 25, "42I06"},
		{"OPTIONAL RETURN 1", "Invalid input 'RETURN': expected 'CALL' or 'MATCH'", 9, "42I06"},
		{"MATCH ANY SHORTEST (a)-->+(b), (c) RETURN 1", selectors, 19, "42I45"},
		{"CYPHER 25 MATCH ANY SHORTEST (a)-->+(b), (c) RETURN 1", selectors + " You may want to use multiple MATCH clauses, or you might want to consider using the REPEATABLE ELEMENTS match mode.", 29, "42I45"},
		{"CYPHER 25 MATCH REPEATABLE ELEMENTS ACYCLIC (a)-->(b) RETURN 1", "REPEATABLE ELEMENTS with ACYCLIC path mode is not supported.", 36, "42N60"},
		{"MATCH p = ANY 0 (a)-->(b) RETURN p", "The path count needs to be greater than 0.", 14, "42N31"},
		{"MATCH p = SHORTEST 0 GROUPS (a)-->(b) RETURN p", "The group count needs to be greater than 0.", 19, "42N31"},
		{"MATCH p = SHORTEST 1.5 (a)-->(b) RETURN p", "Invalid input '1.5': expected a graph pattern", 19, "42I06"},
		{"RETURN 1 AS x LIMIT 1 SKIP 1", "RETURN can only be used at the end of the query.", 0, "42I38"},
		{"CYPHER 25 RETURN 1 AS x LIMIT 1 SKIP 1", "42I63: `ORDER BY`, `SKIP` and `LIMIT` can only be used in this order in `RETURN`.", 10, "42I63"},
		{"MATCH ()-[r:X|:Y|:`a b`]->() RETURN 1", colon, 16, "42I20"},
		{"MATCH ()-[:!A*1..2]->() RETURN 1", expression, 11, "42I41"},
		{"MATCH ()-[:A&B*]->() RETURN 1", expression, 12, "42I41"},
		{"MATCH (()-[*1..2]->())+ RETURN 1", "Variable length relationships cannot be part of a quantified path pattern.", 9, "42I41"},
		{"MATCH ()-[*1.5]->() RETURN 1", "Invalid input '1.5': expected a parameter, '..', 'WHERE', ']', '{' or an integer value", 11, "42I06"},
		{"RETURN + + 1", "Invalid input '+': expected an expression", 9, "42I06"},
		{"RETURN [1][..]", "The start or end (or both) is required for a collection slice", 10, "42N20"},
		{"RETURN [1][]", "Invalid input ']': expected an expression or '..'", 11, "42I06"},
		{"CYPHER 25 RETURN {a 1}", "Invalid input '1': expected an expression", 20, "42I06"},
		{"RETURN $'a'", "Invalid input ''a'': expected an identifier or an integer value", 8, "42I06"},
		{"CYPHER 25 RETURN $", "Invalid input '': expected an identifier, an integer value or an octal integer value", 18, "42I06"},
		{"RETURN CASE 1 END", "Invalid input 'END': expected 'WHEN'", 14, "42I06"},
		{"CYPHER 5 RETURN CASE 1 WHEN IS NOT THEN 1 END", "Invalid input 'THEN': expected 'NFC', 'NFD', 'NFKC', 'NFKD', 'NORMALIZED', 'NULL' or 'TYPED'", 35, "42I06"},
		{"CYPHER 5 RETURN CASE 1 WHEN ~ 1 THEN 1 END", "Invalid input '~': expected an expression, '!=', '::', '<', '<=', '<>', '=', '=~', '>', '>=', 'IS', 'ENDS WITH' or 'STARTS WITH'", 28, "42I06"},
		{"RETURN count(ALL *)", "Invalid input ')': expected an expression", 18, "42I06"},
		{"RETURN trim(LEADING 'a')", "Invalid input ')': expected an expression or 'FROM'", 23, "42I06"},
		{"RETURN trim('a', 'b', 'c', 'd')", "Too many parameters for function 'trim'", 7, "42I13"},
		{"CYPHER 25 MATCH (n) SEARCH n IN (FOO", "Invalid input 'FOO': expected 'FULLTEXT INDEX' or 'VECTOR INDEX'", 33, "42I06"},
		{"CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX $i FOR [1] LIMIT 1) RETURN n", "Parameter cannot be used in a VECTOR INDEX clause.", 46, "42I04"},
		{"CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX i FOR 'a' WHERE n.x = 1 LIMIT 1) RETURN n", "WHERE cannot be used together with FULLTEXT INDEX.", 58, "42N14"},
		{"CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX i FOR [1] SKIP 1 LIMIT 1) RETURN n", "SKIP cannot be used together with VECTOR INDEX.", 56, "42N14"},
	} {
		_, err := Parse(tc.query)
		var located interface {
			error
			GQLStatus() *gqlstatus.Status
		}
		if !errors.As(err, &located) {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		_, position := ErrorPlace(err, tc.query)
		if message := strings.TrimPrefix(err.Error(), "cypher: "); message != tc.message || position["offset"] != int64(tc.offset) || located.GQLStatus().Cause.Code != tc.cause {
			t.Errorf("%s:\n  %s at %v (%s)\n  want %s at %d (%s)", tc.query, message, position["offset"], located.GQLStatus().Cause.Code, tc.message, tc.offset, tc.cause)
		}
	}
}
