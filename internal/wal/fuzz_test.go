package wal

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzRecoveryNeverPanics(f *testing.F) {
	for _, seed := range [][]byte{nil, []byte("WALG"), []byte("WALG\x00\x00\x00\x00"), []byte("corrupt tail")} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "wal-00000001.seg"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _ = Recover(dir)
		_, _ = RecoverStrict(dir)
	})
}
