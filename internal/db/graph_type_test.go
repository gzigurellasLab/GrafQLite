package db

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type failGraphTypeSaveStore struct{ schemaStore }

func (s failGraphTypeSaveStore) Save(name string, data []byte) error {
	if name == graphTypeCatalogName {
		return errors.New("injected graph type persistence failure")
	}
	return s.schemaStore.Save(name, data)
}

func TestGraphTypeCatalogPersistsAndEnforcesPropertyRules(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (p:Person =>{name :: STRING NOT NULL, age :: INTEGER}) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Alice", age: 42})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {age: 43})`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("missing graph-type property was accepted: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Bob", age: "not an integer"})`); err == nil || !strings.Contains(err.Error(), "required the property `age` to be of type `INTEGER`") {
		t.Fatalf("wrong graph-type property was accepted: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "Person") {
		t.Fatalf("graph type SHOW = %#v, err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: "Carol", age: 7})`); err != nil {
		t.Fatalf("persisted graph type rejected valid write: %v", err)
	}
}

func TestSingleFileGraphTypeExplainAndProfileDDL(t *testing.T) {
	for _, invalid := range []string{
		`not a graph-type command`,
		`ALTER CURRENT GRAPH TYPE SET { (:Empty =>) }`,
		`ALTER CURRENT GRAPH TYPE DROP { -[invalid]-> }`,
		`ALTER CURRENT GRAPH TYPE DROP { not an element }`,
	} {
		if _, err := graphTypeAdministrationPlan(invalid, nil); err == nil {
			t.Errorf("graph-type administrative planner accepted %q", invalid)
		}
	}
	path := filepath.Join(t.TempDir(), "graph-type-plans.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	show := func() string {
		t.Helper()
		result, queryErr := database.Query(`SHOW CURRENT GRAPH TYPE`)
		if queryErr != nil || result.RowCount() != 1 {
			t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v, err=%v", result, queryErr)
		}
		return result.Rows[0][0].(string)
	}
	if current := show(); current != "{}" {
		t.Fatalf("initial graph type = %q, want empty", current)
	}
	for _, test := range []struct {
		show, columns string
	}{
		{"SHOW CURRENT GRAPH TYPE", "specification"},
		{"SHOW CURRENT GRAPH TYPE AS GRAPH", "nodes"},
	} {
		explainedShow, queryErr := database.Query(`EXPLAIN CYPHER 25 ` + test.show)
		if queryErr != nil || explainedShow.RowCount() != 0 || explainedShow.Plan == nil || explainedShow.Plan["operatorType"] != "ProduceResults" {
			t.Fatalf("EXPLAIN %s = %#v, err=%v", test.show, explainedShow, queryErr)
		}
		children, _ := explainedShow.Plan["children"].([]any)
		if len(children) != 1 || children[0].(map[string]any)["operatorType"] != "ShowCurrentGraphType" {
			t.Fatalf("EXPLAIN %s source operator = %#v", test.show, children)
		}
		profiledShow, queryErr := database.Query(`PROFILE CYPHER 25 ` + test.show)
		if queryErr != nil || profiledShow.RowCount() != 1 || profiledShow.Profile == nil || profiledShow.Profile["operatorType"] != "ProduceResults" {
			t.Fatalf("PROFILE %s = %#v, err=%v", test.show, profiledShow, queryErr)
		}
		profileChildren, _ := profiledShow.Profile["children"].([]any)
		if len(profileChildren) != 1 {
			t.Fatalf("PROFILE %s children = %#v", test.show, profileChildren)
		}
		operator := profileChildren[0].(map[string]any)
		if operator["operatorType"] != "ShowCurrentGraphType" || operator["rows"] != int64(1) || operator["dbHits"] != int64(1) {
			t.Fatalf("PROFILE %s source measurement = %#v", test.show, operator)
		}
		if !strings.Contains(strings.Join(profiledShow.Columns, ","), test.columns) {
			t.Fatalf("PROFILE %s columns = %#v", test.show, profiledShow.Columns)
		}
	}
	for _, query := range []string{
		`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`,
		`SHOW CURRENT GRAPH TYPE YIELD specification WHERE specification <> '' RETURN specification`,
	} {
		explained, queryErr := database.Query(`EXPLAIN CYPHER 25 ` + query)
		if queryErr != nil || explained.Plan == nil || findGraphTypePlanOperator(explained.Plan, "ShowCurrentGraphType") == nil {
			t.Fatalf("EXPLAIN composed graph-type SHOW %q = %#v, err=%v", query, explained, queryErr)
		}
		if explained.RowCount() != 0 {
			t.Fatalf("EXPLAIN composed graph-type SHOW returned rows: %#v", explained.Rows)
		}
		profiled, queryErr := database.Query(`PROFILE CYPHER 25 ` + query)
		if queryErr != nil || profiled.Profile == nil || findGraphTypePlanOperator(profiled.Profile, "ShowCurrentGraphType") == nil {
			t.Fatalf("PROFILE composed graph-type SHOW %q = %#v, err=%v", query, profiled, queryErr)
		}
		if profiled.RowCount() != 1 || profiled.Rows[0][0] != "{}" {
			t.Fatalf("PROFILE composed graph-type SHOW rows = %#v, want one source row", profiled.Rows)
		}
		operator := findGraphTypePlanOperator(profiled.Profile, "ShowCurrentGraphType")
		if operator["rows"] != int64(1) || operator["dbHits"] != int64(1) {
			t.Fatalf("PROFILE composed SHOW source counters = %#v", operator)
		}
	}
	graphPipeline := `SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes UNWIND nodes AS node RETURN node.name`
	explainedGraph, queryErr := database.Query(`EXPLAIN CYPHER 25 ` + graphPipeline)
	if queryErr != nil || findGraphTypePlanOperator(explainedGraph.Plan, "ShowCurrentGraphType") == nil {
		t.Fatalf("EXPLAIN graph-type AS GRAPH continuation = %#v, err=%v", explainedGraph, queryErr)
	}
	profiledGraph, queryErr := database.Query(`PROFILE CYPHER 25 ` + graphPipeline)
	if queryErr != nil || profiledGraph.RowCount() != 0 {
		t.Fatalf("PROFILE graph-type AS GRAPH continuation = %#v, err=%v", profiledGraph, queryErr)
	}
	graphSource := findGraphTypePlanOperator(profiledGraph.Profile, "ShowCurrentGraphType")
	if graphSource == nil || graphSource["rows"] != int64(1) || graphSource["dbHits"] != int64(1) {
		t.Fatalf("PROFILE AS GRAPH source counters = %#v", graphSource)
	}
	explained, err := database.Query(`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING NOT NULL}) }`)
	if err != nil {
		t.Fatal(err)
	}
	if explained.Plan == nil || explained.Plan["operatorType"] != "AlterCurrentGraphTypeSet" {
		t.Fatalf("EXPLAIN graph-type plan = %#v", explained.Plan)
	}
	args, ok := explained.Plan["args"].(map[string]any)
	if details, detailsOK := args["Details"].(string); !ok || !detailsOK || !strings.Contains(details, "Person") {
		t.Fatalf("EXPLAIN graph-type details = %#v", explained.Plan["args"])
	}
	for _, test := range []struct {
		query, operator string
	}{
		{`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Robot => {id :: INTEGER}) }`, "AlterCurrentGraphTypeAdd"},
		{`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {name :: STRING}) }`, "AlterCurrentGraphTypeAlter"},
		{`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person =>) }`, "AlterCurrentGraphTypeDrop"},
		{`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { ()-[:ROBOT_HAS =>]->() }`, "AlterCurrentGraphTypeDrop"},
		{`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT old_name }`, "AlterCurrentGraphTypeDrop"},
	} {
		result, queryErr := database.Query(test.query)
		if queryErr != nil || result.Plan == nil || result.Plan["operatorType"] != test.operator {
			t.Errorf("EXPLAIN graph-type %s = %#v, err=%v", test.operator, result, queryErr)
		}
	}
	if current := show(); current != "{}" {
		t.Fatalf("EXPLAIN mutated the standalone graph type: %q", current)
	}
	if _, err := database.Query(`EXPLAIN CYPHER 5 ALTER CURRENT GRAPH TYPE SET { (:Person =>) }`); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("Cypher 5 EXPLAIN graph-type DDL error = %v", err)
	}
	if _, err := database.Query(`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (not a declaration) }`); err == nil {
		t.Fatal("EXPLAIN accepted malformed graph-type DDL")
	}
	profiled, err := database.Query(`PROFILE CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING NOT NULL}) }`)
	if err != nil {
		t.Fatal(err)
	}
	if profiled.Profile == nil || profiled.Profile["operatorType"] != "AlterCurrentGraphTypeSet" || profiled.Profile["rows"] != int64(0) {
		t.Fatalf("PROFILE graph-type result = %#v", profiled.Profile)
	}
	if _, reportsSyntheticHits := profiled.Profile["dbHits"]; reportsSyntheticHits {
		t.Fatalf("PROFILE graph-type DDL reported unmeasured database hits: %#v", profiled.Profile)
	}
	if current := show(); !strings.Contains(current, "Person") {
		t.Fatalf("PROFILE did not execute graph-type DDL: %q", current)
	}
	if _, err := database.Query(`CREATE (:Person)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("PROFILE graph type was not enforced on writes: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if current := show(); !strings.Contains(current, "Person") {
		t.Fatalf("profiled graph type did not survive single-file reopen: %q", current)
	}
}

func findGraphTypePlanOperator(root map[string]any, name string) map[string]any {
	if root == nil {
		return nil
	}
	if root["operatorType"] == name {
		return root
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if found := findGraphTypePlanOperator(nested, name); found != nil {
				return found
			}
		}
	}
	return nil
}

func TestAttachGraphTypeShowSourcePlanShapes(t *testing.T) {
	if attachGraphTypeShowSource(nil, false, false, 0, 0) {
		t.Fatal("nil continuation plan accepted a SHOW source")
	}
	if attachGraphTypeShowSource(map[string]any{"operatorType": "ProduceResults", "children": []any{"not-an-operator"}}, false, true, 1, 0) {
		t.Fatal("plan without an attachable input accepted a SHOW source")
	}
	for _, test := range []struct {
		name     string
		root     map[string]any
		profile  bool
		wantRows any
		wantTime int64
	}{
		{
			name: "argument replacement",
			root: map[string]any{"operatorType": "ProduceResults", "children": []any{
				map[string]any{"operatorType": "Filter", "children": []any{
					map[string]any{"operatorType": "Argument", "children": []any{}},
				}},
			}, "time": int64(10)},
			profile: true, wantRows: int64(0), wantTime: 52,
		},
		{
			name: "fused projection leaf",
			root: map[string]any{"operatorType": "ProduceResults", "children": []any{
				map[string]any{"operatorType": "Projection", "children": []any{}},
			}},
			profile: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !attachGraphTypeShowSource(test.root, true, test.profile, 0, 42) {
				t.Fatal("failed to attach graph-type source")
			}
			operator := findGraphTypePlanOperator(test.root, "ShowCurrentGraphType")
			if operator == nil {
				t.Fatalf("SHOW source missing from plan: %#v", test.root)
			}
			if test.profile && operator["rows"] != test.wantRows {
				t.Fatalf("profile source rows = %#v, want %#v", operator["rows"], test.wantRows)
			}
			if test.profile && operator["dbHits"] != int64(1) {
				t.Fatalf("profile source hits = %#v, want one catalog snapshot", operator["dbHits"])
			}
			if test.profile && (operator["time"] != int64(42) || test.root["time"] != test.wantTime) {
				t.Fatalf("profile source/total time = %#v/%#v, want 42µs/ %dµs", operator["time"], test.root["time"], test.wantTime)
			}
			if !test.profile {
				if _, exists := operator["rows"]; exists {
					t.Fatalf("EXPLAIN source contains profile counters: %#v", operator)
				}
			}
		})
	}
}

func TestShowPipelineModePrefix(t *testing.T) {
	for _, test := range []struct{ mode, want string }{
		{"", "RETURN specification"},
		{"EXPLAIN", "EXPLAIN RETURN specification"},
		{"PROFILE", "PROFILE RETURN specification"},
	} {
		if got := showPipelineModePrefix("RETURN specification", test.mode); got != test.want {
			t.Errorf("showPipelineModePrefix(%q) = %q, want %q", test.mode, got, test.want)
		}
	}
}

func TestGraphTypeGeneratedConstraintNamesMatchNeo4jSchemaNames(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (p:Employee => {id :: INTEGER}) REQUIRE p.id IS KEY, (u:User => {email :: STRING}) REQUIRE u.email IS UNIQUE, (a:Account => {id :: INTEGER NOT NULL}), (:Robot => :Person), (k:NodeKey => {first :: STRING, last :: STRING}) REQUIRE (k.first, k.last) IS KEY, (:Person)-[r:KNOWS => {id :: INTEGER}]->(:Person) REQUIRE r.id IS RELATIONSHIP KEY, (:Person)-[l:LIKES => {email :: STRING}]->(:Person) REQUIRE l.email IS UNIQUE }`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatalf("reopen graph-type catalog: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{
		"NODE_KEY":                         {"constraint_2d32696d": true, "constraint_7e434c5b": true},
		"NODE_PROPERTY_TYPE":               {"constraint_d811d66a": true, "constraint_1e3b03c2": true, "constraint_7a708628": true, "constraint_38d5a5d3": true, "constraint_708306d6": true},
		"NODE_PROPERTY_UNIQUENESS":         {"constraint_23e3da56": true},
		"NODE_PROPERTY_EXISTENCE":          {"constraint_5f24214b": true},
		"NODE_LABEL_EXISTENCE":             {"constraint_aab49301": true},
		"RELATIONSHIP_KEY":                 {"constraint_3bb22325": true},
		"RELATIONSHIP_PROPERTY_TYPE":       {"constraint_84e9dae6": true, "constraint_7f2469d4": true},
		"RELATIONSHIP_PROPERTY_UNIQUENESS": {"constraint_f9bdd02d": true},
		"RELATIONSHIP_SOURCE_LABEL":        {"constraint_8e1b13af": true, "constraint_40c73b24": true},
		"RELATIONSHIP_TARGET_LABEL":        {"constraint_519c317c": true, "constraint_fc32ef25": true},
	}
	for _, row := range shown.Rows {
		kind, name := row[2].(string), row[1].(string)
		if expectedNames, ok := want[kind]; ok {
			if !expectedNames[name] {
				t.Errorf("generated %s name = %q; Neo4j Enterprise 2026.08.1 names are %v", kind, name, expectedNames)
			}
			delete(expectedNames, name)
		}
	}
	missing := map[string][]string{}
	for kind, expectedNames := range want {
		for name := range expectedNames {
			missing[kind] = append(missing[kind], name)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("SHOW CONSTRAINTS omitted graph-type constraints: %v", missing)
	}
}

func TestNeo4jGraphTypeConstraintNameInputs(t *testing.T) {
	cases := []struct {
		name string
		row  graphTypeConstraintRow
		want string
		ok   bool
	}{
		{"node key", graphTypeConstraintRow{kind: "NODE_KEY", entityType: "NODE", element: "Employee", properties: []string{"id"}}, "constraint_2d32696d", true},
		{"node uniqueness", graphTypeConstraintRow{kind: "NODE_PROPERTY_UNIQUENESS", entityType: "NODE", element: "User", properties: []string{"email"}}, "constraint_23e3da56", true},
		{"relationship key", graphTypeConstraintRow{kind: "RELATIONSHIP_KEY", entityType: "RELATIONSHIP", element: "KNOWS", properties: []string{"id"}}, "constraint_3bb22325", true},
		{"relationship source label", graphTypeConstraintRow{kind: "RELATIONSHIP_SOURCE_LABEL", entityType: "RELATIONSHIP", element: "KNOWS", enforcedLabel: "Person"}, "constraint_8e1b13af", true},
		{"relationship target label", graphTypeConstraintRow{kind: "RELATIONSHIP_TARGET_LABEL", entityType: "RELATIONSHIP", element: "KNOWS", enforcedLabel: "Person"}, "constraint_519c317c", true},
		{"property type", graphTypeConstraintRow{kind: "NODE_PROPERTY_TYPE", entityType: "NODE", element: "Employee", properties: []string{"id"}, propertyType: "INTEGER"}, "constraint_d811d66a", true},
		{"property existence", graphTypeConstraintRow{kind: "NODE_PROPERTY_EXISTENCE", entityType: "NODE", element: "Employee", properties: []string{"id"}}, "constraint_568ce648", true},
		{"relationship uniqueness", graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_UNIQUENESS", entityType: "RELATIONSHIP", element: "KNOWS", properties: []string{"id"}}, "constraint_88d6b12f", true},
		{"node label existence", graphTypeConstraintRow{kind: "NODE_LABEL_EXISTENCE", entityType: "NODE", element: "Robot", enforcedLabel: "Person"}, "constraint_aab49301", true},
		{"unknown kind", graphTypeConstraintRow{kind: "UNKNOWN", entityType: "NODE", element: "Employee", properties: []string{"id"}}, "", false},
		{"property type unsupported", graphTypeConstraintRow{kind: "NODE_PROPERTY_TYPE", entityType: "NODE", element: "Employee", properties: []string{"id"}, propertyType: "ANY"}, "", false},
		{"missing properties", graphTypeConstraintRow{kind: "NODE_KEY", entityType: "NODE", element: "Employee"}, "", false},
		{"missing element", graphTypeConstraintRow{kind: "NODE_KEY", entityType: "NODE", properties: []string{"id"}}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := neo4jGraphTypeConstraintName(tc.row)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("neo4jGraphTypeConstraintName() = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
	if got := generatedGraphTypeConstraintName(graphTypeConstraintRow{kind: "UNSUPPORTED", entityType: "NODE", element: "Person", properties: []string{"id"}}, "unsupported\x00Person\x00id"); got != "constraint_bb1d5c1b4a5f" {
		t.Fatalf("unsupported-kind fallback name = %q", got)
	}
}

func TestNeo4jPropertyTypeSetHashMatchesSerializedNeo4jTypes(t *testing.T) {
	cases := []struct {
		expression string
		want       string
		ok         bool
	}{
		{"INTEGER", "INTEGER", true},
		{"INTEGER NOT NULL", "INTEGER", true},
		{"INTEGER | STRING | INTEGER", "INTEGER+STRING", true},
		{"LIST<INTEGER NOT NULL>", "LIST_INTEGER", true},
		{"LIST<UUID NOT NULL>", "LIST_UUID", true},
		{"VECTOR<FLOAT32>(2)", "VECTOR[coordinate=FLOAT32, dimensions=2]", true},
		{"LIST<VECTOR<FLOAT32>(2)>", "", false},
		{"ANY", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.expression, func(t *testing.T) {
			got, ok := neo4jPropertyTypeSetHash(tc.expression)
			if ok != tc.ok {
				t.Fatalf("neo4jPropertyTypeSetHash() supported = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			wantHash := int32(0)
			for _, value := range strings.Split(tc.want, "+") {
				wantHash += javaStringHash(value)
			}
			if got != wantHash {
				t.Fatalf("neo4jPropertyTypeSetHash() = %d; want serialization %q hash %d", got, tc.want, wantHash)
			}
		})
	}
	if got := javaStringHash("😀"); got != int32(1772899) {
		t.Fatalf("javaStringHash(supplementary rune) = %d, want 1772899", got)
	}
}

func TestShowCurrentGraphTypeReturnsCanonicalReplayableSpecification(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ddl := `ALTER CURRENT GRAPH TYPE SET {
		(z:Zeta =>{zeta :: STRING, alpha :: INTEGER, id :: INTEGER IS KEY}),
		(person:Person => :Resident&:Employee {name :: STRING NOT NULL}),
		(:Embedding => {value :: VECTOR<FLOAT32>(2)}),
		(person)-[works:WORKS_FOR => {since :: DATE}]->(z),
		CONSTRAINT company_name FOR (company:Company) REQUIRE company.name IS KEY
	}`
	if _, err := d.Query(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT company_slug FOR (company:Company) REQUIRE company.slug IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v, err=%v", shown, err)
	}
	specification, ok := shown.Rows[0][0].(string)
	if !ok {
		t.Fatalf("graph type specification has type %T", shown.Rows[0][0])
	}
	if !strings.HasPrefix(specification, "{\n  ") || strings.Contains(specification, "\n   ") {
		t.Fatalf("canonical graph type indentation = %q; want exactly two spaces per entry", specification)
	}
	wantOrder := []string{
		"(:`Embedding` => {`value` :: VECTOR<FLOAT32 NOT NULL>(2)})",
		"(:`Person` => :`Employee`&:`Resident` {`name` :: STRING NOT NULL})",
		"(:`Zeta` => {`alpha` :: INTEGER, `id` :: INTEGER, `zeta` :: STRING})",
		"(:`Person` => :`Employee`&:`Resident`)-[:`WORKS_FOR` => {`since` :: DATE}]->(:`Zeta` =>)",
		"CONSTRAINT `company_name` FOR (`n`:`Company`) REQUIRE (`n`.`name`) IS KEY",
		"CONSTRAINT `company_slug` FOR (`n`:`Company`) REQUIRE (`n`.`slug`) IS UNIQUE",
	}
	last := -1
	for _, expected := range wantOrder {
		index := strings.Index(specification, expected)
		if index < 0 || index <= last {
			t.Fatalf("canonical graph type omitted or misordered %q: %s", expected, specification)
		}
		last = index
	}
	parsed, err := parseGraphTypeSpecification(specification)
	if err != nil {
		t.Fatalf("canonical SHOW output cannot be replayed: %v\n%s", err, specification)
	}
	if len(parsed.Nodes) != 3 || len(parsed.Relationships) != 1 || len(parsed.Constraints) != 3 {
		t.Fatalf("canonical round-trip changed graph-type structure: %#v", parsed)
	}
	var zeta *graphTypeElement
	for index := range parsed.Nodes {
		if parsed.Nodes[index].Name == "Zeta" {
			zeta = &parsed.Nodes[index]
			break
		}
	}
	if zeta == nil || len(zeta.Properties) < 2 || zeta.Properties[1].Name != "id" || zeta.Properties[1].Type != "INTEGER" {
		t.Fatalf("canonical round-trip lost key property's typed declaration: %#v", zeta)
	}
	if parsed.Nodes[0].Name != "Embedding" || len(parsed.Nodes[0].Properties) != 1 || parsed.Nodes[0].Properties[0].Type != "VECTOR<FLOAT32>(2)" {
		t.Fatalf("canonical vector type did not round-trip to normalized internal form: %#v", parsed.Nodes[0])
	}
	var zetaKey bool
	for _, constraint := range parsed.Constraints {
		if constraint.Element == "Zeta" && constraint.Key && sameGraphTypeNames(constraint.Properties, []string{"id"}) {
			zetaKey = true
		}
	}
	if !zetaKey {
		t.Fatalf("canonical round-trip lost the separate key constraint: %#v", parsed.Constraints)
	}
	var person *graphTypeElement
	for index := range parsed.Nodes {
		if parsed.Nodes[index].Name == "Person" {
			person = &parsed.Nodes[index]
			break
		}
	}
	if person == nil || !sameGraphTypeNames(person.ImpliedLabels, []string{"Employee", "Resident"}) ||
		!sameGraphTypeNames(parsed.Relationships[0].SourceLabels, []string{"Person", "Employee", "Resident"}) {
		t.Fatalf("canonical round-trip lost implied or endpoint labels: %#v %#v", parsed.Nodes, parsed.Relationships)
	}
}

func TestGraphTypeElementRequirementCanConstrainUndeclaredProperties(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-undeclared-key.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(p:Person => {name :: STRING}) REQUIRE (p.tenantId, p.code) IS KEY
	}`); err != nil {
		t.Fatalf("set graph type with key fields outside the element property map: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Person {name: 'Ada', tenantId: 'acme', code: 'A-1'})`); err != nil {
		t.Fatalf("create node satisfying undeclared key properties: %v", err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Person {name: 'Missing key member', tenantId: 'acme'})`); err == nil {
		t.Fatal("graph type accepted a node missing an undeclared key property")
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:Person {name: 'Duplicate key', tenantId: 'acme', code: 'A-1'})`); err == nil {
		t.Fatal("graph type accepted a duplicate composite key over undeclared properties")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen graph type with undeclared key properties: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if _, err := reopened.Query(`CYPHER 25 CREATE (:Person {name: 'Missing after reopen', tenantId: 'acme'})`); err == nil {
		t.Fatal("reopened graph type stopped enforcing its undeclared key properties")
	}
	shown, err := reopened.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("show graph type after reopen = %#v, err=%v", shown, err)
	}
	specification, ok := shown.Rows[0][0].(string)
	if !ok || !strings.Contains(specification, "REQUIRE (`n`.`tenantId`, `n`.`code`) IS KEY") {
		t.Fatalf("canonical graph type lost key properties outside the declared map: %#v", shown.Rows)
	}
}

func TestGraphTypeRelationshipEndpointsResolveNodeElementAliases(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ddl := `ALTER CURRENT GRAPH TYPE SET {
		(person:Person => :Resident {name :: STRING NOT NULL}),
		(city:City => :Place),
		(person)-[visit:VISITS => {since :: INTEGER}]->(city)
	}`
	catalog, err := parseGraphTypeSpecification(`(person:Person => :Resident {name :: STRING NOT NULL}), (city:City => :Place), (person)-[visit:VISITS => {since :: INTEGER}]->(city)`)
	if err != nil || len(catalog.Relationships) != 1 || !sameGraphTypeNames(catalog.Relationships[0].SourceLabels, []string{"Person", "Resident"}) || !sameGraphTypeNames(catalog.Relationships[0].TargetLabels, []string{"City", "Place"}) {
		t.Fatalf("node element aliases did not resolve to endpoint labels: %#v, err=%v", catalog.Relationships, err)
	}
	for _, invalid := range []string{
		`(person:Person => :Resident), (person:City => :Place)`,
		`(person:Person => :Resident), (person)-[person:VISITS =>]->()`,
		`(person:Person => :Resident), (Person)-[:VISITS =>]->()`,
	} {
		if _, err := parseGraphTypeSpecification(invalid); err == nil || !strings.Contains(err.Error(), "alias") {
			t.Errorf("duplicate graph type element alias %q error = %v", invalid, err)
		}
	}
	if _, err := d.Query(ddl); err != nil {
		t.Fatalf("set graph type with referenced endpoint aliases: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "missing implied label"})`); err == nil || !strings.Contains(err.Error(), "must also have label :Resident") {
		t.Fatalf("node element alias did not preserve its implied-label constraint: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident {name: "Ada"})-[:VISITS {since: 2026}]->(:City:Place)`); err != nil {
		t.Fatalf("relationship with correctly typed alias endpoints was rejected: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (unknown)-[:BROKEN =>]->() }`); err == nil || !strings.Contains(err.Error(), "unknown node element alias") {
		t.Fatalf("unknown graph type endpoint alias was accepted: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person:Resident {name: "Grace"})-[:VISITS {since: 2027}]->(:City:Place)`); err != nil {
		t.Fatalf("persisted relationship endpoint alias rejected valid values: %v", err)
	}
}

func TestGraphTypeConstraintOptionsParsePersistAndShow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-options.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `ALTER CURRENT GRAPH TYPE SET {
		(person:Person => {id :: INTEGER}),
		CONSTRAINT person_id FOR (person:Person) REQUIRE person.id IS KEY OPTIONS {indexProvider: 'range-1.0'}
	}`
	if _, err := d.Query(query); err != nil {
		t.Fatalf("set graph type with range constraint options: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS WHERE name = 'person_id'`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("show graph type constraint with options: %#v, err=%v", shown, err)
	}
	options, ok := shown.Rows[0][9].(map[string]any)
	if !ok || options["indexProvider"] != "range-1.0" {
		t.Fatalf("constraint options = %#v, want range-1.0 provider", shown.Rows[0][9])
	}
	statement, ok := shown.Rows[0][12].(string)
	if !ok || !strings.Contains(statement, `OPTIONS {indexProvider: "range-1.0"}`) {
		t.Fatalf("constraint createStatement omitted options: %#v", shown.Rows[0][12])
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW CONSTRAINTS WHERE name = 'person_id'`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][9].(map[string]any)["indexProvider"] != "range-1.0" {
		t.Fatalf("persisted graph type options = %#v, err=%v", shown, err)
	}
	if _, err := d.QueryParams(`ALTER CURRENT GRAPH TYPE ADD { (city:City => {id :: INTEGER}) REQUIRE city.id IS KEY OPTIONS $constraintOptions }`, cypher.Params{
		"constraintOptions": map[string]any{"indexProvider": "range-1.0"},
	}); err != nil {
		t.Fatalf("parameterized graph type constraint options: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (config:Configured => {id :: INTEGER}) REQUIRE config.id IS KEY OPTIONS {indexConfig: {}} }`); err != nil {
		t.Fatalf("graph type constraint with Enterprise indexConfig options: %v", err)
	}
	configured, err := d.Query(`SHOW CONSTRAINTS WHERE 'Configured' IN labelsOrTypes AND type = 'NODE_KEY'`)
	if err != nil || configured.RowCount() != 1 {
		t.Fatalf("show constraint with Enterprise indexConfig options: %#v, err=%v", configured, err)
	}
	configOptions, ok := configured.Rows[0][9].(map[string]any)
	if !ok || !reflect.DeepEqual(configOptions["indexConfig"], map[string]any{}) {
		t.Fatalf("graph type constraint options = %#v, want an empty indexConfig map", configured.Rows[0][9])
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	configured, err = d.Query(`SHOW CONSTRAINTS WHERE 'Configured' IN labelsOrTypes AND type = 'NODE_KEY'`)
	if err != nil || configured.RowCount() != 1 {
		t.Fatalf("show persisted indexConfig constraint after single-file reopen: %#v, err=%v", configured, err)
	}
	configOptions, ok = configured.Rows[0][9].(map[string]any)
	if !ok || !reflect.DeepEqual(configOptions["indexConfig"], map[string]any{}) {
		t.Fatalf("persisted graph type constraint options = %#v, want an empty indexConfig map", configured.Rows[0][9])
	}
	for _, options := range []string{
		`{indexProvider: 'text-2.0'}`,
		`{indexConfig: {foo: 'bar'}}`,
		`[]`,
	} {
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (other:Other => {id :: INTEGER}) REQUIRE other.id IS KEY OPTIONS ` + options + ` }`); err == nil {
			t.Errorf("unsupported graph type options were accepted: %s", options)
		}
	}
}

func TestGraphTypeConstraintOptionsValidationAndAtomicity(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		params  cypher.Params
		wantErr string
	}{
		{name: "no options suffix", source: `person.id IS KEY`},
		{name: "malformed options expression", source: `person.id IS KEY OPTIONS {indexProvider:}`, wantErr: "invalid OPTIONS expression"},
		{name: "options expression evaluation error", source: `person.id IS KEY OPTIONS {indexProvider: 1 / 0}`, wantErr: "evaluate OPTIONS expression"},
		{name: "non-map options", source: `person.id IS KEY OPTIONS [1, 2]`, wantErr: "OPTIONS must evaluate to a non-null map"},
		{name: "null options", source: `person.id IS KEY OPTIONS $options`, params: cypher.Params{"options": nil}, wantErr: "OPTIONS must evaluate to a non-null map"},
		{name: "invalid provider", source: `person.id IS KEY OPTIONS {indexProvider: 'text-2.0'}`, wantErr: "range-1.0 index provider"},
		{name: "non-empty index config", source: `person.id IS KEY OPTIONS {indexConfig: {sample: true}}`, wantErr: "empty indexConfig map"},
		{name: "unknown option", source: `person.id IS KEY OPTIONS {unknownOption: true}`, wantErr: "unsupported graph type constraint option"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			base, options, err := parseGraphTypeOptionsSuffix(test.source, test.params)
			if test.wantErr == "" {
				if err != nil || base != test.source || options != nil {
					t.Fatalf("parseGraphTypeOptionsSuffix() = (%q, %#v, %v), want unchanged source without options", base, options, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("parseGraphTypeOptionsSuffix() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}

	d, err := OpenSingleFile(filepath.Join(t.TempDir(), "graph-type-options-atomic.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (person:Person => {id :: INTEGER}) }`); err != nil {
		t.Fatalf("seed graph type: %v", err)
	}
	before, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || before.RowCount() != 1 {
		t.Fatalf("show initial graph type: %#v, err=%v", before, err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (city:City => {id :: INTEGER}) REQUIRE city.id IS KEY OPTIONS {indexProvider: 'text-2.0'} }`); err == nil {
		t.Fatal("graph type ADD accepted an unsupported index provider")
	}
	after, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || after.RowCount() != 1 || after.Rows[0][0] != before.Rows[0][0] {
		t.Fatalf("failed graph type options update changed the persisted specification: before=%#v after=%#v err=%v", before.Rows, after, err)
	}
}

func TestGraphTypeSupportsUnquotedUnicodeIdentifiersAcrossPersistence(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ddl := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Café => :Résident {résumé :: STRING NOT NULL}), (:Résident)-[:SUITÉ =>{depuis :: INTEGER NOT NULL}]->(:Café) }`
	if _, err := d.Query(ddl); err != nil {
		t.Fatalf("set Unicode graph type: %v", err)
	}
	combiningLabel := "Cafe\u0301"
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:` + combiningLabel + ` => {name :: STRING NOT NULL}) }`); err != nil {
		t.Fatalf("add graph type with combining-mark identifier: %v", err)
	}
	if _, err := d.Query(`CREATE (:` + combiningLabel + ` {name: "combining"})`); err != nil {
		t.Fatalf("write combining-mark identifier: %v", err)
	}
	if _, err := d.Query(`CREATE (:Café:Résident {résumé: "ok"})`); err != nil {
		t.Fatalf("write Unicode node: %v", err)
	}
	if _, err := d.Query(`CREATE (:Résident)-[:SUITÉ {depuis: 2026}]->(:Café:Résident {résumé: "ok"})`); err != nil {
		t.Fatalf("write Unicode relationship: %v", err)
	}
	if _, err := d.Query(`CREATE (:Café:Résident)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("missing Unicode property accepted: %v", err)
	}
	if _, err := d.Query(`CREATE (:Résident)-[:SUITÉ]->(:Café:Résident {résumé: "ok"})`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("missing Unicode relationship property accepted: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Café:Résident {résumé: "reopen"})`); err != nil {
		t.Fatalf("persisted Unicode graph type rejected write: %v", err)
	}
	if _, err := d.Query(`CREATE (:` + combiningLabel + ` {name: "reopen"})`); err != nil {
		t.Fatalf("persisted combining-mark graph type rejected write: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "SUITÉ") {
		t.Fatalf("Unicode graph type after reopen = %#v, err=%v", shown, err)
	}
}

func TestSingleFileGraphTypeRelationshipPropertyMayContainClosingBracket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quoted-bracket.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ddl := "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { " +
		"(:Start => {id :: INTEGER NOT NULL}), " +
		"(:End => {id :: INTEGER NOT NULL}), " +
		"(:Start)-[r:`LINK]S` => {`bracket]and``tick` :: STRING NOT NULL}]->(:End) }"
	if _, err := database.Query(ddl); err != nil {
		t.Fatalf("set graph type with a quoted `]` in a relationship property name: %v", err)
	}
	before, err := database.Query("SHOW CURRENT GRAPH TYPE")
	if err != nil {
		t.Fatal(err)
	}
	invalidDDL := "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { " +
		"(:Start)-[r:BROKEN => {`broken]name` :: STRING}->(:End) }"
	if _, err := database.Query(invalidDDL); err == nil {
		t.Fatal("malformed relationship pattern without an unquoted closing bracket was accepted")
	}
	after, err := database.Query("SHOW CURRENT GRAPH TYPE")
	if err != nil || after.RowCount() != 1 || after.Rows[0][0] != before.Rows[0][0] {
		t.Fatalf("malformed graph type DDL changed the catalog: before=%#v after=%#v err=%v", before.Rows, after.Rows, err)
	}
	if _, err := database.Query("CREATE (:Start {id: 1})-[:`LINK]S` {`bracket]and``tick`: 'ok'}]->(:End {id: 2})"); err != nil {
		t.Fatalf("write relationship with a quoted `]` property: %v", err)
	}
	read, err := database.Query("MATCH (:Start)-[r:`LINK]S`]->(:End) RETURN r.`bracket]and``tick`")
	if err != nil || read.RowCount() != 1 || read.Rows[0][0] != "ok" {
		t.Fatalf("read quoted-bracket relationship property = %#v, err=%v", read, err)
	}
	if _, err := database.Query("CREATE (:Start {id: 3})-[:`LINK]S` {`bracket]and``tick`: 42}]->(:End {id: 4})"); err == nil {
		t.Fatal("graph type accepted a value with the wrong type for the quoted-bracket relationship property")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file graph type: %v", err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after quoted-bracket graph type: %v", err)
	}
	shown, err := database.Query("SHOW CURRENT GRAPH TYPE")
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "bracket]and``tick") {
		t.Fatalf("quoted-bracket graph type after reopen = %#v, err=%v", shown, err)
	}
	count, err := database.Query("MATCH (:Start)-[r:`LINK]S`]->(:End) WHERE r.`bracket]and``tick` = 'ok' RETURN count(r)")
	if err != nil || count.RowCount() != 1 || count.Rows[0][0] != int64(1) {
		t.Fatalf("persisted quoted-bracket relationship match = %#v, err=%v", count, err)
	}
}

func TestGraphTypeANYRequiresPropertyExistence(t *testing.T) {
	for _, spec := range []string{
		`{ (:BadNode {value :: ANY}) }`,
		`{ ()-[:BadRel {value :: ANY}]->() }`,
		`{ CONSTRAINT required_any FOR (n:BadLabel) REQUIRE n.value IS :: ANY NOT NULL }`,
	} {
		if _, err := parseGraphTypeSpecification(spec); err == nil {
			t.Errorf("graph type accepted invalid ANY declaration %q", spec)
		}
	}
	for _, spec := range []string{
		`{ (:GoodNode => {value :: ANY NOT NULL}) }`,
		`{ ()-[:GoodRel => {value :: ANY NOT NULL}]->() }`,
	} {
		if _, err := parseGraphTypeSpecification(spec); err != nil {
			t.Errorf("graph type rejected non-null ANY declaration %q: %v", spec, err)
		}
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:AnyValue =>{value :: ANY NOT NULL}) }`); err != nil {
		t.Fatalf("set required ANY graph type: %v", err)
	}
	for _, value := range []string{`42`, `"text"`, `true`, `[1, 2]`} {
		if _, err := d.Query(`CYPHER 25 CREATE (:AnyValue {value: ` + value + `})`); err != nil {
			t.Errorf("ANY rejected %s: %v", value, err)
		}
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:AnyValue)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("required ANY property absence was accepted: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:AnyValue {value: null})`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("null required ANY property was accepted: %v", err)
	}
}

func TestGraphTypeClosedUnionPreservesMemberNullability(t *testing.T) {
	spec := `(:Metric => {value :: INTEGER NOT NULL | FLOAT NOT NULL}), ()-[:SCORED => {value :: INTEGER NOT NULL | FLOAT NOT NULL}]->()`
	catalog, err := parseGraphTypeSpecification(spec)
	if err != nil {
		t.Fatalf("parse all-non-null property union: %v", err)
	}
	if len(catalog.Nodes) != 1 || len(catalog.Nodes[0].Properties) != 1 || len(catalog.Relationships) != 1 || len(catalog.Relationships[0].Properties) != 1 {
		t.Fatalf("parsed union declaration = nodes %#v, relationships %#v", catalog.Nodes, catalog.Relationships)
	}
	for _, property := range []graphTypeProperty{catalog.Nodes[0].Properties[0], catalog.Relationships[0].Properties[0]} {
		if !property.Required || property.Type != "INTEGER NOT NULL | FLOAT NOT NULL" {
			t.Fatalf("union declaration lost nullability: %#v", property)
		}
	}
	for _, invalid := range []string{
		`(:Metric {value :: INTEGER NOT NULL | FLOAT})`,
		`CONSTRAINT metric_value FOR (m:Metric) REQUIRE m.value IS :: INTEGER | FLOAT NOT NULL`,
	} {
		if _, err := parseGraphTypeSpecification(invalid); err == nil {
			t.Errorf("mixed-nullability union was accepted: %s", invalid)
		}
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Metric =>{value :: INTEGER NOT NULL | FLOAT NOT NULL}), ()-[:SCORED =>{value :: INTEGER NOT NULL | FLOAT NOT NULL}]->() }`); err != nil {
		t.Fatalf("set all-non-null property union: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Metric {value: 7})`,
		`CREATE (:Metric {value: 7.5})`,
		`CREATE (:Metric {value: 7})-[:SCORED {value: 8.5}]->(:Metric {value: 7.5})`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("valid union value rejected by %s: %v", query, err)
		}
	}
	if _, err := d.Query(`CREATE (:Metric {value: 'seven'})`); err == nil {
		t.Fatal("value outside closed union was accepted")
	}
	if _, err := d.Query(`CREATE (:Metric {value: null})`); err == nil {
		t.Fatal("null satisfied an all-non-null union")
	}
	for _, query := range []string{
		`CREATE (:Metric {value: 7})-[:SCORED {value: 'eight'}]->(:Metric {value: 8})`,
		`CREATE (:Metric {value: 7})-[:SCORED {value: null}]->(:Metric {value: 8})`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("invalid relationship union value was accepted: %s", query)
		}
	}
}

func TestShowGraphTypeYieldContinuesThroughCypher25Clauses(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: STRING}) }`); err != nil {
		t.Fatal(err)
	}
	result, err := d.Query(`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification LET present = size(specification) > 0 FOR value IN [present, false, true] FILTER value RETURN value ORDER BY value`)
	want := [][]any{{true}, {true}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("SHOW graph type general pipeline = %#v, err=%v; want %#v", result, err, want)
	}
	for _, test := range []struct {
		query  string
		column string
	}{
		{`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification WITH specification RETURN specification`, "specification"},
		{`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes WITH nodes RETURN nodes`, "nodes"},
	} {
		result, err := d.Query(test.query)
		if err != nil || !reflect.DeepEqual(result.Columns, []string{test.column}) || len(result.Rows) != 1 {
			t.Errorf("graph-type SHOW continuation = %#v, err=%v; want one %s row", result, err, test.column)
		}
	}
}

func TestGraphTypeTopLevelWordOffsetRespectsBoundsAndQuotedText(t *testing.T) {
	query := "YIELD `WHERE`, coalesce('WHERE', \"WHERE\", `escaped``WHERE`) WHERE value = 1 RETURN value"
	actual := strings.LastIndex(query, "WHERE value")
	for _, test := range []struct {
		name       string
		start, end int
		want       int
	}{
		{name: "top-level after quoted and nested occurrences", start: 0, end: len(query), want: actual},
		{name: "end bound excludes the top-level word", start: 0, end: actual, want: -1},
		{name: "start bound skips an earlier occurrence", start: strings.Index(query, "coalesce"), end: len(query), want: actual},
		{name: "negative start is clamped", start: -10, end: len(query), want: actual},
		{name: "oversized end is clamped", start: 0, end: len(query) + 50, want: actual},
		{name: "empty interval", start: len(query), end: len(query) + 1, want: -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := graphTypeTopLevelWordOffset(query, test.start, test.end, "WHERE"); got != test.want {
				t.Fatalf("graphTypeTopLevelWordOffset() = %d, want %d", got, test.want)
			}
		})
	}
	if got := graphTypeTopLevelWordOffset(query, 0, len(query), ""); got != -1 {
		t.Fatalf("empty search word offset = %d, want -1", got)
	}
}

func TestGraphTypeCommandsRespectCypher25PrefixesAndDatabaseDefault(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 5 ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: STRING}) }`); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("Cypher 5 graph type DDL error = %v", err)
	}
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: STRING}) }`); err != nil {
		t.Fatalf("Cypher 25 graph type DDL: %v", err)
	}
	if _, err := d.Query(`CYPHER 5 SHOW CURRENT GRAPH TYPE`); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("Cypher 5 SHOW CURRENT GRAPH TYPE error = %v", err)
	}
	shown, err := d.Query(`CYPHER 25 SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.Rows[0][0] == "" {
		t.Fatalf("Cypher 25 SHOW CURRENT GRAPH TYPE = %#v, err=%v", shown, err)
	}

	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("typed"); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetDefaultLanguage("typed", "CYPHER 25"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("typed", `ALTER CURRENT GRAPH TYPE SET { (:Account =>{id :: INTEGER}) }`, nil); err != nil {
		t.Fatalf("default CYPHER 25 graph type DDL: %v", err)
	}
	if err := manager.SetDefaultLanguage("typed", "CYPHER 5"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("typed", `SHOW CURRENT GRAPH TYPE`, nil); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("default CYPHER 5 graph type query error = %v", err)
	}
}

