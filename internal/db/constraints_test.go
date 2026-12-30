package db

import (
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestConstraintCreationDisplayName(t *testing.T) {
	tests := []struct {
		name       string
		constraint uniqueConstraint
		want       string
	}{
		{"node property existence", uniqueConstraint{Kind: "NODE_PROPERTY_EXISTENCE", Label: "Person", Property: "email"}, "Constraint( type='NODE PROPERTY EXISTENCE', schema=(:Person {email}), graphTypeDependence='INDEPENDENT' )"},
		{"relationship property existence", uniqueConstraint{Kind: "RELATIONSHIP_PROPERTY_EXISTENCE", EntityType: "RELATIONSHIP", Label: "OWNS", Property: "id"}, "Constraint( type='RELATIONSHIP PROPERTY EXISTENCE', schema=()-[:OWNS {id}]-(), graphTypeDependence='INDEPENDENT' )"},
		{"named uniqueness", uniqueConstraint{Kind: "NODE_UNIQUENESS", Name: "email_key"}, "email_key"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := constraintCreationDisplayName(test.constraint); got != test.want {
				t.Fatalf("constraintCreationDisplayName(%+v) = %q, want %q", test.constraint, got, test.want)
			}
		})
	}
	if got := constraintSchemaIdentifier("valid_é"); got != "valid_é" {
		t.Fatalf("unquoted schema identifier = %q", got)
	}
	if got := constraintSchemaIdentifier("has space`tick"); got != "`has space``tick`" {
		t.Fatalf("quoted schema identifier = %q", got)
	}
}

func TestSinglePropertyNodeAndRelationshipKeyConstraintGrammar(t *testing.T) {
	for _, test := range []struct {
		query string
		kind  string
		label string
	}{
		{`CREATE CONSTRAINT k FOR (n:N1) REQUIRE n.p IS KEY`, "NODE_KEY", "N1"},
		{`CREATE CONSTRAINT k FOR (n:N2) REQUIRE n.p IS NODE KEY`, "NODE_KEY", "N2"},
		{`CREATE CONSTRAINT k FOR (n:N3) REQUIRE (n.p) IS KEY`, "NODE_KEY", "N3"},
		{`CREATE CONSTRAINT k FOR (n:N4) REQUIRE (n.p) IS NODE KEY`, "NODE_KEY", "N4"},
		{`CREATE CONSTRAINT k FOR ()-[r:R1]-() REQUIRE r.p IS KEY`, "RELATIONSHIP_KEY", "R1"},
		{`CREATE CONSTRAINT k FOR ()-[r:R2]-() REQUIRE r.p IS REL KEY`, "RELATIONSHIP_KEY", "R2"},
		{`CREATE CONSTRAINT k FOR ()-[r:R3]-() REQUIRE (r.p) IS RELATIONSHIP KEY`, "RELATIONSHIP_KEY", "R3"},
		{`CREATE CONSTRAINT k FOR ()-[r:R4]-() REQUIRE (r.p) IS REL KEY`, "RELATIONSHIP_KEY", "R4"},
		{`CREATE CONSTRAINT FOR (n:UnnamedNode) REQUIRE n.p IS UNIQUE`, "PROPERTY_UNIQUENESS", "UnnamedNode"},
		{`CREATE CONSTRAINT IF NOT EXISTS FOR (n:UnnamedNodeIfNotExists) REQUIRE n.p IS UNIQUE`, "PROPERTY_UNIQUENESS", "UnnamedNodeIfNotExists"},
		{`CREATE CONSTRAINT FOR ()-[r:UnnamedRel]-() REQUIRE r.p IS RELATIONSHIP KEY`, "RELATIONSHIP_KEY", "UnnamedRel"},
	} {
		t.Run(test.label, func(t *testing.T) {
			constraint, handled, err := constraintStatement(test.query)
			if err != nil || !handled {
				t.Fatalf("constraintStatement() = %#v, handled=%t, err=%v", constraint, handled, err)
			}
			properties := constraintProperties(constraint)
			if constraint.Kind != test.kind || constraint.Label != test.label || !reflect.DeepEqual(properties, []string{"p"}) {
				t.Fatalf("parsed key constraint = %+v", constraint)
			}
		})
	}
}

func TestUnnamedConstraintGeneratedNameEnforcedAndPersisted(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT FOR (n:UnnamedConstraint) REQUIRE n.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("SHOW CONSTRAINTS = %+v, err=%v", shown, err)
	}
	name, ok := shown.Rows[0][1].(string)
	if !ok || !strings.HasPrefix(name, "constraint_") {
		t.Fatalf("generated constraint name = %#v", shown.Rows[0][1])
	}
	if _, err := d.Query(`CREATE CONSTRAINT IF NOT EXISTS FOR (n:UnnamedConstraint) REQUIRE n.email IS UNIQUE`); err != nil {
		t.Fatalf("IF NOT EXISTS for unnamed equivalent constraint: %v", err)
	}
	if shown, err = d.Query(`SHOW CONSTRAINTS`); err != nil || shown.RowCount() != 1 || shown.Rows[0][1] != name {
		t.Fatalf("unnamed IF NOT EXISTS changed catalog: result=%+v err=%v", shown, err)
	}
	if _, err := d.Query(`CREATE (:UnnamedConstraint {email: "same@example.com"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:UnnamedConstraint {email: "same@example.com"})`); err == nil {
		t.Fatal("generated unnamed constraint must enforce uniqueness")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][1] != name {
		t.Fatalf("generated name did not persist: result=%+v err=%v", shown, err)
	}
	if _, err := d.Query(`CREATE (:UnnamedConstraint {email: "same@example.com"})`); err == nil {
		t.Fatal("persisted unnamed constraint must enforce uniqueness")
	}
}

func TestSchemaIfNotExistsEmitsNeo4jAlreadyExistsNotification(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	cases := []struct {
		create, noop, title, description, statusDescription string
	}{
		{
			create:            `CREATE RANGE INDEX notice_idx FOR (n:Notice) ON (n.value)`,
			noop:              `CREATE RANGE INDEX notice_idx IF NOT EXISTS FOR (n:Notice) ON (n.value)`,
			title:             "`CREATE RANGE INDEX notice_idx IF NOT EXISTS FOR (e:Notice) ON (e.value)` has no effect.",
			description:       "`RANGE INDEX notice_idx FOR (e:Notice) ON (e.value)` already exists.",
			statusDescription: "note: successful completion - index or constraint already exists. The command 'CREATE RANGE INDEX notice_idx IF NOT EXISTS FOR (e:Notice) ON (e.value)' has no effect. The index or constraint specified by 'RANGE INDEX notice_idx FOR (e:Notice) ON (e.value)' already exists.",
		},
		{
			create:            `CREATE CONSTRAINT notice_unique FOR (n:Notice) REQUIRE n.id IS UNIQUE`,
			noop:              `CREATE CONSTRAINT notice_unique IF NOT EXISTS FOR (n:Notice) REQUIRE n.id IS UNIQUE`,
			title:             "`CREATE CONSTRAINT notice_unique IF NOT EXISTS FOR (e:Notice) REQUIRE (e.id) IS UNIQUE` has no effect.",
			description:       "`CONSTRAINT notice_unique FOR (e:Notice) REQUIRE (e.id) IS UNIQUE` already exists.",
			statusDescription: "note: successful completion - index or constraint already exists. The command 'CREATE CONSTRAINT notice_unique IF NOT EXISTS FOR (e:Notice) REQUIRE (e.id) IS UNIQUE' has no effect. The index or constraint specified by 'CONSTRAINT notice_unique FOR (e:Notice) REQUIRE (e.id) IS UNIQUE' already exists.",
		},
		{
			create:      `CREATE CONSTRAINT notice_relationship_key FOR ()-[r:NOTICE]-() REQUIRE r.id IS RELATIONSHIP KEY`,
			noop:        `CREATE CONSTRAINT notice_relationship_key IF NOT EXISTS FOR ()-[r:NOTICE]-() REQUIRE r.id IS RELATIONSHIP KEY`,
			title:       "`CREATE CONSTRAINT notice_relationship_key IF NOT EXISTS FOR ()-[e:NOTICE]-() REQUIRE (e.id) IS KEY` has no effect.",
			description: "`CONSTRAINT notice_relationship_key FOR ()-[e:NOTICE]-() REQUIRE (e.id) IS KEY` already exists.",
		},
		{
			create:      `CREATE CONSTRAINT notice_value_type FOR (n:Notice) REQUIRE n.value IS :: STRING`,
			noop:        `CREATE CONSTRAINT notice_value_type IF NOT EXISTS FOR (n:Notice) REQUIRE n.value IS :: STRING`,
			title:       "`CREATE CONSTRAINT notice_value_type IF NOT EXISTS FOR (e:Notice) REQUIRE (e.value) IS :: STRING` has no effect.",
			description: "`CONSTRAINT notice_value_type FOR (e:Notice) REQUIRE (e.value) IS :: STRING` already exists.",
		},
		{
			create:      `CREATE POINT INDEX notice_point FOR (n:Notice) ON (n.location)`,
			noop:        `CREATE POINT INDEX notice_point IF NOT EXISTS FOR (n:Notice) ON (n.location)`,
			title:       "`CREATE POINT INDEX notice_point IF NOT EXISTS FOR (e:Notice) ON (e.location)` has no effect.",
			description: "`POINT INDEX notice_point FOR (e:Notice) ON (e.location)` already exists.",
		},
		{
			create:      `CREATE TEXT INDEX notice_text FOR (n:Notice) ON (n.text)`,
			noop:        `CREATE TEXT INDEX notice_text IF NOT EXISTS FOR (n:Notice) ON (n.text)`,
			title:       "`CREATE TEXT INDEX notice_text IF NOT EXISTS FOR (e:Notice) ON (e.text)` has no effect.",
			description: "`TEXT INDEX notice_text FOR (e:Notice) ON (e.text)` already exists.",
		},
		{
			create:      `CREATE FULLTEXT INDEX notice_fulltext FOR (n:Notice) ON EACH [n.title, n.body]`,
			noop:        `CREATE FULLTEXT INDEX notice_fulltext IF NOT EXISTS FOR (n:Notice) ON EACH [n.title, n.body]`,
			title:       "`CREATE FULLTEXT INDEX notice_fulltext IF NOT EXISTS FOR (e:Notice) ON EACH [e.title, e.body]` has no effect.",
			description: "`FULLTEXT INDEX notice_fulltext FOR (e:Notice) ON EACH [e.title, e.body]` already exists.",
		},
		{
			create:      `CREATE VECTOR INDEX notice_vector FOR (n:Notice) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
			noop:        `CREATE VECTOR INDEX notice_vector IF NOT EXISTS FOR (n:Notice) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
			title:       "`CREATE VECTOR INDEX notice_vector IF NOT EXISTS FOR (e:Notice) ON (e.embedding) OPTIONS {indexConfig: {`vector.dimensions`: $autoint_1}}` has no effect.",
			description: "`VECTOR INDEX notice_vector FOR (e:Notice) ON (e.embedding)` already exists.",
		},
		{
			noop:        `CREATE LOOKUP INDEX gql_lookup_node IF NOT EXISTS FOR (n) ON EACH labels(n)`,
			title:       "`CREATE LOOKUP INDEX gql_lookup_node IF NOT EXISTS FOR (n) ON EACH labels(n)` has no effect.",
			description: "`LOOKUP INDEX gql_lookup_node FOR (e) ON EACH labels(e)` already exists.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.create, func(t *testing.T) {
			if tc.create != "" {
				if _, err := d.Query(tc.create); err != nil {
					t.Fatalf("create schema object: %v", err)
				}
			}
			result, err := d.Query(tc.noop)
			if err != nil {
				t.Fatalf("IF NOT EXISTS no-op: %v", err)
			}
			if len(result.Statuses) != 1 {
				t.Fatalf("statuses = %#v, want exactly one informational schema notification", result.Statuses)
			}
			status, ok := result.Statuses[0].(map[string]any)
			if !ok {
				t.Fatalf("status = %#v, want status map", result.Statuses[0])
			}
			for key, want := range map[string]any{
				"gql_status":  "00NA0",
				"neo4j_code":  "Neo.ClientNotification.Schema.IndexOrConstraintAlreadyExists",
				"title":       tc.title,
				"description": tc.description,
			} {
				if got := status[key]; got != want {
					t.Errorf("status[%q] = %#v, want %#v", key, got, want)
				}
			}
			if tc.statusDescription != "" && status["status_description"] != tc.statusDescription {
				t.Errorf("status_description = %#v, want %#v", status["status_description"], tc.statusDescription)
			}
			diagnostic, ok := status["diagnostic_record"].(map[string]any)
			if !ok {
				t.Fatalf("diagnostic_record = %#v", status["diagnostic_record"])
			}
			for key, want := range map[string]any{
				"CURRENT_SCHEMA":  "/",
				"OPERATION":       "",
				"OPERATION_CODE":  "0",
				"_classification": "SCHEMA",
				"_severity":       "INFORMATION",
			} {
				if got := diagnostic[key]; got != want {
					t.Errorf("diagnostic_record[%q] = %#v, want %#v", key, got, want)
				}
			}
		})
	}
	for name, statement := range map[string]string{
		"property index": schemaPropertyIndexCreateStatement(propertyIndex{Name: "invalid", EntityType: "UNKNOWN", Properties: []string{"p"}}),
		"fulltext index": schemaFulltextIndexCreateStatement(graph.FulltextIndex{Name: "invalid", EntityType: "UNKNOWN", Labels: []string{"N"}, Properties: []string{"p"}}),
		"vector index":   schemaVectorIndexCreateStatement(graph.VectorIndex{Name: "invalid", EntityType: "NODE", Property: "p"}),
		"constraint":     schemaConstraintCreateStatement(uniqueConstraint{Name: "invalid", EntityType: "NODE", Label: "N"}),
	} {
		if statement != "" {
			t.Errorf("invalid %s unexpectedly rendered as %q", name, statement)
		}
	}
	relationshipLookup := schemaPropertyIndexCreateStatement(propertyIndex{Name: "rel_lookup", Type: "LOOKUP", EntityType: "RELATIONSHIP"})
	if !strings.Contains(relationshipLookup, "ON EACH type(e)") {
		t.Errorf("relationship lookup notification statement = %q", relationshipLookup)
	}
	for _, tc := range []struct {
		create, conflict, existing string
	}{
		{
			create:   `CREATE RANGE INDEX named_conflict FOR (n:Original) ON (n.value)`,
			conflict: `CREATE RANGE INDEX named_conflict IF NOT EXISTS FOR (n:Different) ON (n.other)`,
			existing: "RANGE INDEX named_conflict FOR (e:Original) ON (e.value)",
		},
		{
			create:   `CREATE CONSTRAINT named_conflict_unique FOR (n:Original) REQUIRE n.value IS UNIQUE`,
			conflict: `CREATE CONSTRAINT named_conflict_unique IF NOT EXISTS FOR (n:Different) REQUIRE n.other IS UNIQUE`,
			existing: "CONSTRAINT named_conflict_unique FOR (e:Original) REQUIRE (e.value) IS UNIQUE",
		},
	} {
		if _, err := d.Query(tc.create); err != nil {
			t.Fatalf("create object for name conflict %q: %v", tc.create, err)
		}
		result, err := d.Query(tc.conflict)
		if err != nil || len(result.Statuses) != 1 {
			t.Fatalf("same-name IF NOT EXISTS conflict = %#v, err=%v", result, err)
		}
		status, ok := result.Statuses[0].(map[string]any)
		if !ok || status["gql_status"] != "00NA0" || !strings.Contains(status["title"].(string), "Different") || !strings.Contains(status["description"].(string), tc.existing) {
			t.Errorf("same-name notification = %#v, want command and existing definition", result.Statuses[0])
		}
	}
}

