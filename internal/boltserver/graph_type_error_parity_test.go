package boltserver

import (
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltGraphTypeSyntaxErrorCodesMatchNeo4jEnterprise(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	runQuery(t, driver, `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(p:Person => :Resident {name :: STRING, ssn :: INTEGER})
			REQUIRE (p.name, p.ssn) IS KEY,
		(:City => {population :: INTEGER})
	}`, nil)
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	for _, query := range []string{
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS UNIQUE}) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person => :Resident) }`,
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
			t.Errorf("%q error = %v; want Neo.ClientError.Statement.SyntaxError", query, err)
		}
		if strings.Contains(query, "IS UNIQUE") && (err == nil ||
			!strings.Contains(err.Error(), "Constraint definitions are not supported in the ALTER CURRENT GRAPH TYPE ALTER operation.") ||
			!strings.Contains(err.Error(), "line 1, column 71 (offset: 70)")) {
			t.Errorf("exact graph-type ALTER error = %v", err)
		}
	}
}

func TestBoltGraphTypeWrongCaseDropUsesSyntaxErrorAndPreservesPeer(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()

	for _, query := range []string{
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:CaseProbe => {Name :: STRING NOT NULL}) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:caseprobe => {name :: INTEGER NOT NULL}) }`,
		`CYPHER 25 CREATE (:CaseProbe {Name: 'upper'}), (:caseprobe {name: 7})`,
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("prepare case-distinct graph types with %q: %v", query, err)
		}
	}
	beforeResult, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := beforeResult.Collect()
	if err != nil || len(before) != 1 {
		t.Fatalf("graph type before wrong-case DROP = %#v, err=%v", before, err)
	}

	failed, err := session.Run(`CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:CASEPROBE =>) }`, nil)
	if err == nil {
		_, err = failed.Consume()
	}
	if !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
		t.Fatalf("wrong-case graph-type DROP error = %v; want Neo.ClientError.Statement.SyntaxError", err)
	}
	afterFailureResult, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil {
		t.Fatal(err)
	}
	afterFailure, err := afterFailureResult.Collect()
	if err != nil || len(afterFailure) != 1 || before[0].Values[0] != afterFailure[0].Values[0] {
		t.Fatalf("wrong-case DROP changed graph type: before=%#v after=%#v err=%v", before, afterFailure, err)
	}

	result, err := session.Run(`CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:caseprobe =>) }`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("drop exact-case graph type: %v", err)
	}
	validPeer, err := session.Run(`CYPHER 25 CREATE (:CaseProbe {Name: 'still enforced'})`, nil)
	if err != nil {
		t.Fatalf("case-distinct peer was not retained after exact-case DROP: %v", err)
	}
	if _, err := validPeer.Consume(); err != nil {
		t.Fatalf("consume write to retained case-distinct peer: %v", err)
	}
	invalidPeer, err := session.Run(`CYPHER 25 CREATE (:CaseProbe {Name: 9})`, nil)
	if err == nil {
		_, err = invalidPeer.Consume()
	}
	if err == nil {
		t.Fatal("remaining case-distinct graph type did not enforce its property type")
	}
}

func TestBoltGraphTypeConstraintCreationFailureMatchesNeo4j(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()

	seed, err := session.Run(`CYPHER 25 CREATE (:Legacy {name: 'duplicate'}), (:Legacy {name: 'duplicate'})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	beforeRecords, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil {
		t.Fatal(err)
	}
	beforeRows, err := beforeRecords.Collect()
	if err != nil || len(beforeRows) != 1 {
		t.Fatalf("SHOW graph type before rejected ADD = %#v, err=%v", beforeRows, err)
	}
	failed, err := session.Run(`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD {
		CONSTRAINT legacy_name FOR (n:Legacy) REQUIRE n.name IS UNIQUE
	}`, nil)
	if err == nil {
		_, err = failed.Consume()
	}
	if !hasNeo4jCode(err, "Neo.DatabaseError.Schema.ConstraintCreationFailed") {
		t.Fatalf("conflicting graph-type ADD error = %v; want Neo.DatabaseError.Schema.ConstraintCreationFailed", err)
	}

	afterResult, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil {
		t.Fatal(err)
	}
	afterRows, err := afterResult.Collect()
	if err != nil || len(afterRows) != 1 || beforeRows[0].Values[0] != afterRows[0].Values[0] {
		t.Fatalf("failed ADD changed graph type: before=%#v after=%#v err=%v", beforeRows, afterRows, err)
	}
}

func TestBoltGraphTypePropertyTypeErrorsMatchNeo4jFormat(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()

	runQuery(t, driver, `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:Person => {name :: STRING NOT NULL}),
		(:Person)-[:KNOWS => {since :: INTEGER NOT NULL}]->(:Person)
	}`, nil)
	cases := []struct {
		name, query, entity, selector, element, property, expected, actual string
	}{
		{
			name: "node property type", query: `CYPHER 25 CREATE (:Person {name: 17})`,
			entity: "Node", selector: "label", element: "Person", property: "name", expected: "STRING", actual: "INTEGER",
		},
		{
			name:   "relationship property type",
			query:  `CYPHER 25 CREATE (:Person {name: 'Ada'})-[:KNOWS {since: 'wrong'}]->(:Person {name: 'Lin'})`,
			entity: "Relationship", selector: "type", element: "KNOWS", property: "since", expected: "INTEGER", actual: "STRING",
		},
	}
	for _, test := range cases {
		result, err := session.Run(test.query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if !hasNeo4jCode(err, "Neo.ClientError.Schema.ConstraintValidationFailed") {
			t.Errorf("%s error = %v; want Neo.ClientError.Schema.ConstraintValidationFailed", test.name, err)
			continue
		}
		for _, want := range []string{
			test.entity + "(", " with " + test.selector + " `" + test.element + "`",
			"required the property `" + test.property + "` to be of type `" + test.expected + "`",
			"but was of type `" + test.actual + "`.",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s diagnostic %q does not contain %q", test.name, err, want)
			}
		}
	}
}

func TestBoltGraphTypeHeterogeneousPropertyArrayUsesTypeError(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()

	runQuery(t, driver, `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:TypedCollections => {variants :: LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>})
	}`, nil)

	result, err := session.Run(`CYPHER 25 CREATE (:TypedCollections {variants: [1, 'two']})`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if !hasNeo4jCode(err, "Neo.ClientError.Statement.TypeError") {
		t.Fatalf("heterogeneous property array error = %v; want Neo.ClientError.Statement.TypeError", err)
	}

	count := runQuery(t, driver, `MATCH (n:TypedCollections) RETURN count(n) AS count`, nil)
	got, _ := count[0].Get("count")
	if got != int64(0) {
		t.Fatalf("failed heterogeneous-array write persisted a node: count=%v", got)
	}
}