func TestGraphTypeCommandsIgnoreCypherCommentsAndPersistSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commented-graph-type.gqlite")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	set := "CYPHER 25 /* version comment */ ALTER /* command comment */ CURRENT GRAPH TYPE SET {\n" +
		"  // a line comment between declarations\n" +
		"  (n:`Commented/*Label*/` => :Resident {url :: STRING /* property comment */})\n" +
		"} // trailing comment"
	if _, err := d.Query(set); err != nil {
		t.Fatalf("set graph type with comments: %v", err)
	}
	if _, err := d.Query("CREATE (:`Commented/*Label*/`:Resident {url: 'https://example.test/a/*literal*/'})"); err != nil {
		t.Fatalf("comment markers in quoted name/string changed graph-type enforcement: %v", err)
	}
	read := "CYPHER 25 SHOW /* between keywords */ CURRENT GRAPH TYPE"
	shown, err := d.Query(read)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "Commented/*Label*/") || strings.Contains(shown.Rows[0][0].(string), "property comment") {
		t.Fatalf("SHOW graph type with comment normalization = %#v, err=%v", shown, err)
	}
	if _, err := d.Query("CREATE (:`Commented/*Label*/`:Resident {url: 42})"); err == nil || !strings.Contains(err.Error(), "STRING") {
		t.Fatalf("commented graph type did not enforce STRING property: %v", err)
	}
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET { (:MustNotCommit => {id :: INTEGER}) } /* unterminated"); err == nil || !strings.Contains(err.Error(), "unterminated block comment") {
		t.Fatalf("unterminated comment error = %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CREATE (:`Commented/*Label*/`:Resident {url: 7})"); err == nil || !strings.Contains(err.Error(), "STRING") {
		t.Fatalf("reopened single-file graph type lost enforcement: %v", err)
	}
	if _, err := d.Query("CREATE (:MustNotCommit {id: 1})"); err != nil {
		t.Fatalf("unterminated comment partially committed graph-type DDL: %v", err)
	}
}

func TestStripGraphTypeCommentsPreservesQuotedText(t *testing.T) {
	input := "ALTER/*x*/TYPE //line\nSET {'//literal', `/*name*/`, `escaped``/name`, 'a\\'//still literal', \"/*double-quoted*/\", part/a, tail/}"
	got, err := stripGraphTypeComments(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ALTER", "TYPE", "SET", "'//literal'", "`/*name*/`", "`escaped``/name`", `'a\'//still literal'`, `"/*double-quoted*/"`, "part/a", "tail/"} {
		if !strings.Contains(got, want) {
			t.Errorf("comment normalization lost %q: %q", want, got)
		}
	}
	if strings.Contains(got, "/*x*/") || strings.Contains(got, "//line") {
		t.Fatalf("comments were not blanked: %q", got)
	}
	if !strings.Contains(got, "ALTER TYPE SET") {
		t.Fatalf("comment normalization left unusable keyword spacing: %q", got)
	}
	if _, err := stripGraphTypeComments("SHOW CURRENT GRAPH TYPE /* open"); err == nil || !strings.Contains(err.Error(), "unterminated block comment") {
		t.Fatalf("unterminated block comment error = %v", err)
	}
	if trailingSlash, err := stripGraphTypeComments("tail/"); err != nil || trailingSlash != "tail/" {
		t.Fatalf("trailing slash normalization = %q, err=%v", trailingSlash, err)
	}
}

func TestGraphTypeSetReplacesStandaloneConstraints(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT legacy_name FOR (n:Legacy) REQUIRE n.name IS UNIQUE`); err != nil {
		t.Fatalf("create standalone constraint: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: STRING NOT NULL}) }`); err != nil {
		t.Fatalf("replace standalone constraint with graph type: %v", err)
	}
	if _, err := d.Query(`CREATE (:Legacy {name: "same"}), (:Legacy {name: "same"})`); err != nil {
		t.Fatalf("SET retained standalone uniqueness constraint: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("SET did not enforce the replacement graph type: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Legacy {name: "same"})`); err != nil {
		t.Fatalf("reopened database restored replaced standalone constraint: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("reopened graph type lost property enforcement: %v", err)
	}
}

func TestGraphTypeSetRestoresStandaloneConstraintsWhenPersistenceFails(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT legacy_name FOR (n:Legacy) REQUIRE n.name IS UNIQUE`); err != nil {
		t.Fatalf("create standalone constraint: %v", err)
	}
	store := d.schemaStore
	d.schemaStore = failGraphTypeSaveStore{schemaStore: store}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: STRING NOT NULL}) }`); err == nil {
		t.Fatal("SET succeeded despite graph type persistence failure")
	}
	d.schemaStore = store
	if _, err := d.Query(`CREATE (:Legacy {name: "same"}), (:Legacy {name: "same"})`); err == nil || !strings.Contains(err.Error(), "constraint") {
		t.Fatalf("failed SET did not restore standalone constraint enforcement: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "legacy_name") || strings.Contains(shown.Rows[0][0].(string), "Person") {
		t.Fatalf("failed SET changed the live graph type: %#v, err=%v", shown, err)
	}
}

func TestGraphTypeAdvancedDeclarationsAndConstraintLifecycle(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	set := `ALTER CURRENT GRAPH TYPE SET {
		(:Person => :Resident {name :: STRING NOT NULL, employeeId :: INTEGER IS KEY}),
		(:Person)-[:LIVES_IN => {since :: INTEGER NOT NULL}]->(:Room),
		CONSTRAINT company_code FOR (c:Company) REQUIRE c.code IS KEY
	}`
	if _, err := d.Query(set); err != nil {
		t.Fatalf("SET advanced graph type: %v", err)
	}
	if _, err := d.Query(`CREATE (p:Person:Resident {name: "Ada", employeeId: 7}), (r:Room), (p)-[:LIVES_IN {since: 2020}]->(r), (:Company {code: "acme"})`); err != nil {
		t.Fatalf("valid declared elements rejected: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident {name: "Grace", employeeId: 7})`); err == nil {
		t.Fatal("duplicate graph-type key accepted")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person =>{name :: INTEGER}) }`); err == nil {
		t.Fatal("SET accepted a graph type incompatible with existing data")
	}
	if _, err := d.Query(`CREATE (:Person {name: "Lin", employeeId: 8})`); err == nil {
		t.Fatal("missing implied label accepted")
	}

	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (:Park =>{name :: STRING}) }`); err != nil {
		t.Fatalf("ADD graph type element: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ALTER { (:Person)-[:LIVES_IN => {since :: INTEGER NOT NULL}]->(:Room) }`); err != nil {
		t.Fatalf("ALTER relationship element type: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ALTER { (:Person => :Resident {name :: STRING, employeeId :: INTEGER}) }`); err != nil {
		t.Fatalf("ALTER graph type element: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident {name: "Katherine", employeeId: 9})`); err != nil {
		t.Fatalf("ALTER did not preserve key constraint: %v", err)
	}
	if _, err := d.Query(`DROP CONSTRAINT company_code`); err != nil {
		t.Fatalf("DROP named graph-type constraint: %v", err)
	}
	if _, err := d.Query(`CREATE (:Company {code: "acme"})`); err != nil {
		t.Fatalf("dropped graph-type key still enforced: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Park =>) }`); err != nil {
		t.Fatalf("DROP graph type element: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ALTER { (:Person => :Resident {employeeId :: INTEGER}) }`); err != nil {
		t.Fatalf("ALTER graph type to remove a property: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ALTER { (:Person)-[:LIVES_IN =>]->(:Room) }`); err != nil {
		t.Fatalf("ALTER relationship type to remove a property: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { ()-[:LIVES_IN =>]->() }`); err != nil {
		t.Fatalf("DROP relationship element type: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v err=%v", shown, err)
	}
	spec, _ := shown.Rows[0][0].(string)
	if strings.Contains(spec, "Park") || strings.Contains(spec, "company_code") || strings.Contains(spec, "LIVES_IN") || strings.Contains(spec, "name :: STRING") {
		t.Fatalf("dropped graph-type declarations remain in catalog: %s", spec)
	}
}

func TestDropGraphTypeElementRemovesWholeElementByName(t *testing.T) {
	elements := []graphTypeElement{
		{Name: "Person", Properties: []graphTypeProperty{{Name: "id", Type: "INTEGER"}}},
		{Name: "City", Properties: []graphTypeProperty{{Name: "name", Type: "STRING"}}},
	}
	caseMismatch := dropGraphTypeElement(elements, graphTypeElement{Name: "PERSON"})
	if len(caseMismatch) != 2 || caseMismatch[0].Name != "Person" || caseMismatch[1].Name != "City" {
		t.Fatalf("case-mismatched drop changed elements: %#v", caseMismatch)
	}
	got := dropGraphTypeElement(elements, graphTypeElement{Name: "Person"})
	if len(got) != 1 || got[0].Name != "City" {
		t.Fatalf("drop by exact identifying name = %#v; want only City", got)
	}
	unchanged := dropGraphTypeElement(got, graphTypeElement{Name: "Missing"})
	if len(unchanged) != 1 || unchanged[0].Name != "City" {
		t.Fatalf("drop of missing element changed slice: %#v", unchanged)
	}
}

func TestGraphTypeRequirementAliasesMustMatchDeclaredVariables(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	invalid := []string{
		`ALTER CURRENT GRAPH TYPE SET { (:Person =>{id :: INTEGER}) REQUIRE p.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { (p:Person =>{id :: INTEGER}) REQUIRE other.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { (p:Person =>{id :: INTEGER}) REQUIRE P.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT person_key FOR (p:Person) REQUIRE other.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT person_case_key FOR (p:Person) REQUIRE P.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT relationship_key FOR ()-[r:LINKS]->() REQUIRE other.id IS RELATIONSHIP KEY }`,
	}
	for _, query := range invalid {
		if _, err := d.Query(query); err == nil {
			t.Errorf("accepted graph type requirement with undeclared or mismatched variable: %s", query)
		}
		shown, showErr := d.Query(`SHOW CURRENT GRAPH TYPE`)
		if showErr != nil || shown.Rows[0][0] != "{}" {
			t.Errorf("invalid graph type requirement modified the catalog: %#v, err=%v", shown, showErr)
		}
	}

	valid := []string{
		`ALTER CURRENT GRAPH TYPE SET { (p:Person =>{id :: INTEGER}) REQUIRE p.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT relationship_key FOR ()-[r:LINKS]->() REQUIRE r.id IS RELATIONSHIP KEY }`,
	}
	for _, query := range valid {
		if _, err := d.Query(query); err != nil {
			t.Errorf("rejected graph type requirement using its declared variable: %s: %v", query, err)
		}
	}
}

func TestGraphTypeDropFullDefinitionSeparatesConstraints(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Account => {id :: INTEGER IS KEY, email :: STRING IS UNIQUE}) }`); err != nil {
		t.Fatalf("set graph type with identifying constraints: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Account => {id :: INTEGER, email :: STRING}) }`); err != nil {
		t.Fatalf("DROP rejected the full element type without separate key/uniqueness constraints: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v, %v", shown, err)
	}
	specification := shown.Rows[0][0].(string)
	if strings.Contains(specification, "(:`Account` =>") || !strings.Contains(specification, "IS KEY") || !strings.Contains(specification, "IS UNIQUE") {
		t.Fatalf("DROP did not detach key/uniqueness constraints from the removed element type: %s", specification)
	}
	if _, err := d.Query(`CREATE (:Account {id: 1, email: "first"})`); err != nil {
		t.Fatalf("detached key/uniqueness constraints rejected valid data: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Account {email: "missing-key"})`,
		`CREATE (:Account {id: 1, email: "second"})`,
		`CREATE (:Account {id: 2, email: "first"})`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("detached key/uniqueness constraint was not enforced for %q", query)
		}
	}
}

func TestGraphTypeDropFullDefinitionRemovesDependentPropertyRules(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Product => {sku :: STRING NOT NULL}) }`); err != nil {
		t.Fatalf("set graph type with dependent property rules: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Product => {sku :: STRING}) }`); err != nil {
		t.Fatalf("DROP rejected the full property type while omitting its dependent existence rule: %v", err)
	}
	if _, err := d.Query(`CREATE (:Product), (:Product {sku: 42})`); err != nil {
		t.Fatalf("DROP did not remove property rules owned by the element type: %v", err)
	}
}