func TestUnnamedConstraintsUseNeo4jGeneratedSchemaNames(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	queries := []string{
		`CREATE CONSTRAINT FOR (n:NodeUnique) REQUIRE n.email IS UNIQUE`,
		`CREATE CONSTRAINT FOR (n:NodeKey) REQUIRE (n.first, n.last) IS KEY`,
		`CREATE CONSTRAINT FOR (n:NodeExistence) REQUIRE n.value IS NOT NULL`,
		`CREATE CONSTRAINT FOR ()-[r:RelExistence]-() REQUIRE r.value IS NOT NULL`,
		`CREATE CONSTRAINT FOR ()-[r:RelType]-() REQUIRE r.value IS :: STRING`,
		`CREATE CONSTRAINT FOR ()-[r:RelUnique]-() REQUIRE r.email IS UNIQUE`,
		`CREATE CONSTRAINT FOR ()-[r:RelKey]-() REQUIRE r.id IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT FOR (n:TypedNode) REQUIRE n.value IS :: INTEGER`,
	}
	for _, query := range queries {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"constraint_f653c281": true, // node uniqueness
		"constraint_7e434c5b": true, // composite node key
		"constraint_4a520819": true, // relationship uniqueness
		"constraint_90e92e3b": true, // relationship key
		"constraint_c9e895d9": true, // property type
		"constraint_cf042c87": true, // node property existence
		"constraint_bc146963": true, // relationship property existence
		"constraint_54479273": true, // relationship property type
	}
	for _, row := range shown.Rows {
		name := row[1].(string)
		if want[name] {
			delete(want, name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("SHOW CONSTRAINTS omitted Neo4j-generated names: %v", want)
	}
}

func TestGeneratedConstraintNameDispatchAndFallback(t *testing.T) {
	cases := []struct {
		name       string
		constraint uniqueConstraint
		row        graphTypeConstraintRow
	}{
		{"node unique", uniqueConstraint{Label: "L", Property: "p", Kind: "NODE_UNIQUENESS"}, graphTypeConstraintRow{kind: "NODE_PROPERTY_UNIQUENESS", entityType: "NODE", element: "L", properties: []string{"p"}}},
		{"node key", uniqueConstraint{Label: "L", Properties: []string{"a", "b"}, Kind: "NODE_KEY"}, graphTypeConstraintRow{kind: "NODE_KEY", entityType: "NODE", element: "L", properties: []string{"a", "b"}}},
		{"node exists", uniqueConstraint{Label: "L", Property: "p", Kind: "NODE_PROPERTY_EXISTENCE"}, graphTypeConstraintRow{kind: "NODE_PROPERTY_EXISTENCE", entityType: "NODE", element: "L", properties: []string{"p"}}},
		{"node type", uniqueConstraint{Label: "L", Property: "p", Kind: "NODE_PROPERTY_TYPE", ValueType: "INTEGER"}, graphTypeConstraintRow{kind: "NODE_PROPERTY_TYPE", entityType: "NODE", element: "L", properties: []string{"p"}, propertyType: "INTEGER"}},
		{"relationship unique", uniqueConstraint{Label: "R", Property: "p", Kind: "RELATIONSHIP_UNIQUENESS", EntityType: "RELATIONSHIP"}, graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_UNIQUENESS", entityType: "RELATIONSHIP", element: "R", properties: []string{"p"}}},
		{"relationship key", uniqueConstraint{Label: "R", Property: "p", Kind: "RELATIONSHIP_KEY", EntityType: "RELATIONSHIP"}, graphTypeConstraintRow{kind: "RELATIONSHIP_KEY", entityType: "RELATIONSHIP", element: "R", properties: []string{"p"}}},
		{"relationship exists", uniqueConstraint{Label: "R", Property: "p", Kind: "RELATIONSHIP_PROPERTY_EXISTENCE", EntityType: "RELATIONSHIP"}, graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_EXISTENCE", entityType: "RELATIONSHIP", element: "R", properties: []string{"p"}}},
		{"relationship type", uniqueConstraint{Label: "R", Property: "p", Kind: "RELATIONSHIP_PROPERTY_TYPE", EntityType: "RELATIONSHIP", ValueType: "STRING"}, graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_TYPE", entityType: "RELATIONSHIP", element: "R", properties: []string{"p"}, propertyType: "STRING"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, ok := neo4jGraphTypeConstraintName(tc.row)
			if !ok || generatedConstraintName(tc.constraint) != want {
				t.Fatalf("generatedConstraintName() = %q; wanted %q (supported=%v)", generatedConstraintName(tc.constraint), want, ok)
			}
		})
	}
	for _, c := range []uniqueConstraint{
		{Kind: "unknown", Label: "L", Property: "p"},
		{Kind: "NODE_KEY"}, // recognized action, but incomplete schema metadata
	} {
		got := generatedConstraintName(c)
		if !strings.HasPrefix(got, "constraint_") {
			t.Fatalf("generatedConstraintName(%#v) fallback = %q", c, got)
		}
	}
}

func TestUnnamedIndexesGenerateNamesAndPersistAcrossKinds(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	statements := []string{
		`CREATE RANGE INDEX FOR (n:UnnamedComposite) ON (n.tenant, n.id)`,
		`CREATE INDEX FOR ()-[r:UnnamedRelationship]-() ON (r.tenant, r.id)`,
		`CREATE POINT INDEX FOR (n:UnnamedPoint) ON (n.position)`,
		`CREATE TEXT INDEX IF NOT EXISTS FOR (n:UnnamedText) ON (n.text)`,
		`CREATE FULLTEXT INDEX FOR (n:UnnamedFulltext) ON EACH [n.text]`,
		`CREATE VECTOR INDEX FOR (n:UnnamedVector) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
	}
	for _, statement := range statements {
		if _, err := d.Query(statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		}
	}
	indexes, err := d.Query(`SHOW INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	created := make(map[string]string)
	for _, row := range indexes.Rows {
		if len(row) < 5 {
			continue
		}
		name, _ := row[1].(string)
		indexType, _ := row[4].(string)
		if strings.HasPrefix(name, "index_") {
			created[name] = indexType
		}
	}
	if len(created) != len(statements) {
		t.Fatalf("generated index catalog names/types = %#v; want %d generated indexes", created, len(statements))
	}
	if _, err := d.Query(statements[0]); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("repeated unnamed index without IF NOT EXISTS error = %v", err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX IF NOT EXISTS FOR (n:UnnamedComposite) ON (n.tenant, n.id)`); err != nil {
		t.Fatalf("IF NOT EXISTS on unnamed composite index: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	indexes, err = d.Query(`SHOW INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	reopened := make(map[string]string)
	for _, row := range indexes.Rows {
		if len(row) >= 5 {
			if name, ok := row[1].(string); ok && strings.HasPrefix(name, "index_") {
				reopened[name], _ = row[4].(string)
			}
		}
	}
	if !reflect.DeepEqual(reopened, created) {
		t.Fatalf("generated indexes changed after reopen: before=%#v after=%#v", created, reopened)
	}
}

func TestUnnamedIndexNamesUseNeo4jSchemaFingerprints(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	cases := []struct {
		statement string
		name      string
	}{
		{`CREATE RANGE INDEX FOR (n:AutoRange) ON (n.value)`, "index_2e63fdef"},
		{`CREATE POINT INDEX FOR (n:AutoPoint) ON (n.point)`, "index_30a14f5"},
		{`CREATE TEXT INDEX FOR (n:AutoText) ON (n.value)`, "index_f64cde56"},
		{`CREATE FULLTEXT INDEX FOR (n:AutoFT|OtherFT) ON EACH [n.body]`, "index_7739e9c4"},
		{`CREATE VECTOR INDEX FOR (n:AutoVector) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, "index_7a534258"},
	}
	for _, tc := range cases {
		if _, err := d.Query(tc.statement); err != nil {
			t.Errorf("%s: %v", tc.statement, err)
			continue
		}
		indexes, err := d.Query(`SHOW INDEXES`)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range indexes.Rows {
			if len(row) > 1 && row[1] == tc.name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s generated no Neo4j-compatible name %q (local=%q)", tc.statement, tc.name, generatedSchemaIndexName(tc.statement))
		}
	}

	for _, tc := range []struct {
		statement string
		want      string
	}{
		{`CREATE RANGE INDEX FOR (n:Fallback) ON (n.value) OPTIONS $unsupported`, "index_"},
	} {
		if got := generatedSchemaIndexName(tc.statement); !strings.HasPrefix(got, tc.want) {
			t.Errorf("generatedSchemaIndexName(%q) = %q, want prefix %q", tc.statement, got, tc.want)
		}
	}
}

func TestNeo4jSchemaIndexNameEntityAndLookupCases(t *testing.T) {
	for _, tc := range []struct {
		entity string
		want   string
	}{
		{"NODE", "index_460996c0"},
		{"RELATIONSHIP", "index_1b9dcc97"},
	} {
		got, ok := neo4jSchemaIndexName(tc.entity, "LOOKUP", nil, nil)
		if !ok || got != tc.want {
			t.Errorf("neo4jSchemaIndexName(%q, LOOKUP) = %q, %v; want %q", tc.entity, got, ok, tc.want)
		}
	}
	if _, ok := neo4jSchemaIndexName("GRAPH", "RANGE", []string{"L"}, []string{"p"}); ok {
		t.Fatal("unknown entity type was accepted")
	}
	if _, ok := neo4jSchemaIndexName("NODE", "UNKNOWN", []string{"L"}, []string{"p"}); ok {
		t.Fatal("unknown index type was accepted")
	}
}

func TestUnnamedRelationshipIndexFingerprints(t *testing.T) {
	for _, tc := range []struct {
		statement string
		want      string
	}{
		{`CREATE RANGE INDEX FOR ()-[r:GqlGoalRelRange]-() ON (r.tenant, r.id)`, "index_83b079e9"},
		{`CREATE POINT INDEX FOR ()-[r:GqlGoalRelPoint]-() ON (r.point)`, "index_a38b6779"},
		{`CREATE TEXT INDEX FOR ()-[r:GqlGoalRelText]-() ON (r.value)`, "index_a28565c"},
		{`CREATE FULLTEXT INDEX FOR ()-[r:GqlGoalRelFulltext]-() ON EACH [r.body]`, "index_d7bc5a10"},
		{`CREATE VECTOR INDEX FOR ()-[r:GqlGoalRelVector]-() ON (r.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, "index_a71c723e"},
	} {
		d, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Query(tc.statement); err != nil {
			t.Errorf("%s: %v", tc.statement, err)
			_ = d.Close()
			continue
		}
		indexes, err := d.Query(`SHOW INDEXES YIELD name RETURN name`)
		if err != nil {
			t.Errorf("SHOW INDEXES after %s: %v", tc.statement, err)
			_ = d.Close()
			continue
		}
		found := false
		for _, row := range indexes.Rows {
			if len(row) > 0 && row[0] == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s generated no index named %q; local fingerprint=%q", tc.statement, tc.want, generatedSchemaIndexName(tc.statement))
		}
		_ = d.Close()
	}
}

func TestUnnamedIndexFingerprintParserFallsBackOnInvalidOptions(t *testing.T) {
	if _, ok := neo4jGeneratedSchemaIndexName(`CREATE RANGE INDEX named FOR (n:Named) ON (n.value)`); ok {
		t.Fatal("named schema index unexpectedly received a generated name")
	}
	for _, statement := range []string{
		`CREATE FULLTEXT INDEX FOR (n:Repeated|Repeated) ON EACH [n.body]`,
		`CREATE POINT INDEX FOR (n:BadPoint) ON (n.point) OPTIONS $config`,
	} {
		if _, ok := neo4jGeneratedSchemaIndexName(statement); ok {
			t.Errorf("invalid schema options unexpectedly received a Neo4j fingerprint: %s", statement)
		}
		if name := generatedSchemaIndexName(statement); !strings.HasPrefix(name, "index_") {
			t.Errorf("fallback name for %s = %q", statement, name)
		}
	}
}

func TestConstraintRequireAliasesMustMatchForBindings(t *testing.T) {
	for _, query := range []string{
		`CREATE CONSTRAINT k FOR (n:Person) REQUIRE x.id IS KEY`,
		`CREATE CONSTRAINT k FOR (n:Person) REQUIRE (n.id, x.tenant) IS NODE KEY`,
		`CREATE CONSTRAINT k FOR ()-[r:KNOWS]-() REQUIRE x.id IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT k FOR ()-[r:KNOWS]-() REQUIRE (r.id, x.tenant) IS REL KEY`,
	} {
		if _, handled, err := constraintStatement(query); !handled || err == nil || !strings.Contains(err.Error(), "does not match FOR variable") {
			t.Errorf("constraintStatement(%q) = handled %t, err %v", query, handled, err)
		}
	}
	for _, query := range []string{
		"CREATE CONSTRAINT k FOR (`node alias`:Person) REQUIRE `node alias`.id IS NODE KEY",
		"CREATE CONSTRAINT k FOR ()-[`rel alias`:KNOWS]-() REQUIRE `rel alias`.id IS REL KEY",
	} {
		if _, handled, err := constraintStatement(query); err != nil || !handled {
			t.Errorf("matching quoted alias in %q was rejected: handled %t, err %v", query, handled, err)
		}
	}
}

func TestUniqueConstraintEnforcedAndPersisted(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err == nil {
		t.Fatal("duplicate constraint should fail without IF NOT EXISTS")
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email IF NOT EXISTS FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 || shown.Columns[1] != "name" {
		t.Fatalf("SHOW CONSTRAINTS mismatch: result=%+v err=%v", shown, err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("duplicate should fail with constraint error, got %v", err)
	}
	if got := d.Stats().Nodes; got != 1 {
		t.Fatalf("failed write must be atomic, got %d nodes", got)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil {
		t.Fatal("constraint should survive restart")
	}
	if _, err := d.Query(`DROP CONSTRAINT person_email`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP CONSTRAINT person_email IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatalf("drop should remove enforcement: %v", err)
	}
}

func TestShowConstraintsSupportsNeo4jTypeFiltersAndWhereWithoutYield(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET { (:FilterTyped => :FilterImplied), (:FilterSource)-[:FILTER_EDGE =>]->(:FilterTarget) }`,
		`CREATE CONSTRAINT node_unique FOR (n:FilterNodeUnique) REQUIRE n.value IS UNIQUE`,
		`CREATE CONSTRAINT rel_unique FOR ()-[r:FILTER_REL_UNIQUE]-() REQUIRE r.value IS UNIQUE`,
		`CREATE CONSTRAINT node_key FOR (n:FilterNodeKey) REQUIRE n.value IS KEY`,
		`CREATE CONSTRAINT rel_key FOR ()-[r:FILTER_REL_KEY]-() REQUIRE r.value IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT node_exists FOR (n:FilterNodeExists) REQUIRE n.value IS NOT NULL`,
		`CREATE CONSTRAINT rel_exists FOR ()-[r:FILTER_REL_EXISTS]-() REQUIRE r.value IS NOT NULL`,
		`CREATE CONSTRAINT node_type FOR (n:FilterNodeType) REQUIRE n.value IS :: STRING`,
		`CREATE CONSTRAINT rel_type FOR ()-[r:FILTER_REL_TYPE]-() REQUIRE r.value IS :: STRING`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("setup %q: %v", query, err)
		}
	}
	queries := []struct {
		query string
		want  []string
	}{
		{`SHOW NODE PROPERTY UNIQUENESS CONSTRAINTS YIELD name RETURN name`, []string{"node_unique"}},
		{`SHOW REL PROPERTY UNIQUENESS CONSTRAINTS YIELD name RETURN name`, []string{"rel_unique"}},
		{`SHOW PROPERTY UNIQUENESS CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"node_unique", "rel_unique"}},
		{`SHOW NODE PROPERTY EXISTENCE CONSTRAINTS YIELD name RETURN name`, []string{"node_exists"}},
		{`SHOW RELATIONSHIP PROPERTY EXISTENCE CONSTRAINTS YIELD name RETURN name`, []string{"rel_exists"}},
		{`SHOW RELATIONSHIP EXISTENCE CONSTRAINTS YIELD name WHERE name = 'rel_exists' RETURN name`, []string{"rel_exists"}},
		{`SHOW REL EXISTENCE CONSTRAINTS YIELD name WHERE name = 'rel_exists' RETURN name`, []string{"rel_exists"}},
		{`SHOW NODE EXISTENCE CONSTRAINTS YIELD name WHERE name = 'node_exists' RETURN name`, []string{"node_exists"}},
		{`SHOW PROPERTY EXISTENCE CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"node_exists", "rel_exists"}},
		{`SHOW NODE PROPERTY TYPE CONSTRAINTS YIELD name RETURN name`, []string{"node_type"}},
		{`SHOW RELATIONSHIP PROPERTY TYPE CONSTRAINTS YIELD name RETURN name`, []string{"rel_type"}},
		{`SHOW PROPERTY TYPE CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"node_type", "rel_type"}},
		{`SHOW NODE KEY CONSTRAINTS YIELD name RETURN name`, []string{"node_key"}},
		{`SHOW RELATIONSHIP KEY CONSTRAINTS YIELD name RETURN name`, []string{"rel_key"}},
		{`SHOW KEY CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"node_key", "rel_key"}},
		{`SHOW NODE EXISTENCE CONSTRAINTS YIELD type RETURN type`, []string{"NODE_LABEL_EXISTENCE", "NODE_PROPERTY_EXISTENCE"}},
		{`SHOW EXISTENCE CONSTRAINTS YIELD type WHERE type = 'NODE_LABEL_EXISTENCE' RETURN type`, []string{"NODE_LABEL_EXISTENCE"}},
		{`SHOW ALL CONSTRAINTS YIELD name WHERE name = 'node_unique' RETURN name`, []string{"node_unique"}},
	}
	for _, test := range queries {
		result, err := d.Query(test.query)
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		got := make([]string, len(result.Rows))
		for index, row := range result.Rows {
			got[index], _ = row[0].(string)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s rows = %v, want %v", test.query, got, test.want)
		}
	}
	if result, err := d.Query(`SHOW BOGUS CONSTRAINTS`); err == nil {
		t.Fatalf("SHOW CONSTRAINTS accepted an unsupported type filter: %#v", result)
	}
}

func TestParameterizedDropConstraint(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT parameterized_drop FOR (n:Item) REQUIRE n.id IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueryParams(`DROP CONSTRAINT $constraint`, map[string]any{"constraint": "parameterized_drop"}); err != nil {
		t.Fatalf("DROP CONSTRAINT parameter: %v", err)
	}
	if shown, err := d.Query(`SHOW CONSTRAINTS`); err != nil || shown.RowCount() != 0 {
		t.Fatalf("parameterized drop left a constraint: %#v err=%v", shown, err)
	}
	if _, err := d.QueryParams(`DROP CONSTRAINT $constraint IF EXISTS`, map[string]any{"constraint": "missing"}); err != nil {
		t.Fatalf("parameterized DROP CONSTRAINT IF EXISTS: %v", err)
	}
	if _, err := d.Query(`DROP CONSTRAINT $missing`); err == nil || !strings.Contains(err.Error(), "Expected parameter(s): missing") {
		t.Fatalf("missing constraint-name parameter error = %v", err)
	}
	if _, err := d.QueryParams(`DROP CONSTRAINT $constraint`, map[string]any{"constraint": 17}); err == nil || !strings.Contains(err.Error(), "non-empty string") {
		t.Fatalf("invalid constraint-name parameter error = %v", err)
	}
}

func TestParameterizedCreateConstraint(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	params := cypher.Params{"constraint": "person email / unique"}
	if _, err := d.QueryParams(`CREATE CONSTRAINT $constraint FOR (p:Person) REQUIRE p.email IS UNIQUE`, params); err != nil {
		t.Fatalf("CREATE CONSTRAINT parameter: %v", err)
	}
	if _, err := d.QueryParams(`CREATE CONSTRAINT $constraint IF NOT EXISTS FOR (p:Person) REQUIRE p.email IS UNIQUE`, params); err != nil {
		t.Fatalf("parameterized CREATE CONSTRAINT IF NOT EXISTS: %v", err)
	}
	if _, err := d.QueryParams(`CREATE CONSTRAINT $constraint IF NOT EXISTS FOR (p:Person) REQUIRE p.email IS UNIQUE`, cypher.Params{"constraint": "alternate email name"}); err != nil {
		t.Fatalf("equivalent parameterized CREATE CONSTRAINT IF NOT EXISTS: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS YIELD name RETURN name`)
	if err != nil || !reflect.DeepEqual(shown.Rows, [][]any{{"person email / unique"}}) {
		t.Fatalf("parameterized constraint name = %#v, err=%v", shown.Rows, err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("parameterized constraint did not enforce uniqueness: %v", err)
	}
	for _, params := range []cypher.Params{nil, {"constraint": 17}, {"constraint": "  "}} {
		if _, err := d.QueryParams(`CREATE CONSTRAINT $constraint FOR (n:Other) REQUIRE n.id IS UNIQUE`, params); err == nil {
			t.Fatalf("invalid constraint name parameter accepted: %#v", params)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	shown, err = d.Query(`SHOW CONSTRAINTS YIELD name RETURN name`)
	if err != nil || !reflect.DeepEqual(shown.Rows, [][]any{{"person email / unique"}}) {
		t.Fatalf("reopened parameterized constraint name = %#v, err=%v", shown.Rows, err)
	}
}

func TestConstraintOptionsAcceptParameterPersistAndShow(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	options := cypher.Params{"indexOptions": map[string]any{"indexProvider": "range-1.0"}}
	query := `CREATE CONSTRAINT person_email_unique FOR (p:Person) REQUIRE p.email IS UNIQUE OPTIONS $indexOptions`
	if _, err := d.QueryParams(query, options); err != nil {
		t.Fatalf("create uniqueness constraint with OPTIONS parameter: %v", err)
	}
	if _, err := d.QueryParams(`CREATE CONSTRAINT route_key FOR ()-[r:ROUTE]-() REQUIRE r.id IS RELATIONSHIP KEY OPTIONS $indexOptions`, options); err != nil {
		t.Fatalf("create relationship key constraint with OPTIONS parameter: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS YIELD name, options RETURN name, options ORDER BY name`)
	if err != nil || shown.RowCount() != 2 || shown.Rows[0][0] != "person_email_unique" || shown.Rows[1][0] != "route_key" {
		t.Fatalf("constraint options SHOW = %#v, err=%v", shown, err)
	}
	for _, row := range shown.Rows {
		gotOptions, _ := row[1].(map[string]any)
		if gotOptions["indexProvider"] != "range-1.0" {
			t.Fatalf("constraint %v options = %#v", row[0], gotOptions)
		}
		if config, ok := gotOptions["indexConfig"].(map[string]any); !ok || len(config) != 0 {
			t.Fatalf("constraint %v effective indexConfig = %#v", row[0], gotOptions["indexConfig"])
		}
	}
	backingIndexes, err := d.Query(`SHOW RANGE INDEXES YIELD name, indexProvider, owningConstraint, options RETURN name, indexProvider, owningConstraint, options ORDER BY name`)
	if err != nil || backingIndexes.RowCount() != 2 {
		t.Fatalf("constraint backing indexes = %#v, err=%v", backingIndexes, err)
	}
	for _, row := range backingIndexes.Rows {
		if row[0] != row[2] || row[1] != "range-1.0" {
			t.Errorf("backing index row does not reference its owning constraint: %#v", row)
		}
	}
	if _, err := d.QueryParams(`CREATE CONSTRAINT rejected_existence_options FOR (n:Item) REQUIRE n.code IS NOT NULL OPTIONS $indexOptions`, options); err == nil {
		t.Fatal("key/index provider OPTIONS were accepted for an existence constraint")
	}
	if _, err := d.QueryParams(`CREATE CONSTRAINT rejected_provider FOR (n:Item) REQUIRE n.code IS UNIQUE OPTIONS $indexOptions`, cypher.Params{"indexOptions": map[string]any{"indexProvider": "text-2.0"}}); err == nil {
		t.Fatal("unsupported constraint index provider was accepted")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW CONSTRAINTS YIELD name, options RETURN name, options ORDER BY name`)
	if err != nil || shown.RowCount() != 2 {
		t.Fatalf("reopened constraint options = %#v, err=%v", shown, err)
	}
	for _, row := range shown.Rows {
		gotOptions, _ := row[1].(map[string]any)
		if gotOptions["indexProvider"] != "range-1.0" {
			t.Fatalf("reopened constraint %v options = %#v", row[0], gotOptions)
		}
	}
}

func TestConstraintIfNotExistsUsesSchemaIdentityAcrossNames(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT alternate_person_email IF NOT EXISTS FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatalf("equivalent constraint with IF NOT EXISTS should be a no-op: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT alternate_person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err == nil || !strings.Contains(err.Error(), "equivalent constraint") {
		t.Fatalf("equivalent constraint without IF NOT EXISTS should fail clearly, got %v", err)
	}
	// A different constraint kind on the same property is not an equivalent
	// declaration: uniqueness and existence can coexist.
	if _, err := d.Query(`CREATE CONSTRAINT person_email_required FOR (p:Person) REQUIRE p.email IS NOT NULL`); err != nil {
		t.Fatalf("distinct constraint kind on the same schema should remain creatable: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT employee_email FOR (p:Employee) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatalf("same kind on a different label should remain creatable: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 3 {
		t.Fatalf("SHOW CONSTRAINTS should contain only the original plus distinct constraints: rows=%v err=%v", shown.Rows, err)
	}
}

func TestUniqueConstraintRejectsDuplicateWorkingTransaction(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	txn := d.BeginWorking()
	q, err := cypher.Parse(`CREATE (:Person {email: "x"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(txn.Work, q, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(txn.Work, q, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.CommitWorking(txn); err == nil {
		t.Fatal("duplicate transaction should fail at commit")
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed transaction must not publish writes, got %d nodes", got)
	}
}

func TestCompositeAndRelationshipUniquenessConstraints(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_pair FOR (p:Person) REQUIRE (p.first, p.last) IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT knows_pair FOR ()-[r:KNOWS]-() REQUIRE (r.source, r.target) IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", last: "Lovelace"}), (:Person {first: "Ada"})`); err != nil {
		t.Fatalf("missing composite uniqueness values should be allowed: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", last: "Lovelace"})`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("duplicate composite uniqueness should fail, got %v", err)
	}
	if _, err := d.Query(`CREATE (a:Person {first: "Grace", last: "Hopper"})-[:KNOWS {source: "a", target: "b"}]->(b:Person {first: "Alan", last: "Turing"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`MATCH (a:Person {first: "Grace"}), (b:Person {first: "Alan"}) CREATE (a)-[:KNOWS {source: "a", target: "b"}]->(b)`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("duplicate relationship uniqueness should fail, got %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 2 {
		t.Fatalf("SHOW CONSTRAINTS mismatch: result=%+v err=%v", shown, err)
	}
	seenRelationship := false
	for _, row := range shown.Rows {
		if row[1] == "knows_pair" {
			seenRelationship = row[3] == "RELATIONSHIP" && row[2] == "RELATIONSHIP_UNIQUENESS"
		}
	}
	if !seenRelationship {
		t.Fatalf("relationship uniqueness metadata missing: %+v", shown.Rows)
	}
	ranges, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || ranges.RowCount() != 2 {
		t.Fatalf("constraint-owned range indexes missing: result=%+v err=%v", ranges, err)
	}
}

func TestPropertyExistenceConstraintIsAtomicAndPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_name FOR (p:Person) REQUIRE p.name IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person)`); err == nil || !strings.Contains(err.Error(), "must have the following properties") {
		t.Fatalf("missing required property should fail, got %v", err)
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed existence write must be atomic, got %d nodes", got)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (p:Person {name: "Ada"}) SET p.name = null`); err == nil {
		t.Fatal("existence constraint should survive restart and reject SET null")
	}
}

func TestRelationshipPropertyExistenceConstraintIsAtomicAndPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT knows_since FOR ()-[r:KNOWS]-() REQUIRE r.since IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})-[:KNOWS]->(:Person {name: "Grace"})`); err == nil || !strings.Contains(err.Error(), "must have the following properties") {
		t.Fatalf("missing relationship property should fail, got %v", err)
	}
	if got := d.Stats().Relationships; got != 0 {
		t.Fatalf("failed relationship write must be atomic, got %d relationships", got)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})-[:KNOWS {since: 1843}]->(:Person {name: "Grace"})`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][2] != "RELATIONSHIP_PROPERTY_EXISTENCE" || shown.Rows[0][3] != "RELATIONSHIP" {
		t.Fatalf("relationship existence metadata mismatch: result=%+v err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (a:Person {name: "Ada"}), (g:Person {name: "Grace"}) CREATE (a)-[:KNOWS]->(g)`); err == nil {
		t.Fatal("relationship existence constraint should survive restart")
	}
}

func TestPropertyTypeConstraintIsEnforced(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_age FOR (p:Person) REQUIRE p.age IS :: INTEGER`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {age: "not-an-integer"})`); err == nil || !strings.Contains(err.Error(), "with value type INTEGER") {
		t.Fatalf("wrong property type should fail, got %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {age: 42})`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.Rows[0][7] != "INTEGER" {
		t.Fatalf("SHOW CONSTRAINTS should report property type: %+v err=%v", shown, err)
	}
}

func TestStructuredPropertyTypeConstraintsParseAndEnforce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structured-types.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if d != nil {
			_ = d.Close()
		}
	}()
	for _, query := range []string{
		`CREATE CONSTRAINT tag_list FOR (n:TagList) REQUIRE n.tags IS :: LIST<STRING NOT NULL>`,
		`CREATE CONSTRAINT union_value FOR (n:UnionValue) REQUIRE n.value IS TYPED INTEGER | STRING`,
		`CREATE CONSTRAINT alias_union_value FOR (n:AliasUnionValue) REQUIRE n.value IS :: ANY<INTEGER | STRING>`,
		`CREATE CONSTRAINT property_value FOR (n:PropertyValue) REQUIRE n.value IS :: ANY PROPERTY VALUE`,
		`CREATE CONSTRAINT required_name FOR (n:RequiredName) REQUIRE n.name IS :: STRING NOT NULL`,
		`CREATE CONSTRAINT required_any FOR (n:AnyValue) REQUIRE n.value :: ANY NOT NULL`,
		`CREATE CONSTRAINT uuid_list FOR (n:UuidList) REQUIRE n.values IS :: LIST<UUID NOT NULL>`,
		`CREATE CONSTRAINT relationship_tags FOR ()-[r:TAGGED]-() REQUIRE r.values IS TYPED LIST<INTEGER NOT NULL>`,
		`CREATE CONSTRAINT node_vector FOR (n:VectorNode) REQUIRE n.embedding IS :: VECTOR<FLOAT32>(2)`,
		`CREATE CONSTRAINT relationship_vector FOR ()-[r:VECTOR_EDGE]-() REQUIRE r.embedding IS :: VECTOR<FLOAT>(2)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	shownTypes, err := d.Query(`SHOW CONSTRAINTS YIELD name, propertyType WHERE name IN ['alias_union_value', 'property_value'] RETURN name, propertyType ORDER BY name`)
	wantTypes := [][]any{{"alias_union_value", "STRING | INTEGER"}, {"property_value", "ANY"}}
	if err != nil || !reflect.DeepEqual(shownTypes.Rows, wantTypes) {
		t.Fatalf("SHOW CONSTRAINTS did not expose normalized property types: %#v err=%v; want %#v", shownTypes.Rows, err, wantTypes)
	}
	for _, query := range []string{
		`CREATE (:TagList {tags: ["a", "b"]})`,
		`CREATE (:UnionValue {value: "text"})`,
		`CREATE (:UnionValue {value: 42})`,
		`CREATE (:AliasUnionValue {value: "text"})`,
		`CREATE (:AliasUnionValue {value: 42})`,
		`CREATE (:PropertyValue {value: true})`,
		`CREATE (:PropertyValue {value: [1, 2]})`,
		`CREATE (:RequiredName {name: "Ada"})`,
		`CREATE (:AnyValue {value: "anything"})`,
		`CYPHER 25 CREATE (:UuidList {values: [uuid('550e8400-e29b-41d4-a716-446655440000'), uuid('550e8400-e29b-41d4-a716-446655440001')]})`,
		`CREATE (:Source)-[:TAGGED {values: [1, 2]}]->(:Target)`,
		`CYPHER 25 CREATE (:VectorNode {embedding: vector([1.0, 2.0], 2, FLOAT32)})`,
		`CYPHER 25 CREATE (:Source)-[:VECTOR_EDGE {embedding: vector([1.0, 2.0], 2, FLOAT64)}]->(:Target)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("valid typed-property write rejected (%s): %v", query, err)
		}
	}
	for _, query := range []string{
		`CREATE (:TagList {tags: ["a", null]})`,
		`CREATE (:UnionValue {value: true})`,
		`CREATE (:AliasUnionValue {value: true})`,
		`CREATE (:RequiredName)`,
		`CREATE (:AnyValue)`,
		`CREATE (:UuidList {values: ["first", "second"]})`,
		`CREATE (:Source)-[:TAGGED {values: [1, null]}]->(:Target)`,
		`CYPHER 25 CREATE (:VectorNode {embedding: vector([1.0], 1, FLOAT32)})`,
		`CYPHER 25 CREATE (:Source)-[:VECTOR_EDGE {embedding: vector([1.0, 2], 2, INTEGER64)}]->(:Target)`,
		`CREATE (:VectorNode {embedding: [1.0, 2.0]})`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("invalid typed-property write accepted: %s", query)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:TagList {tags: ["a", null]})`); err == nil {
		t.Fatal("persisted list element nullability constraint was not enforced after reopen")
	}
	if _, err := d.Query(`CREATE (:UnionValue {value: false})`); err == nil {
		t.Fatal("persisted union property constraint was not enforced after reopen")
	}
	if _, err := d.Query(`CREATE (:AliasUnionValue {value: false})`); err == nil {
		t.Fatal("persisted ANY<T | U> property constraint was not enforced after reopen")
	}
	if _, err := d.Query(`CREATE (:PropertyValue {value: false})`); err != nil {
		t.Fatalf("persisted PROPERTY VALUE alias rejected a boolean after reopen: %v", err)
	}
	if _, err := d.Query(`CREATE (:UuidList {values: ["first", "second"]})`); err == nil {
		t.Fatal("persisted UUID-list property-type constraint was not enforced after reopen")
	}
}

func TestRelationshipKeyAndPropertyTypeConstraintsAreEnforced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relationship-schema.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if d != nil {
			_ = d.Close()
		}
	}()
	if _, err := d.Query(`CREATE CONSTRAINT owns_key FOR ()-[r:OWNS]-() REQUIRE r.id IS RELATIONSHIP KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT owns_score FOR ()-[r:OWNS]-() REQUIRE r.score IS :: INTEGER`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT access_key FOR ()-[r:ACCESS]-() REQUIRE (r.user, r.asset) IS RELATIONSHIP KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {score: 1}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "must have the following properties") {
		t.Fatalf("relationship key did not require its property: %v", err)
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {id: "x", score: "high"}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "with value type INTEGER") {
		t.Fatalf("relationship property type constraint did not reject STRING: %v", err)
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {id: "x", score: 1}]->(:Asset)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {id: "x", score: 2}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("relationship key did not reject duplicate value: %v", err)
	}
	if _, err := d.Query(`CREATE (:User)-[:ACCESS {user: "u", asset: "a"}]->(:Asset)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:User)-[:ACCESS {user: "u", asset: "a"}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("composite relationship key did not reject duplicate tuple: %v", err)
	}
	if _, err := d.Query(`CREATE (:User)-[:ACCESS {user: "u"}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "must have the following properties") {
		t.Fatalf("composite relationship key did not require every property: %v", err)
	}
	if got := d.Stats().Relationships; got != 2 {
		t.Fatalf("rejected relationship writes were not atomic: %d relationships", got)
	}
	constraints, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || constraints.RowCount() != 3 {
		t.Fatalf("relationship constraints missing from catalog: %+v, %v", constraints, err)
	}
	indexes, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || indexes.RowCount() != 2 || indexes.Rows[0][5] != "RELATIONSHIP" || !reflect.DeepEqual(indexes.Rows[0][7], []any{"user", "asset"}) || !reflect.DeepEqual(indexes.Rows[1][7], []any{"id"}) {
		t.Fatalf("relationship-key backing index metadata = %+v, %v", indexes, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := d.Query(`SHOW CONSTRAINTS`); err != nil || result.RowCount() != 3 {
		t.Fatalf("relationship constraints did not persist across restart: %+v, %v", result, err)
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {id: "y", score: "bad"}]->(:Asset)`); err == nil || !strings.Contains(err.Error(), "with value type INTEGER") {
		t.Fatalf("persisted relationship type constraint did not enforce: %v", err)
	}
}

func TestConstraintErrorFormattingFallbacks(t *testing.T) {
	if got, want := formatConstraintValue([]any{"a'b", int64(2)}), "['a\\'b', 2]"; got != want {
		t.Fatalf("formatConstraintValue(list) = %q, want %q", got, want)
	}
	if got, want := quoteConstraintProperties([]string{"plain", "odd`name"}), "`plain`, `odd``name`"; got != want {
		t.Fatalf("quoteConstraintProperties = %q, want %q", got, want)
	}
	if err := relationshipUniquenessViolation(graph.New(), 99, "OWNS", []string{"id"}); err == nil || !strings.Contains(err.Error(), "relationship with type `OWNS` already exists") {
		t.Fatalf("missing relationship ID fallback diagnostic = %v", err)
	}
	if err := nodeUniquenessViolation(graph.New(), 99, "Person", []string{"email"}); err == nil || !strings.Contains(err.Error(), "node with label `Person` already exists") {
		t.Fatalf("missing node ID fallback diagnostic = %v", err)
	}
}

func TestQuotedRelationshipKeyAndTypeConstraintsPersistEnforceAndDrop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quoted-relationship-schema.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if d != nil {
			_ = d.Close()
		}
	}()

	for _, query := range []string{
		"CREATE CONSTRAINT `owns`` key` FOR ()-[`r alias`:`OWNS TYPE`]-() REQUIRE `r alias`.`item id` IS RELATIONSHIP KEY",
		"CREATE CONSTRAINT `owns score type` FOR ()-[`r alias`:`OWNS TYPE`]-() REQUIRE `r alias`.`score value` IS :: INTEGER",
		"CREATE CONSTRAINT `access composite` FOR ()-[`r alias`:`ACCESS TYPE`]-() REQUIRE (`r alias`.`key one`, `r alias`.`key two`) IS RELATIONSHIP KEY",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("create quoted relationship constraint (%s): %v", query, err)
		}
	}
	declared, err := d.Query(`SHOW CONSTRAINTS YIELD name, properties RETURN name, properties ORDER BY name`)
	if err != nil || !reflect.DeepEqual(declared.Rows, [][]any{{"access composite", []any{"key one", "key two"}}, {"owns score type", []any{"score value"}}, {"owns` key", []any{"item id"}}}) {
		t.Fatalf("quoted relationship constraint catalog = %#v, err=%v", declared, err)
	}
	if _, err := d.Query("CREATE (:Person)-[:`OWNS TYPE` {`item id`: \"bad-type\", `score value`: \"bad\"}]->(:Asset)"); err == nil || !strings.Contains(err.Error(), "with value type INTEGER") {
		t.Fatalf("quoted relationship property type did not reject STRING: %v", err)
	}
	create := "CREATE (:Person)-[:`OWNS TYPE` {`item id`: \"one\", `score value`: 1}]->(:Asset)"
	if _, err := d.Query(create); err != nil {
		t.Fatalf("valid quoted relationship write: %v", err)
	}
	if _, err := d.Query(create); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("quoted relationship key did not reject duplicate value: %v", err)
	}
	composite := "CREATE (:Person)-[:`ACCESS TYPE` {`key one`: \"a\", `key two`: \"b\"}]->(:Asset)"
	if _, err := d.Query(composite); err != nil {
		t.Fatalf("valid quoted composite relationship key: %v", err)
	}
	if _, err := d.Query(composite); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("quoted composite relationship key did not reject duplicate tuple: %v", err)
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	constraints, err := d.Query(`SHOW CONSTRAINTS YIELD name RETURN name ORDER BY name`)
	if err != nil || !reflect.DeepEqual(constraints.Rows, [][]any{{"access composite"}, {"owns score type"}, {"owns` key"}}) {
		t.Fatalf("quoted relationship constraints after reopen = %#v, err=%v", constraints, err)
	}
	if _, err := d.Query(create); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("persisted quoted relationship key did not reject duplicate: %v", err)
	}
	for _, name := range []string{"`owns`` key`", "`owns score type`", "`access composite`"} {
		if _, err := d.Query("DROP CONSTRAINT " + name); err != nil {
			t.Fatalf("drop quoted relationship constraint %s: %v", name, err)
		}
	}
	remaining, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || remaining.RowCount() != 0 {
		t.Fatalf("quoted relationship constraints remain after DROP: %#v, err=%v", remaining, err)
	}
}

func TestQuotedConstraintIdentifiersAcrossKindsAndLifecycle(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, query := range []string{
		"CREATE CONSTRAINT `person`` email unique` FOR (p:Person) REQUIRE p.email IS UNIQUE",
		"CREATE CONSTRAINT `owns id required` FOR ()-[r:OWNS]-() REQUIRE r.id IS NOT NULL",
		"CREATE CONSTRAINT `employee composite key` FOR (e:`Employee Type`) REQUIRE (e.`employee id`, e.`tenant id`) IS NODE KEY",
		"CREATE CONSTRAINT `employee salary type` FOR (e:`Employee Type`) REQUIRE e.`salary value` IS :: INTEGER",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("create quoted constraint (%s): %v", query, err)
		}
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil {
		t.Fatal("quoted uniqueness constraint allowed a duplicate")
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS]->(:Asset)`); err == nil {
		t.Fatal("quoted relationship existence constraint allowed a missing property")
	}
	if _, err := d.Query(`CREATE (:User)-[:OWNS {id: "one"}]->(:Asset)`); err != nil {
		t.Fatalf("quoted relationship existence constraint rejected a present property: %v", err)
	}
	employee := "CREATE (:`Employee Type` {`employee id`: 7, `tenant id`: \"acme\", `salary value`: 100})"
	if _, err := d.Query(employee); err != nil {
		t.Fatalf("quoted node-key/type constraints rejected valid data: %v", err)
	}
	if _, err := d.Query("CREATE (:`Employee Type` {`employee id`: 7, `tenant id`: \"acme\", `salary value`: 101})"); err == nil {
		t.Fatal("quoted composite node key allowed a duplicate tuple")
	}
	if _, err := d.Query("CREATE (:`Employee Type` {`employee id`: 8, `tenant id`: \"acme\", `salary value`: \"bad\"})"); err == nil || !strings.Contains(err.Error(), "with value type INTEGER") {
		t.Fatalf("quoted node property-type constraint did not reject STRING: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS YIELD name RETURN name ORDER BY name`)
	if err != nil || !reflect.DeepEqual(shown.Rows, [][]any{{"employee composite key"}, {"employee salary type"}, {"owns id required"}, {"person` email unique"}}) {
		t.Fatalf("quoted constraints in SHOW = %#v, err=%v", shown, err)
	}
	for _, name := range []string{"`person`` email unique`", "`owns id required`", "`employee composite key`", "`employee salary type`"} {
		if _, err := d.Query("DROP CONSTRAINT " + name); err != nil {
			t.Fatalf("drop quoted constraint %s: %v", name, err)
		}
	}
	remaining, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || remaining.RowCount() != 0 {
		t.Fatalf("quoted constraints remain after DROP: %#v, err=%v", remaining, err)
	}
}

func TestCompositeConstraintsHandlePunctuationInsideQuotedPropertyNames(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ddl := "CREATE CONSTRAINT `comma key` FOR (n:Record) REQUIRE (n.`given, name`, n.tenant) IS NODE KEY"
	if _, err := d.Query(ddl); err != nil {
		t.Fatalf("create composite key with comma in quoted property: %v", err)
	}
	uniqueDDL := "CREATE CONSTRAINT `unique comma` FOR (n:UniqueRecord) REQUIRE (n.`given, name`, n.tenant) IS UNIQUE"
	if _, err := d.Query(uniqueDDL); err != nil {
		t.Fatalf("create composite uniqueness with comma in quoted property: %v", err)
	}
	if _, err := d.Query("CREATE CONSTRAINT `relationship comma key` FOR ()-[r:HAS]-() REQUIRE (r.`given, name`, r.tenant) IS RELATIONSHIP KEY"); err != nil {
		t.Fatalf("create composite relationship key with comma in quoted property: %v", err)
	}
	if _, err := d.Query("CREATE CONSTRAINT `paren key` FOR (n:ParenRecord) REQUIRE (n.`close) name`, n.tenant) IS NODE KEY"); err != nil {
		t.Fatalf("create composite key with parenthesis in quoted property: %v", err)
	}
	if _, err := d.Query("CREATE RANGE INDEX `punctuation index` FOR (n:IndexRecord) ON (n.`given, name`, n.`close) name`)"); err != nil {
		t.Fatalf("create composite index with punctuation in quoted properties: %v", err)
	}
	create := "CREATE (:Record {`given, name`: \"Ada\", tenant: \"acme\"})"
	if _, err := d.Query(create); err != nil {
		t.Fatalf("valid data rejected by comma-containing composite key: %v", err)
	}
	if _, err := d.Query(create); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("composite key did not enforce comma-containing property: %v", err)
	}
	unique := "CREATE (:UniqueRecord {`given, name`: \"Ada\", tenant: \"acme\"})"
	if _, err := d.Query(unique); err != nil {
		t.Fatalf("valid data rejected by comma-containing uniqueness constraint: %v", err)
	}
	if _, err := d.Query(unique); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("uniqueness constraint did not enforce comma-containing property: %v", err)
	}
	relationship := "CREATE (:Person)-[:HAS {`given, name`: \"Ada\", tenant: \"acme\"}]->(:Person)"
	if _, err := d.Query(relationship); err != nil {
		t.Fatalf("valid data rejected by comma-containing relationship key: %v", err)
	}
	if _, err := d.Query(relationship); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("relationship key did not enforce comma-containing property: %v", err)
	}
	paren := "CREATE (:ParenRecord {`close) name`: \"Ada\", tenant: \"acme\"})"
	if _, err := d.Query(paren); err != nil {
		t.Fatalf("valid data rejected by parenthesis-containing composite key: %v", err)
	}
	if _, err := d.Query(paren); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("composite key did not enforce parenthesis-containing property: %v", err)
	}
	shown, err := d.Query("SHOW CONSTRAINTS YIELD name, properties RETURN name, properties")
	want := [][]any{
		{"comma key", []any{"given, name", "tenant"}},
		{"paren key", []any{"close) name", "tenant"}},
		{"relationship comma key", []any{"given, name", "tenant"}},
		{"unique comma", []any{"given, name", "tenant"}},
	}
	if err != nil || !reflect.DeepEqual(shown.Rows, want) {
		t.Fatalf("composite key property metadata = %#v, err=%v", shown, err)
	}
	indexes, err := d.Query("SHOW RANGE INDEXES YIELD name, properties RETURN name, properties")
	if err != nil {
		t.Fatalf("show composite index with punctuation in quoted properties: %v", err)
	}
	found := false
	for _, row := range indexes.Rows {
		if row[0] == "punctuation index" {
			found = true
			if !reflect.DeepEqual(row[1], []any{"given, name", "close) name"}) {
				t.Fatalf("composite index property metadata = %#v", row)
			}
		}
	}
	if !found {
		t.Fatal("composite index with punctuation was absent from SHOW RANGE INDEXES")
	}
}

