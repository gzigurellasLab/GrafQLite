package boltserver

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestParseDatabaseWaitOptions(t *testing.T) {
	for _, test := range []struct {
		query       string
		mode        string
		timeout     time.Duration
		wantTimeout bool
	}{
		{"START DATABASE analytics NOWAIT", "NOWAIT", 0, true},
		{"STOP DATABASE analytics WAIT", "WAIT", 300 * time.Second, true},
		{"CREATE DATABASE analytics WAIT 2", "WAIT", 2 * time.Second, true},
		{"DROP DATABASE analytics WAIT 3 SECONDS;", "WAIT", 3 * time.Second, true},
		{"RETURN 1", "", 0, false},
	} {
		option, base, ok, err := parseDatabaseWaitOption(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		if ok != test.wantTimeout {
			t.Fatalf("parse %q found=%v, want %v", test.query, ok, test.wantTimeout)
		}
		if ok && (option.mode != test.mode || option.timeout != test.timeout) {
			t.Errorf("parse %q option=%+v, want mode=%s timeout=%v", test.query, option, test.mode, test.timeout)
		}
		if ok && databaseWaitSuffixRE.MatchString(base) {
			t.Errorf("parse %q left wait suffix in base query %q", test.query, base)
		}
	}
	if _, _, ok, err := parseDatabaseWaitOption("CREATE DATABASE x WAIT 18446744073709551615"); !ok || err == nil {
		t.Fatalf("out-of-range timeout accepted: ok=%v err=%v", ok, err)
	}
}

func TestRecreateDatabaseProcedureRequiresBothDatabasePrivileges(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "neo4j")
	query, err := cypher.Parse(`CALL dbms.recreateDatabase('analytics', {clearData: true})`)
	if err != nil {
		t.Fatal(err)
	}
	requester := &connState{principal: "alice", roles: []string{"recreator"}}
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("recreate procedure ran without CREATE DATABASE and DROP DATABASE")
	}
	server.rolePrivileges = map[string][]Privilege{"recreator": {
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "GRANT", Scope: "DBMS", Action: "DROP DATABASE"},
	}}
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("recreate procedure rejected with both required privileges: %v", err)
	}
	server.rolePrivileges["recreator"] = append(server.rolePrivileges["recreator"], Privilege{
		Effect: "DENY", Scope: "DBMS", Action: "DROP DATABASE",
	})
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("DROP DATABASE DENY did not override the grant")
	}
}

func TestBoltRecreateDatabaseProcedureAuthorizationAndDeferredExecution(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("recreate_bolt"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("recreate_bolt_alias", "recreate_bolt"); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("recreate_bolt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:BoltRecreate {value: 23})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "graphdb test", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"recreator"}},
		"bob":   {Password: "bob-secret", Roles: []string{"limited"}},
	})
	server.rolePrivileges["recreator"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "GRANT", Scope: "DBMS", Action: "DROP DATABASE"},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	openSession := func(username, password string) (neo4j.Driver, neo4j.Session) {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
		return driver, session
	}
	assertValue := func(wantRecords int) {
		t.Helper()
		database, err := manager.Get("recreate_bolt")
		if err != nil {
			t.Fatal(err)
		}
		result, err := database.Query(`MATCH (n:BoltRecreate) RETURN n.value`)
		if err != nil || len(result.Rows) != wantRecords {
			t.Fatalf("BoltRecreate rows=%#v err=%v, want %d records", result.Rows, err, wantRecords)
		}
		if wantRecords == 1 && result.Rows[0][0] != int64(23) {
			t.Fatalf("original value=%#v, want 23", result.Rows[0][0])
		}
	}
	procedure := `CALL dbms.recreateDatabase('recreate_bolt', {clearData: true})`
	unauthorizedDriver, unauthorizedSession := openSession("bob", "bob-secret")
	unauthorizedResult, unauthorizedErr := unauthorizedSession.Run(procedure, nil)
	if unauthorizedErr == nil && unauthorizedResult != nil {
		_, unauthorizedErr = unauthorizedResult.Consume()
	}
	if unauthorizedErr == nil {
		t.Fatal("Bolt user without CREATE DATABASE and DROP DATABASE was allowed to recreate")
	}
	assertValue(1)
	_ = unauthorizedSession.Close()
	_ = unauthorizedDriver.Close()

	driver, session := openSession("alice", "alice-secret")
	defer driver.Close()
	failedResult, failedErr := session.Run(procedure+` RETURN 1 / 0`, nil)
	if failedErr == nil && failedResult != nil {
		_, failedErr = failedResult.Consume()
	}
	if failedErr == nil {
		t.Fatal("containing Bolt query unexpectedly succeeded")
	}
	assertValue(1)
	result, err := session.Run(procedure, nil)
	if err != nil {
		t.Fatalf("successful Bolt recreation: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume Bolt recreation: %v", err)
	}
	assertValue(0)
	if _, err := manager.Get("recreate_bolt_alias"); err != nil {
		t.Fatalf("database alias was lost during recreation: %v", err)
	}
}