func TestRelationshipGraphTypeDropFullDefinitionSeparatesConstraints(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person)-[:HAS => {id :: INTEGER IS KEY, code :: STRING IS UNIQUE}]->(:Pet) }`); err != nil {
		t.Fatalf("set relationship graph type with key and uniqueness constraints: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Person)-[:HAS => {id :: INTEGER, code :: STRING}]->(:Pet) }`); err != nil {
		t.Fatalf("DROP rejected full relationship definition without separate key/uniqueness constraints: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v, %v", shown, err)
	}
	specification := shown.Rows[0][0].(string)
	if strings.Contains(specification, "[:`HAS` =>") || !strings.Contains(specification, "IS KEY") || !strings.Contains(specification, "IS UNIQUE") {
		t.Fatalf("DROP did not retain relationship key/uniqueness constraints separately: %s", specification)
	}
	if _, err := d.Query(`CREATE (:Person)-[:HAS {id: 1, code: "first"}]->(:Pet)`); err != nil {
		t.Fatalf("detached relationship constraints rejected valid data: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Person)-[:HAS {code: "missing-key"}]->(:Pet)`,
		`CREATE (:Person)-[:HAS {id: 1, code: "second"}]->(:Pet)`,
		`CREATE (:Person)-[:HAS {id: 2, code: "first"}]->(:Pet)`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("detached relationship key/uniqueness constraint was not enforced for %q", query)
		}
	}
}

func TestShowConstraintsIncludesGraphTypeGeneratedConstraintsAndMetadata(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	specification := `ALTER CURRENT GRAPH TYPE SET {
		(:Person => :Resident&:Employee {name :: STRING NOT NULL, id :: INTEGER IS KEY}),
		(:City =>{name :: STRING}),
		(:Person)-[:LIVES_IN => {since :: DATE NOT NULL}]->(:City),
		CONSTRAINT city_name FOR (c:City) REQUIRE c.name IS UNIQUE,
		CONSTRAINT company_code FOR (c:Company) REQUIRE c.code IS KEY,
		CONSTRAINT resident_email FOR (r:Resident) REQUIRE r.email IS :: STRING
	}`
	if _, err := d.Query(specification); err != nil {
		t.Fatalf("set graph type: %v", err)
	}
	result, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil {
		t.Fatalf("SHOW CONSTRAINTS: %v", err)
	}
	column := map[string]int{}
	for index, name := range result.Columns {
		column[name] = index
	}
	for _, required := range []string{"type", "entityType", "labelsOrTypes", "properties", "propertyType", "enforcedLabel", "classification", "createStatement"} {
		if _, ok := column[required]; !ok {
			t.Fatalf("SHOW CONSTRAINTS omitted graph-type column %q: %v", required, result.Columns)
		}
	}
	find := func(kind, element, property, enforcedLabel string) []any {
		t.Helper()
		for _, row := range result.Rows {
			if row[column["type"]] != kind || !reflect.DeepEqual(row[column["labelsOrTypes"]], []any{element}) {
				continue
			}
			if property != "" && !reflect.DeepEqual(row[column["properties"]], []any{property}) {
				continue
			}
			if enforcedLabel != "" && row[column["enforcedLabel"]] != enforcedLabel {
				continue
			}
			return row
		}
		return nil
	}
	checks := []struct {
		kind, element, property, enforcedLabel, classification string
	}{
		{"NODE_PROPERTY_TYPE", "Person", "name", "", "dependent"},
		{"NODE_PROPERTY_EXISTENCE", "Person", "name", "", "dependent"},
		{"NODE_KEY", "Person", "id", "", "undesignated"},
		{"NODE_LABEL_EXISTENCE", "Person", "", "Resident", "dependent"},
		{"NODE_LABEL_EXISTENCE", "Person", "", "Employee", "dependent"},
		{"RELATIONSHIP_PROPERTY_TYPE", "LIVES_IN", "since", "", "dependent"},
		{"RELATIONSHIP_PROPERTY_EXISTENCE", "LIVES_IN", "since", "", "dependent"},
		{"RELATIONSHIP_SOURCE_LABEL", "LIVES_IN", "", "Person", "dependent"},
		{"RELATIONSHIP_TARGET_LABEL", "LIVES_IN", "", "City", "dependent"},
		{"NODE_PROPERTY_UNIQUENESS", "City", "name", "", "undesignated"},
		{"NODE_KEY", "Company", "code", "", "undesignated"},
		{"NODE_PROPERTY_TYPE", "Resident", "email", "", "independent"},
	}
	for _, check := range checks {
		row := find(check.kind, check.element, check.property, check.enforcedLabel)
		if row == nil {
			t.Errorf("SHOW CONSTRAINTS omitted %s on %s.%s enforcedLabel=%s: %#v", check.kind, check.element, check.property, check.enforcedLabel, result.Rows)
			continue
		}
		if row[column["classification"]] != check.classification {
			t.Errorf("%s on %s classification = %v, want %s", check.kind, check.element, row[column["classification"]], check.classification)
		}
		if check.classification == "independent" && row[column["createStatement"]] == nil {
			t.Errorf("independent %s on %s has no executable createStatement", check.kind, check.element)
		}
	}
	projected, err := d.Query(`SHOW CONSTRAINTS YIELD type, labelsOrTypes, classification WHERE classification = 'dependent' RETURN type, labelsOrTypes ORDER BY type`)
	if err != nil || projected.RowCount() == 0 {
		t.Fatalf("project graph-type constraints through SHOW pipeline: %#v err=%v", projected, err)
	}
}

func TestGraphTypeImpliedLabelsAcceptISAndColonVariants(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (p IS Person => IS Resident&:Employee {name IS :: STRING}) }`); err != nil {
		t.Fatalf("SET graph type using mixed implied-label syntax: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident:Employee {name: "Ada"})`); err != nil {
		t.Fatalf("valid implied labels rejected: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident {name: "Grace"})`); err == nil || !strings.Contains(err.Error(), "must also have label :Employee") {
		t.Fatalf("missing implied label was not enforced: %v", err)
	}
}

func TestGraphTypeGrammarUsesDocumentedISImpliesFormsAndEnforcesThem(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	definition := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(person IS Person IMPLIES IS Resident&:Employee {name IS TYPED STRING NOT NULL}),
		(company IS Company =>{name IS :: STRING NOT NULL}),
		(person)-[employment IS EMPLOYED_BY IMPLIES {since IS :: DATE NOT NULL}]->(company)
	}`
	if _, err := d.Query(definition); err != nil {
		t.Fatalf("set graph type using documented IS/IMPLIES forms: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Resident:Employee {name: "Ada"})-[:EMPLOYED_BY {since: date("2026-01-01")}]->(:Company {name: "Acme"})`); err != nil {
		t.Fatalf("valid graph matching implied labels and aliased endpoints rejected: %v", err)
	}
	for _, invalid := range []string{
		`CREATE (:Person:Resident {name: "missing implied label"})`,
		`CREATE (:Person:Resident:Employee {name: "Bob"})-[:EMPLOYED_BY {since: "not a date"}]->(:Company {name: "Acme"})`,
	} {
		if _, err := d.Query(invalid); err == nil {
			t.Errorf("graph type accepted invalid documented-form data: %s", invalid)
		}
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "EMPLOYED_BY") {
		t.Fatalf("SHOW after documented-form SET = %#v, err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person:Resident:Employee {name: "Grace"})-[:EMPLOYED_BY {since: date("2026-02-01")}]->(:Company {name: "Acme"})`); err != nil {
		t.Fatalf("persisted graph type rejected valid documented-form data: %v", err)
	}
}

func TestSingleFileGraphTypeRequiresNodeOrRelationshipDefinitionContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-structure.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	valid := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:Person => :Resident),
		(:Company =>{id :: INTEGER}),
		(:Person)-[:KNOWS =>]->(),
		()-[:HAS_ID => {id :: INTEGER}]->()
	}`
	if _, err := database.Query(valid); err != nil {
		t.Fatalf("valid graph type using label-only and property-only content rejected: %v", err)
	}
	before, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || before.RowCount() != 1 {
		t.Fatalf("SHOW baseline graph type = %#v, err=%v", before, err)
	}
	for _, query := range []string{
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:MissingNodeArrow {id :: INTEGER}) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:MissingRelationshipArrow {id :: INTEGER}]->() }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:BareNode =>) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:BareNode =>{}) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:BareRelationship =>]->() }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { ()-[:BareRelationship =>{}]->() }`,
	} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("graph type accepted an element without implied labels, typed endpoints, or properties: %s", query)
		}
	}
	after, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || after.RowCount() != 1 || after.Rows[0][0] != before.Rows[0][0] {
		t.Fatalf("rejected graph type declarations changed persisted schema: before=%#v after=%#v err=%v", before, after, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	reopened, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || reopened.RowCount() != 1 || reopened.Rows[0][0] != before.Rows[0][0] {
		t.Fatalf("single-file graph type after reopen = %#v, want %#v; err=%v", reopened, before.Rows[0][0], err)
	}
}

func TestValidateGraphTypeElementContent(t *testing.T) {
	for _, test := range []struct {
		name       string
		entityType string
		element    graphTypeElement
		wantError  bool
	}{
		{name: "node implied label", entityType: "NODE", element: graphTypeElement{ImpliedLabels: []string{"Resident"}}},
		{name: "node properties", entityType: "NODE", element: graphTypeElement{Properties: []graphTypeProperty{{Name: "name"}}}},
		{name: "node both forms", entityType: "NODE", element: graphTypeElement{ImpliedLabels: []string{"Resident"}, Properties: []graphTypeProperty{{Name: "name"}}}},
		{name: "empty node", entityType: "NODE", wantError: true},
		{name: "relationship source type", entityType: "RELATIONSHIP", element: graphTypeElement{SourceLabels: []string{"Person"}}},
		{name: "relationship target type", entityType: "RELATIONSHIP", element: graphTypeElement{TargetLabels: []string{"City"}}},
		{name: "relationship source alias", entityType: "RELATIONSHIP", element: graphTypeElement{SourceAlias: "person"}},
		{name: "relationship target alias", entityType: "RELATIONSHIP", element: graphTypeElement{TargetAlias: "city"}},
		{name: "relationship properties", entityType: "RELATIONSHIP", element: graphTypeElement{Properties: []graphTypeProperty{{Name: "since"}}}},
		{name: "relationship empty", entityType: "RELATIONSHIP", wantError: true},
		{name: "unknown entity", entityType: "PATH", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateGraphTypeElementContent(test.entityType, test.element)
			if (err != nil) != test.wantError {
				t.Fatalf("validateGraphTypeElementContent(%q, %#v) error=%v; want error=%t", test.entityType, test.element, err, test.wantError)
			}
		})
	}
}

func TestGraphTypeImpliedLabelKeepsAmpersandInsideQuotedIdentifier(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET { (:Person => :`R&D Resident`&:`R``&D` {name :: STRING NOT NULL}) }"); err != nil {
		t.Fatalf("SET graph type with ampersand in quoted implied label: %v", err)
	}
	if _, err := d.Query("CREATE (:Person:`R&D Resident`:`R``&D` {name: 'Ada'})"); err != nil {
		t.Fatalf("quoted implied label containing ampersand was not enforced as one label: %v", err)
	}
	if _, err := d.Query("CREATE (:Person:`R&D Resident` {name: 'Grace'})"); err == nil || !strings.Contains(err.Error(), "R`&D") {
		t.Fatalf("missing quoted implied label was not enforced: %v", err)
	}
}

func TestSingleFileGraphTypeRejectsEmptyOrMalformedImpliedLabels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "implied-label-grammar.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	invalid := []string{
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident&&:Employee {name :: STRING}) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident&) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident&: ) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident&:Other:Name) }`,
	}
	for _, query := range invalid {
		if _, err := d.Query(query); err == nil {
			t.Errorf("single-file graph type accepted malformed implied-label list %q", query)
		}
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][0] != "{}" {
		t.Fatalf("malformed graph type DDL changed the single-file schema: %#v, err=%v", shown, err)
	}
	if _, err := d.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => IS Resident&:Employee {name :: STRING NOT NULL}), (:Researcher => :`R&D`) }"); err != nil {
		t.Fatalf("valid mixed-form and quoted implied labels rejected: %v", err)
	}
	if _, err := d.Query("CYPHER 25 CREATE (:Person:Resident:Employee {name: \"Ada\"}), (:Researcher:`R&D`)"); err != nil {
		t.Fatalf("valid implied labels were not enforced through the standalone file: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:Person:Resident {name: "Grace"})`); err == nil {
		t.Fatal("single-file graph type allowed a node missing a valid implied label")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen standalone graph type file: %v", err)
	}
	defer d.Close()
	if err := d.CheckIntegrity(); err != nil {
		t.Fatalf("single-file graph type integrity after rejected grammar and reopen: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:Person:Resident:Employee {name: "Reopened"})`); err != nil {
		t.Fatalf("valid graph type did not survive standalone-file reopen: %v", err)
	}
}

func TestSingleFileGraphTypeRejectsEmptyDeclarationItemsAtomically(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "graph-types.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}) }`); err != nil {
		t.Fatalf("seed graph type: %v", err)
	}
	baseline, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || baseline.RowCount() != 1 {
		t.Fatalf("read graph type baseline: %#v err=%v", baseline, err)
	}
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET {, (:Other)}`,
		`ALTER CURRENT GRAPH TYPE SET { (:Other),, (:Another) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Other), }`,
	} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("malformed empty declaration item was accepted: %s", query)
		}
		current, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
		if err != nil || current.RowCount() != 1 || current.Rows[0][0] != baseline.Rows[0][0] {
			t.Fatalf("rejected DDL %q changed graph type: %#v err=%v", query, current, err)
		}
	}
	if _, err := database.Query(`ALTER CURRENT GRAPH TYPE SET { }`); err != nil {
		t.Fatalf("valid empty graph type reset was rejected: %v", err)
	}
}

func TestSingleFilePropertyOnlyRelationshipGraphTypeEnforcesAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "property-only-relationship.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { ()-[:EVENT => {occurredAt :: DATE NOT NULL}]->() }`); err != nil {
		t.Fatalf("set relationship graph type with anonymous endpoints and a property map: %v", err)
	}
	if _, err := database.Query(`CREATE (:ArbitrarySource)-[:EVENT {occurredAt: date("2026-10-05")}]->(:ArbitraryTarget)`); err != nil {
		t.Fatalf("anonymous graph-type endpoints incorrectly constrained node labels: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Other)-[:EVENT]->(:Elsewhere)`,
		`CREATE (:Other)-[:EVENT {occurredAt: "not-a-date"}]->(:Elsewhere)`,
	} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("property-only relationship graph type accepted invalid write %q", query)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen property-only relationship graph type: %v", err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after reopen: %v", err)
	}
	if _, err := database.Query(`CREATE (:ThirdSource)-[:EVENT {occurredAt: date("2026-10-06")}]->(:ThirdTarget)`); err != nil {
		t.Fatalf("persisted property-only relationship type rejected valid write: %v", err)
	}
	if _, err := database.Query(`CREATE (:ThirdSource)-[:EVENT {occurredAt: 42}]->(:ThirdTarget)`); err == nil {
		t.Fatal("persisted property-only relationship type accepted a wrong property type")
	}
	shown, err := database.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "occurredAt` :: DATE NOT NULL") {
		t.Fatalf("persisted property-only relationship graph type = %#v, err=%v", shown, err)
	}
}

func TestParseGraphTypeSpecificationErrorPaths(t *testing.T) {
	for _, spec := range []string{
		`(:Person) /* unterminated`,
		`CONSTRAINT bad_options FOR (n:Person) REQUIRE n.id IS KEY OPTIONS {indexProvider: 'unknown'}`,
		`(:Person)-[:KNOWS]->(:Person) REQUIRE (n.id) IS KEY`,
	} {
		if _, err := parseGraphTypeSpecification(spec); err == nil {
			t.Errorf("malformed graph type specification was accepted: %s", spec)
		}
	}
}

func TestParseGraphTypeImpliedLabelsValidatesAllMembers(t *testing.T) {
	if labels, valid := parseGraphTypeImpliedLabels(" \t"); !valid || len(labels) != 0 {
		t.Fatalf("empty implied-label suffix = %#v, %v; want no labels and valid", labels, valid)
	}
	for _, input := range []string{
		"Label",
		"IS Resident&:Employee",
		":`R&D`& IS `Other``&Label`",
	} {
		labels, valid := parseGraphTypeImpliedLabels(input)
		if !valid || len(labels) == 0 {
			t.Errorf("parseGraphTypeImpliedLabels(%q) = %#v, %v; want valid labels", input, labels, valid)
		}
	}
	for _, input := range []string{"&Label", "Label&", "Label&&Other", "Label&: ", "IS ", "Label&not-a-label"} {
		if labels, valid := parseGraphTypeImpliedLabels(input); valid {
			t.Errorf("parseGraphTypeImpliedLabels(%q) accepted malformed members %#v", input, labels)
		}
	}
	if _, valid := parseGraphTypeNode("(:Person {not a property})"); valid {
		t.Fatal("parseGraphTypeNode accepted a malformed property declaration")
	}
	for _, whitespace := range []byte{' ', '\t', '\n', '\r'} {
		if !isGraphTypeWhitespace(whitespace) {
			t.Errorf("isGraphTypeWhitespace(%q) = false", whitespace)
		}
	}
	if isGraphTypeWhitespace('x') {
		t.Fatal("isGraphTypeWhitespace accepted a non-whitespace byte")
	}
}

func TestGraphTypeDoesNotTreatQuotedPropertyTextAsImplication(t *testing.T) {
	specification := "{ (:Product => {`cost => value` :: INTEGER, `notes IMPLIES details` :: STRING}) }"
	parsed, err := parseGraphTypeSpecification(specification)
	if err != nil {
		t.Fatalf("parse graph type with implication-like quoted properties: %v", err)
	}
	if len(parsed.Nodes) != 1 || len(parsed.Nodes[0].ImpliedLabels) != 0 || len(parsed.Nodes[0].Properties) != 2 {
		t.Fatalf("quoted property text changed graph type structure: %#v", parsed.Nodes)
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET " + specification); err != nil {
		t.Fatalf("persist graph type with implication-like quoted properties: %v", err)
	}
	if _, err := d.Query("CREATE (:Product {`cost => value`: 12, `notes IMPLIES details`: 'ok'})"); err != nil {
		t.Fatalf("create node with quoted implication-like properties: %v", err)
	}
}