func TestConcurrentUniqueConstraintWritesHaveSingleWinner(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT account_email FOR (a:Account) REQUIRE a.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := d.Query(`CREATE (:Account {email: "same@example.com"})`)
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	failed := 0
	for err := range errs {
		if !strings.Contains(err.Error(), "uniqueness constraint violated") {
			t.Errorf("unexpected concurrent error: %v", err)
		}
		failed++
	}
	if failed != workers-1 || d.Stats().Nodes != 1 {
		t.Fatalf("concurrent unique writes: failed=%d nodes=%d, want %d and 1", failed, d.Stats().Nodes, workers-1)
	}
}

func TestNodeKeyConstraintIsCompositeAndAtomic(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_key FOR (p:Person) REQUIRE (p.first, p.middle, p.last) IS NODE KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", middle: "Byron", last: "Lovelace"}), (:Person {first: "Ada", middle: "Byron", last: "Lovelace"})`); err == nil || !strings.Contains(err.Error(), "uniqueness constraint violated") {
		t.Fatalf("duplicate composite key should fail, got %v", err)
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed node-key write must be atomic, got %d nodes", got)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", middle: "Byron"})`); err == nil {
		t.Fatal("partial node key should fail")
	}
}

func TestTemporalAndSpatialPropertyTypes(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT event_when FOR (e:Event) REQUIRE e.when IS :: DATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Event {when: "2024-01-01"})`); err == nil {
		t.Fatal("date constraint should reject a string")
	}
	if _, err := d.Query(`CREATE (:Event {when: date("2024-01-01")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT place FOR (p:Place) REQUIRE p.location IS :: POINT`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Place {location: point({x: 1.0, y: 2.0})})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT meeting_at FOR (m:Meeting) REQUIRE m.at IS :: ZONED DATETIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Meeting {at: datetime("2024-01-01T12:00:00+02:00")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT alarm_at FOR (a:Alarm) REQUIRE a.at IS :: ZONED TIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Alarm {at: time("23:59:59.999999999-02:00")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT local_alarm_at FOR (a:LocalAlarm) REQUIRE a.at IS :: LOCAL TIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:LocalAlarm {at: localtime("23:59:59.999999999")})`); err != nil {
		t.Fatal(err)
	}
}

func TestPropertyIndexDDLIsPersisted(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name IF NOT EXISTS FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_email FOR ()-[r:KNOWS]-() ON (r.email)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_email IF NOT EXISTS FOR ()-[r:KNOWS]-() ON (r.email)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_age FOR (p:Person) ON (p.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_age IF NOT EXISTS FOR (p:Person) ON (p.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE TEXT INDEX person_text FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_name_age FOR (p:Person) ON (p.name, p.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_email_age FOR ()-[r:KNOWS]-() ON (r.email, r.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE POINT INDEX person_location FOR (p:Person) ON (p.location)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE POINT INDEX rel_location FOR ()-[r:KNOWS]-() ON (r.location)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_multi FOR ()-[r:KNOWS|LIKES]-() ON (r.email)`); err == nil {
		t.Fatal("multi-type range index should match Neo4j's unsupported syntax")
	}
	shown, err := d.Query(`SHOW INDEXES YIELD * ORDER BY id`)
	if err != nil || shown.RowCount() != 10 || shown.Columns[1] != "name" {
		t.Fatalf("SHOW INDEXES mismatch: result=%+v err=%v", shown, err)
	}
	if shown.Rows[1][5] != "RELATIONSHIP" || !reflect.DeepEqual(shown.Rows[1][6], []any{"KNOWS"}) {
		t.Fatalf("relationship index metadata = %v, want RELATIONSHIP/KNOWS", shown.Rows[1])
	}
	ranges, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || ranges.RowCount() != 5 {
		t.Fatalf("SHOW RANGE INDEXES mismatch: result=%+v err=%v", ranges, err)
	}
	points, err := d.Query(`SHOW POINT INDEXES`)
	if err != nil || points.RowCount() != 2 || points.Rows[0][4] != "POINT" || points.Rows[0][8] != "point-1.0" {
		t.Fatalf("SHOW POINT INDEXES mismatch: result=%+v err=%v", points, err)
	}
	if !reflect.DeepEqual(ranges.Rows[2][7], []any{"name", "age"}) || !reflect.DeepEqual(ranges.Rows[4][7], []any{"email", "age"}) {
		t.Fatalf("composite range-index properties not reported: %#v", ranges.Rows)
	}
	index, prefix, ok := d.ds.Graph().IndexCatalog().FindNodePropertyIndex("Person", map[string]any{"name": "Ada", "age": int64(37)})
	if !ok || index.Name != "person_name_age" || !reflect.DeepEqual(prefix, []string{"name", "age"}) {
		t.Fatalf("composite range index not published to query planner: %#v, %v, %v", index, prefix, ok)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada", age: 37}), (:Person {name: "Ada", age: 38})`); err != nil {
		t.Fatal(err)
	}
	matched, err := d.Query(`MATCH (p:Person {name: "Ada", age: 37}) RETURN p.age`)
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{int64(37)}}) {
		t.Fatalf("composite-index-backed MATCH = %#v, err=%v", matched, err)
	}
	compositeRange, err := d.Query(`PROFILE MATCH (p:Person) WHERE p.name = "Ada" AND p.age > 37 RETURN p.age`)
	if err != nil || !reflect.DeepEqual(compositeRange.Rows, [][]any{{int64(38)}}) || !strings.Contains(fmt.Sprint(compositeRange.Profile), "person_name_age") {
		t.Fatalf("composite equality-prefix/range seek = %#v, err=%v", compositeRange, err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Bob", age: 39}), (:Person {name: "Carol", age: 45})`); err != nil {
		t.Fatal(err)
	}
	compositeIn, err := d.QueryParams(`PROFILE MATCH (p:Person) WHERE p.name IN $names AND p.age >= $minimum RETURN p.name, p.age ORDER BY p.name`, cypher.Params{"names": []any{"Ada", "Bob"}, "minimum": int64(38)})
	if err != nil || !reflect.DeepEqual(compositeIn.Rows, [][]any{{"Ada", int64(38)}, {"Bob", int64(39)}}) || !strings.Contains(fmt.Sprint(compositeIn.Profile), "person_name_age") {
		t.Fatalf("composite IN-prefix/range seek = %#v, err=%v", compositeIn, err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Start"})-[:KNOWS {email: "ada@example.com", age: 37}]->(:Person {name: "End"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Start"})-[:KNOWS {email: "ada@example.com", age: 38}]->(:Person {name: "End2"})`); err != nil {
		t.Fatal(err)
	}
	matched, err = d.Query(`MATCH (a:Person {name: "Start"})-[r:KNOWS {email: "ada@example.com", age: 37}]->(b) RETURN b.name`)
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{"End"}}) {
		t.Fatalf("composite relationship-index MATCH = %#v, err=%v", matched, err)
	}
	compositeRelationshipRange, err := d.Query(`PROFILE MATCH (a:Person {name: "Start"})-[r:KNOWS]->(b) WHERE r.email = "ada@example.com" AND r.age >= 38 RETURN b.name`)
	if err != nil || !reflect.DeepEqual(compositeRelationshipRange.Rows, [][]any{{"End2"}}) || !strings.Contains(fmt.Sprint(compositeRelationshipRange.Profile), "rel_email_age") {
		t.Fatalf("composite relationship equality-prefix/range seek = %#v, err=%v", compositeRelationshipRange, err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "End3"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`MATCH (a:Person {name: "Start"}), (b:Person {name: "End3"}) CREATE (a)-[:KNOWS {email: "bob@example.com", age: 39}]->(b)`); err != nil {
		t.Fatal(err)
	}
	compositeRelationshipIn, err := d.QueryParams(`PROFILE MATCH (a:Person {name: "Start"})-[r:KNOWS]->(b) WHERE r.email IN $emails AND r.age > $minimum RETURN b.name ORDER BY b.name`, cypher.Params{"emails": []any{"ada@example.com", "bob@example.com"}, "minimum": int64(37)})
	if err != nil || !reflect.DeepEqual(compositeRelationshipIn.Rows, [][]any{{"End2"}, {"End3"}, {"End3"}}) || !strings.Contains(fmt.Sprint(compositeRelationshipIn.Profile), "rel_email_age") {
		t.Fatalf("composite relationship IN-prefix/range seek = %#v, err=%v", compositeRelationshipIn, err)
	}
	texts, err := d.Query(`SHOW TEXT INDEXES`)
	if err != nil || texts.RowCount() != 1 || texts.Rows[0][4] != "TEXT" {
		t.Fatalf("SHOW TEXT INDEXES mismatch: result=%+v err=%v", texts, err)
	}
	lookups, err := d.Query(`SHOW LOOKUP INDEXES`)
	if err != nil || lookups.RowCount() != 2 || lookups.Rows[0][4] != "LOOKUP" || lookups.Rows[1][5] != "RELATIONSHIP" {
		t.Fatalf("SHOW LOOKUP INDEXES mismatch: result=%+v err=%v", lookups, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	reopenedPoints, err := d.Query(`SHOW POINT INDEXES`)
	if err != nil || reopenedPoints.RowCount() != 2 {
		t.Fatalf("point indexes did not survive reopen: result=%+v err=%v", reopenedPoints, err)
	}
	reopenedRanges, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || reopenedRanges.RowCount() != 5 || !reflect.DeepEqual(reopenedRanges.Rows[2][7], []any{"name", "age"}) {
		t.Fatalf("composite range indexes did not survive reopen: result=%+v err=%v", reopenedRanges, err)
	}
	index, prefix, ok = d.ds.Graph().IndexCatalog().FindNodePropertyIndex("Person", map[string]any{"name": "Ada", "age": int64(37)})
	if !ok || index.Name != "person_name_age" || !reflect.DeepEqual(prefix, []string{"name", "age"}) {
		t.Fatalf("composite range index planner metadata did not survive reopen: %#v, %v, %v", index, prefix, ok)
	}
	matched, err = d.Query(`MATCH (p:Person {name: "Ada", age: 37}) RETURN p.age`)
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{int64(37)}}) {
		t.Fatalf("reopened composite-index-backed MATCH = %#v, err=%v", matched, err)
	}
	index, prefix, ok = d.ds.Graph().IndexCatalog().FindRelationshipPropertyIndex("KNOWS", map[string]any{"email": "ada@example.com", "age": int64(37)})
	if !ok || index.Name != "rel_email_age" || !reflect.DeepEqual(prefix, []string{"email", "age"}) {
		t.Fatalf("relationship composite-index planner metadata did not survive reopen: %#v, %v, %v", index, prefix, ok)
	}
	matched, err = d.Query(`MATCH (a:Person {name: "Start"})-[r:KNOWS {email: "ada@example.com", age: 37}]->(b) RETURN b.name`)
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{"End"}}) {
		t.Fatalf("reopened composite relationship-index MATCH = %#v, err=%v", matched, err)
	}
	if _, err := d.Query(`DROP INDEX person_name`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX person_name IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX rel_email`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX person_text`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX person_name_age`); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := d.ds.Graph().IndexCatalog().FindNodePropertyIndex("Person", map[string]any{"name": "Ada"}); ok {
		t.Fatal("dropped composite index remained available to the query planner")
	}
}

