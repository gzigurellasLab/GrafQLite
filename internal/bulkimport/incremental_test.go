package bulkimport

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// people makes a database where persons have unique names and films unique
// numbers.
func people(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "people.gqlite")
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE CONSTRAINT FOR (p:Person) REQUIRE p.name IS UNIQUE",
		"CREATE CONSTRAINT FOR (f:Film) REQUIRE f.number IS NODE KEY",
		"CREATE CONSTRAINT age FOR (p:Person) REQUIRE p.age IS :: INTEGER",
		"CREATE (a:Person {name: 'Ann', age: 5, town: 'Rome'})-[:KNOWS {year: 1}]->(b:Person {name: 'Bob'}), (a)-[:KNOWS {year: 2}]->(b), (a)-[:SAW]->(:Film {number: 7})",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

var before = []string{`0 :Person age=5 name="Ann" town="Rome"`, `1 :Person name="Bob"`, "2 :Film number=7", "0-KNOWS-1 year=1", "0-KNOWS-1 year=2", "0-SAW-2"}

// changes imports files into the database of people, and compares its content.
func (i *testImport) changes(want ...string) Counts {
	i.t.Helper()
	path := people(i.t)
	counts, err := Incremental(path, i.options)
	if err != nil {
		i.t.Errorf("the import: %v", err)
	}
	if got := contents(i.t, path); !slices.Equal(got, want) {
		i.t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return counts
}

func (i *testImport) changesFail(want string) {
	i.t.Helper()
	path := people(i.t)
	if _, err := Incremental(path, i.options); err == nil || !strings.Contains(err.Error(), want) {
		i.t.Errorf("got %v, want %q", err, want)
	}
	if got := contents(i.t, path); !slices.Equal(got, before) {
		i.t.Errorf("after the error there is\n%s", strings.Join(got, "\n"))
	}
}

func TestIncrementalImportAddsData(t *testing.T) {
	i := newTestImport(t).
		nodes("Person", "name:ID(p){label:Person},age:int\nCid,9\n").
		nodes("", `"number:ID(f){label:Film,id-type:int}",title`+"\n8,Up\n").
		relationships("SAW", ":START_ID(p),:END_ID(f)\nCid,8\nAnn,8\nBob,07\n")
	counts := i.changes(before[0], before[1], before[2], `3 :Person age=9 name="Cid"`, `4 :Film number=8 title="Up"`,
		before[3], before[4], before[5], "3-SAW-4", "0-SAW-4", "1-SAW-2")
	if want := (Counts{Nodes: 2, Relationships: 3, Properties: 4}); counts != want {
		t.Errorf("counts %+v, want %+v", counts, want)
	}
	// A header alone says where the nodes of relationships are.
	newTestImport(t).nodes("", "name:ID(label:Person)\n").relationships("LIKES", ":START_ID,:END_ID\nBob,Ann\n").
		changes(append(slices.Clone(before), "1-LIKES-0")...)
}

func TestIncrementalImportChangesNodes(t *testing.T) {
	i := newTestImport(t).nodes("", `:ACTION,name:ID(label:Person),:LABEL,:-LABEL,:-PROPERTY,age:int,pet
U,Ann,Actor;Star,,town;nothing,6,
update,Bob,,Person,,,Rex
,Cid,Actor,,,1,
C,Dan,,,,,
D,Dan,,,,,
`)
	counts := i.changes(`0 :Actor:Person:Star age=6 name="Ann"`, `1 : name="Bob" pet="Rex"`, before[2], `3 :Actor:Person age=1 name="Cid"`, before[3], before[4], before[5])
	if want := (Counts{Nodes: 2, Properties: 3, Updated: 2, Deleted: 1}); counts != want {
		t.Errorf("counts %+v, want %+v", counts, want)
	}
	newTestImport(t).nodes("", ":ACTION,name:ID(label:Person)\nDELETE,Ann\n").changes(before[1], before[2])
	// What only an existing node can lose says that the lines are updates.
	newTestImport(t).nodes("", "name:ID(label:Person),:+LABEL,:-LABEL\nBob,Actor,\n").
		changes(before[0], `1 :Actor:Person name="Bob"`, before[2], before[3], before[4], before[5])
}

func TestIncrementalImportChangesRelationships(t *testing.T) {
	header := "name:ID(label:Person)\n"
	newTestImport(t).nodes("", header).relationships("KNOWS", ":ACTION,:START_ID,:END_ID,year:int{identifier:true},how,:-PROPERTY\nU,Ann,Bob,2,well,\nU,Ann,Bob,1,,year\nC,Bob,Ann,3,,\n").
		changes(before[0], before[1], before[2], "0-KNOWS-1", `0-KNOWS-1 how="well" year=2`, before[5], "1-KNOWS-0 year=3")
	all := newTestImport(t).nodes("", header).relationships("KNOWS", ":ACTION,:START_ID,:END_ID,how\nU,Ann,Bob,well\n")
	all.changesFail("2 relationships have this type and these nodes")
	all.options.SkipBadRelationships, all.options.SkipReport = true, true
	if counts := all.changes(before...); counts != (Counts{Skipped: 1}) {
		t.Errorf("counts %+v", counts)
	}
	all.options.UpdateAllMatching = true
	if counts := all.changes(before[0], before[1], before[2], `0-KNOWS-1 how="well" year=1`, `0-KNOWS-1 how="well" year=2`, before[5]); counts != (Counts{Updated: 2}) {
		t.Errorf("counts %+v", counts)
	}
	newTestImport(t).nodes("", header).relationships("", ":ACTION,:START_ID,:TYPE,:END_ID,year:int{identifier:true}\nD,Ann,KNOWS,Bob,1\n").
		changes(before[0], before[1], before[2], before[4], before[5])
}

func TestIncrementalImportWithInternalIDs(t *testing.T) {
	i := newTestImport(t).nodes("", ":ACTION,:ID,age:int\nU,1,3\nC,9,\n").relationships("KNOWS", ":START_ID,:END_ID\n9,0\n")
	i.options.IDType = "actual"
	i.changes(before[0], `1 :Person age=3 name="Bob"`, before[2], "9 :", before[3], before[4], before[5], "9-KNOWS-0")
}

func TestIncrementalImportErrors(t *testing.T) {
	for _, test := range []struct{ nodes, relationships, want string }{
		{"name:ID(label:Person)\nAnn\n", "", `line 2: another node has the id "Ann"`},
		{":ACTION,name:ID(label:Person)\nU,Eve\n", "", `line 2: no node has the id "Eve"`},
		{":ACTION,name:ID(label:Person)\nX,Eve\n", "", `"X" is not an action`},
		{":ACTION,name:ID(label:Person)\nU,\n", "", "the node has no id"},
		{"name:ID\nEve\n", "", `"name:ID" needs the label of the nodes, such as name:ID{label:Person}`},
		{"town:ID{label:Person}\nEve\n", "", "no constraint makes the property town of the nodes with the label Person unique"},
		{":ID{label:Person}\nEve\n", "", "needs the name of the property"},
		{"name:ID(label:Person)\n", ":ACTION,:START_ID,:END_ID\nU,Bob,Ann\n", "no relationship has this type and these nodes"},
		{"name:ID(label:Person)\n", ":START_ID,:END_ID\nBob,Eve\n", `no node has the id "Eve"`},
		{":ACTION,name:ID(label:Person),age\nU,Ann,old\n", "", "age"}, // a constraint
	} {
		i := newTestImport(t).nodes("", test.nodes)
		if test.relationships != "" {
			i.relationships("KNOWS", test.relationships)
		}
		i.changesFail(test.want)
	}
	newTestImport(t).nodes("N", ":ACTION,:ID\nC,1\n").wantError(`":ACTION" is only for an incremental import`)
	newTestImport(t).nodes("N", "id:ID,:-LABEL\n1,x\n").wantError(`":-LABEL" is only for an incremental import`)
	if _, err := Incremental(filepath.Join(t.TempDir(), "nothing.gqlite"), newTestImport(t).nodes("N", ":ID\n").options); err == nil {
		t.Error("an import into nothing")
	}
	path := people(t)
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := Incremental(path, newTestImport(t).nodes("", "name:ID(label:Person)\nEve\n").options); err == nil || !strings.Contains(err.Error(), "another program uses") {
		t.Errorf("an import into an open database: %v", err)
	}
}

func TestIncrementalImportWithSchema(t *testing.T) {
	i := newTestImport(t).nodes("", ":ACTION,name:ID(label:Person),age\nU,Ann,old\nU,Bob,young\n")
	i.options.Schema = i.file("schema.cypher", "DROP CONSTRAINT age; CREATE CONSTRAINT FOR (p:Person) REQUIRE p.age IS NOT NULL; DROP INDEX nothing IF EXISTS")
	want := []string{`0 :Person age="old" name="Ann" town="Rome"`, `1 :Person age="young" name="Bob"`}
	i.changes(append(want, before[2:]...)...)
	i.options.DryRun = true
	i.changes(before...)
	i.options.Schema = i.file("schema.cypher", "DROP CONSTRAINT age; CREATE CONSTRAINT FOR (p:Person) REQUIRE p.town IS NOT NULL")
	i.changesFail("CREATE CONSTRAINT FOR (p:Person) REQUIRE p.town IS NOT NULL: ")
}

func TestIncrementalImportInStages(t *testing.T) {
	path := people(t)
	i := newTestImport(t).nodes("", ":ACTION,name:ID(label:Person)\nU,Bob\nC,Cid\n")
	i.options.Schema = i.file("schema.cypher", "DROP CONSTRAINT age")
	work := path + ".increment"
	stage := func(name, want string) Counts {
		t.Helper()
		options := i.options
		options.Stage = name
		counts, err := Incremental(path, options)
		if text := fmt.Sprint(err); want == "" && err != nil || !strings.Contains(text, want) {
			t.Errorf("%s: got %v, want %q", name, err, want)
		}
		return counts
	}
	change := func(query string) {
		t.Helper()
		d, err := db.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.Query(query); err != nil {
			t.Fatal(err)
		}
	}
	stage("some", `"some" is not a stage`)
	stage("build", "the stage prepare comes before build")
	stage("merge", "the stage prepare comes before merge")
	stage("prepare", "")
	stage("merge", "the stage build comes before merge")

	// The database can have readers during this stage.
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	stage("prepare", "another program uses")
	want := Counts{Nodes: 1, Properties: 1, Updated: 1}
	for range 2 { // the second time starts again
		if counts := stage("build", ""); counts != want {
			t.Errorf("got %+v, want %+v", counts, want)
		}
	}
	stage("merge", "another program uses")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, path); !slices.Equal(got, before) {
		t.Errorf("before the last stage there is\n%s", strings.Join(got, "\n"))
	}

	for _, query := range []string{"CREATE INDEX later FOR (p:Person) ON (p.town)", "CREATE (:Later)"} {
		change(query)
		stage("merge", "the database has changed since the stage prepare")
		stage("prepare", "")
		stage("build", "")
	}
	i.options.Nodes = nil // not needed any more
	if counts := stage("merge", ""); counts != want {
		t.Errorf("got %+v, want %+v", counts, want)
	}
	if got := contents(t, path); !slices.Equal(got, append(slices.Clone(before[:3]), "3 :Later", `4 :Person name="Cid"`, before[3], before[4], before[5])) {
		t.Errorf("at the end there is\n%s", strings.Join(got, "\n"))
	}
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Errorf("%s is still there: %v", work, err)
	}

	i.nodes("", "name:ID(label:Actor)\n")
	stage("prepare", "no constraint makes")
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Errorf("%s is there after an error: %v", work, err)
	}
	i.options.DryRun = true
	stage("build", "a dry run has no stages")
}
