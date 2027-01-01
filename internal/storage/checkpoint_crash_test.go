package storage

import (
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The snapshot is new, and the log still has the changes that it contains.
func TestCrashBeforeTheLogIsEmpty(t *testing.T) {
	for _, test := range []struct {
		name    string
		changes [][]Mutation
	}{
		{"relationship of a deleted node", [][]Mutation{
			{{Op: opCreateRel, ID: 1, Type: "KNOWS", Start: 1, End: 2}},
			{{Op: opDeleteNode, ID: 1}},
		}},
		{"property of a deleted node", [][]Mutation{
			{{Op: opSetProp, ID: 1, Key: "a", Value: int64(1)}},
			{{Op: opDeleteNode, ID: 1}},
		}},
		{"property of a deleted relationship", [][]Mutation{
			{{Op: opCreateRel, ID: 1, Type: "KNOWS", Start: 1, End: 2}},
			{{Op: opSetProp, Entity: entityRel, ID: 1, Key: "a", Value: int64(1)}},
			{{Op: opDeleteRel, ID: 1}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			store, err := OpenDurable(filepath.Join(root, "live"), 0)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close() //nolint:errcheck
			commit := func(changes []Mutation) {
				t.Helper()
				if err := store.Commit(changes); err != nil {
					t.Fatal(err)
				}
			}
			commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{}}, {Op: opCreateNode, ID: 2, Props: graph.Properties{}}})
			if err := store.Checkpoint(); err != nil {
				t.Fatal(err)
			}
			for _, changes := range test.changes {
				commit(changes)
			}
			crashed := filepath.Join(root, "crashed")
			store.testAfterCheckpointRename = func() {
				if err := copyDirectory(store.dir, crashed); err != nil {
					t.Error(err)
				}
			}
			if err := store.Checkpoint(); err != nil {
				t.Fatal(err)
			}
			for range 2 { // also after the recovery
				reopened, err := OpenDurable(crashed, 0)
				if err != nil {
					t.Fatal(err)
				}
				if wrong := DiffGraphs(store.Graph(), reopened.Graph()); len(wrong) != 0 {
					t.Errorf("the data is different: %v", wrong)
				}
				if got, want := reopened.LSN(), store.LSN(); got != want {
					t.Errorf("last transaction %d, want %d", got, want)
				}
				if err := reopened.CheckIntegrity(); err != nil {
					t.Error(err)
				}
				if err := reopened.Commit([]Mutation{{Op: opSetProp, ID: 2, Key: "b", Value: int64(1)}}); err != nil {
					t.Error(err)
				}
				if err := reopened.Close(); err != nil {
					t.Fatal(err)
				}
				store.testAfterCheckpointRename = nil
				commit([]Mutation{{Op: opSetProp, ID: 2, Key: "b", Value: int64(1)}})
			}
		})
	}
}

func TestCheckpointKeepsTheLastTransaction(t *testing.T) {
	directory := t.TempDir()
	for want := uint64(1); want < 4; want++ {
		store, err := OpenDurable(directory, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Commit([]Mutation{{Op: opCreateNode, ID: want, Props: graph.Properties{}}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Checkpoint(); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckIntegrity(); err != nil {
			t.Error(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if store, err = OpenDurable(directory, 0); err != nil {
			t.Fatal(err)
		}
		if got := store.LSN(); got != want {
			t.Errorf("last transaction %d, want %d", got, want)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