func TestTokenLookupIndexLifecyclePersistsAndKeepsPatternQueriesCorrect(t *testing.T) {
	root := t.TempDir()
	database, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:LookupLifecycleLabel {value: 1})`); err != nil {
		t.Fatal(err)
	}
	initial, err := database.Query(`SHOW LOOKUP INDEXES YIELD name, entityType ORDER BY entityType`)
	if err != nil || len(initial.Rows) != 2 {
		t.Fatalf("default token lookup indexes = %#v err=%v", initial.Rows, err)
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX node_custom FOR (n) ON EACH labels(n)`); err == nil {
		t.Fatal("created a second node lookup index while the default one exists")
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX node_custom IF NOT EXISTS FOR (n) ON EACH labels(n)`); err != nil {
		t.Fatalf("IF NOT EXISTS did not tolerate the existing node lookup index: %v", err)
	}
	if _, err := database.Query(`DROP LOOKUP INDEX gql_lookup_node`); err != nil {
		t.Fatalf("drop default node lookup index: %v", err)
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX node_custom FOR (n) ON EACH labels(n)`); err != nil {
		t.Fatalf("recreate node lookup index: %v", err)
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX relationship_custom FOR ()-[r]-() ON EACH type(r)`); err == nil {
		t.Fatal("created a second relationship lookup index while its default index exists")
	}
	if _, err := database.Query(`DROP INDEX node_custom`); err != nil {
		t.Fatalf("drop recreated node lookup index using generic syntax: %v", err)
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX FOR (n) ON EACH labels(n)`); err != nil {
		t.Fatalf("create unnamed token lookup index: %v", err)
	}
	unnamed, err := database.Query(`SHOW LOOKUP INDEXES YIELD name, entityType WHERE entityType = 'NODE' RETURN name`)
	if err != nil || len(unnamed.Rows) != 1 {
		t.Fatalf("unnamed lookup index row = %#v err=%v", unnamed.Rows, err)
	}
	generatedName, ok := unnamed.Rows[0][0].(string)
	if !ok || !strings.HasPrefix(generatedName, "gql_lookup_node_") {
		t.Fatalf("unnamed lookup index did not receive a generated name: %#v", unnamed.Rows)
	}
	if _, err := database.Query(`DROP INDEX ` + "`" + generatedName + "`"); err != nil {
		t.Fatalf("drop automatically named lookup index: %v", err)
	}
	rows, err := database.Query(`MATCH (n:LookupLifecycleLabel) RETURN n.value`)
	if err != nil || len(rows.Rows) != 1 || rows.Rows[0][0] != int64(1) {
		t.Fatalf("label match after dropping token lookup index = %#v err=%v", rows.Rows, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	indexes, err := database.Query(`SHOW LOOKUP INDEXES YIELD name, entityType RETURN name, entityType ORDER BY entityType`)
	if err != nil || len(indexes.Rows) != 1 || indexes.Rows[0][0] != "gql_lookup_relationship" || indexes.Rows[0][1] != "RELATIONSHIP" {
		t.Fatalf("persisted lookup indexes = %#v err=%v", indexes.Rows, err)
	}
	if _, err := database.Query(`CREATE LOOKUP INDEX node_custom FOR (n) ON EACH labels(n)`); err != nil {
		t.Fatalf("create lookup index after reopen: %v", err)
	}
}

func TestCompositeNodeRangeIndexSupportsQuotedLabel(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query("CREATE RANGE INDEX `composite weird label` FOR (n:`Label With Space`) ON (n.first, n.second)"); err != nil {
		t.Fatalf("create composite index for quoted label: %v", err)
	}
	if _, err := d.Query("CREATE (:`Label With Space` {first: 'Ada', second: 37}), (:`Label With Space` {first: 'Ada', second: 38})"); err != nil {
		t.Fatalf("create indexed nodes: %v", err)
	}

	index, prefix, ok := d.ds.Graph().IndexCatalog().FindNodePropertyIndex("Label With Space", map[string]any{"first": "Ada", "second": int64(37)})
	if !ok || index.Name != "composite weird label" || !reflect.DeepEqual(prefix, []string{"first", "second"}) {
		t.Fatalf("quoted-label composite index metadata = %#v, %v, %v", index, prefix, ok)
	}

	shown, err := d.Query("SHOW RANGE INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties")
	if err != nil || !reflect.DeepEqual(shown.Rows, [][]any{{"composite weird label", []any{"Label With Space"}, []any{"first", "second"}}}) {
		t.Fatalf("SHOW RANGE INDEXES for quoted label = %#v, err=%v", shown, err)
	}

	matched, err := d.Query("PROFILE MATCH (n:`Label With Space` {first: 'Ada', second: 37}) RETURN n.second")
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{int64(37)}}) || !strings.Contains(fmt.Sprint(matched.Profile), "composite weird label") {
		t.Fatalf("quoted-label composite index-backed MATCH = %#v, err=%v", matched, err)
	}
}

