package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	d, err := Open(path)
	must(t, err)
	mustQuery(t, d, "CREATE (:A)")
	must(t, d.Close())
	must(t, os.Chmod(path, 0o640))
	count := func(want string) {
		t.Helper()
		d, err := Open(path)
		must(t, err)
		defer d.Close()
		if got := fmt.Sprint(rowsOf(t, d, "MATCH (n) RETURN count(n)")); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
			t.Errorf("there are %v, %v", entries, err)
		}
	}
	add := func(d *DB) error { mustQuery(t, d, "CREATE (:A)"); return nil }
	must(t, Change(path, false, add))
	count("[[2]]")
	must(t, Change(path, true, add))
	count("[[2]]")
	wrong := errors.New("wrong")
	if err := Change(path, false, func(d *DB) error { return errors.Join(add(d), wrong) }); !errors.Is(err, wrong) {
		t.Errorf("got %v", err)
	}
	count("[[2]]")
	if information, err := os.Stat(path); err != nil || information.Mode().Perm() != 0o640 {
		t.Errorf("got %v, %v", information.Mode(), err)
	}
	if err := Change(filepath.Join(t.TempDir(), "b.gqlite"), false, add); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("got %v", err)
	}
}