func TestGraphTypeCompositeRequirementKeepsCommaInsideQuotedProperty(t *testing.T) {
	specification := "{ (p:Person => :Entity) REQUIRE (p.`given,name.part`, p.id) IS KEY }"
	parsed, err := parseGraphTypeSpecification(specification)
	if err != nil {
		t.Fatalf("parse graph type with comma in quoted REQUIRE property: %v", err)
	}
	if len(parsed.Constraints) != 1 || !reflect.DeepEqual(parsed.Constraints[0].Properties, []string{"given,name.part", "id"}) {
		t.Fatalf("composite graph-type requirement properties = %#v; matches=%#v", parsed.Constraints, graphTypeRequireRE.FindAllStringSubmatch(specification, -1))
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET " + specification); err != nil {
		t.Fatalf("set graph type with comma in quoted REQUIRE property: %v", err)
	}
	if _, err := d.Query("CREATE (:Person:Entity {`given,name.part`: 'Ada', id: 1}), (:Person:Entity {`given,name.part`: 'Ada', id: 2})"); err != nil {
		t.Fatalf("create values with distinct composite key: %v", err)
	}
	if _, err := d.Query("CREATE (:Person:Entity {`given,name.part`: 'Ada', id: 1})"); err == nil {
		t.Fatal("composite graph-type key did not reject a duplicate tuple")
	}
	constraints, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil {
		t.Fatal(err)
	}
	nameIndex, typeIndex, statementIndex := -1, -1, -1
	for index, column := range constraints.Columns {
		if column == "name" {
			nameIndex = index
		}
		if column == "type" {
			typeIndex = index
		}
		if column == "createStatement" {
			statementIndex = index
		}
	}
	var keyName, createStatement string
	for _, row := range constraints.Rows {
		if typeIndex >= 0 && nameIndex >= 0 && statementIndex >= 0 && row[typeIndex] == "NODE_KEY" {
			keyName, _ = row[nameIndex].(string)
			createStatement, _ = row[statementIndex].(string)
			break
		}
	}
	if keyName == "" || createStatement == "" {
		t.Fatalf("composite graph-type key missing from SHOW CONSTRAINTS: %#v", constraints)
	}
	copyDB, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copyDB.Query(createStatement); err != nil {
		_ = copyDB.Close()
		t.Fatalf("SHOW CONSTRAINTS createStatement is not executable: %q: %v", createStatement, err)
	}
	if err := copyDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("DROP CONSTRAINT " + keyName); err != nil {
		t.Fatalf("drop quoted composite graph-type key: %v", err)
	}
	if _, err := d.Query("CREATE (:Person:Entity {`given,name.part`: 'Ada', id: 1})"); err != nil {
		t.Fatalf("DROP CONSTRAINT left the quoted composite key active: %v", err)
	}
}

func TestShowConstraintsRelationshipKeyCreateStatementIsExecutable(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET { CONSTRAINT relation_key FOR ()-[r:`R Type`]-() REQUIRE (r.`external.id`, r.serial) IS RELATIONSHIP KEY }"); err != nil {
		t.Fatalf("set relationship graph-type key: %v", err)
	}
	shown, err := d.Query("SHOW CONSTRAINTS")
	if err != nil {
		t.Fatal(err)
	}
	indices := map[string]int{}
	for i, column := range shown.Columns {
		indices[column] = i
	}
	var statement string
	for _, row := range shown.Rows {
		if row[indices["type"]] == "RELATIONSHIP_KEY" {
			statement, _ = row[indices["createStatement"]].(string)
			break
		}
	}
	if statement == "" {
		t.Fatalf("relationship graph-type key missing from SHOW CONSTRAINTS: %#v", shown)
	}
	copyDB, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if _, err := copyDB.Query(statement); err != nil {
		t.Fatalf("SHOW CONSTRAINTS relationship createStatement is not executable: %q: %v", statement, err)
	}
}

func TestGraphTypeAcceptsBacktickIdentifiersAndEnforcesThem(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET { (p IS `Person Type` => IS `Resident Type` {`display name` IS :: STRING IS KEY}) }"); err != nil {
		t.Fatalf("SET graph type with escaped identifiers: %v", err)
	}
	if _, err := d.Query("CREATE (:`Person Type`:`Resident Type` {`display name`: 'Ada'})"); err != nil {
		t.Fatalf("create node with escaped graph-type identifiers: %v", err)
	}
	if _, err := d.Query("CREATE (:`Person Type`:`Resident Type` {`display name`: 'Ada'})"); err == nil || !strings.Contains(err.Error(), "unique") && !strings.Contains(err.Error(), "key") {
		t.Fatalf("duplicate escaped key was not enforced: %v", err)
	}
	if _, err := d.Query("CREATE (:`Person Type` {`display name`: 'Grace'})"); err == nil || !strings.Contains(err.Error(), "Resident Type") {
		t.Fatalf("missing escaped implied label was not enforced: %v", err)
	}
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT `company key` FOR (c IS `Company Type`) REQUIRE c.`company code` IS KEY }"); err != nil {
		t.Fatalf("ADD named escaped graph-type constraint: %v", err)
	}
	if _, err := d.Query("CREATE (:`Company Type` {`company code`: 'acme'})"); err != nil {
		t.Fatalf("create node covered by escaped named constraint: %v", err)
	}
	if _, err := d.Query("CREATE (:`Company Type` {`company code`: 'acme'})"); err == nil {
		t.Fatal("escaped named graph-type key did not reject duplicates")
	}
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT `company key` }"); err != nil {
		t.Fatalf("DROP named escaped graph-type constraint: %v", err)
	}
	if _, err := d.Query("CREATE (:`Company Type` {`company code`: 'acme'})"); err != nil {
		t.Fatalf("dropped escaped named constraint remains enforced: %v", err)
	}
}

func TestGraphTypeNameManagementRequirementTracksExistingSchemaTokens(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person:Employee {name: 'Ada'})-[:KNOWS {since: 2020}]->(:Person:Employee {name: 'Grace'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => :Employee {name :: STRING}), (:Person)-[:KNOWS => {since :: INTEGER}]->(:Person) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX indexed_name FOR (n:Indexed) ON (n.value)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX indexed_text FOR (n:TextIndexed) ON EACH [n.content]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE VECTOR INDEX indexed_vector FOR (n:VectorIndexed) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE VECTOR INDEX indexed_relationship_vector FOR ()-[r:VectorRelated]-() ON (r.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT indexed_constraint_label FOR (n:ConstraintIndexed) REQUIRE n.id IS KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT indexed_constraint_relationship FOR ()-[r:ConstraintRelated]-() REQUIRE r.id IS RELATIONSHIP KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX indexed_relationship_text FOR ()-[r:FulltextRelated]-() ON EACH [r.content]`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		query string
		want  bool
	}{
		{`ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}), (:Person)-[:KNOWS => {since :: INTEGER}]->(:Person) }`, false},
		{`ALTER CURRENT GRAPH TYPE SET { (:Person => :Employee {name :: STRING}), (:Person)-[:KNOWS => {since :: INTEGER}]->(:Person) }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { (:NewLabel => {name :: STRING}) }`, true},
		{`ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident {name :: STRING}) }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:Person => :NewImpliedLabel {name :: STRING}) }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:Person => {newProperty :: STRING}) }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:Indexed => {value :: STRING}) }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { (:TextIndexed => {content :: STRING}) }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { (:VectorIndexed => {embedding :: VECTOR<FLOAT32>(2)}) }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { ()-[:VectorRelated => {embedding :: VECTOR<FLOAT32>(2)}]->() }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { ()-[:NewRelationshipType => {id :: INTEGER}]->() }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:NewEndpoint)-[:KNOWS => {since :: INTEGER}]->(:Person) }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:Person)-[:KNOWS => {newProperty :: INTEGER}]->(:Person) }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { (:ConstraintIndexed => {id :: INTEGER}) }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { ()-[:ConstraintRelated => {id :: INTEGER}]->() }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { ()-[:FulltextRelated => {content :: STRING}]->() }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT FOR (n:ConstraintIndexed) REQUIRE n.id IS KEY }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT FOR ()-[r:ConstraintRelated]-() REQUIRE r.id IS RELATIONSHIP KEY }`, false},
		{`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT new_key FOR (n:NewLabel) REQUIRE n.newProperty IS KEY }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT new_property FOR (n:ConstraintIndexed) REQUIRE n.newProperty IS KEY }`, true},
		{`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT new_relationship FOR ()-[r:NewConstraintRelationship]-() REQUIRE r.id IS RELATIONSHIP KEY }`, true},
		{`ALTER CURRENT GRAPH TYPE DROP { (:Person =>) }`, false},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			got, err := d.GraphTypeRequiresNameManagement(tc.query)
			if err != nil || got != tc.want {
				t.Fatalf("GraphTypeRequiresNameManagement() = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
	if _, err := d.GraphTypeRequiresNameManagement(`ALTER CURRENT GRAPH TYPE SET { (:Broken =>) }`); err == nil {
		t.Fatal("invalid graph type declaration did not fail token analysis")
	}
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET { not-a-pattern }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Broken => {value :: ANY}) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Broken => {value :: STRING}) } /* unterminated`,
		`ALTER CURRENT GRAPH TYPE UNKNOWN {}`,
	} {
		if _, err := d.GraphTypeRequiresNameManagement(query); err == nil {
			t.Errorf("invalid token-management query %q was accepted", query)
		}
	}
}

func TestGraphTypeAddRejectsDuplicateUnnamedConstraint(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT FOR (p:Person) REQUIRE p.id IS KEY }`); err != nil {
		t.Fatalf("set graph type with unnamed key constraint: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT FOR (p:Person) REQUIRE p.id IS KEY }`); err == nil {
		t.Fatal("ADD accepted a duplicate unnamed graph-type constraint")
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || strings.Count(shown.Rows[0][0].(string), "IS KEY") != 1 {
		t.Fatalf("failed duplicate ADD changed the graph type: %#v err=%v", shown, err)
	}
}

func TestGraphTypeElementNamesRemainCaseSensitiveAcrossDropAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case-sensitive-graph-type.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(p:Person => {name :: STRING}),
		(q:person => {id :: INTEGER})
	}`); err != nil {
		t.Fatalf("set graph type with case-distinct identifying labels: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Person {name: 'Ada'}), (:person {id: 7})`,
		`CREATE (:Person {name: 7})`,
		`CREATE (:person {id: 'seven'})`,
	} {
		_, err := d.Query(query)
		if query == `CREATE (:Person {name: 7})` || query == `CREATE (:person {id: 'seven'})` {
			if err == nil {
				t.Errorf("case-sensitive graph type property enforcement accepted invalid write: %s", query)
			}
		} else if err != nil {
			t.Errorf("case-distinct graph type property enforcement rejected valid write: %s: %v", query, err)
		}
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (p:PERSON =>) }`); err == nil {
		t.Fatal("DROP with case-mismatched identifying label removed a graph type element")
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("show graph type after rejected case-mismatched DROP: %#v, %v", shown, err)
	}
	specification, ok := shown.Rows[0][0].(string)
	if !ok || !strings.Contains(specification, "`Person`") || !strings.Contains(specification, "`person`") {
		t.Fatalf("case-distinct graph type identifiers were merged or lost: %q", specification)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (p:Person =>) }`); err != nil {
		t.Fatalf("drop exact-case graph type element: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 {
		t.Fatalf("show graph type after reopen: %#v, %v", shown, err)
	}
	specification, ok = shown.Rows[0][0].(string)
	if !ok || strings.Contains(specification, "`Person`") || !strings.Contains(specification, "`person`") {
		t.Fatalf("exact-case DROP did not persist while preserving :person: %q", specification)
	}
}

