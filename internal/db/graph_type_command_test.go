package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func graphTypeOfDatabase(t *testing.T, d *DB) string {
	t.Helper()
	return rowsOf(t, d, "SHOW CURRENT GRAPH TYPE")[0][0].(string)
}

const petsGraphType = `ALTER CURRENT GRAPH TYPE SET {
	(:Person => :Resident {name :: STRING}),
	(:Pet => :Resident&Animal {number :: INTEGER IS KEY, certificate :: STRING IS UNIQUE, name :: STRING}),
	(:City => {name :: STRING NOT NULL}),
	(:Person)-[:LIVES_IN => {since :: DATE}]->(:City),
	()-[:SEES => {at :: DATE}]->(),
	CONSTRAINT animal_id FOR (a:Animal) REQUIRE a.id IS UNIQUE,
	CONSTRAINT resident_address FOR (r:Resident) REQUIRE r.address :: STRING
}`

// A command that does not go with the graph type of the database changes
// nothing, and says why with the status of Neo4j.
func TestGraphTypeCommandsThatDoNotGoWithTheGraphType(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, petsGraphType)
	mustQuery(t, d, "CREATE CONSTRAINT shop_name FOR (s:Shop) REQUIRE s.name IS UNIQUE")
	before := graphTypeOfDatabase(t, d)
	for _, test := range []struct{ command, status, message string }{
		{"ADD { (:Person => {age :: INTEGER}) }", "22NCA", "`Person`"},
		{"ADD { ()-[:SEES => {age :: INTEGER}]->() }", "22NCB", "`SEES`"},
		{"ADD { (:Dog => :Person) }", "22NC4", "`Person`"},
		{"ADD { (:Animal => {id :: INTEGER}) }", "22NC4", "`Animal`"},
		{"ADD { CONSTRAINT c FOR (p:Person) REQUIRE p.age IS :: INTEGER }", "22NC6", "label `Person`"},
		{"ADD { CONSTRAINT c FOR ()-[s:SEES]->() REQUIRE s.age IS NOT NULL }", "22NC7", "relationship type `SEES`"},
		{"ADD { (:Resident => {name :: STRING}) }", "22NC4", "`Resident`"},
		{"ADD { CONSTRAINT animal_id FOR (d:Dog) REQUIRE d.id IS UNIQUE }", "22N67", "'animal_id'"},
		{"ADD { CONSTRAINT other FOR (a:Animal) REQUIRE a.id IS UNIQUE }", "22N65", "animal_id"},
		{"ADD { CONSTRAINT other FOR (s:Shop) REQUIRE s.name IS KEY }", "22N66", "shop_name"},
		{"ADD { (:Cat =>)-[:CHASES =>]->() }", "22NC5", "(:`Cat` =>)"},
		{"ALTER { (:Cat => {name :: STRING}) }", "22NC5", "(:`Cat` =>)"},
		{"ALTER { ()-[:CHASES => {name :: STRING}]->() }", "22NC5", "()-[:`CHASES` =>]->()"},
		{"ALTER { (:City => :Person) }", "22NC4", "`Person`"},
		{"DROP { (:Cat =>) }", "22NC5", "(:`Cat` =>)"},
		{"DROP { ()-[:CHASES =>]->() }", "22NC5", "()-[:`CHASES` =>]->()"},
		{"DROP { (:Pet => :Resident&Animal) }", "22NCC", "(:`Pet` => :`Animal`&`Resident`)"},
		{"DROP { ()-[:SEES => {at :: STRING}]->() }", "22NCD", "()-[:`SEES` => {`at` :: STRING}]->()"},
		{"DROP { (:City =>) }", "22NCE", "label `City`"},
		{"DROP { CONSTRAINT missing }", "22N64", "missing"},
	} {
		_, err := d.Query("ALTER CURRENT GRAPH TYPE " + test.command)
		if err == nil || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s: error = %v, want %s", test.command, err, test.message)
			continue
		}
		var described interface{ GQLStatus() *gqlstatus.Status }
		if !errors.As(err, &described) {
			t.Errorf("%s: no status in %v", test.command, err)
			continue
		}
		code := described.GQLStatus().Code
		for cause := described.GQLStatus().Cause; cause != nil; cause = cause.Cause {
			code = cause.Code
		}
		if code != test.status {
			t.Errorf("%s: status = %s, want %s", test.command, code, test.status)
		}
		if after := graphTypeOfDatabase(t, d); after != before {
			t.Fatalf("%s changed the graph type to %s", test.command, after)
		}
	}
}

