package databasecopy

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// example is the one of Neo4j's manual for shards.
const example = `CREATE (p1:Person:S2 {id: 123, name: 'Ava'}), (p2:Person:S2 {id: 124, name: 'Bob'}),
	(p3:Person:S3 {id: 125, name: 'Cat', age: 54}), (p4:Person:S3 {id: 126, name: 'Dan'}),
	(t1:Team:S1:SAll {id: 1, name: 'Foo', mascot: 'Pink Panther'}), (t2:Team:S1:SAll {id: 2, name: 'Bar', mascot: 'Cookie Monster'}),
	(d1:Division:SAll {name: 'Marketing'}),
	(p1)-[:MEMBER {since: 1, role: 'a'}]->(t1), (p2)-[:MEMBER]->(t2), (p3)-[:MEMBER]->(t1), (p4)-[:MEMBER]->(t2), (t1)-[:PART {of: 1}]->(d1)`

func TestCopyWithFilters(t *testing.T) {
	source := newDatabase(t, example)
	shards := []string{"S1", "S2", "S3", "SAll"}
	for _, test := range []struct {
		name    string
		options Options
		want    string
	}{
		{"shard 1", Options{OnlyNodesWithLabels: []string{"S1", "SAll"}, SkipLabels: shards}, `
			:Team {id: 1, mascot: Pink Panther, name: Foo}
			:Team {id: 2, mascot: Cookie Monster, name: Bar}
			:Division {name: Marketing}
			4-PART-6 {of: 1}`},
		{"shard 2", Options{OnlyNodesWithLabels: []string{"S2", "SAll"}, SkipLabels: shards, OnlyNodeProperties: []Property{{"Team", "id"}}}, `
			:Person {id: 123, name: Ava}
			:Person {id: 124, name: Bob}
			:Team {id: 1}
			:Team {id: 2}
			:Division {name: Marketing}
			0-MEMBER-4 {role: a, since: 1}
			1-MEMBER-5 {}
			4-PART-6 {of: 1}`},
		{"shard 3", Options{OnlyNodesWithLabels: []string{"S3", "SAll"}, SkipLabels: shards, SkipNodeProperties: []Property{{"Team", "name"}, {"Team", "mascot"}}}, `
			:Person {age: 54, id: 125, name: Cat}
			:Person {id: 126, name: Dan}
			:Team {id: 1}
			:Team {id: 2}
			:Division {name: Marketing}
			2-MEMBER-4 {}
			3-MEMBER-5 {}
			4-PART-6 {of: 1}`},
		{"without some nodes", Options{IgnoreNodesWithLabels: []string{"Person", "S1"}}, `
			:Division:SAll {name: Marketing}`},
		{"some relationships", Options{IgnoreNodesWithLabels: []string{"S3"}, OnlyRelationshipsWithTypes: []string{"PART"}, SkipProperties: []string{"id", "mascot", "of"}}, `
			:Person:S2 {name: Ava}
			:Person:S2 {name: Bob}
			:S1:SAll:Team {name: Foo}
			:S1:SAll:Team {name: Bar}
			:Division:SAll {name: Marketing}
			4-PART-6 {}`},
		{"without some relationships, and with new IDs", Options{OnlyNodesWithLabels: []string{"S2", "Team"}, IgnoreRelationshipsWithTypes: []string{"PART"}, SkipNodeProperties: []Property{{"Team", "mascot"}, {"S1", "id"}},
			OnlyRelationshipProperties: []Property{{"MEMBER", "since"}}, CompactIDs: true}, `
			:Person:S2 {id: 123, name: Ava}
			:Person:S2 {id: 124, name: Bob}
			:S1:SAll:Team {name: Foo}
			:S1:SAll:Team {name: Bar}
			0-MEMBER-2 {since: 1}
			1-MEMBER-3 {}`},
		{"without a property of a type", Options{OnlyNodesWithLabels: []string{"S2", "Team"}, SkipRelationshipProperties: []Property{{"MEMBER", "since"}, {"PART", "x"}}, SkipLabels: []string{"SAll"}, OnlyNodeProperties: []Property{{"Team", "id"}, {"S1", "name"}, {"S2", "x"}}}, `
			:Person:S2 {}
			:Person:S2 {}
			:S1:Team {id: 1, name: Foo}
			:S1:Team {id: 2, name: Bar}
			0-MEMBER-4 {role: a}
			1-MEMBER-5 {}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "copy.gqlite")
			counts, err := Copy(source, target, test.options)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Split(strings.ReplaceAll(strings.TrimSpace(test.want), "\t", ""), "\n")
			got := contents(t, target)
			if !slices.Equal(got, want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if counts.Nodes+counts.Relationships != int64(len(want)) {
				t.Errorf("counts %+v", counts)
			}
		})
	}
}

// Names of data that is not in the copy are not there either.
func TestCopyForgetsNames(t *testing.T) {
	source := newDatabase(t, `CREATE (:Secret {hidden: 1})-[:HUSH {quiet: 1}]->(:Open)`)
	target := filepath.Join(t.TempDir(), "copy.gqlite")
	if _, err := Copy(source, target, Options{IgnoreNodesWithLabels: []string{"Secret"}}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Secret", "hidden", "HUSH", "quiet"} {
		if strings.Contains(string(content), name) {
			t.Errorf("%s is in the file", name)
		}
	}
}

func TestCopySchema(t *testing.T) {
	source := newDatabase(t, `CREATE (:A {x: 1, y: 2, z: 3, t: 'some text', e: [1.0, 2.0, 3.0]})`,
		"CREATE INDEX a FOR (n:A) ON (n.x)", "CREATE TEXT INDEX `odd``; name` FOR (n:A) ON (n.t)",
		"CREATE CONSTRAINT b FOR (n:A) REQUIRE n.y IS UNIQUE",
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.z IS NOT NULL", "CREATE CONSTRAINT d FOR (n:A) REQUIRE n.z IS :: INTEGER",
		"CREATE FULLTEXT INDEX f FOR (n:A|B) ON EACH [n.t]",
		"CREATE VECTOR INDEX v FOR (n:A) ON n.e OPTIONS {indexConfig: {`vector.dimensions`: 3, `vector.similarity_function`: 'euclidean'}}")
	typed := newDatabase(t, `CREATE (:P {name: 'Ann', age: 3})`, "CREATE INDEX later FOR (n:P) ON (n.name)",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE SET {(p:P => {name :: STRING NOT NULL}), CONSTRAINT key FOR (p:P) REQUIRE p.age IS UNIQUE}")
	for _, source := range []string{source, typed} {
		want := schema(t, source)
		direct := filepath.Join(t.TempDir(), "copy.gqlite")
		if _, err := Copy(source, direct, Options{CopySchema: true}); err != nil {
			t.Fatal(err)
		}
		if got := schema(t, direct); got != want {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
		if !slices.Equal(contents(t, direct), contents(t, source)) {
			t.Errorf("got %v", contents(t, direct))
		}

		later := filepath.Join(t.TempDir(), "later.gqlite")
		folder := t.TempDir()
		if _, err := Copy(source, later, Options{SchemaDirectory: folder}); err != nil {
			t.Fatal(err)
		}
		if got := schema(t, later); got == want {
			t.Error("the schema is in the copy")
		}
		script, err := os.ReadFile(filepath.Join(folder, "later-schema.cypher"))
		if err != nil {
			t.Fatal(err)
		}
		if err := runScript(later, string(script)); err != nil {
			t.Fatal(err)
		}
		if got := schema(t, later); got != want {
			t.Errorf("after the script: got\n%s\nwant\n%s", got, want)
		}
	}
}

func TestCopyInPlace(t *testing.T) {
	path := newDatabase(t, `UNWIND range(1, 2000) AS i CREATE (:N {i: i, text: 'some text'})`, `MATCH (n:N) WHERE n.i < 1999 DELETE n`, "CREATE INDEX a FOR (n:N) ON (n.i)")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Copy(path, path, Options{CopySchema: true, CompactIDs: true}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || after.Size() >= before.Size()/2 {
		t.Errorf("%d bytes are %d now, %v", before.Size(), after.Size(), err)
	}
	if got := strings.Join(contents(t, path), "\n"); got != ":N {i: 1999, text: some text}\n:N {i: 2000, text: some text}" {
		t.Errorf("got %s", got)
	}
}

func TestCopyOfArchives(t *testing.T) {
	source := newDatabase(t, `CREATE (:A {x: 1})`)
	archive, copied := filepath.Join(t.TempDir(), "a.gqlb"), filepath.Join(t.TempDir(), "b.gqlite")
	if _, err := Copy(source, archive, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Copy(archive, copied, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, copied); !slices.Equal(got, []string{":A {x: 1}"}) {
		t.Errorf("got %v", got)
	}
}

func TestRefusedCopies(t *testing.T) {
	source, folder := newDatabase(t, `CREATE (:A {x: 1}), (:A {x: 2})`, "CREATE CONSTRAINT c FOR (n:A) REQUIRE n.x IS NOT NULL"), t.TempDir()
	existing := newDatabase(t, `CREATE (:Mine)`)
	node, kind := []Property{{"A", "x"}}, []string{"A"}
	for _, test := range []struct {
		source, target string
		options        Options
		want           string
	}{
		{source, existing, Options{}, "already exists"},
		{filepath.Join(folder, "missing.gqlite"), filepath.Join(folder, "b.gqlite"), Options{}, "missing.gqlite"},
		{source, filepath.Join(folder, "b"), Options{}, "must end with .gqlite"},
		{source, filepath.Join(folder, "b.gqlite"), Options{CopySchema: true, SkipProperties: []string{"x"}}, "CREATE CONSTRAINT"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipNodeProperties: node, OnlyNodeProperties: node}, "--skip-node-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipProperties: kind, OnlyNodeProperties: node}, "--skip-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipProperties: kind, SkipNodeProperties: node}, "--skip-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipProperties: kind, OnlyRelationshipProperties: node}, "--skip-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipProperties: kind, SkipRelationshipProperties: node}, "--skip-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{SkipRelationshipProperties: node, OnlyRelationshipProperties: node}, "--skip-relationship-properties"},
		{source, filepath.Join(folder, "b.gqlite"), Options{OnlyNodesWithLabels: kind, IgnoreNodesWithLabels: kind}, "--ignore-nodes-with-labels"},
		{source, filepath.Join(folder, "b.gqlite"), Options{OnlyRelationshipsWithTypes: kind, IgnoreRelationshipsWithTypes: kind}, "--ignore-relationships-with-types"},
	} {
		if _, err := Copy(test.source, test.target, test.options); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s, %+v: got %v, want %q", test.target, test.options, err, test.want)
		}
	}
	if left, err := os.ReadDir(folder); err != nil || len(left) != 0 {
		t.Errorf("there is %v, %v", left, err)
	}
	if got := contents(t, existing); !slices.Equal(got, []string{":Mine {}"}) {
		t.Errorf("the existing database has %v", got)
	}
}

func TestNames(t *testing.T) {
	for _, test := range []struct{ text, want string }{
		{"Cat,Dog", `["Cat" "Dog"]`},
		{"`My,label`, Dog", `["My,label" "Dog"]`},
		{"`a``b`", "[\"a`b\"]"},
		{"Cat,", "name"}, {"", "name"}, {"`Cat", "backtick"}, {"`Cat`x", "backtick"},
	} {
		names, err := Names(test.text)
		if got := fmt.Sprintf("%q", names); err == nil && got != test.want || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %s, %v, want %s", test.text, got, err, test.want)
		}
	}
	for _, test := range []struct{ text, want string }{
		{"Cat.name,Dog.age", `[{"Cat" "name"} {"Dog" "age"}]`},
		{"`My.label`.`a,b`", `[{"My.label" "a,b"}]`},
		{"Cat", "label.property"}, {"a.b.c", "label.property"}, {"Cat.", "label.property"},
	} {
		names, err := Properties(test.text)
		if got := fmt.Sprintf("%q", names); err == nil && got != test.want || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %s, %v, want %s", test.text, got, err, test.want)
		}
	}
}

