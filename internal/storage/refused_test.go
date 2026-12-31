package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// What a store refuses must not be there when it opens again.
func TestRefusedWritesDoNotComeBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	node := func(id uint64, size int) []Mutation {
		return []Mutation{{Op: opCreateNode, ID: id, Props: graph.Properties{"text": strings.Repeat("x", size)}}}
	}
	if err := s.PutMetadata("indexes", []byte("old")); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("injected")
	s.testBeforeCommitSync = func() error { return fail }
	if err := s.PutMetadata("indexes", []byte("refused")); !errors.Is(err, fail) {
		t.Fatalf("metadata: %v", err)
	}
	// The rollback fails too: the record stays in the file.
	s.testBeforeTruncate = func() error { return fail }
	if err := s.Commit(node(1, 5000)); !errors.Is(err, fail) {
		t.Fatalf("commit: %v", err)
	}
	// While it does, nothing is written behind it.
	s.testBeforeCommitSync = nil
	if err := s.Commit(node(2, 10)); !errors.Is(err, fail) {
		t.Fatalf("commit behind a refused record: %v", err)
	}
	s.testBeforeTruncate = nil
	if err := s.Commit(node(3, 10)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = OpenSingleFile(path, 1<<20); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if value, _ := s.Metadata("indexes"); string(value) != "old" {
		t.Errorf("metadata %q", value)
	}
	if nodes := s.Graph().Nodes(); len(nodes) != 1 || nodes[0].ID != 3 {
		t.Errorf("nodes %v, want 3", nodes)
	}
}

func TestReplaceFile(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "catalog.json")
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			data = []byte("no file")
		}
		if string(data) != want {
			t.Errorf("the file holds %q, want %q", data, want)
		}
		if entries, _ := os.ReadDir(directory); len(entries) > 1 {
			t.Errorf("left behind: %v", entries)
		}
	}
	fail := func(*os.File) error { return errors.New("injected") }
	if err := replaceFile(path, []byte("refused"), fail); err == nil {
		t.Error("no error")
	}
	check("no file")
	if err := ReplaceFile(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	check("old")
	if err := replaceFile(path, []byte("refused"), fail); err == nil {
		t.Error("no error")
	}
	check("old")
	if err := ReplaceFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	check("new")
}