func TestDatabaseLifecycleWaitTimeoutLeavesQueuedOperationRunning(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")

	release := make(chan struct{})
	blocker, err := server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result, handled, err := server.executeAdminQuery("CREATE DATABASE wait_queued WAIT 0")
	if err != nil || !handled {
		t.Fatalf("CREATE DATABASE WAIT 0 = handled %v err %v", handled, err)
	}
	if result == nil || len(result.Rows) != 1 || len(result.Columns) != 4 || result.Rows[0][1] != "Pending" || result.Rows[0][3] != false {
		t.Fatalf("WAIT timeout result = %#v", result)
	}
	if manager.HasDatabase("wait_queued") {
		t.Fatal("operation ran before its previous queued lifecycle job")
	}
	close(release)
	select {
	case <-blocker.done:
	case <-time.After(time.Second):
		t.Fatal("preceding lifecycle job did not finish")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !manager.HasDatabase("wait_queued") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !manager.HasDatabase("wait_queued") {
		t.Fatal("timed-out WAIT cancelled the database creation instead of leaving it running")
	}
}

func TestDatabaseLifecycleNowaitReturnsBeforeQueuedOperation(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	release := make(chan struct{})
	server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	})

	started := time.Now()
	result, handled, err := server.executeAdminQuery("CREATE DATABASE nowait_queued NOWAIT")
	if err != nil || !handled {
		t.Fatalf("CREATE DATABASE NOWAIT = handled %v err %v", handled, err)
	}
	if time.Since(started) > 100*time.Millisecond || result == nil || manager.HasDatabase("nowait_queued") {
		t.Fatalf("NOWAIT did not return before the queued operation: elapsed=%v result=%#v exists=%v", time.Since(started), result, manager.HasDatabase("nowait_queued"))
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for !manager.HasDatabase("nowait_queued") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !manager.HasDatabase("nowait_queued") {
		t.Fatal("NOWAIT operation did not execute after the preceding job completed")
	}
}

