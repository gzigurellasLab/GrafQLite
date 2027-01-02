package boltserver

import (
	"fmt"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// remoteFilms adds aliases for the database old of another server, which is
// this one: far, and films.far in the composite database.
func remoteFilms(t *testing.T) (driver neo4j.Driver, run func(database, query string) string) {
	t.Helper()
	connect, run := compositeServerWithDrivers(t)
	driver = connect("neo4j")
	for _, name := range []string{"far", "films.far"} {
		if got := run("system", `CREATE ALIAS `+name+` FOR DATABASE old AT 'bolt://`+driver.Target().Host+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`); got != "" {
			t.Fatal(got)
		}
	}
	return driver, run
}

// The summary of a query counts the changes on another server.
func TestChangesOfRemoteDatabasesAreCounted(t *testing.T) {
	driver, _ := remoteFilms(t)
	const create = "CREATE (a:New {x: 1})-[:TO]->(b:New) SET b.y = 2 REMOVE a:New DETACH DELETE b"
	const created = "nodes +2 -1, relationships +1 -1, properties 2, labels +2 -1, indexes +0 -0, constraints +0 -0"
	for _, test := range []struct{ database, query, want string }{
		{"old", create, created},
		{"far", create, created},
		{"films", "USE films.far " + create, created},
		{"films", "CALL () { USE films.far " + create + " }", created},
		{"films", "UNWIND [1, 2] AS i CALL (i) { USE films.far CREATE (:New {i: i}) }", "nodes +2 -0, relationships +0 -0, properties 2, labels +2 -0, indexes +0 -0, constraints +0 -0"},
		{"far", "CREATE INDEX years FOR (m:Movie) ON (m.year)", "nodes +0 -0, relationships +0 -0, properties 0, labels +0 -0, indexes +1 -0, constraints +0 -0"},
		{"far", "DROP INDEX years", "nodes +0 -0, relationships +0 -0, properties 0, labels +0 -0, indexes +0 -1, constraints +0 -0"},
		{"far", "CREATE CONSTRAINT titles FOR (m:Movie) REQUIRE m.title IS UNIQUE", "nodes +0 -0, relationships +0 -0, properties 0, labels +0 -0, indexes +0 -0, constraints +1 -0"},
		{"far", "DROP CONSTRAINT titles", "nodes +0 -0, relationships +0 -0, properties 0, labels +0 -0, indexes +0 -0, constraints +0 -1"},
		{"films", "UNWIND [1, 2, 3] AS i CALL (i) { USE films.far CREATE (:New {i: i}) } IN TRANSACTIONS OF 2 ROWS", "nodes +3 -0, relationships +0 -0, properties 3, labels +3 -0, indexes +0 -0, constraints +0 -0"},
	} {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: test.database})
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		c := summary.Counters()
		got := fmt.Sprintf("nodes +%d -%d, relationships +%d -%d, properties %d, labels +%d -%d, indexes +%d -%d, constraints +%d -%d",
			c.NodesCreated(), c.NodesDeleted(), c.RelationshipsCreated(), c.RelationshipsDeleted(), c.PropertiesSet(), c.LabelsAdded(), c.LabelsRemoved(),
			c.IndexesAdded(), c.IndexesRemoved(), c.ConstraintsAdded(), c.ConstraintsRemoved())
		if got != test.want {
			t.Errorf("%s: %s: %s\nwant %s", test.database, test.query, got, test.want)
		}
		_ = session.Close()
	}
}

// A path of another server has its nodes in their order, also those that it
// goes through twice.
func TestPathsOfRemoteDatabases(t *testing.T) {
	driver, run := remoteFilms(t)
	if got := run("old", `CREATE (a:P {n: 'a'})-[:AB]->(b:P {n: 'b'})<-[:CB]-(c:P {n: 'c'}), (a)-[:AA]->(a), (b)-[:BA]->(a)`); got != "" {
		t.Fatal(got)
	}
	for _, pattern := range []string{
		"(:P {n: 'a'})", "(:P {n: 'b'})<-[:AB]-()", "(:P {n: 'a'})-[:AA]->()", "(:P {n: 'a'})-[:AA]->()-[:AB]->()-[:BA]->()",
		"(:P {n: 'c'})-[:CB]->()<-[:AB]-()-[:AA]->()<-[:BA]-()",
	} {
		const describe = " [n IN nodes(p) | n.n] AS nodes, [r IN relationships(p) | type(r)] AS types, length(p) AS l"
		want := run("old", "MATCH p = "+pattern+" RETURN"+describe)
		if got := run("films", "CALL () { USE films.far MATCH p = "+pattern+" RETURN p } RETURN"+describe); got != want {
			t.Errorf("%s: %s\nwant %s", pattern, got, want)
		}
		steps := func(database string) (string, error) {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
			defer func() { _ = session.Close() }()
			result, err := session.Run("MATCH p = "+pattern+" RETURN p", nil)
			if err != nil {
				return "", err
			}
			record, err := result.Single()
			if err != nil {
				return "", err
			}
			path, text := record.Values[0].(neo4j.Path), ""
			for _, node := range path.Nodes {
				text += fmt.Sprint(node.Props["n"], " ")
			}
			for _, r := range path.Relationships {
				text += fmt.Sprint(r.StartElementId, r.Type, r.EndElementId, " ")
			}
			return text, nil
		}
		near, err := steps("old")
		if err != nil {
			t.Fatal(err)
		}
		if far, err := steps("far"); err != nil || far != near {
			t.Errorf("%s: %s, %v\nwant %s", pattern, far, err, near)
		}
	}
}

// A part of a query on another server has the version of Cypher of the query.
func TestVersionOfPartsOnRemoteDatabases(t *testing.T) {
	_, run := remoteFilms(t)
	for query, want := range map[string]string{
		"CYPHER 25 CALL () { USE films.far RETURN coll.max([1, 2]) AS x } RETURN x":                                  "2",
		"CYPHER 25 UNWIND [1] AS i CALL (i) { USE films.far RETURN coll.max([i, 2]) AS x } RETURN x":                 "2",
		"CYPHER 25 UNWIND [1] AS i CALL (i) { USE films.far RETURN coll.max([i, 2]) AS x } IN TRANSACTIONS RETURN x": "2",
		"BEGIN CYPHER 25 CALL () { USE films.far RETURN coll.max([1, 2]) AS x } RETURN x":                            "2",
	} {
		if got := run("films", query); got != want {
			t.Errorf("%s: %s", query, got)
		}
	}
	// The language of the other database does not matter.
	if got := run("system", "ALTER DATABASE old SET DEFAULT LANGUAGE CYPHER 25 WAIT"); got == "" {
		t.Fatal("no answer")
	}
	if got := run("films", "CYPHER 5 CALL () { USE films.far RETURN id(null) AS x } RETURN x"); got != "<nil>" {
		t.Error(got)
	}
}

// A date with an offset has no name for its zone, also if it comes from another
// server or goes there.
func TestTimeZonesOfRemoteDatabases(t *testing.T) {
	driver, run := remoteFilms(t)
	for _, text := range []string{
		"2020-07-01T12:00:00Z", "2020-07-01T12:00:00Z[UTC]", "2020-07-01T12:00:00Z[Etc/UTC]", "2020-07-01T12:00:00+05:45",
		"2020-07-01T12:00:00+02:00[Europe/Rome]", "1850-01-01T00:00:00+00:49:56[Europe/Rome]",
	} {
		date := "datetime('" + text + "')"
		for _, query := range []string{
			"CALL () { USE films.far RETURN " + date + " AS d } RETURN toString(d) AS d",
			"WITH " + date + " AS d CALL (d) { USE films.far RETURN toString(d) AS there } RETURN there",
			"WITH " + date + " AS d CALL (d) { USE films.far RETURN d AS back } RETURN toString(back) AS back",
		} {
			if got := run("films", query); got != text {
				t.Errorf("%s: %s", query, got)
			}
		}
		zone := func(database string) string {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
			defer func() { _ = session.Close() }()
			result, err := session.Run("RETURN "+date+" AS d", nil)
			if err != nil {
				return err.Error()
			}
			record, err := result.Single()
			if err != nil {
				return err.Error()
			}
			return fmt.Sprint(record.Values[0].(time.Time).Location(), record.Values[0])
		}
		if near, far := zone("old"), zone("far"); near != far {
			t.Errorf("%s: %s, want %s", text, far, near)
		}
	}
}

// Vectors and UUIDs keep their types on the way to another server and back.
func TestVectorsAndUUIDsOfRemoteDatabases(t *testing.T) {
	_, run := remoteFilms(t)
	values := map[string]string{"uuid('550e8400-e29b-41d4-a716-446655440000')": "UUID NOT NULL"}
	for _, coordinates := range []string{"INTEGER8", "INTEGER16", "INTEGER32", "INTEGER", "FLOAT32", "FLOAT"} {
		values["vector([1, -2, 3], 3, "+coordinates+")"] = "VECTOR<" + coordinates + " NOT NULL>(3) NOT NULL"
	}
	for value, kind := range values {
		for _, query := range []string{
			"CALL () { USE films.far RETURN " + value + " AS v } RETURN valueType(v) AS kind, v = " + value + " AS same",
			"WITH " + value + " AS v CALL (v) { USE films.far RETURN valueType(v) AS kind, v = " + value + " AS same } RETURN kind, same",
			"WITH [{v: " + value + "}] AS l CALL (l) { USE films.far RETURN l AS back } RETURN valueType(back[0].v) AS kind, back[0].v = " + value + " AS same",
		} {
			if got, want := run("films", "CYPHER 25 "+query), kind+" true"; got != want {
				t.Errorf("%s: %s, want %s", query, got, want)
			}
		}
	}
}