func TestRangeIndexesAcceptEscapedSchemaIdentifiersAndPersist(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE (:`Person Type` {`display name`: 'Ada'})",
		"CREATE RANGE INDEX `person display index` FOR (p:`Person Type`) ON (p.`display name`)",
		"CREATE RANGE INDEX `relationship display index` FOR ()-[r:`KNOWS Type`]-() ON (r.`display name`)",
		"CREATE ()-[:`KNOWS Type` {`display name`: 'Grace'}]->()",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
	}
	shown, err := d.Query(`SHOW RANGE INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties ORDER BY name`)
	if err != nil || shown.RowCount() != 2 {
		t.Fatalf("SHOW RANGE INDEXES with escaped schema identifiers = %#v, err=%v", shown, err)
	}
	if shown.Rows[0][0] != "person display index" || !reflect.DeepEqual(shown.Rows[0][1], []any{"Person Type"}) || !reflect.DeepEqual(shown.Rows[0][2], []any{"display name"}) {
		t.Fatalf("escaped node range index metadata = %#v", shown.Rows[0])
	}
	if shown.Rows[1][0] != "relationship display index" || !reflect.DeepEqual(shown.Rows[1][1], []any{"KNOWS Type"}) || !reflect.DeepEqual(shown.Rows[1][2], []any{"display name"}) {
		t.Fatalf("escaped relationship range index metadata = %#v", shown.Rows[1])
	}
	if _, err := d.Query("MATCH (p:`Person Type`) WHERE p.`display name` = 'Ada' RETURN p.`display name`"); err != nil {
		t.Fatalf("use escaped-label/property range index: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW RANGE INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties ORDER BY name`)
	if err != nil || shown.RowCount() != 2 || shown.Rows[0][0] != "person display index" || shown.Rows[1][0] != "relationship display index" {
		t.Fatalf("reopened escaped range index catalog = %#v, err=%v", shown, err)
	}
	if _, err := d.Query("DROP INDEX `person display index`"); err != nil {
		t.Fatalf("drop escaped range index: %v", err)
	}
	remaining, err := d.Query(`SHOW RANGE INDEXES YIELD name RETURN name`)
	if err != nil || remaining.RowCount() != 1 || remaining.Rows[0][0] != "relationship display index" {
		t.Fatalf("escaped range index remained after DROP: %#v, err=%v", remaining, err)
	}
}

func TestTextAndCompositeRelationshipIndexesNormalizeEscapedIdentifiers(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, query := range []string{
		"CREATE TEXT INDEX `text node` FOR (n:`Person Type`) ON (n.`display name`)",
		"CREATE TEXT INDEX `text relationship` FOR ()-[r:`KNOWS Type`]-() ON (r.`display name`)",
		"CREATE RANGE INDEX `composite relationship` FOR ()-[r:`KNOWS Type`]-() ON (r.`display name`, r.`sort key`)",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("create quoted index %q: %v", query, err)
		}
	}

	textIndexes, err := d.Query(`SHOW TEXT INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	wantText := [][]any{
		{"text node", []any{"Person Type"}, []any{"display name"}},
		{"text relationship", []any{"KNOWS Type"}, []any{"display name"}},
	}
	if !reflect.DeepEqual(textIndexes.Rows, wantText) {
		t.Fatalf("quoted text index metadata = %#v, want %#v", textIndexes.Rows, wantText)
	}
	rangeIndexes, err := d.Query(`SHOW RANGE INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
	if err != nil || rangeIndexes.RowCount() != 1 || !reflect.DeepEqual(rangeIndexes.Rows[0], []any{"composite relationship", []any{"KNOWS Type"}, []any{"display name", "sort key"}}) {
		t.Fatalf("quoted composite relationship range index metadata = %#v, err=%v", rangeIndexes, err)
	}
}

func TestIndexDDLAcceptsUnicodeUnquotedIdentifiers(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, query := range []string{
		`CREATE RANGE INDEX persona_nombre FOR (n:Persona) ON (n.nombre)`,
		`CREATE RANGE INDEX relación_fecha FOR ()-[r:RELACIÓN]-() ON (r.fecha)`,
		`CREATE TEXT INDEX documento_texto FOR (d:Documento) ON (d.contenido)`,
		`CREATE TEXT INDEX relación_texto FOR ()-[r:COMUNICACIÓN]-() ON (r.mensaje)`,
		`CREATE POINT INDEX lugar_punto FOR (l:Lugar) ON (l.coordenada)`,
		`CREATE FULLTEXT INDEX búsqueda FOR (d:Résumé|Artículo) ON EACH [d.contenido, d.descripción]`,
		`CREATE VECTOR INDEX vectores FOR (n:Nodo) ON (n.embedding) WITH [n.descripción] OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("Unicode index DDL %q: %v", query, err)
		}
	}

	for _, test := range []struct {
		kind, name, entity, property string
	}{
		{"RANGE", "persona_nombre", "Persona", "nombre"},
		{"RANGE", "relación_fecha", "RELACIÓN", "fecha"},
		{"TEXT", "documento_texto", "Documento", "contenido"},
		{"TEXT", "relación_texto", "COMUNICACIÓN", "mensaje"},
		{"POINT", "lugar_punto", "Lugar", "coordenada"},
	} {
		result, err := d.Query(`SHOW ` + test.kind + ` INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
		if err != nil {
			t.Fatalf("SHOW %s INDEXES: %v", test.kind, err)
		}
		found := false
		for _, row := range result.Rows {
			if row[0] != test.name {
				continue
			}
			found = reflect.DeepEqual(row[1], []any{test.entity}) && reflect.DeepEqual(row[2], []any{test.property})
			break
		}
		if !found {
			t.Errorf("SHOW %s INDEXES omitted or corrupted Unicode index %q: %#v", test.kind, test.name, result.Rows)
		}
	}
	fulltext, err := d.Query(`SHOW FULLTEXT INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
	if err != nil || fulltext.RowCount() != 1 || fulltext.Rows[0][0] != "búsqueda" || !reflect.DeepEqual(fulltext.Rows[0][1], []any{"Résumé", "Artículo"}) || !reflect.DeepEqual(fulltext.Rows[0][2], []any{"contenido", "descripción"}) {
		t.Fatalf("SHOW FULLTEXT INDEXES lost Unicode identifiers: %#v, err=%v", fulltext, err)
	}
	vectors, err := d.Query(`SHOW VECTOR INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
	if err != nil || vectors.RowCount() != 1 || vectors.Rows[0][0] != "vectores" || !reflect.DeepEqual(vectors.Rows[0][1], []any{"Nodo"}) || !reflect.DeepEqual(vectors.Rows[0][2], []any{"embedding", "descripción"}) {
		t.Fatalf("SHOW VECTOR INDEXES lost Unicode identifiers: %#v, err=%v", vectors, err)
	}
}

func TestShowIndexSingularAndAllAliases(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		`CREATE RANGE INDEX people_name FOR (n:Person) ON (n.name)`,
		`CREATE POINT INDEX places_location FOR (n:Place) ON (n.location)`,
		`CREATE TEXT INDEX articles_title FOR (n:Article) ON (n.title)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	variants := map[string]string{
		"SHOW INDEX": "SHOW INDEXES", "SHOW INDEXES": "SHOW INDEXES", "SHOW ALL INDEX": "SHOW INDEXES", "SHOW ALL INDEXES": "SHOW INDEXES",
		"SHOW RANGE INDEX": "SHOW RANGE INDEXES", "SHOW RANGE INDEXES": "SHOW RANGE INDEXES",
		"SHOW POINT INDEX": "SHOW POINT INDEXES", "SHOW POINT INDEXES": "SHOW POINT INDEXES",
		"SHOW TEXT INDEX": "SHOW TEXT INDEXES", "SHOW TEXT INDEXES": "SHOW TEXT INDEXES",
	}
	for query, canonical := range variants {
		got, err := d.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		want, err := d.Query(canonical)
		if err != nil || !reflect.DeepEqual(got.Rows, want.Rows) || !reflect.DeepEqual(got.Columns, want.Columns) {
			t.Errorf("%s result %#v differs from %s result %#v (canonical error %v)", query, got, canonical, want, err)
		}
	}
	projected, err := d.Query(`SHOW POINT INDEX YIELD name RETURN name`)
	if err != nil || !reflect.DeepEqual(projected.Rows, [][]any{{"places_location"}}) {
		t.Fatalf("singular specialized SHOW with YIELD/RETURN = %#v, err=%v", projected, err)
	}
}

func TestPointIndexConfigurationIsValidatedPersistedAndShown(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE POINT INDEX places_xy FOR (n:Place) ON (n.location) OPTIONS { indexConfig: { `spatial.cartesian.min`: [-100.0, -100.0], `spatial.cartesian.max`: [100.0, 100.0] } }",
		"CREATE POINT INDEX streets_xyz FOR ()-[r:STREET]-() ON (r.location) OPTIONS { indexProvider: 'point-1.0', indexConfig: { `spatial.wgs-84-3d.min`: [-180.0, -90.0, -1000.0], `spatial.wgs-84-3d.max`: [180.0, 90.0, 1000.0] } }",
		"CREATE POINT INDEX zz_default_point FOR (n:Default) ON (n.location)",
		"CREATE POINT INDEX zzz_duplicate_bound FOR (n:Duplicate) ON (n.location) OPTIONS { indexConfig: { `spatial.cartesian.min`: [0.0, 0.0], `spatial.cartesian.min`: [-1.0, -1.0] } }",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, query := range []string{
		"CREATE POINT INDEX unknown_key FOR (n:Place) ON (n.location) OPTIONS { indexConfig: { `spatial.unknown.min`: [0.0, 0.0] } }",
		"CREATE POINT INDEX wrong_dimension FOR (n:Place) ON (n.location) OPTIONS { indexConfig: { `spatial.cartesian.min`: [0.0, 0.0, 0.0] } }",
		"CREATE POINT INDEX inverted_bounds FOR (n:Place) ON (n.location) OPTIONS { indexConfig: { `spatial.cartesian.min`: [10.0, 0.0], `spatial.cartesian.max`: [0.0, 10.0] } }",
		"CREATE POINT INDEX bad_provider FOR (n:Place) ON (n.location) OPTIONS { indexProvider: 'range-1.0' }",
		"CREATE POINT INDEX malformed_provider FOR (n:Place) ON (n.location) OPTIONS { indexProvider: }",
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("invalid point index options accepted: %s", query)
		}
	}
	shown, err := d.Query(`SHOW POINT INDEXES YIELD name, entityType, options RETURN name, entityType, options ORDER BY name`)
	if err != nil || shown.RowCount() != 4 {
		t.Fatalf("SHOW POINT INDEXES with options = %#v err=%v", shown, err)
	}
	options, ok := shown.Rows[0][2].(map[string]any)
	if !ok {
		t.Fatalf("index options type = %T", shown.Rows[0][2])
	}
	config, ok := options["indexConfig"].(map[string]any)
	if !ok || !reflect.DeepEqual(config["spatial.cartesian.min"], []float64{-100, -100}) || !reflect.DeepEqual(config["spatial.cartesian.max"], []float64{100, 100}) {
		t.Fatalf("node point index configuration = %#v", options)
	}
	if !equalIndexCoordinates(config["spatial.wgs-84.min"], []float64{-180, -90}) ||
		!equalIndexCoordinates(config["spatial.cartesian-3d.max"], []float64{1_000_000, 1_000_000, 1_000_000}) {
		t.Fatalf("unspecified point index defaults missing from SHOW INDEXES: %#v", config)
	}
	duplicateOptions, _ := shown.Rows[3][2].(map[string]any)
	duplicateConfig, _ := duplicateOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(duplicateConfig["spatial.cartesian.min"], []float64{-1, -1}) {
		t.Fatalf("duplicate point index configuration did not preserve last value: %#v", duplicateConfig)
	}
	defaultOptions, _ := shown.Rows[2][2].(map[string]any)
	defaultConfig, _ := defaultOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(defaultConfig["spatial.cartesian.min"], []float64{-1_000_000, -1_000_000}) ||
		!equalIndexCoordinates(defaultConfig["spatial.wgs-84-3d.max"], []float64{180, 90, 1_000_000}) {
		t.Fatalf("default point index effective configuration = %#v", defaultConfig)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	reopened, err := d.Query(`SHOW POINT INDEXES YIELD name, options RETURN name, options ORDER BY name`)
	if err != nil || reopened.RowCount() != 4 {
		t.Fatalf("reopened point index options = %#v err=%v", reopened, err)
	}
	reopenedOptions, _ := reopened.Rows[0][1].(map[string]any)
	reopenedConfig, _ := reopenedOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(reopenedConfig["spatial.cartesian.min"], []float64{-100, -100}) {
		t.Fatalf("reopened node point configuration = %#v", reopened.Rows[0][1])
	}
	reopenedDefaultOptions, _ := reopened.Rows[2][1].(map[string]any)
	reopenedDefaultConfig, _ := reopenedDefaultOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(reopenedDefaultConfig["spatial.wgs-84.min"], []float64{-180, -90}) {
		t.Fatalf("reopened point index lost effective defaults: %#v", reopenedDefaultConfig)
	}
	if _, err := d.Query("CREATE POINT INDEX places_xy IF NOT EXISTS FOR (n:Place) ON (n.location) OPTIONS { indexConfig: { `spatial.cartesian.min`: [-100.0, -100.0], `spatial.cartesian.max`: [100.0, 100.0] } }"); err != nil {
		t.Fatalf("matching IF NOT EXISTS after reopening = %v", err)
	}
	relationshipIndex, _, ok := d.ds.Graph().IndexCatalog().FindRelationshipPropertyIndex("STREET", map[string]any{"location": cypher.NewPoint3DValue(0, 0, 0, 4979)})
	if !ok || relationshipIndex.IndexConfig == nil || !equalIndexCoordinates(relationshipIndex.IndexConfig["spatial.wgs-84-3d.max"], []float64{180, 90, 1000}) {
		t.Fatalf("relationship point config missing from runtime schema catalog: %#v, ok=%v", relationshipIndex, ok)
	}
}

func TestPointIndexRejectsCompositePropertiesAsSyntax(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	_, err = d.Query(`CREATE POINT INDEX place_location_pair FOR (n:Place) ON (n.location, n.backupLocation)`)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "only single property point indexes are supported") {
		t.Fatalf("composite point index error = %v; want single-property syntax rejection", err)
	}
	indexes, err := d.Query(`SHOW POINT INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	if len(indexes.Rows) != 0 {
		t.Fatalf("rejected composite point index changed the catalog: %#v", indexes.Rows)
	}
}

func TestSchemaConstraintCreationFailsAtomicallyForExistingViolations(t *testing.T) {
	cases := []struct {
		name, seed, constraint string
	}{
		{
			name:       "duplicate node uniqueness",
			seed:       `CREATE (:CreateUniqueProbe {key: 'same'}), (:CreateUniqueProbe {key: 'same'})`,
			constraint: `CREATE CONSTRAINT create_unique_probe FOR (n:CreateUniqueProbe) REQUIRE n.key IS UNIQUE`,
		},
		{
			name:       "missing required property",
			seed:       `CREATE (:CreateExistenceProbe {})`,
			constraint: `CREATE CONSTRAINT create_existence_probe FOR (n:CreateExistenceProbe) REQUIRE n.key IS NOT NULL`,
		},
		{
			name:       "wrong property type",
			seed:       `CREATE (:CreateTypeProbe {key: 'wrong'})`,
			constraint: `CREATE CONSTRAINT create_type_probe FOR (n:CreateTypeProbe) REQUIRE n.key IS :: INTEGER`,
		},
		{
			name:       "duplicate relationship key",
			seed:       `CREATE ()-[:CreateRelKeyProbe {key: 'same'}]->(), ()-[:CreateRelKeyProbe {key: 'same'}]->()`,
			constraint: `CREATE CONSTRAINT create_rel_key_probe FOR ()-[r:CreateRelKeyProbe]-() REQUIRE r.key IS RELATIONSHIP KEY`,
		},
		{
			name:       "relationship missing required property",
			seed:       `CREATE ()-[:CreateRelExistenceProbe {}]->()`,
			constraint: `CREATE CONSTRAINT create_rel_existence_probe FOR ()-[r:CreateRelExistenceProbe]-() REQUIRE r.key IS NOT NULL`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if _, err := d.Query(tc.seed); err != nil {
				t.Fatalf("seed existing data: %v", err)
			}
			before, err := d.Query(`SHOW CONSTRAINTS`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Query(tc.constraint); err == nil || !strings.Contains(err.Error(), "constraint validation during schema creation:") {
				t.Fatalf("CREATE CONSTRAINT error = %v; want schema-creation validation failure", err)
			}
			after, err := d.Query(`SHOW CONSTRAINTS`)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before.Rows, after.Rows) {
				t.Fatalf("rejected CREATE CONSTRAINT changed catalog: before=%#v after=%#v", before.Rows, after.Rows)
			}
		})
	}
}

func TestPointIndexProviderOptionFollowsCypherVersion(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query(`CYPHER 5 CREATE POINT INDEX legacy_point_provider FOR (n:LegacyPointProvider) ON (n.location) OPTIONS {indexProvider: 'point-1.0'}`); err != nil {
		t.Fatalf("CYPHER 5 legacy point provider was rejected: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE POINT INDEX modern_point_provider FOR (n:ModernPointProvider) ON (n.location) OPTIONS {indexProvider: 'point-1.0'}`); err == nil {
		t.Fatal("CYPHER 25 accepted the removed point indexProvider option")
	}
	if _, err := d.QueryParams(`CREATE POINT INDEX default_language_point_provider FOR (n:DefaultLanguagePointProvider) ON (n.location) OPTIONS {indexProvider: 'point-1.0'}`, cypher.Params{cypher.CypherVersionParam: "25"}); err == nil {
		t.Fatal("database-default CYPHER 25 accepted the removed point indexProvider option")
	}
	if _, err := d.Query(`CYPHER 25 CREATE POINT INDEX modern_point_config FOR (n:ModernPointConfig) ON (n.location) OPTIONS {indexConfig: {` + "`spatial.cartesian.min`: [0.0, 0.0]" + `}}`); err != nil {
		t.Fatalf("CYPHER 25 spatial indexConfig was rejected: %v", err)
	}
	shown, err := d.Query(`SHOW POINT INDEXES YIELD name RETURN name ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shown.Rows, [][]any{{"legacy_point_provider"}, {"modern_point_config"}}) {
		t.Fatalf("version-gated point index catalog = %#v", shown.Rows)
	}
}

func TestPointIndexOptionsAcceptMapParameter(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	options := map[string]any{
		"indexProvider": "point-1.0",
		"indexConfig": map[string]any{
			"spatial.cartesian.min": []any{-50, -25},
			"spatial.cartesian.max": []any{50.0, 25.0},
		},
	}
	query := `CREATE POINT INDEX parameterized_place FOR (n:Place) ON (n.location) OPTIONS $pointOptions`
	if _, err := d.QueryParams(query, cypher.Params{"pointOptions": options}); err != nil {
		t.Fatalf("create point index from OPTIONS parameter: %v", err)
	}
	relationshipQuery := `CREATE POINT INDEX parameterized_route FOR ()-[r:ROUTE]-() ON (r.location) OPTIONS $pointOptions`
	if _, err := d.QueryParams(relationshipQuery, cypher.Params{"pointOptions": options}); err != nil {
		t.Fatalf("create relationship point index from OPTIONS parameter: %v", err)
	}
	shown, err := d.Query(`SHOW POINT INDEXES YIELD name, options WHERE name = 'parameterized_place' RETURN name, options`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][0] != "parameterized_place" {
		t.Fatalf("parameterized point index SHOW = %#v, err=%v", shown, err)
	}
	indexOptions, _ := shown.Rows[0][1].(map[string]any)
	config, _ := indexOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(config["spatial.cartesian.min"], []float64{-50, -25}) ||
		!equalIndexCoordinates(config["spatial.cartesian.max"], []float64{50, 25}) {
		t.Fatalf("parameterized point index configuration = %#v", indexOptions)
	}
	if _, err := d.QueryParams(`CREATE POINT INDEX invalid_options FOR (n:Place) ON (n.location) OPTIONS $pointOptions`, cypher.Params{"pointOptions": []any{"not", "a", "map"}}); err == nil {
		t.Fatal("non-map point index OPTIONS parameter was accepted")
	}
	if _, err := d.Query(`CREATE POINT INDEX missing_options_parameter FOR (n:Place) ON (n.location) OPTIONS $missing`); err == nil {
		t.Fatal("missing point index OPTIONS parameter was accepted")
	}
	invalidOptions := []struct {
		name  string
		value any
	}{
		{name: "provider must be a string", value: map[string]any{"indexProvider": 1}},
		{name: "unknown top-level option", value: map[string]any{"unsupported": true}},
		{name: "index config must be a map", value: map[string]any{"indexConfig": []any{"bad"}}},
		{name: "nil index config", value: map[string]any{"indexConfig": map[string]any(nil)}},
		{name: "coordinate config must be a list", value: map[string]any{"indexConfig": map[string]any{"spatial.cartesian.min": 1}}},
		{name: "unsupported coordinate list representation", value: map[string]any{"indexConfig": map[string]any{"spatial.cartesian.min": "0,0"}}},
		{name: "non-numeric coordinate", value: map[string]any{"indexConfig": map[string]any{"spatial.cartesian.min": []any{0, "bad"}}}},
		{name: "nan coordinate", value: map[string]any{"indexConfig": map[string]any{"spatial.cartesian.min": []any{math.NaN(), 0}}}},
		{name: "infinite coordinate", value: map[string]any{"indexConfig": map[string]any{"spatial.cartesian.min": []any{0, math.Inf(1)}}}},
	}
	for _, test := range invalidOptions {
		t.Run(test.name, func(t *testing.T) {
			_, err := d.QueryParams(`CREATE POINT INDEX invalid_parameterized_options FOR (n:InvalidPointOption) ON (n.location) OPTIONS $opts`, cypher.Params{"opts": test.value})
			if err == nil {
				t.Fatalf("invalid point-index options were accepted: %#v", test.value)
			}
		})
	}
	for _, test := range []struct {
		name      string
		literal   string
		parameter string
		params    cypher.Params
		want      string
		wantErr   bool
	}{
		{name: "inline options bypass parameter rendering", literal: "indexProvider: 'point-1.0'", want: "indexProvider: 'point-1.0'"},
		{name: "missing parameter", parameter: "missing", params: cypher.Params{}, wantErr: true},
		{name: "nil map", parameter: "opts", params: cypher.Params{"opts": map[string]any(nil)}, wantErr: true},
		{name: "nil index config", parameter: "opts", params: cypher.Params{"opts": map[string]any{"indexConfig": map[string]any(nil)}}, wantErr: true},
		{name: "unknown option", parameter: "opts", params: cypher.Params{"opts": map[string]any{"unsupported": true}}, wantErr: true},
		{name: "wrong provider type", parameter: "opts", params: cypher.Params{"opts": map[string]any{"indexProvider": 1}}, wantErr: true},
		{name: "wrong config type", parameter: "opts", params: cypher.Params{"opts": map[string]any{"indexConfig": []any{}}}, wantErr: true},
		{name: "wrong coordinate-list type", parameter: "opts", params: cypher.Params{"opts": map[string]any{"indexConfig": map[string]any{"key": "not-a-list"}}}, wantErr: true},
		{name: "wrong coordinate value", parameter: "opts", params: cypher.Params{"opts": map[string]any{"indexConfig": map[string]any{"key": []any{"not-a-number"}}}}, wantErr: true},
	} {
		t.Run("conversion/"+test.name, func(t *testing.T) {
			got, err := pointIndexOptionsArgument(test.literal, test.parameter, test.params)
			if test.wantErr {
				if err == nil {
					t.Fatalf("pointIndexOptionsArgument unexpectedly succeeded: %q", got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("pointIndexOptionsArgument = %q, %v; want %q", got, err, test.want)
			}
		})
	}

	// The input parameter is a Go map with intentionally unstable iteration
	// order. Repeated conversion must yield the same query fragment so schema
	// catalog persistence and query diagnostics are deterministic.
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "float coordinates", value: []float64{1.25, -2.5}},
		{name: "integer widths", value: []any{int8(1), int16(2), int32(3), int64(4), float32(5.5)}},
	} {
		config := map[string]any{
			"spatial.wgs-84.max":    test.value,
			"spatial.cartesian.min": []any{int(-1), float64(-2)},
		}
		options := map[string]any{"indexConfig": config, "indexProvider": "point-1.0"}
		first, err := pointIndexOptionsArgument("", "opts", cypher.Params{"opts": options})
		if err != nil {
			t.Fatalf("convert %s: %v", test.name, err)
		}
		for attempt := 0; attempt < 20; attempt++ {
			again, err := pointIndexOptionsArgument("", "opts", cypher.Params{"opts": options})
			if err != nil || again != first {
				t.Fatalf("%s conversion is not deterministic: first=%q again=%q err=%v", test.name, first, again, err)
			}
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW POINT INDEXES YIELD name, options WHERE name = 'parameterized_route' RETURN name, options`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("reopened parameterized point index = %#v, err=%v", shown, err)
	}
	indexOptions, _ = shown.Rows[0][1].(map[string]any)
	config, _ = indexOptions["indexConfig"].(map[string]any)
	if !equalIndexCoordinates(config["spatial.cartesian.min"], []float64{-50, -25}) {
		t.Fatalf("reopened parameterized point config = %#v", config)
	}
}

func TestFulltextAndVectorIndexOptionsAcceptMapParameters(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fulltextOptions := map[string]any{
		"indexConfig": map[string]any{
			"fulltext.analyzer":              "english",
			"fulltext.eventually_consistent": true,
		},
	}
	if _, err := d.QueryParams(`CREATE FULLTEXT INDEX parameterized_text FOR (n:Article) ON EACH [n.body] OPTIONS $indexOptions`, cypher.Params{"indexOptions": fulltextOptions}); err != nil {
		t.Fatalf("create full-text index with parameter options: %v", err)
	}
	vectorOptions := map[string]any{
		"indexConfig": map[string]any{
			"vector.dimensions":           3,
			"vector.similarity_function":  "euclidean",
			"vector.quantization.enabled": true,
		},
	}
	if _, err := d.QueryParams(`CREATE VECTOR INDEX parameterized_vectors FOR (n:Article) ON (n.embedding) OPTIONS $indexOptions`, cypher.Params{"indexOptions": vectorOptions}); err != nil {
		t.Fatalf("create vector index with parameter options: %v", err)
	}
	fulltext, err := d.Query(`SHOW FULLTEXT INDEXES YIELD name, options RETURN name, options`)
	if err != nil || fulltext.RowCount() != 1 || fulltext.Rows[0][0] != "parameterized_text" {
		t.Fatalf("parameterized full-text index SHOW = %#v, err=%v", fulltext, err)
	}
	textOptions, _ := fulltext.Rows[0][1].(map[string]any)
	textConfig, _ := textOptions["indexConfig"].(map[string]any)
	if textConfig["fulltext.analyzer"] != "english" {
		t.Fatalf("parameterized full-text options = %#v", textOptions)
	}
	if textConfig["fulltext.eventually_consistent"] != true {
		t.Fatalf("SHOW FULLTEXT INDEXES lost fulltext.eventually_consistent: %#v", textOptions)
	}
	if len(d.fulltext) != 1 || d.fulltext[0].Analyzer != "english" || !d.fulltext[0].EventuallyConsistent {
		t.Fatalf("parameterized full-text options were not retained by the index: %#v", d.fulltext)
	}
	vectors, err := d.Query(`SHOW VECTOR INDEXES YIELD name, options RETURN name, options`)
	if err != nil || vectors.RowCount() != 1 || vectors.Rows[0][0] != "parameterized_vectors" {
		t.Fatalf("parameterized vector index SHOW = %#v, err=%v", vectors, err)
	}
	vectorShownOptions, _ := vectors.Rows[0][1].(map[string]any)
	vectorConfig, _ := vectorShownOptions["indexConfig"].(map[string]any)
	if vectorConfig["vector.dimensions"] != int64(3) || vectorConfig["vector.similarity_function"] != "EUCLIDEAN" || vectorConfig["vector.quantization.enabled"] != true {
		t.Fatalf("parameterized vector index options = %#v", vectorShownOptions)
	}
	if _, err := d.QueryParams(`CREATE VECTOR INDEX rejected_options FOR (n:Article) ON (n.embedding) OPTIONS $indexOptions`, cypher.Params{"indexOptions": "not a map"}); err == nil {
		t.Fatal("non-map index OPTIONS parameter was accepted")
	}
}

func TestPointIndexesAcceptEscapedSchemaIdentifiers(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, query := range []string{
		"CREATE POINT INDEX `geo`` index` FOR (`p alias`:`Place Type`) ON (`p alias`.`geo point`)",
		"CREATE POINT INDEX `route point` FOR ()-[`r alias`:`LOCATED AT`]-() ON (`r alias`.`geo point`)",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("create quoted point index (%s): %v", query, err)
		}
	}

	result, err := d.Query(`SHOW POINT INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{"geo` index", []any{"Place Type"}, []any{"geo point"}},
		{"route point", []any{"LOCATED AT"}, []any{"geo point"}},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("quoted point indexes = %#v, want %#v", result.Rows, want)
	}
}

func TestAllIndexKindsAcceptQuotedNamesAndDropThem(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	statements := []struct {
		create string
		drop   string
		name   string
	}{
		{`CREATE RANGE INDEX ` + "`range composite`" + ` FOR (n:Item) ON (n.category, n.createdAt)`, `DROP INDEX ` + "`range composite`", "range composite"},
		{`CREATE RANGE INDEX ` + "`relationship range`" + ` FOR ()-[r:LINKS_TO]-() ON (r.category, r.createdAt)`, `DROP INDEX ` + "`relationship range`", "relationship range"},
		{`CREATE TEXT INDEX ` + "`text index`" + ` FOR (n:Article) ON (n.title)`, `DROP INDEX ` + "`text index`", "text index"},
		{`CREATE TEXT INDEX ` + "`relationship text`" + ` FOR ()-[r:MENTIONS]-() ON (r.title)`, `DROP INDEX ` + "`relationship text`", "relationship text"},
		{`CREATE FULLTEXT INDEX ` + "`fulltext index`" + ` FOR (n:Document) ON EACH [n.title]`, `DROP FULLTEXT INDEX ` + "`fulltext index`", "fulltext index"},
		{`CREATE FULLTEXT INDEX ` + "`relationship fulltext`" + ` FOR ()-[r:REFERENCES]-() ON EACH [r.title]`, `DROP FULLTEXT INDEX ` + "`relationship fulltext`", "relationship fulltext"},
		{`CREATE VECTOR INDEX ` + "`vector index`" + ` FOR (n:Embedding) ON (n.value) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, `DROP VECTOR INDEX ` + "`vector index`", "vector index"},
		{`CREATE VECTOR INDEX ` + "`relationship vector`" + ` FOR ()-[r:EMBEDS]-() ON (r.value) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, `DROP VECTOR INDEX ` + "`relationship vector`", "relationship vector"},
	}
	for _, statement := range statements {
		if _, err := d.Query(statement.create); err != nil {
			t.Fatalf("create index %q: %v", statement.name, err)
		}
	}
	shown, err := d.Query(`SHOW INDEXES YIELD name RETURN name ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []any
	for _, row := range shown.Rows {
		names = append(names, row[0])
	}
	want := []any{"fulltext index", "gql_lookup_node", "gql_lookup_relationship", "range composite", "relationship fulltext", "relationship range", "relationship text", "relationship vector", "text index", "vector index"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("quoted index names = %#v, want %#v", names, want)
	}
	for _, statement := range statements {
		if _, err := d.Query(statement.drop); err != nil {
			t.Fatalf("drop index %q: %v", statement.name, err)
		}
	}
	remaining, err := d.Query(`SHOW INDEXES`)
	if err != nil || remaining.RowCount() != 2 || remaining.Rows[0][4] != "LOOKUP" || remaining.Rows[1][4] != "LOOKUP" {
		t.Fatalf("quoted indexes remain after DROP: %#v, err=%v", remaining, err)
	}
}

func TestParameterizedIndexNamesAcrossIndexKindsPersistAndShow(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []struct {
		query string
		name  string
	}{
		{`CREATE RANGE INDEX $indexName FOR (n:Item) ON (n.category, n.createdAt)`, "range composite / items"},
		{`CREATE POINT INDEX $indexName FOR (n:Place) ON (n.location)`, "point places"},
		{`CREATE TEXT INDEX $indexName FOR (n:Article) ON (n.title)`, "text articles"},
		{`CREATE FULLTEXT INDEX $indexName FOR (n:Document) ON EACH [n.title, n.body]`, "fulltext documents"},
		{`CREATE VECTOR INDEX $indexName FOR (n:Embedding) ON (n.value) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, "vector embeddings"},
	}
	for _, statement := range statements {
		if _, err := d.QueryParams(statement.query, cypher.Params{"indexName": statement.name}); err != nil {
			t.Fatalf("parameterized schema statement %q: %v", statement.query, err)
		}
	}
	for _, params := range []cypher.Params{nil, {"indexName": 42}} {
		if _, err := d.QueryParams(`CREATE INDEX $indexName FOR (n:Bad) ON (n.value)`, params); err == nil {
			t.Fatalf("invalid index name parameter accepted: %#v", params)
		}
	}
	shown, err := d.Query(`SHOW INDEXES YIELD name RETURN name ORDER BY name`)
	want := [][]any{{"fulltext documents"}, {"gql_lookup_node"}, {"gql_lookup_relationship"}, {"point places"}, {"range composite / items"}, {"text articles"}, {"vector embeddings"}}
	if err != nil || !reflect.DeepEqual(shown.Rows, want) {
		t.Fatalf("SHOW INDEXES parameterized names = %#v, err=%v; want %#v", shown.Rows, err, want)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	reopened, err := d.Query(`SHOW INDEXES YIELD name RETURN name ORDER BY name`)
	if err != nil || !reflect.DeepEqual(reopened.Rows, want) {
		t.Fatalf("reopened parameterized indexes = %#v, err=%v; want %#v", reopened.Rows, err, want)
	}
	for _, statement := range []struct {
		query string
		name  string
	}{
		{`DROP INDEX $indexName`, "range composite / items"},
		{`DROP INDEX $indexName`, "point places"},
		{`DROP INDEX $indexName`, "text articles"},
		{`DROP FULLTEXT INDEX $indexName`, "fulltext documents"},
		{`DROP VECTOR INDEX $indexName`, "vector embeddings"},
	} {
		if _, err := d.QueryParams(statement.query, cypher.Params{"indexName": statement.name}); err != nil {
			t.Fatalf("parameterized schema statement %q for %q: %v", statement.query, statement.name, err)
		}
	}
	remaining, err := d.Query(`SHOW INDEXES YIELD name RETURN name ORDER BY name`)
	if err != nil || !reflect.DeepEqual(remaining.Rows, [][]any{{"gql_lookup_node"}, {"gql_lookup_relationship"}}) {
		t.Fatalf("indexes after parameterized drops = %#v, err=%v", remaining.Rows, err)
	}
}

func TestIndexIfNotExistsUsesGlobalNamesAndSchemaIdentity(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		`CREATE RANGE INDEX person_name FOR (n:Person) ON (n.name)`,
		`CREATE RANGE INDEX alternate_person_name IF NOT EXISTS FOR (n:Person) ON (n.name)`,
		`CREATE INDEX person_name IF NOT EXISTS FOR (n:Different) ON (n.value)`,
		`CREATE TEXT INDEX person_name IF NOT EXISTS FOR (n:Other) ON (n.search)`,
		`CREATE CONSTRAINT person_name IF NOT EXISTS FOR (n:Person) REQUIRE n.email IS UNIQUE`,
		`CREATE FULLTEXT INDEX documents FOR (n:Document) ON EACH [n.title, n.body]`,
		`CREATE FULLTEXT INDEX alternate_documents IF NOT EXISTS FOR (n:Document) ON EACH [n.title, n.body]`,
		`CREATE VECTOR INDEX embeddings FOR (n:Document) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
		`CREATE VECTOR INDEX alternate_embeddings IF NOT EXISTS FOR (n:Document) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, query := range []string{
		`CREATE RANGE INDEX duplicate_person_name FOR (n:Person) ON (n.name)`,
		`CREATE TEXT INDEX person_name FOR (n:Other) ON (n.search)`,
		`CREATE FULLTEXT INDEX documents FOR (n:Different) ON EACH [n.title]`,
		`CREATE VECTOR INDEX embeddings FOR (n:Different) ON (n.embedding)`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("schema duplicate without IF NOT EXISTS succeeded: %s", query)
		}
	}
	shown, err := d.Query(`SHOW INDEXES YIELD name, type RETURN name, type ORDER BY name`)
	if err != nil {
		t.Fatalf("show schema indexes: %v", err)
	}
	want := [][]any{
		{"documents", "FULLTEXT"},
		{"embeddings", "VECTOR"},
		{"gql_lookup_node", "LOOKUP"},
		{"gql_lookup_relationship", "LOOKUP"},
		{"person_name", "RANGE"},
	}
	if err != nil || !reflect.DeepEqual(shown.Rows, want) {
		t.Fatalf("IF NOT EXISTS changed the schema catalog: %#v err=%v; want %#v", shown.Rows, err, want)
	}
	constraints, err := d.Query(`SHOW CONSTRAINTS YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("show constraints: %v", err)
	}
	if constraints.RowCount() != 0 {
		t.Fatalf("IF NOT EXISTS cross-kind name collision created a constraint: %#v err=%v", constraints.Rows, err)
	}
}

func TestShowIndexYieldContinuesWithGeneralCypherPipeline(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	empty, err := d.Query(`SHOW CONSTRAINTS YIELD name RETURN name`)
	if err != nil || !reflect.DeepEqual(empty.Columns, []string{"name"}) || empty.RowCount() != 0 {
		t.Fatalf("empty SHOW source RETURN = %#v, err=%v; want an empty name column", empty, err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_name FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatal(err)
	}

	result, err := d.Query(`SHOW RANGE INDEXES YIELD name AS indexName WITH indexName UNWIND [indexName, indexName + "-copy"] AS expanded RETURN expanded ORDER BY expanded`)
	want := [][]any{{"person_name"}, {"person_name-copy"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("general SHOW YIELD pipeline = %#v, err=%v; want %#v", result, err, want)
	}

	wildcard, err := d.Query(`SHOW INDEXES YIELD * WITH name RETURN name`)
	if err != nil || wildcard.RowCount() == 0 {
		t.Fatalf("SHOW INDEXES YIELD * continuation = %#v, err=%v", wildcard, err)
	}
	if _, err := d.Query(`SHOW INDEXES YIELD name CREATE (:Injected {indexName: name})`); err != nil {
		t.Fatalf("SHOW INDEXES write continuation: %v", err)
	}
	if _, err := d.Query(`SHOW INDEXES YIELD name CALL dbms.setConfigValue('db.checkpoint', 'CONTINUOUS') YIELD name RETURN name`); err == nil {
		t.Fatal("unsafe SHOW continuation called a non-read-only procedure")
	}
	created, err := d.Query(`MATCH (n:Injected) RETURN count(n)`)
	if err != nil || len(created.Rows) != 1 || created.Rows[0][0].(int64) == 0 {
		t.Fatalf("authorized SHOW continuation did not mutate graph: %#v, err=%v", created, err)
	}
}

func TestShowUnionSemanticsAndValidation(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	procedures, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name`)
	if err != nil {
		t.Fatal(err)
	}
	functions, err := d.Query(`SHOW FUNCTIONS YIELD name RETURN name`)
	if err != nil {
		t.Fatal(err)
	}
	combined, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name UNION SHOW FUNCTIONS YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("SHOW UNION: %v", err)
	}
	if combined.Columns == nil || !reflect.DeepEqual(combined.Columns, []string{"name"}) {
		t.Fatalf("SHOW UNION columns = %v; want [name]", combined.Columns)
	}
	if combined.RowCount() > procedures.RowCount()+functions.RowCount() {
		t.Fatalf("distinct SHOW UNION has %d rows, more than its %d input rows", combined.RowCount(), procedures.RowCount()+functions.RowCount())
	}
	all, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name UNION ALL SHOW FUNCTIONS YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("SHOW UNION ALL: %v", err)
	}
	if all.RowCount() != procedures.RowCount()+functions.RowCount() {
		t.Fatalf("SHOW UNION ALL has %d rows; want %d", all.RowCount(), procedures.RowCount()+functions.RowCount())
	}
	duplicate, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name UNION ALL SHOW PROCEDURES YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("duplicate SHOW UNION ALL: %v", err)
	}
	if duplicate.RowCount() != 2*procedures.RowCount() {
		t.Fatalf("duplicate SHOW UNION ALL has %d rows; want %d", duplicate.RowCount(), 2*procedures.RowCount())
	}
	distinct, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name UNION SHOW PROCEDURES YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("duplicate SHOW UNION: %v", err)
	}
	if distinct.RowCount() != procedures.RowCount() {
		t.Fatalf("duplicate SHOW UNION has %d rows; want %d", distinct.RowCount(), procedures.RowCount())
	}
	explicitDistinct, err := d.Query(`SHOW PROCEDURES YIELD name RETURN name UNION DISTINCT SHOW PROCEDURES YIELD name RETURN name`)
	if err != nil {
		t.Fatalf("duplicate SHOW UNION DISTINCT: %v", err)
	}
	if explicitDistinct.RowCount() != procedures.RowCount() {
		t.Fatalf("duplicate SHOW UNION DISTINCT has %d rows; want %d", explicitDistinct.RowCount(), procedures.RowCount())
	}

	for _, query := range []string{
		`SHOW PROCEDURES RETURN name UNION SHOW FUNCTIONS YIELD name RETURN name`,
		`SHOW PROCEDURES YIELD * RETURN name UNION SHOW FUNCTIONS YIELD name RETURN name`,
		`SHOW PROCEDURES YIELD name AS procedure UNION SHOW FUNCTIONS YIELD name AS function`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("invalid SHOW UNION was accepted: %s", query)
		}
	}
}

