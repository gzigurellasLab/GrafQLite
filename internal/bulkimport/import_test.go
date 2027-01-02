package bulkimport

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// testImport has the files of an import, which are named in its options by the
// part before the first line end of their texts.
type testImport struct {
	t       *testing.T
	dir     string
	options Options
}

func newTestImport(t *testing.T) *testImport {
	return &testImport{t: t, dir: t.TempDir(), options: DefaultOptions()}
}

func (i *testImport) file(name, text string) string {
	i.t.Helper()
	path := filepath.Join(i.dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		i.t.Fatal(err)
	}
	return path
}

func (i *testImport) nodes(labels, text string) *testImport {
	i.t.Helper()
	path := i.file("nodes"+string(rune('1'+len(i.options.Nodes)))+".csv", text)
	i.options.Nodes = append(i.options.Nodes, Source{Names: splitNames(labels), Files: []string{path}})
	return i
}

func (i *testImport) relationships(kind, text string) *testImport {
	i.t.Helper()
	path := i.file("relationships"+string(rune('1'+len(i.options.Relationships)))+".csv", text)
	i.options.Relationships = append(i.options.Relationships, Source{Names: splitNames(kind), Files: []string{path}})
	return i
}

func splitNames(text string) []string {
	return strings.FieldsFunc(text, func(c rune) bool { return c == ':' })
}

// run imports the files and returns what the database has.
func (i *testImport) run() []string {
	i.t.Helper()
	path := filepath.Join(i.t.TempDir(), "imported.gqlite")
	if _, err := Full(path, i.options); err != nil {
		i.t.Fatal(err)
	}
	return contents(i.t, path)
}

// wantError imports files that are wrong. Nothing may be left of them.
func (i *testImport) wantError(part string) {
	i.t.Helper()
	dir := i.t.TempDir()
	_, err := Full(filepath.Join(dir, "imported.gqlite"), i.options)
	if err == nil || !strings.Contains(err.Error(), part) {
		i.t.Errorf("error %v, want %q", err, part)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		i.t.Errorf("files are left: %v", left)
	}
}

// contents returns each node with its number, labels, and properties, and each
// relationship.
func contents(t *testing.T, path string) []string {
	t.Helper()
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var out []string
	for _, query := range []string{"MATCH (n) RETURN n ORDER BY id(n)", "MATCH ()-[r]->() RETURN r ORDER BY id(r)"} {
		result, err := d.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range result.RawRows {
			switch value := row[0].(type) {

			case *graph.Node:
				labels := slices.Sorted(slices.Values(value.Labels))
				out = append(out, fmt.Sprintf("%d :%s%s", value.ID, strings.Join(labels, ":"), propertiesText(value.Props)))
			case *graph.Relationship:
				out = append(out, fmt.Sprintf("%d-%s-%d%s", value.Start, value.Type, value.End, propertiesText(value.Props)))
			}
		}
	}
	return out
}

func propertiesText(properties graph.Properties) string {
	var text string
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		text += " " + name + "=" + valueText(properties[name])
	}
	return text
}

func valueText(value any) string {
	switch value := value.(type) {
	case string:
		return strconv.Quote(value)
	case float64:
		return cypher.FormatFloat(value)
	case []any:
		parts := make([]string, len(value))
		for i, element := range value {
			parts[i] = valueText(element)
		}
		return "[" + strings.Join(parts, " ") + "]"
	case graph.Float32List, graph.ByteArray:
		return fmt.Sprintf("%T%v", value, graph.Expand(value))
	case graph.Vector:
		return fmt.Sprint(value.CoordinateType(), value.Coordinates())
	}
	return fmt.Sprint(value)
}

