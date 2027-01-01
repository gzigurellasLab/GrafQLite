package db

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDatabaseLifecycleStatusesValidatesAndRecoversCatalog(t *testing.T) {
	root := t.TempDir()
	statuses, err := loadDatabaseLifecycleStatuses(fileSchemaStore{root})
	if err != nil || len(statuses) != 0 {
		t.Fatalf("missing lifecycle catalog = %#v, err=%v", statuses, err)
	}
	path := filepath.Join(root, databaseLifecycleCatalogFile)
	for _, test := range []struct {
		name string
		data string
	}{
		{"malformed JSON", "{"},
		{"unsupported version", `{"version":2,"entries":{}}`},
		{"missing entries", `{"version":1}`},
		{"invalid database name", `{"version":1,"entries":{"../bad":{"database":"../bad","databaseType":"standard","requestedStatus":"online","currentStatus":"failed","statusMessage":"x"}}}`},
		{"mismatched database name", `{"version":1,"entries":{"analytics":{"database":"other","databaseType":"standard","requestedStatus":"online","currentStatus":"failed","statusMessage":"x"}}}`},
		{"invalid database type", `{"version":1,"entries":{"analytics":{"database":"analytics","databaseType":"remote","requestedStatus":"online","currentStatus":"failed","statusMessage":"x"}}}`},
		{"invalid requested state", `{"version":1,"entries":{"analytics":{"database":"analytics","databaseType":"standard","requestedStatus":"paused","currentStatus":"failed","statusMessage":"x"}}}`},
		{"missing job id", `{"version":1,"entries":{"analytics":{"database":"analytics","databaseType":"standard","requestedStatus":"online","currentStatus":"creating","statusMessage":"x"}}}`},
		{"invalid current state", `{"version":1,"entries":{"analytics":{"jobId":1,"database":"analytics","databaseType":"standard","requestedStatus":"online","currentStatus":"unknown","statusMessage":"x"}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadDatabaseLifecycleStatuses(fileSchemaStore{root}); err == nil {
				t.Fatalf("invalid catalog accepted: %s", test.data)
			}
		})
	}

	failedCatalog := databaseLifecycleCatalog{Version: 1, Entries: map[string]DatabaseLifecycleStatus{
		"analytics": {JobID: 4, Database: "analytics", DatabaseType: "standard", Requested: "online", State: "creating", Message: "queued"},
	}}
	data, err := json.Marshal(failedCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDatabaseLifecycleStatuses(fileSchemaStore{root}); err == nil {
		t.Fatal("failed interrupted-status persistence was hidden")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	statuses, err = loadDatabaseLifecycleStatuses(fileSchemaStore{root})
	if err != nil || statuses["analytics"].State != "failed" || !strings.Contains(statuses["analytics"].Message, "interrupted") {
		t.Fatalf("interrupted status was not recovered after retry: %#v, err=%v", statuses, err)
	}
	failedCatalog.Entries["analytics"] = DatabaseLifecycleStatus{JobID: 4, Database: "analytics", DatabaseType: "standard", Requested: "online", State: "failed", Message: "already failed"}
	data, err = json.Marshal(failedCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	statuses, err = loadDatabaseLifecycleStatuses(fileSchemaStore{root})
	if err != nil || statuses["analytics"].Message != "already failed" {
		t.Fatalf("existing failure changed on load: %#v, err=%v", statuses, err)
	}
}

func TestDatabaseLifecycleStatusPersistsFailureAndMarksInterruptedJobOnRestart(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	status := DatabaseLifecycleStatus{
		JobID: 17, Database: "analytics", DatabaseType: "standard",
		Requested: "online", State: "creating", Message: "lifecycle operation is queued or running",
	}
	if err := manager.SetDatabaseLifecycleStatus(status); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	statuses := manager.DatabaseLifecycleStatuses()
	if len(statuses) != 1 || statuses[0].Database != "analytics" || statuses[0].JobID != status.JobID || statuses[0].State != "failed" || !strings.Contains(statuses[0].Message, "interrupted") {
		t.Fatalf("interrupted lifecycle job after restart = %#v", statuses)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	statuses = manager.DatabaseLifecycleStatuses()
	if len(statuses) != 1 || statuses[0].State != "failed" || !strings.Contains(statuses[0].Message, "interrupted") {
		t.Fatalf("interrupted lifecycle failure was not durable: %#v", statuses)
	}
}

func TestFinishDatabaseLifecycleStatusRequiresMatchingJobAndClearsSuccess(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	status := DatabaseLifecycleStatus{
		JobID: 8, Database: "analytics", DatabaseType: "composite",
		Requested: "offline", State: "dropping", Message: "queued",
	}
	if err := manager.SetDatabaseLifecycleStatus(status); err != nil {
		t.Fatal(err)
	}
	if err := manager.FinishDatabaseLifecycleStatus(status.Database, status.JobID+1, "stale failure"); err != nil {
		t.Fatal(err)
	}
	if got := manager.DatabaseLifecycleStatuses(); len(got) != 1 || got[0].JobID != status.JobID {
		t.Fatalf("stale job changed newer lifecycle state: %#v", got)
	}
	if err := manager.FinishDatabaseLifecycleStatus(status.Database, status.JobID, ""); err != nil {
		t.Fatal(err)
	}
	if got := manager.DatabaseLifecycleStatuses(); len(got) != 0 {
		t.Fatalf("successful lifecycle operation was not cleared: %#v", got)
	}
}

func TestDatabaseLifecycleStatusValidationAndPersistenceFailures(t *testing.T) {
	var nilManager *Manager
	if err := nilManager.SetDatabaseLifecycleStatus(DatabaseLifecycleStatus{}); err == nil {
		t.Fatal("nil manager accepted lifecycle status")
	}
	if err := nilManager.FinishDatabaseLifecycleStatus("analytics", 1, ""); err == nil {
		t.Fatal("nil manager accepted lifecycle completion")
	}
	if statuses := nilManager.DatabaseLifecycleStatuses(); statuses != nil {
		t.Fatalf("nil manager statuses = %#v", statuses)
	}

	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	valid := DatabaseLifecycleStatus{JobID: 1, Database: "analytics", DatabaseType: "standard", Requested: "online", State: "creating", Message: "queued"}
	for _, test := range []struct {
		name   string
		status DatabaseLifecycleStatus
	}{
		{"bad name", DatabaseLifecycleStatus{Database: "../bad", DatabaseType: "standard", Requested: "online", State: "creating", Message: "queued"}},
		{"bad type", DatabaseLifecycleStatus{Database: "analytics", DatabaseType: "remote", Requested: "online", State: "creating", Message: "queued"}},
		{"bad requested state", DatabaseLifecycleStatus{Database: "analytics", DatabaseType: "standard", Requested: "paused", State: "creating", Message: "queued"}},
		{"missing current state", DatabaseLifecycleStatus{Database: "analytics", DatabaseType: "standard", Requested: "online", Message: "queued"}},
		{"missing message", DatabaseLifecycleStatus{Database: "analytics", DatabaseType: "standard", Requested: "online", State: "creating"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := manager.SetDatabaseLifecycleStatus(test.status); err == nil {
				t.Fatalf("invalid status accepted: %#v", test.status)
			}
		})
	}
	if err := manager.SetDatabaseLifecycleStatus(valid); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(manager.root, databaseLifecycleCatalogFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetDatabaseLifecycleStatus(DatabaseLifecycleStatus{JobID: 2, Database: "broken", DatabaseType: "standard", Requested: "online", State: "creating", Message: "queued"}); err == nil {
		t.Fatal("SetDatabaseLifecycleStatus hid catalog persistence failure")
	}
	if err := os.Remove(filepath.Join(manager.root, databaseLifecycleCatalogFile+".tmp")); err != nil {
		t.Fatal(err)
	}
	if err := manager.FinishDatabaseLifecycleStatus("absent", 1, "failure"); err != nil {
		t.Fatalf("missing status completion = %v", err)
	}
	if err := os.Remove(filepath.Join(manager.root, databaseLifecycleCatalogFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(manager.root, databaseLifecycleCatalogFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := manager.FinishDatabaseLifecycleStatus(valid.Database, valid.JobID, "failure"); err == nil {
		t.Fatal("catalog persistence failure was hidden")
	}
	statuses := manager.DatabaseLifecycleStatuses()
	if len(statuses) != 1 || statuses[0].State != "creating" {
		t.Fatalf("failed persistence mutated in-memory status: %#v", statuses)
	}
	if err := persistDatabaseLifecycleCatalog(fileSchemaStore{t.TempDir()}, nil); err != nil {
		t.Fatalf("persist empty lifecycle catalog: %v", err)
	}
	if err := persistDatabaseLifecycleCatalog(fileSchemaStore{filepath.Join(t.TempDir(), "missing")}, nil); err == nil {
		t.Fatal("empty catalog persistence accepted a missing directory")
	}
	directory := t.TempDir()
	obstructed := filepath.Join(directory, databaseLifecycleCatalogFile)
	if err := os.Mkdir(obstructed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(obstructed, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := persistDatabaseLifecycleCatalog(fileSchemaStore{directory}, nil); err == nil {
		t.Fatal("empty catalog persistence removed a non-empty directory")
	}

	ordered, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer ordered.Close()
	for _, name := range []string{"zeta", "alpha"} {
		if err := ordered.SetDatabaseLifecycleStatus(DatabaseLifecycleStatus{JobID: 1, Database: name, DatabaseType: "standard", Requested: "online", State: "creating", Message: "queued"}); err != nil {
			t.Fatal(err)
		}
	}
	statuses = ordered.DatabaseLifecycleStatuses()
	if len(statuses) != 2 || statuses[0].Database != "alpha" || statuses[1].Database != "zeta" {
		t.Fatalf("lifecycle status snapshot is not sorted: %#v", statuses)
	}
}