func TestGraphTypeAllowsIndependentUniqueAndKeyConstraintsOnIdentifyingElements(t *testing.T) {
	t.Run("constraint exists before element type", func(t *testing.T) {
		d, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.Query(`CREATE CONSTRAINT account_name FOR (a:Account) REQUIRE a.name IS UNIQUE`); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (:Account => :Entity {name :: STRING}) }`); err != nil {
			t.Fatalf("element type rejected pre-existing independent uniqueness constraint: %v", err)
		}
		if _, err := d.Query(`CREATE (:Account {name: "same"}), (:Account {name: "same"})`); err == nil {
			t.Fatal("pre-existing unique constraint stopped enforcing after graph type ADD")
		}
	})

	t.Run("graph-type constraint on identifying element", func(t *testing.T) {
		d, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Account => :Entity {name :: STRING}) }`); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT account_name FOR (a:Account) REQUIRE a.name IS UNIQUE }`); err != nil {
			t.Fatalf("graph-type constraint on identifying label rejected: %v", err)
		}
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT employee_name FOR (e:Employee) REQUIRE e.name IS UNIQUE }`); err != nil {
			t.Fatalf("constraint on non-identifying label rejected: %v", err)
		}
		if _, err := d.Query(`CREATE CONSTRAINT account_email FOR (a:Account) REQUIRE a.email IS KEY`); err != nil {
			t.Fatalf("ordinary key constraint on identifying label rejected: %v", err)
		}
		if _, err := d.Query(`CREATE CONSTRAINT account_address FOR (a:Account) REQUIRE a.address IS :: STRING`); err == nil || !strings.Contains(err.Error(), "Independent constraints cannot be defined on label `Account`") {
			t.Fatalf("independent property type constraint on identifying label was not rejected: %v", err)
		}
		if _, err := d.Query(`CREATE (:Account:Entity {name: "A", email: "same"}), (:Account:Entity {name: "B", email: "same"})`); err == nil {
			t.Fatal("independent key constraint on identifying label was not enforced")
		}
	})

	t.Run("relationship constraints", func(t *testing.T) {
		d, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.Query(`CREATE CONSTRAINT relationship_code FOR ()-[r:LINKS]-() REQUIRE r.code IS REL KEY`); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { ()-[:LINKS => {code :: STRING}]->() }`); err != nil {
			t.Fatalf("relationship element type rejected pre-existing unique constraint: %v", err)
		}
		if _, err := d.Query(`CREATE ()-[:LINKS {code: "same"}]->(), ()-[:LINKS {code: "same"}]->()`); err == nil {
			t.Fatal("pre-existing relationship key constraint stopped enforcing after graph type ADD")
		}
		if _, err := d.Query(`CREATE ()-[:LINKS]->()`); err == nil {
			t.Fatal("pre-existing relationship key constraint stopped requiring its property after graph type ADD")
		}
		if _, err := d.Query(`CREATE ()-[:LINKS {code: 42}]->()`); err == nil {
			t.Fatal("graph type ADD did not enforce the relationship property type")
		}
	})
}

func TestSingleFileGraphTypeAddRespectsPreexistingIndependentConstraintKinds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-constraint-binding.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT independent_key FOR (n:IndependentKey) REQUIRE n.code IS KEY`); err != nil {
		t.Fatalf("create independent key before element type: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (:IndependentKey => {code :: STRING, title :: STRING NOT NULL}) }`); err != nil {
		t.Fatalf("ADD over a pre-existing key constraint should be allowed: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT independent_required FOR (n:IndependentRequired) REQUIRE n.code IS NOT NULL`); err != nil {
		t.Fatalf("create independent existence constraint before rejected ADD: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT independent_relationship_required FOR ()-[r:IndependentRelationshipRequired]-() REQUIRE r.code IS NOT NULL`); err != nil {
		t.Fatalf("create independent relationship existence constraint before rejected ADD: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT independent_type FOR (n:IndependentTyped) REQUIRE n.code IS :: STRING`); err != nil {
		t.Fatalf("create independent property-type constraint before rejected ADD: %v", err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT independent_relationship_type FOR ()-[r:IndependentRelationshipTyped]-() REQUIRE r.code IS :: STRING`); err != nil {
		t.Fatalf("create independent relationship property-type constraint before rejected ADD: %v", err)
	}
	before, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (:IndependentRequired => {code :: STRING}) }`); err == nil {
		t.Fatal("ADD over a pre-existing property-existence constraint should be rejected")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { ()-[:IndependentRelationshipRequired => {code :: STRING}]->() }`); err == nil {
		t.Fatal("ADD over a pre-existing relationship property-existence constraint should be rejected")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { (:IndependentTyped => {code :: STRING}) }`); err == nil {
		t.Fatal("ADD over a pre-existing property-type constraint should be rejected")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { ()-[:IndependentRelationshipTyped => {code :: STRING}]->() }`); err == nil {
		t.Fatal("ADD over a pre-existing relationship property-type constraint should be rejected")
	}
	after, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("rejected ADD changed graph type: before=%#v after=%#v", before.Rows, after.Rows)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	reopened, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Rows, reopened.Rows) {
		t.Fatalf("single-file graph type changed after reopen: before=%#v reopened=%#v", before.Rows, reopened.Rows)
	}
}

func TestDroppingRelationshipElementTypeRetainsAndPersistsKeyConstraints(t *testing.T) {
	root := t.TempDir()
	d, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		()-[:LINKS => {code :: STRING IS UNIQUE, serial :: INTEGER IS RELATIONSHIP KEY}]->()
	}`); err != nil {
		t.Fatalf("set relationship graph type with inline constraints: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { ()-[:LINKS =>]->() }`); err != nil {
		t.Fatalf("drop relationship graph type: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	specification := shown.Rows[0][0].(string)
	for _, required := range []string{"code", "IS UNIQUE", "serial", "IS KEY"} {
		if !strings.Contains(strings.ToUpper(specification), strings.ToUpper(required)) {
			t.Fatalf("dropped relationship type lost retained constraint %q: %s", required, specification)
		}
	}
	if strings.Contains(specification, "LINKS =>") {
		t.Fatalf("dropped relationship element type remains in specification: %s", specification)
	}
	if _, err := d.Query(`CREATE ()-[:LINKS {code: "same", serial: 1}]->()`); err != nil {
		t.Fatalf("first relationship violating no retained constraint was rejected: %v", err)
	}
	for _, duplicate := range []string{
		`CREATE ()-[:LINKS {code: "same", serial: 2}]->()`,
		`CREATE ()-[:LINKS {code: "other", serial: 1}]->()`,
	} {
		if _, err := d.Query(duplicate); err == nil {
			t.Errorf("retained relationship key/unique constraint accepted %q", duplicate)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(root)
	if err != nil {
		t.Fatalf("reopen graph type catalog: %v", err)
	}
	defer d.Close()
	shown, err = d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	specification = shown.Rows[0][0].(string)
	if !strings.Contains(specification, "IS UNIQUE") || !strings.Contains(specification, "IS KEY") {
		t.Fatalf("reopened graph type lost detached relationship constraints: %s", specification)
	}
	if _, err := d.Query(`CREATE ()-[:LINKS {code: "same", serial: 3}]->()`); err == nil {
		t.Fatal("reopened graph type catalog did not enforce retained relationship uniqueness")
	}
}

func TestGraphTypeAcceptsNestedAndUnionTypes(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Typed =>{value :: INTEGER | STRING, names :: LIST<STRING NOT NULL>}) }`); err != nil {
		t.Fatalf("SET union/list types: %v", err)
	}
	for _, create := range []string{
		`CREATE (:Typed {value: 4, names: ["Ada", "Grace"]})`,
		`CREATE (:Typed {value: "four", names: []})`,
	} {
		if _, err := d.Query(create); err != nil {
			t.Fatalf("valid graph-type value rejected by %q: %v", create, err)
		}
	}
	if _, err := d.Query(`CREATE (:Typed {value: true, names: ["Ada"]})`); err == nil {
		t.Fatal("value outside declared union accepted")
	}
	if _, err := d.Query(`CREATE (:Typed {value: 5, names: ["Ada", null]})`); err == nil {
		t.Fatal("null in NOT NULL list element accepted")
	}
}

func TestGraphTypePreservesNotNullAlongsideInlineUniqueness(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:UniqueRequired => {id :: STRING NOT NULL IS UNIQUE}) }`); err != nil {
		t.Fatalf("set graph type with combined NOT NULL and UNIQUE: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:UniqueRequired)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("inline UNIQUE discarded NOT NULL: missing property error = %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:UniqueRequired {id: 'one'})`); err != nil {
		t.Fatalf("valid unique required value rejected: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:UniqueRequired {id: 'one'})`); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("inline UNIQUE did not reject duplicate after preserving NOT NULL: %v", err)
	}
}

func TestGraphTypeValueMatcherSupportedAndRejectedTypes(t *testing.T) {
	cases := []struct {
		name  string
		value any
		typ   string
		want  bool
	}{
		{"integer", int64(1), "INTEGER", true},
		{"float", float64(1), "FLOAT", true},
		{"string", "x", "STRING", true},
		{"boolean", true, "BOOLEAN", true},
		{"date", cypher.DateValue{}, "DATE", true},
		{"datetime", cypher.DateTimeValue{}, "ZONED DATETIME", true},
		{"local datetime", cypher.LocalDateTimeValue{}, "LOCAL DATETIME", true},
		{"time", cypher.TimeValue{}, "ZONED TIME", true},
		{"local time", cypher.LocalTimeValue{}, "LOCAL TIME", true},
		{"duration", cypher.DurationValue{}, "DURATION", true},
		{"point", cypher.PointValue{}, "POINT", true},
		{"vector typed", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR", true},
		{"vector legacy mismatch", "x", "VECTOR", false},
		{"ordinary list is not a vector", []any{float64(1), float64(2)}, "VECTOR<FLOAT64>(2)", false},
		{"typed vector coordinate mismatch", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR<FLOAT64>(2)", false},
		{"vector dimension", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR<FLOAT32>(2)", true},
		{"vector cypher float list", graph.NewVector("FLOAT64", []any{float64(1), float64(2)}), "VECTOR<FLOAT64>(2)", true},
		{"vector cypher integer list", graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR<INTEGER>(2)", true},
		{"vector integer8 limits", graph.NewVector("INTEGER8", []any{int64(-128), int64(127)}), "VECTOR<INTEGER8>(2)", true},
		{"vector integer8 underflow", graph.NewVector("INTEGER8", []any{int64(-129), int64(127)}), "VECTOR<INTEGER8>(2)", false},
		{"vector integer8 overflow", graph.NewVector("INTEGER8", []any{int64(-128), int64(128)}), "VECTOR<INTEGER8>(2)", false},
		{"vector integer16 limits", graph.NewVector("INTEGER16", []any{int64(-32768), int64(32767)}), "VECTOR<INTEGER16>(2)", true},
		{"vector integer32 limits", graph.NewVector("INTEGER32", []any{int64(-2147483648), int64(2147483647)}), "VECTOR<INTEGER32>(2)", true},
		{"vector integer64", graph.NewVector("INTEGER64", []any{int64(-1), int64(1)}), "VECTOR<INTEGER64>(2)", true},
		{"vector float32 overflow", graph.NewVector("FLOAT32", []any{float64(math.MaxFloat32 * 2)}), "VECTOR<FLOAT32>(1)", false},
		{"vector floating rejects integers", []any{int64(1), int64(2)}, "VECTOR<FLOAT>(2)", false},
		{"vector integer rejects floats", []any{float64(1), float64(2)}, "VECTOR<INTEGER>(2)", false},
		{"vector float32 conversion", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR<FLOAT32>(2)", true},
		{"vector malformed type", graph.NewVector("FLOAT64", []any{float64(1)}), "VECTOR<FLOAT", false},
		{"vector float32 conversion", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR<FLOAT32>(2)", true},
		{"vector dimension mismatch", graph.NewVector("FLOAT64", []any{float64(1)}), "VECTOR<FLOAT>(2)", false},
		{"vector coordinate unsupported", graph.NewVector("FLOAT64", []any{float64(1)}), "VECTOR<STRING>", false},
		{"vector type mismatch", "not a vector", "VECTOR<FLOAT>", false},
		{"list with nullable items", []any{"x", nil}, "LIST<STRING>", true},
		{"list with non-null items", []any{"x", nil}, "LIST<STRING NOT NULL>", false},
		{"nested list mismatch", []any{"x", int64(1)}, "LIST<STRING>", false},
		{"list scalar rejected", "x", "LIST<STRING>", false},
		{"list untyped", []int{1}, "LIST", true},
		{"list untyped scalar", 1, "LIST", false},
		{"uuid", cypher.UUIDValue{0xa1, 0xb2, 0xc3, 0xd4, 0xe5, 0xf6, 0x78, 0x90, 0xab, 0xcd, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab}, "UUID", true},
		{"uuid-looking string is still a string", "a1b2c3d4-e5f6-7890-abcd-0123456789ab", "UUID", false},
		{"invalid uuid", "not-uuid", "UUID", false},
		{"any", map[string]any{"x": 1}, "ANY", true},
		{"union second arm", "x", "INTEGER | STRING", true},
		{"union no arm", false, "INTEGER | STRING", false},
		{"unknown type", "x", "UNKNOWN TYPE", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphTypeValueMatches(tc.value, tc.typ); got != tc.want {
				t.Fatalf("graphTypeValueMatches(%T(%v), %q) = %v, want %v", tc.value, tc.value, tc.typ, got, tc.want)
			}
		})
	}
}

func TestGraphTypeDropPrivilegeTracksRemovedConstraints(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Existing {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	setExisting := `ALTER CURRENT GRAPH TYPE SET { (:Existing => {name :: STRING NOT NULL}) }`
	if required, err := database.GraphTypeRequiresDropConstraint(setExisting); err != nil || required {
		t.Fatalf("adding first graph-type constraints needs DROP = %v, err=%v; want false", required, err)
	}
	if _, err := database.Query(setExisting); err != nil {
		t.Fatalf("set initial graph type: %v", err)
	}
	setWithAddition := `ALTER CURRENT GRAPH TYPE SET { (:Existing => {name :: STRING NOT NULL}), (:City => {name :: STRING NOT NULL}) }`
	if required, err := database.GraphTypeRequiresDropConstraint(setWithAddition); err != nil || required {
		t.Fatalf("SET that preserves existing constraints and adds one needs DROP = %v, err=%v; want false", required, err)
	}
	if required, err := database.GraphTypeRequiresDropConstraint(`ALTER CURRENT GRAPH TYPE SET { }`); err != nil || !required {
		t.Fatalf("SET that removes existing graph-type constraints needs DROP = %v, err=%v; want true", required, err)
	}
	addType := `ALTER CURRENT GRAPH TYPE ALTER { (:Existing => {name :: STRING NOT NULL, age :: INTEGER}) }`
	if required, err := database.GraphTypeRequiresDropConstraint(addType); err != nil || required {
		t.Fatalf("ALTER that adds a property constraint needs DROP = %v, err=%v; want false", required, err)
	}
	if _, err := database.Query(addType); err != nil {
		t.Fatalf("ALTER graph type to add a property: %v", err)
	}
	removeType := `ALTER CURRENT GRAPH TYPE ALTER { (:Existing => {age :: INTEGER}) }`
	if required, err := database.GraphTypeRequiresDropConstraint(removeType); err != nil || !required {
		t.Fatalf("ALTER that removes an existing property constraint needs DROP = %v, err=%v; want true", required, err)
	}
	for _, test := range []struct {
		query     string
		want      bool
		wantError bool
	}{
		{query: `ALTER CURRENT GRAPH TYPE ADD {}`, want: false},
		{query: `ALTER CURRENT GRAPH TYPE DROP {}`, want: true},
		{query: `not graph type ddl`, wantError: true},
		{query: `ALTER CURRENT GRAPH TYPE SET { invalid }`, wantError: true},
		{query: `ALTER CURRENT GRAPH TYPE SET { (:Empty => {}) }`, wantError: true},
	} {
		got, err := database.GraphTypeRequiresDropConstraint(test.query)
		if (err != nil) != test.wantError || (err == nil && got != test.want) {
			t.Errorf("GraphTypeRequiresDropConstraint(%q) = %v, %v; want %v, error=%v", test.query, got, err, test.want, test.wantError)
		}
	}
	if _, err := database.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:Endpoint => {id :: INTEGER}),
		(:Endpoint)-[:AUTH_REL => {since :: INTEGER}]->(:Endpoint)
	}`); err != nil {
		t.Fatal(err)
	}
	if required, err := database.GraphTypeRequiresDropConstraint(`ALTER CURRENT GRAPH TYPE ALTER { (:Endpoint)-[:AUTH_REL => {since :: INTEGER, code :: STRING}]->(:Endpoint) }`); err != nil || required {
		t.Fatalf("relationship ALTER adding a property needs DROP = %v, err=%v; want false", required, err)
	}
	if required, err := database.GraphTypeRequiresDropConstraint(`ALTER CURRENT GRAPH TYPE ALTER { (:Endpoint)-[:AUTH_REL => {code :: STRING}]->(:Endpoint) }`); err != nil || !required {
		t.Fatalf("relationship ALTER removing a property needs DROP = %v, err=%v; want true", required, err)
	}
	if required, err := database.GraphTypeRequiresDropConstraint(`ALTER CURRENT GRAPH TYPE ALTER { (:Unknown => {x :: STRING}) }`); err != nil || required {
		t.Fatalf("ALTER with an unmatched node has no known constraint removal: required=%v err=%v", required, err)
	}

	standalone, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer standalone.Close()
	if _, err := standalone.Query(`CREATE CONSTRAINT standalone_id FOR (n:Standalone) REQUIRE n.id IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if required, err := standalone.GraphTypeRequiresDropConstraint(`ALTER CURRENT GRAPH TYPE SET { }`); err != nil || !required {
		t.Fatalf("SET clearing standalone constraints needs DROP = %v, err=%v; want true", required, err)
	}
}

func TestGraphTypeParserHandlesKeySyntaxAndRepeatedElements(t *testing.T) {
	parsed, err := parseGraphTypeSpecification(`{
		(p:Person => :Resident&Resident {name IS :: STRING, region IS TYPED STRING})
		REQUIRE (p.name, p.region) IS KEY,
		(:Person => {name :: STRING, age :: INTEGER NOT NULL}),
		CONSTRAINT company_name FOR (c:Company) REQUIRE c.name IS UNIQUE
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Nodes) != 1 || len(parsed.Constraints) != 2 {
		t.Fatalf("parsed graph type = %#v", parsed)
	}
	person := parsed.Nodes[0]
	if len(person.ImpliedLabels) != 1 || person.ImpliedLabels[0] != "Resident" || len(person.Properties) != 3 {
		t.Fatalf("merged repeated Person element = %#v", person)
	}
	if parsed.Constraints[0].EntityType != "NODE" || !parsed.Constraints[0].Key || len(parsed.Constraints[0].Properties) != 2 {
		t.Fatalf("element key requirement = %#v", parsed.Constraints[0])
	}
	if parsed.Constraints[1].Name != "company_name" || !parsed.Constraints[1].Unique {
		t.Fatalf("named unique constraint = %#v", parsed.Constraints[1])
	}
	if _, err := parseGraphTypeSpecification(`{CONSTRAINT invalid}`); err == nil {
		t.Fatal("malformed graph-type declaration accepted")
	}
	if _, err := parseGraphTypeSpecification(`{-[not a relationship]}`); err == nil {
		t.Fatal("malformed relationship element accepted")
	}
	for _, malformed := range []string{
		`{(:Person)-[:KNOWS]}`,
		`{(:Person)<-[:KNOWS]-(:Person)}`,
		`{(:Person)-[:KNOWS]->not-a-node}`,
		`{(:Person {name :: STRING}) trailing-token}`,
		`{(:Person => :Resident {name :: STRING}) trailing-token}`,
	} {
		if _, err := parseGraphTypeSpecification(malformed); err == nil {
			t.Errorf("malformed graph type accepted: %s", malformed)
		}
	}
	for _, tc := range []struct {
		definition string
		wantType   string
		wantKey    bool
		wantUnique bool
		wantReq    bool
	}{
		{`CONSTRAINT required FOR (n:Label) REQUIRE n.value IS NOT NULL`, "", false, false, true},
		{`CONSTRAINT typed FOR (n:Label) REQUIRE n.value IS :: INTEGER`, "INTEGER", false, false, false},
		{`CONSTRAINT unique FOR ()-[r:LINK]->() REQUIRE r.value IS RELATIONSHIP UNIQUE`, "", false, true, false},
	} {
		constraint, err := parseGraphTypeConstraint(tc.definition)
		if err != nil || constraint == nil || constraint.Type != tc.wantType || constraint.Key != tc.wantKey || constraint.Unique != tc.wantUnique || constraint.Required != tc.wantReq {
			t.Errorf("parseGraphTypeConstraint(%q) = %#v, err=%v", tc.definition, constraint, err)
		}
	}
	if constraint, err := parseGraphTypeConstraint(`CONSTRAINT invalid FOR (n:Label) REQUIRE n.value IS BOGUS`); constraint != nil || err != nil {
		t.Fatalf("invalid constraint was parsed: %#v, err=%v", constraint, err)
	}
}

func TestGraphTypeParserKeepsCommasInsideEscapedBacktickIdentifiers(t *testing.T) {
	specification := "{ (:Quirky => {`given``, name` IS TYPED STRING}), (:Other => {id :: INTEGER}) }"
	parsed, err := parseGraphTypeSpecification(specification)
	if err != nil {
		t.Fatalf("parse graph type with escaped backtick identifier: %v", err)
	}
	if len(parsed.Nodes) != 2 || len(parsed.Nodes[0].Properties) != 1 || parsed.Nodes[0].Properties[0].Name != "given`, name" || parsed.Nodes[0].Properties[0].Type != "STRING" {
		t.Fatalf("escaped identifier split the graph type declaration: %#v", parsed.Nodes)
	}
	if parsed.Nodes[1].Name != "Other" || len(parsed.Nodes[1].Properties) != 1 || parsed.Nodes[1].Properties[0].Name != "id" {
		t.Fatalf("following graph type declaration was corrupted: %#v", parsed.Nodes[1])
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET " + specification); err != nil {
		t.Fatalf("persist graph type with escaped identifier: %v", err)
	}
	if _, err := d.Query("CREATE (:Quirky {`given``, name`: \"ok\"}), (:Other {id: 1})"); err != nil {
		t.Fatalf("valid writes rejected by parsed graph type: %v", err)
	}
	if _, err := d.Query("CREATE (:Quirky {`given``, name`: 1})"); err == nil {
		t.Fatal("graph type did not enforce the parsed escaped-identifier property type")
	}
}

func TestRelationshipGraphTypeAcceptsRelConstraintAbbreviation(t *testing.T) {
	specification := `{ ()-[r:REL => {key :: INTEGER IS REL KEY, handle :: STRING IS REL UNIQUE}]->() }`
	parsed, err := parseGraphTypeSpecification(specification)
	if err != nil {
		t.Fatalf("parse abbreviated relationship constraints: %v", err)
	}
	if len(parsed.Relationships) != 1 || len(parsed.Relationships[0].Properties) != 2 ||
		!parsed.Relationships[0].Properties[0].Key || !parsed.Relationships[0].Properties[0].Required ||
		!parsed.Relationships[0].Properties[1].Unique {
		t.Fatalf("abbreviated relationship constraints were not parsed: %#v", parsed.Relationships)
	}
	for _, test := range []struct {
		query  string
		key    bool
		unique bool
	}{
		{`CONSTRAINT rel_key FOR ()-[r:REL]->() REQUIRE r.key IS REL KEY`, true, false},
		{`CONSTRAINT rel_unique FOR ()-[r:REL]->() REQUIRE r.handle IS REL UNIQUE`, false, true},
	} {
		constraint, err := parseGraphTypeConstraint(test.query)
		if err != nil || constraint == nil || constraint.Key != test.key || constraint.Unique != test.unique {
			t.Errorf("parseGraphTypeConstraint(%q) = %#v, err=%v", test.query, constraint, err)
		}
	}

	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("ALTER CURRENT GRAPH TYPE SET " + specification); err != nil {
		t.Fatalf("set graph type with abbreviated relationship constraints: %v", err)
	}
	if _, err := d.Query(`CREATE ()-[:REL {key: 1, handle: "first"}]->()`); err != nil {
		t.Fatalf("valid relationship rejected by graph type: %v", err)
	}
	if _, err := d.Query(`CREATE ()-[:REL {key: 1, handle: "second"}]->()`); err == nil {
		t.Fatal("IS REL KEY did not reject a duplicate relationship key")
	}
	if _, err := d.Query(`CREATE ()-[:REL {key: 2, handle: "first"}]->()`); err == nil {
		t.Fatal("IS REL UNIQUE did not reject a duplicate relationship value")
	}
}

func TestGraphTypeConstraintQualifiersMatchEntityType(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET { (:Node => {id :: INTEGER IS REL KEY}) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Node => {id :: INTEGER IS RELATIONSHIP UNIQUE}) }`,
		`ALTER CURRENT GRAPH TYPE SET { ()-[:REL => {id :: INTEGER IS NODE KEY}]->() }`,
		`ALTER CURRENT GRAPH TYPE SET { ()-[:REL => {id :: INTEGER IS NODE UNIQUE}]->() }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT bad FOR (n:Node) REQUIRE n.id IS RELATIONSHIP KEY }`,
		`ALTER CURRENT GRAPH TYPE SET { CONSTRAINT bad FOR ()-[r:REL]->() REQUIRE r.id IS NODE UNIQUE }`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("graph type accepted an entity-incompatible key/uniqueness qualifier: %s", query)
		}
	}
}

func TestGraphTypeNodeRejectsTrailingTokensWithoutChangingCatalog(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}) }`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE ADD { (:Company => {name :: STRING}) unexpected }`,
		`ALTER CURRENT GRAPH TYPE ADD { (:Company => :Organization {name :: STRING}) unexpected }`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("malformed graph type DDL succeeded: %s", query)
		}
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "Person") || strings.Contains(shown.Rows[0][0].(string), "Company") {
		t.Fatalf("rejected graph type DDL changed catalog: %#v err=%v", shown, err)
	}
}

func TestValidGraphTypePropertyTypeGrammar(t *testing.T) {
	if !validGraphTypeType("LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>") {
		t.Error("valid union of homogeneous list property types rejected")
	}
	for _, typ := range []string{
		"BOOLEAN", "STRING", "INTEGER", "FLOAT", "DATE", "LOCAL TIME", "ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT", "UUID", "ANY", "ANY NOT NULL", "PROPERTY VALUE", "ANY PROPERTY VALUE", "ANY<INTEGER | STRING>", "LIST<BOOLEAN NOT NULL>", "LIST<STRING NOT NULL>", "LIST<INTEGER NOT NULL>", "LIST<FLOAT NOT NULL>", "LIST<DATE NOT NULL>", "LIST<LOCAL TIME NOT NULL>", "LIST<ZONED TIME NOT NULL>", "LIST<LOCAL DATETIME NOT NULL>", "LIST<ZONED DATETIME NOT NULL>", "LIST<DURATION NOT NULL>", "LIST<POINT NOT NULL>", "LIST<UUID NOT NULL>", "VECTOR<FLOAT32>(3)", "VECTOR<INTEGER8>(3)", "VECTOR<INTEGER16>(3)", "VECTOR<INTEGER32>(3)", "VECTOR<INTEGER64>(3)", "VECTOR<FLOAT64>(4096)", "VECTOR(3, FLOAT32)", "VECTOR(3, INT8)", "VECTOR<INT8>(4096)", "INTEGER | FLOAT | STRING",
	} {
		if !validGraphTypeType(typ) {
			t.Errorf("valid graph type %q rejected", typ)
		}
	}
	for _, typ := range []string{"", "NOT_A_TYPE", "LIST<STRING>", "LIST<UUID>", "LIST<LIST<STRING NOT NULL> NOT NULL>", "LIST<VECTOR<FLOAT32>(2) NOT NULL>", "VECTOR", "VECTOR<FLOAT32>", "VECTOR<FLOAT>(0)", "VECTOR<FLOAT32>(999999999999999999999999999999999)", "VECTOR<FLOAT>(4097)", "VECTOR<STRING>(2)", "VECTOR(0, FLOAT32)", "VECTOR(4097, FLOAT32)", "VECTOR(2, STRING)", "INTEGER NOT NULL | STRING", "INTEGER | BOGUS"} {
		if validGraphTypeType(typ) {
			t.Errorf("invalid graph type %q accepted", typ)
		}
	}
	if _, err := parseGraphTypeSpecification(`{ (:Embedding {value :: VECTOR<FLOAT32>(4097)}) }`); err == nil {
		t.Fatal("graph type accepted a vector dimension beyond Neo4j's 4096 limit")
	}
}

func TestGraphTypeDDLRejectsStandaloneNullableListElementTypes(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	query := `ALTER CURRENT GRAPH TYPE ADD {
		CONSTRAINT nullable_uuid_list FOR (n:NullableUuidListProbe)
		REQUIRE n.value IS :: LIST<UUID>
	}`
	if _, err := d.Query(query); err == nil {
		t.Fatal("graph type accepted a list property constraint with nullable list elements")
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || strings.Contains(shown.Rows[0][0].(string), "nullable_uuid_list") {
		t.Fatalf("rejected nullable list constraint changed the graph type: %#v, err=%v", shown, err)
	}
}

func TestSingleFileGraphTypeUnionOfHomogeneousListsEnforcesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-list-type-union.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:UnionList => {values :: LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>})
	}`); err != nil {
		t.Fatalf("set graph type with union of list property types: %v", err)
	}
	for _, query := range []string{
		`CREATE (:UnionList {values: [1, 2, 3]})`,
		`CREATE (:UnionList {values: ["one", "two"]})`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("valid homogeneous list rejected for %q: %v", query, err)
		}
	}
	for _, query := range []string{
		`CREATE (:UnionList {values: [1, "two"]})`,
		`CREATE (:UnionList {values: [1, null]})`,
		`CREATE (:UnionList {values: [[1, 2]]})`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("invalid storable list was accepted for %q", query)
		}
	}
	if _, err := d.Query(`CREATE (:UnionList {values: [true, false]})`); err == nil ||
		!strings.Contains(err.Error(), "required the property `values` to be of type `LIST<STRING NOT NULL> | LIST<INTEGER NOT NULL>") {
		t.Fatalf("homogeneous list outside declared type union was not rejected by graph-type enforcement: %v", err)
	}
	before, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil {
		t.Fatal(err)
	}
	integerRows, err := d.Query(`MATCH (n:UnionList) WHERE n.values[0] = 1 RETURN n.values`)
	if err != nil || !reflect.DeepEqual(integerRows.Rows, [][]any{{[]any{int64(1), int64(2), int64(3)}}}) {
		t.Fatalf("integer list readback = %#v, err=%v", integerRows, err)
	}
	stringRows, err := d.Query(`MATCH (n:UnionList) WHERE n.values[0] = "one" RETURN n.values`)
	if err != nil || !reflect.DeepEqual(stringRows.Rows, [][]any{{[]any{"one", "two"}}}) {
		t.Fatalf("string list readback = %#v, err=%v", stringRows, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	after, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || !reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("graph type changed after reopen: before=%#v after=%#v err=%v", before.Rows, after.Rows, err)
	}
	integerRows, err = d.Query(`MATCH (n:UnionList) WHERE n.values[0] = 1 RETURN n.values`)
	if err != nil || !reflect.DeepEqual(integerRows.Rows, [][]any{{[]any{int64(1), int64(2), int64(3)}}}) {
		t.Fatalf("integer list after reopen = %#v, err=%v", integerRows, err)
	}
	stringRows, err = d.Query(`MATCH (n:UnionList) WHERE n.values[0] = "one" RETURN n.values`)
	if err != nil || !reflect.DeepEqual(stringRows.Rows, [][]any{{[]any{"one", "two"}}}) {
		t.Fatalf("string list after reopen = %#v, err=%v", stringRows, err)
	}
}

func TestSingleFileGraphTypeTypedConstraintsEnforceAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-typed-constraints.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ddl := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(:Person => :Entity {name :: STRING}),
		(:Person)-[:KNOWS => {since :: INTEGER}]->(:Person),
		CONSTRAINT person_external_code FOR (p:Person) REQUIRE p.externalCode IS TYPED STRING NOT NULL,
		CONSTRAINT knows_weight FOR ()-[r:KNOWS]-() REQUIRE r.weight IS TYPED INTEGER NOT NULL
	}`
	if _, err := database.Query(ddl); err != nil {
		t.Fatalf("set graph type with independent IS TYPED constraints: %v", err)
	}
	if _, err := database.Query(`CREATE (:Person:Entity {name: 'Ada', externalCode: 'A1'}), (:Person:Entity {name: 'Lin', externalCode: 'L2'})`); err != nil {
		t.Fatalf("create nodes satisfying graph type constraints: %v", err)
	}
	if _, err := database.Query(`MATCH (a:Person {externalCode: 'A1'}), (b:Person {externalCode: 'L2'}) CREATE (a)-[:KNOWS {since: 2025, weight: 7}]->(b)`); err != nil {
		t.Fatalf("create relationship satisfying graph type constraints: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Person:Entity {name: 'Missing'})`,
		`CREATE (:Person:Entity {name: 'Null', externalCode: null})`,
		`CREATE (:Person:Entity {name: 'Wrong', externalCode: 7})`,
		`MATCH (a:Person {externalCode: 'A1'}), (b:Person {externalCode: 'L2'}) CREATE (a)-[:KNOWS {since: 2025, weight: 'heavy'}]->(b)`,
		`MATCH ()-[r:KNOWS]->() SET r.weight = 'heavy'`,
	} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("graph type constraints accepted invalid query %q", query)
		}
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("check single-file graph integrity before reopen: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("check single-file graph integrity after reopen: %v", err)
	}
	for _, query := range []string{
		`CREATE (:Person:Entity {name: 'Still Missing'})`,
		`MATCH ()-[r:KNOWS]->() SET r.weight = 'still heavy'`,
	} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("persisted graph type constraint accepted invalid query %q", query)
		}
	}
	result, err := database.Query(`MATCH (a:Person)-[r:KNOWS]->(b:Person) RETURN a.externalCode, r.weight, b.externalCode`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"A1", int64(7), "L2"}}) {
		t.Fatalf("valid constrained graph after reopen = %#v, err=%v", result.Rows, err)
	}
	shown, err := database.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "CONSTRAINT") || !strings.Contains(shown.Rows[0][0].(string), "IS :: STRING NOT NULL") {
		t.Fatalf("reopened graph type specification = %#v, err=%v", shown, err)
	}
}

