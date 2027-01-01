package boltserver

import (
	"fmt"
	"strings"
	"testing"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// elementIDs writes the ids of everything in a value, as the driver has them.
func elementIDs(value any) (ids []any) {
	switch value := value.(type) {
	case neo4j.Node:
		return []any{value.ElementId}
	case neo4j.Relationship:
		return []any{value.StartElementId, value.ElementId, value.EndElementId}
	case neo4j.Path:
		for _, node := range value.Nodes {
			ids = append(ids, node.ElementId)
		}
		for _, relationship := range value.Relationships {
			ids = append(ids, relationship.ElementId)
		}
	case []any:
		for _, item := range value {
			ids = append(ids, elementIDs(item)...)
		}
	}
	return ids
}

// A program finds an element again with the element_id of the driver.
func TestElementIDsOfTheDriverAreThoseOfCypher(t *testing.T) {
	connect, run := compositeServerWithDrivers(t)
	run("neo4j", `CREATE (:Person)-[:KNOWS]->(:Person)`)
	driver := connect("neo4j")
	for _, name := range []string{"far", "films.far"} {
		if got := run("system", `CREATE ALIAS `+name+` FOR DATABASE old AT 'bolt://`+driver.Target().Host+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`); got != "" {
			t.Fatal(got)
		}
	}
	for _, test := range []struct{ database, query string }{
		{"neo4j", `MATCH p = (a:Person)-[r]->(b) RETURN [a, r, p], [elementId(a), elementId(a), elementId(r), elementId(b), elementId(a), elementId(b), elementId(r)]`},
		{"neo4j", `CREATE (a)-[r:KNOWS]->(b) RETURN r, [elementId(a), elementId(r), elementId(b)]`},
		{"neo4j", `MATCH (a:Person) RETURN a, [elementId(a)] UNION MATCH (a:Nobody) RETURN a, [elementId(a)]`},
		{"old", `MATCH (n) RETURN n, [elementId(n)]`},
		{"films", `USE films.old MATCH (n) RETURN n, [elementId(n)]`},
		{"films", `CALL () { USE films.old MATCH (n) RETURN n, [elementId(n)] AS ids } RETURN n, ids`},
		{"films", `CALL () { USE films.old MATCH (n) RETURN [n] AS n, elementId(n) AS id } RETURN n, [id] AS ids`},
		{"films", `CALL () { USE films.new MATCH (n) RETURN n } RETURN n, [elementId(n)]`},
		{"films", `UNWIND ['films.old', 'films.new'] AS name CALL (name) { USE graph.byName(name) MATCH (n) RETURN n, elementId(n) AS id } WITH collect(n) AS n, collect(id) AS ids RETURN n, ids`},
		{"films", `CALL () { USE films.far MATCH (n) RETURN n, [elementId(n)] AS ids } RETURN n, ids`},
		{"films", `CALL () { USE films.far MATCH (n) RETURN n } RETURN n, [elementId(n)]`},
		{"films", `UNWIND [1] AS i CALL (i) { USE films.old MATCH (n) RETURN n } IN TRANSACTIONS RETURN n, [elementId(n)]`},
		{"films", `UNWIND [1] AS i CALL (i) { USE films.far MATCH (n) RETURN n } IN TRANSACTIONS RETURN n, [elementId(n)]`},
		{"far", `MATCH (n) RETURN n, [elementId(n)]`},
	} {
		for _, explicit := range []bool{false, true} {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: test.database})
			defer session.Close()
			run := session.Run
			if explicit {
				if strings.Contains(test.query, "IN TRANSACTIONS") {
					continue
				}
				transaction, err := session.BeginTransaction()
				if err != nil {
					t.Fatal(err)
				}
				defer transaction.Close()
				run = func(query string, params map[string]any, _ ...func(*neo4j.TransactionConfig)) (neo4j.Result, error) {
					return transaction.Run(query, params)
				}
			}
			result, err := run(test.query, nil)
			if err != nil {
				t.Errorf("%s: %v", test.query, err)
				continue
			}
			records, err := result.Collect()
			if err != nil || len(records) == 0 {
				t.Errorf("%s: %d rows, %v", test.query, len(records), err)
			}
			for _, record := range records {
				if got, want := fmt.Sprint(elementIDs(record.Values[0])), fmt.Sprint(record.Values[1]); got != want {
					t.Errorf("%s, explicit %v: the driver has %s, elementId() %s", test.query, explicit, got, want)
				}
			}
		}
	}
}
