package db

import (
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSettingForTheFirstDatabase(t *testing.T) {
	const setting = "initial.dbms.default_database="
	t.Cleanup(func() { must(t, cypher.SetAtStartup(setting+"neo4j")) })
	root := t.TempDir()
	for i, name := range []string{"Movies", "books"} { // the second start keeps the name
		must(t, cypher.SetAtStartup(setting+name))
		manager := openManager(t, root)
		if manager.DefaultName() != "movies" || slices.Contains(manager.Names(), "neo4j") || slices.Contains(manager.Names(), "books") {
			t.Errorf("start %d: the default database is %s of %v", i+1, manager.DefaultName(), manager.Names())
		}
		must(t, manager.Close())
	}
	for _, name := range []string{"ab", "systems", "a_b", "-ab", "a/../b"} {
		if err := cypher.SetAtStartup(setting + name); err == nil {
			t.Errorf("%s can be a name", name)
		}
	}
}
