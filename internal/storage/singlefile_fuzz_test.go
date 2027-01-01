package storage

import (
	"os"
	"path/filepath"
	"testing"
)

const singleFileFuzzSmokeMaxInput = 64 << 10

func FuzzSingleFileOpenNeverPanics(f *testing.F) {
	f.Add(singleFileHeader(0))
	f.Add(append(singleFileHeader(0), []byte{singleMutationKind, 0, 0, 0, 0, 0, 0, 0, 1}...))
	f.Fuzz(func(t *testing.T, data []byte) {
		// Keep smoke cases small enough that one malformed input cannot exceed
		// Go's per-execution fuzz timeout while still exercising headers,
		// frames, checksums, and mutation decoding. Larger payload campaigns
		// belong in a longer-running fuzz job.
		if len(data) > singleFileFuzzSmokeMaxInput {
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