func TestDatabaseSettingNowaitIsVisibleOnReturn(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	setting := func(field string) any {
		t.Helper()
		shown, _, err := server.executeAdminQuery("CYPHER 25 SHOW DATABASES YIELD name, " + field + " WHERE name = 'neo4j' RETURN " + field)
		if err != nil || len(shown.Rows) != 1 {
			t.Fatalf("SHOW DATABASES %s = %#v, err=%v", field, shown, err)
		}
		return shown.Rows[0][0]
	}

	// A slow operation on another database must neither hide the committed
	// settings nor hold up the statements that change them.
	release := make(chan struct{})
	blocker, err := server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(release)
		<-blocker.done
	}()
	requester := &connState{connectionID: "bolt-test-connection", serverAddress: "127.0.0.1:7687"}
	for _, test := range []struct {
		query, field, want string
	}{
		{`ALTER DATABASE neo4j SET OPTION txLogEnrichment "FULL" NOWAIT`, "options", "map[txLogEnrichment:FULL]"},
		{`ALTER DATABASE neo4j REMOVE OPTION txLogEnrichment NOWAIT`, "options", "map[]"},
		{`ALTER DATABASE neo4j SET OPTION txLogEnrichment "DIFF"`, "options", "map[txLogEnrichment:DIFF]"},
		{`ALTER DATABASE neo4j SET DEFAULT LANGUAGE CYPHER 25 NOWAIT`, "defaultLanguage", "CYPHER 25"},
	} {
		if _, handled, err := server.executeAdminQueryWithParams(requester, test.query, nil); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", test.query, handled, err)
		}
		if got := fmt.Sprint(setting(test.field)); got != test.want {
			t.Fatalf("%s returned before its change was visible: %s = %s, want %s", test.query, test.field, got, test.want)
		}
	}
	if _, _, err := server.executeAdminQuery("ALTER DATABASE missing REMOVE OPTION txLogEnrichment NOWAIT"); err == nil {
		t.Fatal("failed NOWAIT setting change reported success")
	}
}

func TestDatabaseSettingNowaitFollowsEarlierJobsForSameDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateAlias("gql_alias", "neo4j"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb test")
	release := make(chan struct{})
	earlier, err := server.enqueueDatabaseLifecycle("neo4j", "standard", "online", "updating", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, manager.SetDatabaseOption("neo4j", "txLogEnrichment", "FULL")
	})
	if err != nil {
		t.Fatal(err)
	}
	removed := make(chan error, 1)
	go func() {
		_, _, err := server.executeAdminQuery("ALTER DATABASE gql_alias REMOVE OPTION txLogEnrichment NOWAIT")
		removed <- err
	}()
	for queued := false; !queued; time.Sleep(time.Millisecond) {
		server.lifecycleMu.Lock()
		queued = server.lifecycleNextID > earlier.id
		server.lifecycleMu.Unlock()
	}
	select {
	case err := <-removed:
		t.Fatalf("setting change overtook an earlier job for the same database: %v", err)
	default:
	}
	close(release)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	shown, _, err := server.executeAdminQuery("SHOW DATABASES YIELD name, options WHERE name = 'neo4j' RETURN options")
	if err != nil || len(shown.Rows) != 1 || fmt.Sprint(shown.Rows[0][0]) != "map[]" {
		t.Fatalf("options after queued removal = %#v, err=%v", shown, err)
	}
}

func TestDatabaseLifecycleNowaitErrorRemainsVisibleInShowDatabases(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("existing"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb test")
	release := make(chan struct{})
	server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	})
	result, handled, err := server.executeAdminQuery("CREATE DATABASE existing NOWAIT")
	if err != nil || !handled || result == nil {
		t.Fatalf("CREATE DATABASE NOWAIT returned result=%#v handled=%v err=%v", result, handled, err)
	}
	pending, handled, err := server.executeAdminQuery("SHOW DATABASES")
	if err != nil || !handled {
		t.Fatalf("SHOW DATABASES while job is queued: handled=%v err=%v", handled, err)
	}
	if row := lifecycleDatabaseRow(t, pending, "existing"); row[8] != "creating" || row[9] != "lifecycle operation is queued or running" {
		t.Fatalf("queued lifecycle status = %#v", row)
	}
	close(release)
	server.lifecycleMu.Lock()
	last := server.lifecycleTail
	server.lifecycleMu.Unlock()
	select {
	case <-last:
	case <-time.After(time.Second):
		t.Fatal("failed NOWAIT lifecycle job did not complete")
	}
	failed, handled, err := server.executeAdminQuery("SHOW DATABASES")
	if err != nil || !handled {
		t.Fatalf("SHOW DATABASES after failed job: handled=%v err=%v", handled, err)
	}
	row := lifecycleDatabaseRow(t, failed, "existing")
	if row[8] != "failed" || !strings.Contains(row[9].(string), "already exists") {
		t.Fatalf("failed lifecycle error was not exposed in SHOW DATABASES: %#v", row)
	}
}