func TestSplitShowUnionIgnoresQuotedAndNestedOperators(t *testing.T) {
	parts, all, found := splitShowUnion(`SHOW PROCEDURES YIELD name RETURN 'UNION ALL' AS name /* UNION SHOW */ UNION ALL SHOW FUNCTIONS YIELD name RETURN name UNION DISTINCT SHOW PROCEDURES YIELD name RETURN name`)
	if !found || len(parts) != 3 || !reflect.DeepEqual(all, []bool{true, false}) {
		t.Fatalf("splitShowUnion = (%#v, %#v, %v)", parts, all, found)
	}
}

func TestShowYieldCanCallSystemReadOnlyProcedures(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	result, err := d.Query(`SHOW DATABASES YIELD name CALL db.ping() YIELD success RETURN name, success`)
	want := [][]any{{"gql", true}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("SHOW DATABASES with db.ping() = %#v, err=%v; want %#v", result, err, want)
	}

	components, err := d.Query(`SHOW DATABASES YIELD name CALL dbms.components() YIELD name AS component, edition RETURN name, component, edition`)
	want = [][]any{{"gql", "gql", "community"}}
	if err != nil || !reflect.DeepEqual(components.Rows, want) {
		t.Fatalf("SHOW DATABASES with dbms.components() = %#v, err=%v; want %#v", components, err, want)
	}
	if _, err := d.Query(`SHOW DATABASES YIELD name CREATE (:ShowCatalogWrite {database: name})`); err != nil {
		t.Fatalf("SHOW DATABASES graph-write continuation: %v", err)
	}
	written, err := d.Query(`MATCH (n:ShowCatalogWrite) RETURN n.database`)
	if err != nil || !reflect.DeepEqual(written.Rows, [][]any{{"gql"}}) {
		t.Fatalf("SHOW DATABASES graph-write result = %#v, err=%v", written, err)
	}
	optional, err := d.Query(`SHOW DATABASES YIELD name OPTIONAL CALL db.ping() YIELD success RETURN name, success`)
	if err != nil || !reflect.DeepEqual(optional.Rows, [][]any{{"gql", true}}) {
		t.Fatalf("SHOW DATABASES OPTIONAL CALL = %#v, err=%v", optional, err)
	}
	union, err := d.Query(`SHOW DATABASES YIELD name RETURN name UNION RETURN name`)
	if err != nil || !reflect.DeepEqual(union.Rows, [][]any{{"gql"}}) {
		t.Fatalf("SHOW DATABASES UNION continuation = %#v, err=%v", union, err)
	}
	if _, err := d.Query(`CREATE VECTOR INDEX show_search FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Doc {name: 'nearest', embedding: [1.0, 0.0]})`); err != nil {
		t.Fatal(err)
	}
	search, err := d.Query(`CYPHER 25 SHOW DATABASES YIELD name MATCH (node:Doc) SEARCH node IN (VECTOR INDEX show_search FOR [1.0, 0.0] LIMIT 1) RETURN name, node.name`)
	if err != nil || !reflect.DeepEqual(search.Rows, [][]any{{"gql", "nearest"}}) {
		t.Fatalf("SHOW DATABASES SEARCH continuation = %#v, err=%v", search, err)
	}

	for _, query := range []string{
		`SHOW DATABASES YIELD name CALL dbms.setConfigValue('db.checkpoint', 'CONTINUOUS') YIELD name RETURN name`,
		`SHOW DATABASES YIELD name CALL dbms.cluster.routing.getRoutingTable({}) YIELD ttl RETURN name`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("unsafe or non-system procedure accepted after SHOW YIELD: %s", query)
		}
	}
}

