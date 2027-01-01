package db

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func statusOf(t *testing.T, m *Manager, name string) DatabaseStatus {
	t.Helper()
	for _, status := range m.DatabaseStatuses() {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("no database %s", name)
	return DatabaseStatus{}
}

func TestManagerOpensWithoutDamagedDatabase(t *testing.T) {
	for _, damaged := range []string{"films", "neo4j"} {
		root := t.TempDir()
		m := openManager(t, root)
		for _, name := range []string{"films", "garden"} {
			if err := m.Create(name); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, ".databases", damaged+".gqlite")
		good, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat("x", len(good))), 0o600); err != nil {
			t.Fatal(err)
		}

		m = openManager(t, root)
		if err := m.FailedDatabases()[damaged]; err == nil || !strings.Contains(err.Error(), "invalid single-file magic") {
			t.Errorf("%s: failure %v", damaged, err)
		}
		status := statusOf(t, m, damaged)
		if status.RequestedStatus != "online" || status.CurrentStatus != "dirty" || status.StatusMessage != "invalid single-file magic" {
			t.Errorf("%s: requested %s, current %s, %q", damaged, status.RequestedStatus, status.CurrentStatus, status.StatusMessage)
		}
		if got := statusOf(t, m, "garden"); got.CurrentStatus != "online" || got.StatusMessage != "" {
			t.Errorf("garden is %s %q", got.CurrentStatus, got.StatusMessage)
		}
		var command *CommandError
		if _, err := m.QueryParams(damaged, "RETURN 1", nil); !errors.As(err, &command) || command.Code != "Neo.TransientError.General.DatabaseUnavailable" {
			t.Errorf("%s: query %v", damaged, err)
		}
		if err := m.Start(damaged); err == nil {
			t.Errorf("%s: started", damaged)
		}

		// The next start of the server tries again, also after other changes.
		if err := m.Stop("garden"); err != nil {
			t.Fatal(err)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, good, 0o600); err != nil {
			t.Fatal(err)
		}
		m = openManager(t, root)
		if got := statusOf(t, m, damaged); got.CurrentStatus != "online" || got.StatusMessage != "" || len(m.FailedDatabases()) != 0 {
			t.Errorf("%s after the repair: %s %q", damaged, got.CurrentStatus, got.StatusMessage)
		}
		if got := statusOf(t, m, "garden"); got.RequestedStatus != "offline" {
			t.Errorf("garden after STOP: %s", got.RequestedStatus)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartAndStopOfDamagedDatabase(t *testing.T) {
	root := t.TempDir()
	m := openManager(t, root)
	if err := m.Create("films"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".databases", "films.gqlite")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damage := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte("nothing useful here, only text"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damage()
	m = openManager(t, root)
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("films"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, m, "films"); got.CurrentStatus != "online" || got.StatusMessage != "" {
		t.Errorf("after START: %s %q", got.CurrentStatus, got.StatusMessage)
	}
	if err := m.Stop("films"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, m, "films"); got.CurrentStatus != "offline" || got.StatusMessage != "" {
		t.Errorf("after STOP: %s %q", got.CurrentStatus, got.StatusMessage)
	}
	if err := m.Start("films"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	damage()
	m = openManager(t, root)
	if err := m.Stop("films"); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, m, "films"); got.RequestedStatus != "offline" || got.CurrentStatus != "offline" {
		t.Errorf("STOP of a damaged database: %s, %s", got.RequestedStatus, got.CurrentStatus)
	}
	if err := m.Drop("films"); err != nil {
		t.Errorf("DROP of a damaged database: %v", err)
	}
	if m.Exists("films") {
		t.Error("films still exists")
	}
}

func TestManagerRefusesDatabasesInUse(t *testing.T) {
	root := t.TempDir()
	openManager(t, root)
	if m, err := OpenManager(root); !errors.Is(err, storage.ErrAlreadyOpen) {
		t.Errorf("second server on the same databases: %v, %v", m, err)
	}
}
