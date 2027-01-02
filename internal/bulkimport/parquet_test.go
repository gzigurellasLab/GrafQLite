package bulkimport

import (
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
)

// parquetFile writes rows into a file.
func parquetFile[T any](i *testImport, name string, rows []T, options ...parquet.WriterOption) string {
	i.t.Helper()
	path := filepath.Join(i.dir, name)
	file, err := os.Create(path)
	if err != nil {
		i.t.Fatal(err)
	}
	defer file.Close()
	writer := parquet.NewGenericWriter[T](file, options...)
	if _, err := writer.Write(rows); err != nil {
		i.t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		i.t.Fatal(err)
	}
	return path
}

func newParquetImport(t *testing.T) *testImport {
	i := newTestImport(t)
	i.options.Parquet = true
	return i
}

func (i *testImport) nodeFiles(labels string, files ...string) *testImport {
	i.options.Nodes = append(i.options.Nodes, Source{Names: splitNames(labels), Files: files})
	return i
}

type film struct {
	ID    string  `parquet:"id:ID"`
	Title string  `parquet:"title"`
	Year  *int32  `parquet:"year,optional"`
	Score float32 `parquet:"score"`
	Label string  `parquet:":LABEL"`
}

func TestImportParquet(t *testing.T) {
	i, year := newParquetImport(t), int32(1999)
	i.nodeFiles("Film", parquetFile(i, "films.parquet", []film{{"f1", "The Matrix", &year, 8.7, "Seen;Good"}, {"f2", "", nil, 0, ""}}))
	type role struct {
		Start string   `parquet:":START_ID"`
		End   string   `parquet:":END_ID"`
		Type  string   `parquet:":TYPE"`
		Names []string `parquet:"names,list"`
	}
	i.options.Relationships = []Source{{Files: []string{parquetFile(i, "roles.parquet", []role{{"f1", "f2", "NEXT", []string{"a;b", "c"}}, {"f2", "f1", "BACK", nil}})}}}
	i.want(`0 :Film:Good:Seen id="f1" score=8.7 title="The Matrix" year=1999`, `1 :Film id="f2" score=0.0`,
		`0-NEXT-1 names=["a;b" "c"]`, `1-BACK-0 names=[]`)
}

// The expected values are those of Neo4j 2026.11, and for lists of numbers and
// times with a zone those of its manual. The numbers without a sign are too large
// for Neo4j, which makes them negative.
func TestTypesOfParquet(t *testing.T) {
	type address struct {
		City *string `parquet:"city,optional"`
		Zip  int64   `parquet:"zip"`
	}
	type everything struct {
		ID        int64             `parquet:"id:ID"`
		Binary    []byte            `parquet:"binary"`
		Boolean   bool              `parquet:"boolean"`
		Date      int32             `parquet:"date,date"`
		Decimal   int64             `parquet:"decimal,decimal(2:10)"`
		Double    float64           `parquet:"double"`
		Empty     []int64           `parquet:"empty,list"`
		Fixed     [2]byte           `parquet:"fixed"`
		Instant   time.Time         `parquet:"instant,timestamp(microsecond)"`
		Integers  []int64           `parquet:"integers,list"`
		Local     int64             `parquet:"local,timestamp(millisecond:local)"`
		LocalTime int32             `parquet:"localtime,time(millisecond:local)"`
		Map       map[string]string `parquet:"map"`
		Repeated  []string          `parquet:"repeated"`
		Small     int8              `parquet:"small"`
		Struct    *address          `parquet:"struct,optional"`
		Time      int64             `parquet:"time,time(nanosecond)"`
		Unsigned  uint32            `parquet:"unsigned"`
		UUID      [16]byte          `parquet:"uuid,uuid"`
	}
	i := newParquetImport(t)
	i.nodeFiles("", parquetFile(i, "all.parquet", []everything{{
		ID: 7, Binary: []byte{0x61, 0xff}, Boolean: true, Date: -719162, Decimal: -5, Double: 1.5, Empty: []int64{}, Fixed: [2]byte{1, 2},
		Instant: time.Date(1960, 1, 2, 3, 4, 5, 6000, time.UTC), Integers: []int64{1, 2}, Local: 86400001, LocalTime: 3723004, Map: map[string]string{"k": "v"},
		Repeated: []string{"x", "y"}, Small: -2, Struct: &address{Zip: 1}, Time: 1, Unsigned: 1<<32 - 1, UUID: [16]byte{15: 7},
	}}))
	i.want(`0 : binary="0x61FF" boolean=true date=0001-01-01 decimal="-0.05" double=1.5 empty=[] fixed="0x0102" id=7 instant=1960-01-02T03:04:05.000006Z` +
		` integers=[1 2] local=1970-01-02T00:00:00.001 localtime=01:02:03.004 map.k="v" repeated=["x" "y"] small=-2 struct.zip=1 time=00:00:00.000000001Z` +
		` unsigned=4294967295 uuid="00000000-0000-0000-0000-000000000007"`)
}

