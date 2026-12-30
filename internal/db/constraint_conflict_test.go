package db

import (
	"errors"
	"strings"
	"testing"
)

func TestConstraintConflicts(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		"CREATE INDEX i FOR (n:X) ON (n.i)",
		"CREATE CONSTRAINT u FOR (n:X) REQUIRE n.u IS UNIQUE",
		"CREATE CONSTRAINT r FOR ()-[r:R]-() REQUIRE (r.a, r.`b b`) IS UNIQUE",
		"CREATE CONSTRAINT k FOR (n:X) REQUIRE n.k IS KEY",
		"CREATE CONSTRAINT e FOR (n:X) REQUIRE n.e IS NOT NULL",
		"CREATE CONSTRAINT t FOR (n:X) REQUIRE n.t :: INTEGER",
		"CREATE CONSTRAINT FOR (n:X) REQUIRE n.unnamed IS UNIQUE",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	const (
		equivalent = "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
		sameName   = "Neo.ClientError.Schema.ConstraintWithNameAlreadyExists"
		exists     = "Neo.ClientError.Schema.ConstraintAlreadyExists"
		indexName  = "Neo.ClientError.Schema.IndexWithNameAlreadyExists"
		index      = "Neo.ClientError.Schema.IndexAlreadyExists"
		repeated   = "Neo.ClientError.Schema.RepeatedPropertyInCompositeSchema"
		notDropped = "Neo.DatabaseError.Schema.ConstraintDropFailed"
	)
	for _, test := range []struct{ query, code, message string }{
		{"CREATE CONSTRAINT u FOR (n:X) REQUIRE n.u IS UNIQUE", equivalent, "An equivalent constraint already exists, 'Constraint( id=0, name='u', type='UNIQUENESS', schema=(:X {u}), ownedIndex="},
		{"CYPHER 25 CREATE CONSTRAINT u FOR (n:X) REQUIRE n.u IS UNIQUE", equivalent, "type='NODE PROPERTY UNIQUENESS', schema=(:X {u}), ownedIndex=3, graphTypeDependence='UNDESIGNATED' )'."},
		{"CREATE CONSTRAINT FOR (n:X) REQUIRE n.unnamed IS UNIQUE", equivalent, "schema=(:X {unnamed})"},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.u IS UNIQUE", exists, "Constraint already exists: Constraint( id=0, name='u', type='UNIQUENESS',"},
		{"CREATE CONSTRAINT new FOR ()-[r:R]-() REQUIRE (r.a, r.`b b`) IS UNIQUE", exists, "name='r', type='RELATIONSHIP UNIQUENESS', schema=()-[:R {a, b b}]-(),"},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.k IS KEY", exists, "name='k', type='NODE KEY', schema=(:X {k}),"},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.e IS NOT NULL", exists, "name='e', type='NODE PROPERTY EXISTENCE', schema=(:X {e}) )"},
		{"CYPHER 25 CREATE CONSTRAINT new FOR (n:X) REQUIRE n.t :: INT", exists, "name='t', type='NODE PROPERTY TYPE', schema=(:X {t}), graphTypeDependence='INDEPENDENT', propertyType=INTEGER )"},
		{"CREATE CONSTRAINT u FOR (n:X) REQUIRE n.new IS UNIQUE", sameName, "There already exists a constraint called 'u'."},
		{"CREATE CONSTRAINT u FOR (n:X) REQUIRE n.u IS KEY", sameName, "There already exists a constraint called 'u'."},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.u IS KEY", exists, "Constraint already exists: Constraint( id=0, name='u',"},
		{"CYPHER 25 CREATE CONSTRAINT new FOR (n:X) REQUIRE n.k IS UNIQUE", exists, "Conflicting constraint already exists: Constraint( id=2, name='k',"},
		{"CREATE CONSTRAINT new IF NOT EXISTS FOR (n:X) REQUIRE n.u IS KEY", exists, "Constraint already exists: Constraint( id=0, name='u',"},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.t :: STRING", exists, "Constraint already exists: Constraint( id=4, name='t',"},
		{"CREATE CONSTRAINT i FOR (n:X) REQUIRE n.new IS UNIQUE", indexName, "There already exists an index called 'i'."},
		{"CREATE CONSTRAINT i IF NOT EXISTS FOR (n:X) REQUIRE n.new IS NOT NULL", indexName, "There already exists an index called 'i'."},
		{"CREATE CONSTRAINT new FOR (n:X) REQUIRE n.i IS UNIQUE", index, "There already exists an index (:X {i}). A constraint cannot be created until the index has been dropped."},
		{"CREATE CONSTRAINT new FOR ()-[r:R]-() REQUIRE (r.a, r.a) IS KEY", repeated, "Constraint on ()-[:R {a, a}]-() includes a property more than once."},
		{"DROP CONSTRAINT nope", notDropped, "Unable to drop constraint `nope`: No such constraint nope."},
		{"DROP CONSTRAINT i", notDropped, "Unable to drop constraint `i`: No such constraint i."},
	} {
		_, err := d.Query(test.query)
		var command *CommandError
		if !errors.As(err, &command) || command.Code != test.code || !strings.Contains(command.Message, test.message) {
			t.Errorf("%s:\n got %#v\nwant %s %s", test.query, err, test.code, test.message)
		}
	}
	for query, want := range map[string]string{
		"CREATE CONSTRAINT new IF NOT EXISTS FOR (n:X) REQUIRE n.u IS UNIQUE":          "`CONSTRAINT u FOR (e:X) REQUIRE (e.u) IS UNIQUE` already exists.",
		"CREATE CONSTRAINT u IF NOT EXISTS FOR (n:X) REQUIRE n.k IS KEY":               "`CONSTRAINT k FOR (e:X) REQUIRE (e.k) IS NODE KEY` already exists.",
		"CYPHER 25 CREATE CONSTRAINT IF NOT EXISTS FOR (n:X) REQUIRE n.k IS KEY":       "`CONSTRAINT k FOR (e:X) REQUIRE (e.k) IS KEY` already exists.",
		"CREATE CONSTRAINT r IF NOT EXISTS FOR (n:Y) REQUIRE n.new IS UNIQUE":          "`CONSTRAINT r FOR ()-[e:R]-() REQUIRE (e.a, e.`b b`) IS UNIQUE` already exists.",
		"CREATE CONSTRAINT IF NOT EXISTS FOR (n:X) REQUIRE n.t :: INT | INT":           "`CONSTRAINT t FOR (e:X) REQUIRE (e.t) IS :: INTEGER` already exists.",
		"CREATE CONSTRAINT new IF NOT EXISTS FOR (n:X) REQUIRE n.e IS NOT NULL":        "`CONSTRAINT e FOR (e:X) REQUIRE (e.e) IS NOT NULL` already exists.",
		"CREATE CONSTRAINT u IF NOT EXISTS FOR (n:X) REQUIRE n.u IS UNIQUE OPTIONS {}": "`CONSTRAINT u FOR (e:X) REQUIRE (e.u) IS UNIQUE` already exists.",
	} {
		result, err := d.Query(query)
		if err != nil || len(result.Statuses) != 1 {
			t.Errorf("%s: %+v, %v", query, result, err)
			continue
		}
		if got := result.Statuses[0].(map[string]any)["description"]; got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
}

func TestConstraintOptions(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	const invalid = "Neo.ClientError.General.InvalidArguments"
	params := map[string]any{"text": "x", "unknown": map[string]any{"nope": 1}}
	for _, test := range []struct{ requirement, message string }{
		{"n.a IS UNIQUE OPTIONS $text", "Could not create uniqueness constraint with options 'String(\"x\")'. Expected a map value."},
		{"n.a IS UNIQUE OPTIONS $unknown", "Failed to create uniqueness constraint: Invalid option provided, valid options are `indexProvider` and `indexConfig`."},
		{"n.a IS KEY OPTIONS {indexConfig: 1}", "Could not create node key constraint with specified index config '1'. Expected a map."},
		{"n.a IS KEY OPTIONS {indexConfig: {a: 1}}", "Could not create node key constraint with specified index config '{a: 1}': range indexes have no valid config values."},
		{"n.a IS UNIQUE OPTIONS {indexProvider: 'x'}", "Could not create uniqueness constraint with specified index provider 'x'.\nThe available index providers for the given type: ['range-1.0']."},
		{"n.a IS UNIQUE OPTIONS {indexProvider: 'text-2.0'}", "Could not create uniqueness constraint with specified index provider 'text-2.0'.\nTo create text index, please use 'CREATE TEXT INDEX ...'.\nThe available index providers for the given type: ['range-1.0']."},
		{"n.a IS UNIQUE OPTIONS {indexProvider: 'token-lookup-1.0'}", "Could not create uniqueness constraint with specified index provider 'token-lookup-1.0'.\nTo create token lookup index, please use 'CREATE LOOKUP INDEX ...'.\nThe available index providers for the given type: ['range-1.0']."},
		{"n.a IS UNIQUE OPTIONS {indexProvider: 'native-btree-1.0'}", "Could not create uniqueness constraint with specified index provider 'native-btree-1.0'.\nInvalid index type b-tree, use range, point or text index instead.\nThe available index providers for the given type: ['range-1.0']."},
		{"n.a IS UNIQUE OPTIONS {indexConfig: {`vector.dimensions`: 3}}", "Could not create uniqueness constraint with specified index config '{vector.dimensions: 3}', contains vector config options.\nTo create vector index, please use 'CREATE VECTOR INDEX ...'."},
		{"n.a IS NOT NULL OPTIONS {indexProvider: 'range-1.0'}", "Could not create node property existence constraint: property existence constraints have no valid options values."},
		{"n.a :: INT OPTIONS {indexConfig: {}}", "Could not create node property type constraint: property type constraints have no valid options values."},
	} {
		query := "CREATE CONSTRAINT FOR (n:X) REQUIRE " + test.requirement
		_, err := d.QueryParams(query, params)
		var command *CommandError
		if !errors.As(err, &command) || command.Code != invalid || command.Message != test.message {
			t.Errorf("%s:\n got %#v\nwant %s", query, err, test.message)
		}
	}
	for _, query := range []string{
		"CREATE CONSTRAINT FOR (n:X) REQUIRE n.a IS UNIQUE OPTIONS {indexProvider: 'RANGE-1.0', indexConfig: {}}",
		"CYPHER 25 CREATE CONSTRAINT FOR (n:X) REQUIRE n.b IS NOT NULL OPTIONS {}",
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