func (i *testImport) want(want ...string) {
	i.t.Helper()
	if got := i.run(); !slices.Equal(got, want) {
		i.t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What the files become is what Neo4j 2026.11 makes of them.
func TestNodesAndRelationships(t *testing.T) {
	films := newTestImport(t).
		nodes("", "movieId:ID,title,year:int,:LABEL\ntt0133093,\"The Matrix\",1999,Movie\ntt0234215,\"The Matrix Reloaded\",2003,Movie;Sequel\n").
		nodes("Person", "personId:ID,name,:LABEL\nkeanu,Keanu Reeves,Actor\nnobody,,\n").
		relationships("", ":START_ID,role,:END_ID,:TYPE\nkeanu,Neo,tt0133093,ACTED_IN\nkeanu,,tt0234215,ACTED_IN\n").
		relationships("KNOWS", ":START_ID,:END_ID,:TYPE,since:date\nkeanu,nobody,,2020-01-01\nkeanu,keanu,IS,\n")
	films.want(`0 :Movie movieId="tt0133093" title="The Matrix" year=1999`,
		`1 :Movie:Sequel movieId="tt0234215" title="The Matrix Reloaded" year=2003`,
		`2 :Actor:Person name="Keanu Reeves" personId="keanu"`,
		`3 :Person personId="nobody"`,
		`2-ACTED_IN-0 role="Neo"`, `2-ACTED_IN-1`, `2-KNOWS-3 since=2020-01-01`, `2-IS-2`)
	counts, err := Full(filepath.Join(t.TempDir(), "again.gqlite"), films.options)
	if want := (Counts{Nodes: 4, Relationships: 4, Properties: 11}); err != nil || counts != want {
		t.Errorf("counts %+v, %v, want %+v", counts, err, want)
	}
}

func TestValues(t *testing.T) {
	for _, test := range []struct{ header, field, want string }{
		{"v:int", " 5 ", "5"},
		{"v:LONG", "-6", "-6"},
		{"v:byte", "300", "300"},
		{"v:short", "99999", "99999"},
		{"v:int", "", ""},
		{"v:float", "1", "1.0"},
		{"v:double", " 1e3 ", "1000.0"},
		{"v:double", "1d", "1.0"},
		{"v:boolean", "TRUE", "true"},
		{"v:boolean", "yes", "false"},
		{"v:char", "x", `"x"`},
		{"v", " a ", `" a "`},
		{"v:string", `""`, `""`},
		{"v:string", "", ""},
		{"v:string", `"a ""q"" b"`, `"a \"q\" b"`},
		{"v:string", `a"b`, `"a\"b"`},
		{"v:date", "20200102", "2020-01-02"},
		{"v:localtime", "1030", "10:30:00"},
		{"v:time", "10:30", "10:30:00Z"},
		{"v:time", "1030+01", "10:30:00+01:00"},
		{"v:localdatetime", "2020-01-02T10:30", "2020-01-02T10:30:00"},
		{"v:datetime", "2020-01-02T10:30", "2020-01-02T10:30:00Z"},
		{"v:datetime", "2020-01-02T10:30[Europe/Berlin]", "2020-01-02T10:30:00+01:00[Europe/Berlin]"},
		{"v:datetime{timezone:Europe/Stockholm}", "2018-05-10T10:30", "2018-05-10T10:30:00+02:00[Europe/Stockholm]"},
		{"v:datetime{timezone:Europe/Stockholm}", "2018-05-10T10:30Z", "2018-05-10T10:30:00Z"},
		{"v:datetime{timezone:+02:00}", "2020-01-01T10:00", "2020-01-01T10:00:00+02:00"},
		{"v:time{timezone:+02:00}", "10:00", "10:00:00+02:00"},
		{"v:duration", "P1Y2M3DT4H", "P1Y2M3DT4H"},
		{"v:point", `"{x:1,y:2}"`, "point({x: 1.0, y: 2.0, crs: 'cartesian'})"},
		{"v:point", `"{latitude:1.5, longitude:2, height:3}"`, "point({x: 2.0, y: 1.5, z: 3.0, crs: 'wgs-84-3d'})"},
		{"v:point{crs:WGS-84}", `"{y:51.5, x:-0.1}"`, "point({x: -0.1, y: 51.5, crs: 'wgs-84'})"},
		{"v:point{crs:WGS-84}", `"{latitude:1, longitude:2, height:3, crs:'WGS-84-3D'}"`, "point({x: 2.0, y: 1.0, z: 3.0, crs: 'wgs-84-3d'})"},
		{"v:int[]", " 1 ;2", "[1 2]"},
		{"v:string[]", "a;;b", `["a" "" "b"]`},
		{"v:string[]", `"a;""b;c"""`, `["a" "\"b" "c\""]`},
		{"v:boolean[]", "true;x", "[true false]"},
		{"v:double[]", "1.5;2", "[1.5 2.0]"},
		{"v:float[]", "0.5;2", "graph.Float32List[0.5 2]"},
		{"v:byte[]", "1;-2", "graph.ByteArray[1 -2]"},
		{"v:date[]", "2020-01-01;2020-01-02", "[2020-01-01 2020-01-02]"},
		{"v:point[]", `"{x:1,y:2};{x:3,y:4}"`, "[point({x: 1.0, y: 2.0, crs: 'cartesian'}) point({x: 3.0, y: 4.0, crs: 'cartesian'})]"},
		{"v:int[]", "", ""},
		{`"v:vector{coordinateType:int,dimensions:3}"`, "1;2;3", "INTEGER32[1 2 3]"},
		{`"v:vector{coordinateType:float,dimensions:2}"`, "0.5;2", "FLOAT32[0.5 2]"},
		{":IGNORE", "x", ""},
	} {
		want := "0 :N"
		if test.want != "" {
			want += " v=" + test.want
		}
		if got := newTestImport(t).nodes("N", ":ID,"+test.header+"\n1,"+test.field+"\n").run(); got[0] != want {
			t.Errorf("%s %s: got %s, want %s", test.header, test.field, got[0], want)
		}
	}
}

func TestIDs(t *testing.T) {
	newTestImport(t).
		nodes("A", "id:ID(a),name\n1,x\n").
		nodes("B", "id:ID(b){id-type:long}\n007\n").
		relationships("R", ":START_ID(a),:END_ID(b)\n1,007\n").
		want(`0 :A id="1" name="x"`, "1 :B id=7", "0-R-1")
	newTestImport(t).
		nodes("A", "a:ID,:ID,b:ID\naa,11,z\nbb,22,y\n").
		relationships("R", ":START_ID,:START_ID,:START_ID,:END_ID\naa,11,z,bb22y\n").
		want(`0 :A a="aa" b="z"`, `1 :A a="bb" b="y"`, "0-R-1")
	// A node without an id has no relationships.
	newTestImport(t).nodes("A", "id:ID,name\n,x\n").want(`0 :A name="x"`)
	newTestImport(t).nodes("A", "name\nx\n").want(`0 :A name="x"`)

	integers := newTestImport(t).nodes("A", "id:ID\n1\n 02 \n").relationships("R", ":START_ID,:END_ID\n01,2\n")
	integers.options.IDType = "integer"
	integers.want("0 :A id=1", "1 :A id=2", "0-R-1")
	actual := newTestImport(t).nodes("A", "id:ID\n7\n5\n").relationships("R", ":START_ID,:END_ID\n7,5\n")
	actual.options.IDType = "actual"
	actual.want("5 :A", "7 :A", "7-R-5")
}

func TestOptions(t *testing.T) {
	spaces := "id:ID, name ,x:INT,:label,y:string\n1, a ,1,Q, z \n2,\"\",2,Q,\"\"\n3,,3,,\n"
	newTestImport(t).nodes("Z:Y", spaces).want(
		`0 :Q:Y:Z  name =" a " id="1" x=1 y=" z "`, `1 :Q:Y:Z  name ="" id="2" x=2 y=""`, `2 :Y:Z id="3" x=3`)
	trimmed := newTestImport(t).nodes("Z:Y", spaces)
	trimmed.options.TrimStrings, trimmed.options.IgnoreEmptyStrings = true, true
	trimmed.want(`0 :Q:Y:Z id="1" name="a" x=1 y="z"`, `1 :Q:Y:Z id="2" x=2`, `2 :Y:Z id="3" x=3`)

	characters := newTestImport(t).nodes("", ":ID;v;:LABEL;\"w:vector{coordinateType:int,dimensions:2}\"\n1;'a;''b';L,M;1|2\n")
	characters.options.Delimiter, characters.options.Quote, characters.options.ArrayDelimiter, characters.options.VectorDelimiter = ';', '\'', ',', '|'
	characters.file("nodes1.csv", ":ID;v;:LABEL;w:vector{coordinateType:int,dimensions:2}\n1;'a;''b';L,M;1|2\n")
	characters.want(`0 :L:M v="a;'b" w=INTEGER32[1 2]`)

	legacy := newTestImport(t).nodes("N", "id:ID,name\n1,\"a\\\"b\"\n2,\"c\\\\\"\n")
	legacy.wantError("Characters after an ending quote")
	legacy.options.LegacyQuoting = true
	legacy.want(`0 :N id="1" name="a\"b"`, `1 :N id="2" name="c\\"`)

	lines := newTestImport(t).nodes("N", "id:ID,name\n1,\"a\nb\"\n2,c\n")
	lines.wantError("nodes1.csv")
	lines.options.MultilineFields = true
	lines.want(`0 :N id="1" name="a\nb"`, `1 :N id="2" name="c"`)

	lines.options.MultilineFields, lines.options.MultilineFiles = false, []string{filepath.Join(filepath.Dir(lines.options.Nodes[0].Files[0]), `nodes\d.csv`)}
	lines.want(`0 :N id="1" name="a\nb"`, `1 :N id="2" name="c"`)
	lines.options.MultilineFiles[0] = lines.file("other.csv", "")
	lines.wantError("more than one line")

	extra := newTestImport(t).nodes("N", "id:ID,v\n1\n\n2,b,c\n")
	extra.wantError("line 4: the line has 3 fields, but the header has 2")
	extra.options.IgnoreExtraColumns = true
	extra.want(`0 :N id="1"`, `1 :N id="2" v="b"`)

	several := newTestImport(t)
	several.options.Nodes = []Source{{Names: []string{"N"}, Files: []string{
		several.file("header.csv", "id:ID\n"), several.file("one.csv", "id:ID\n1\n"), several.file("two.csv", "2\n")}}}
	several.want(`0 :N id="id:ID"`, `1 :N id="1"`, `2 :N id="2"`)
	several.options.SkipRepeatedHeaders = true
	several.want(`0 :N id="1"`, `1 :N id="2"`)
}

func TestErrors(t *testing.T) {
	for _, test := range []struct{ text, want string }{
		{":ID,v:int\n1,2\n2,1.5\n", `nodes1.csv, line 3: v:int: "1.5" is not an INTEGER`},
		{":ID,v:int\n1,+5\n", `"+5" is not an INTEGER`},
		{":ID,v:int\n1,99999999999999999999\n", "is not an INTEGER"},
		{":ID,v:double\n1,abc\n", `"abc" is not a FLOAT`},
		{":ID,v:int[]\n1,1;;2\n", `"" is not an INTEGER`},
		{":ID,v:byte[]\n1,128\n", "128 is not a byte"},
		{":ID,v:date\n1,2020-13-01\n", "line 2: v:date: "},
		{":ID,v:duration\n1,P1Y2\n", "line 2: v:duration: "},
		{":ID,v:point\n1,x:1\n", `"x:1" is not a map`},
		{":ID,v:point\n1,{x:1}\n", "line 2: v:point: "},
		{":ID,\"v:vector{coordinateType:int,dimensions:3}\"\n1,1;2\n", `"1;2" has 2 coordinates, not 3`},
		{":ID,v:vector\n1,1\n", "a vector needs a coordinateType"},
		{":ID,v:foo\n1,1\n", "nodes1.csv: \"v:foo\": foo is not a type"},
		{":ID,v:datetime{timezone:Nope}\n", "Nope is not a time zone"},
		{":ID,v,v:int\n1,1,2\n", "are for the property v"},
		{":ID,:string\n1,1\n", "has no name for a property"},
		{":ID,:TYPE\n1,1\n", `":TYPE" has no meaning for nodes`},
		{":ID,x:ID(g)\n1,1\n", `"x:ID(g)" has another group`},
		{"id:ID\n1\n1\n", `line 3: another node has the id "1"`},
		{"id:ID,:LABEL\n1,a;;b\n", "a label has no name"},
	} {
		newTestImport(t).nodes("N", test.text).wantError(test.want)
	}
	for _, test := range []struct{ kind, text, want string }{
		{"R", ":START_ID,:END_ID\n1,9\n", `relationships1.csv, line 2: no node has the id "9"`},
		{"R", ":START_ID,:END_ID\n,1\n", "the relationship has no :START_ID"},
		{"", ":START_ID,:END_ID\n1,1\n", "the relationship has no type"},
		{"R", ":START_ID(g),:END_ID\n1,1\n", `":START_ID(g)" has a group without nodes`},
		{"R", ":START_ID\n1\n", "relationships need a column :END_ID"},
		{"R", ":START_ID,:END_ID,:LABEL\n1,1,1\n", `":LABEL" has no meaning for relationships`},
		{"R:S", ":START_ID,:END_ID\n1,1\n", "a relationship has one type, not R:S"},
	} {
		newTestImport(t).nodes("N", ":ID\n1\n").relationships(test.kind, test.text).wantError(test.want)
	}
	newTestImport(t).nodes("N", ":ID(g)\n1\n").relationships("R", ":START_ID(g),:END_ID\n").wantError(`":END_ID" has no group, but all ids of nodes have one`)
	integers := newTestImport(t).nodes("N", ":ID\nxx\n")
	integers.options.IDType = "integer"
	integers.wantError(`"xx" is not an INTEGER`)
	same := newTestImport(t).nodes("N", ":ID\n")
	same.options.Delimiter = ';'
	same.wantError("the delimiter must be another character")
	vectors := newTestImport(t).nodes("N", ":ID;v:vector{coordinateType:int,dimensions:2}\n")
	vectors.options.Delimiter, vectors.options.ArrayDelimiter = ';', ','
	vectors.wantError("the delimiter of vectors must be another character")
	newTestImport(t).wantError("there are no files with nodes")
	path := filepath.Join(t.TempDir(), "films.db")
	if _, err := Full(path, newTestImport(t).nodes("N", ":ID\n1\n").options); err == nil || !strings.Contains(err.Error(), "must end with .gqlite") {
		t.Errorf("a database in a directory: %v", err)
	}
}

func TestOverwriteDestination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "films.gqlite")
	first, second := newTestImport(t).nodes("A", ":ID\n1\n"), newTestImport(t).nodes("B", ":ID\n1\n")
	if _, err := Full(path, first.options); err != nil {
		t.Fatal(err)
	}
	if _, err := Full(path, second.options); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second import: %v", err)
	}
	second.options.OverwriteDestination = true
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Full(path, second.options); err == nil || !strings.Contains(err.Error(), "another program uses") {
		t.Errorf("an import into an open database: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	wrong := newTestImport(t).nodes("A", ":ID,v:int\n1,x\n")
	wrong.options.OverwriteDestination = true
	if _, err := Full(path, wrong.options); err == nil {
		t.Error("no error")
	}
	if got := contents(t, path); !slices.Equal(got, []string{"0 :A"}) {
		t.Errorf("after a wrong import: %v", got)
	}
	if _, err := Full(path, second.options); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, path); !slices.Equal(got, []string{"0 :B"}) {
		t.Errorf("after the import: %v", got)
	}
}

