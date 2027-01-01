package db

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestSettingsMakeDatabasesReadOnly(t *testing.T) {
	const byDefault, readOnly, writable = "server.databases.default_to_read_only=", "server.databases.read_only=", "server.databases.writable="
	set := func(values ...string) {
		t.Helper()
		for _, value := range append([]string{byDefault + "false", readOnly, writable}, values...) {
			if err := cypher.SetAtStartup(value); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { set() })
	m := openManager(t, t.TempDir())
	if err := m.Create("films"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		settings                     []string
		neo4jReadOnly, filmsReadOnly bool
	}{
		{nil, false, false},
		{[]string{readOnly + "films"}, false, true},
		{[]string{readOnly + "later, FILMS"}, false, true},
		{[]string{readOnly + `["neo4j", "films"]`}, true, true},
		{[]string{byDefault + "true"}, true, true},
		{[]string{byDefault + "true", writable + "films"}, true, false},
		{[]string{byDefault + "true", writable + "films,neo4j", readOnly + "neo4j"}, true, false},
		{[]string{writable + "films"}, false, false},
	} {
		set(test.settings...)
		for name, want := range map[string]bool{"neo4j": test.neo4jReadOnly, "films": test.filmsReadOnly} {
			if got := statusOf(t, m, name).ReadOnly; got != want {
				t.Errorf("%v: SHOW DATABASES says read-only %v of %s", test.settings, got, name)
			}
			d, err := m.Session(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Query("CREATE (:A)"); want {
				wantReadOnly(t, name, err)
			} else if err != nil {
				t.Errorf("%v: %s: %v", test.settings, name, err)
			}
		}
	}

	// The access of ALTER DATABASE holds besides the settings.
	set(writable + "films")
	if err := m.SetAccess("films", true); err != nil {
		t.Fatal(err)
	}
	set(readOnly + "films")
	if err := m.SetAccess("films", false); err != nil {
		t.Fatal(err)
	}
	if !statusOf(t, m, "films").ReadOnly {
		t.Error("films is writable in spite of the setting")
	}
	set()
	if statusOf(t, m, "films").ReadOnly {
		t.Error("films is still read-only without the setting")
	}

	set(byDefault + "true")
	if err := m.Create("new"); err != nil {
		t.Errorf("create a database: %v", err)
	}
	if _, err := Open(t.TempDir()); err != nil {
		t.Errorf("open a new database: %v", err)
	}
	for _, value := range []string{readOnly + "system", readOnly + "a b", byDefault + "maybe"} {
		if err := cypher.SetAtStartup(value); err == nil {
			t.Errorf("%s is accepted", value)
		}
	}
}
