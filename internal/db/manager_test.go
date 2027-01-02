package db

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestManagerDropDataActionsDumpAndDestroy(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.Create("dumpable"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("dumpable")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Dumped {value: 42})`); err != nil {
		t.Fatal(err)
	}
	if err := manager.DropWithOptions("dumpable", false, "DUMP"); err != nil {
		t.Fatalf("DROP DUMP DATA: %v", err)
	}
	dumps, err := filepath.Glob(filepath.Join(root, "dumps", "dumpable-*.gqlb"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("dump archive paths=%v err=%v", dumps, err)
	}
	restoredPath := filepath.Join(t.TempDir(), "restored.gqlite")
	if err := RestoreArchive(dumps[0], restoredPath); err != nil {
		t.Fatalf("restore DROP DUMP DATA archive: %v", err)
	}
	restored, err := Open(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := restored.Query(`MATCH (n:Dumped) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("restored DROP DUMP DATA rows=%#v err=%v", rows.Rows, err)
	}
	if err := restored.Close(); err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("destroyable"); err != nil {
		t.Fatal(err)
	}
	if err := manager.DropWithOptions("destroyable", false, "DESTROY"); err != nil {
		t.Fatalf("DROP DESTROY DATA: %v", err)
	}
	tombstones, err := filepath.Glob(filepath.Join(root, ".dropped-destroyable-*"))
	if err != nil || len(tombstones) != 0 {
		t.Fatalf("DESTROY DATA left recoverable tombstones %v err=%v", tombstones, err)
	}
}