func TestSkipBadEntries(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	bad := newTestImport(t).
		nodes("N", "id:ID,v\n1,a\n2,b\n1,c\n").
		relationships("R", ":START_ID,:END_ID,:TYPE\n1,2,\n1,9,\n8,9,\n,1,\n1,,S\n")
	bad.options.ReportFile = report
	bad.wantError(`another node has the id "1"`)
	bad.options.SkipDuplicateNodes = true
	bad.wantError(`no node has the id "9"`)
	bad.options.SkipBadRelationships = true
	bad.want(`0 :N id="1" v="a"`, `1 :N id="2" v="b"`, "0-R-1")
	counts, err := Full(filepath.Join(t.TempDir(), "again.gqlite"), bad.options)
	if want := (Counts{Nodes: 2, Relationships: 1, Properties: 4, Skipped: 5}); err != nil || counts != want {
		t.Errorf("counts %+v, %v, want %+v", counts, err, want)
	}
	text, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	nodes, relationships := bad.options.Nodes[0].Files[0], bad.options.Relationships[0].Files[0]
	want := strings.NewReplacer("NODES", nodes, "RELATIONSHIPS", relationships).Replace(
		`{"problem":"DuplicateNode","message":"NODES, line 4: another node has the id \"1\"","source":"NODES","line":4,"node":{"id":"1","group":null}}
{"problem":"BadRelationship","message":"RELATIONSHIPS, line 3: no node has the id \"9\"","source":"RELATIONSHIPS","line":3,"relationship":{"type":"R","source":{"id":"1","group":null},"target":{"id":"9","group":null},"invalid":"9"}}
{"problem":"BadRelationship","message":"RELATIONSHIPS, line 4: no node has the id \"8\"","source":"RELATIONSHIPS","line":4,"relationship":{"type":"R","source":{"id":"8","group":null},"target":{"id":"9","group":null},"invalid":"8"}}
{"problem":"BadRelationship","message":"RELATIONSHIPS, line 5: the relationship has no :START_ID","source":"RELATIONSHIPS","line":5,"relationship":{"type":"R","source":{"id":null,"group":null},"target":{"id":"1","group":null},"missing":true}}
{"problem":"BadRelationship","message":"RELATIONSHIPS, line 6: the relationship has no :END_ID","source":"RELATIONSHIPS","line":6,"relationship":{"type":"S","source":{"id":"1","group":null},"target":{"id":null,"group":null},"missing":true}}
`)
	if string(text) != want {
		t.Errorf("the report is\n%s\nwant\n%s", text, want)
	}

	bad.options.SkipReport = true
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	bad.run()
	if _, err := os.Stat(report); !os.IsNotExist(err) {
		t.Errorf("there is a report: %v", err)
	}
	bad.options.BadTolerance = 5
	bad.run()
	bad.options.BadTolerance = 4
	bad.wantError(`there are more than 4 bad entries, the last one is ` + relationships + `, line 6: the relationship has no :END_ID`)
	bad.options.BadTolerance = 0
	bad.wantError(`line 4: another node has the id "1"`)
	// Other mistakes still end the import.
	wrong := newTestImport(t).nodes("N", "id:ID,v:int\n1,a\n")
	wrong.options.SkipDuplicateNodes, wrong.options.SkipBadRelationships = true, true
	wrong.wantError(`"a" is not an INTEGER`)
}