func TestHeadersOfParquet(t *testing.T) {
	year := int32(1999)
	films := []film{{"f1", "The Matrix", &year, 8.5, "Seen"}}
	for header, want := range map[string]string{
		"number:ID,name,when,stars,:LABEL\n":                      `0 :Film:Seen name="The Matrix" number="f1" stars=8.5 when=1999`, // by their places
		"number:ID,name\n":                                        `0 :Film name="The Matrix" number="f1"`,
		"number:ID,,when:string\n":                                `0 :Film number="f1" when="1999"`,
		"id:ID,title,year,score,:LABEL,more\n":                    `0 :Film:Seen id="f1" score=8.5 title="The Matrix" year=1999`,
		"when:float,name,number:ID(Films)\nyear,title,id:ID\n":    `0 :Film name="The Matrix" number="f1" when=1999.0`, // by their names
		"id:ID,days:date,stars:int\nid:ID,year,score\n":           `0 :Film days=1975-06-23 id="f1" stars=8`,
		"number:ID,stars:string[],when:int[]\nid:ID,score,year\n": `0 :Film number="f1" stars=["8.5"] when=[1999]`,
	} {
		i := newParquetImport(t)
		i.nodeFiles("Film", i.file("header.csv", header), parquetFile(i, "films.parquet", films)).want(want)
	}
	for header, problem := range map[string]string{
		"id:ID,name\nid:ID,nothing\n":  `films.parquet: there is no column "nothing"`,
		"id:ID,name\nid:ID\n":          "header.csv: the first line has 2 names, and the second 1",
		"id:ID,x:int\nid:ID,title\n":   `films.parquet, row 1: x:int: "The Matrix" is not an INTEGER`,
		"id:ID,x\nid:ID,title\na,b\n":  "header.csv: a header for Parquet files has one line or two",
		"id:ID,x:date\nid:ID,title\n":  "films.parquet, row 1: x:date: ",
		"id:ID,x:words\nid:ID,title\n": "words is not a type",
	} {
		i := newParquetImport(t)
		i.nodeFiles("Film", i.file("header.csv", header), parquetFile(i, "films.parquet", films)).wantError(problem)
	}
}

func TestListsOfParquetWithTypes(t *testing.T) {
	i := newParquetImport(t)
	type row struct {
		ID      string    `parquet:"id"`
		Texts   []int64   `parquet:"texts,list"`
		Numbers []string  `parquet:"numbers,list"`
		Vector  []float64 `parquet:"vector,list"`
		Labels  []string  `parquet:"labels,list"`
		One     string    `parquet:"one"`
	}
	i.nodeFiles("", i.file("header.csv", `id:ID,texts:string[],numbers:int[],"vector:vector{coordinateType:float,dimensions:2}",:LABEL,one:int[]`+"\n"),
		parquetFile(i, "lists.parquet", []row{{"1", []int64{1, 2}, []string{"3", "4"}, []float64{0.5, 2}, []string{"A", "B;C"}, "5;6"}}))
	i.want(`0 :A:B;C id="1" numbers=[3 4] one=[5 6] texts=["1" "2"] vector=FLOAT32[0.5 2]`)
}

func TestSeveralParquetFiles(t *testing.T) {
	type other struct {
		Name string `parquet:"name"`
		ID   string `parquet:"id:ID"`
	}
	type first struct {
		ID   string `parquet:"id:ID"`
		Name string `parquet:"name"`
	}
	i := newParquetImport(t)
	i.nodeFiles("", parquetFile(i, "1.parquet", []first{{"1", "one"}}, parquet.Compression(&parquet.Gzip)),
		parquetFile(i, "2.parquet", []other{{"two", "2"}}, parquet.Compression(&parquet.Zstd)))
	i.want(`0 : id="1" name="one"`, `1 : id="2" name="two"`)
}

