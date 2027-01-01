package db

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A dot separates a composite database from its constituent only if there is
// such a composite database.
func TestAliasNamesWithDots(t *testing.T) {
	root := t.TempDir()
	m := openManager(t, root)
	for _, err := range []error{
		m.CreateComposite("my.garden"),
		m.CreateAlias("my.garden.beautiful.flowers", "neo4j"),
		m.CreateAlias("some.alias", "neo4j"),
		m.CreateOrReplaceAliasWithProperties("a.b.c", "neo4j", map[string]any{"x": int64(1)}),
		m.CreateRemoteAlias("remote-1.with spaces", "neo4j", "bolt+s://localhost:1", "u", "password"),
		m.CreateRemoteAlias("my.garden.far away", "neo4j", "bolt+s://localhost:1", "u", "password"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(m *Manager) {
		t.Helper()
		for _, name := range []string{"some.alias", "a.b.c", "MY.garden.beautiful.Flowers"} {
			if got := m.CanonicalName(name); got != "neo4j" {
				t.Errorf("%s is %q", name, got)
			}
			if got := rowsIn(t, m, "neo4j", "USE `"+name+"` RETURN 1"); got != "[[1]]" {
				t.Errorf("USE %s: %s", name, got)
			}
		}
		got := rowsIn(t, m, "my.garden", "UNWIND graph.names() AS name RETURN name")
		if want := "[[my.garden.beautiful.flowers] [my.garden.far away]]"; got != want {
			t.Errorf("graphs %s, want %s", got, want)
		}
	}
	check(m)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openManager(t, root)
	check(m)
	target := "neo4j"
	if err := m.AlterAlias("some.alias", &target, nil, nil, nil, nil, nil, nil); err != nil {
		t.Error(err)
	}
	if err := m.DropAlias("some.alias"); err != nil || m.IsAlias("some.alias") {
		t.Errorf("not dropped: %v", err)
	}
	if err := m.DropComposite("my.garden", true); err != nil {
		t.Error(err)
	}
	var names []string
	for _, row := range m.ShowAliases().Rows {
		names = append(names, row[0].(string))
	}
	if want := []string{"a.b.c", "remote-1.with spaces"}; !slices.Equal(names, want) {
		t.Errorf("aliases %q, want %q", names, want)
	}
	if err := m.CreateAlias("ends.", "neo4j"); err == nil {
		t.Error("an alias can end with a dot")
	}
}

func rowsIn(t *testing.T, m *Manager, database, query string) string {
	t.Helper()
	result, err := m.QueryParams(database, query, nil)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return fmt.Sprint(result.Rows)
}

func TestAmbiguousDatabaseNames(t *testing.T) {
	m := openManager(t, t.TempDir())
	for _, err := range []error{
		m.CreateAlias("garden.flowers", "neo4j"),
		m.Create("yard.trees"),
		m.CreateComposite("park"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, err := range map[string]error{
		"garden.flowers": m.CreateComposite("garden"),
		"yard.trees":     m.CreateComposite("yard"),
		"park":           m.Create("park.north"),
	} {
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("because another database '%s' exists with an ambiguous name.", name)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