func equalIndexCoordinates(value any, expected []float64) bool {
	switch coordinates := value.(type) {
	case []float64:
		return reflect.DeepEqual(coordinates, expected)
	case []any:
		if len(coordinates) != len(expected) {
			return false
		}
		for i, value := range coordinates {
			number, ok := value.(float64)
			if !ok || number != expected[i] {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func TestShowDatabasesReportsSingleOnlineDatabase(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW DATABASES`)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "gql" || res.Rows[0][8] != "online" {
		t.Fatalf("SHOW DATABASES mismatch: result=%+v err=%v", res, err)
	}
	filtered, err := d.Query("SHOW DATABASES YIELD name WHERE name = 'gql' RETURN name ORDER BY name")
	if err != nil || filtered.RowCount() != 1 || filtered.Columns[0] != "name" || filtered.Rows[0][0] != "gql" {
		t.Fatalf("SHOW DATABASES projection mismatch: result=%+v err=%v", filtered, err)
	}
}

func TestShowTransactionsExposesNeo4jShapedCatalog(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW TRANSACTIONS`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime"}
	if !reflect.DeepEqual(res.Columns, want) || res.RowCount() != 0 {
		t.Fatalf("SHOW TRANSACTIONS = columns=%v rows=%v, want empty catalog with Neo4j columns", res.Columns, res.Rows)
	}
	filtered, err := d.Query(`SHOW TRANSACTIONS YIELD database, status RETURN database, status ORDER BY database`)
	if err != nil || !reflect.DeepEqual(filtered.Columns, []string{"database", "status"}) || filtered.RowCount() != 0 {
		t.Fatalf("SHOW TRANSACTIONS projection = %#v err=%v", filtered, err)
	}
}

func TestShowTransactionsCanYieldTransactionMetadata(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	want := map[string]any{"application": "compatibility-test", "attempt": int64(3)}
	result, err := d.QueryParams(`SHOW TRANSACTIONS YIELD metaData RETURN metaData`, cypher.Params{
		"__gql.connection": map[string]any{
			"database":     "gql",
			"connectionId": "bolt-metadata",
			"connectTime":  "2026-01-01T00:00:00Z",
			"metaData":     want,
		},
	})
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], want) {
		t.Fatalf("SHOW TRANSACTIONS metaData = %#v, err=%v; want %#v", result, err, want)
	}
}

func TestShowTransactionsFiltersByTransactionID(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	params := cypher.Params{
		"__gql.connections": []map[string]any{
			{
				"database":     "gql",
				"connectionId": "bolt-peer",
				"connectTime":  "2026-01-01T00:00:00Z",
			},
			{
				"database":     "gql",
				"connectionId": "bolt-other",
				"connectTime":  "2026-01-01T00:00:00Z",
			},
		},
		"__gql.transactionIDs": []string{"gql-transaction-bolt-peer"},
	}
	res := d.showTransactions(params)
	if res.RowCount() != 1 || res.Rows[0][1] != "gql-transaction-bolt-peer" {
		t.Fatalf("filtered SHOW TRANSACTIONS = %#v", res)
	}
}

func TestStatsGraphCountsExposeSchemaCatalog(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query("CREATE INDEX stats_name FOR (n:Stats) ON (n.name)"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE CONSTRAINT stats_email FOR (n:Stats) REQUIRE n.email IS UNIQUE"); err != nil {
		t.Fatal(err)
	}
	res, err := d.Query("CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data")
	if err != nil || res.RowCount() != 1 {
		t.Fatalf("graph stats result=%#v err=%v", res, err)
	}
	data := res.Rows[0][0].(map[string]any)
	indexes := data["indexes"].([]any)
	constraints := data["constraints"].([]any)
	if len(indexes) < 3 { // two token lookups plus the explicit range indexes
		t.Fatalf("graph stats indexes=%#v", indexes)
	}
	for _, raw := range indexes {
		index := raw.(map[string]any)
		if index["indexType"] == "LOOKUP" {
			if _, ok := index["properties"].([]any); !ok {
				t.Fatalf("lookup index properties should be an empty list: %#v", index)
			}
			if index["labels"] == nil && index["relationshipTypes"] == nil {
				t.Fatalf("lookup index schema names missing: %#v", index)
			}
		}
	}
	if len(constraints) != 1 {
		t.Fatalf("graph stats constraints=%#v", constraints)
	}
	constraint := constraints[0].(map[string]any)
	if constraint["label"] != "Stats" || constraint["properties"].([]any)[0] != "email" {
		t.Fatalf("graph stats constraint=%#v", constraint)
	}
}

func TestDatabaseInfoIsPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.Query("CALL db.info()")
	if err != nil || first.RowCount() != 1 {
		t.Fatalf("db.info initial result=%+v err=%v", first, err)
	}
	id, date := first.Rows[0][0], first.Rows[0][2]
	if id == "" || date == "" {
		t.Fatalf("db.info missing metadata: %+v", first.Rows[0])
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	second, err := d.Query("CALL db.info()")
	if err != nil || second.Rows[0][0] != id || second.Rows[0][2] != date {
		t.Fatalf("db.info did not persist: first=%+v second=%+v err=%v", first.Rows[0], second.Rows, err)
	}
}

func TestShowProceduresUsesLiveRegistry(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW PROCEDURES YIELD *`)
	if err != nil || res.RowCount() == 0 {
		t.Fatalf("SHOW PROCEDURES should list built-ins: result=%+v err=%v", res, err)
	}
	if len(res.Columns) != 13 || !reflect.DeepEqual(res.Columns[8:10], []string{"rolesExecution", "rolesBoostedExecution"}) {
		t.Fatalf("SHOW PROCEDURES role metadata columns = %v", res.Columns)
	}
	found := false
	foundVectorIndexCreator := false
	foundTypedMetadata := false
	foundCordonServer := false
	foundUncordonServer := false
	foundAutoEnableFreeServers := false
	foundReallocateNumberOfDatabases := false
	foundReallocateDatabase := false
	foundDeallocateNumberOfDatabases := false
	foundDeallocateDatabase := false
	foundDeallocateDatabases := false
	for _, row := range res.Rows {
		if row[0] == "db.index.vector.createNodeIndex" {
			arguments, argsOK := row[5].([]any)
			if row[2] != "SCHEMA" || row[7] != false || !argsOK || len(arguments) != 5 || arguments[3].(map[string]any)["name"] != "vectorDimension" || row[10] != true || row[11] != "CREATE VECTOR INDEX" {
				t.Fatalf("vector index creator procedure metadata = %#v", row)
			}
			foundVectorIndexCreator = true
		}
		if row[0] == "db.labels" {
			if row[4] != "db.labels() :: (label :: STRING)" || row[1] != "List all labels attached to nodes within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those labels." || row[2] != "READ" {
				t.Fatalf("db.labels signature mismatch: %v", row)
			}
			if row[3] != true || row[7] != false {
				t.Fatalf("db.labels administrative metadata mismatch: %v", row)
			}
			if options, ok := row[12].(map[string]any); !ok || options["deprecated"] != false {
				t.Fatalf("db.labels options mismatch: %v", row)
			}
			if arguments, ok := row[5].([]any); !ok || len(arguments) != 0 {
				t.Fatalf("db.labels argument metadata = %#v", row[5])
			}
			if returns, ok := row[6].([]any); !ok || len(returns) != 1 || returns[0].(map[string]any)["type"] != "STRING" {
				t.Fatalf("db.labels return metadata = %#v", row[6])
			}
			if row[10] != false || row[11] != nil {
				t.Fatalf("db.labels deprecation metadata = %#v / %#v", row[10], row[11])
			}
			found = true
		}
		if row[0] == "db.createNode" {
			arguments, ok := row[5].([]any)
			if !ok || len(arguments) != 2 || arguments[0].(map[string]any)["name"] != "label" {
				t.Fatalf("db.createNode argument metadata = %#v", row[5])
			}
			foundTypedMetadata = true
		}
		if row[0] == "dbms.cluster.cordonServer" {
			arguments, ok := row[5].([]any)
			if row[2] != "DBMS" || row[7] != true || !ok || len(arguments) != 1 || arguments[0].(map[string]any)["name"] != "server" {
				t.Fatalf("cordonServer procedure metadata = %#v", row)
			}
			foundCordonServer = true
		}
		if row[0] == "dbms.cluster.uncordonServer" {
			arguments, ok := row[5].([]any)
			if row[2] != "DBMS" || row[7] != true || !ok || len(arguments) != 1 || arguments[0].(map[string]any)["name"] != "server" {
				t.Fatalf("uncordonServer procedure metadata = %#v", row)
			}
			foundUncordonServer = true
		}
		if row[0] == "dbms.cluster.setAutomaticallyEnableFreeServers" {
			arguments, ok := row[5].([]any)
			if row[2] != "DBMS" || row[7] != true || !ok || len(arguments) != 1 || arguments[0].(map[string]any)["name"] != "autoEnable" || arguments[0].(map[string]any)["type"] != "BOOLEAN" {
				t.Fatalf("setAutomaticallyEnableFreeServers procedure metadata = %#v", row)
			}
			foundAutoEnableFreeServers = true
		}
		if row[0] == "dbms.cluster.reallocateNumberOfDatabases" {
			arguments, argsOK := row[5].([]any)
			returns, returnsOK := row[6].([]any)
			if row[2] != "WRITE" || row[7] != true || !argsOK || len(arguments) != 2 || !returnsOK || len(returns) != 6 {
				t.Fatalf("reallocateNumberOfDatabases procedure metadata = %#v", row)
			}
			if arguments[0].(map[string]any)["name"] != "number" || arguments[0].(map[string]any)["type"] != "INTEGER" || arguments[1].(map[string]any)["name"] != "dryrun" || arguments[1].(map[string]any)["default"] != "DefaultParameterValue{value=false, type=BOOLEAN}" {
				t.Fatalf("reallocateNumberOfDatabases argument metadata = %#v", arguments)
			}
			foundReallocateNumberOfDatabases = true
		}
		if row[0] == "dbms.cluster.reallocateDatabase" {
			arguments, argsOK := row[5].([]any)
			returns, returnsOK := row[6].([]any)
			if row[2] != "WRITE" || row[7] != true || !argsOK || len(arguments) != 2 || !returnsOK || len(returns) != 6 {
				t.Fatalf("reallocateDatabase procedure metadata = %#v", row)
			}
			if arguments[0].(map[string]any)["name"] != "database" || arguments[0].(map[string]any)["type"] != "STRING" || arguments[1].(map[string]any)["name"] != "dryrun" || arguments[1].(map[string]any)["default"] != "DefaultParameterValue{value=false, type=BOOLEAN}" {
				t.Fatalf("reallocateDatabase argument metadata = %#v", arguments)
			}
			foundReallocateDatabase = true
		}
		if row[0] == "dbms.cluster.deallocateNumberOfDatabases" {
			arguments, argsOK := row[5].([]any)
			returns, returnsOK := row[6].([]any)
			if row[2] != "WRITE" || row[7] != true || !argsOK || len(arguments) != 3 || !returnsOK || len(returns) != 6 {
				t.Fatalf("deallocateNumberOfDatabases procedure metadata = %#v", row)
			}
			if arguments[0].(map[string]any)["name"] != "server" || arguments[1].(map[string]any)["type"] != "INTEGER" || arguments[2].(map[string]any)["name"] != "dryrun" || arguments[2].(map[string]any)["default"] != "DefaultParameterValue{value=false, type=BOOLEAN}" {
				t.Fatalf("deallocateNumberOfDatabases argument metadata = %#v", arguments)
			}
			foundDeallocateNumberOfDatabases = true
		}
		if row[0] == "dbms.cluster.deallocateDatabaseFromServer" {
			arguments, argsOK := row[5].([]any)
			returns, returnsOK := row[6].([]any)
			if row[2] != "WRITE" || row[7] != true || !argsOK || len(arguments) != 3 || !returnsOK || len(returns) != 6 {
				t.Fatalf("deallocateDatabaseFromServer procedure metadata = %#v", row)
			}
			optional := arguments[2].(map[string]any)
			if optional["name"] != "dryrun" || optional["default"] != "DefaultParameterValue{value=false, type=BOOLEAN}" {
				t.Fatalf("deallocateDatabaseFromServer optional argument metadata = %#v", optional)
			}
			foundDeallocateDatabase = true
		}
		if row[0] == "dbms.cluster.deallocateDatabaseFromServers" {
			arguments, argsOK := row[5].([]any)
			returns, returnsOK := row[6].([]any)
			if row[2] != "WRITE" || row[7] != true || !argsOK || len(arguments) != 3 || !returnsOK || len(returns) != 6 {
				t.Fatalf("deallocateDatabaseFromServers procedure metadata = %#v", row)
			}
			if arguments[0].(map[string]any)["type"] != "LIST<STRING>" || arguments[1].(map[string]any)["type"] != "STRING" {
				t.Fatalf("deallocateDatabaseFromServers argument types = %#v", arguments)
			}
			optional := arguments[2].(map[string]any)
			if optional["name"] != "dryrun" || optional["default"] != "DefaultParameterValue{value=false, type=BOOLEAN}" {
				t.Fatalf("deallocateDatabaseFromServers optional argument metadata = %#v", optional)
			}
			foundDeallocateDatabases = true
		}
	}
	if !found {
		t.Fatal("SHOW PROCEDURES missing db.labels")
	}
	if !foundVectorIndexCreator {
		t.Fatal("SHOW PROCEDURES missing db.index.vector.createNodeIndex")
	}
	if !foundTypedMetadata {
		t.Fatal("SHOW PROCEDURES missing typed argument metadata for db.createNode")
	}
	if !foundCordonServer {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.cordonServer")
	}
	if !foundUncordonServer {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.uncordonServer")
	}
	if !foundAutoEnableFreeServers {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.setAutomaticallyEnableFreeServers")
	}
	if !foundReallocateNumberOfDatabases {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.reallocateNumberOfDatabases")
	}
	if !foundReallocateDatabase {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.reallocateDatabase")
	}
	if !foundDeallocateNumberOfDatabases {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.deallocateNumberOfDatabases")
	}
	if !foundDeallocateDatabase {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.deallocateDatabaseFromServer")
	}
	if !foundDeallocateDatabases {
		t.Fatal("SHOW PROCEDURES missing dbms.cluster.deallocateDatabaseFromServers")
	}
	executable, err := d.Query("SHOW PROCEDURES EXECUTABLE BY CURRENT USER YIELD name, rolesExecution RETURN name, rolesExecution")
	if err != nil || executable.RowCount() != res.RowCount() || executable.Rows[0][1] != nil {
		t.Fatalf("SHOW PROCEDURES EXECUTABLE BY CURRENT USER = %#v, err=%v", executable, err)
	}
	userDefined, err := d.Query("SHOW USER DEFINED PROCEDURES EXECUTABLE BY CURRENT USER")
	if err != nil || userDefined.RowCount() != 0 {
		t.Fatalf("SHOW USER DEFINED PROCEDURES EXECUTABLE BY CURRENT USER = %#v, err=%v", userDefined, err)
	}
	filtered, err := d.Query("SHOW PROCEDURES YIELD name WHERE name IN ['db.ping', 'db.labels'] RETURN name ORDER BY name")
	if err != nil || filtered.RowCount() != 2 || filtered.Rows[0][0] != "db.labels" || filtered.Rows[1][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES projection mismatch: result=%+v err=%v", filtered, err)
	}
	aliased, err := d.Query("SHOW PROCEDURES YIELD name AS procedureName WHERE name = 'db.ping' RETURN procedureName")
	if err != nil || aliased.RowCount() != 1 || aliased.Rows[0][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES alias mismatch: result=%+v err=%v", aliased, err)
	}
	composedWhere, err := d.Query("SHOW PROCEDURES YIELD name AS procedureName WHERE procedureName STARTS WITH 'db.' AND name <> 'db.labels' AND procedureName = 'db.ping' RETURN procedureName")
	if err != nil || composedWhere.RowCount() != 1 || composedWhere.Rows[0][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES Cypher WHERE mismatch: result=%+v err=%v", composedWhere, err)
	}
	if _, err := d.Query("SHOW TRANSACTIONS YIELD transactionId WHERE unknownColumn = 'x' RETURN transactionId"); err == nil {
		t.Fatal("SHOW WHERE accepted an unknown variable")
	}
	withoutReturn, err := d.Query("SHOW PROCEDURES YIELD name WHERE name = 'db.ping'")
	if err != nil || withoutReturn.RowCount() != 1 || withoutReturn.Columns[0] != "name" || withoutReturn.Rows[0][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES YIELD-only mismatch: result=%+v err=%v", withoutReturn, err)
	}
	if _, err := d.Query("CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE INDEX person_name FOR (p:Person) ON (p.name)"); err != nil {
		t.Fatal(err)
	}
	indexes, err := d.Query("SHOW INDEXES YIELD name WHERE name = 'person_name' RETURN name")
	if err != nil || indexes.RowCount() != 1 || indexes.Rows[0][0] != "person_name" {
		t.Fatalf("SHOW INDEXES projection mismatch: result=%+v err=%v", indexes, err)
	}
	constraints, err := d.Query("SHOW CONSTRAINTS YIELD name WHERE name = 'person_email' RETURN name")
	if err != nil || constraints.RowCount() != 1 || constraints.Rows[0][0] != "person_email" {
		t.Fatalf("SHOW CONSTRAINTS projection mismatch: result=%+v err=%v", constraints, err)
	}
}

func TestEntityListInWithClauseIsNotParsedAsVectorIndexFilter(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "with-entity-list.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: 'Ada'})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`MATCH (n:Person) WITH [n, null] AS candidates WITH candidates[0] AS selected RETURN selected.name`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("entity list projected through WITH = %#v, err=%v; want [[Ada]]", result, err)
	}
}

func TestFulltextAndVectorIndexDDLBindProcedures(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs IF NOT EXISTS FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX all_docs FOR (n:Doc|Article) ON EACH [n.title]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX whitespace_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'whitespace'}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX english_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'english'}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX rel_docs FOR ()-[r:KNOWS|LIKES]-() ON EACH [r.note]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX eventual_docs FOR (n:Doc) ON EACH [n.body] OPTIONS {indexConfig: {'fulltext.eventually_consistent': true}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) WITH [n.title, n.body] OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'euclidean', 'vector.quantization.enabled': true, 'vector.hnsw.m': 16, 'vector.hnsw.ef_construction': 200}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX embeddings IF NOT EXISTS FOR (n:Doc) ON (n.embedding) WITH [n.title, n.body] OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'euclidean', 'vector.quantization.enabled': true, 'vector.hnsw.m': 16, 'vector.hnsw.ef_construction': 200}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX rel_embeddings FOR ()-[r:KNOWS]-() ON (r.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var eventualIndexPersisted bool
	for _, index := range d.fulltext {
		if index.Name == "eventual_docs" {
			eventualIndexPersisted = index.EventuallyConsistent
		}
	}
	if !eventualIndexPersisted {
		t.Fatal("full-text eventual consistency setting was not persisted after reopen")
	}
	if len(d.vector) == 0 || !reflect.DeepEqual(d.vector[0].FilterProperties, []string{"title", "body"}) {
		t.Fatalf("vector filter properties were not persisted: %+v", d.vector)
	}
	indexes, err := d.Query(`SHOW INDEXES YIELD *`)
	if err != nil {
		t.Fatal(err)
	}
	var vectorOptions map[string]any
	for _, row := range indexes.Rows {
		if row[1] == "embeddings" {
			vectorOptions = row[13].(map[string]any)["indexConfig"].(map[string]any)
		}
	}
	if vectorOptions["vector.quantization.enabled"] != true || vectorOptions["vector.hnsw.m"] != int64(16) || vectorOptions["vector.hnsw.ef_construction"] != int64(200) {
		t.Fatalf("vector options were not persisted: %v", vectorOptions)
	}
	fulltextOnly, err := d.Query(`SHOW FULLTEXT INDEXES`)
	if err != nil || fulltextOnly.RowCount() != 6 {
		t.Fatalf("SHOW FULLTEXT INDEXES mismatch: rows=%d err=%v", fulltextOnly.RowCount(), err)
	}
	vectorOnly, err := d.Query(`SHOW VECTOR INDEXES`)
	if err != nil || vectorOnly.RowCount() != 2 {
		t.Fatalf("SHOW VECTOR INDEXES mismatch: rows=%d err=%v", vectorOnly.RowCount(), err)
	}
	var eventualOptions map[string]any
	for _, row := range indexes.Rows {
		if row[1] == "eventual_docs" {
			eventualOptions = row[13].(map[string]any)["indexConfig"].(map[string]any)
		}
	}
	if eventualOptions["fulltext.eventually_consistent"] != true {
		t.Fatalf("SHOW INDEXES lost fulltext.eventually_consistent: %v", eventualOptions)
	}
	var relationshipVectorRow []any
	for _, row := range indexes.Rows {
		if row[1] == "rel_embeddings" {
			relationshipVectorRow = row
		}
	}
	if len(relationshipVectorRow) == 0 || relationshipVectorRow[5] != "RELATIONSHIP" || fmt.Sprint(relationshipVectorRow[6]) != "[KNOWS]" {
		t.Fatalf("relationship vector index metadata mismatch: %v", relationshipVectorRow)
	}
	if _, err := d.Query(`CREATE (:Doc {title: "Graph search", body: "fast", embedding: [1.0, 0.0]})`); err != nil {
		t.Fatal(err)
	}
	filtered, err := d.Query(`CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX embeddings FOR [1.0, 0.0] WHERE n.title = "Graph search" LIMIT 1) RETURN n.title`)
	if err != nil || filtered.RowCount() != 1 || filtered.Rows[0][0] != "Graph search" {
		t.Fatalf("vector SEARCH WITH property filter failed: result=%+v err=%v", filtered, err)
	}
	if _, err := d.Query(`CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX embeddings FOR [1.0, 0.0] WHERE n.unindexed = true LIMIT 1) RETURN n.title`); err == nil || !strings.Contains(err.Error(), "not stored in vector index") {
		t.Fatalf("vector SEARCH accepted a filter property absent from the index: %v", err)
	}
	if _, err := d.Query(`CREATE (:Article {title: "Graph article"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Doc)-[:KNOWS {note: "Graph edge", embedding: [1.0, 0.0]}]->(:Doc)`); err != nil {
		t.Fatal(err)
	}
	text, err := d.Query(`CALL db.index.fulltext.queryNodes("docs", "graph") YIELD node RETURN node.title AS title`)
	if err != nil || text.RowCount() != 1 || text.Rows[0][0] != "Graph search" {
		t.Fatalf("fulltext binding mismatch: result=%+v err=%v", text, err)
	}
	multi, err := d.Query(`CALL db.index.fulltext.queryNodes("all_docs", "article") YIELD node RETURN node.title AS title`)
	if err != nil || multi.RowCount() != 1 || multi.Rows[0][0] != "Graph article" {
		t.Fatalf("multi-label fulltext binding mismatch: result=%+v err=%v", multi, err)
	}
	rels, err := d.Query(`CALL db.index.fulltext.queryRelationships("rel_docs", "graph") YIELD relationship RETURN relationship.note AS note`)
	if err != nil || rels.RowCount() != 1 || rels.Rows[0][0] != "Graph edge" {
		t.Fatalf("relationship fulltext binding mismatch: result=%+v err=%v", rels, err)
	}
	analyzers, err := d.Query(`CALL db.index.fulltext.listAvailableAnalyzers() YIELD analyzer RETURN analyzer`)
	if err != nil || analyzers.RowCount() != 45 {
		t.Fatalf("fulltext analyzer catalog mismatch: rows=%d err=%v", analyzers.RowCount(), err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX bad_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'not-an-analyzer'}}"); err == nil {
		t.Fatal("unknown fulltext analyzer accepted")
	}
	vector, err := d.Query(`CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0]) YIELD node RETURN node.title AS title`)
	if err != nil || vector.RowCount() != 1 || vector.Rows[0][0] != "Graph search" {
		t.Fatalf("vector binding mismatch: result=%+v err=%v", vector, err)
	}
	if _, err := d.Query(`CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0, 0.0]) YIELD node RETURN node`); err == nil {
		t.Fatal("vector dimension mismatch should fail")
	}
	relVector, err := d.Query(`CALL db.index.vector.queryRelationships("rel_embeddings", 1, [1.0, 0.0]) YIELD relationship RETURN relationship.note AS note`)
	if err != nil || relVector.RowCount() != 1 || relVector.Rows[0][0] != "Graph edge" {
		t.Fatalf("relationship vector binding mismatch: result=%+v err=%v", relVector, err)
	}
	if _, err := d.Query(`DROP INDEX docs`); err != nil {
		t.Fatalf("generic DROP INDEX should remove a full-text index: %v", err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX docs IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX all_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX whitespace_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX english_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX rel_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX embeddings`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP VECTOR INDEX embeddings IF EXISTS`); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyVectorIndexCreationProcedurePersistsSchema(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`RETURN 1`); err != nil {
		t.Fatalf("unrelated query was intercepted as a schema procedure: %v", err)
	}
	if _, err := d.Query(`RETURN 1 AS value UNION RETURN 2 AS value`); err != nil {
		t.Fatalf("unrelated UNION query was intercepted as a schema procedure: %v", err)
	}
	result, err := d.QueryParams(
		`CALL db.index.vector.createNodeIndex($index, $label, $property, $dimensions, $similarity)`,
		cypher.Params{"index": "legacy_vectors", "label": "Document", "property": "embedding", "dimensions": int64(3), "similarity": "EUCLIDEAN"},
	)
	if err != nil || result.RowCount() != 0 {
		t.Fatalf("legacy vector index creation = %+v, err=%v", result, err)
	}
	if _, err := d.Query(`CREATE (:Document {embedding: [1.0, 0.0, 0.0]})`); err != nil {
		t.Fatal(err)
	}
	neighbors, err := d.Query(`CALL db.index.vector.queryNodes('legacy_vectors', 1, [1.0, 0.0, 0.0]) YIELD node RETURN labels(node)`)
	if err != nil || neighbors.RowCount() != 1 {
		t.Fatalf("legacy-created vector index not queryable: %+v, err=%v", neighbors, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	indexes, err := d.Query(`SHOW VECTOR INDEXES YIELD name RETURN name`)
	if err != nil || indexes.RowCount() != 1 || indexes.Rows[0][0] != "legacy_vectors" {
		t.Fatalf("legacy vector index was not persisted: %+v, err=%v", indexes, err)
	}
	configRows, err := d.Query(`SHOW VECTOR INDEXES YIELD name, options RETURN name, options`)
	if err != nil || configRows.RowCount() != 1 {
		t.Fatalf("legacy vector index configuration = %+v, err=%v", configRows, err)
	}
	indexOptions := configRows.Rows[0][1].(map[string]any)["indexConfig"].(map[string]any)
	if indexOptions["vector.dimensions"] != int64(3) || indexOptions["vector.similarity_function"] != "EUCLIDEAN" {
		t.Fatalf("legacy vector index options = %#v", indexOptions)
	}
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CALL db.index.vector.createNodeIndex('read_only', 'Document', 'embedding', 3, 'cosine')`); err == nil {
		t.Fatal("read-only database accepted legacy vector index creation")
	}
	if err := d.SetReadOnly(false); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query  string
		params cypher.Params
	}{
		{`CALL db.index.vector.createNodeIndex('bad_dimension', 'Document', 'embedding', 0, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_dimension_type', 'Document', 'embedding', '3', 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_similarity', 'Document', 'embedding', 3, 'dot')`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_similarity_type', 'Document', 'embedding', 3, 1)`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_name', '', 'embedding', 3, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_name_type', 1, 'embedding', 3, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex('bad_property_type', 'Document', 1, 3, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex($index, 'Document', 'embedding', 3, 'cosine')`, cypher.Params{}},
		{`CALL db.index.vector.createNodeIndex(1 / 0, 'Document', 'embedding', 3, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex(name, 'Document', 'embedding', 3, 'cosine')`, nil},
		{`CALL db.index.vector.createNodeIndex('wrong_arity', 'Document', 'embedding', 3)`, nil},
		{`CALL db.index.vector.createNodeIndex('yielded', 'Document', 'embedding', 3, 'cosine') YIELD node`, nil},
		{`CALL db.index.vector.createNodeIndex(`, nil},
		{`CALL db.index.vector.createNodeIndex('in_query', 'Document', 'embedding', 3, 'cosine') RETURN 1`, nil},
		{`CALL db.index.vector.createNodeIndex('legacy_vectors', 'Document', 'embedding', 3, 'euclidean')`, nil},
	} {
		if _, err := d.QueryParams(test.query, test.params); err == nil {
			t.Errorf("expected invalid legacy vector creation to fail: %s", test.query)
		}
	}
}

