package db

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestByteArraysAreStored(t *testing.T) {
	want := graph.ByteArray{0, 127, 128, 255}
	stored := func(path string) {
		t.Helper()
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		result, err := d.Query("MATCH (n:B) RETURN n.b, n.none")
		if err != nil || len(result.RawRows) != 1 || !reflect.DeepEqual(result.RawRows[0], []any{want, graph.ByteArray{}}) {
			t.Fatalf("%s: %#v %v", path, result, err)
		}
		if text, err := json.Marshal(result.Rows); err != nil || string(text) != "[[[0,127,-128,-1],[]]]" {
			t.Errorf("JSON: %s %v", text, err)
		}
	}
	for _, name := range []string{"file.gqlite", "directory"} {
		root := t.TempDir()
		path := filepath.Join(root, name)
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		params := cypher.Params{"v": want, "none": graph.ByteArray{}}
		for _, query := range []string{
			"CREATE CONSTRAINT FOR (n:B) REQUIRE n.b IS UNIQUE",
			"CREATE CONSTRAINT FOR (n:B) REQUIRE n.b IS :: LIST<INTEGER NOT NULL>",
			"CREATE (:B {b: $v, none: $none})",
		} {
			if _, err := d.QueryParams(query, params); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		for _, query := range []string{"CREATE (:B {b: $v})", "CREATE (:B {b: [0, 127, -128, -1]})"} {
			if _, err := d.QueryParams(query, params); err == nil || !strings.Contains(err.Error(), "`b` = [0, 127, -128, -1]") {
				t.Errorf("%s: %v", query, err)
			}
		}
		if _, err := d.QueryParams("CREATE (:C {l: [$v]})", params); err == nil {
			t.Error("a list of byte arrays is stored")
		}
		archive, copied := filepath.Join(root, "a.gqlb"), filepath.Join(root, "converted.gqlite")
		if err := d.BackupArchive(archive); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		stored(path)
		if err := RestoreArchive(archive, filepath.Join(root, "restored-"+name)); err != nil {
			t.Fatal(err)
		}
		stored(filepath.Join(root, "restored-"+name))
		if err := Convert(path, copied); err != nil {
			t.Fatal(err)
		}
		stored(copied)
	}
}

// Procedures store embeddings with FLOAT32 coordinates.
func TestStoredEmbeddingsAreLists(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (n:E) WITH n CALL db.create.setNodeVectorProperty(n, 'v', [1.5, 2.0]) RETURN n")
	got := rowsOf(t, d, `MATCH (n:E) RETURN n.v[0], n.v = [1.5, 2.0], [x IN n.v | x + 1], n.v + [1.0], 2.0 IN n.v, head(n.v), n.v[0..1],
		reduce(a = 0.0, x IN n.v | a + x), toStringList(n.v), n.v < [2.0], vector.similarity.cosine(n.v, [1.5, 2.0])`)
	want := []any{1.5, true, []any{2.5, 3.0}, []any{1.5, 2.0, 1.0}, true, 1.5, []any{1.5}, 3.5, []any{"1.5", "2.0"}, true, 1.0}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("%#v", got)
	}
	if got := rowsOf(t, d, "MATCH (n:E) UNWIND n.v AS x RETURN x"); !reflect.DeepEqual(got, [][]any{{1.5}, {2.0}}) {
		t.Errorf("UNWIND: %v", got)
	}
	if got := rowsOf(t, d, "MATCH (n:E {v: [1.5, 2.0]}) RETURN count(n)"); got[0][0] != int64(1) {
		t.Errorf("MATCH: %v", got)
	}
}
