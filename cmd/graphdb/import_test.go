package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/bulkimport"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestImportFull(t *testing.T) {
	directory := t.TempDir()
	for name, text := range map[string]string{
		"people.csv": "id:ID;name\n1;'Ann;B'\n", "more.csv": "2;Bob\n", "knows.csv": ":START_ID;:END_ID\n1;2\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := func(arguments ...string) (string, error) {
		c := gqlCommand(arguments...)
		c.Dir = directory
		output, err := c.CombinedOutput()
		return string(output), err
	}
	arguments := []string{"import", "full", "--nodes=Person:Friend=people.csv,more.csv", "a.gqlite", "--relationships", "KNOWS=knows.csv", "--delimiter=;", "--array-delimiter=|", "--quote='"}
	output, err := command(arguments...)
	if want := "import OK: a.gqlite (2 nodes, 1 relationships, 4 properties)\n"; err != nil || output != want {
		t.Fatalf("got %q, %v, want %q", output, err, want)
	}
	output, err = command("query", "a.gqlite", "MATCH (a:Person)-[:KNOWS]->(b:Friend) RETURN a.name + b.name AS names")
	if err != nil || !strings.Contains(output, "Ann;BBob") {
		t.Errorf("the database has %q, %v", output, err)
	}
	output, err = command("import", "full", "c.gqlite", "--nodes=people.csv", "--nodes=people.csv", "--delimiter=;", "--array-delimiter=|", "--quote='", "--skip-duplicate-nodes")
	if want := "import OK: c.gqlite (1 nodes, 0 relationships, 2 properties)\n1 bad entries are not in the database, see import.report\n"; err != nil || output != want {
		t.Errorf("got %q, %v, want %q", output, err, want)
	}
	output, err = command(append([]string{"import", "full", "--dry-run"}, arguments[2:]...)...)
	if want := "dry run OK, nothing is written (2 nodes, 1 relationships, 4 properties)\n"; err != nil || output != want {
		t.Errorf("got %q, %v, want %q", output, err, want)
	}
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{arguments, "already exists"},
		{[]string{"import"}, "gql import needs full or incremental"},
		{[]string{"import", "some"}, `gql import does not know "some"`},
		{[]string{"import", "full", "--nodes=people.csv"}, "needs one file for the database"},
		{[]string{"import", "full", "b.gqlite", "--nodes=nothing.csv"}, "nothing.csv"},
		{[]string{"import", "full", "b.gqlite", "--unknown"}, "unknown"},
	} {
		if output, err := command(test.arguments...); err == nil || !strings.Contains(output, test.want) {
			t.Errorf("%q: got %q, %v, want %q", test.arguments, output, err, test.want)
		}
	}
}