func TestRelationshipVectorIndexSupportsMultipleTypesAndPersists(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	statement := `CREATE VECTOR INDEX multi_relation_vectors FOR ()-[r:KNOWS|LIKES]-() ON (r.embedding) WITH [r.note] OPTIONS {indexConfig: {'vector.dimensions': 2}}`
	if _, err := d.Query(statement); err != nil {
		t.Fatalf("create multi-type relationship vector index: %v", err)
	}
	if len(d.vector) != 1 || !reflect.DeepEqual(d.vector[0].RelationshipTypes, []string{"KNOWS", "LIKES"}) || !reflect.DeepEqual(d.vector[0].FilterProperties, []string{"note"}) {
		t.Fatalf("multi-type relationship vector index catalog = %#v", d.vector)
	}
	for _, query := range []string{
		`CREATE ()-[:KNOWS {embedding: [1.0, 0.0], note: "known"}]->()`,
		`CREATE ()-[:LIKES {embedding: [0.9, 0.1], note: "liked"}]->()`,
		`CREATE ()-[:DISLIKES {embedding: [1.0, 0.0], note: "excluded"}]->()`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("seed relationship-vector data with %q: %v", query, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err := d.Query(`SHOW VECTOR INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
	if err != nil || shown.RowCount() != 1 || !reflect.DeepEqual(shown.Rows[0], []any{"multi_relation_vectors", []any{"KNOWS", "LIKES"}, []any{"embedding", "note"}}) {
		t.Fatalf("persisted multi-type relationship vector metadata = %#v, err=%v", shown, err)
	}
	result, err := d.Query(`CALL db.index.vector.queryRelationships("multi_relation_vectors", 10, [1.0, 0.0]) YIELD relationship RETURN type(relationship), relationship.note ORDER BY relationship.note`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"KNOWS", "known"}, {"LIKES", "liked"}}) {
		t.Fatalf("multi-type relationship vector search = %#v, err=%v", result, err)
	}
}

func TestNodeVectorIndexSupportsMultipleLabelsPersistsAndSearches(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	statement := `CYPHER 25 CREATE VECTOR INDEX multi_label_vectors FOR (n:Movie|Actor) ON (n.embedding) WITH [n.title, n.year] OPTIONS {indexConfig: {'vector.dimensions': 2}}`
	if _, err := d.Query(statement); err != nil {
		t.Fatalf("create multi-label vector index: %v", err)
	}
	if len(d.vector) != 1 || !reflect.DeepEqual(d.vector[0].Labels, []string{"Movie", "Actor"}) || !reflect.DeepEqual(d.vector[0].FilterProperties, []string{"title", "year"}) {
		t.Fatalf("multi-label vector index catalog = %#v", d.vector)
	}
	for _, query := range []string{
		`CREATE VECTOR INDEX implicit_cypher5 FOR (n:Movie|Actor) ON (n.embedding)`,
		`CYPHER 5 CREATE VECTOR INDEX explicit_cypher5 FOR (n:Movie|Actor) ON (n.embedding)`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("multi-label vector index accepted outside Cypher 25: %s", query)
		}
	}
	for _, query := range []string{
		`CREATE (:Movie {embedding: [1.0, 0.0], title: "movie", year: 2020})`,
		`CREATE (:Actor {embedding: [0.9, 0.1], title: "actor", year: 2021})`,
		`CREATE (:Other {embedding: [1.0, 0.0], title: "excluded", year: 2022})`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("seed multi-label vector index with %q: %v", query, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err := d.Query(`SHOW VECTOR INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`)
	if err != nil || shown.RowCount() != 1 || !reflect.DeepEqual(shown.Rows[0], []any{"multi_label_vectors", []any{"Movie", "Actor"}, []any{"embedding", "title", "year"}}) {
		t.Fatalf("persisted multi-label vector metadata = %#v, err=%v", shown, err)
	}
	result, err := d.Query(`CALL db.index.vector.queryNodes("multi_label_vectors", 10, [1.0, 0.0]) YIELD node RETURN node.title ORDER BY node.title`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"actor"}, {"movie"}}) {
		t.Fatalf("multi-label vector search = %#v, err=%v", result, err)
	}
}

func TestVectorIndexRejectsInvalidAdvancedOptions(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		`CREATE VECTOR INDEX bad_m FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.m': 0}}`,
		`CREATE VECTOR INDEX bad_m_upper FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.m': 513}}`,
		`CREATE VECTOR INDEX bad_ef FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.ef_construction': 0}}`,
		`CREATE VECTOR INDEX bad_ef_upper FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.ef_construction': 3201}}`,
		`CREATE VECTOR INDEX bad_dimensions_zero FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 0}}`,
		`CREATE VECTOR INDEX bad_dimensions_negative FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': -1}}`,
		`CREATE VECTOR INDEX bad_dimensions_upper FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 4097}}`,
		`CREATE VECTOR INDEX bad_expansion_upper FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.default_search_expansion_factor': 10000.1}}`,
		`CREATE VECTOR INDEX bad_expansion_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.default_search_expansion_factor': '10'}}`,
		`CREATE VECTOR INDEX bad_dimensions_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': '2'}}`,
		`CREATE VECTOR INDEX bad_hnsw_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.m': 16.5}}`,
		`CREATE VECTOR INDEX unknown_setting FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.unknown': 16}}`,
		`CREATE VECTOR INDEX malformed_quantization FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.quantization.enabled': 1}}`,
		`CREATE VECTOR INDEX bad_binding FOR (n:Doc) ON (n.embedding) WITH [m.title]`,
		`CREATE VECTOR INDEX duplicate_property FOR (n:Doc) ON (n.embedding) WITH [n.title, n.title]`,
		`CREATE VECTOR INDEX vector_as_filter FOR (n:Doc) ON (n.embedding) WITH [n.embedding]`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("invalid vector option accepted: %s", query)
		}
	}
}

func TestVectorIndexConfigurationAcceptsDocumentedBounds(t *testing.T) {
	for _, test := range []struct {
		name, option string
	}{
		{"dimensions minimum", "'vector.dimensions': 1"},
		{"dimensions maximum", "'vector.dimensions': 4096"},
		{"hnsw m minimum", "'vector.hnsw.m': 1"},
		{"hnsw m maximum", "'vector.hnsw.m': 512"},
		{"hnsw construction minimum", "'vector.hnsw.ef_construction': 1"},
		{"hnsw construction maximum", "'vector.hnsw.ef_construction': 3200"},
		{"search expansion minimum", "'vector.default_search_expansion_factor': 1.0"},
		{"search expansion maximum", "'vector.default_search_expansion_factor': 10000.0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := fmt.Sprintf("CREATE VECTOR INDEX boundary FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {%s}}", test.option)
			if _, handled, err := vectorIndexStatement(query); err != nil || !handled {
				t.Fatalf("vectorIndexStatement(%q) = handled:%v err:%v; want accepted", query, handled, err)
			}
		})
	}
}

func TestVectorIndexQuantizationTypeIsPersistedAndValidated(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX binary_embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.quantization.type': 'binary', 'vector.default_search_expansion_factor': 3.5}}"); err != nil {
		t.Fatal(err)
	}
	indexes, err := d.Query("SHOW VECTOR INDEXES YIELD name, options WHERE name = 'binary_embeddings' RETURN name, options")
	if err != nil || indexes.RowCount() != 1 {
		t.Fatalf("quantization type index metadata = %#v err=%v", indexes, err)
	}
	options := indexes.Rows[0][1].(map[string]any)["indexConfig"].(map[string]any)
	if options["vector.quantization.type"] != "BINARY" || options["vector.quantization.enabled"] != true || options["vector.default_search_expansion_factor"] != 3.5 {
		t.Fatalf("quantization type metadata = %#v", options)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		"CREATE VECTOR INDEX bad_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.quantization.type': 'product'}}",
		"CREATE VECTOR INDEX conflicting_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.quantization.type': 'none', 'vector.quantization.enabled': true}}",
		"CREATE VECTOR INDEX bad_expansion FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.default_search_expansion_factor': 0.5}}",
		"CREATE VECTOR INDEX negative_expansion FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.default_search_expansion_factor': -1}}",
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("invalid vector quantization option accepted: %s", query)
		}
	}
}