func TestGraphTypeListValueMatchesUUIDElements(t *testing.T) {
	uuid := cypher.UUIDValue{1}
	for _, tc := range []struct {
		name    string
		value   any
		notNull bool
		want    bool
	}{
		{name: "UUID elements", value: []any{uuid, uuid}, notNull: true, want: true},
		{name: "empty UUID list", value: []any{}, notNull: true, want: true},
		{name: "wrong element type", value: []any{"not-a-uuid"}, notNull: true, want: false},
		{name: "null in required list", value: []any{nil}, notNull: true, want: false},
		{name: "null in nullable list", value: []any{nil}, notNull: false, want: true},
		{name: "non-list value", value: uuid, notNull: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphTypeListValueMatches(tc.value, "UUID", tc.notNull); got != tc.want {
				t.Fatalf("graphTypeListValueMatches(%#v) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestGraphTypeUUIDScalarSupportFollowsNeo4jTypes(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:TypedUuid =>{value :: UUID}) }`); err != nil {
		t.Fatalf("scalar UUID graph type was rejected: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:TypedUuid {value: uuid('550e8400-e29b-41d4-a716-446655440000')})`); err != nil {
		t.Fatalf("valid UUID value was rejected by scalar UUID graph type: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:TypedUuid {value: '550e8400-e29b-41d4-a716-446655440000'})`); err == nil || !strings.Contains(err.Error(), "required the property `value` to be of type `UUID`") {
		t.Fatalf("UUID-looking STRING passed UUID graph type: %v", err)
	}
	definition := `{ (:TypedUuidList => {values :: LIST<UUID NOT NULL>}) }`
	if _, err := parseGraphTypeSpecification(definition); err != nil {
		t.Fatalf("graph type parser rejected LIST<UUID NOT NULL>: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE ADD ` + definition); err != nil {
		t.Fatalf("graph type DDL rejected LIST<UUID NOT NULL>: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:TypedUuidList {values: [uuid('550e8400-e29b-41d4-a716-446655440000'), uuid('550e8400-e29b-41d4-a716-446655440001')]})`); err != nil {
		t.Fatalf("valid UUID list was rejected by graph type: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:TypedUuidList {values: ['not-a-uuid', 'also-not-a-uuid']})`); err == nil || !strings.Contains(err.Error(), "required the property `values` to be of type `LIST<UUID NOT NULL>`") {
		t.Fatalf("mixed UUID/STRING list passed graph type: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 || !strings.Contains(shown.Rows[0][0].(string), "TypedUuid") || !strings.Contains(shown.Rows[0][0].(string), "LIST<UUID NOT NULL>") {
		t.Fatalf("LIST<UUID> graph type was not persisted and shown: %#v err=%v", shown, err)
	}
}

func TestGraphTypeVectorCoordinateTypesAreCanonicalAndEnforced(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Quantized => {embedding :: VECTOR(2, INTEGER8)}) }`); err != nil {
		t.Fatalf("set graph type with Neo4j vector coordinate type: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:Quantized {embedding: vector([-128, 127], 2, INTEGER8)})`); err != nil {
		t.Fatalf("valid INTEGER8 vector rejected: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:Quantized {embedding: vector([-128], 1, INTEGER8)})`); err == nil || !strings.Contains(err.Error(), "required the property `embedding` to be of type `VECTOR<INTEGER8>(2)`") {
		t.Fatalf("wrong-dimension INTEGER8 vector accepted: %v", err)
	}
	if _, err := d.Query(`CYPHER 25 CREATE (:Quantized {embedding: vector([1.0, 2.0], 2, FLOAT32)})`); err == nil || !strings.Contains(err.Error(), "required the property `embedding` to be of type `VECTOR<INTEGER8>(2)`") {
		t.Fatalf("wrong-coordinate vector accepted: %v", err)
	}
	if _, err := d.Query(`CREATE (:Quantized {embedding: [-128, 127]})`); err == nil || !strings.Contains(err.Error(), "required the property `embedding` to be of type `VECTOR<INTEGER8>(2)`") {
		t.Fatalf("ordinary list accepted as a VECTOR property: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || !strings.Contains(shown.Rows[0][0].(string), "VECTOR<INTEGER8 NOT NULL>(2)") {
		t.Fatalf("documented vector type missing from graph type catalog: %#v err=%v", shown, err)
	}
}

func TestGraphTypeVectorTypeConstraintsRequireCoordinateAndDimension(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, declaration := range []string{"VECTOR", "VECTOR<FLOAT32>"} {
		if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:IncompleteVector {embedding :: ` + declaration + `}) }`); err == nil {
			t.Errorf("graph type accepted incomplete vector property constraint %q", declaration)
		}
	}
}

func TestGraphTypePropertyTypeSynonymsNormalizeAndEnforce(t *testing.T) {
	tests := []struct {
		input, want string
	}{
		{"BOOL", "BOOLEAN"},
		{"INT", "INTEGER"},
		{"SIGNED INTEGER", "INTEGER"},
		{"VARCHAR", "STRING"},
		{"ANY VALUE", "ANY"},
		{"PROPERTY VALUE", "ANY"},
		{"ANY PROPERTY VALUE", "ANY"},
		{"ANY<BOOL | INT>", "BOOLEAN | INTEGER"},
		{"TIMESTAMP WITHOUT TIMEZONE", "LOCAL DATETIME"},
		{"TIME WITH TIME ZONE", "ZONED TIME"},
		{"ARRAY<INT NOT NULL>", "LIST<INTEGER NOT NULL>"},
		{"INT NOT NULL ARRAY", "LIST<INTEGER NOT NULL>"},
		{"BOOL!", "BOOLEAN NOT NULL"},
		{"LIST<STRING!>", "LIST<STRING NOT NULL>"},
		{"INTEGER | STRING", "STRING | INTEGER"},
		{"LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>", "LIST<STRING NOT NULL> | LIST<INTEGER NOT NULL>"},
		{"LIST<FLOAT NOT NULL | INTEGER NOT NULL>", "LIST<INTEGER NOT NULL | FLOAT NOT NULL>"},
	}
	for _, test := range tests {
		if got := normalizeGraphTypeName(test.input); got != test.want {
			t.Errorf("normalizeGraphTypeName(%q) = %q, want %q", test.input, got, test.want)
		}
		if !validGraphTypeType(test.input) {
			t.Errorf("valid graph type synonym %q rejected", test.input)
		}
	}
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:SynonymTypes =>{
			active :: BOOL!, count :: SIGNED INTEGER NOT NULL,
			name :: VARCHAR, created :: TIMESTAMP WITHOUT TIMEZONE,
			samples :: ARRAY<INT NOT NULL>
		})
	}`); err != nil {
		t.Fatalf("SET graph type using Cypher type synonyms: %v", err)
	}
	if _, err := d.Query(`CREATE (:SynonymTypes {
		active: true, count: 3, name: "Ada", created: localdatetime("2024-01-01T00:00:00"), samples: [1, 2]
	})`); err != nil {
		t.Fatalf("valid values rejected by synonym graph type: %v", err)
	}
	if _, err := d.Query(`CREATE (:SynonymTypes {
		active: "yes", count: 3, name: "Ada", created: localdatetime("2024-01-01T00:00:00"), samples: [1]
	})`); err == nil || !strings.Contains(err.Error(), "required the property `active` to be of type `BOOLEAN`") {
		t.Fatalf("BOOL alias failed to enforce BOOLEAN: %v", err)
	}
	if _, err := d.Query(`CREATE (:SynonymTypes {
		active: true, count: 3, name: "Ada", created: localdatetime("2024-01-01T00:00:00"), samples: ["one", "two"]
	})`); err == nil || !strings.Contains(err.Error(), "required the property `samples` to be of type `LIST<INTEGER NOT NULL>`") {
		t.Fatalf("ARRAY alias failed to enforce homogeneous integer list: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD {
		(:DynamicUnion =>{value :: ANY<INTEGER | STRING>}),
		(:AllPropertyValues =>{value :: ANY PROPERTY VALUE NOT NULL})
	}`); err != nil {
		t.Fatalf("ADD graph type with dynamic type aliases: %v", err)
	}
	for _, query := range []string{
		`CREATE (:DynamicUnion {value: 12})`,
		`CREATE (:DynamicUnion {value: "text"})`,
		`CREATE (:AllPropertyValues {value: true})`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("valid property value rejected by dynamic graph type %q: %v", query, err)
		}
	}
	if _, err := d.Query(`CREATE (:DynamicUnion {value: true})`); err == nil || !strings.Contains(err.Error(), "required the property `value` to be of type `STRING | INTEGER`") {
		t.Fatalf("ANY<T> did not enforce its closed type union: %v", err)
	}
}

func TestGraphTypeTypeOrderingCoversNeo4jTypePrecedence(t *testing.T) {
	ordered := []string{
		"NOTHING", "NULL", "BOOLEAN", "STRING", "UUID", "INTEGER8", "INTEGER16",
		"INTEGER32", "INTEGER", "FLOAT32", "FLOAT", "DATE", "LOCAL TIME",
		"ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT",
		"NODE", "RELATIONSHIP", "VECTOR<FLOAT32>(2)", "MAP",
		"LIST<INTEGER NOT NULL>", "PATH", "INTEGER | STRING", "ANY", "UNRECOGNIZED",
	}
	for index := 0; index < len(ordered)-1; index++ {
		if !graphTypeTypeLess(ordered[index], ordered[index+1]) {
			t.Errorf("graph type %q should precede %q", ordered[index], ordered[index+1])
		}
	}
	if !graphTypeTypeLess("STRING NOT NULL", "STRING") || graphTypeTypeLess("STRING", "STRING NOT NULL") {
		t.Fatal("NOT NULL should sort before the nullable form of the same type")
	}
	if graphTypeTypeLess("STRING", "STRING") || graphTypeTypeLess("STRING NOT NULL", "STRING NOT NULL") {
		t.Fatal("identical graph types should compare equal")
	}
	if !graphTypeTypeLess("LIST<STRING NOT NULL>", "LIST<INTEGER NOT NULL>") {
		t.Fatal("list types should compare by their element types")
	}
	if !graphTypeTypeLess("VECTOR<FLOAT32>(2)", "VECTOR<FLOAT32>(3)") {
		t.Fatal("vector types with equal precedence should use lexical ordering")
	}
	if !graphTypeTypeLess("LIST<FLOAT NOT NULL | INTEGER NOT NULL>", "LIST<INTEGER NOT NULL | STRING NOT NULL>") {
		t.Fatal("list types with a nested union should compare recursively")
	}
}

func TestSingleFileGraphTypeVirtualGraphUsesCanonicalUnionOrderAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-types.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:CanonicalUnion =>{listVariants :: LIST<INTEGER NOT NULL> | LIST<STRING NOT NULL>, scalarVariants :: INTEGER | FLOAT})
	}`); err != nil {
		d.Close()
		t.Fatalf("set graph type with closed unions: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	result, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH`)
	if err != nil || len(result.Rows) != 1 {
		t.Fatalf("show graph type after reopen = %#v, err=%v", result, err)
	}
	nodes, ok := result.Rows[0][0].([]any)
	if !ok {
		t.Fatalf("virtual nodes = %T", result.Rows[0][0])
	}
	for _, value := range nodes {
		node, ok := value.(*graph.Node)
		if !ok || node.Props["label"] != "CanonicalUnion" {
			continue
		}
		properties, _ := node.Props["properties"].([]any)
		if containsVirtualProperty(properties, "listVariants :: LIST<STRING NOT NULL> | LIST<INTEGER NOT NULL>") &&
			containsVirtualProperty(properties, "scalarVariants :: INTEGER | FLOAT") {
			return
		}
		t.Fatalf("virtual property types are not in Neo4j canonical order: %#v", properties)
	}
	t.Fatal("virtual graph omitted CanonicalUnion after reopen")
}

func TestGraphTypeErrorTypeNames(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{name: "string", value: "x", want: "STRING"},
		{name: "boolean", value: true, want: "BOOLEAN"},
		{name: "integer", value: int64(1), want: "INTEGER"},
		{name: "float", value: float64(1), want: "FLOAT"},
		{name: "empty list", value: []any{}, want: "LIST<NOTHING NOT NULL> NOT NULL"},
		{name: "mixed list", value: []any{int64(1), "x"}, want: "LIST<INTEGER NOT NULL | STRING NOT NULL> NOT NULL"},
		{name: "null-only list", value: []any{nil}, want: "LIST<NULL> NOT NULL"},
		{name: "UUID", value: cypher.UUIDValue{}, want: "UUID"},
		{name: "vector", value: graph.NewVector("INTEGER8", []any{int64(1), int64(2)}), want: "VECTOR<INTEGER8>(2)"},
		{name: "float vector list", value: graph.Float32List{1, 2}, want: "LIST<FLOAT NOT NULL> NOT NULL"},
		{name: "date", value: cypher.DateValue{}, want: "DATE"},
		{name: "datetime", value: cypher.DateTimeValue{}, want: "DATETIME"},
		{name: "local datetime", value: cypher.LocalDateTimeValue{}, want: "DATETIME"},
		{name: "time", value: cypher.TimeValue{}, want: "TIME"},
		{name: "local time", value: cypher.LocalTimeValue{}, want: "TIME"},
		{name: "duration", value: cypher.DurationValue{}, want: "DURATION"},
		{name: "point", value: cypher.PointValue{}, want: "POINT"},
		{name: "unknown temporal", value: unsupportedGraphTemporal{}, want: "ANY"},
		{name: "unknown value", value: struct{}{}, want: "ANY"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := graphTypeRuntimeTypeName(test.value); got != test.want {
				t.Fatalf("graphTypeRuntimeTypeName(%#v) = %q, want %q", test.value, got, test.want)
			}
		})
	}
	if got := graphTypeNeo4jTypeName("LIST<INTEGER NOT NULL> NOT NULL"); got != "LIST<INTEGER NOT NULL>" {
		t.Fatalf("graphTypeNeo4jTypeName() = %q", got)
	}
}

type unsupportedGraphTemporal struct{}

func (unsupportedGraphTemporal) TemporalString() string { return "unsupported" }

func TestStandaloneGraphTypePropertyTypeConstraintHonorsNotNull(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		CONSTRAINT company_name FOR (c:Company) REQUIRE c.name :: STRING NOT NULL,
		CONSTRAINT optional_name FOR (p:Product) REQUIRE p.name IS :: STRING
	}`); err != nil {
		t.Fatalf("set standalone property type constraints: %v", err)
	}
	if _, err := d.Query(`CREATE (:Company {name: "Acme"}), (:Product)`); err != nil {
		t.Fatalf("valid required and optional property types rejected: %v", err)
	}
	if _, err := d.Query(`CREATE (:Company {name: 42})`); err == nil || !strings.Contains(err.Error(), "required the property `name` to be of type `STRING`") {
		t.Fatalf("wrong standalone property type error = %v, want STRING type violation", err)
	}
	if _, err := d.Query(`CREATE (:Company)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("missing NOT NULL property error = %v, want required-property violation", err)
	}
	if _, err := d.Query(`CREATE (:Product {name: 42})`); err == nil || !strings.Contains(err.Error(), "required the property `name` to be of type `STRING`") {
		t.Fatalf("optional standalone property type error = %v, want STRING type violation", err)
	}
}

func TestGraphTypeEnforcesRelationshipKeyAndIndependentRequirements(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:Person =>{ref :: ANY NOT NULL}),
		(:Person)-[:LINK =>{id :: INTEGER IS KEY, label :: STRING}]->(:Person),
		CONSTRAINT company_name FOR (c:Company) REQUIRE c.name IS NOT NULL
	}`); err != nil {
		t.Fatalf("set relationship graph type: %v", err)
	}
	if _, err := d.Query(`CREATE (a:Person {ref: 1}), (b:Person {ref: "two"}), (a)-[:LINK {id: 1, label: "first"}]->(b), (:Company {name: "acme"})`); err != nil {
		t.Fatalf("valid relationship and independent existence rule rejected: %v", err)
	}
	if _, err := d.Query(`CREATE (a:Person {ref: 3}), (b:Person {ref: 4}), (a)-[:LINK {id: 1, label: "duplicate"}]->(b)`); err == nil {
		t.Fatal("duplicate relationship graph-type key accepted")
	}
	if _, err := d.Query(`CREATE (:Company)`); err == nil {
		t.Fatal("independent existence constraint was not enforced")
	}
}

func TestSingleFileGraphTypeRejectedRelationshipWriteIsAtomicAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-relationship-atomicity.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { ()-[:REL => {code :: INTEGER IS REL KEY}]->() }`); err != nil {
		t.Fatalf("set relationship key graph type: %v", err)
	}
	if _, err := d.Query(`CREATE ()-[:REL {code: 1}]->()`); err != nil {
		t.Fatalf("create initial relationship: %v", err)
	}
	if _, err := d.Query(`CREATE ()-[:REL {code: 2}]->(), ()-[:REL {code: 1}]->()`); err == nil {
		t.Fatal("write containing duplicate relationship key unexpectedly succeeded")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database: %v", err)
	}
	defer d.Close()
	result, err := d.Query(`MATCH ()-[r:REL]->() RETURN count(r)`)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("failed statement partially persisted its valid relationship: result=%#v err=%v", result, err)
	}
	if _, err := d.Query(`CREATE ()-[:REL {code: 2}]->()`); err != nil {
		t.Fatalf("failed statement left a hidden uniqueness reservation: %v", err)
	}
}

func TestGraphTypeRejectsStructurallyEmptyElementDeclarations(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET { (:Empty =>) }`,
		`ALTER CURRENT GRAPH TYPE ADD { (:Empty =>) }`,
		`ALTER CURRENT GRAPH TYPE SET { ()-[:EMPTY =>]->() }`,
		`ALTER CURRENT GRAPH TYPE ADD { ()-[:EMPTY =>]->() }`,
	} {
		if _, err := d.Query(query); err == nil || !strings.Contains(err.Error(), "requires") {
			t.Errorf("empty graph-type declaration accepted: %s (err=%v)", query, err)
		}
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Valid => :Implied) }`); err != nil {
		t.Fatalf("node type with implied label rejected: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD { ()-[:Valid =>{id :: INTEGER}]->() }`); err != nil {
		t.Fatalf("relationship type with properties rejected: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Valid) }`); err == nil {
		t.Fatal("DROP accepted an element selector without the required implication marker")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Missing =>) }`); err == nil {
		t.Fatal("DROP silently accepted a missing graph type element")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Valid => :Other) }`); err == nil {
		t.Fatal("DROP accepted a partial/mismatched full definition")
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Valid =>) }`); err != nil {
		t.Fatalf("identity-only DROP failed: %v", err)
	}
}

func TestDroppingGraphTypeElementPreservesKeyConstraint(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Company => {code :: STRING IS KEY}) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Company {code: "acme"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Company =>) }`); err != nil {
		t.Fatalf("drop identifying element type: %v", err)
	}
	if _, err := d.Query(`CREATE (:Company {code: "acme"})`); err == nil || !strings.Contains(err.Error(), "duplicate unique") {
		t.Fatalf("dropping an element type removed its key constraint: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || !strings.Contains(shown.Rows[0][0].(string), "IS KEY") {
		t.Fatalf("preserved key missing from graph type catalog: %#v err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Company {code: "acme"})`); err == nil || !strings.Contains(err.Error(), "duplicate unique") {
		t.Fatalf("preserved key constraint did not survive reopen: %v", err)
	}
}

func TestOrdinaryConstraintsAreReflectedInCurrentGraphType(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`,
		`CREATE CONSTRAINT person_age FOR (p:Person) REQUIRE p.age IS :: INTEGER`,
		`CREATE CONSTRAINT knows_since FOR ()-[r:KNOWS]-() REQUIRE r.since IS NOT NULL`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	show := func() string {
		t.Helper()
		result, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
		if err != nil || result.RowCount() != 1 {
			t.Fatalf("SHOW CURRENT GRAPH TYPE = %#v, err=%v", result, err)
		}
		return result.Rows[0][0].(string)
	}
	spec := show()
	for _, fragment := range []string{
		"CONSTRAINT `person_email` FOR (`n`:`Person`) REQUIRE (`n`.`email`) IS UNIQUE",
		"CONSTRAINT `person_age` FOR (`n`:`Person`) REQUIRE (`n`.`age`) IS :: INTEGER",
		"CONSTRAINT `knows_since` FOR ()-[`r`:`KNOWS`]->() REQUIRE (`r`.`since`) IS NOT NULL",
	} {
		if !strings.Contains(spec, fragment) {
			t.Fatalf("graph type specification omits %q: %s", fragment, spec)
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
	if spec = show(); !strings.Contains(spec, "person_email") || !strings.Contains(spec, "knows_since") {
		t.Fatalf("ordinary constraints disappeared from graph type after reopen: %s", spec)
	}
	if _, err := d.Query(`DROP CONSTRAINT person_email`); err != nil {
		t.Fatal(err)
	}
	if spec = show(); strings.Contains(spec, "person_email") || !strings.Contains(spec, "person_age") {
		t.Fatalf("DROP CONSTRAINT was not reflected in graph type: %s", spec)
	}
}

func TestGraphTypeDropRemovesOrdinaryConstraintByName(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT person_email }`); err != nil {
		t.Fatalf("drop ordinary constraint through graph type: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "same"}), (:Person {email: "same"})`); err != nil {
		t.Fatalf("ordinary uniqueness constraint remained enforced: %v", err)
	}
	show, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || strings.Contains(show.Rows[0][0].(string), "person_email") {
		t.Fatalf("dropped constraint remains in graph type: %#v, err=%v", show, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	show, err = d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || strings.Contains(show.Rows[0][0].(string), "person_email") {
		t.Fatalf("dropped constraint returned after reopen: %#v, err=%v", show, err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT missing_constraint }`); err == nil {
		t.Fatal("dropping a missing graph type constraint succeeded")
	}
}

func TestGraphTypeConstraintNameCannotCollideWithIndex(t *testing.T) {
	for _, action := range []string{"SET", "ADD"} {
		t.Run(action, func(t *testing.T) {
			d, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if _, err := d.Query(`CREATE RANGE INDEX shared_schema_name FOR (n:Indexed) ON (n.value)`); err != nil {
				t.Fatal(err)
			}
			query := `CYPHER 25 ALTER CURRENT GRAPH TYPE ` + action + ` { CONSTRAINT shared_schema_name FOR (n:Person) REQUIRE n.id IS KEY }`
			if _, err := d.Query(query); err == nil {
				t.Fatalf("graph type %s constraint reused an existing index name", action)
			}
			shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
			if err != nil || shown.RowCount() != 1 || shown.Rows[0][0] != "{}" {
				t.Fatalf("rejected graph type %s changed the catalog: result=%#v err=%v", action, shown, err)
			}
		})
	}
}

func TestSchemaIndexNamesAreSharedWithGraphTypeConstraints(t *testing.T) {
	indexes := []struct {
		name string
		db   *DB
	}{
		{name: "lookup", db: &DB{lookupIndexes: []propertyIndex{{Name: "shared"}}}},
		{name: "range", db: &DB{indexes: []propertyIndex{{Name: "shared"}}}},
		{name: "fulltext", db: &DB{fulltext: []graph.FulltextIndex{{Name: "shared"}}}},
		{name: "vector", db: &DB{vector: []graph.VectorIndex{{Name: "shared"}}}},
	}
	for _, test := range indexes {
		t.Run(test.name, func(t *testing.T) {
			if !test.db.schemaIndexNameExists("shared") {
				t.Fatal("index name was not found in the shared schema namespace")
			}
			if test.db.schemaIndexNameExists("other") {
				t.Fatal("unrelated name was reported as an index name")
			}
		})
	}
	for _, test := range []struct {
		name string
		db   *DB
	}{
		{name: "index", db: &DB{indexes: []propertyIndex{{Name: "shared"}}}},
		{name: "standalone constraint", db: &DB{constraints: []uniqueConstraint{{Name: "shared"}}}},
		{name: "graph type constraint", db: &DB{graphType: graphTypeCatalog{Constraints: []graphTypeConstraint{{Name: "shared"}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !test.db.schemaObjectNameExists("shared") {
				t.Fatal("constraint name was not found in the shared schema namespace")
			}
			if test.db.schemaObjectNameExists("other") {
				t.Fatal("unrelated name was reported as a schema object")
			}
		})
	}
}

func TestGraphTypeDropGeneratedInlineAndRequireConstraintsByShownName(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(p:Person => {id :: INTEGER IS KEY}),
		(n:Natural => {code :: STRING}) REQUIRE n.code IS UNIQUE,
		CONSTRAINT FOR (t:Typed) REQUIRE t.value IS :: STRING
	}`); err != nil {
		t.Fatalf("set graph type constraints: %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string]int{}
	for index, name := range shown.Columns {
		columns[name] = index
	}
	constraintNames := map[string]string{}
	for _, row := range shown.Rows {
		kind := row[columns["type"]]
		if kind == "NODE_KEY" || kind == "NODE_PROPERTY_UNIQUENESS" || kind == "NODE_PROPERTY_TYPE" {
			constraintNames[kind.(string)] = row[columns["name"]].(string)
		}
	}
	if constraintNames["NODE_KEY"] == "" || constraintNames["NODE_PROPERTY_UNIQUENESS"] == "" || constraintNames["NODE_PROPERTY_TYPE"] == "" {
		t.Fatalf("SHOW CONSTRAINTS omitted generated graph-type constraint names: %#v", constraintNames)
	}
	if _, err := d.Query("DROP CONSTRAINT " + constraintNames["NODE_KEY"]); err != nil {
		t.Fatalf("DROP generated inline graph-type key by SHOW name: %v", err)
	}
	query := "ALTER CURRENT GRAPH TYPE DROP { CONSTRAINT " + constraintNames["NODE_PROPERTY_UNIQUENESS"] + " }"
	if _, err := d.Query(query); err != nil {
		t.Fatalf("ALTER graph type DROP generated REQUIRE constraint by SHOW name: %v", err)
	}
	if _, err := d.Query("DROP CONSTRAINT " + constraintNames["NODE_PROPERTY_TYPE"]); err != nil {
		t.Fatalf("DROP generated independent type constraint by SHOW name: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {id: 1}), (:Person {id: 1}), (:Natural {code: "same"}), (:Natural {code: "same"}), (:Typed {value: 1})`); err != nil {
		t.Fatalf("generated key/unique constraints remained enforced: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person), (:Natural)`); err != nil {
		t.Fatalf("dropped key/existence constraints remained enforced: %v", err)
	}
	specification, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || strings.Contains(specification.Rows[0][0].(string), "IS KEY") || strings.Contains(specification.Rows[0][0].(string), "IS UNIQUE") || strings.Contains(specification.Rows[0][0].(string), "CONSTRAINT FOR (t:Typed)") {
		t.Fatalf("dropped generated constraints remain in graph type: %#v err=%v", specification, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {id: 1}), (:Person {id: 1}), (:Natural {code: "same"}), (:Natural {code: "same"})`); err != nil {
		t.Fatalf("dropped generated constraints returned after reopen: %v", err)
	}
}

func TestGraphTypeRelationshipEndpointsEnforceImpliedLabelsAndReferences(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:Person => :Resident&:Employee),
		(:City => :Place&:Area),
		(:Person => :Resident&:Employee) - [ :LIVES_IN => ] -> (:City IMPLIES :Place&:Area)
	}`); err != nil {
		t.Fatalf("set graph type with whitespace around relationship syntax and implied endpoint labels: %v", err)
	}
	for _, query := range []string{
		`CREATE (p:Person:Employee)-[:LIVES_IN]->(c:City:Place:Area)`,
		`CREATE (p:Person:Resident:Employee)-[:LIVES_IN]->(c:City:Area)`,
	} {
		if _, err := d.Query(query); err == nil || !strings.Contains(err.Error(), "graph type violation") {
			t.Errorf("relationship endpoint missing an implied label was accepted: %s (err=%v)", query, err)
		}
	}
	if _, err := d.Query(`CREATE (p:Person:Resident:Employee)-[:LIVES_IN]->(c:City:Place:Area)`); err != nil {
		t.Fatalf("valid relationship endpoints rejected: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Person =>) }`); err == nil || err.Error() != "The node element type identified by the label `Person` is referenced in a relationship type and cannot be dropped." {
		t.Fatalf("referenced node graph type error = %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:City =>) }`); err == nil || err.Error() != "The node element type identified by the label `City` is referenced in a relationship type and cannot be dropped." {
		t.Fatalf("referenced target graph type error = %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Person => :Resident&:Employee)-[:LIVES_IN =>]->(:City => :Place&:Area) }`); err != nil {
		t.Fatalf("drop relationship graph type: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP { (:Person =>), (:City =>) }`); err != nil {
		t.Fatalf("drop unreferenced node graph types: %v", err)
	}
}

func TestGraphTypeMutationErrorsAndEmptyReset(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:Person =>{id :: INTEGER IS KEY}),
		(:Person)-[:KNOWS =>{since :: INTEGER}]->(:Person),
		CONSTRAINT account_id FOR (a:Account) REQUIRE a.id IS KEY
	}`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`ALTER CURRENT GRAPH TYPE ADD {}`, `ALTER CURRENT GRAPH TYPE ALTER {}`} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("empty graph-type mutation %q should be a no-op: %v", query, err)
		}
	}
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE SET { not a declaration }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Bad =>{good :: STRING, malformed STRING}) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Person)-[:KNOWS =>{good :: INTEGER, malformed INTEGER}]->(:Person) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Bad =>{value :: STRING, value :: INTEGER}) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Bad =>{value :: UNKNOWN_TYPE}) }`,
		`ALTER CURRENT GRAPH TYPE SET { (:Bad =>{value :: LIST<STRING>}) }`,
		`ALTER CURRENT GRAPH TYPE ADD { (:Bad =>{value :: UNKNOWN_TYPE}) }`,
		`ALTER CURRENT GRAPH TYPE ALTER { (:Bad =>{value :: UNKNOWN_TYPE}) }`,
		`ALTER CURRENT GRAPH TYPE ADD { (:Person =>{name :: STRING}) }`,
		`ALTER CURRENT GRAPH TYPE ADD { (:Person)-[:KNOWS =>{since :: INTEGER}]->(:Person) }`,
		`ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT account_id FOR (a:Account) REQUIRE a.id IS KEY }`,
		`ALTER CURRENT GRAPH TYPE ALTER { (:Missing =>{name :: STRING}) }`,
		`ALTER CURRENT GRAPH TYPE ALTER { (:Person)-[:MISSING =>{since :: INTEGER}]->(:Person) }`,
		`ALTER CURRENT GRAPH TYPE ALTER { CONSTRAINT named FOR (n:Person) REQUIRE n.id IS KEY }`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("invalid graph type mutation was accepted: %s", query)
		}
	}
	unchanged, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || unchanged.RowCount() != 1 || !strings.Contains(unchanged.Rows[0][0].(string), "account_id") || !strings.Contains(unchanged.Rows[0][0].(string), "KNOWS") {
		t.Fatalf("rejected graph-type declarations changed the persisted definition: %#v err=%v", unchanged, err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE DROP {}`); err != nil {
		t.Fatalf("empty DROP: %v", err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {}`); err != nil {
		t.Fatalf("empty SET reset: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][0] != "{}" {
		t.Fatalf("empty graph type = %#v err=%v", shown, err)
	}
}

func TestGraphTypeAlterRejectsNodeAndRelationshipUniqueness(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(:Person =>{email :: STRING, externalId :: INTEGER}),
		(:Person)-[:KNOWS =>{code :: STRING}]->(:Person)
	}`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "ada@example.test", externalId: 1}), (:Person {email: "bea@example.test", externalId: 2})`); err != nil {
		t.Fatalf("create initial graph: %v", err)
	}
	if _, err := d.Query(`MATCH (a:Person {email: "ada@example.test"}), (b:Person {email: "bea@example.test"}) CREATE (a)-[:KNOWS {code: "ab"}]->(b)`); err != nil {
		t.Fatalf("create initial relationship: %v", err)
	}
	for _, query := range []string{
		`ALTER CURRENT GRAPH TYPE ALTER { (:Person =>{email :: STRING IS UNIQUE}) }`,
		`ALTER CURRENT GRAPH TYPE ALTER { (:Person =>{externalId :: INTEGER IS KEY}) }`,
		`ALTER CURRENT GRAPH TYPE ALTER { (:Person)-[:KNOWS =>{code :: STRING IS KEY}]->(:Person) }`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("ALTER accepted a key/uniqueness declaration: %q", query)
		}
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ALTER {
		(:Person =>{email :: STRING, externalId :: INTEGER}),
		(:Person)-[:KNOWS =>{code :: STRING}]->(:Person)
	}`); err != nil {
		t.Fatalf("ALTER ordinary node and relationship property types: %v", err)
	}
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || shown.RowCount() != 1 || strings.Contains(shown.Rows[0][0].(string), "IS UNIQUE") || strings.Contains(shown.Rows[0][0].(string), "IS KEY") {
		t.Fatalf("rejected ALTER partially installed uniqueness: %#v err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {email: "ada@example.test", externalId: 3})`); err != nil {
		t.Fatalf("rejected ALTER persisted uniqueness after reopening: %v", err)
	}

	conflictDB, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer conflictDB.Close()
	if _, err := conflictDB.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person =>{email :: STRING}) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := conflictDB.Query(`CREATE (:Person {email: "duplicate"}), (:Person {email: "duplicate"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := conflictDB.Query(`ALTER CURRENT GRAPH TYPE ALTER { (:Person =>{email :: STRING IS UNIQUE}) }`); err == nil {
		t.Fatal("ALTER installed uniqueness that existing data violates")
	}
	show, err := conflictDB.Query(`SHOW CURRENT GRAPH TYPE YIELD specification`)
	if err != nil || !strings.Contains(show.Rows[0][0].(string), "`email` :: STRING") || strings.Contains(show.Rows[0][0].(string), "IS UNIQUE") {
		t.Fatalf("failed ALTER partially changed graph type: %#v, err=%v", show, err)
	}
}

func TestGraphTypeMutationReadOnlyAndPersistenceFailuresAreAtomic(t *testing.T) {
	root := t.TempDir()
	d, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:ReadOnly =>) }`); err == nil {
		t.Fatal("read-only graph type mutation succeeded")
	}
	if err := d.SetReadOnly(false); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalStore := d.schemaStore
	d.schemaStore = fileSchemaStore{root: blocked}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:MustNotPersist =>) }`); err == nil {
		t.Fatal("graph type mutation ignored catalog persistence failure")
	}
	d.schemaStore = originalStore
	shown, err := d.Query(`SHOW CURRENT GRAPH TYPE`)
	if err != nil || shown.Rows[0][0] != "{}" {
		t.Fatalf("failed graph type mutation changed live catalog: %#v err=%v", shown, err)
	}
}

func TestGraphTypeMultipleRequirementsAreBoundToTheirOwnProperties(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	query := `ALTER CURRENT GRAPH TYPE SET {
		(p:Person => :Entity) REQUIRE (p.tenant, p.email) IS NODE KEY REQUIRE p.handle IS NODE UNIQUE,
		()-[r:IDENTITY =>{tenant :: STRING, code :: STRING, serial :: STRING}]->()
			REQUIRE (r.tenant, r.code) IS RELATIONSHIP KEY REQUIRE r.serial IS RELATIONSHIP UNIQUE
	}`
	if _, err := d.Query(query); err != nil {
		t.Fatalf("set graph type with repeated REQUIRE clauses: %v", err)
	}

	if _, err := d.Query(`CREATE (:Person:Entity {tenant: 't1', email: 'a', handle: 'h1'}), (:Person:Entity {tenant: 't1', email: 'b', handle: 'h2'}), (:Person:Entity {tenant: 't2', email: 'c', handle: 'h3'})`); err != nil {
		t.Fatalf("create distinct keyed nodes: %v", err)
	}
	if _, err := d.Query(`MATCH (a:Person {email: 'a'}), (b:Person {email: 'b'}) CREATE (a)-[:IDENTITY {tenant: 't1', code: 'same', serial: 's1'}]->(b)`); err != nil {
		t.Fatalf("create valid keyed relationship: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person:Entity {tenant: 't1', email: 'a', handle: 'h4'})`); err == nil {
		t.Fatal("second node key requirement was not enforced")
	}
	if _, err := d.Query(`CREATE (:Person:Entity {tenant: 't3', email: 'd', handle: 'h1'})`); err == nil {
		t.Fatal("second node unique requirement was not enforced")
	}
	if _, err := d.Query(`MATCH (a:Person {email: 'a'}), (b:Person {email: 'b'}) CREATE (a)-[:IDENTITY {tenant: 't1', code: 'same', serial: 's2'}]->(b)`); err == nil {
		t.Fatal("second relationship key requirement was not enforced")
	}
	if _, err := d.Query(`MATCH (a:Person {email: 'a'}), (b:Person {email: 'b'}) CREATE (a)-[:IDENTITY {tenant: 't2', code: 'other', serial: 's1'}]->(b)`); err == nil {
		t.Fatal("second relationship unique requirement was not enforced")
	}
}

func TestSingleFileGraphTypeRepeatedRequirementsKeepTheirOwnOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repeated-require-options.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(person:Person =>{id :: INTEGER, email :: STRING})
			REQUIRE person.id IS KEY OPTIONS {indexProvider: 'range-1.0'}
			REQUIRE person.email IS UNIQUE OPTIONS {indexProvider: 'range-1.0'},
		(person)-[link:LINKS =>{externalId :: STRING, token :: STRING}]->(person)
			REQUIRE link.externalId IS RELATIONSHIP KEY OPTIONS {indexProvider: 'range-1.0'}
			REQUIRE link.token IS RELATIONSHIP UNIQUE OPTIONS {indexProvider: 'range-1.0'}
	}`
	if _, err := database.Query(query); err != nil {
		t.Fatalf("set single-file graph type with separately optioned repeated requirements: %v", err)
	}
	constraints, err := database.Query(`SHOW CONSTRAINTS`)
	if err != nil || constraints.RowCount() != 10 {
		t.Fatalf("show repeated graph-type requirements and derived type constraints = %#v, err=%v", constraints, err)
	}
	optioned := 0
	for _, constraint := range constraints.Rows {
		constraintType, _ := constraint[2].(string)
		if !strings.Contains(constraintType, "KEY") && !strings.Contains(constraintType, "UNIQUENESS") {
			continue
		}
		options, ok := constraint[9].(map[string]any)
		if !ok || options["indexProvider"] != "range-1.0" {
			t.Fatalf("constraint %q lost its own options: %#v", constraintType, constraint)
		}
		optioned++
	}
	if optioned != 4 {
		t.Fatalf("optioned graph-type constraints = %d, want node/relationship key and uniqueness", optioned)
	}
	if _, err := database.Query(`CREATE (:Person {id: 1, email: 'ada@example.test'}), (:Person {id: 2, email: 'grace@example.test'})`); err != nil {
		t.Fatalf("create valid person under repeated requirements: %v", err)
	}
	if _, err := database.Query(`CREATE (:Person {id: 1, email: 'grace@example.test'})`); err == nil {
		t.Fatal("repeated key requirement was not enforced")
	}
	if _, err := database.Query(`CREATE (:Person {id: 2, email: 'ada@example.test'})`); err == nil {
		t.Fatal("repeated unique requirement was not enforced")
	}
	if _, err := database.Query(`MATCH (a:Person {id: 1}), (b:Person {id: 2}) CREATE (a)-[:LINKS {externalId: 'link-1', token: 't1'}]->(b)`); err != nil {
		t.Fatalf("create valid relationship under repeated requirements: %v", err)
	}
	if _, err := database.Query(`MATCH (a:Person {id: 1}), (b:Person {id: 2}) CREATE (a)-[:LINKS {externalId: 'link-1', token: 't2'}]->(b)`); err == nil {
		t.Fatal("repeated relationship key requirement was not enforced")
	}
	if _, err := database.Query(`MATCH (a:Person {id: 1}), (b:Person {id: 2}) CREATE (a)-[:LINKS {externalId: 'link-2', token: 't1'}]->(b)`); err == nil {
		t.Fatal("repeated relationship unique requirement was not enforced")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file graph type: %v", err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {id: 3, email: 'linus@example.test'})`); err != nil {
		t.Fatalf("reopened graph type rejected valid values: %v", err)
	}
}