func TestImportOptions(t *testing.T) {
	path, options, err := importOptions("full", []string{
		"--nodes=a.csv", "--nodes=A:B=/x/b=c.csv, c.csv", "--nodes=/x/a=b.csv", "--relationships=R=r.csv",
		"--delimiter=TAB", `--array-delimiter=\59`, "--vector-delimiter=U+007C", "--quote='", "--id-type=INTEGER", "--path-pattern-style=GLOB", "--schema=s.cypher", "--dry-run",
		"--trim-strings", "--ignore-empty-strings=true", "--ignore-extra-columns", "--legacy-style-quoting", "--multiline-fields=true",
		"--auto-skip-subsequent-headers", "--overwrite-destination",
		"--skip-duplicate-nodes", "--skip-bad-relationships=true", "--bad-tolerance=7", "--report-file=r.txt", "--skip-bad-entries-logging",
		"--normalize-types=false", "--strict", "--threads=4", "--read-buffer-size=4m", "--max-off-heap-memory=90%", "--high-parallel-io=on", "--format=block",
		"--input-type=csv", "--temp-path=/tmp", "--profile", "--input-encoding=utf-8", "--verbose", "x.gqlite"})
	want := bulkimport.Options{
		Nodes: []bulkimport.Source{
			{Files: []string{"a.csv"}}, {Names: []string{"A", "B"}, Files: []string{"/x/b=c.csv", "c.csv"}}, {Files: []string{"/x/a=b.csv"}}},
		Relationships: []bulkimport.Source{{Names: []string{"R"}, Files: []string{"r.csv"}}},
		Delimiter:     '\t', ArrayDelimiter: ';', VectorDelimiter: '|', Quote: '\'', IDType: "integer", PatternStyle: "glob", Schema: "s.cypher", DryRun: true, Stage: "all",
		TrimStrings: true, IgnoreEmptyStrings: true, IgnoreExtraColumns: true, LegacyQuoting: true, MultilineFields: true,
		SkipRepeatedHeaders: true, OverwriteDestination: true,
		SkipDuplicateNodes: true, SkipBadRelationships: true, BadTolerance: 7, ReportFile: "r.txt", SkipReport: true,
	}
	if err != nil || path != "x.gqlite" || !reflect.DeepEqual(options, want) {
		t.Errorf("got %q, %+v, %v, want %+v", path, options, err, want)
	}
	if _, options, err := importOptions("full", []string{"x.gqlite", `--delimiter=\t`}); err != nil || options.Delimiter != '\t' || options.ArrayDelimiter != ';' || options.Quote != '"' {
		t.Errorf("got %+v, %v", options, err)
	}
	configuration := filepath.Join(t.TempDir(), "neo4j.conf")
	if err := os.WriteFile(configuration, []byte("db.temporal.timezone=+05:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cypher.SetAtStartup("db.temporal.timezone=Z") })
	_, options, err = importOptions("full", []string{"x.gqlite", "--multiline-fields=a.csv,b.csv", "--multiline-fields-format=v2", "--additional-config=" + configuration})
	if zone, _ := cypher.SettingAtStartup("db.temporal.timezone"); err != nil || options.MultilineFields || !reflect.DeepEqual(options.MultilineFiles, []string{"a.csv", "b.csv"}) || zone != "+05:00" {
		t.Errorf("got %+v, %v, time zone %s", options, err, zone)
	}
	for argument, want := range map[string]string{
		"--delimiter=ab": `"ab" is not a character`, "--delimiter=": `"" is not a character`, "--quote=U+ZZZZ": "is not a character",
		"--input-type=orc": "the type is csv or parquet", "--input-encoding=latin99": "is not a character set", "--nodes=A=": "has no files", "--multiline-fields-format=v3": "v1 or v2",
		"--additional-config=/no/such/file": "no such file", "y.gqlite": "needs one file",
	} {
		if _, _, err := importOptions("full", []string{"x.gqlite", argument}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", argument, err, want)
		}
	}
}

// Like in Neo4j, all files after an option belong to it.
func TestImportOfSeveralSources(t *testing.T) {
	nodes := []bulkimport.Source{{Names: []string{"A"}, Files: []string{"a.csv"}}, {Files: []string{"b.csv", "c.csv"}}, {Names: []string{"D"}, Files: []string{"d.csv"}}}
	relationships := []bulkimport.Source{{Names: []string{"R"}, Files: []string{"r.csv"}}, {Names: []string{"S"}, Files: []string{"s.csv"}}}
	for _, arguments := range []string{
		"x.gqlite --nodes A=a.csv b.csv,c.csv D=d.csv --relationships R=r.csv S=s.csv",
		"x.gqlite --nodes=A=a.csv b.csv,c.csv --strict --nodes D=d.csv --relationships=R=r.csv S=s.csv",
		"--nodes A=a.csv b.csv,c.csv D=d.csv --relationships R=r.csv S=s.csv x.gqlite",
		"--relationships R=r.csv S=s.csv --nodes A=a.csv b.csv,c.csv D=d.csv -- x.gqlite",
		"--nodes A=a.csv b.csv,c.csv D=d.csv x.gqlite --relationships=R=r.csv --relationships=S=s.csv",
	} {
		path, options, err := importOptions("full", strings.Fields(arguments))
		if err != nil || path != "x.gqlite" || !reflect.DeepEqual(options.Nodes, nodes) || !reflect.DeepEqual(options.Relationships, relationships) {
			t.Errorf("%s: got %q, %+v, %+v, %v", arguments, path, options.Nodes, options.Relationships, err)
		}
	}
	if _, _, err := importOptions("full", []string{"x.gqlite", "--nodes"}); err == nil || !strings.Contains(err.Error(), "needs an argument: -nodes") {
		t.Errorf("error %v", err)
	}
}

func TestImportIncremental(t *testing.T) {
	directory := t.TempDir()
	for name, text := range map[string]string{
		"people.csv": "id:ID{label:Person}\n1\n2\n3\n", "knows.csv": ":START_ID,:END_ID\n1,2\n1,2\n",
		"changes.csv":   ":ACTION,id:ID{label:Person},name\nU,1,Ann\nD,3,\nC,4,Dan\n",
		"years.csv":     ":ACTION,:START_ID,:END_ID,year:int\nU,1,2,5\n",
		"schema.cypher": "CREATE CONSTRAINT FOR (p:Person) REQUIRE p.id IS UNIQUE",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ arguments, want string }{
		{"import full a.gqlite --nodes=Person=people.csv --relationships=KNOWS=knows.csv --schema=schema.cypher", "import OK: a.gqlite (3 nodes, 2 relationships, 3 properties)\n"},
		{"import incremental a.gqlite --force --stage=all --nodes=changes.csv --relationships=KNOWS=years.csv", "gql: "},
		{"import incremental a.gqlite --nodes=changes.csv --relationships=KNOWS=years.csv --update-all-matching-relationships", "import OK: a.gqlite (1 nodes, 0 relationships, 2 properties)\n3 updated, 1 deleted\n"},
		{"import incremental a.gqlite --nodes=people.csv --stage=prepare", "prepare OK: a.gqlite, the next stage is build\n"},
		{"import incremental a.gqlite --nodes=people.csv --stage=build --skip-duplicate-nodes", "build OK: a.gqlite, the next stage is merge (1 nodes, 0 relationships, 1 properties)\n2 bad"},
		{"import incremental a.gqlite --stage=merge", "import OK: a.gqlite (1 nodes, 0 relationships, 1 properties)\n"},
		{"import incremental a.gqlite --nodes=changes.csv --overwrite-destination", "gql: flag provided but not defined: -overwrite-destination"},
		{"import full a.gqlite --nodes=changes.csv --force", "gql: flag provided but not defined: -force"},
	} {
		c := gqlCommand(strings.Fields(test.arguments)...)
		c.Dir = directory
		if output, _ := c.CombinedOutput(); !strings.HasPrefix(string(output), test.want) {
			t.Errorf("%s: got %q, want %q", test.arguments, output, test.want)
		}
	}
}
