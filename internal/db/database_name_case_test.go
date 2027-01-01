package db

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDatabaseNamesIgnoreCase(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	count := func(database string, want int64) {
		t.Helper()
		result, err := manager.QueryParams(database, "MATCH (n:Case) RETURN count(n)", nil)
		if err != nil || result.Rows[0][0] != want {
			t.Errorf("%s: %v %v, want %d nodes", database, result, err, want)
		}
	}
	check("create", manager.Create("Sales"))
	if manager.Create("SALES") == nil {
		t.Error("SALES is created next to Sales")
	}
	if got := fmt.Sprint(manager.Names()); got != "[neo4j sales]" {
		t.Errorf("databases: %s", got)
	}
	check("alias", manager.CreateAlias("Shop", "SALES"))
	if manager.CreateAlias("SHOP", "neo4j") == nil {
		t.Error("SHOP is created next to Shop")
	}
	for _, query := range []string{"CREATE (:Case)", "USE SHOP CREATE (:Case)", "CALL { USE SALES CREATE (:Case) RETURN 1 AS x } RETURN x"} {
		_, err := manager.QueryParams("SALES", query, nil)
		check(query, err)
	}
	for _, name := range []string{"sales", "SALES", "shop", "ShOp"} {
		count(name, 3)
	}
	count("NEO4J", 0)
	check("composite", manager.CreateComposite("Both"))
	check("constituent", manager.CreateCompositeAlias("BOTH.Part", "Sales"))
	count("both.PART", 3)
	check("read only", manager.SetAccess("SALES", true))
	if _, err := manager.QueryParams("sales", "CREATE (:Case)", nil); err == nil {
		t.Error("a read-only database accepts a write")
	}
	check("stop", manager.Stop("SALES"))
	if _, err := manager.Get("sales"); err == nil {
		t.Error("a stopped database is open")
	}
	check("start", manager.Start("Sales"))
	check("stop", manager.Stop("NEO4J"))
	if name, err := manager.SetDefaultDatabase("SALES"); err != nil || manager.DefaultName() != "sales" {
		t.Errorf("default database: %q %q %v", name, manager.DefaultName(), err)
	}
	check("start", manager.Start("NEO4J"))
	check("stop", manager.Stop("SALES"))
	_, err = manager.SetDefaultDatabase("NEO4J")
	check("default", err)
	check("start", manager.Start("SALES"))
	check("drop alias", manager.DropAlias("SHOP"))
	check("drop composite", manager.DropComposite("BOTH", true))
	check("drop", manager.Drop("SALES"))
	if manager.HasDatabase("sales") {
		t.Error("a dropped database exists")
	}
	check("create", manager.Create("old"))
	_, err = manager.QueryParams("old", "CREATE (:Case)", nil)
	check("write", err)
	check("close", manager.Close())

	// Earlier versions kept the case of a new name.
	path, exists, err := manager.managedDatabasePath("old")
	if err != nil || !exists {
		t.Fatal(path, exists, err)
	}
	earlier := filepath.Join(filepath.Dir(path), "Old"+filepath.Base(path)[len("old"):])
	if err := os.Rename(path, earlier); err != nil {
		t.Fatal(err)
	}
	if manager, err = OpenManager(root); err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"Old", "old", "OLD"} {
		count(name, 1)
	}
	if manager.Create("old") == nil {
		t.Error("old is created next to Old")
	}
}
