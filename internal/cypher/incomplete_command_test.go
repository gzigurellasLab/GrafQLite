package cypher

import (
	"strings"
	"testing"
)

// The messages are those of Neo4j 5.26, and of 2026.11 for Cypher 25.
func TestErrorsNameWhatCanFollow(t *testing.T) {
	for query, want := range map[string]string{
		"DROP":                        "'': expected 'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'SERVER' or 'USER'",
		"DROP foo":                    "'foo': expected 'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'SERVER' or 'USER'",
		"DROP COMPOSITE":              "'': expected 'DATABASE'",
		"CYPHER 25 DROP":              "'': expected 'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'AUTH RULE', 'SERVER' or 'USER'",
		"ALTER":                       "'': expected 'ALIAS', 'DATABASE', 'CURRENT USER SET PASSWORD FROM', 'SERVER' or 'USER'",
		"ALTER CURRENT":               "'': expected 'USER SET PASSWORD FROM'",
		"CYPHER 25 ALTER foo":         "'foo': expected 'ALIAS', 'CURRENT', 'DATABASE', 'AUTH RULE', 'SERVER', 'USER' or 'USERS'",
		"CYPHER 25 ALTER CURRENT":     "'': expected 'USER SET PASSWORD FROM' or 'GRAPH TYPE'",
		"RENAME":                      "'': expected 'ROLE', 'SERVER' or 'USER'",
		"CYPHER 25 RENAME foo":        "'foo': expected 'ROLE', 'AUTH RULE', 'SERVER' or 'USER'",
		"START":                       "'': expected 'DATABASE'",
		"STOP x":                      "'x': expected 'DATABASE'",
		"CREATE":                      "'': expected a graph pattern, 'ALIAS', 'CONSTRAINT', 'DATABASE', 'COMPOSITE DATABASE', 'IMMUTABLE', 'INDEX', 'BTREE INDEX', 'FULLTEXT INDEX', 'LOOKUP INDEX', 'POINT INDEX', 'RANGE INDEX', 'TEXT INDEX', 'VECTOR INDEX', 'OR REPLACE', 'ROLE' or 'USER'",
		"CREATE COMPOSITE":            "'': expected a graph pattern or 'DATABASE'",
		"CREATE COMPOSITE x":          "'x': expected a graph pattern or 'DATABASE'",
		"CREATE RANGE":                "'': expected a graph pattern or 'INDEX'",
		"CREATE IMMUTABLE":            "'': expected a graph pattern or 'ROLE'",
		"CREATE OR":                   "'': expected a graph pattern or 'REPLACE'",
		"CREATE OR x":                 "'x': expected a graph pattern or 'REPLACE'",
		"CYPHER 25 CREATE OR REPLACE": "'': expected 'ALIAS', 'CONSTRAINT', 'DATABASE', 'COMPOSITE DATABASE', 'REPLICA DATABASE', 'IMMUTABLE', 'INDEX', 'FULLTEXT INDEX', 'LOOKUP INDEX', 'POINT INDEX', 'RANGE INDEX', 'TEXT INDEX', 'VECTOR INDEX', 'ROLE', 'AUTH RULE' or 'USER'",
		"CREATE OR REPLACE COMPOSITE": "'': expected 'DATABASE'",
		"CREATE OR REPLACE RANGE x":   "'x': expected 'INDEX'",
		"CYPHER 25 CREATE AUTH":       "'': expected a graph pattern or 'RULE'",
		"INSERT":                      "'': expected '('",

		"RETURN foo(":                   "'': expected an expression, ')', 'ALL' or 'DISTINCT'",
		"RETURN foo(]":                  "']': expected an expression, ')', 'ALL' or 'DISTINCT'",
		"RETURN foo(DISTINCT":           "'': expected an expression, ')' or ','",
		"RETURN foo(1,":                 "'': expected an expression",
		"CALL db.labels(":               "'': expected an expression or ')'",
		"RETURN a[":                     "'': expected an expression or '..'",
		"RETURN a[1":                    "'': expected an expression, '..' or ']'",
		"RETURN a[1..":                  "'': expected an expression or ']'",
		"MATCH (n {":                    "'': expected an identifier or '}'",
		"MATCH (n)-[":                   "'': expected a parameter, a variable name, '*', ':', 'IS', 'WHERE', ']' or '{'",
		"CYPHER 25 FOREACH (x IN [1] |": "'': expected 'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE' or 'WITH'",
	} {
		_, err := Parse(query)
		if err == nil || !strings.HasPrefix(err.Error(), "cypher: Invalid input "+want) || strings.HasPrefix(err.Error()[len("cypher: Invalid input "+want):], ",") {
			t.Errorf("%s: got %v, want %s", query, err, want)
		}
	}
	for _, query := range []string{"CREATE (or)", "CREATE or = (a)", "CREATE composite = (a)"} {
		if _, err := Parse(query); err != nil && strings.Contains(err.Error(), "'DATABASE'") {
			t.Errorf("%s: %v", query, err)
		}
	}
}