// newDatabase returns the path of a database after the queries.
func newDatabase(t *testing.T, queries ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.gqlite")
	if err := withDatabase(path, func(d *db.DB) error {
		for _, query := range queries {
			if _, err := d.Query(query); err != nil {
				return fmt.Errorf("%s: %w", query, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func withDatabase(path string, use func(*db.DB) error) error {
	d, err := db.Open(path)
	if err != nil {
		return err
	}
	if err := use(d); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

func runScript(path, script string) error {
	return withDatabase(path, func(d *db.DB) error {
		for _, command := range strings.Split(strings.TrimSpace(script), ";\n") {
			if command = strings.TrimSuffix(command, ";"); command == "" {
				continue
			}
			if _, err := d.Query(command); err != nil {
				return fmt.Errorf("%s: %w", command, err)
			}
		}
		return nil
	})
}

// schema returns the indexes and constraints of a database as text.
func schema(t *testing.T, path string) string {
	t.Helper()
	var out []string
	if err := withDatabase(path, func(d *db.DB) error {
		for _, query := range []string{
			"CYPHER 25 SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, owningConstraint, options, state ORDER BY name",
			"CYPHER 25 SHOW CONSTRAINTS YIELD name, type, entityType, labelsOrTypes, properties, propertyType ORDER BY name",
			"CYPHER 25 SHOW CURRENT GRAPH TYPE",
		} {
			result, err := d.Query(query)
			if err != nil {
				return err
			}
			for _, row := range result.Rows {
				out = append(out, fmt.Sprint(row))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

func contents(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	if err := withDatabase(path, func(d *db.DB) error {
		for _, query := range []string{
			"MATCH (n) WITH n, COLLECT {UNWIND labels(n) AS l RETURN l ORDER BY l} AS labels, COLLECT {UNWIND keys(n) AS k WITH k WHERE k <> 'e' RETURN k + ': ' + toString(n[k]) ORDER BY k} AS properties ORDER BY id(n) RETURN labels, properties",
			"MATCH (a)-[r]->(b) WITH a, r, b, COLLECT {UNWIND keys(r) AS k RETURN k + ': ' + toString(r[k]) ORDER BY k} AS properties ORDER BY id(r) RETURN toString(id(a)) + '-' + type(r) + '-' + toString(id(b)), properties",
		} {
			result, err := d.Query(query)
			if err != nil {
				return err
			}
			for _, row := range result.Rows {
				name := row[0]
				if labels, ok := name.([]any); ok {
					text := ""
					for _, label := range labels {
						text += ":" + label.(string)
					}
					name = text
				}
				var properties []string
				for _, property := range row[1].([]any) {
					properties = append(properties, property.(string))
				}
				out = append(out, fmt.Sprintf("%v {%s}", name, strings.Join(properties, ", ")))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
