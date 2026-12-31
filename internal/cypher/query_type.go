package cypher

import (
	"slices"
	"strings"
)

// QueryType classifies a query the way Neo4j does in the Bolt "type" summary
// field: "r" reads, "w" writes and returns nothing, "rw" writes and returns
// columns, and "s" changes the schema or runs an administration command.
func QueryType(source string, returnsColumns bool) string {
	query, err := Parse(source)
	if err != nil || IsCommandPlaceholder(query) {
		// The Cypher parser does not cover schema and administration commands.
		return commandType(source)
	}
	switch {
	case query.SchemaCommand() != nil:
		return "s"
	case HasWrite(query) && returnsColumns:
		return "rw"
	case HasWrite(query):
		return "w"
	case callsSchemaOrDBMSProcedure(query):
		return "s"
	default:
		return "r"
	}
}

// IsCommandPlaceholder reports whether a query parsed as a command that the
// Cypher engine accepts and does not execute.
func IsCommandPlaceholder(query *Query) bool {
	if len(query.Clauses) == 0 {
		return false
	}
	_, ok := query.Clauses[0].(NoopClause)
	return ok
}

func commandType(source string) string {
	if stripped, err := StripComments(source); err == nil {
		source = stripped
	}
	words := strings.Fields(strings.ToUpper(source))
	for index, word := range words {
		if word != "SHOW" {
			continue
		}
		for _, next := range words[index+1:] {
			// These count as reads. The others, such as SHOW USERS and SHOW
			// DATABASES, are administration commands.
			switch strings.TrimRight(next, ";") {
			case "INDEX", "INDEXES", "CONSTRAINT", "CONSTRAINTS", "PROCEDURE", "PROCEDURES",
				"FUNCTION", "FUNCTIONS", "TRANSACTION", "TRANSACTIONS", "SETTING", "SETTINGS":
				return "r"
			case "YIELD", "WHERE":
				return "s"
			}
		}
		return "s"
	}
	return "s"
}

func callsSchemaOrDBMSProcedure(query *Query) bool {
	if query == nil {
		return false
	}
	for _, clause := range query.Clauses {
		switch value := clause.(type) {
		case CallClause:
			if value.IsShowCommand() {
				if slices.Contains([]string{"SHOW DATABASES", "SHOW DEFAULT DATABASE", "SHOW HOME DATABASE", "SHOW CURRENT USER"}, value.Proc) {
					return true
				}
				continue
			}
			if procedure, ok := lookupProcedure(value.Proc); ok && (procedure.DisplayMode == "DBMS" || procedure.DisplayMode == "SCHEMA") {
				return true
			}
		case UnionClause:
			if callsSchemaOrDBMSProcedure(value.Query) {
				return true
			}
		case SubqueryClause:
			if callsSchemaOrDBMSProcedure(&Query{Clauses: value.Clauses}) {
				return true
			}
		}
	}
	return callsSchemaOrDBMSProcedure(query.UnionLeft) || callsSchemaOrDBMSProcedure(query.Union) || callsSchemaOrDBMSProcedure(query.NextQuery)
}