func TestManyRowsOfParquet(t *testing.T) {
	type row struct {
		ID   int64   `parquet:"id:ID"`
		List []int64 `parquet:"list,list"`
	}
	rows := make([]row, 2000)
	for n := range rows {
		rows[n] = row{int64(n), make([]int64, n%4)}
	}
	i := newParquetImport(t)
	i.nodeFiles("", parquetFile(i, "many.parquet", rows, parquet.MaxRowsPerRowGroup(700)))
	got := i.run()
	if len(got) != 2000 || got[1999] != `1999 : id=1999 list=[0 0 0]` {
		t.Errorf("%d nodes, the last one %s", len(got), got[len(got)-1])
	}
}

func TestBadParquetFiles(t *testing.T) {
	i := newParquetImport(t)
	i.nodeFiles("", i.file("nothing.parquet", "PAR1 and no more")).wantError("nothing.parquet: ")
	i = newParquetImport(t)
	i.nodeFiles("", i.file("header.csv", "id:ID\n"), i.file("data.csv", "1\n")).wantError("data.csv is not a Parquet file")
	i = newParquetImport(t)
	type row struct {
		ID    string     `parquet:"id:ID"`
		Inner [][]string `parquet:"inner,list"`
	}
	i.nodeFiles("", parquetFile(i, "nested.parquet", []row{{"1", [][]string{{"a"}}}})).wantError("nested.parquet, row 1: ")
}

func TestFloat16OfParquet(t *testing.T) {
	for bits, want := range map[uint16]float64{0x3e00: 1.5, 0xc000: -2, 0: 0, 1: 1.0 / (1 << 24), 0x7bff: 65504, 0xfc00: math.Inf(-1)} {
		if got := float16([]byte{byte(bits), byte(bits >> 8)}); got != want {
			t.Errorf("%x: got %v, want %v", bits, got, want)
		}
	}
	if got := float16([]byte{1, 0x7c}); !math.IsNaN(got) {
		t.Errorf("got %v, want NaN", got)
	}
}

// Relationships find nodes with a number as their id, in full imports by its text
// and in incremental ones by the property.
func TestNumbersAsIdsInParquet(t *testing.T) {
	type person struct {
		ID   int64  `parquet:"id:ID{label:Person}"`
		Name string `parquet:"name"`
	}
	type friends struct {
		Start int64 `parquet:":START_ID"`
		End   int64 `parquet:":END_ID"`
	}
	i := newParquetImport(t)
	i.nodeFiles("Person", parquetFile(i, "people.parquet", []person{{1, "Ada"}, {2, "Bob"}}))
	i.options.Relationships = []Source{{Names: []string{"KNOWS"}, Files: []string{parquetFile(i, "friends.parquet", []friends{{1, 2}})}}}
	i.options.Schema = i.file("schema.cypher", "CREATE CONSTRAINT FOR (p:Person) REQUIRE p.id IS UNIQUE")
	path := filepath.Join(t.TempDir(), "people.gqlite")
	if _, err := Full(path, i.options); err != nil {
		t.Fatal(err)
	}
	i.options.Nodes, i.options.Schema = nil, ""
	i.nodeFiles("Person", parquetFile(i, "more.parquet", []person{{3, "Cai"}}))
	i.options.Relationships[0].Files = []string{parquetFile(i, "others.parquet", []friends{{3, 1}})}
	if _, err := Incremental(path, i.options); err != nil {
		t.Fatal(err)
	}
	want := []string{`0 :Person id=1 name="Ada"`, `1 :Person id=2 name="Bob"`, `2 :Person id=3 name="Cai"`, "0-KNOWS-1", "2-KNOWS-0"}
	if got := contents(t, path); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestParquetInCloudStorage(t *testing.T) {
	i := newParquetImport(t)
	path := parquetFile(i, "films.parquet", []film{{"f1", "The Matrix", nil, 8.5, ""}})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, path) }))
	defer storage.Close()
	t.Setenv("AWS_ENDPOINT_URL_S3", storage.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	i.options.PatternStyle = "none"
	i.nodeFiles("Film", "s3://bucket/films.parquet").want(`0 :Film id="f1" score=8.5 title="The Matrix"`)
}