func TestManagerCreatesRoutesAndReopensNamedDatabases(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if got := m.Names(); len(got) != 1 || got[0] != "neo4j" {
		t.Fatalf("initial databases = %v", got)
	}
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".databases", "analytics.gqlite")); err != nil {
		t.Fatalf("managed database is not stored as a native single file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "analytics")); !os.IsNotExist(err) {
		t.Fatalf("manager unexpectedly created a directory-backed database: stat err=%v", err)
	}
	if err := m.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("reports"); err != nil {
		t.Fatalf("alias did not resolve: %v", err)
	}
	if got := len(m.DatabaseStatuses()); got != 2 {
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
	if got := m.Names(); len(got) != 2 || got[0] != "analytics" || got[1] != "neo4j" {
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
	if err := m.Drop("analytics"); err == nil {
		t.Fatal("drop with a local alias targeting the database succeeded without CASCADE ALIASES")
	}
	if err := m.DropWithAliasCascade("analytics", true); err != nil {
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

func TestManagerRecreateDatabaseClearDataRetainsCatalogAndAccessMode(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.Create("recreate_target"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("recreate_alias", "recreate_target"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("recreate_target")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Recreated {value: 42})`); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetAccess("recreate_target", true); err != nil {
		t.Fatal(err)
	}
	if err := recreateEmpty(manager, "recreate_target"); err != nil {
		t.Fatalf("recreate managed database: %v", err)
	}
	if resolved, err := manager.Get("recreate_alias"); err != nil || resolved == database {
		t.Fatalf("recreated alias target=%p old=%p err=%v", resolved, database, err)
	}
	recreated, err := manager.Get("recreate_target")
	if err != nil {
		t.Fatal(err)
	}
	if !recreated.ReadOnly() {
		t.Fatal("recreated database lost its read-only access mode")
	}
	rows, err := recreated.Query(`MATCH (n:Recreated) RETURN n.value`)
	if err != nil || len(rows.Rows) != 0 {
		t.Fatalf("recreated graph rows=%#v err=%v", rows.Rows, err)
	}
	if _, err := recreated.Query(`CREATE (:Recreated)`); err == nil {
		t.Fatal("recreated database unexpectedly became writable")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := manager.Get("recreate_alias")
	if err != nil || !reopened.ReadOnly() {
		t.Fatalf("reopened recreated alias readOnly=%v err=%v", reopened != nil && reopened.ReadOnly(), err)
	}
	rows, err = reopened.Query(`MATCH (n:Recreated) RETURN n.value`)
	if err != nil || len(rows.Rows) != 0 {
		t.Fatalf("reopened recreated graph rows=%#v err=%v", rows.Rows, err)
	}
}

func TestManagerRecreateDatabaseProcedureDefersUntilContainingQuerySucceeds(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("recreate_query"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("recreate_query")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:RecreateQuery {value: 1})`); err != nil {
		t.Fatal(err)
	}
	for _, unsupported := range []string{
		`CALL dbms.recreateDatabase('recreate_query', {clearData: false})`,
		`CALL dbms.recreateDatabase('recreate_query', {seedURI: 'file:///backup'})`,
		`CALL dbms.recreateDatabase('recreate_query', {clearData: true, primaries: 2})`,
	} {
		if _, err := manager.QueryParams("neo4j", unsupported, nil); err == nil {
			t.Errorf("unsupported recreation options succeeded: %s", unsupported)
		}
	}
	if _, err := manager.QueryParams("neo4j", `CALL dbms.recreateDatabase('missing_recreate_query', {clearData: true})`, nil); err == nil || err.Error() != "An unexpected error has occurred: Failed to recreate the specified database 'missing_recreate_query': No database exists with that name or alias." {
		t.Fatalf("missing database recreation error = %v", err)
	}
	if _, err := manager.QueryParams("neo4j", `CALL dbms.recreateDatabase('recreate_query', {clearData: true}) RETURN 1 / 0`, nil); err == nil {
		t.Fatal("containing query unexpectedly succeeded")
	}
	rows, err := database.Query(`MATCH (n:RecreateQuery) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("failed procedure query changed graph rows=%#v err=%v", rows.Rows, err)
	}
	if _, err := manager.QueryParams("neo4j", `CALL dbms.recreateDatabase('recreate_query', {clearData: true})`, nil); err != nil {
		t.Fatalf("successful recreate procedure: %v", err)
	}
	recreated, err := manager.Get("recreate_query")
	if err != nil {
		t.Fatal(err)
	}
	rows, err = recreated.Query(`MATCH (n:RecreateQuery) RETURN n.value`)
	if err != nil || len(rows.Rows) != 0 {
		t.Fatalf("successful procedure left graph rows=%#v err=%v", rows.Rows, err)
	}
}

func TestManagerRecreateDatabaseClearDataSupportsOfflineAndRejectsUnsupportedTargets(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"offline_recreate", "composite_recreate", "missing_recreate", "remote_recreate", "replicated_recreate"} {
		if name == "composite_recreate" {
			if err := manager.CreateComposite(name); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if name == "missing_recreate" {
			continue
		}
		if name == "remote_recreate" {
			if err := manager.CreateRemoteAlias(name, "neo4j", "bolt+s://127.0.0.1:7687", "", ""); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	manager.topology.Replicas["replicated_recreate"] = []string{"remote-secondary"}
	for _, name := range []string{"", "../escape", "system", "missing_recreate", "composite_recreate", "remote_recreate", "replicated_recreate"} {
		if err := recreateEmpty(manager, name); err == nil {
			t.Errorf("recreate unsupported target %q succeeded", name)
		}
	}
	if err := manager.Stop("offline_recreate"); err != nil {
		t.Fatal(err)
	}
	if err := recreateEmpty(manager, "offline_recreate"); err != nil {
		t.Fatalf("recreate offline local database: %v", err)
	}
	if manager.offline["offline_recreate"] {
		t.Fatal("successful recreation did not start the previously offline database")
	}
	recreated, err := manager.Get("offline_recreate")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := recreated.Query(`MATCH (n) RETURN n`)
	if err != nil || len(rows.Rows) != 0 {
		t.Fatalf("recreated offline database rows=%#v err=%v", rows.Rows, err)
	}
}

func TestManagerRecreateDatabaseClearDataRejectsLegacyDirectoryStore(t *testing.T) {
	root := t.TempDir()
	legacy, err := Open(filepath.Join(root, "legacy_recreate"))
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := recreateEmpty(manager, "legacy_recreate"); err == nil {
		t.Fatal("recreate accepted a legacy directory-backed store")
	}
}

func TestManagerRecreateDatabaseClearDataRollsBackOfflineCatalogFailure(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("offline_rollback"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("offline_rollback")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Rollback {value: 7})`); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop("offline_rollback"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "offline.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := recreateEmpty(manager, "offline_rollback"); err == nil {
		t.Fatal("recreation unexpectedly succeeded when offline catalog persistence fails")
	}
	if !manager.offline["offline_rollback"] || manager.dbs["offline_rollback"] != nil {
		t.Fatalf("failed recreation did not restore offline catalog state: offline=%v db=%p", manager.offline["offline_rollback"], manager.dbs["offline_rollback"])
	}
	if err := os.Remove(filepath.Join(root, "offline.json.tmp")); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start("offline_rollback"); err != nil {
		t.Fatal(err)
	}
	reopened, err := manager.Get("offline_rollback")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.Query(`MATCH (n:Rollback) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(7)}}) {
		t.Fatalf("rollback changed original graph rows=%#v err=%v", rows.Rows, err)
	}
}

func TestManagerRecreateDatabaseClearDataRejectsAmbiguousManagedPaths(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("ambiguous_recreate"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "ambiguous_recreate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := recreateEmpty(manager, "ambiguous_recreate"); err == nil {
		t.Fatal("recreation accepted conflicting legacy and native paths")
	}
}

func TestManagerRecreateDatabaseClearDataRejectsInvalidStoredOptions(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("option_failure"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("option_failure")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:OptionFailure {value: 9})`); err != nil {
		t.Fatal(err)
	}
	manager.databaseOptions["option_failure"] = map[string]any{"txLogEnrichment": int64(9)}
	if err := recreateEmpty(manager, "option_failure"); err == nil {
		t.Fatal("recreation accepted invalid persisted database options")
	}
	reopened, err := manager.Get("option_failure")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.Query(`MATCH (n:OptionFailure) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(9)}}) {
		t.Fatalf("option failure did not preserve original graph rows=%#v err=%v", rows.Rows, err)
	}
}

func newDatabaseForRecreateFailureTest(t *testing.T) (*Manager, string) {
	t.Helper()
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("recreate_failure"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("recreate_failure")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Original {value: 17})`); err != nil {
		t.Fatal(err)
	}
	return manager, database.Path()
}

func assertOriginalRecreateFailureGraph(t *testing.T, manager *Manager) {
	t.Helper()
	database, err := manager.Get("recreate_failure")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Query(`MATCH (n:Original) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(17)}}) {
		t.Fatalf("failed recreation lost original graph rows=%#v err=%v", rows.Rows, err)
	}
}

func TestManagerRecreateDatabaseClearDataRollsBackInstallRenameFailure(t *testing.T) {
	manager, path := newDatabaseForRecreateFailureTest(t)
	defer manager.Close()
	ops := nativeDatabaseRecreateFileOps()
	nativeRename := ops.rename
	ops.rename = func(source, target string) error {
		if strings.Contains(filepath.Base(source), ".recreate-stage-") {
			return fmt.Errorf("injected staging rename failure")
		}
		return nativeRename(source, target)
	}
	if err := manager.replaceDatabase("recreate_failure", "", ops); err == nil || !strings.Contains(err.Error(), "injected staging rename failure") {
		t.Fatalf("staging rename failure = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("original database file was not restored: %v", err)
	}
	assertOriginalRecreateFailureGraph(t, manager)
}

func TestManagerRecreateDatabaseClearDataReopensOriginalAfterInitialRenameFailure(t *testing.T) {
	manager, _ := newDatabaseForRecreateFailureTest(t)
	defer manager.Close()
	ops := nativeDatabaseRecreateFileOps()
	nativeRename := ops.rename
	failed := false
	ops.rename = func(source, target string) error {
		if !failed {
			failed = true
			return fmt.Errorf("injected original rename failure")
		}
		return nativeRename(source, target)
	}
	if err := manager.replaceDatabase("recreate_failure", "", ops); err == nil || !strings.Contains(err.Error(), "injected original rename failure") {
		t.Fatalf("original rename failure = %v", err)
	}
	assertOriginalRecreateFailureGraph(t, manager)
}

func TestManagerRecreateDatabaseClearDataRestoresOriginalAfterReopenFailure(t *testing.T) {
	manager, path := newDatabaseForRecreateFailureTest(t)
	defer manager.Close()
	ops := nativeDatabaseRecreateFileOps()
	nativeOpen := ops.open
	failed := false
	ops.open = func(candidate string) (*DB, error) {
		if candidate == path && !failed {
			failed = true
			return nil, fmt.Errorf("injected recreated-store open failure")
		}
		return nativeOpen(candidate)
	}
	if err := manager.replaceDatabase("recreate_failure", "", ops); err == nil || !strings.Contains(err.Error(), "injected recreated-store open failure") {
		t.Fatalf("recreated-store open failure = %v", err)
	}
	assertOriginalRecreateFailureGraph(t, manager)
}

func TestManagerRecreateDatabaseClearDataReportsSyncFailureWithNewStoreAvailable(t *testing.T) {
	manager, _ := newDatabaseForRecreateFailureTest(t)
	defer manager.Close()
	ops := nativeDatabaseRecreateFileOps()
	var backupPath string
	nativeCreateTemp := ops.createTemp
	ops.createTemp = func(directory, pattern string) (*os.File, error) {
		file, err := nativeCreateTemp(directory, pattern)
		if err == nil && pattern == ".recreate-backup-*" {
			backupPath = file.Name()
		}
		return file, err
	}
	ops.syncDirectory = func(string) error { return fmt.Errorf("injected directory sync failure") }
	t.Cleanup(func() {
		if backupPath != "" {
			_ = os.Remove(backupPath)
		}
	})
	if err := manager.replaceDatabase("recreate_failure", "", ops); err == nil || !strings.Contains(err.Error(), "injected directory sync failure") {
		t.Fatalf("directory sync failure = %v", err)
	}
	database, err := manager.Get("recreate_failure")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Query(`MATCH (n:Original) RETURN n.value`)
	if err != nil || len(rows.Rows) != 0 {
		t.Fatalf("new database after sync failure rows=%#v err=%v", rows.Rows, err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("rollback file was not retained after sync failure: %v", err)
	}
}

func TestManagerPreservesLegacyDirectoryDatabasesAlongsideNativeFiles(t *testing.T) {
	root := t.TempDir()
	legacyPath := filepath.Join(root, "legacy")
	legacy, err := Open(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Query(`CREATE (:Legacy {value: 7})`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("native"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop("legacy"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start("legacy"); err != nil {
		t.Fatal(err)
	}
	legacy, err = manager.Get("legacy")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := legacy.Query(`MATCH (n:Legacy) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(7)}}) {
		t.Fatalf("legacy directory data=%#v err=%v", rows.Rows, err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatalf("reopen mixed-format manager: %v", err)
	}
	defer manager.Close()
	if _, err := manager.Get("legacy"); err != nil {
		t.Fatalf("legacy database not reopened: %v", err)
	}
	if _, err := manager.Get("native"); err != nil {
		t.Fatalf("native database not reopened: %v", err)
	}
}

func TestManagerSeedArchiveRestoresIntoNativeSingleFile(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("source"); err != nil {
		t.Fatal(err)
	}
	source, err := manager.Get("source")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Query(`CREATE (:Seeded {value: 99})`); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "seed.gqlb")
	if err := source.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	if err := manager.ValidateSeedArchive(archive); err != nil {
		t.Fatalf("validate seed archive: %v", err)
	}
	if err := manager.CreateFromArchive("copy", archive); err != nil {
		t.Fatalf("create database from archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(manager.Root(), ".databases", "copy.gqlite")); err != nil {
		t.Fatalf("seed was not restored as a native single-file database: %v", err)
	}
	copyDB, err := manager.Get("copy")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := copyDB.Query(`MATCH (n:Seeded) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(99)}}) {
		t.Fatalf("seeded data=%#v err=%v", rows.Rows, err)
	}
}

// A database can begin with a closed .gqlite file, such as one of gql import.
func TestSeedFromASingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "films.gqlite")
	source, err := Open(path)
	must(t, err)
	mustQuery(t, source, "CREATE (:Seeded {value: 99})")
	manager := openManager(t, t.TempDir())
	if err := manager.CreateFromArchive("films", path); err == nil {
		t.Error("the database began with a file that is open")
	}
	must(t, source.Close())
	must(t, manager.ValidateSeedArchive(path))
	must(t, manager.CreateFromArchive("films", path))
	films, err := manager.Get("films")
	must(t, err)
	if got := rowsOf(t, films, "MATCH (n:Seeded) RETURN n.value"); fmt.Sprint(got) != "[[99]]" {
		t.Errorf("the database has %v", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the source: %v", err)
	}
}

func TestManagerSetDefaultDatabase(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if message, err := manager.SetDefaultDatabase("analytics"); err != nil || !strings.Contains(message, "analytics") {
		t.Fatalf("set default result=%q err=%v", message, err)
	}
	if got := manager.DefaultName(); got != "analytics" {
		t.Fatalf("default database = %q", got)
	}
	rows := manager.DatabaseStatuses()
	var defaultFound bool
	for _, status := range rows {
		if status.Name == "analytics" {
			defaultFound = status.Default
		}
	}
	if !defaultFound {
		t.Fatalf("SHOW DATABASES did not mark analytics as default: %#v", rows)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatalf("reopen manager: %v", err)
	}
	defer manager.Close()
	if got := manager.DefaultName(); got != "analytics" {
		t.Fatalf("reopened default database = %q", got)
	}
	if _, err := manager.Get(""); err != nil {
		t.Fatalf("empty database selection did not route to persisted default: %v", err)
	}
	if _, err := manager.Get("neo4j"); err != nil {
		t.Fatalf("the previous default database does not run: %v", err)
	}
}

func TestManagerReopensWithStoppedDefaultAndAllowsRecovery(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop("neo4j"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatalf("manager failed to start with a stopped default: %v", err)
	}
	defer manager.Close()
	if got := manager.DefaultName(); got != "neo4j" {
		t.Fatalf("default database name = %q", got)
	}
	if _, err := manager.Get(""); err == nil || !strings.Contains(err.Error(), "'neo4j' is unavailable") {
		t.Fatalf("default route error = %v, want stopped database", err)
	}
	if err := manager.Start("neo4j"); err != nil {
		t.Fatalf("recover stopped default: %v", err)
	}
	if _, err := manager.Get(""); err != nil {
		t.Fatalf("default route after recovery: %v", err)
	}
}

func TestManagerCreateOrReplaceAliasRetargetsAcrossLocalAndRemoteCatalogs(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"analytics", "reporting"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateAliasWithProperties("reports", "analytics", map[string]any{"generation": 1}); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateOrReplaceAliasWithProperties("reports", "reporting", map[string]any{"generation": 2}); err != nil {
		t.Fatalf("replace local alias target: %v", err)
	}
	if _, err := manager.QueryParams("neo4j", `USE reports CREATE (:ReplacementTarget)`, nil); err != nil {
		t.Fatalf("route writes through replacement alias: %v", err)
	}
	for name, want := range map[string]int64{"analytics": 0, "reporting": 1} {
		result, err := manager.QueryParams(name, `MATCH (n:ReplacementTarget) RETURN count(n)`, nil)
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{want}}) {
			t.Fatalf("database %q after local alias replacement = %#v, err=%v; want %d", name, result, err, want)
		}
	}
	if err := manager.CreateOrReplaceRemoteAliasWithOptions("reports", "remote-reporting", "bolt://127.0.0.1:17687", "service", "secret", map[string]any{"ssl_enforced": false}, "25", map[string]any{"generation": 3}); err != nil {
		t.Fatalf("replace local alias with remote alias: %v", err)
	}
	if !manager.IsRemoteAlias("reports") {
		t.Fatal("replacement did not install the remote alias")
	}
	if err := manager.CreateOrReplaceAliasWithProperties("reports", "analytics", nil); err != nil {
		t.Fatalf("replace remote alias with local alias: %v", err)
	}
	if manager.IsRemoteAlias("reports") {
		t.Fatal("replaced remote alias remains in the remote catalog")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if _, err := manager.QueryParams("neo4j", `USE reports CREATE (:ReopenedReplacement)`, nil); err != nil {
		t.Fatalf("reopened alias did not route to its replacement target: %v", err)
	}
	result, err := manager.QueryParams("analytics", `MATCH (n:ReopenedReplacement) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("reopened replacement graph = %#v, err=%v", result, err)
	}
}

func TestManagerRoutingTableUsesAllocationsAndConnectedLocalAddress(t *testing.T) {
	m, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	staleReplicaID, err := m.CreateServer("stale-replica", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.EnableServer(staleReplicaID, nil); err != nil {
		t.Fatal(err)
	}
	placement := cloneTopology(m.topology)
	placement.Replicas["analytics"] = []string{staleReplicaID}
	if err := m.saveTopologyLocked(placement); err != nil {
		t.Fatal(err)
	}
	ttl, servers, err := m.RoutingTable("analytics", "127.0.0.1:7687", "")
	if err != nil {
		t.Fatal(err)
	}
	if ttl != 300 || len(servers) != 3 {
		t.Fatalf("routing table ttl/groups = %d/%#v", ttl, servers)
	}
	wantRoles := []string{"ROUTE", "READ", "WRITE"}
	for index, role := range wantRoles {
		if servers[index]["role"] != role {
			t.Fatalf("routing group %d role = %#v, want %s", index, servers[index]["role"], role)
		}
		addresses, ok := servers[index]["addresses"].([]any)
		if !ok || len(addresses) != 1 || addresses[0] != "127.0.0.1:7687" {
			t.Fatalf("routing group %s addresses = %#v", role, servers[index]["addresses"])
		}
	}
	if err := m.Stop("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.RoutingTable("analytics", "127.0.0.1:7687", ""); err == nil {
		t.Fatal("routing table returned for an offline database")
	}
}

func TestManagerRoutingTableRejectsUnavailableConfiguredPrimary(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	primaryID, err := manager.CreateServer("primary", "bolt://primary.internal:7687")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(primaryID, map[string]any{"allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	replicaID, err := manager.CreateServer("replica", "bolt+s://replica.internal:7687")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(replicaID, map[string]any{"allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	placement := cloneTopology(manager.topology)
	placement.Allocations["analytics"] = primaryID
	placement.Replicas["analytics"] = []string{replicaID}
	if err := manager.saveTopologyLocked(placement); err != nil {
		t.Fatal(err)
	}

	if _, _, err := manager.RoutingTable("analytics", "ignored.client:7687", ""); err == nil || !strings.Contains(err.Error(), "no available enabled Bolt endpoint") {
		t.Fatalf("routing table advertised unavailable primary: %v", err)
	}
}

func TestManagedServerHealthPersistsAcrossReopen(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	serverID, err := manager.CreateServer("stale-replica", "127.0.0.1:1")
	if err != nil {
		manager.Close()
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, nil); err != nil {
		manager.Close()
		t.Fatal(err)
	}
	if err := manager.setManagedServerHealth(serverID, "Unavailable"); err != nil {
		manager.Close()
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, row := range manager.ShowServers().Rows {
		if row[0] == serverID {
			if row[4] != "Unavailable" {
				t.Fatalf("stale server health after reopen = %#v, want Unavailable", row[4])
			}
			return
		}
	}
	t.Fatalf("server %q missing after manager reopen", serverID)
}

func TestManagerDefaultCypherLanguagePersistsAndCanBeOverriddenPerQuery(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("language_test"); err != nil {
		t.Fatal(err)
	}
	query := `RETURN allReduce(acc = 0, value IN [1, 2] | acc + value, true) AS result`
	if _, err := manager.QueryParams("language_test", query, nil); err == nil {
		t.Fatal("CYPHER 25-only expression ran under the implicit CYPHER 5 default")
	}
	if _, err := manager.QueryParams("language_test", `CYPHER 25 `+query, nil); err != nil {
		t.Fatalf("explicit CYPHER 25 override failed: %v", err)
	}
	if err := manager.SetDefaultLanguage("language_test", "Cypher 25"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("language_composite"); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetDefaultLanguage("language_composite", "CYPHER 25"); err != nil {
		t.Fatal(err)
	}
	result, err := manager.QueryParams("language_test", query, nil)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != true {
		t.Fatalf("default CYPHER 25 query = %#v, err=%v", result, err)
	}
	if _, err := manager.QueryParams("language_test", `CYPHER 5 `+query, nil); err == nil {
		t.Fatal("explicit CYPHER 5 failed to override the CYPHER 25 database default")
	}
	compositeResult, err := manager.QueryParams("language_composite", query, nil)
	if err != nil || compositeResult.RowCount() != 1 || compositeResult.Rows[0][0] != true {
		t.Fatalf("composite default CYPHER 25 query = %#v, err=%v", compositeResult, err)
	}
	shown := manager.DatabaseStatuses()
	found := false
	for _, status := range shown {
		if status.Name == "language_test" && status.DefaultLanguage == "CYPHER 25" {
			found = true
		}
	}
	if !found {
		t.Fatalf("SHOW DATABASES omitted the stored default language: %#v", shown)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	result, err = manager.QueryParams("language_test", query, nil)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != true {
		t.Fatalf("reopened default CYPHER 25 query = %#v, err=%v", result, err)
	}
}

func TestManagerDatabaseOptionsPersistAndAppearInShowDatabases(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("option_test"); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetDatabaseOption("option_test", "txLogEnrichment", "DIFF"); err != nil {
		t.Fatal(err)
	}
	managed, err := manager.Get("option_test")
	if err != nil || managed.ChangeCaptureMode() != "DIFF" {
		t.Fatalf("managed file CDC mode = %q, err=%v", managed.ChangeCaptureMode(), err)
	}
	if err := manager.SetDatabaseOption("option_test", "txLogEnrichment", "INVALID"); err == nil {
		t.Fatal("invalid txLogEnrichment value was accepted")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	var options map[string]any
	for _, status := range manager.DatabaseStatuses() {
		if status.Name == "option_test" {
			options = status.Options
		}
	}
	if options["txLogEnrichment"] != "DIFF" {
		t.Fatalf("persisted database options = %#v", options)
	}
	managed, err = manager.Get("option_test")
	if err != nil || managed.ChangeCaptureMode() != "DIFF" {
		t.Fatalf("reopened managed file CDC mode = %q, err=%v", managed.ChangeCaptureMode(), err)
	}
	if err := manager.RemoveDatabaseOption("option_test", "txLogEnrichment"); err != nil {
		t.Fatal(err)
	}
	if managed.ChangeCaptureMode() != "OFF" {
		t.Fatalf("removed database option left CDC mode %q enabled", managed.ChangeCaptureMode())
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, status := range manager.DatabaseStatuses() {
		if status.Name == "option_test" && len(status.Options) != 0 {
			t.Fatalf("removed database option reappeared after restart: %#v", status.Options)
		}
	}
}

func TestManagerTopologyLifecycleAllocationsAndPersistence(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	localRows := manager.ShowServers()
	if localRows.RowCount() != 1 || localRows.Columns[0] != "serverId" || localRows.Rows[0][3] != "Enabled" {
		t.Fatalf("initial SHOW SERVERS = %#v", localRows)
	}
	localID := localRows.Rows[0][0].(string)
	wantSinglePrimaryError := "Could not deallocate server(s) '" + localID + "'. Can't move databases with only one primary: [analytics,neo4j]."
	if _, err := manager.DeallocateServers([]string{localID}, true); err == nil || err.Error() != wantSinglePrimaryError {
		t.Fatalf("single-primary deallocation error = %v", err)
	}
	// Use a reserved loopback port so an unrelated Neo4j daemon cannot make
	// this intentionally unreachable allocation unexpectedly succeed.
	workerID, err := manager.CreateServer("worker", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	workerRows := manager.ShowServers()
	for _, row := range workerRows.Rows {
		if row[1] == "worker" {
			if row[0] != workerID {
				t.Fatalf("created server ID %q differs from SHOW SERVERS %q", workerID, row[0])
			}
			if row[4] != "Unavailable" {
				t.Fatalf("unreachable worker health = %v, want Unavailable", row[4])
			}
		}
	}
	if workerID == "" {
		t.Fatalf("created server missing from SHOW SERVERS: %#v", workerRows.Rows)
	}
	for _, invalid := range []map[string]any{
		{"allowedDatabases": []any{"analytics"}, "deniedDatabases": []any{"system"}},
		{"tags": []any{"zone-a", "zone-a"}},
		{"tags": []any{"zone,a"}},
	} {
		if err := manager.EnableServer(workerID, invalid); err == nil {
			t.Errorf("invalid server options were accepted: %#v", invalid)
		}
		for _, row := range manager.ShowServers().Rows {
			if row[0] == workerID && row[3] != "Free" {
				t.Fatalf("rejected ENABLE SERVER options changed state: %#v", row)
			}
		}
	}
	options := map[string]any{"modeConstraint": "PRIMARY", "allowedDatabases": []any{"analytics"}, "tags": []any{"zone-a"}}
	if err := manager.EnableServer(workerID, options); err != nil {
		t.Fatal(err)
	}
	dryRun, err := manager.ReallocateDatabases(true)
	if err != nil || dryRun.RowCount() != 1 || dryRun.Rows[0][0] != "analytics" || dryRun.Rows[0][3] != "worker" {
		t.Fatalf("reallocation dry run = %#v, err=%v", dryRun, err)
	}
	if got := manager.ShowServers().Rows; len(got) != 2 || len(got[0][5].([]any))+len(got[1][5].([]any)) != 2 {
		t.Fatalf("dry run changed server allocation: %#v", got)
	}
	if _, err := manager.ReallocateDatabases(false); err == nil || !strings.Contains(err.Error(), "ConnectivityError") {
		t.Fatalf("reallocation to unreachable worker = %v", err)
	}
	stagedPlacement := cloneTopology(manager.topology)
	stagedPlacement.Allocations["analytics"] = workerID
	if err := manager.saveTopologyLocked(stagedPlacement); err != nil {
		t.Fatal(err)
	}
	specificDryRun, err := manager.DeallocateDatabaseFromServer(workerID, "analytics", true)
	if err != nil || specificDryRun.RowCount() != 1 || specificDryRun.Rows[0][3] != "local" {
		t.Fatalf("specific deallocation dry run = %#v err=%v", specificDryRun, err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] == workerID && len(row[5].([]any)) != 1 {
			t.Fatalf("specific deallocation dry run changed hosting: %#v", row)
		}
	}
	_, err = manager.DeallocateDatabaseFromServer(workerID, "analytics", false)
	if err == nil || !strings.Contains(err.Error(), "fence source server") || !strings.Contains(err.Error(), "ConnectivityError") {
		t.Fatalf("deallocation without a source connection error = %v", err)
	}
	if manager.topology.Allocations["analytics"] != workerID {
		t.Fatal("failed remote-to-local transfer changed the persisted placement")
	}
	localPlacement := cloneTopology(manager.topology)
	localPlacement.Allocations["analytics"] = localID
	if err := manager.saveTopologyLocked(localPlacement); err != nil {
		t.Fatalf("restore local placement for lifecycle checks: %v", err)
	}
	if err := removeTopologyMove(filepath.Join(manager.root, topologyMoveFile)); err != nil {
		t.Fatalf("clear the failed move journal after the fixture manually restores placement: %v", err)
	}
	if err := manager.RenameServer(workerID, "worker-renamed"); err != nil {
		t.Fatal(err)
	}
	if err := manager.AlterServer(workerID, map[string]any{"address": "localhost:7690"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] != workerID {
			continue
		}
		if row[2] != "localhost:7690" || row[7] != "NONE" ||
			!reflect.DeepEqual(row[6], []any{}) || !reflect.DeepEqual(row[8], []any{}) {
			t.Fatalf("ALTER SERVER did not replace omitted options with defaults: %#v", row)
		}
	}
	if err := manager.AlterServer(workerID, map[string]any{"modeConstraint": "PRIMARY", "allowedDatabases": []any{"analytics"}, "tags": []any{"zone-a", "blue"}}); err != nil {
		t.Fatalf("restore complete server options: %v", err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] == workerID && (row[7] != "PRIMARY" || !reflect.DeepEqual(row[6], []any{"blue", "zone-a"}) || !reflect.DeepEqual(row[8], []any{"analytics"})) {
			t.Fatalf("ALTER SERVER full option replacement = %#v", row)
		}
	}
	if _, err := manager.DeallocateServers([]string{workerID}, false); err != nil {
		t.Fatal(err)
	}
	if err := manager.DropServer(workerID); err != nil {
		t.Fatal(err)
	}
	cordonedID, err := manager.CreateServer("cordoned", "localhost:7689")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(cordonedID, options); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ReallocateDatabases(false); err == nil || !strings.Contains(err.Error(), "ConnectivityError") {
		t.Fatalf("reallocation to unavailable servers = %v", err)
	}
	stagedPlacement = cloneTopology(manager.topology)
	stagedPlacement.Allocations["analytics"] = cordonedID
	if err := manager.saveTopologyLocked(stagedPlacement); err != nil {
		t.Fatal(err)
	}
	if err := manager.CordonServer(cordonedID); err != nil {
		t.Fatal(err)
	}
	cordonedRows := manager.ShowServers()
	for _, row := range cordonedRows.Rows {
		if row[0] == cordonedID && (row[3] != "Cordoned" || len(row[5].([]any)) != 1) {
			t.Fatalf("cordoned server state/hosting = %#v", row)
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	rows := manager.ShowServers()
	if rows.RowCount() != 3 {
		t.Fatalf("persisted SHOW SERVERS rows = %#v", rows.Rows)
	}
	states := map[string]string{}
	for _, row := range rows.Rows {
		states[row[1].(string)] = row[3].(string)
		if row[1] == "worker-renamed" && (row[2] != "localhost:7690" || row[7] != "PRIMARY" ||
			!reflect.DeepEqual(row[6], []any{"blue", "zone-a"}) || !reflect.DeepEqual(row[8], []any{"analytics"})) {
			t.Fatalf("replacement ALTER SERVER options did not survive reopen: %#v", row)
		}
	}
	if states["local"] != "Enabled" || states["worker-renamed"] != "Dropped" || states["cordoned"] != "Cordoned" {
		t.Fatalf("server states after reopen = %#v (local ID %s)", states, localID)
	}
	if err := manager.UncordonServer(cordonedID); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] == cordonedID && (row[3] != "Enabled" || len(row[5].([]any)) != 1) {
			t.Fatalf("uncordon changed server state or existing allocation: %#v", row)
		}
	}
}

func TestUniqueTopologyStringsSortsAndDeduplicates(t *testing.T) {
	if got := uniqueTopologyStrings(nil); len(got) != 0 {
		t.Fatalf("unique empty topology strings = %#v", got)
	}
	if got := uniqueTopologyStrings([]string{"only"}); !reflect.DeepEqual(got, []string{"only"}) {
		t.Fatalf("unique singleton topology strings = %#v", got)
	}
	got := uniqueTopologyStrings([]string{"zeta", "alpha", "zeta", "beta"})
	if want := []string{"alpha", "beta", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unique topology strings = %#v, want %#v", got, want)
	}
}

func TestAutomaticEnableFreeServersPersistsAndAppliesToNewServers(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateServer("manual", "localhost:7690"); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "manual" && row[3] != "Free" {
			t.Fatalf("default server state = %#v, want Free", row)
		}
	}
	if err := manager.SetAutomaticallyEnableFreeServers(true); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateServer("automatic", "localhost:7691"); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "automatic" && row[3] != "Enabled" {
			t.Fatalf("automatically enabled server state = %#v, want Enabled", row)
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if _, err := manager.CreateServer("automatic-after-reopen", "localhost:7692"); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "automatic-after-reopen" && row[3] != "Enabled" {
			t.Fatalf("persisted automatic-enable setting was not applied: %#v", row)
		}
	}
	if err := manager.SetAutomaticallyEnableFreeServers(false); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateServer("manual-after-reopen", "localhost:7693"); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "manual-after-reopen" && row[3] != "Free" {
			t.Fatalf("disabled automatic-enable setting was not applied: %#v", row)
		}
	}
}

func TestReallocateNumberOfDatabasesHonorsLimitAndDryRun(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"analytics", "inventory", "reporting"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	serverID, err := manager.CreateServer("worker", "localhost:7690")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, nil); err != nil {
		t.Fatal(err)
	}
	before := manager.ShowServers()
	limited, err := manager.ReallocateNumberOfDatabases(1, true)
	if err != nil || limited.RowCount() != 1 {
		t.Fatalf("limited dry-run = %#v, err=%v; want one proposed move", limited, err)
	}
	full, err := manager.ReallocateDatabases(true)
	if err != nil || full.RowCount() != 2 {
		t.Fatalf("full dry-run = %#v, err=%v; want two proposed moves", full, err)
	}
	after := manager.ShowServers()
	if !reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("dry-run mutated server placements: before=%#v after=%#v", before.Rows, after.Rows)
	}
	if _, err := manager.ReallocateNumberOfDatabases(0, true); err == nil {
		t.Fatal("zero reallocation count was accepted")
	}
}

func TestDeallocateNumberOfDatabasesLimitsDryRunWithoutChangingServerState(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"analytics", "inventory", "reporting"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	workerID, err := manager.CreateServer("worker", "localhost:7690")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(workerID, nil); err != nil {
		t.Fatal(err)
	}
	localID := ""
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "local" {
			localID = row[0].(string)
		}
	}
	if localID == "" {
		t.Fatal("local server missing")
	}
	before := manager.ShowServers()
	limited, err := manager.DeallocateNumberOfDatabases(localID, 2, true)
	if err != nil || limited.RowCount() != 2 {
		t.Fatalf("two-database dry run = %#v err=%v; want exactly two proposed moves", limited, err)
	}
	after := manager.ShowServers()
	if !reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("dry-run changed allocations or server lifecycle: before=%#v after=%#v", before.Rows, after.Rows)
	}
	if _, err := manager.DeallocateNumberOfDatabases(localID, 0, true); err == nil {
		t.Fatal("zero deallocation count was accepted")
	}
}

func TestServerDatabaseNamePatternsAreValidatedAndApplied(t *testing.T) {
	for _, test := range []struct {
		pattern, database string
		want              bool
	}{
		{"tenant-?", "tenant-a", true},
		{"tenant-?", "tenant-aa", false},
		{"tenant-*", "tenant-a-archive", true},
		{"tenant-*?", "tenant-a", true},
		{"tenant-*?", "tenant-", false},
		{"ANALYTICS", "analytics", true},
		{"*", "system", true},
	} {
		if got := databaseNamePatternMatches(test.pattern, test.database); got != test.want {
			t.Errorf("databaseNamePatternMatches(%q, %q) = %v, want %v", test.pattern, test.database, got, test.want)
		}
	}
	if allocationOptionsEligible(ManagedServer{State: "Enabled", AllowedDatabases: []string{"tenant-?"}}, "tenant-aa") {
		t.Fatal("single-character wildcard allowed a multi-character suffix")
	}
	if !allocationOptionsEligible(ManagedServer{State: "Enabled", AllowedDatabases: []string{"tenant-*"}}, "tenant-archive") {
		t.Fatal("prefix wildcard did not allow a matching database")
	}
	if allocationOptionsEligible(ManagedServer{State: "Enabled", DeniedDatabases: []string{"tenant-*"}}, "tenant-archive") {
		t.Fatal("denied database pattern did not block a matching database")
	}
	for _, options := range []map[string]any{
		{"allowedDatabases": []any{"bad/name"}},
		{"deniedDatabases": []any{strings.Repeat("a", 64)}},
	} {
		server := ManagedServer{}
		if err := applyServerOptions(&server, options); err == nil {
			t.Errorf("invalid database-name pattern accepted: %#v", options)
		}
	}
}

func TestLocalAllocationConnectionFailureLeavesVectorSourceUnchanged(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person {name: "Ada", embedding: [0.25, 0.75]})`); err != nil {
		t.Fatal(err)
	}
	serverID, err := manager.CreateServer("worker", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateDatabaseFromServer("local", "analytics", false); err == nil || !strings.Contains(err.Error(), "ConnectivityError") {
		t.Fatalf("allocation connection error = %v", err)
	}
	if manager.IsRemoteAlias("analytics") {
		t.Fatal("failed allocation changed the database placement")
	}
	local, err := manager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	result, err := local.Query(`MATCH (n:Person) RETURN n.name, n.embedding`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada", []any{0.25, 0.75}}}) {
		t.Fatalf("failed allocation changed source graph: %#v, err=%v", result, err)
	}
	if local.ReadOnly() {
		t.Fatal("failed allocation left the source fenced read-only")
	}
	if _, err := local.Query(`CREATE (:StillWritableAfterFailedMove)`); err != nil {
		t.Fatalf("failed allocation did not restore source writes: %v", err)
	}
}

func TestManagerDeallocateDatabaseFromServersDryRunAndRejectsUnreachableSource(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachableAddress := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	var remoteSourceID string
	for _, name := range []string{"server-a", "server-b"} {
		serverID, err := manager.CreateServer(name, unreachableAddress)
		if err != nil {
			t.Fatal(err)
		}
		if name == "server-a" {
			remoteSourceID = serverID
		}
		if err := manager.EnableServer(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	stagedPlacement := cloneTopology(manager.topology)
	stagedPlacement.Allocations["analytics"] = remoteSourceID
	if err := manager.saveTopologyLocked(stagedPlacement); err != nil {
		t.Fatal(err)
	}
	rows := manager.ShowServers().Rows
	var source string
	localID := ""
	var allNames []string
	for _, row := range rows {
		name := row[1].(string)
		allNames = append(allNames, name)
		if name == "local" {
			localID = row[0].(string)
		}
		for _, database := range row[5].([]any) {
			if database == "analytics" {
				source = name
			}
		}
	}
	if source == "" || len(allNames) != 3 {
		t.Fatalf("expected three servers and one analytics placement; servers=%#v", rows)
	}
	if source == "local" {
		if _, err := manager.DeallocateDatabaseFromServer(localID, "analytics", false); err != nil {
			t.Fatalf("seed remote placement before multi-server move: %v", err)
		}
		rows = manager.ShowServers().Rows
		source = ""
		for _, row := range rows {
			for _, database := range row[5].([]any) {
				if database == "analytics" {
					source = row[1].(string)
				}
			}
		}
	}
	selected := []string{source}
	for _, name := range allNames {
		if name != source {
			selected = append(selected, name)
			break
		}
	}
	proposed, err := manager.DeallocateDatabaseFromServers(selected, "analytics", true)
	if err != nil || proposed.RowCount() != 1 || proposed.Rows[0][1] != source {
		t.Fatalf("multi-server deallocation dry run = %#v err=%v", proposed, err)
	}
	for _, row := range manager.ShowServers().Rows {
		for _, database := range row[5].([]any) {
			if database == "analytics" && row[1] != source {
				t.Fatalf("multi-server dry run moved analytics: %#v", row)
			}
		}
	}
	_, err = manager.DeallocateDatabaseFromServers(selected, "analytics", false)
	if err == nil || !strings.Contains(err.Error(), "fence source server") || !strings.Contains(err.Error(), "ConnectivityError") {
		t.Fatalf("multi-server move without source connectivity error = %v", err)
	}
	for _, row := range manager.ShowServers().Rows {
		for _, database := range row[5].([]any) {
			if database == "analytics" && row[1] != source {
				t.Fatalf("failed multi-server move changed analytics placement: %#v", row)
			}
		}
	}
}

func TestDeallocateDatabaseFromServersDoesNotPromoteExistingReplica(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	serverIDs := make(map[string]string)
	for _, name := range []string{"primary-source", "existing-replica", "replacement"} {
		id, err := manager.CreateServer(name, "localhost:7688")
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.EnableServer(id, nil); err != nil {
			t.Fatal(err)
		}
		serverIDs[name] = id
	}
	localID := ""
	for _, server := range manager.topology.Servers {
		if server.Local {
			localID = server.ID
			break
		}
	}
	if localID == "" {
		t.Fatal("local server is missing from topology")
	}
	placement := cloneTopology(manager.topology)
	placement.Allocations["analytics"] = serverIDs["primary-source"]
	placement.Replicas["analytics"] = []string{serverIDs["existing-replica"]}
	if err := manager.saveTopologyLocked(placement); err != nil {
		t.Fatal(err)
	}

	result, err := manager.DeallocateDatabaseFromServers([]string{localID, serverIDs["primary-source"]}, "analytics", true)
	if err != nil || result.RowCount() != 1 || result.Rows[0][3] != "replacement" {
		t.Fatalf("deallocation selected an existing secondary as the new primary: result=%#v err=%v", result, err)
	}
}

func TestShowDatabasesReportsRemoteAllocationAddress(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	const address = "worker.internal:7687"
	workerID, err := manager.CreateServer("worker", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(workerID, map[string]any{"allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	placement := cloneTopology(manager.topology)
	placement.Allocations["analytics"] = workerID
	if err := manager.saveTopologyLocked(placement); err != nil {
		t.Fatal(err)
	}

	for _, status := range manager.DatabaseStatuses() {
		if status.Name != "analytics" {
			continue
		}
		if status.Address != address || status.ServerID != workerID || status.Role != "primary" || !status.Writer || status.RequestedStatus != "online" || status.CurrentStatus != "online" {
			t.Fatalf("SHOW DATABASES did not reflect the remote primary allocation: %#v", status)
		}
		return
	}
	t.Fatal("SHOW DATABASES omitted the remotely allocated database")
}

func TestRemoteAdminFailureKeepsLocalDatabaseOnline(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	serverID, err := manager.CreateServer("unreachable", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{"allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	placement := cloneTopology(manager.topology)
	placement.Allocations["analytics"] = serverID
	if err := manager.saveTopologyLocked(placement); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop("analytics"); err == nil {
		t.Fatal("STOP DATABASE succeeded without reaching its allocated primary")
	}
	if _, err := manager.Get("analytics"); err != nil {
		t.Fatalf("failed remote STOP took the local routing database offline: %v", err)
	}
	if err := manager.SetAccess("analytics", true); err == nil {
		t.Fatal("ALTER DATABASE SET ACCESS succeeded without reaching its allocated primary")
	}
	database, err := manager.Get("analytics")
	if err != nil || database.ReadOnly() {
		t.Fatalf("failed remote access-mode change mutated local catalog: database=%v err=%v", database, err)
	}
}

func TestAllocationDoesNotSelectManagedServerWithoutUsableBoltAddress(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	localID := manager.ShowServers().Rows[0][0].(string)
	for index, address := range []string{"", "https://worker.internal:7687"} {
		name := fmt.Sprintf("worker-%d", index)
		serverID, err := manager.CreateServer(name, address)
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.EnableServer(serverID, map[string]any{"allowedDatabases": []any{"analytics"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.DeallocateDatabaseFromServer(localID, "analytics", true); err == nil {
			t.Fatalf("deallocation selected server %q with unusable Bolt address %q", name, address)
		}
	}
	if _, err := manager.ReallocateDatabases(false); err != nil {
		t.Fatalf("reallocation with local fallback: %v", err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "local" && !reflect.DeepEqual(row[5], []any{"analytics", "neo4j"}) {
			t.Fatalf("invalid-address server received a placement: %#v", row)
		}
	}

	if err := manager.AlterServer("worker-0", map[string]any{"address": "bolt://worker.internal:7687"}); err != nil {
		t.Fatal(err)
	}
	placement, err := manager.DeallocateDatabaseFromServer(localID, "analytics", true)
	if err != nil || placement.RowCount() != 1 || placement.Rows[0][3] != "worker-0" {
		t.Fatalf("eligible Bolt server was not proposed after fixing its address: %#v err=%v", placement, err)
	}
}

func TestManagerUseClauseRoutesByIdentifierParameterAndAlias(t *testing.T) {
	m, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateAlias("reporting", "analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.QueryParams("neo4j", `CREATE (:OnlyDefault)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.QueryParams("neo4j", `USE analytics CREATE (:OnlyAnalytics)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.QueryParams("neo4j", `USE $database CREATE (:ThroughAlias)`, map[string]any{"database": "reporting"}); err != nil {
		t.Fatal(err)
	}
	created, err := m.QueryParams("neo4j", `CYPHER 25 USE analytics CREATE (n:ElementRoute {kind: "analytics"}) RETURN elementId(n), db.nameFromElementId(elementId(n))`, nil)
	if err != nil || created.RowCount() != 1 || created.Rows[0][1] != "analytics" {
		t.Fatalf("create element id for graph routing: %#v, %v", created, err)
	}
	if _, err := m.QueryParams("neo4j", `CREATE (:ElementRoute {kind: "default"})`, nil); err != nil {
		t.Fatal(err)
	}
	routed, err := m.QueryParams("neo4j", `USE graph.byElementId($id) MATCH (n:ElementRoute {kind: "analytics"}) RETURN count(n)`, map[string]any{"id": created.Rows[0][0]})
	if err != nil || routed.RowCount() != 1 || routed.Rows[0][0] != int64(1) {
		t.Fatalf("graph.byElementId routing = %#v, %v; want analytics count 1", routed, err)
	}
	correlated, err := m.QueryParams("neo4j", `UNWIND [{id: $id}] AS route CALL (route) { USE graph.byElementId(route.id) MATCH (n:ElementRoute {kind: "analytics"}) RETURN n.kind AS kind } RETURN kind`, map[string]any{"id": created.Rows[0][0]})
	if err != nil || !reflect.DeepEqual(correlated.Rows, [][]any{{"analytics"}}) {
		t.Fatalf("correlated graph.byElementId routing = %#v, %v", correlated, err)
	}
	for _, tc := range []struct {
		selected string
		query    string
		want     int64
	}{
		{"neo4j", `MATCH (n:OnlyDefault) RETURN count(n)`, 1},
		{"neo4j", `MATCH (n:OnlyAnalytics) RETURN count(n)`, 0},
		{"analytics", `MATCH (n:OnlyAnalytics) RETURN count(n)`, 1},
		{"analytics", `MATCH (n:ThroughAlias) RETURN count(n)`, 1},
		{"analytics", `MATCH (n:ElementRoute) RETURN count(n)`, 1},
	} {
		result, err := m.QueryParams(tc.selected, tc.query, nil)
		if err != nil {
			t.Fatalf("query %q on %q: %v", tc.query, tc.selected, err)
		}
		if result.RowCount() != 1 || result.Rows[0][0] != tc.want {
			t.Fatalf("query %q on %q = %#v, want count %d", tc.query, tc.selected, result.Rows, tc.want)
		}
	}
	info, err := m.QueryParams("analytics", `CALL db.info()`, nil)
	if err != nil || info.RowCount() != 1 || info.Rows[0][1] != "analytics" {
		t.Fatalf("USE query database context = %#v, %v; want analytics", info, err)
	}
	if _, err := m.QueryParams("neo4j", `USE missing RETURN 1`, nil); err == nil {
		t.Fatal("USE silently accepted a nonexistent database")
	}
	if _, err := m.QueryParams("neo4j", `RETURN 1 USE analytics`, nil); err == nil {
		t.Fatal("USE after another clause was accepted")
	}
}

func TestCompositeGraphPropertiesByNamePersistAndRespectVisibility(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	properties := map[string]any{"number": int64(3), "tags": []any{"A", "B"}, "nested": map[string]any{"enabled": true}}
	if err := manager.CreateCompositeAliasWithProperties("federated.reports", "analytics", properties); err != nil {
		t.Fatal(err)
	}
	result, err := manager.QueryParams("federated", `UNWIND graph.names() AS name RETURN graph.propertiesByName(name)`, nil)
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], properties) {
		t.Fatalf("graph.propertiesByName() = %#v, err=%v", result, err)
	}
	missing, err := manager.QueryParams("federated", `RETURN graph.propertiesByName("federated.missing")`, nil)
	if err != nil || missing.RowCount() != 1 || missing.Rows[0][0] != nil {
		t.Fatalf("invisible graph properties = %#v, err=%v; want null", missing, err)
	}
	shown := manager.ShowAliases()
	if shown.RowCount() != 1 || !reflect.DeepEqual(shown.Rows[0][9], properties) {
		t.Fatalf("SHOW ALIASES properties = %#v", shown.Rows)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	result, err = manager.QueryParams("federated", `RETURN graph.propertiesByName("federated.reports")`, nil)
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], properties) {
		t.Fatalf("reopened graph properties = %#v, err=%v", result, err)
	}
}

func TestManagerCompositeLocalAliasRoutesAndPersists(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.QueryParams("analytics", `CREATE (:Report {name: "monthly"})`, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateAlias("federated.reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	if got := m.CanonicalName("federated.reports"); got != "analytics" {
		t.Fatalf("composite alias resolves to %q", got)
	}
	result, err := m.QueryParams("neo4j", `USE federated.reports MATCH (r:Report) RETURN r.name`, nil)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != "monthly" {
		t.Fatalf("composite constituent query = %#v, %v", result, err)
	}
	if err := m.DropComposite("federated", false); err == nil {
		t.Fatal("dropped composite with aliases without CASCADE ALIASES")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	result, err = m.QueryParams("neo4j", `USE federated.reports MATCH (r:Report) RETURN r.name`, nil)
	if err != nil || result.RowCount() != 1 {
		t.Fatalf("reopened composite route = %#v, %v", result, err)
	}
	if err := m.DropComposite("federated", true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("federated.reports"); err == nil {
		t.Fatal("composite alias still resolved after cascade")
	}
}

func TestManagerAlterLocalAndCompositeAliasesPersists(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	initialProperties := map[string]any{"scope": "local"}
	if err := manager.CreateAliasWithProperties("reports", "first", initialProperties); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateCompositeAliasWithProperties("federated.reports", "first", map[string]any{"version": int64(1)}); err != nil {
		t.Fatal(err)
	}
	target := "second"
	properties := map[string]any{"version": int64(2)}
	if err := manager.AlterAlias("reports", &target, nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.AlterAlias("federated.reports", &target, nil, nil, nil, &properties, nil, nil); err != nil {
		t.Fatal(err)
	}
	if manager.CanonicalName("reports") != target || manager.CanonicalName("federated.reports") != target {
		t.Fatalf("altered targets: local=%q composite=%q", manager.CanonicalName("reports"), manager.CanonicalName("federated.reports"))
	}
	shown := manager.ShowAliases()
	if shown.RowCount() != 2 {
		t.Fatalf("SHOW ALIASES = %#v", shown.Rows)
	}
	for _, row := range shown.Rows {
		if row[0] == "reports" && !reflect.DeepEqual(row[9], initialProperties) {
			t.Fatalf("created local alias properties = %#v", row[9])
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if manager.CanonicalName("reports") != target || manager.CanonicalName("federated.reports") != target {
		t.Fatal("altered alias targets did not survive reopen")
	}
	shown = manager.ShowAliases()
	for _, row := range shown.Rows {
		if row[0] == "reports" && !reflect.DeepEqual(row[9], initialProperties) {
			t.Fatalf("local alias properties after reopen = %#v", row[9])
		}
		if row[0] == "federated.reports" && !reflect.DeepEqual(row[9], properties) {
			t.Fatalf("composite alias properties after reopen = %#v", row[9])
		}
	}
	if err := manager.DropAlias("reports"); err != nil {
		t.Fatal(err)
	}
	for _, row := range manager.ShowAliases().Rows {
		if row[0] == "reports" {
			t.Fatal("dropped local alias remains visible")
		}
	}
}

func TestManagerAlterRemoteAliasCredentialsArePersistedEncrypted(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAliasWithOptions("remote", "neo4j", "bolt://127.0.0.1:7687", "alice", "old-secret", map[string]any{"ssl_enforced": false}, "", nil); err != nil {
		t.Fatal(err)
	}
	newURI := "bolt://127.0.0.1:17687"
	if err := manager.AlterAlias("remote", nil, &newURI, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	intermediate, ok, err := manager.getRemoteAlias("remote")
	if err != nil || !ok || string(intermediate.Password) != "old-secret" {
		t.Fatalf("partial remote alias alteration lost the existing credential: %#v ok=%v err=%v", intermediate, ok, err)
	}
	uri, username := newURI, "bob"
	passwordValue := []byte("new-secret")
	propertiesValue := map[string]any{"region": "west"}
	driver := map[string]any{"ssl_enforced": false, "connection_timeout": int64(time.Minute), "connection_pool_max_size": int64(10), "logging_level": "DEBUG"}
	language := "25"
	if err := manager.AlterAlias("remote", nil, &uri, &username, &passwordValue, &propertiesValue, &driver, &language); err != nil {
		t.Fatal(err)
	}
	alias, ok, err := manager.getRemoteAlias("remote")
	if err != nil || !ok || alias.URI != uri || alias.Username != username || string(alias.Password) != string(passwordValue) || alias.DefaultLanguage != "25" || !reflect.DeepEqual(alias.Driver, driver) {
		t.Fatalf("altered remote alias = %#v, ok=%v err=%v", alias, ok, err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, remoteAliasesFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "new-secret") || strings.Contains(string(data), "old-secret") {
		t.Fatal("remote alias catalog contains plaintext credentials")
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	alias, ok, err = manager.getRemoteAlias("remote")
	if err != nil || !ok || alias.URI != uri || alias.Username != username || string(alias.Password) != string(passwordValue) || alias.DefaultLanguage != "25" || !reflect.DeepEqual(alias.Driver, driver) || !reflect.DeepEqual(alias.Properties, propertiesValue) {
		t.Fatalf("reopened altered remote alias = %#v, ok=%v err=%v", alias, ok, err)
	}
}

func TestRemoteAliasSSLIsEnforcedByDefault(t *testing.T) {
	for _, test := range []struct {
		name    string
		uri     string
		driver  map[string]any
		wantErr bool
	}{
		{name: "plain URI defaults to enforced", uri: "bolt://db.example:7687", wantErr: true},
		{name: "explicit false permits plain URI", uri: "bolt://db.example:7687", driver: map[string]any{"ssl_enforced": false}},
		{name: "secure URI uses default", uri: "neo4j+s://db.example:7687"},
		{name: "secure URI permits explicit true", uri: "neo4j+ssc://db.example:7687", driver: map[string]any{"ssl_enforced": true}},
		{name: "negative max lifetime means unlimited", uri: "neo4j+s://db.example:7687", driver: map[string]any{"connection_max_lifetime": int64(-time.Second)}},
		{name: "negative acquisition timeout means unlimited", uri: "neo4j+s://db.example:7687", driver: map[string]any{"connection_pool_acquisition_timeout": int64(-time.Second)}},
		{name: "negative pool size means unlimited", uri: "neo4j+s://db.example:7687", driver: map[string]any{"connection_pool_max_size": int64(-1)}},
		{name: "negative connect timeout remains invalid", uri: "neo4j+s://db.example:7687", driver: map[string]any{"connection_timeout": int64(-time.Second)}, wantErr: true},
		{name: "zero pool size remains invalid", uri: "neo4j+s://db.example:7687", driver: map[string]any{"connection_pool_max_size": int64(0)}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateRemoteDriver(test.uri, test.driver)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateRemoteDriver(%q, %#v) error = %v, wantErr %v", test.uri, test.driver, err, test.wantErr)
			}
		})
	}
}

func TestValidateRemoteDriverSettings(t *testing.T) {
	valid := []map[string]any{
		{"connection_timeout": int64(0)},
		{"connection_max_lifetime": int64(-time.Second)},
		{"connection_pool_acquisition_timeout": int64(-time.Second)},
		{"connection_pool_idle_test": int64(0)},
		{"connection_pool_max_size": int64(-1)},
		{"logging_level": "NONE"},
	}
	for _, driver := range valid {
		if _, err := validateRemoteDriver("neo4j+s://db.example:7687", driver); err != nil {
			t.Errorf("valid driver settings %#v rejected: %v", driver, err)
		}
	}
	invalid := []map[string]any{
		{"ssl_enforced": "true"},
		{"connection_timeout": "PT1S"},
		{"connection_timeout": int64(-1)},
		{"connection_max_lifetime": "PT1S"},
		{"connection_pool_acquisition_timeout": false},
		{"connection_pool_idle_test": int64(-1)},
		{"connection_pool_max_size": int64(0)},
		{"logging_level": 1},
		{"logging_level": "TRACE"},
		{"unrecognized": true},
	}
	for _, driver := range invalid {
		if _, err := validateRemoteDriver("neo4j+s://db.example:7687", driver); err == nil {
			t.Errorf("invalid driver settings %#v accepted", driver)
		}
	}
	if _, err := validateRemoteDriver("bolt://db.example:7687", map[string]any{"ssl_enforced": true}); err == nil {
		t.Fatal("explicit SSL enforcement accepted a plaintext URI")
	}
}

func TestManagerRoutesCorrelatedReadOnlySubqueriesToCompositeConstituents(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("archive"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("archive", `CREATE (:Entry {key: 1, value: "one"}), (:Entry {key: 2, value: "two"})`, nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("federated.archive", "archive"); err != nil {
		t.Fatal(err)
	}

	result, err := manager.QueryParams("neo4j", `UNWIND [2, 1] AS wanted CALL (wanted) { USE federated.archive MATCH (e:Entry) WHERE e.key = wanted RETURN e.value AS value } RETURN value`, nil)
	if err != nil {
		t.Fatalf("correlated composite subquery: %v", err)
	}
	if result.RowCount() != 2 || result.Rows[0][0] != "two" || result.Rows[1][0] != "one" {
		t.Fatalf("correlated composite subquery rows = %#v", result.Rows)
	}
}

func TestManagerRoutesUnionPartsToDifferentCompositeConstituents(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, database := range []string{"archive", "upcoming"} {
		if err := manager.Create(database); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	for _, database := range []string{"archive", "upcoming"} {
		if err := manager.CreateAlias("federated."+database, database); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.QueryParams("archive", `CREATE (:FederatedValue {value: "shared"}), (:FederatedValue {value: "archive"})`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("upcoming", `CREATE (:FederatedValue {value: "shared"}), (:FederatedValue {value: "upcoming"})`, nil); err != nil {
		t.Fatal(err)
	}

	query := `USE federated.archive MATCH (n:FederatedValue) RETURN n.value AS value
UNION ALL
USE federated.upcoming MATCH (n:FederatedValue) RETURN n.value AS value`
	allRows, err := manager.QueryParams("neo4j", query, nil)
	if err != nil {
		t.Fatalf("cross-constituent UNION ALL: %v", err)
	}
	if allRows.RowCount() != 4 || len(allRows.RawRows) != 4 {
		t.Fatalf("cross-constituent UNION ALL rows/raw rows = %d/%d: %#v", allRows.RowCount(), len(allRows.RawRows), allRows.Rows)
	}

	distinct, err := manager.QueryParams("neo4j", strings.Replace(query, "UNION ALL", "UNION", 1), nil)
	if err != nil {
		t.Fatalf("cross-constituent UNION: %v", err)
	}
	if distinct.RowCount() != 3 || len(distinct.RawRows) != 3 {
		t.Fatalf("cross-constituent UNION distinct rows/raw rows = %d/%d: %#v", distinct.RowCount(), len(distinct.RawRows), distinct.Rows)
	}
	seen := map[string]bool{}
	for _, row := range distinct.Rows {
		seen[row[0].(string)] = true
	}
	if !seen["shared"] || !seen["archive"] || !seen["upcoming"] {
		t.Fatalf("cross-constituent UNION values = %#v", distinct.Rows)
	}

	grouped, err := manager.QueryParams("neo4j", `CYPHER 25 { USE federated.archive RETURN "archive" AS value UNION DISTINCT USE federated.upcoming RETURN "upcoming" AS value } UNION ALL USE federated.archive RETURN "archive" AS value`, nil)
	if err != nil {
		t.Fatalf("grouped cross-constituent UNION: %v", err)
	}
	if want := [][]any{{"archive"}, {"upcoming"}, {"archive"}}; !reflect.DeepEqual(grouped.Rows, want) {
		t.Fatalf("grouped cross-constituent UNION rows = %#v, want %#v", grouped.Rows, want)
	}
	explainedGrouped, err := manager.QueryParams("neo4j", "EXPLAIN "+`CYPHER 25 { USE federated.archive RETURN "archive" AS value UNION DISTINCT USE federated.upcoming RETURN "upcoming" AS value } UNION ALL USE federated.archive RETURN "archive" AS value`, nil)
	if err != nil || explainedGrouped.Plan == nil || explainedGrouped.Plan["operatorType"] != "UnionAll" {
		t.Fatalf("EXPLAIN grouped cross-constituent UNION = %#v, err=%v", explainedGrouped, err)
	}
	groupedChildren, _ := explainedGrouped.Plan["children"].([]any)
	if len(groupedChildren) != 2 {
		t.Fatalf("grouped cross-constituent UNION plan children = %#v", groupedChildren)
	}
	innerPlan, _ := groupedChildren[0].(map[string]any)
	if innerPlan["operatorType"] != "Union" {
		t.Fatalf("grouped cross-constituent inner plan = %#v, want Union", innerPlan)
	}
	groupedProfile, err := manager.QueryParams("neo4j", "PROFILE "+`CYPHER 25 { USE federated.archive RETURN "archive" AS value UNION DISTINCT USE federated.upcoming RETURN "upcoming" AS value } UNION ALL USE federated.archive RETURN "archive" AS value`, nil)
	if err != nil || groupedProfile.Profile == nil || groupedProfile.Profile["operatorType"] != "UnionAll" || groupedProfile.RowCount() != 3 {
		t.Fatalf("PROFILE grouped cross-constituent UNION = %#v, err=%v", groupedProfile, err)
	}

	explained, err := manager.QueryParams("neo4j", "EXPLAIN "+query, nil)
	if err != nil {
		t.Fatalf("EXPLAIN cross-constituent UNION: %v", err)
	}
	if explained.RowCount() != 0 || explained.Plan == nil || explained.Plan["operatorType"] != "UnionAll" {
		t.Fatalf("EXPLAIN cross-constituent UNION result = %#v", explained)
	}
	if children, ok := explained.Plan["children"].([]any); !ok || len(children) != 2 {
		t.Fatalf("EXPLAIN cross-constituent UNION children = %#v", explained.Plan["children"])
	}
	explainedWrites, err := manager.QueryParams("neo4j", `EXPLAIN USE federated.archive CREATE (:NeverExplain {id: 1}) RETURN 1 AS value UNION USE federated.upcoming CREATE (:NeverExplain {id: 2}) RETURN 2 AS value`, nil)
	if err != nil || explainedWrites.Plan == nil || explainedWrites.Plan["operatorType"] != "Union" {
		t.Fatalf("EXPLAIN cross-constituent write UNION plan=%#v err=%v", explainedWrites, err)
	}
	for _, database := range []string{"archive", "upcoming"} {
		db, err := manager.Get(database)
		if err != nil || db.GraphSnapshot().NodeCount() != 2 {
			t.Fatalf("EXPLAIN executed a write in %s: nodes=%v err=%v", database, db, err)
		}
	}

	profiled, err := manager.QueryParams("neo4j", "PROFILE "+query, nil)
	if err != nil {
		t.Fatalf("PROFILE cross-constituent UNION: %v", err)
	}
	if profiled.RowCount() != 4 || profiled.Profile == nil || profiled.Profile["operatorType"] != "UnionAll" || profiled.Profile["rows"] != int64(4) {
		t.Fatalf("PROFILE cross-constituent UNION result = %#v", profiled)
	}
	if children, ok := profiled.Profile["children"].([]any); !ok || len(children) != 2 {
		t.Fatalf("PROFILE cross-constituent UNION children = %#v", profiled.Profile["children"])
	}
	if _, err := manager.QueryParams("neo4j", `USE federated.archive CREATE (:NotAtomic {value: 1}) RETURN 1 AS value UNION USE federated.upcoming CREATE (:NotAtomic {value: 2}) RETURN 2 AS value`, nil); err == nil || !strings.Contains(err.Error(), "cannot contain writes") {
		t.Fatalf("cross-constituent write UNION error = %v", err)
	}
}

func TestManagerRoutesNonTransactionalWritesToCompositeConstituents(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("archive"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("federated.archive", "archive"); err != nil {
		t.Fatal(err)
	}
	result, err := manager.QueryParams("neo4j", `UNWIND [3, 1, 2] AS n CALL (n) { USE federated.archive CREATE (:ImmediateRoute {value: n}) RETURN n AS written } RETURN written ORDER BY written`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}, {int64(2)}, {int64(3)}}) {
		t.Fatalf("non-transactional local composite write rows=%#v err=%v", result, err)
	}
	archive, err := manager.Get("archive")
	if err != nil {
		t.Fatal(err)
	}
	created, err := archive.Query(`MATCH (n:ImmediateRoute) RETURN n.value ORDER BY n.value`)
	if err != nil || !reflect.DeepEqual(created.Rows, [][]any{{int64(1)}, {int64(2)}, {int64(3)}}) {
		t.Fatalf("committed routed writes=%#v err=%v", created, err)
	}
	if _, err := manager.QueryParams("neo4j", `CALL { USE federated.archive CREATE (:ImmediateRollback) RETURN 1 / 0 AS fail } RETURN fail`, nil); err == nil {
		t.Fatal("failing routed write subquery unexpectedly succeeded")
	}
	rolledBack, err := archive.Query(`MATCH (n:ImmediateRollback) RETURN count(n)`)
	if err != nil || rolledBack.Rows[0][0] != int64(0) {
		t.Fatalf("failed routed write was not rolled back: %#v err=%v", rolledBack, err)
	}
}

func TestManagerCompositeRootGraphNamesAndDynamicByNameRouting(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for name, value := range map[string]string{"archive": "old", "current": "new"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.QueryParams(name, `CREATE (:Entry {value: $value})`, cypher.Params{"value": value}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"archive", "current"} {
		if err := manager.CreateAlias("federated."+name, name); err != nil {
			t.Fatal(err)
		}
	}

	result, err := manager.QueryParams("federated", `
		UNWIND graph.names() AS graphName
		CALL (graphName) {
			USE graph.byName(graphName)
			MATCH (entry:Entry) RETURN entry.value AS value
		}
		RETURN graphName, value ORDER BY graphName`, nil)
	if err != nil {
		t.Fatalf("composite root fan-out query: %v", err)
	}
	if result.RowCount() != 2 || result.Rows[0][0] != "federated.archive" || result.Rows[0][1] != "old" || result.Rows[1][0] != "federated.current" || result.Rows[1][1] != "new" {
		t.Fatalf("composite root fan-out rows = %#v", result.Rows)
	}
}

func TestManagerRemoteUseRoutesNestedGraphByNameExpression(t *testing.T) {
	uri := os.Getenv("NEO4J_URI")
	if uri == "" {
		t.Skip("set NEO4J_URI to run the remote USE differential")
	}
	username := os.Getenv("NEO4J_USER")
	if username == "" {
		username = "neo4j"
	}
	password := os.Getenv("NEO4J_PASSWORD")
	if password == "" {
		password = "password"
	}
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateRemoteAliasWithOptions("remote", "neo4j", uri, username, password, map[string]any{"ssl_enforced": false}, "", nil); err != nil {
		t.Fatal(err)
	}

	result, err := manager.QueryParams("neo4j", `USE graph.byName(coalesce(toLower($target), 'remote (fallback)')) RETURN 42 AS value`, cypher.Params{"target": "REMOTE"})
	if err != nil {
		t.Fatalf("nested remote graph.byName expression: %v", err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("nested remote graph.byName rows = %#v, want [[42]]", result.Rows)
	}
}

func TestManagerTransactionalWritesCommitIndependentlyOnCompositeConstituents(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("archive"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("federated.archive", "archive"); err != nil {
		t.Fatal(err)
	}

	result, err := manager.QueryParams("federated", `UNWIND [1, 2, 3, 4] AS n CALL (n) { USE federated.archive CREATE (:RoutedWrite {n: n}) RETURN n AS written } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN written, status.committed ORDER BY written`, nil)
	if err != nil {
		t.Fatalf("transactional constituent write: %v", err)
	}
	if result.RowCount() != 4 {
		t.Fatalf("transactional constituent write returned %#v", result.Rows)
	}
	for index, row := range result.Rows {
		if row[0] != int64(index+1) || row[1] != true {
			t.Fatalf("transactional constituent result row %d = %#v", index, row)
		}
	}
	concurrent, err := manager.QueryParams("federated", `UNWIND range(1, 24) AS n CALL (n) { USE federated.archive CREATE (:RoutedConcurrent {n: n}) RETURN n AS written } IN 4 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 3 SECONDS THEN CONTINUE REPORT STATUS AS status RETURN written, status.committed ORDER BY written`, nil)
	if err != nil || concurrent.RowCount() != 24 {
		t.Fatalf("concurrent constituent transaction rows=%#v err=%v", concurrent, err)
	}
	for index, row := range concurrent.Rows {
		if row[0] != int64(index+1) || row[1] != true {
			t.Fatalf("concurrent constituent transaction row %d = %#v", index, row)
		}
	}

	failed, err := manager.QueryParams("federated", `UNWIND [10, 0, 20] AS n CALL (n) { USE federated.archive CREATE (:RoutedBatch {n: n}) RETURN 1 / n AS value } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN n, value, status.committed ORDER BY n`, nil)
	if err != nil {
		t.Fatalf("transactional constituent continue mode: %v", err)
	}
	if failed.RowCount() != 3 || failed.Rows[0][0] != int64(0) || failed.Rows[0][2] != false || failed.Rows[1][0] != int64(10) || failed.Rows[1][2] != false || failed.Rows[2][0] != int64(20) || failed.Rows[2][2] != true {
		t.Fatalf("transactional constituent error rows = %#v", failed.Rows)
	}
	archive, err := manager.Get("archive")
	if err != nil {
		t.Fatal(err)
	}
	counts, err := archive.Query(`MATCH (n:RoutedBatch) RETURN collect(n.n) AS values`)
	if err != nil || counts.RowCount() != 1 || !reflect.DeepEqual(counts.Rows[0][0], []any{int64(20)}) {
		t.Fatalf("constituent rollback/commit contents = %#v, err=%v", counts, err)
	}
}

func TestManagerTransactionalCompositeRoutingSplitsBatchesOnDynamicTarget(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"archive", "current"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"archive", "current"} {
		if err := manager.CreateAlias("federated."+name, name); err != nil {
			t.Fatal(err)
		}
	}
	result, err := manager.QueryParams("federated", `UNWIND [{db: "federated.archive", n: 1}, {db: "federated.current", n: 2}, {db: "federated.archive", n: 3}] AS item CALL (item) { USE graph.byName(item.db) CREATE (:DynamicRoute {n: item.n}) RETURN item.n AS n } IN TRANSACTIONS OF 10 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN n, status.committed ORDER BY n`, nil)
	if err != nil {
		t.Fatalf("dynamic transactional composite routing: %v", err)
	}
	if result.RowCount() != 3 || result.Rows[0][0] != int64(1) || result.Rows[0][1] != true || result.Rows[1][0] != int64(2) || result.Rows[1][1] != true || result.Rows[2][0] != int64(3) || result.Rows[2][1] != true {
		t.Fatalf("dynamic transactional composite result = %#v", result.Rows)
	}
	for name, want := range map[string][]any{"archive": {int64(1), int64(3)}, "current": {int64(2)}} {
		database, err := manager.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		counts, err := database.Query(`MATCH (n:DynamicRoute) RETURN collect(n.n) AS values`)
		if err != nil || counts.RowCount() != 1 || !reflect.DeepEqual(counts.Rows[0][0], want) {
			t.Fatalf("dynamic route target %q rows = %#v, err=%v; want %#v", name, counts, err, want)
		}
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
	if err := m.Create("neo4j"); err == nil {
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
	if err := reporting.CommitWorking(reporting.BeginWorking()); err != nil {
		t.Fatalf("read-only transaction with no writes should commit: %v", err)
	}
	writeTxn := reporting.BeginWorking()
	writeQuery, err := cypher.Parse(`CREATE (:BlockedTxn)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(writeTxn.Work, writeQuery, nil); err != nil {
		t.Fatal(err)
	}
	if err := reporting.CommitWorking(writeTxn); err != errReadOnly {
		t.Fatalf("read-only transaction write error = %v, want %v", err, errReadOnly)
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
	if err := m.SetAccess("reporting", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Drop("reporting"); err != nil {
		t.Fatalf("drop database with persisted access mode: %v", err)
	}
	if err := m.Create("reporting"); err != nil {
		t.Fatalf("recreate dropped database: %v", err)
	}
	if m.databaseAccessMode("reporting", false) {
		t.Fatal("recreated database inherited the dropped database's READ ONLY mode")
	}
}

func TestManagerSetAccessRejectsCompositeDatabase(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAccess("federated", true); err == nil || !strings.Contains(err.Error(), "composite database") {
		t.Fatalf("SetAccess on a composite database = %v; want explicit unsupported-access error", err)
	}
	if !m.IsCompositeDatabase("federated") {
		t.Fatal("rejected access change altered the composite catalog entry")
	}
	if err := m.SetAccess("federated", false); err == nil || !strings.Contains(err.Error(), "composite database") {
		t.Fatalf("restoring composite access mode = %v; want same explicit rejection", err)
	}
	if names := m.Names(); len(names) != 1 || names[0] != "neo4j" {
		t.Fatalf("composite access changes created a backing database: %v", names)
	}
}

func TestManagerStartStopPersistsOfflineStateAndData(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Stop("../escape"); err == nil {
		t.Fatal("STOP accepted an invalid database name")
	}
	if err := m.Stop("neo4j"); err != nil {
		t.Fatalf("stop current default database: %v", err)
	}
	if err := m.Start("neo4j"); err != nil {
		t.Fatalf("restart current default database: %v", err)
	}
	if err := m.Stop("missing"); err == nil {
		t.Fatal("stopped a nonexistent database")
	}
	if err := m.Start("missing"); err == nil {
		t.Fatal("started a nonexistent database")
	}
	if err := m.Start("../escape"); err == nil {
		t.Fatal("START accepted an invalid database name")
	}
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	database, err := m.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Record {value: 42})`); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("analytics"); err != nil {
		t.Fatalf("repeated stop should be idempotent: %v", err)
	}
	if _, err := m.Get("analytics"); err == nil {
		t.Fatal("stopped database remained available")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if rows := m.DatabaseStatuses(); len(rows) != 2 || rows[0].RequestedStatus != "offline" || rows[1].RequestedStatus != "online" {
		t.Fatalf("database catalog after reopen = %#v", rows)
	}
	if err := m.Start("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("analytics"); err != nil {
		t.Fatalf("repeated start should be idempotent: %v", err)
	}
	database, err = m.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`MATCH (n:Record) RETURN n.value`)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(42) {
		t.Fatalf("data after start = %#v, err=%v", result, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestManagerStopPersistenceFailureReopensDatabase(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	blockedRoot := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedRoot, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.root, m.catalogs = blockedRoot, fileSchemaStore{blockedRoot}
	if err := m.Stop("analytics"); err == nil {
		t.Fatal("STOP succeeded despite catalog persistence failure")
	}
	if _, err := m.Get("analytics"); err == nil {
		t.Fatal("database should not remain available while manager is pointed at an invalid catalog root")
	}
	m.root, m.catalogs = root, fileSchemaStore{root}
	if err := m.Start("analytics"); err != nil {
		t.Fatalf("reopen database after failed STOP: %v", err)
	}
	if _, err := m.Get("analytics"); err != nil {
		t.Fatalf("database unavailable after recovery: %v", err)
	}
}

func TestManagerStopCatalogFailureReopensExistingDatabase(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	tempCatalogPath := filepath.Join(root, "offline.json.tmp")
	if err := os.Mkdir(tempCatalogPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("analytics"); err == nil {
		t.Fatal("STOP succeeded despite status catalog persistence failure")
	}
	database, err := m.Get("analytics")
	if err != nil {
		t.Fatalf("manager did not reopen database after failed STOP: %v", err)
	}
	if _, err := database.Query(`RETURN 1`); err != nil {
		t.Fatalf("reopened database is unusable: %v", err)
	}
	if err := os.Remove(tempCatalogPath); err != nil {
		t.Fatal(err)
	}
}

func TestManagerStartPersistenceFailureLeavesDatabaseOffline(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("analytics"); err != nil {
		t.Fatal(err)
	}
	tempCatalogPath := filepath.Join(root, "offline.json.tmp")
	if err := os.Mkdir(tempCatalogPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("analytics"); err == nil {
		t.Fatal("START succeeded despite status catalog persistence failure")
	}
	if _, err := m.Get("analytics"); err == nil {
		t.Fatal("failed START made the database online in memory")
	}
	if err := os.Remove(tempCatalogPath); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("analytics"); err != nil {
		t.Fatalf("retry START after fixing catalog: %v", err)
	}
}

func TestManagerStartRejectsExistingButInvalidDatabasePath(t *testing.T) {
	root := t.TempDir()
	m, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := os.WriteFile(filepath.Join(root, "corrupt"), []byte("not a database directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("corrupt"); err == nil {
		t.Fatal("START accepted a file in place of a database directory")
	}
}

func TestSaveCatalogRejectsRenameOverDirectoryAndCleansTempFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "catalog.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveCatalog(fileSchemaStore{root}, "catalog.json", map[string]bool{"analytics": true}); err == nil {
		t.Fatal("saveCatalog replaced a directory with a file")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed offline catalog write left temp file: %v", err)
	}
}

func TestManagerDefaultAllocationNumbersPersistAndValidate(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	propertyShards := 1
	if err := manager.SetDefaultAllocationNumbers(1, 3, &propertyShards); err != nil {
		t.Fatalf("set file-backed allocation defaults: %v", err)
	}
	if _, err := manager.SetDefaultDatabase("system"); err == nil {
		t.Fatal("the system database became the default")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	allocator, primaries, secondaries, defaultDatabase, autoEnable, shards := manager.TopologyGraphConfig()
	if allocator != "EQUAL_NUMBERS" || primaries != 1 || secondaries != 3 || defaultDatabase != "neo4j" || autoEnable || shards != 1 {
		t.Fatalf("persisted topology defaults = %q, %d, %d, %q, %v, %d", allocator, primaries, secondaries, defaultDatabase, autoEnable, shards)
	}
	for _, test := range []struct {
		primaries, secondaries int
		shards                 *int
	}{
		{primaries: 2, secondaries: 0},
		{primaries: 1, secondaries: -1},
		{primaries: 1, secondaries: 0, shards: intPointerForTest(2)},
	} {
		if err := manager.SetDefaultAllocationNumbers(test.primaries, test.secondaries, test.shards); err == nil {
			t.Errorf("SetDefaultAllocationNumbers(%d, %d, %v) unexpectedly succeeded", test.primaries, test.secondaries, test.shards)
		}
	}
}

func intPointerForTest(value int) *int { return &value }

func recreateEmpty(m *Manager, name string) error {
	return m.Recreate(name, map[string]any{"clearData": true})
}
