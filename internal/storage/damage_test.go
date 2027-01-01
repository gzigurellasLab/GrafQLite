package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Damage before confirmed records is an error: it must not look like the end of
// the log, because opening the database removes what is behind the end.
func TestDamageBeforeConfirmedRecordsIsAnError(t *testing.T) {
	for _, format := range []struct {
		name string
		open func(path string) (interface {
			Commit([]Mutation) error
			Close() error
		}, error)
		file func(path string) string
	}{
		{"single file", func(path string) (interface {
			Commit([]Mutation) error
			Close() error
		}, error) {
			return OpenSingleFile(path, 1<<20)
		}, func(path string) string { return path }},
		{"directory", func(path string) (interface {
			Commit([]Mutation) error
			Close() error
		}, error) {
			return OpenDurable(path, 0)
		}, func(path string) string { return filepath.Join(path, "wal", "wal-00000001.seg") }},
	} {
		t.Run(format.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			s, err := format.open(path)
			if err != nil {
				t.Fatal(err)
			}
			first := 0
			for id := range uint64(3) {
				if id == 1 {
					info, err := os.Stat(format.file(path))
					if err != nil {
						t.Fatal(err)
					}
					first = int(info.Size())
				}
				if err := s.Commit([]Mutation{{Op: opCreateNode, ID: id + 1, Props: graph.Properties{"k": "value"}}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			whole, err := os.ReadFile(format.file(path))
			if err != nil {
				t.Fatal(err)
			}
			last := (len(whole)-first)/2 + first
			for at := first; at < last; at++ { // the second of three records
				damaged := bytes.Clone(whole)
				damaged[at] ^= 0x41
				if err := os.WriteFile(format.file(path), damaged, 0o600); err != nil {
					t.Fatal(err)
				}
				if s, err := format.open(path); err == nil {
					s.Close()
					t.Errorf("byte %d: the damage was not found", at-first)
				}
				if left, _ := os.ReadFile(format.file(path)); !bytes.Equal(left, damaged) {
					t.Errorf("byte %d: opening changed the file", at-first)
				}
			}
		})
	}
}

// The snapshot of a checkpoint is written whole before it gets its name.
func TestDamagedSnapshotIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"k": strings.Repeat("x", 9000)}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damage := map[string]func(data []byte) []byte{
		"length":      func(data []byte) []byte { data[singleFileHeaderSize+12] ^= 1; return data },
		"lost page":   func(data []byte) []byte { clear(data[4096:8192]); data[len(data)-1] ^= 1; return data },
		"end is gone": func(data []byte) []byte { return data[:len(data)-10] },
	}
	for what, change := range damage {
		damaged := change(bytes.Clone(whole))
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := OpenSingleFile(path, 1<<20); err == nil {
			s.Close()
			t.Errorf("%s: the damage was not found", what)
		}
		if left, _ := os.ReadFile(path); !bytes.Equal(left, damaged) {
			t.Errorf("%s: opening changed the file", what)
		}
	}
}