func TestShowCurrentGraphTypeAsVirtualGraph(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.Query(`ALTER CURRENT GRAPH TYPE SET {
		(p:Person => :Resident {name :: STRING}) REQUIRE p.id IS NODE KEY,
		(:Pet => :Resident {chip :: INTEGER IS KEY, tag :: STRING IS UNIQUE}),
		(:Quoted => {` + "`display name`" + ` :: STRING}),
		(:Resident)-[:LIVES_IN => {since :: INTEGER}]->(:City),
		(:Person => :Resident)-[:VISITS => {since :: INTEGER}]->(:City => :Place),
		(:Resident)-[:OWNS => {since :: DATE IS REL KEY, code :: STRING IS REL UNIQUE}]->(:Pet),
		(:VectorType => {embedding :: VECTOR<FLOAT32>(2), dimensions :: INTEGER NOT NULL}),
		CONSTRAINT animal_id FOR (a:Animal) REQUIRE a.id IS UNIQUE,
		CONSTRAINT animal_key FOR (a:Animal) REQUIRE (a.id, a.code) IS KEY,
		CONSTRAINT animal_address FOR (a:Animal) REQUIRE a.address :: STRING NOT NULL,
		CONSTRAINT visited_date FOR ()-[r:VISITED]-() REQUIRE r.at IS :: DATE
	}`)
	if err != nil {
		t.Fatal(err)
	}
	hasConstraint := func(values []any, wanted string) bool {
		for _, value := range values {
			if text, ok := value.(string); ok && strings.Contains(text, wanted) {
				return true
			}
		}
		return false
	}

	result, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Columns, []string{"nodes", "relationships"}) || result.RowCount() != 1 {
		t.Fatalf("AS GRAPH columns/rows = %#v / %#v", result.Columns, result.Rows)
	}
	virtualNodes, ok := result.Rows[0][0].([]any)
	if !ok {
		t.Fatalf("nodes column type = %T", result.Rows[0][0])
	}
	virtualRels, ok := result.Rows[0][1].([]any)
	if !ok {
		t.Fatalf("relationships column type = %T", result.Rows[0][1])
	}
	labels := map[string]bool{}
	for _, value := range virtualNodes {
		node, ok := value.(*graph.Node)
		if !ok || len(node.Labels) != 1 {
			t.Fatalf("virtual node = %#v", value)
		}
		labels[node.Labels[0]] = true
		if int64(node.ID) >= 0 {
			t.Fatalf("virtual node ID is not negative: %d", int64(node.ID))
		}
	}
	if !labels["NodeElementType"] || !labels["NodeLabel"] || !labels["AnyLabel"] {
		t.Fatalf("virtual node categories = %#v", labels)
	}
	var pet *graph.Node
	for _, value := range virtualNodes {
		node := value.(*graph.Node)
		if node.Props["label"] == "Pet" {
			pet = node
			break
		}
	}
	if pet == nil {
		t.Fatal("virtual graph omitted Pet node element type")
	}
	petProperties, _ := pet.Props["properties"].([]any)
	if !containsVirtualProperty(petProperties, "chip :: INTEGER") || containsVirtualProperty(petProperties, "chip :: INTEGER NOT NULL") {
		t.Fatalf("key-implied existence leaked into virtual property specification: %#v", petProperties)
	}
	petConstraints, _ := pet.Props["constraints"].([]any)
	for _, want := range []string{
		"FOR (n:Pet =>) REQUIRE n.chip IS KEY",
		"FOR (n:Pet =>) REQUIRE n.tag IS UNIQUE",
	} {
		if !hasConstraint(petConstraints, want) {
			t.Errorf("virtual Pet type omitted inline property constraint %q: %#v", want, petConstraints)
		}
	}
	var vectorType *graph.Node
	for _, value := range virtualNodes {
		node := value.(*graph.Node)
		if node.Props["label"] == "VectorType" {
			vectorType = node
			break
		}
	}
	if vectorType == nil {
		t.Fatal("virtual graph omitted vector node element type")
	}
	vectorProperties, _ := vectorType.Props["properties"].([]any)
	if !containsVirtualProperty(vectorProperties, "embedding :: VECTOR<FLOAT32 NOT NULL>(2)") || !containsVirtualProperty(vectorProperties, "dimensions :: INTEGER NOT NULL") {
		t.Fatalf("virtual vector property type was not normalized like Neo4j: %#v", vectorProperties)
	}
	var animal *graph.Node
	for _, value := range virtualNodes {
		node := value.(*graph.Node)
		if node.Props["label"] == "Animal" {
			animal = node
			break
		}
	}
	if animal == nil {
		t.Fatal("virtual graph omitted Animal node label")
	}
	animalConstraints, _ := animal.Props["constraints"].([]any)
	for _, want := range []string{
		"CONSTRAINT animal_key FOR (n:Animal) REQUIRE (n.id, n.code) IS KEY",
		"CONSTRAINT animal_address FOR (n:Animal) REQUIRE n.address IS :: STRING NOT NULL",
	} {
		if !hasConstraint(animalConstraints, want) {
			t.Errorf("virtual Animal label omitted constraint %q: %#v", want, animalConstraints)
		}
	}
	var quoted *graph.Node
	for _, value := range virtualNodes {
		node := value.(*graph.Node)
		if node.Props["label"] == "Quoted" {
			quoted = node
			break
		}
	}
	if quoted == nil {
		t.Fatal("virtual graph omitted quoted-identifier node type")
	}
	quotedProperties, _ := quoted.Props["properties"].([]any)
	if !containsVirtualProperty(quotedProperties, "`display name` :: STRING") {
		t.Fatalf("virtual property specification did not quote its identifier: %#v", quotedProperties)
	}
	types := map[string]bool{}
	for _, value := range virtualRels {
		rel, ok := value.(*graph.Relationship)
		if !ok || int64(rel.ID) >= 0 {
			t.Fatalf("virtual relationship = %#v", value)
		}
		types[rel.Type] = true
	}
	if !types["IMPLIES"] || !types["RELATIONSHIP_ELEMENT_TYPE"] || !types["RELATIONSHIP_TYPE"] {
		t.Fatalf("virtual relationship categories = %#v", types)
	}
	var owns *graph.Relationship
	for _, value := range virtualRels {
		rel := value.(*graph.Relationship)
		if rel.Type == "RELATIONSHIP_ELEMENT_TYPE" && rel.Props["relationshipType"] == "OWNS" {
			owns = rel
			break
		}
	}
	if owns == nil {
		t.Fatal("virtual graph omitted OWNS relationship element type")
	}
	ownsConstraints, _ := owns.Props["constraints"].([]any)
	for _, want := range []string{
		"FOR ()-[r:OWNS =>]->() REQUIRE r.since IS KEY",
		"FOR ()-[r:OWNS =>]->() REQUIRE r.code IS UNIQUE",
	} {
		if !hasConstraint(ownsConstraints, want) {
			t.Errorf("virtual OWNS type omitted inline property constraint %q: %#v", want, ownsConstraints)
		}
	}
	keyConstraintIndex, uniqueConstraintIndex := -1, -1
	for index, value := range ownsConstraints {
		text, _ := value.(string)
		switch {
		case strings.Contains(text, "REQUIRE r.since IS KEY"):
			keyConstraintIndex = index
		case strings.Contains(text, "REQUIRE r.code IS UNIQUE"):
			uniqueConstraintIndex = index
		}
	}
	if keyConstraintIndex < 0 || uniqueConstraintIndex < 0 || keyConstraintIndex >= uniqueConstraintIndex {
		t.Fatalf("virtual OWNS constraints are not in Neo4j kind order (KEY before UNIQUE): %#v", ownsConstraints)
	}
	visitEndpoints := map[string]bool{}
	for _, value := range virtualRels {
		rel := value.(*graph.Relationship)
		if rel.Type != "RELATIONSHIP_ELEMENT_TYPE" || rel.Props["relationshipType"] != "VISITS" {
			continue
		}
		visitEndpoints[rel.VirtualStart.Props["label"].(string)+"->"+rel.VirtualEnd.Props["label"].(string)] = true
	}
	for _, pair := range []string{"Person->City", "Person->Place", "Resident->City", "Resident->Place"} {
		if !visitEndpoints[pair] {
			t.Errorf("graph-type relationship virtual view omitted endpoint constraint %s: %#v", pair, visitEndpoints)
		}
	}
	var relationship *graph.Relationship
	for _, value := range virtualRels {
		if rel := value.(*graph.Relationship); rel.Type == "RELATIONSHIP_ELEMENT_TYPE" {
			relationship = rel
			break
		}
	}
	if relationship == nil {
		t.Fatal("missing virtual relationship element type")
	}
	endpointQuery, err := cypher.Parse(`RETURN startNode($r), endNode($r)`)
	if err != nil {
		t.Fatal(err)
	}
	endpoints, err := cypher.ExecParams(graph.New(), endpointQuery, cypher.Params{"r": relationship})
	if err != nil || endpoints.RawRows[0][0] != relationship.VirtualStart || endpoints.RawRows[0][1] != relationship.VirtualEnd {
		t.Fatalf("virtual relationship endpoints = %#v err=%v", endpoints, err)
	}
	if d.Stats().Nodes != 0 || d.Stats().Relationships != 0 {
		t.Fatalf("virtual entities leaked into stored graph: %+v", d.Stats())
	}

	projected, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes RETURN nodes`)
	if err != nil || !reflect.DeepEqual(projected.Columns, []string{"nodes"}) || projected.RowCount() != 1 {
		t.Fatalf("AS GRAPH YIELD/RETURN = %#v err=%v", projected, err)
	}
	composed, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD relationships
		UNWIND relationships AS r
		RETURN type(r) AS kind, labels(startNode(r))[0] AS source, labels(endNode(r))[0] AS target
		ORDER BY kind, source, target`)
	if err != nil {
		t.Fatalf("AS GRAPH composition with UNWIND/RETURN: %v", err)
	}
	if composed.RowCount() != len(virtualRels) || len(composed.Columns) != 3 {
		t.Fatalf("AS GRAPH composed rows/columns = %#v / %#v", composed.Rows, composed.Columns)
	}
	filtered, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes WHERE size(nodes) > 0
		UNWIND nodes AS n
		RETURN count(n)`)
	if err != nil || filtered.RowCount() != 1 || filtered.Rows[0][0] != int64(len(virtualNodes)) {
		t.Fatalf("AS GRAPH WHERE + aggregate continuation = %#v err=%v", filtered, err)
	}
	wildcard, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD *`)
	if err != nil || !reflect.DeepEqual(wildcard.Columns, []string{"nodes", "relationships"}) || wildcard.RowCount() != 1 {
		t.Fatalf("AS GRAPH YIELD * = %#v, err=%v; want nodes and relationships", wildcard, err)
	}
}

func containsVirtualProperty(properties []any, expected string) bool {
	for _, property := range properties {
		if property == expected {
			return true
		}
	}
	return false
}

