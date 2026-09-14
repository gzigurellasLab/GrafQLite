package db

import (
	"path/filepath"
	"testing"
)

func TestManagerCreatesRoutesAndReopensNamedDatabases(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Names(); len(got) != 1 || got[0] != "gql" {
		t.Fatalf("initial databases = %v", got)
	}
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("reports"); err != nil {
		t.Fatalf("alias did not resolve: %v", err)
	}
	if got := m.ShowDatabases().RowCount(); got != 2 {
		t.Fatalf("SHOW DATABASES rows = %d", got)
	}
	analytics, err := m.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.Query(`CREATE (:Report {name: "weekly"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("missing"); err == nil {
		t.Fatal("missing database resolved")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if got := m.Names(); len(got) != 2 || got[0] != "analytics" || got[1] != "gql" {
		t.Fatalf("reopened databases = %v", got)
	}
	analytics, err = m.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	res, err := analytics.Query(`MATCH (n:Report) RETURN n.name`)
	if err != nil || res.RowCount() != 1 {
		t.Fatalf("reopened analytics result = %#v, err=%v", res, err)
	}
	if err := m.Drop("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("analytics"); err == nil {
		t.Fatal("dropped database resolved")
	}
	if _, err := m.Get("reports"); err == nil {
		t.Fatal("alias to dropped database resolved")
	}
	if _, err := m.Get(filepath.Base(filepath.Join("..", "escape"))); err == nil {
		t.Fatal("unexpected path database resolution")
	}
}

func TestManagerRejectsInvalidAndDuplicateNames(t *testing.T) {
	m, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, name := range []string{"", ".", "..", "a/b", `a\b`} {
		if err := m.Create(name); err == nil {
			t.Fatalf("invalid name %q accepted", name)
		}
	}
	if err := m.Create("gql"); err == nil {
		t.Fatal("duplicate default database accepted")
	}
}

func TestManagerPersistsDatabaseAccessMode(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Create("reporting"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAccess("reporting", true); err != nil {
		t.Fatal(err)
	}
	reporting, err := m.Get("reporting")
	if err != nil {
		t.Fatal(err)
	}
	if !reporting.ReadOnly() {
		t.Fatal("reporting database is not read-only")
	}
	if _, err := reporting.Query(`CREATE (:Blocked)`); err != errReadOnly {
		t.Fatalf("read-only write error = %v, want %v", err, errReadOnly)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	reporting, err = m.Get("reporting")
	if err != nil {
		t.Fatal(err)
	}
	if !reporting.ReadOnly() {
		t.Fatal("read-only access mode was not persisted")
	}
	if err := m.SetAccess("reporting", false); err != nil {
		t.Fatal(err)
	}
	if _, err := reporting.Query(`CREATE (:Allowed)`); err != nil {
		t.Fatalf("read-write transition rejected write: %v", err)
	}
}
