package boltserver

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestDefaultLanguageOfDatabases(t *testing.T) {
	server := compositeServer(t)
	for _, command := range []string{"ALTER DATABASE new SET DEFAULT LANGUAGE CYPHER 25", "ALTER DATABASE system SET DEFAULT LANGUAGE CYPHER 25", "ALTER DATABASE films SET DEFAULT LANGUAGE CYPHER 25"} {
		if got := server("system", command); got != "" {
			t.Fatalf("%s: %s", command, got)
		}
	}
	const unknown = "Neo4jError: Neo.ClientError.Statement.SyntaxError (Unknown function 'coll.max' "
	for _, test := range []struct{ database, query, want string }{
		{"new", "RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN MATCH (m:Movie) RETURN m.year AS year NEXT RETURN coll.max([year, 1])", "2021"},
		{"new", "BEGIN CYPHER 5 RETURN coll.max([1, 2])", unknown},
		{"old", "BEGIN RETURN coll.max([1, 2])", unknown},
		{"old", "BEGIN CYPHER 25 RETURN coll.max([1, 2])", "2"},
		{"new", "SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN SHOW INDEXES YIELD name RETURN coll.max([1, 2]) LIMIT 1", "2"},
		{"new", "SHOW DATABASE system YIELD defaultLanguage", "CYPHER 25"},
		{"old", "SHOW DATABASES YIELD name, defaultLanguage WHERE defaultLanguage = 'CYPHER 5' RETURN name", "neo4j, old"},
		{"system", "SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"system", "BEGIN SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		// The language is that of the session's database, not of the graph.
		{"system", "USE old RETURN coll.max([1, 2])", "2"},
		{"old", "USE new RETURN coll.max([1, 2])", unknown},
		{"films", "USE films.old RETURN coll.max([1, 2])", "2"},
		{"films", "BEGIN USE films.old RETURN coll.max([1, 2])", "2"},
		{"films", "CALL { USE films.old RETURN coll.max([1, 2]) AS m } RETURN m", "2"},
		{"new", "RETURN coll.max([1, 2]) + x", "Neo4jError: Neo.ClientError.Statement.SyntaxError (Variable `x` not defined (line 1, column 27 (offset: 26))\n\"RETURN coll.max([1, 2]) + x\"\n                           ^)"},
	} {
		got := server(test.database, test.query)
		if test.want == unknown && len(got) > len(unknown) {
			got = got[:len(unknown)]
		}
		if got != test.want {
			t.Errorf("%s on %s:\n got %s\nwant %s", test.query, test.database, got, test.want)
		}
	}
}

func TestPositionsWithDefaultLanguage(t *testing.T) {
	const statement = "EXPLAIN MATCH (a:New),\n(b) RETURN id(a)"
	query := cypher25Prefix + statement
	for _, offset := range []int{17, 32} {
		position := cypher.NotificationPosition(query, offset+len(cypher25Prefix))
		statuses := []any{map[string]any{"diagnostic_record": map[string]any{"_position": position}}, map[string]any{}}
		placeInStatement(statuses, statement, query)
		got := statuses[0].(map[string]any)["diagnostic_record"].(map[string]any)["_position"]
		if want := cypher.NotificationPosition(statement, offset); !reflect.DeepEqual(got, want) {
			t.Errorf("offset %d: got %v; want %v", offset, got, want)
		}
	}
}