func TestSchema(t *testing.T) {
	i := newTestImport(t).nodes("Person", "id:ID,name,age:int\n1,Ann,5\n2,Bob,\n")
	i.options.Schema = i.file("schema.cypher", `CREATE CONSTRAINT people FOR (p:Person) REQUIRE p.id IS UNIQUE;
CREATE INDEX names FOR (p:Person) ON (p.name);
CREATE CONSTRAINT FOR (p:Person) REQUIRE p.age IS :: INTEGER;`)
	path := filepath.Join(t.TempDir(), "people.gqlite")
	if _, err := Full(path, i.options); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for query, want := range map[string]string{
		"SHOW INDEXES YIELD name, type, state WHERE name IN ['names', 'people'] RETURN name, type, state ORDER BY name": "[[names RANGE ONLINE] [people RANGE ONLINE]]",
		"SHOW CONSTRAINTS YIELD type RETURN count(*)":                                                                   "[[2]]",
		"MATCH (p:Person {name: 'Bob'}) RETURN p.id":                                                                    "[[2]]",
	} {
		result, err := d.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
	if _, err := d.Query("CREATE (:Person {id: '1'})"); err == nil {
		t.Error("the constraint has no effect")
	}

	i.options.Schema = i.file("age.cypher", "CREATE CONSTRAINT FOR (p:Person) REQUIRE p.age IS NOT NULL")
	i.wantError("CREATE CONSTRAINT FOR (p:Person) REQUIRE p.age IS NOT NULL: ")
	i.options.Schema = i.file("wrong.cypher", "MATCH (n) DETACH DELETE n")
	i.wantError("wrong.cypher: MATCH (n) DETACH DELETE n: a schema can only")
	i.options.Schema = "nothing.cypher"
	i.wantError("nothing.cypher")
}

func TestDryRun(t *testing.T) {
	i := newTestImport(t).nodes("N", "id:ID,v:int\n1,2\n")
	i.options.DryRun = true
	path := filepath.Join(t.TempDir(), "n.gqlite")
	if counts, err := Full(path, i.options); err != nil || counts != (Counts{Nodes: 1, Properties: 2}) {
		t.Errorf("got %+v, %v", counts, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("there is a database: %v", err)
	}
	i.nodes("N", ":ID,v:int\n3,x\n").wantError(`"x" is not an INTEGER`)
	i.options.Schema = i.file("wrong.cypher", "MATCH (n) DETACH DELETE n")
	i.wantError("a schema can only")
}