func TestDatabaseLifecycleFailureSurvivesManagerAndServerRestart(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("existing"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb test")
	if _, handled, err := server.executeAdminQuery("CREATE DATABASE existing NOWAIT"); err != nil || !handled {
		t.Fatalf("CREATE DATABASE existing NOWAIT: handled=%v err=%v", handled, err)
	}
	server.lifecycleMu.Lock()
	last := server.lifecycleTail
	server.lifecycleMu.Unlock()
	select {
	case <-last:
	case <-time.After(2 * time.Second):
		t.Fatal("failed NOWAIT lifecycle job did not finish")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server = NewServerWithManager(manager, "graphdb test")
	result, handled, err := server.executeAdminQuery("SHOW DATABASES")
	if err != nil || !handled {
		t.Fatalf("SHOW DATABASES after restart: handled=%v err=%v", handled, err)
	}
	row := lifecycleDatabaseRow(t, result, "existing")
	if row[8] != "failed" || !strings.Contains(row[9].(string), "already exists") {
		t.Fatalf("persisted lifecycle failure not visible after restart: %#v", row)
	}
}

func TestBoltLifecycleWithoutWaitDefaultsToBackgroundExecution(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	release := make(chan struct{})
	server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	})
	requester := &connState{connectionID: "bolt-test-connection", serverAddress: "127.0.0.1:7687"}
	started := time.Now()
	result, handled, err := server.executeAdminQueryWithParams(requester, "CREATE DATABASE default_queued", nil)
	if err != nil || !handled || result == nil || time.Since(started) > 100*time.Millisecond {
		t.Fatalf("default lifecycle behavior result=%#v handled=%v err=%v elapsed=%v", result, handled, err, time.Since(started))
	}
	status, handled, err := server.executeAdminQuery("SHOW DATABASES")
	if err != nil || !handled {
		t.Fatalf("SHOW DATABASES for queued default operation: handled=%v err=%v", handled, err)
	}
	if row := lifecycleDatabaseRow(t, status, "default_queued"); row[8] != "creating" || row[9] != "lifecycle operation is queued or running" {
		t.Fatalf("default lifecycle pending status = %#v", row)
	}
	close(release)
	server.lifecycleMu.Lock()
	last := server.lifecycleTail
	server.lifecycleMu.Unlock()
	select {
	case <-last:
	case <-time.After(time.Second):
		t.Fatal("default background lifecycle job did not finish")
	}
	if !manager.HasDatabase("default_queued") {
		t.Fatal("default lifecycle command did not create the database in the background")
	}
}

func lifecycleDatabaseRow(t *testing.T, result *cypher.Result, name string) []any {
	t.Helper()
	if result == nil {
		t.Fatal("nil SHOW DATABASES result")
	}
	for _, row := range result.Rows {
		if len(row) > 0 && row[0] == name {
			return row
		}
	}
	t.Fatalf("SHOW DATABASES omitted %q: %#v", name, result.Rows)
	return nil
}

