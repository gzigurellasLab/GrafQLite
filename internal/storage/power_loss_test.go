package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A file system can store the new size of a file before the data. After a loss
// of power, pages of the last write then read as zeros.
func TestOpenAfterPowerLossDuringWrite(t *testing.T) {
	const page = 4096
	lose := map[string]func(data []byte, from int){
		"every page": func(data []byte, from int) { clear(data[from:]) },
		"the first page": func(data []byte, from int) {
			clear(data[from : (from/page+1)*page])
		},
		"the last page": func(data []byte, from int) {
			clear(data[(len(data)-1)/page*page:])
		},
		"a page in the middle": func(data []byte, from int) {
			clear(data[(from/page+1)*page : (from/page+2)*page])
		},
	}
	node := func(id uint64) []Mutation {
		return []Mutation{{Op: opCreateNode, ID: id, Props: graph.Properties{"text": strings.Repeat("x", 3*page)}}}
	}
	type store interface {
		Commit([]Mutation) error
		Graph() *graph.Graph
		Close() error
	}
	for _, format := range []struct {
		name string
		open func(path string) (store, error)
		file func(path string) string
	}{
		{"single file", func(path string) (store, error) { return OpenSingleFile(path, 1<<20) }, func(path string) string { return path }},
		{"directory", func(path string) (store, error) { return OpenDurable(path, 0) },
			func(path string) string { return filepath.Join(path, "wal", "wal-00000001.seg") }},
	} {
		for what, loss := range lose {
			t.Run(format.name+"/"+what, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "db")
				s, err := format.open(path)
				if err != nil {
					t.Fatal(err)
				}
				size := func() int {
					info, err := os.Stat(format.file(path))
					if err != nil {
						t.Fatal(err)
					}
					return int(info.Size())
				}
				if err := s.Commit(node(1)); err != nil {
					t.Fatal(err)
				}
				confirmed := size()
				if err := s.Commit(node(2)); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(format.file(path))
				if err != nil {
					t.Fatal(err)
				}
				loss(data, confirmed)
				if err := os.WriteFile(format.file(path), data, 0o600); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if s, err = format.open(path); err != nil {
						t.Fatal(err)
					}
					if n := len(s.Graph().Nodes()); n != 1 {
						t.Errorf("%d nodes, want the confirmed one", n)
					}
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if got := size(); got != confirmed {
					t.Errorf("the file has %d bytes, want %d", got, confirmed)
				}
			})
		}
	}
}