func TestDropConstraintOfAnElementType(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "ALTER CURRENT GRAPH TYPE SET { (:City => {name :: STRING NOT NULL}) }")
	for _, row := range rowsOf(t, d, "SHOW CONSTRAINTS YIELD name") {
		for _, command := range []string{"DROP CONSTRAINT %s", "ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT %s }"} {
			_, err := d.Query(fmt.Sprintf(command, row[0]))
			var described *CommandError
			if !errors.As(err, &described) || described.GQLStatus().Cause.Code != "22N68" {
				t.Errorf("%s: %v", command, err)
			}
		}
	}
}

// The elements that a command drops can refer to each other, in any order.
func TestDropGraphTypeElementsTogether(t *testing.T) {
	for _, command := range []string{
		"DROP { (:City =>), ()-[:LIVES_IN =>]->() }",
		"DROP { (:Person)-[:LIVES_IN => {since :: DATE}]->(:City), (:City => {name :: STRING NOT NULL}) }",
	} {
		d := openTestDB(t)
		mustQuery(t, d, petsGraphType)
		mustQuery(t, d, "ALTER CURRENT GRAPH TYPE "+command)
		if shown := graphTypeOfDatabase(t, d); strings.Contains(shown, "City") || strings.Contains(shown, "LIVES_IN") {
			t.Errorf("after %s: %s", command, shown)
		}
	}
}

// Keys and unique values stay when their element type changes or goes.
func TestKeysOutliveTheirElementType(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, petsGraphType)
	constraints := "SHOW CONSTRAINTS YIELD type, labelsOrTypes, properties WHERE 'Pet' IN labelsOrTypes AND (type ENDS WITH 'KEY' OR type ENDS WITH 'UNIQUENESS') RETURN type, properties ORDER BY type"
	before := rowsOf(t, d, constraints)
	if len(before) == 0 {
		t.Fatal("no keys")
	}
	for _, command := range []string{"ALTER { (:Pet => {name :: STRING}) }", "DROP { (:Pet => {name :: STRING}) }"} {
		mustQuery(t, d, "ALTER CURRENT GRAPH TYPE "+command)
		if after := rowsOf(t, d, constraints); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("after %s: constraints = %v, want %v", command, after, before)
		}
	}
}

// Earlier versions stored keys with the properties, and the text of the command.
func TestGraphTypeOfEarlierVersions(t *testing.T) {
	var stored graphTypeCatalog
	if err := json.Unmarshal([]byte(`{
		"specification": "(:Pet => {number :: INTEGER IS KEY, tag :: STRING NOT NULL})",
		"nodes": [{"name": "Pet", "alias": "p", "properties": [
			{"name": "number", "type": "INTEGER", "required": true, "key": true}, {"name": "mail", "type": "STRING", "unique": true},
			{"name": "tag", "type": "STRING", "required": true}]}]
	}`), &stored); err != nil {
		t.Fatal(err)
	}
	read, err := parseGraphTypeSpecification("{(:Pet => {number :: INTEGER IS KEY, mail :: STRING IS UNIQUE, tag :: STRING NOT NULL})}")
	if err != nil {
		t.Fatal(err)
	}
	got, want := canonicalGraphTypeSpecification(stored.withoutInlineConstraints(), nil), canonicalGraphTypeSpecification(read, nil)
	if got != want || !strings.Contains(got, "IS KEY") || !strings.Contains(got, "IS UNIQUE") {
		t.Errorf("graph type = %s\nwant %s", got, want)
	}
}

// SHOW CURRENT GRAPH TYPE writes a command that gives the same graph type.
func TestShownGraphTypeCanBeSetAgain(t *testing.T) {
	d, other := openTestDB(t), openTestDB(t)
	mustQuery(t, d, petsGraphType)
	mustQuery(t, d, "CREATE CONSTRAINT shop_name FOR (s:Shop) REQUIRE (s.name, s.city) IS KEY")
	shown := graphTypeOfDatabase(t, d)
	mustQuery(t, other, "ALTER CURRENT GRAPH TYPE SET "+shown)
	if again := graphTypeOfDatabase(t, other); again != shown {
		t.Errorf("graph type = %s\nwant %s", again, shown)
	}
	if !strings.Contains(shown, "(:`Person` =>)-[:`LIVES_IN` => {`since` :: DATE}]->(:`City` =>)") {
		t.Errorf("graph type = %s", shown)
	}
}