// A CREATE, DROP, or START DATABASE that has returned but not finished must be
// followed, not overtaken, by later statements that use the database.
func TestBoltStatementsFollowPendingDatabaseOperations(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	run := func(database, query string, params map[string]any) ([]*neo4j.Record, error) {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		result, err := session.Run(query, params)
		if err != nil {
			return nil, err
		}
		return result.Collect()
	}
	begin := func(database, query string, params map[string]any) ([]*neo4j.Record, error) {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		tx, err := session.BeginTransaction()
		if err != nil {
			return nil, err
		}
		defer tx.Close()
		result, err := tx.Run(query, params)
		if err != nil {
			return nil, err
		}
		return result.Collect()
	}
	type execute func(string, string, map[string]any) ([]*neo4j.Record, error)
	for _, test := range []struct {
		name            string
		setup           []string
		operation       string
		status          string
		run             execute
		database, query string
		params          map[string]any
		wantErr         string
	}{
		{name: "alias", operation: "CREATE DATABASE d_alias", status: "creating", run: run, database: "neo4j", query: "CREATE ALIAS a_alias FOR DATABASE d_alias"},
		{name: "constituent", setup: []string{"CREATE DATABASE d_part WAIT"}, operation: "CREATE COMPOSITE DATABASE d_whole", status: "creating", run: run, database: "neo4j", query: "CREATE ALIAS d_whole.part FOR DATABASE d_part"},
		{name: "session", operation: "CREATE DATABASE d_session NOWAIT", status: "creating", run: run, database: "d_session", query: "RETURN 1"},
		{name: "transaction", operation: "CREATE DATABASE d_tx", status: "creating", run: begin, database: "d_tx", query: "RETURN 1"},
		{name: "use", operation: "CREATE DATABASE `d-use`", status: "creating", run: run, database: "neo4j", query: "USE `d-use` RETURN 1"},
		{name: "use parameter", operation: "CREATE DATABASE d_param", status: "creating", run: run, database: "neo4j", query: "USE graph.byName($name) RETURN 1", params: map[string]any{"name": "d_param"}},
		{name: "drop", setup: []string{"CREATE DATABASE d_drop WAIT"}, operation: "DROP DATABASE d_drop", status: "dropping", run: run, database: "d_drop", query: "CREATE ()", wantErr: "Graph not found: d_drop"},
		{name: "start", setup: []string{"CREATE DATABASE d_start WAIT", "STOP DATABASE d_start WAIT"}, operation: "START DATABASE d_start", status: "starting", run: run, database: "d_start", query: "RETURN 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, query := range test.setup {
				if _, err := run("neo4j", query, nil); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			release := make(chan struct{})
			released := false
			unblock := func() {
				if !released {
					released = true
					close(release)
				}
			}
			defer unblock()
			if _, err := server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
				<-release
				return &cypher.Result{}, true, nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := run("neo4j", test.operation, nil); err != nil {
				t.Fatalf("%s: %v", test.operation, err)
			}
			finished := make(chan error, 1)
			go func() {
				_, err := test.run(test.database, test.query, test.params)
				finished <- err
			}()
			// The operation itself stays asynchronous and observable, and
			// unrelated work is not held up.
			shown, err := run("neo4j", "SHOW DATABASES YIELD name, currentStatus WHERE currentStatus = $status RETURN name", map[string]any{"status": test.status})
			if err != nil || len(shown) != 1 {
				t.Fatalf("pending %s databases = %#v, err=%v", test.status, shown, err)
			}
			if _, err := run("neo4j", "RETURN 1", nil); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				t.Fatalf("%s overtook %s: err=%v", test.query, test.operation, err)
			case <-time.After(50 * time.Millisecond):
			}
			unblock()
			err = <-finished
			if test.wantErr == "" && err != nil {
				t.Fatalf("%s after %s: %v", test.query, test.operation, err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("%s after %s: err=%v, want %q", test.query, test.operation, err, test.wantErr)
			}
		})
	}
}

func TestBoltWritesFollowPendingAccessChange(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	run := func(query string) error {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
		defer session.Close()
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	release := make(chan struct{})
	if _, err := server.enqueueDatabaseLifecycle("neo4j", "standard", "online", "updating", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := run("ALTER DATABASE neo4j SET ACCESS READ ONLY NOWAIT"); err != nil {
		close(release)
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- run("CREATE ()") }()
	select {
	case err := <-written:
		close(release)
		t.Fatalf("write overtook the pending access change: err=%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-written; err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("write after SET ACCESS READ ONLY = %v, want read-only error", err)
	}
}
