package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddingIsStoredOnce(t *testing.T) {
	size := func(property string) int64 {
		path := filepath.Join(t.TempDir(), "graph.gqlite")
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		mustQuery(t, d, "UNWIND range(1, 50) AS i CREATE (:Doc {"+property+": [x IN range(1, 500) | toFloat(x * i)]})")
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size() // differs by some bytes between two runs
	}
	if special, other := size("embedding"), size("longvalue"); special > other+other/100 {
		t.Errorf("the database has %d bytes with the property embedding, and %d with another name", special, other)
	}
}
