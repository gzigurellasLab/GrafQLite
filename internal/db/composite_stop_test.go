package db

import (
	"strings"
	"testing"
)

func TestStartAndStopCompositeDatabase(t *testing.T) {
	root := t.TempDir()
	m := openManager(t, root)
	for _, err := range []error{m.Create("films"), m.CreateComposite("all"), m.CreateAlias("all.films", "films"), m.Stop("all"), m.Stop("all")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	status := func(m *Manager) string {
		for _, status := range m.DatabaseStatuses() {
			if status.Name == "all" {
				return status.Type + " " + status.RequestedStatus + " " + status.CurrentStatus
			}
		}
		return ""
	}
	check := func(m *Manager) {
		t.Helper()
		if got := status(m); got != "composite offline offline" {
			t.Errorf("status: %s", got)
		}
		for name, use := range map[string]func() error{
			"session":            func() error { _, err := m.Session("all"); return err },
			"session on a graph": func() error { _, err := m.Session("all.films"); return err },
			"query":              func() error { _, err := m.QueryParams("all", "USE all.films MATCH (n) RETURN n", nil); return err },
			"query elsewhere":    func() error { _, err := m.QueryParams("films", "USE all.films MATCH (n) RETURN n", nil); return err },
			"transaction":        func() error { _, err := m.BeginComposite("all", "1", nil, ""); return err },
		} {
			if err := use(); err == nil || !strings.Contains(err.Error(), "Database 'all' is unavailable.") {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := m.QueryParams("films", "MATCH (n) RETURN n", nil); err != nil {
			t.Errorf("the database itself: %v", err)
		}
	}
	check(m)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openManager(t, root)
	check(m)
	if err := m.Start("all"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.QueryParams("all", "USE all.films MATCH (n) RETURN n", nil); err != nil || status(m) != "composite online online" {
		t.Errorf("after the start: %v, %s", err, status(m))
	}
	// A new database with the name is not stopped.
	for _, err := range []error{m.Stop("all"), m.DropComposite("all", true), m.CreateComposite("all")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := status(m); got != "composite online online" {
		t.Errorf("a new one: %s", got)
	}
}