func TestGraphTypeVirtualEntitiesCannotBePersisted(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "graph-type-virtual-write.gqlite")
	d, err := OpenSingleFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:VirtualReadOnly =>{name :: STRING}) }`); err != nil {
		t.Fatalf("set graph type for virtual write regression: %v", err)
	}
	if _, err := d.Query(`CREATE (:VirtualWriteTarget)`); err != nil {
		t.Fatalf("seed virtual-write target token: %v", err)
	}
	_, err = d.Query(`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
		UNWIND nodes AS virtualNode
		CREATE (target:VirtualWriteTarget {source: virtualNode})`)
	if err == nil {
		t.Fatal("query persisted a virtual graph-type node as a stored property")
	}
	stored, err := d.Query(`MATCH (target:VirtualWriteTarget) WHERE target.source IS NOT NULL RETURN count(target)`)
	if err != nil {
		t.Fatalf("check graph after rejected virtual write: %v", err)
	}
	if stored.RowCount() != 1 || stored.Rows[0][0] != int64(0) {
		t.Fatalf("rejected virtual write left stored entity values: %#v", stored.Rows)
	}
	if stats := d.Stats(); stats.Nodes != 1 || stats.Relationships != 0 {
		t.Fatalf("rejected virtual write changed graph storage: %+v", stats)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close single-file database after rejected virtual write: %v", err)
	}
	d, err = OpenSingleFile(databasePath)
	if err != nil {
		t.Fatalf("reopen single-file database after rejected virtual write: %v", err)
	}
	defer d.Close()
	stored, err = d.Query(`MATCH (target:VirtualWriteTarget) WHERE target.source IS NOT NULL RETURN count(target)`)
	if err != nil || stored.RowCount() != 1 || stored.Rows[0][0] != int64(0) {
		t.Fatalf("rejected virtual write survived reopen: %#v, err=%v", stored.Rows, err)
	}
}

func TestGraphTypeVirtualConstraintFormattingMatchesNeo4j(t *testing.T) {
	tests := []struct {
		name       string
		constraint graphTypeConstraint
		want       string
	}{
		{"single node key", graphTypeConstraint{EntityType: "NODE", Element: "Person", Properties: []string{"id"}, Key: true}, "REQUIRE n.id IS KEY"},
		{"composite node key", graphTypeConstraint{EntityType: "NODE", Element: "Person", Properties: []string{"id", "tenant"}, Key: true}, "REQUIRE (n.id, n.tenant) IS KEY"},
		{"single relationship uniqueness", graphTypeConstraint{EntityType: "RELATIONSHIP", Element: "OWNS", Properties: []string{"code"}, Unique: true}, "REQUIRE r.code IS UNIQUE"},
		{"required node property type", graphTypeConstraint{EntityType: "NODE", Element: "Person", Properties: []string{"name"}, Required: true, Type: "STRING"}, "REQUIRE n.name IS :: STRING NOT NULL"},
		{"relationship property existence", graphTypeConstraint{EntityType: "RELATIONSHIP", Element: "OWNS", Properties: []string{"since"}, Required: true}, "REQUIRE r.since IS NOT NULL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			catalog := graphTypeCatalog{Constraints: []graphTypeConstraint{test.constraint}}
			got := graphTypeVirtualConstraintText(catalog, test.constraint)
			if !strings.Contains(got, test.want) {
				t.Fatalf("virtual constraint = %q; want it to contain %q", got, test.want)
			}
			if !strings.Contains(got, "CONSTRAINT constraint_") {
				t.Fatalf("virtual constraint lacks its generated Neo4j-style name: %q", got)
			}
		})
	}
}

func TestGraphTypeVirtualInlinePropertyConstraintFormatting(t *testing.T) {
	nodeProperties := []graphTypeProperty{
		{Name: "id", Key: true},
		{Name: "email", Unique: true},
	}
	relationshipProperties := []graphTypeProperty{{Name: "code", Key: true}}
	catalog := graphTypeCatalog{
		Nodes:         []graphTypeElement{{Name: "Person", Properties: nodeProperties}},
		Relationships: []graphTypeElement{{Name: "OWNS", Properties: relationshipProperties}},
	}
	hasConstraint := func(rows []string, want string) bool {
		for _, row := range rows {
			if strings.Contains(row, want) {
				return true
			}
		}
		return false
	}
	nodeConstraints := graphTypeVirtualPropertyConstraints(catalog, "NODE", "Person", nodeProperties)
	for _, want := range []string{
		"FOR (n:Person =>) REQUIRE n.id IS KEY",
		"FOR (n:Person =>) REQUIRE n.email IS UNIQUE",
	} {
		if !hasConstraint(nodeConstraints, want) {
			t.Errorf("virtual Person element omitted inline constraint %q: %#v", want, nodeConstraints)
		}
	}
	relationshipConstraints := graphTypeVirtualPropertyConstraints(catalog, "RELATIONSHIP", "OWNS", relationshipProperties)
	if !hasConstraint(relationshipConstraints, "FOR ()-[r:OWNS =>]->() REQUIRE r.code IS KEY") {
		t.Errorf("virtual OWNS element omitted inline constraint: %#v", relationshipConstraints)
	}
}

func TestGraphTypeVirtualGraphReusesAnyEndpointWithinRelationship(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET {
		()-[:UNBOUNDED => {weight :: INTEGER}]->(),
		CONSTRAINT orphan_weight FOR ()-[r:ORPHAN]->() REQUIRE r.weight IS :: INTEGER
	}`); err != nil {
		t.Fatalf("set graph type with unbounded relationship types: %v", err)
	}
	result, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH`)
	if err != nil {
		t.Fatal(err)
	}
	nodes := result.Rows[0][0].([]any)
	anyLabels := make([]*graph.Node, 0, 2)
	for _, value := range nodes {
		if node := value.(*graph.Node); len(node.Labels) == 1 && node.Labels[0] == "AnyLabel" {
			anyLabels = append(anyLabels, node)
		}
	}
	if len(anyLabels) != 2 {
		t.Fatalf("each unconstrained relationship should have one AnyLabel endpoint node, got %d: %#v", len(anyLabels), anyLabels)
	}
	relationships := result.Rows[0][1].([]any)
	for _, value := range relationships {
		rel := value.(*graph.Relationship)
		if rel.Type != "RELATIONSHIP_ELEMENT_TYPE" && rel.Type != "RELATIONSHIP_TYPE" {
			continue
		}
		if rel.VirtualStart != rel.VirtualEnd || rel.VirtualStart.Labels[0] != "AnyLabel" {
			t.Errorf("unbounded %s relationship %v endpoints do not share their virtual any-node: start=%#v end=%#v", rel.Type, rel.Props["relationshipType"], rel.VirtualStart, rel.VirtualEnd)
		}
	}
}

func TestShowCurrentGraphTypeWhereWithoutYield(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident {name :: STRING}) }`); err != nil {
		t.Fatal(err)
	}

	matched, err := d.Query(`SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Person'`)
	if err != nil || matched.RowCount() != 1 || !strings.Contains(matched.Rows[0][0].(string), "Person") {
		t.Fatalf("SHOW CURRENT GRAPH TYPE WHERE = %#v, err=%v", matched, err)
	}
	unmatched, err := d.Query(`SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Missing'`)
	if err != nil || unmatched.RowCount() != 0 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE with non-matching WHERE = %#v, err=%v", unmatched, err)
	}
	virtual, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) > 0`)
	if err != nil || virtual.RowCount() != 1 || len(virtual.Columns) != 2 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE AS GRAPH WHERE = %#v, err=%v", virtual, err)
	}
	virtualUnmatched, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) = 0`)
	if err != nil || virtualUnmatched.RowCount() != 0 {
		t.Fatalf("SHOW CURRENT GRAPH TYPE AS GRAPH with non-matching WHERE = %#v, err=%v", virtualUnmatched, err)
	}

	for _, query := range []struct {
		name string
		text string
	}{
		{name: "specification", text: `SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Person'`},
		{name: "virtual graph", text: `SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) > 0`},
	} {
		t.Run(query.name, func(t *testing.T) {
			for _, mode := range []string{"EXPLAIN ", "PROFILE "} {
				result, err := d.Query(mode + query.text)
				if err != nil {
					t.Fatalf("%s%s: %v", mode, query.text, err)
				}
				plan := result.Plan
				if mode == "PROFILE " {
					plan = result.Profile
					if result.RowCount() != 1 {
						t.Errorf("%s%s returned %d rows, want one", mode, query.text, result.RowCount())
					}
				}
				if plan == nil || findGraphTypePlanOperator(plan, "ShowCurrentGraphType") == nil || findGraphTypePlanOperator(plan, "Filter") == nil {
					t.Errorf("%s%s plan omitted the graph-type source or WHERE filter: %#v", mode, query.text, plan)
				}
			}
		})
	}
	for _, mode := range []string{"EXPLAIN ", "PROFILE "} {
		result, err := d.Query(mode + `SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Person' AND 'YIELD' = 'YIELD'`)
		if err != nil {
			t.Fatalf("%sSHOW CURRENT GRAPH TYPE with YIELD in a literal: %v", mode, err)
		}
		if mode == "EXPLAIN " && findGraphTypePlanOperator(result.Plan, "Filter") == nil {
			t.Fatalf("implicit SHOW WHERE misclassified a quoted YIELD as a clause: %#v", result.Plan)
		}
		if mode == "PROFILE " && (result.Profile == nil || result.RowCount() != 1) {
			t.Fatalf("implicit SHOW WHERE with quoted YIELD = %#v", result)
		}
	}
}

func TestGraphTypeImplicitWhereOffsetLexicalCases(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  int
	}{
		{name: "default columns", query: `SHOW CURRENT GRAPH TYPE WHERE specification <> ''`, want: len("SHOW CURRENT GRAPH TYPE ")},
		{name: "virtual graph columns", query: `SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) > 0`, want: len("SHOW CURRENT GRAPH TYPE AS GRAPH ")},
		{name: "leading whitespace", query: `  SHOW CURRENT GRAPH TYPE WHERE specification <> ''`, want: len("  SHOW CURRENT GRAPH TYPE ")},
		{name: "literal contains yield keyword", query: `SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS ' YIELD '`, want: len("SHOW CURRENT GRAPH TYPE ")},
		{name: "explicit yield", query: `SHOW CURRENT GRAPH TYPE YIELD specification WHERE specification <> ''`, want: -1},
		{name: "missing where", query: `SHOW CURRENT GRAPH TYPE`, want: -1},
		{name: "other command", query: `SHOW CONSTRAINTS WHERE name <> ''`, want: -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphTypeImplicitWhereOffset(tc.query); got != tc.want {
				t.Fatalf("implicit WHERE offset = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestShowCurrentGraphTypeGeneralCypherContinuationUsesDatabase(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:ContinuationSeed {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident {name :: STRING}) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`ALTER CURRENT GRAPH TYPE ADD {
		(:Person)-[:KNOWS => {since :: DATE}]->(:Person),
		()-[:GENERAL =>{since :: DATE}]->()
	}`); err != nil {
		t.Fatal(err)
	}

	virtualNodes, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
		UNWIND nodes AS n
		RETURN n.label AS label ORDER BY label`)
	wantVirtualNodes := [][]any{{"Person"}, {"Resident"}, {nil}}
	if err != nil || !reflect.DeepEqual(virtualNodes.Rows, wantVirtualNodes) {
		t.Fatalf("graph type virtual-node continuation = %#v, err=%v", virtualNodes, err)
	}
	virtualNodeOrder, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
		UNWIND nodes AS n RETURN labels(n)[0]`)
	if err != nil || !reflect.DeepEqual(virtualNodeOrder.Rows, [][]any{{"NodeElementType"}, {"NodeLabel"}, {"AnyLabel"}}) {
		t.Fatalf("graph type virtual-node order = %#v, err=%v", virtualNodeOrder, err)
	}
	virtualRelationships, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD relationships
		UNWIND relationships AS r
		RETURN r.relationshipType AS type ORDER BY type`)
	wantVirtualRelationships := [][]any{{"GENERAL"}, {"KNOWS"}, {nil}}
	if err != nil || !reflect.DeepEqual(virtualRelationships.Rows, wantVirtualRelationships) {
		t.Fatalf("graph type virtual-relationship continuation = %#v, err=%v", virtualRelationships, err)
	}
	virtualRelationshipOrder, err := d.Query(`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD relationships
		UNWIND relationships AS r RETURN type(r)`)
	wantVirtualRelationshipOrder := [][]any{{"IMPLIES"}, {"RELATIONSHIP_ELEMENT_TYPE"}, {"RELATIONSHIP_ELEMENT_TYPE"}}
	if err != nil || !reflect.DeepEqual(virtualRelationshipOrder.Rows, wantVirtualRelationshipOrder) {
		t.Fatalf("graph type virtual-relationship order = %#v, err=%v", virtualRelationshipOrder, err)
	}
	for _, test := range []struct {
		query      string
		wantColumn string
		wantRows   int
	}{
		{`SHOW CURRENT GRAPH TYPE YIELD * RETURN specification`, "specification", 1},
		{`SHOW CURRENT GRAPH TYPE YIELD * WHERE specification <> '' RETURN specification`, "specification", 1},
		{`SHOW CURRENT GRAPH TYPE YIELD * WHERE specification = 'missing' RETURN specification`, "specification", 0},
		{`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD * UNWIND nodes AS n RETURN n.label`, "n.label", 3},
	} {
		result, err := d.Query(test.query)
		if err != nil || !reflect.DeepEqual(result.Columns, []string{test.wantColumn}) || result.RowCount() != test.wantRows {
			t.Fatalf("graph type SHOW wildcard continuation %q = %#v, err=%v", test.query, result, err)
		}
		explained, err := d.Query(`EXPLAIN CYPHER 25 ` + test.query)
		if err != nil || findGraphTypePlanOperator(explained.Plan, "ShowCurrentGraphType") == nil {
			t.Fatalf("EXPLAIN wildcard continuation %q = %#v, err=%v", test.query, explained, err)
		}
		if test.wantRows == 0 && findGraphTypePlanOperator(explained.Plan, "Filter") == nil {
			t.Fatalf("EXPLAIN omitted the rejecting WHERE filter for %q: %#v", test.query, explained.Plan)
		}
		profiled, err := d.Query(`PROFILE CYPHER 25 ` + test.query)
		if err != nil || findGraphTypePlanOperator(profiled.Profile, "ShowCurrentGraphType") == nil || !reflect.DeepEqual(profiled.Rows, result.Rows) {
			t.Fatalf("PROFILE wildcard continuation %q = %#v, err=%v; want rows %#v", test.query, profiled, err, result.Rows)
		}
		if source := findGraphTypePlanOperator(profiled.Profile, "ShowCurrentGraphType"); source["rows"] != int64(1) || source["dbHits"] != int64(1) {
			t.Fatalf("PROFILE wildcard continuation source counters = %#v, want one catalog row/hit", source)
		}
		if test.wantRows == 0 && profiled.Profile["rows"] != int64(0) {
			t.Fatalf("PROFILE rejecting WHERE result rows = %#v, want zero", profiled.Profile["rows"])
		}
	}

	matched, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification
		MATCH (n:ContinuationSeed)
		RETURN n.name AS name, specification IS NOT NULL AS hasSpecification`)
	if err != nil || !reflect.DeepEqual(matched.Rows, [][]any{{"Ada", true}}) {
		t.Fatalf("graph type SHOW MATCH continuation = %#v, err=%v", matched, err)
	}

	created, err := d.Query(`SHOW CURRENT GRAPH TYPE YIELD specification
		CREATE (n:AfterGraphTypeShow)
		SET n.specification = specification
		RETURN labels(n) AS labels, n.specification IS NOT NULL AS saved`)
	if err != nil || !reflect.DeepEqual(created.Rows, [][]any{{[]any{"AfterGraphTypeShow"}, true}}) {
		t.Fatalf("graph type SHOW write continuation = %#v, err=%v", created, err)
	}
	stored, err := d.Query(`MATCH (n:AfterGraphTypeShow) RETURN n.specification`)
	if err != nil || stored.RowCount() != 1 || stored.Rows[0][0] == nil {
		t.Fatalf("SHOW continuation write was not committed: %#v, err=%v", stored, err)
	}
}

func TestSingleFileGraphTypeShowWildcardContinuationSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-show.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident {name :: STRING}) }`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`ALTER CURRENT GRAPH TYPE ADD { (:Person)-[:KNOWS => {since :: DATE}]->(:Person) }`); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * RETURN count(*)`,
		`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * WHERE specification <> '' RETURN count(*)`,
		`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD * RETURN count(*)`,
	}
	for _, query := range queries {
		result, err := database.Query(query)
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
			t.Fatalf("single-file wildcard graph-type continuation %q = %#v, err=%v", query, result, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	result, err := reopened.Query(queries[2])
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("reopened single-file wildcard graph-type continuation = %#v, err=%v", result, err)
	}
}

func TestGraphTypeParsesAndEnforcesNeo4jDocumentedDefinition(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	definition := `CYPHER 25 ALTER CURRENT GRAPH TYPE SET {
		(p:Person => :Resident {name :: STRING, ssn :: INTEGER})
			REQUIRE (p.name, p.ssn) IS KEY,
		(:Pet => :Resident&Animal {insuranceNumber :: INTEGER IS KEY,
			healthCertificate :: STRING IS UNIQUE, name :: STRING}),
		(:Robot => :Resident {application :: STRING NOT NULL}),
		(:City => {name :: STRING NOT NULL, population :: INTEGER}),
		(:Resident)-[:LIVES_IN => {since :: DATE NOT NULL}]->(:City),
		CONSTRAINT company_name FOR (c:Company) REQUIRE c.name IS KEY,
		CONSTRAINT animal_id FOR (a:Animal) REQUIRE a.id IS UNIQUE,
		CONSTRAINT resident_address FOR (resident:Resident) REQUIRE resident.address :: STRING
	}`
	if _, err := d.Query(definition); err != nil {
		t.Fatalf("set graph type from Neo4j manual definition: %v", err)
	}
	if _, err := d.Query(`CREATE
		(:Person:Resident {name: 'Alice', ssn: 1, address: 'A'}),
		(:Pet:Resident:Animal {insuranceNumber: 7, healthCertificate: 'H-7', name: 'Milo', id: 99}),
		(:Robot:Resident {application: 'R-1'}),
		(:City {name: 'Rome', population: 2800000}),
		(:Company {name: 'Acme'}),
		(:Person:Resident {name: 'Alice', ssn: 1, address: 'A'})`); err == nil {
		t.Fatal("graph type accepted duplicate node keys")
	}
	if _, err := d.Query(`CREATE
		(:Person:Resident {name: 'Alice', ssn: 1, address: 'A'}),
		(:Pet:Resident:Animal {insuranceNumber: 7, healthCertificate: 'H-7', name: 'Milo', id: 99}),
		(:Robot:Resident {application: 'R-1'}),
		(:City {name: 'Rome', population: 2800000}),
		(:Company {name: 'Acme'}),
		(:Resident)-[:LIVES_IN {since: date('2026-01-01')}]->(:City {name: 'Milan', population: 1300000})`); err != nil {
		t.Fatalf("graph type rejected documented valid data: %v", err)
	}
	for _, invalid := range []string{
		`CREATE (:Person:Resident {name: 42, ssn: 2, address: 'B'})`,
		`CREATE (:Robot:Resident {application: null})`,
		`CREATE (:Company {name: 'Acme'})`,
		`CREATE (:Resident)-[:LIVES_IN {since: 'yesterday'}]->(:City {name: 'Naples', population: 900000})`,
	} {
		if _, err := d.Query(invalid); err == nil {
			t.Errorf("graph type accepted invalid data %q", invalid)
		}
	}
}

func TestGraphTypeAlterConstraintSyntaxErrorMatchesNeo4jLocationFormat(t *testing.T) {
	singleLine := "CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS UNIQUE}) }"
	got := graphTypeAlterConstraintSyntaxError(singleLine)
	want := "Constraint definitions are not supported in the ALTER CURRENT GRAPH TYPE ALTER operation. " +
		"(line 1, column 71 (offset: 70))\n\"" + singleLine + "\"\n" + strings.Repeat(" ", 71) + "^"
	if got == nil || got.Error() != want {
		t.Fatalf("single-line syntax error = %v, want %q", got, want)
	}
	multipleConstraints := singleLine + " /* IS NODE KEY */"
	if got := graphTypeAlterConstraintSyntaxError(multipleConstraints); got == nil || !strings.Contains(got.Error(), "(offset: 70)") {
		t.Fatalf("syntax location did not select the first constraint token: %v", got)
	}
	if got := graphTypeAlterConstraintSyntaxError(singleLine + "\n"); got == nil || !strings.Contains(got.Error(), "(line 1, column 71 (offset: 70))") {
		t.Fatalf("syntax location before trailing newline = %v", got)
	}

	multiLine := "CYPHER 25\nALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS NODE KEY}) }"
	got = graphTypeAlterConstraintSyntaxError(multiLine)
	if got == nil || !strings.Contains(got.Error(), "(line 2, column 61 (offset: 70))") {
		t.Fatalf("multi-line syntax location = %v", got)
	}
	windowsLine := "CYPHER 25\r\nALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER IS UNIQUE}) }"
	got = graphTypeAlterConstraintSyntaxError(windowsLine)
	if got == nil || !strings.Contains(got.Error(), "(line 2, column 61 (offset: 71))") || strings.Contains(got.Error(), `\r`) {
		t.Fatalf("CRLF syntax location = %v", got)
	}
	if got := graphTypeAlterConstraintSyntaxError("CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: INTEGER}) }"); got != nil {
		t.Fatalf("constraint-free ALTER returned syntax error: %v", got)
	}
	for _, source := range []string{
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {`IS UNIQUE` :: STRING}) }",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: STRING}) } // IS NODE KEY",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {id :: STRING}) /* IS UNIQUE */ }",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Person => {`IS NODE KEY` :: STRING}) }",
	} {
		if got := graphTypeAlterConstraintSyntaxError(source); got != nil {
			t.Errorf("quoted/commented constraint keyword was treated as syntax: %v\nsource: %s", got, source)
		}
	}
}

func TestGraphTypeNullableListDiagnosticMatchesNeo4j(t *testing.T) {
	source := "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { CONSTRAINT invalid_uuid_list FOR (n:InvalidUuidListProbe) REQUIRE n.value IS :: LIST<UUID> }"
	offset := strings.Index(source, "LIST<UUID>")
	got := graphTypeSyntaxErrorWithPosition(source, errors.New(`unsupported graph type constraint type "LIST<UUID>"`))
	want := "Failed to create graph type constraint: Invalid property type `LIST<UUID>`. Lists cannot have nullable inner types. " +
		fmt.Sprintf("(line 1, column %d (offset: %d))\n\"%s\"\n%s^", offset+1, offset, source, strings.Repeat(" ", offset+1))
	if got == nil || got.Error() != want {
		t.Fatalf("nullable-list syntax error = %v, want %q", got, want)
	}
}

func TestGraphTypeSyntaxErrorFormatterCoverageEdges(t *testing.T) {
	syntaxSource := "CYPHER 25\nFROBNICATE\nNEXT"
	tokenOffset := strings.Index(syntaxSource, "FROBNICATE")
	got := graphTypeExpectedSyntaxErrorWithTokenLength(syntaxSource, tokenOffset, len(syntaxSource), "'INTEGER'")
	if got == nil || !strings.Contains(got.Error(), fmt.Sprintf("(line 2, column 1 (offset: %d))", tokenOffset)) || !strings.Contains(got.Error(), "Invalid input 'FROBNICATE\nNEXT'") {
		t.Fatalf("multiline syntax error with oversized token length = %v", got)
	}
	if got := graphTypeExpectedSyntaxErrorWithTokenLength(syntaxSource, -1, 1, "'INTEGER'"); got == nil || got.Error() != "invalid graph type syntax error offset -1" {
		t.Fatalf("negative syntax-error offset = %v", got)
	}
	nullableSource := "CYPHER 25\nLIST<UUID>"
	if got := graphTypeNullableListSyntaxError(nullableSource, len(nullableSource), "LIST<UUID>"); got == nil || got.Error() != fmt.Sprintf("invalid graph type syntax error offset %d", len(nullableSource)) {
		t.Fatalf("out-of-range nullable-list offset = %v", got)
	}
	tokenOffset = strings.Index(nullableSource, "LIST<UUID>")
	got = graphTypeNullableListSyntaxError(nullableSource, tokenOffset, "LIST<UUID>")
	if got == nil || !strings.Contains(got.Error(), fmt.Sprintf("(line 2, column 1 (offset: %d))", tokenOffset)) || !strings.Contains(got.Error(), "Lists cannot have nullable inner types.") {
		t.Fatalf("multiline nullable-list diagnostic = %v", got)
	}
}

func TestGraphTypeAlterConstraintKeywordOffsetLexicalCases(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   int
	}{
		{name: "empty", source: "", want: -1},
		{name: "node unique", source: "IS UNIQUE", want: 0},
		{name: "node key", source: "is node key", want: 0},
		{name: "relationship unique", source: "IS RELATIONSHIP UNIQUE", want: 0},
		{name: "relationship key", source: "IS RELATIONSHIP KEY", want: 0},
		{name: "comments separate words", source: "IS /* between */ NODE // and\n KEY", want: 0},
		{name: "single quoted literal", source: "'IS UNIQUE'", want: -1},
		{name: "escaped quote in literal", source: `'literal \' IS UNIQUE'`, want: -1},
		{name: "doubled quote in literal", source: `'literal '' IS UNIQUE'`, want: -1},
		{name: "double quoted literal", source: `"IS UNIQUE"`, want: -1},
		{name: "backtick identifier", source: "`IS UNIQUE`", want: -1},
		{name: "escaped backtick identifier", source: "`name`` IS UNIQUE`", want: -1},
		{name: "line comment", source: "// IS UNIQUE", want: -1},
		{name: "block comment", source: "/* IS NODE KEY */", want: -1},
		{name: "unterminated block comment", source: "/* IS UNIQUE", want: -1},
		{name: "unrecognized suffix", source: "IS CONSTRAINT", want: -1},
		{name: "non-keyword prefix", source: "THIS UNIQUE", want: -1},
		{name: "underscore boundary", source: "IS_NODE KEY", want: -1},
		{name: "plain slash", source: "/ IS UNIQUE", want: 2},
		{name: "slash after operator", source: "IS / KEY", want: -1},
		{name: "operator followed by line comment", source: "IS // comment", want: -1},
		{name: "operator followed by unterminated block comment", source: "IS /* comment", want: -1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := graphTypeAlterConstraintKeywordOffset(test.source); got != test.want {
				t.Fatalf("graphTypeAlterConstraintKeywordOffset(%q) = %d, want %d", test.source, got, test.want)
			}
		})
	}
}

func TestGraphTypePartialNodeDropErrorMatchesNeo4j(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => :Resident {name :: STRING NOT NULL, age :: INTEGER}) }"); err != nil {
		t.Fatal(err)
	}
	_, err = d.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person => :Resident) }")
	want := "The node element type (:`Person` => :`Resident` {`age` :: INTEGER, `name` :: STRING NOT NULL}) " +
		"identified by the label `Person` is different to the one specified in the query (:`Person` => :`Resident`)."
	if err == nil || err.Error() != want {
		t.Fatalf("partial node graph-type DROP error = %v, want %q", err, want)
	}
	if _, err := d.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Person)-[:KNOWS => {since :: INTEGER NOT NULL}]->(:Person) }"); err != nil {
		t.Fatal(err)
	}
	_, err = d.Query("CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Person)-[:KNOWS => {since :: STRING NOT NULL}]->(:Person) }")
	want = "The relationship element type (:`Person` =>)-[:`KNOWS` => {`since` :: INTEGER NOT NULL}]->(:`Person` =>) " +
		"identified by the relationship type `KNOWS` is different to the one specified in the query " +
		"(:`Person`)-[:`KNOWS` => {`since` :: STRING NOT NULL}]->(:`Person`)."
	if err == nil || err.Error() != want {
		t.Fatalf("mismatched relationship graph-type DROP error = %v, want %q", err, want)
	}
}
