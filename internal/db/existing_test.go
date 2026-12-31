package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenExisting(t *testing.T) {
	root := t.TempDir()
	in := func(name string) string { return filepath.Join(root, name) }
	if err := os.Mkdir(in("directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in("copy.gqlb"), []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stored.gqlite", "stored.db"} {
		database, err := Open(in(name))
		if err != nil {
			t.Fatal(err)
		}
		mustQuery(t, database, "CREATE (:A)")
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		if database, err = OpenExisting(in(name)); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if nodes := database.Stats().Nodes; nodes != 1 {
			t.Errorf("%s has %d nodes", name, nodes)
		}
		database.Close()
	}
	for name, want := range map[string]string{
		"missing.gqlite": "there is no database at " + in("missing.gqlite"),
		"missing.db":     "there is no database at " + in("missing.db"),
		"directory":      in("directory") + " is not a database",
		"copy.gqlb":      in("copy.gqlb") + " is not a database",
	} {
		if database, err := OpenExisting(in(name)); err == nil || err.Error() != want {
			if err == nil {
				database.Close()
			}
			t.Errorf("open %s: %v", name, err)
		}
		if err := Convert(in(name), in("converted.gqlite")); err == nil || err.Error() != want {
			t.Errorf("convert %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Errorf("new files: %v", entries)
	}
	if inside, _ := os.ReadDir(in("directory")); len(inside) != 0 {
		t.Errorf("new files in the directory: %v", inside)
	}
}
