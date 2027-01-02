package storage

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// setNumber changes the only node of a store.
func setNumber(value int) []Mutation {
	return []Mutation{{Op: opSetProp, ID: 1, Key: "number", Value: int64(value)}}
}

func openSmallFile(t *testing.T, path string) *SingleFileStore {
	t.Helper()
	store, err := OpenSingleFile(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	store.minimumLog = 2000
	t.Cleanup(func() { store.Close() }) //nolint:errcheck
	return store
}

func TestFileDoesNotGrowForever(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	store := openSmallFile(t, path)
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{}}}); err != nil {
		t.Fatal(err)
	}
	largest := int64(0)
	for i := range 2000 {
		if err := store.Commit(setNumber(i)); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		largest = max(largest, info.Size())
	}
	if largest > 20_000 { // all changes have more than 100,000 bytes
		t.Errorf("the file had %d bytes", largest)
	}
	if store.Checkpoints().Number == 0 {
		t.Error("no checkpoint is counted")
	}
	if err := store.CheckIntegrity(); err != nil {
		t.Error(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openSmallFile(t, path)
	if got := reopened.g.Node(1).Props["number"]; got != int64(1999) || reopened.lsn != 2001 {
		t.Errorf("number %v at transaction %d", got, reopened.lsn)
	}
}

func TestWritesDuringCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	store := openSmallFile(t, path)
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{}}}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	store.testBeforeCheckpointWrite = func([]byte) error {
		once.Do(func() {
			for i := range 5 { // would wait forever if the checkpoint held the lock
				if err := store.Commit(setNumber(i)); err != nil {
					t.Error(err)
				}
			}
			if err := store.PutMetadata("name", []byte("value")); err != nil {
				t.Error(err)
			}
		})
		return nil
	}
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(setNumber(7)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openSmallFile(t, path)
	if got := reopened.g.Node(1).Props["number"]; got != int64(7) || reopened.lsn != 7 {
		t.Errorf("number %v at transaction %d", got, reopened.lsn)
	}
	if value, _ := reopened.Metadata("name"); string(value) != "value" {
		t.Errorf("metadata %q", value)
	}
}

func TestFailedAutomaticCheckpoint(t *testing.T) {
	directory := t.TempDir()
	store := openSmallFile(t, filepath.Join(directory, "a.gqlite"))
	var mu sync.Mutex
	attempts := 0
	store.testBeforeCheckpointSync = func([]byte) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		return errors.New("the disk is full")
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{}}}); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if err := store.Commit(setNumber(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if attempts == 0 || attempts > 10 { // not after each change
		t.Errorf("%d attempts", attempts)
	}
	if entries, _ := os.ReadDir(directory); len(entries) != 1 {
		t.Errorf("files are left: %v", entries)
	}
	if got := openSmallFile(t, store.Path()).g.Node(1).Props["number"]; got != int64(199) {
		t.Errorf("number %v", got)
	}
}
