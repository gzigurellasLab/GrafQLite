package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzSingleFileOpenNeverPanics(f *testing.F) {
	f.Add(singleFileHeader())
	f.Add(append(singleFileHeader(), []byte{singleMutationKind, 0, 0, 0, 0, 0, 0, 0, 1}...))
	f.Fuzz(func(t *testing.T, data []byte) {
		// Keep fuzz cases bounded so malformed length fields cannot turn the
		// smoke gate into an allocation benchmark.
		if len(data) > 2<<20 {
			return
		}
		path := filepath.Join(t.TempDir(), "fuzz.gqlite")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := OpenSingleFile(path, 2<<20)
		if err == nil {
			_ = store.Close()
		}
	})
}
