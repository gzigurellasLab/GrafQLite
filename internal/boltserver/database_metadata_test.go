package boltserver

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestDatabaseMetadataSelection(t *testing.T) {
	cs := &connState{database: "gql"}
	if err := selectDatabase(cs, map[string]any{"db": "gql"}); err != nil {
		t.Fatalf("gql database rejected: %v", err)
	}
	if err := selectDatabase(cs, map[string]any{"db": "missing"}); err == nil {
		t.Fatal("unknown database accepted")
	} else if got := boltErrorCode(err); got != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown database code = %q", got)
	}
	if err := selectDatabase(cs, map[string]any{}); err != nil {
		t.Fatalf("metadata without database rejected: %v", err)
	}
}

func TestTopologyGraphConfigProceduresPersistAndValidate(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "gql")
	requester := &connState{database: "system"}

	initial, handled, err := server.executeAdminQueryFor(requester,
		`CALL dbms.showTopologyGraphConfig() YIELD allocator, defaultPrimariesCount, defaultSecondariesCount, defaultDatabase, autoEnableFreeServers, propertyShardReplicas RETURN allocator, defaultPrimariesCount, defaultSecondariesCount, defaultDatabase, autoEnableFreeServers, propertyShardReplicas`)
	wantInitial := [][]any{{"EQUAL_NUMBERS", int64(1), int64(0), "gql", false, int64(1)}}
	if err != nil || !handled || !reflect.DeepEqual(initial.Rows, wantInitial) {
		t.Fatalf("initial topology graph config = %#v, handled=%v err=%v; want %#v", initial, handled, err, wantInitial)
	}
	if _, handled, err := server.executeAdminQueryFor(&connState{database: "gql"}, `CALL dbms.setDefaultAllocationNumbers(1, 2)`); !handled || err == nil || !strings.Contains(err.Error(), "system database") {
		t.Fatalf("setting topology defaults outside system: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryFor(requester, `CALL dbms.setDefaultAllocationNumbers(2, 0)`); !handled || err == nil || !strings.Contains(err.Error(), "supports one primary") {
		t.Fatalf("unsupported multi-primary default: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryFor(requester, `CALL dbms.setDefaultAllocationNumbers(1, 1)`); !handled || err != nil {
		t.Fatalf("setting one-secondary default: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryFor(requester, `CREATE DATABASE default_topology_requires_server`); !handled || err == nil {
		t.Fatalf("database creation ignored its configured secondary default: handled=%v err=%v", handled, err)
	}
	if manager.HasDatabase("default_topology_requires_server") {
		t.Fatal("failed default-topology creation left a managed database behind")
	}
	if _, handled, err := server.executeAdminQueryFor(requester, `CALL dbms.setDefaultAllocationNumbers(1, 2, 1)`); !handled || err != nil {
		t.Fatalf("setting persisted allocation defaults: handled=%v err=%v", handled, err)
	}
	updated, handled, err := server.executeAdminQueryFor(requester,
		`CALL dbms.showTopologyGraphConfig() YIELD defaultPrimariesCount, defaultSecondariesCount, propertyShardReplicas RETURN defaultPrimariesCount, defaultSecondariesCount, propertyShardReplicas`)
	if err != nil || !handled || !reflect.DeepEqual(updated.Rows, [][]any{{int64(1), int64(2), int64(1)}}) {
		t.Fatalf("updated topology graph config = %#v, handled=%v err=%v", updated, handled, err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	_, primaries, secondaries, _, _, shards := manager.TopologyGraphConfig()
	if primaries != 1 || secondaries != 2 || shards != 1 {
		t.Fatalf("reopened allocation defaults = %d, %d, %d", primaries, secondaries, shards)
	}
}

func TestConnectionSnapshotTracksSelectedDatabase(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := NewServerWithManager(m, "test")
	if _, handled, err := s.executeAdminQuery("CREATE DATABASE analytics"); err != nil || !handled {
		t.Fatalf("CREATE DATABASE handled=%v err=%v", handled, err)
	}
	cs := &connState{database: "gql", connectionID: "bolt-test"}
	s.registerConnection(cs)
	if err := s.selectDatabase(cs, map[string]any{"db": "analytics"}); err != nil {
		t.Fatal(err)
	}
	rows := s.connectionSnapshot()
	if len(rows) != 1 || rows[0]["database"] != "analytics" {
		t.Fatalf("connection snapshot = %#v, want analytics", rows)
	}
}

func TestRoutingTableProbesAndOmitsUnavailableSecondary(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("replicated"); err != nil {
		t.Fatal(err)
	}

	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "secondary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(listener)
	defer listener.Close()
	secondaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	secondaryID, err := manager.CreateServer("secondary", secondaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(secondaryID, map[string]any{
		"modeConstraint":   "SECONDARY",
		"allowedDatabases": []any{"replicated"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("replicated", secondaryID); err != nil {
		t.Fatalf("create secondary replica: %v", err)
	}

	localAddress := "client-visible.local:7687"
	_, entries, err := manager.RoutingTable("replicated", localAddress)
	if err != nil {
		t.Fatalf("routing table with reachable secondary: %v; servers=%#v", err, manager.ShowServers().Rows)
	}
	if got := entries[0]["addresses"]; !reflect.DeepEqual(got, []any{strings.TrimPrefix(secondaryAddress, "bolt://"), localAddress}) {
		t.Fatalf("ROUTE addresses = %#v", got)
	}
	if got := entries[1]["addresses"]; !reflect.DeepEqual(got, []any{strings.TrimPrefix(secondaryAddress, "bolt://")}) {
		t.Fatalf("READ addresses = %#v", got)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_, entries, err = manager.RoutingTable("replicated", localAddress)
	if err != nil {
		t.Fatalf("routing table after secondary disconnect: %v", err)
	}
	wantLocal := []any{localAddress}
	if got := entries[0]["addresses"]; !reflect.DeepEqual(got, wantLocal) {
		t.Fatalf("ROUTE addresses after disconnect = %#v, want %#v", got, wantLocal)
	}
	if got := entries[1]["addresses"]; !reflect.DeepEqual(got, wantLocal) {
		t.Fatalf("READ addresses after disconnect = %#v, want primary fallback %#v", got, wantLocal)
	}
}

func TestRoutingTableRejectsDisconnectedRemotePrimary(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("remoteprimary"); err != nil {
		t.Fatal(err)
	}

	primaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer primaryManager.Close()
	primaryServer := NewServerWithManager(primaryManager, "primary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go primaryServer.Serve(listener)
	defer listener.Close()
	primaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	primaryID, err := manager.CreateServer("remote-primary", primaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(primaryID, map[string]any{
		"modeConstraint":   "PRIMARY",
		"allowedDatabases": []any{"remoteprimary"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateDatabaseFromServer("local", "remoteprimary", false); err != nil {
		t.Fatalf("move database to remote primary: %v", err)
	}

	_, entries, err := manager.RoutingTable("remoteprimary", "client.example:7687")
	if err != nil {
		t.Fatalf("routing table with reachable remote primary: %v", err)
	}
	wantAddress := strings.TrimPrefix(primaryAddress, "bolt://")
	for _, index := range []int{0, 1, 2} {
		if got := entries[index]["addresses"]; !reflect.DeepEqual(got, []any{wantAddress}) {
			t.Fatalf("routing group %s addresses = %#v, want remote primary %q", entries[index]["role"], got, wantAddress)
		}
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.RoutingTable("remoteprimary", "client.example:7687"); err == nil || !strings.Contains(err.Error(), "no available enabled Bolt endpoint") {
		t.Fatalf("routing table advertised a disconnected remote primary: %v", err)
	}
}

func TestDropDatabaseDumpDataSnapshotsRemotePrimary(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("remotedump"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("remotedump", `CREATE CONSTRAINT remote_dump_value IF NOT EXISTS FOR (n:RemoteDump) REQUIRE n.value IS UNIQUE`, nil); err != nil {
		t.Fatalf("create source database constraint: %v", err)
	}
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "remote dump primary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("remote-primary", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{
		"modeConstraint": "PRIMARY", "allowedDatabases": []any{"remotedump"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateDatabaseFromServer("local", "remotedump", false); err != nil {
		t.Fatalf("move database to remote primary: %v", err)
	}
	if _, err := manager.QueryParams("remotedump", `CREATE (:RemoteDump {value: 42})`, nil); err != nil {
		t.Fatalf("write to remote primary: %v", err)
	}
	if err := manager.DropWithOptions("remotedump", false, "DUMP"); err != nil {
		t.Fatalf("DROP DATABASE DUMP DATA from remote primary: %v", err)
	}
	dumps, err := filepath.Glob(filepath.Join(manager.Root(), "dumps", "remotedump-*.gqlb"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("remote primary dump paths=%v err=%v", dumps, err)
	}
	restoredPath := filepath.Join(t.TempDir(), "restored")
	if err := db.RestoreArchive(dumps[0], restoredPath); err != nil {
		t.Fatalf("restore remote primary dump: %v", err)
	}
	restored, err := db.Open(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	rows, err := restored.Query(`MATCH (n:RemoteDump) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("remote primary dump rows=%#v err=%v", rows.Rows, err)
	}
	constraints, err := restored.Query(`SHOW CONSTRAINTS`)
	if err != nil || constraints.RowCount() != 1 || constraints.Rows[0][1] != "remote_dump_value" {
		t.Fatalf("remote primary dump constraints=%#v err=%v", constraints, err)
	}
}

func TestCreateOrReplaceDatabaseReplacesCatalogAndValidatesBeforeDrop(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE replace_me`); err != nil || !handled {
		t.Fatalf("create source database: handled=%v err=%v", handled, err)
	}
	if _, err := manager.QueryParams("replace_me", `CREATE (:BeforeReplacement)`, nil); err != nil {
		t.Fatalf("seed source database: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE DATABASE replace_me OPTIONS {unknownOption: 'bad'}`); !handled || err == nil {
		t.Fatalf("invalid replacement option: handled=%v err=%v", handled, err)
	}
	rows, err := manager.QueryParams("replace_me", `MATCH (n:BeforeReplacement) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("invalid replacement altered existing graph: %#v err=%v", rows, err)
	}
	query := `CREATE OR REPLACE DATABASE replace_me SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {txLogEnrichment: 'DIFF'} WAIT 5 SECONDS`
	if _, handled, err := server.executeAdminQuery(query); err != nil || !handled {
		t.Fatalf("replace database: handled=%v err=%v", handled, err)
	}
	rows, err = manager.QueryParams("replace_me", `MATCH (n:BeforeReplacement) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("replacement retained the old graph: %#v err=%v", rows, err)
	}
	metadata := manager.ShowDatabases()
	found := false
	for _, row := range metadata.Rows {
		if row[0] != "replace_me" {
			continue
		}
		found = true
		if row[len(row)-1] != "CYPHER 25" {
			t.Fatalf("replacement default language = %#v", row[len(row)-1])
		}
		for index, column := range metadata.Columns {
			if column == "options" && !reflect.DeepEqual(row[index], map[string]any{"txLogEnrichment": "DIFF"}) {
				t.Fatalf("replacement options = %#v", row[index])
			}
		}
	}
	if !found {
		t.Fatal("replacement database missing from SHOW DATABASES")
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE DATABASE new_database`); err != nil || !handled || !manager.HasDatabase("new_database") {
		t.Fatalf("CREATE OR REPLACE of absent database: handled=%v exists=%v err=%v", handled, manager.HasDatabase("new_database"), err)
	}
	topologyQuery := `CREATE OR REPLACE DATABASE topology_replace SET TOPOLOGY 1 PRIMARY 0 SECONDARIES OPTIONS {txLogEnrichment: 'OFF'}`
	if _, handled, err := server.executeAdminQuery(topologyQuery); err != nil || !handled || !manager.HasDatabase("topology_replace") {
		t.Fatalf("CREATE OR REPLACE topology/options ordering: handled=%v exists=%v err=%v", handled, manager.HasDatabase("topology_replace"), err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE DATABASE replace_me`); err != nil || !handled {
		t.Fatalf("replace with default language: handled=%v err=%v", handled, err)
	}
	if _, err := manager.QueryParams("replace_me", `LET value = 1 RETURN value`, nil); err == nil {
		t.Fatal("replacement without DEFAULT LANGUAGE retained the old Cypher 25 setting")
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE DATABASE gql`); !handled || err == nil || !manager.HasDatabase("gql") {
		t.Fatalf("replacing the default database should fail without removing it: handled=%v exists=%v err=%v", handled, manager.HasDatabase("gql"), err)
	}
	if requirement, ok := adminPrivilegeRequirement(`CREATE OR REPLACE DATABASE replace_me`); !ok || requirement.Action != "CREATE DATABASE" {
		t.Fatalf("CREATE OR REPLACE authorization requirement = %#v, %v", requirement, ok)
	}
}

func TestCreateOrReplaceAliasRoutesPersistsAndRequiresDropPrivilege(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"operator": {Password: "secret", Roles: []string{"alias_operator"}},
	})
	server.rolePrivileges["alias_operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "CREATE ALIAS"}}
	operator := &connState{principal: "operator", roles: []string{"alias_operator"}, database: "gql"}
	query := `CREATE OR REPLACE ALIAS reports FOR DATABASE reporting`
	if err := server.authorizeQuery(operator, query); err == nil {
		t.Fatal("CREATE OR REPLACE ALIAS succeeded without DROP ALIAS")
	}
	server.rolePrivileges["alias_operator"] = append(server.rolePrivileges["alias_operator"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "DROP ALIAS"})
	if err := server.authorizeQuery(operator, query); err != nil {
		t.Fatalf("CREATE OR REPLACE ALIAS rejected with CREATE and DROP grants: %v", err)
	}

	for _, statement := range []string{
		`CREATE DATABASE analytics`,
		`CREATE DATABASE reporting`,
		`CREATE ALIAS reports FOR DATABASE analytics`,
		`CREATE OR REPLACE ALIAS reports FOR DATABASE reporting PROPERTIES {generation: 2}`,
	} {
		if _, handled, err := server.executeAdminQuery(statement); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", statement, handled, err)
		}
	}
	if _, err := manager.QueryParams("gql", `USE reports CREATE (:AliasReplacement)`, nil); err != nil {
		t.Fatalf("replacement alias did not route to reporting: %v", err)
	}
	rows, err := manager.QueryParams("reporting", `MATCH (n:AliasReplacement) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("replacement target rows=%#v err=%v", rows, err)
	}
	for _, statement := range []string{
		`CREATE OR REPLACE ALIAS reports FOR DATABASE remote_reporting AT 'bolt+s://127.0.0.1:17687' USER service PASSWORD 'secret'`,
		`CREATE OR REPLACE ALIAS reports FOR DATABASE analytics`,
	} {
		if _, handled, err := server.executeAdminQuery(statement); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", statement, handled, err)
		}
	}
	if manager.IsRemoteAlias("reports") {
		t.Fatal("local replacement did not remove the previous remote alias")
	}
	if requirement, ok := adminPrivilegeRequirement(query); !ok || requirement.Action != "CREATE ALIAS" {
		t.Fatalf("replacement authorization base requirement = %#v, %v", requirement, ok)
	}
}

func TestCreateDatabaseFromLocalSeedArchive(t *testing.T) {
	sourceManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sourceManager.Close()
	if _, err := sourceManager.QueryParams("gql", `CREATE (:Seeded {source: 'archive'})`, nil); err != nil {
		t.Fatalf("seed archive source graph: %v", err)
	}
	source, err := sourceManager.Get("gql")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "source.gqlb")
	if err := source.BackupArchive(archive); err != nil {
		t.Fatalf("create seed archive: %v", err)
	}
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	seedURI := (&url.URL{Scheme: "file", Path: archive}).String()
	query := fmt.Sprintf(`CREATE DATABASE seeded OPTIONS {seedURI: %q, txLogEnrichment: 'FULL'}`, seedURI)
	if _, handled, err := server.executeAdminQuery(query); !handled || err != nil {
		t.Fatalf("CREATE DATABASE from seedURI: handled=%v err=%v", handled, err)
	}
	rows, err := manager.QueryParams("seeded", `MATCH (n:Seeded) RETURN n.source`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"archive"}}) {
		t.Fatalf("seeded graph = %#v err=%v", rows, err)
	}
	for _, row := range manager.ShowDatabases().Rows {
		if row[0] == "seeded" {
			options := row[11].(map[string]any)
			if _, persisted := options["seedURI"]; persisted || options["txLogEnrichment"] != "FULL" {
				t.Fatalf("seed options persisted incorrectly: %#v", options)
			}
		}
	}
	invalidSeed := filepath.Join(t.TempDir(), "not-an-archive.gqlb")
	if err := os.WriteFile(invalidSeed, []byte("not a database archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalidURI := (&url.URL{Scheme: "file", Path: invalidSeed}).String()
	replace := fmt.Sprintf(`CREATE OR REPLACE DATABASE seeded OPTIONS {seedURI: %q}`, invalidURI)
	if _, handled, err := server.executeAdminQuery(replace); !handled || err == nil {
		t.Fatalf("invalid replacement seed: handled=%v err=%v", handled, err)
	}
	rows, err = manager.QueryParams("seeded", `MATCH (n:Seeded) RETURN n.source`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"archive"}}) {
		t.Fatalf("invalid seed damaged existing database: %#v err=%v", rows, err)
	}
}

func TestCreateOrReplaceCompositeDatabaseAndCrossTypeReplacement(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	if err := manager.Create("switchable"); err != nil {
		t.Fatal(err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE COMPOSITE DATABASE switchable SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {} WAIT`); !handled || err != nil {
		t.Fatalf("standard-to-composite replacement: handled=%v err=%v", handled, err)
	}
	if !manager.IsCompositeDatabase("switchable") {
		t.Fatal("standard database was not replaced by a composite database")
	}
	if err := manager.CreateCompositeAlias("switchable.constituent", "gql"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("switchable", `LET marker = 25 RETURN marker`, nil); err != nil {
		t.Fatalf("composite default language was not applied: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE COMPOSITE DATABASE switchable`); !handled || err != nil {
		t.Fatalf("replace existing composite: handled=%v err=%v", handled, err)
	}
	for _, row := range manager.ShowAliases().Rows {
		if row[0] == "switchable.constituent" {
			t.Fatal("replacing a composite retained its old constituent alias")
		}
	}
	if _, err := manager.QueryParams("switchable", `LET marker = 25 RETURN marker`, nil); err == nil {
		t.Fatal("composite replacement retained its old Cypher 25 default")
	}
	if _, handled, err := server.executeAdminQuery(`CREATE OR REPLACE DATABASE switchable`); !handled || err != nil {
		t.Fatalf("composite-to-standard replacement: handled=%v err=%v", handled, err)
	}
	if manager.IsCompositeDatabase("switchable") || !manager.HasDatabase("switchable") {
		t.Fatal("composite database was not replaced by a standard database")
	}
	if _, err := manager.QueryParams("switchable", `LET marker = 25 RETURN marker`, nil); err == nil {
		t.Fatal("standard replacement retained the composite Cypher 25 default")
	}
}

func TestCreateCompositeDatabaseOptionsLanguageAndIdempotency(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	if _, handled, err := server.executeAdminQuery(`CREATE COMPOSITE DATABASE federated SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {} WAIT`); !handled || err != nil {
		t.Fatalf("create composite with options/language: handled=%v err=%v", handled, err)
	}
	if _, err := manager.QueryParams("federated", `LET marker = 25 RETURN marker`, nil); err != nil {
		t.Fatalf("composite default language was not applied: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE COMPOSITE DATABASE federated IF NOT EXISTS DEFAULT LANGUAGE CYPHER 5 OPTIONS {} NOWAIT`); !handled || err != nil {
		t.Fatalf("idempotent composite create: handled=%v err=%v", handled, err)
	}
	if _, err := manager.QueryParams("federated", `LET marker = 25 RETURN marker`, nil); err != nil {
		t.Fatalf("IF NOT EXISTS changed the existing default language: %v", err)
	}
}

func TestCompositeDatabaseCreationAcceptsEscapedQuotedNames(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	const databaseName = "sales`west"
	for _, query := range []string{
		"CREATE COMPOSITE DATABASE `sales``west` SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {} WAIT",
		"CREATE OR REPLACE COMPOSITE DATABASE `sales``west` DEFAULT LANGUAGE CYPHER 25 OPTIONS {} WAIT",
	} {
		if _, handled, err := server.executeAdminQuery(query); !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
		if !manager.IsCompositeDatabase(databaseName) {
			t.Fatalf("quoted database name %q was not stored correctly", databaseName)
		}
		if _, err := manager.QueryParams(databaseName, `LET marker = 25 RETURN marker`, nil); err != nil {
			t.Fatalf("quoted database default language was not applied: %v", err)
		}
	}
	for _, query := range []string{
		"CREATE COMPOSITE DATABASE `sales``west`",
		"CREATE OR REPLACE COMPOSITE DATABASE `sales``west`",
	} {
		requirement, ok := adminPrivilegeRequirement(query)
		if !ok || requirement.Action != "CREATE COMPOSITE DATABASE" || requirement.Element != databaseName {
			t.Errorf("privilege requirement for %s = %#v, %v", query, requirement, ok)
		}
	}
	secured := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"catalog-admin"}}},
		rolePrivileges: map[string][]Privilege{"catalog-admin": {
			{Effect: "GRANT", Scope: "DBMS", Action: "CREATE COMPOSITE DATABASE"},
			{Effect: "GRANT", Scope: "DBMS", Action: "DROP COMPOSITE DATABASE"},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"catalog-admin"}, database: "gql"}
	if err := secured.authorizeQuery(requester, "CREATE OR REPLACE COMPOSITE DATABASE `sales``west`"); err != nil {
		t.Fatalf("quoted composite replacement was not authorized by matching catalog grants: %v", err)
	}
	if err := manager.CreateCompositeAlias(databaseName+".constituent", "gql"); err != nil {
		t.Fatal(err)
	}
	dropQuery := "DROP COMPOSITE DATABASE `sales``west` CASCADE ALIASES"
	if requirement, ok := adminPrivilegeRequirement(dropQuery); !ok || requirement.Action != "DROP COMPOSITE DATABASE" || requirement.Element != databaseName {
		t.Fatalf("quoted composite drop requirement = %#v, %v", requirement, ok)
	}
	if _, handled, err := server.executeAdminQuery(dropQuery); !handled || err != nil || manager.IsCompositeDatabase(databaseName) {
		t.Fatalf("quoted composite drop: handled=%v err=%v stillExists=%v", handled, err, manager.IsCompositeDatabase(databaseName))
	}
}

func TestStandardDatabaseCreationAcceptsEscapedQuotedNames(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	const databaseName = "regional`north"
	for _, query := range []string{
		"CREATE DATABASE `regional``north` OPTIONS {txLogEnrichment: 'FULL'} WAIT",
		"CREATE OR REPLACE DATABASE `regional``north` SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {txLogEnrichment: 'DIFF'} WAIT",
	} {
		if _, handled, err := server.executeAdminQuery(query); !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
		if !manager.HasDatabase(databaseName) {
			t.Fatalf("quoted database name %q was not stored", databaseName)
		}
	}
	if _, err := manager.QueryParams(databaseName, `LET marker = 25 RETURN marker`, nil); err != nil {
		t.Fatalf("quoted database default language was not applied: %v", err)
	}
	changeLanguage := "ALTER DATABASE `regional``north` SET DEFAULT LANGUAGE CYPHER 5"
	requirement, ok := adminPrivilegeRequirement(changeLanguage)
	if !ok || requirement.Action != "SET DATABASE DEFAULT LANGUAGE" || requirement.Element != databaseName {
		t.Fatalf("quoted default-language requirement = %#v, %v", requirement, ok)
	}
	languageServer := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"language-manager"}}},
		rolePrivileges: map[string][]Privilege{"language-manager": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "SET DATABASE DEFAULT LANGUAGE", Graph: "*"},
		}},
	}
	if err := languageServer.authorizeQuery(&connState{principal: "alice", roles: []string{"language-manager"}, database: "gql"}, changeLanguage); err != nil {
		t.Fatalf("quoted database-scoped default-language grant rejected: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(changeLanguage); !handled || err != nil {
		t.Fatalf("quoted default-language change: handled=%v err=%v", handled, err)
	}
	if _, err := manager.QueryParams(databaseName, `LET marker = 25 RETURN marker`, nil); err == nil {
		t.Fatal("quoted ALTER DATABASE did not update the selected database's default language")
	}
	for _, query := range []string{
		"CREATE DATABASE `regional``north`",
		"CREATE OR REPLACE DATABASE `regional``north`",
	} {
		if requirement, ok := adminPrivilegeRequirement(query); !ok || requirement.Action != "CREATE DATABASE" {
			t.Errorf("privilege requirement for %s = %#v, %v", query, requirement, ok)
		}
	}
	secured := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"catalog-admin"}}},
		rolePrivileges: map[string][]Privilege{"catalog-admin": {
			{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"catalog-admin"}, database: "gql"}
	query := "CREATE OR REPLACE DATABASE `regional``north`"
	if err := secured.authorizeQuery(requester, query); err == nil {
		t.Fatal("quoted database replacement succeeded without DROP DATABASE privilege")
	}
	secured.rolePrivileges["catalog-admin"] = append(secured.rolePrivileges["catalog-admin"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "DROP DATABASE"})
	if err := secured.authorizeQuery(requester, query); err != nil {
		t.Fatalf("quoted database replacement rejected with matching grants: %v", err)
	}
	dropQuery := "DROP DATABASE `regional``north`"
	if requirement, ok := adminPrivilegeRequirement(dropQuery); !ok || requirement.Action != "DROP DATABASE" || requirement.Element != databaseName {
		t.Fatalf("quoted database drop requirement = %#v, %v", requirement, ok)
	}
	if _, handled, err := server.executeAdminQuery(dropQuery); !handled || err != nil || manager.HasDatabase(databaseName) {
		t.Fatalf("quoted database drop: handled=%v err=%v stillExists=%v", handled, err, manager.HasDatabase(databaseName))
	}
}

func TestExecuteAlterDefaultLanguageCoversTargetsAndErrorPaths(t *testing.T) {
	if result, handled, err := executeAlterDefaultLanguage(nil, "RETURN 1"); result != nil || handled || err != nil {
		t.Fatalf("unrelated query result=%#v handled=%v err=%v", result, handled, err)
	}
	if result, handled, err := executeAlterDefaultLanguage(nil, "ALTER DATABASE gql SET DEFAULT LANGUAGE CYPHER 25"); result != nil || !handled || err == nil {
		t.Fatalf("missing catalog result=%#v handled=%v err=%v", result, handled, err)
	}

	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if result, handled, err := executeAlterDefaultLanguage(manager, "ALTER DATABASE absent IF EXISTS SET DEFAULT LANGUAGE CYPHER 25"); result == nil || !handled || err != nil {
		t.Fatalf("missing IF EXISTS target result=%#v handled=%v err=%v", result, handled, err)
	}
	if err := manager.Create("quoted`database"); err != nil {
		t.Fatalf("create quoted-name target: %v", err)
	}
	if result, handled, err := executeAlterDefaultLanguage(manager, "ALTER DATABASE `quoted``database` SET DEFAULT LANGUAGE CYPHER 5"); result == nil || !handled || err != nil {
		t.Fatalf("quoted target result=%#v handled=%v err=%v", result, handled, err)
	}
	if _, err := manager.QueryParams("quoted`database", `LET marker = 25 RETURN marker`, nil); err == nil {
		t.Fatal("quoted target did not persist its new default language")
	}
}

func TestAlterAliasSyntaxRoutesAndPersists(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	for _, query := range []string{"CREATE DATABASE analytics", "CREATE ALIAS reports FOR DATABASE gql PROPERTIES {tag: 'local'}", "CREATE COMPOSITE DATABASE federated", "CREATE ALIAS federated.reports FOR DATABASE gql PROPERTIES {version: 1}", "CREATE ALIAS remote FOR DATABASE gql AT 'bolt://127.0.0.1:7687' USER alice PASSWORD 'old-secret' DRIVER {ssl_enforced: false, connection_timeout: duration({seconds: 4}), connection_pool_max_size: 5} DEFAULT LANGUAGE CYPHER 25"} {
		if _, handled, err := server.executeAdminQuery(query); err != nil || !handled {
			t.Fatalf("%s handled=%v err=%v", query, handled, err)
		}
	}
	for _, query := range []string{
		"ALTER ALIAS reports SET DATABASE TARGET analytics",
		"ALTER ALIAS reports SET DATABASE PROPERTIES {tag: 'updated'}",
		"ALTER ALIAS federated.reports SET DATABASE TARGET analytics PROPERTIES {version: 2}",
		"ALTER ALIAS remote SET DATABASE TARGET gql AT 'bolt://127.0.0.1:17687' USER bob PASSWORD 'new-secret' DRIVER {ssl_enforced: false, connection_timeout: duration({minutes: 1}), logging_level: 'warn'} DEFAULT LANGUAGE CYPHER 5 PROPERTIES {region: 'west'}",
	} {
		if alterAliasRE.FindStringSubmatch(query) == nil {
			t.Fatalf("ALTER ALIAS parser did not match %q", query)
		}
		if _, handled, err := server.executeAdminQuery(query); err != nil || !handled {
			t.Fatalf("%s handled=%v err=%v", query, handled, err)
		}
	}
	if manager.CanonicalName("reports") != "analytics" || manager.CanonicalName("federated.reports") != "analytics" {
		t.Fatal("ALTER ALIAS did not change query routing")
	}
	shown := manager.ShowAliases()
	if shown.RowCount() != 3 {
		t.Fatalf("SHOW ALIASES rows = %#v", shown.Rows)
	}
	remoteFound := false
	for _, row := range shown.Rows {
		if row[0] == "reports" && row[6].(map[string]any)["tag"] != "updated" {
			t.Fatalf("local alias properties = %#v", row[6])
		}
		if row[0] == "remote" {
			driver, driverOK := row[5].(map[string]any)
			remoteFound = row[3] == "bolt://127.0.0.1:17687" && row[4] == "bob" && driverOK && driver["connection_timeout"] == cypher.DurationValue{Seconds: 60} && driver["logging_level"] == "WARN" && row[6].(map[string]any)["region"] == "west" && row[7] == "CYPHER 5"
		}
	}
	if !remoteFound {
		t.Fatalf("SHOW ALIASES did not expose updated remote settings: %#v", shown.Rows)
	}
	for _, row := range shown.Rows {
		if row[0] == "federated.reports" {
			if got := row[6].(map[string]any)["version"]; got != int64(2) {
				t.Fatalf("altered composite properties = %#v", row[6])
			}
		}
	}
	if _, handled, err := server.executeAdminQuery("ALTER ALIAS reports IF EXISTS SET DATABASE TARGET missing"); err == nil || !handled {
		t.Fatalf("IF EXISTS incorrectly suppressed target-database validation error: handled=%v err=%v match=%v", handled, err, alterAliasRE.FindStringSubmatch("ALTER ALIAS reports IF EXISTS SET DATABASE TARGET missing"))
	}
	if _, handled, err := server.executeAdminQuery("ALTER ALIAS absent IF EXISTS SET DATABASE TARGET analytics"); err != nil || !handled {
		t.Fatalf("ALTER ALIAS IF EXISTS missing alias handled=%v err=%v", handled, err)
	}
}

func TestQuotedAliasIdentifiersRoundTripThroughAdministration(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("sales`west"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("federated data"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "test")
	for _, query := range []string{
		"CREATE ALIAS `monthly``report` FOR DATABASE `sales``west`",
		"CREATE ALIAS `federated data`.`north``report` FOR DATABASE `gql`",
		"CREATE ALIAS `remoteArchive` FOR DATABASE `remote target` AT 'bolt+s://127.0.0.1:7687' USER `serviceAccount` PASSWORD 'example-secret'",
	} {
		if _, handled, err := server.executeAdminQuery(query); !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
	}
	wantAliases := map[string]string{
		"monthly`report":              "sales`west",
		"federated data.north`report": "gql",
		"remoteArchive":               "remote target",
	}
	for _, row := range manager.ShowAliases().Rows {
		name, databaseName := row[0].(string), row[1].(string)
		if wantAliases[name] != databaseName {
			t.Errorf("alias %q targets %q, want %q", name, databaseName, wantAliases[name])
		}
		delete(wantAliases, name)
	}
	if len(wantAliases) != 0 {
		t.Fatalf("quoted aliases were not stored: %#v", wantAliases)
	}
	if requirement, ok := adminPrivilegeRequirement("DROP ALIAS `monthly``report`"); !ok || requirement.Action != "DROP ALIAS" || requirement.Element != "monthly`report" {
		t.Fatalf("quoted DROP ALIAS privilege requirement = %#v, %v", requirement, ok)
	}
	for query, expected := range map[string][2]string{
		"CREATE ALIAS `monthly``report` FOR DATABASE `sales``west`":                                                                              {"CREATE ALIAS", "sales`west"},
		"CREATE ALIAS `federated data`.`north``report` FOR DATABASE `gql`":                                                                       {"CREATE ALIAS", "gql"},
		"CREATE ALIAS `remoteArchive` FOR DATABASE `remote target` AT 'bolt+s://127.0.0.1:7687' USER `serviceAccount` PASSWORD 'example-secret'": {"CREATE ALIAS", "remote target"},
		"ALTER ALIAS `monthly``report` SET DATABASE TARGET `gql`":                                                                                {"ALTER ALIAS", "monthly`report"},
		"DROP ALIAS `monthly``report` FOR DATABASE":                                                                                              {"DROP ALIAS", "monthly`report"},
	} {
		requirement, ok := adminPrivilegeRequirement(query)
		if !ok || requirement.Action != expected[0] || requirement.Element != expected[1] {
			t.Errorf("privilege requirement for %s = %#v, %v", query, requirement, ok)
		}
	}
	if _, handled, err := server.executeAdminQuery("ALTER ALIAS `monthly``report` SET DATABASE TARGET `gql`"); !handled || err != nil {
		t.Fatalf("quoted ALTER ALIAS: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery("DROP ALIAS `monthly``report` FOR DATABASE"); !handled || err != nil {
		t.Fatalf("quoted DROP ALIAS: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery("DROP ALIAS `federated data`.`north``report` IF EXISTS FOR DATABASE"); !handled || err != nil {
		t.Fatalf("quoted composite DROP ALIAS: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery("DROP ALIAS `remoteArchive`"); !handled || err != nil {
		t.Fatalf("quoted remote DROP ALIAS: handled=%v err=%v", handled, err)
	}
	if rows := manager.ShowAliases().Rows; len(rows) != 0 {
		t.Fatalf("quoted alias DROP left catalog rows: %#v", rows)
	}
}

func TestShowDefaultDatabaseAndAuthorization(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE analytics`); err != nil || !handled {
		t.Fatalf("CREATE DATABASE handled=%v err=%v", handled, err)
	}
	result, handled, err := server.executeAdminQuery(`SHOW DEFAULT DATABASE`)
	if err != nil || !handled || result.RowCount() != 1 || result.Rows[0][0] != "gql" {
		t.Fatalf("SHOW DEFAULT DATABASE = %#v handled=%v err=%v", result, handled, err)
	}
	projected, handled, err := server.executeAdminQuery(`SHOW DEFAULT DATABASE YIELD name, default RETURN name AS database, default`)
	if err != nil || !handled || !reflect.DeepEqual(projected.Columns, []string{"database", "default"}) ||
		!reflect.DeepEqual(projected.Rows, [][]any{{"gql", true}}) {
		t.Fatalf("projected SHOW DEFAULT DATABASE = %#v handled=%v err=%v", projected, handled, err)
	}

	secured := NewServerWithManagerUsers(manager, "test", map[string]User{"alice": {Roles: []string{"catalog-reader"}}})
	requester := &connState{principal: "alice", roles: []string{"catalog-reader"}, database: "gql"}
	if err := secured.authorizeQuery(requester, `SHOW DEFAULT DATABASE`); err == nil {
		t.Fatal("SHOW DEFAULT DATABASE bypassed SHOW DATABASE privilege authorization")
	}
	if requirement, ok := adminPrivilegeRequirement(`SHOW DEFAULT DATABASE`); !ok || requirement.Scope != "DBMS" || requirement.Action != "SHOW DATABASE" {
		t.Fatalf("SHOW DEFAULT DATABASE privilege requirement = %#v, %v", requirement, ok)
	}
	secured.rolePrivileges = map[string][]Privilege{"catalog-reader": {{Effect: "GRANT", Scope: "DBMS", Action: "SHOW DATABASE"}}}
	if err := secured.authorizeQuery(requester, `SHOW DEFAULT DATABASE`); err != nil {
		t.Fatalf("SHOW DATABASE grant rejected SHOW DEFAULT DATABASE: %v", err)
	}
}

func TestSetDefaultDatabaseProcedureRequiresSystemAndPersists(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE analytics`); err != nil || !handled {
		t.Fatalf("CREATE DATABASE handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery(`STOP DATABASE gql`); err != nil || !handled {
		t.Fatalf("STOP DATABASE handled=%v err=%v", handled, err)
	}
	requester := &connState{database: "system"}
	result, handled, err := server.executeAdminQueryFor(requester, `CALL dbms.setDefaultDatabase('analytics')`)
	if err != nil || !handled || result == nil || !reflect.DeepEqual(result.Columns, []string{"result"}) ||
		result.RowCount() != 1 || !strings.Contains(fmt.Sprint(result.Rows[0][0]), "analytics") {
		t.Fatalf("set default result=%#v handled=%v err=%v", result, handled, err)
	}
	show, handled, err := server.executeAdminQuery(`SHOW DEFAULT DATABASE`)
	if err != nil || !handled || show.RowCount() != 1 || show.Rows[0][0] != "analytics" {
		t.Fatalf("SHOW DEFAULT DATABASE = %#v handled=%v err=%v", show, handled, err)
	}
	if _, handled, err := server.executeAdminQueryFor(&connState{database: "gql"}, `CALL dbms.setDefaultDatabase('analytics')`); !handled || err == nil || !strings.Contains(err.Error(), "system database") {
		t.Fatalf("non-system set default handled=%v err=%v", handled, err)
	}
	secured := NewServerWithManagerUsers(manager, "test", map[string]User{
		"reader": {Roles: []string{"reader"}},
		"admin":  {Roles: []string{"admin"}},
	})
	if err := secured.authorizeQuery(&connState{principal: "reader", roles: []string{"reader"}, database: "system"}, `CALL dbms.setDefaultDatabase('analytics')`); err == nil {
		t.Fatal("reader was allowed to change the default database")
	}
	if err := secured.authorizeQuery(&connState{principal: "admin", roles: []string{"admin"}, database: "system"}, `CALL dbms.setDefaultDatabase('analytics')`); err != nil {
		t.Fatalf("admin was denied default-database procedure: %v", err)
	}
	if _, handled, err := server.executeAdminQueryFor(requester, `CALL dbms.setDefaultDatabase($name)`); !handled || err == nil {
		t.Fatalf("missing procedure parameter handled=%v err=%v", handled, err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatalf("reopen manager: %v", err)
	}
	defer manager.Close()
	if got := manager.DefaultName(); got != "analytics" {
		t.Fatalf("reopened default = %q", got)
	}
}

func TestCreateDatabaseTopologyAndWaitOptions(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	for _, query := range []string{
		`CREATE DATABASE topo_one TOPOLOGY 1 PRIMARY WAIT`,
		`CREATE DATABASE topo_zero_secondary SET TOPOLOGY 1 PRIMARY 0 SECONDARIES WAIT`,
		`CREATE DATABASE topo_options_after_topology SET TOPOLOGY 1 PRIMARY 0 SECONDARIES OPTIONS {txLogEnrichment: 'FULL'} WAIT`,
	} {
		result, handled, err := server.executeAdminQuery(query)
		if err != nil || !handled || result == nil || !manager.HasDatabase(strings.Fields(query)[2]) {
			t.Fatalf("CREATE DATABASE topology %q: result=%#v handled=%v err=%v", query, result, handled, err)
		}
	}
	if requirement, ok := adminPrivilegeRequirement(`CREATE DATABASE topo_options_after_topology SET TOPOLOGY 1 PRIMARY 0 SECONDARIES OPTIONS {txLogEnrichment: 'FULL'} WAIT`); !ok || requirement.Scope != "DBMS" || requirement.Action != "CREATE DATABASE" {
		t.Fatalf("CREATE DATABASE topology/options privilege requirement = %#v, %v", requirement, ok)
	}
	if result, handled, err := server.executeAdminQuery(`ALTER DATABASE topo_zero_secondary SET TOPOLOGY 1 PRIMARY 0 SECONDARIES WAIT`); err != nil || !handled || result == nil {
		t.Fatalf("ALTER DATABASE topology = %#v handled=%v err=%v", result, handled, err)
	}
	if result, handled, err := server.executeAdminQuery(`ALTER DATABASE topo_zero_secondary IF EXISTS SET ACCESS READ ONLY WAIT 2 SECONDS`); err != nil || !handled || result == nil {
		t.Fatalf("ALTER DATABASE ACCESS WAIT = %#v handled=%v err=%v", result, handled, err)
	}
	if result, handled, err := server.executeAdminQuery(`ALTER DATABASE missing_access IF EXISTS SET ACCESS READ WRITE NOWAIT`); err != nil || !handled || result == nil {
		t.Fatalf("ALTER DATABASE ACCESS IF EXISTS = %#v handled=%v err=%v", result, handled, err)
	}
	server.awaitPendingDatabases("missing_access") // NOWAIT still writes to the temporary directory
	if requirement, ok := adminPrivilegeRequirement(`ALTER DATABASE topo_zero_secondary SET TOPOLOGY 1 PRIMARY 0 SECONDARIES`); !ok || requirement.Scope != "DATABASE" || requirement.Action != "ALTER DATABASE" || requirement.Element != "topo_zero_secondary" {
		t.Fatalf("ALTER DATABASE topology privilege requirement = %#v, %v", requirement, ok)
	}
	for _, query := range []string{
		`CREATE DATABASE topo_two TOPOLOGY 2 PRIMARIES NOWAIT`,
		`CREATE DATABASE topo_two_secondaries TOPOLOGY 1 PRIMARY 2 SECONDARIES WAIT`,
	} {
		_, handled, err := server.executeAdminQuery(query)
		if !handled || err == nil {
			t.Fatalf("unsupported replicated topology %q: handled=%v err=%v", query, handled, err)
		}
		if manager.HasDatabase(strings.Fields(query)[2]) {
			t.Fatalf("rejected topology created database: %q", query)
		}
	}
}

func TestDropDatabaseRestrictsAliasesUnlessCascadeAndRequiresDropAlias(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("analytics_local", "analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"admin":        {Roles: []string{"admin"}},
		"db_only":      {Roles: []string{"db_droppers"}},
		"db_and_alias": {Roles: []string{"db_droppers", "alias_droppers"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "system"}
	for _, command := range []string{
		"CREATE ROLE db_droppers",
		"CREATE ROLE alias_droppers",
		"GRANT DROP DATABASE ON DBMS TO db_droppers",
		"GRANT DROP ALIAS ON DBMS TO alias_droppers",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin command %q: handled=%v err=%v", command, handled, err)
		}
	}
	dbOnly := &connState{principal: "db_only", roles: []string{"db_droppers"}, database: "system"}
	cascade := `DROP DATABASE analytics CASCADE ALIASES`
	if err := server.authorizeQuery(dbOnly, cascade); err == nil {
		t.Fatal("CASCADE ALIASES succeeded without DROP ALIAS privilege")
	}
	if _, handled, err := server.executeAdminQuery(`DROP DATABASE analytics`); !handled || err == nil {
		t.Fatalf("default DROP with targeting local alias: handled=%v err=%v, want alias restriction", handled, err)
	}
	if !manager.HasDatabase("analytics") {
		t.Fatal("restricted DROP removed the database")
	}
	operator := &connState{principal: "db_and_alias", roles: []string{"db_droppers", "alias_droppers"}, database: "system"}
	if err := server.authorizeQuery(operator, cascade); err != nil {
		t.Fatalf("CASCADE ALIASES with both privileges: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(cascade); err != nil || !handled {
		t.Fatalf("CASCADE ALIASES: handled=%v err=%v", handled, err)
	}
	if manager.HasDatabase("analytics") {
		t.Fatal("CASCADE ALIASES did not remove the database")
	}
	if _, err := manager.Get("analytics_local"); err == nil {
		t.Fatal("CASCADE ALIASES left the local alias resolvable")
	}
}

func TestDropDatabaseDumpAndDestroySyntax(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	for _, name := range []string{"dump_syntax", "destroy_syntax"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, handled, err := server.executeAdminQuery(`DROP DATABASE dump_syntax DUMP DATA WAIT`); err != nil || !handled {
		t.Fatalf("DROP DATABASE DUMP DATA: handled=%v err=%v", handled, err)
	}
	dumps, err := filepath.Glob(filepath.Join(root, "dumps", "dump_syntax-*.gqlb"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("DROP DATABASE dump paths=%v err=%v", dumps, err)
	}
	if _, handled, err := server.executeAdminQuery(`DROP DATABASE destroy_syntax DESTROY DATA WAIT`); err != nil || !handled {
		t.Fatalf("DROP DATABASE DESTROY DATA: handled=%v err=%v", handled, err)
	}
	if tombstones, err := filepath.Glob(filepath.Join(root, ".dropped-destroy_syntax-*")); err != nil || len(tombstones) != 0 {
		t.Fatalf("DESTROY DATA tombstones=%v err=%v", tombstones, err)
	}
}

func TestAlterCompositeDatabaseAccessIsRejectedWithoutMutation(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "test")
	query := `ALTER DATABASE federated SET ACCESS READ ONLY`
	if requirement, ok := adminPrivilegeRequirement(query); !ok || requirement.Action != "SET DATABASE ACCESS" {
		t.Fatalf("composite access command requirement = %#v, %v; it must remain classified as standard-database access", requirement, ok)
	}
	_, handled, err := server.executeAdminQuery(query)
	if !handled || err == nil || !strings.Contains(err.Error(), "composite database") {
		t.Fatalf("ALTER DATABASE composite SET ACCESS = handled:%v err:%v; want explicit composite-database rejection", handled, err)
	}
	if !manager.IsCompositeDatabase("federated") {
		t.Fatal("rejected access alteration changed the composite catalog entry")
	}
}

func TestCreateDatabaseTopologyPlacesAndSyncsSecondary(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "secondary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("secondary", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"toposecondary"}}); err != nil {
		t.Fatal(err)
	}
	secondReplicaManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondReplicaManager.Close()
	secondReplicaServer := NewServerWithManager(secondReplicaManager, "secondary-2")
	secondReplicaListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondReplicaServer.Serve(secondReplicaListener)
	defer secondReplicaListener.Close()
	secondReplicaAddress := fmt.Sprintf("bolt://127.0.0.1:%d", secondReplicaListener.Addr().(*net.TCPAddr).Port)
	secondServerID, err := manager.CreateServer("secondary-2", secondReplicaAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(secondServerID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"toposecondary"}}); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "primary")
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE toposecondary TOPOLOGY 1 PRIMARY 3 SECONDARIES`); err == nil || !handled {
		t.Fatalf("CREATE DATABASE with insufficient secondary capacity: handled=%v err=%v", handled, err)
	}
	if manager.HasDatabase("toposecondary") || secondaryManager.HasDatabase("toposecondary") || secondReplicaManager.HasDatabase("toposecondary") {
		t.Fatal("failed topology request retained a primary or provisioned secondary database")
	}
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE toposecondary TOPOLOGY 1 PRIMARY 2 SECONDARIES WAIT`); err != nil || !handled {
		t.Fatalf("CREATE DATABASE with primary and secondary: handled=%v err=%v", handled, err)
	}
	rows := manager.ShowServers().Rows
	var hostingByID = map[string][]any{}
	for _, row := range rows {
		if row[0] == serverID || row[0] == secondServerID {
			hostingByID[row[0].(string)], _ = row[5].([]any)
		}
	}
	if !reflect.DeepEqual(hostingByID[serverID], []any{"toposecondary"}) || !reflect.DeepEqual(hostingByID[secondServerID], []any{"toposecondary"}) {
		t.Fatalf("secondary not shown as hosting database: %#v", rows)
	}
	if _, err := manager.QueryParams("toposecondary", `CREATE (:TopologyReplica {value: "synced"})`, nil); err != nil {
		t.Fatal(err)
	}
	result, err := secondaryManager.QueryParams("toposecondary", `MATCH (n:TopologyReplica) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"synced"}}) {
		t.Fatalf("created secondary did not receive committed data: %#v err=%v", result, err)
	}
	result, err = secondReplicaManager.QueryParams("toposecondary", `MATCH (n:TopologyReplica) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"synced"}}) {
		t.Fatalf("second secondary did not receive committed data: %#v err=%v", result, err)
	}
	if err := manager.SetDatabaseTopology("toposecondary", 1, 1); err != nil {
		t.Fatalf("reduce topology to one secondary: %v", err)
	}
	remaining := 0
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "secondary" || row[1] == "secondary-2" {
			if hosted, ok := row[5].([]any); ok && reflect.DeepEqual(hosted, []any{"toposecondary"}) {
				remaining++
			}
		}
	}
	if remaining != 1 {
		t.Fatalf("topology shrink retained %d secondary placements, want one: %#v", remaining, manager.ShowServers().Rows)
	}
	if err := manager.SetDatabaseTopology("toposecondary", 1, 0); err != nil {
		t.Fatalf("remove all secondary replicas: %v", err)
	}
	if secondaryManager.HasDatabase("toposecondary") || secondReplicaManager.HasDatabase("toposecondary") {
		t.Fatal("removed secondary placement left its database provisioned")
	}
}

func TestPromoteReplicaDatabaseProcedureMovesPrimaryAfterCommit(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("promotetarget"); err != nil {
		t.Fatal(err)
	}
	primary, err := manager.Get("promotetarget")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := primary.Query(`CREATE (:PromoteFixture {value: 42})`); err != nil {
		t.Fatal(err)
	}

	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "promotion-secondary")
	secondaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = secondaryServer.Serve(secondaryListener) }()
	t.Cleanup(func() { _ = secondaryListener.Close() })
	secondaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", secondaryListener.Addr().(*net.TCPAddr).Port)
	secondaryID, err := manager.CreateServer("promotion-secondary", secondaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(secondaryID, map[string]any{"allowedDatabases": []any{"promotetarget"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("promotetarget", secondaryID); err != nil {
		t.Fatalf("create secondary replica: %v", err)
	}

	server := NewServerWithManager(manager, "promotion-primary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	failed, err := session.Run(`CALL dbms.promoteReplicaDatabase('promotetarget', {}) WITH 1 / 0 AS failure RETURN failure`, nil)
	if err == nil {
		_, err = failed.Consume()
	}
	if err == nil {
		t.Fatal("query failure after promotion call was not reported")
	}
	var initialPlacement []any
	for _, row := range manager.ShowDatabases().Rows {
		if row[0] == "promotetarget" {
			initialPlacement = row
			break
		}
	}
	if len(initialPlacement) == 0 || initialPlacement[4] == secondaryAddress || initialPlacement[5] != "primary" {
		t.Fatalf("failed query changed replica promotion placement: %#v", initialPlacement)
	}
	result, err := session.Run(`CALL dbms.promoteReplicaDatabase('promotetarget', {})`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("promote replica procedure: %v", err)
	}

	var databaseRow []any
	for _, row := range manager.ShowDatabases().Rows {
		if row[0] == "promotetarget" {
			databaseRow = row
			break
		}
	}
	if len(databaseRow) == 0 || databaseRow[4] != secondaryAddress || databaseRow[5] != "primary" {
		t.Fatalf("promoted database placement = %#v; want remote server %q as primary", databaseRow, secondaryAddress)
	}
	dataSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "promotetarget"})
	defer dataSession.Close()
	dataResult, err := dataSession.Run(`MATCH (n:PromoteFixture) RETURN n.value`, nil)
	if err == nil {
		var values [][]any
		for dataResult.Next() {
			values = append(values, dataResult.Record().Values)
		}
		err = dataResult.Err()
		if err == nil && !reflect.DeepEqual(values, [][]any{{int64(42)}}) {
			t.Fatalf("promoted primary data = %#v; want the copied row", values)
		}
	}
	if err != nil {
		t.Fatalf("read promoted primary data: %v", err)
	}
}

func TestShowServersReportsManagedRemoteBoltAgent(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "remote-test-build")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("remote", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{}); err != nil {
		t.Fatal(err)
	}

	result := manager.ShowServersWithDetails()
	versionColumn := -1
	for index, column := range result.Columns {
		if column == "version" {
			versionColumn = index
		}
	}
	if versionColumn < 0 {
		t.Fatalf("SHOW SERVERS YIELD * columns omit version: %v", result.Columns)
	}
	for _, row := range result.Rows {
		if row[0] == serverID {
			if got, want := row[versionColumn], "Neo4j/remote-test-build"; got != want {
				t.Fatalf("SHOW SERVERS remote version = %#v, want %q", got, want)
			}
			return
		}
	}
	t.Fatalf("SHOW SERVERS omitted enabled remote server %q: %#v", serverID, result.Rows)
}

func TestServerLifecycleCommandsUnescapeQuotedNames(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	for _, query := range []string{
		`CREATE SERVER 'worker''s' ADDRESS 'localhost:7689'`,
		`ENABLE SERVER 'worker''s' OPTIONS {tags: ['zone-a']}`,
		`ALTER SERVER 'worker''s' SET OPTIONS {tags: ['zone-b']}`,
		`RENAME SERVER 'worker''s' TO 'worker''s renamed'`,
	} {
		if _, handled, err := server.executeAdminQuery(query); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
	}
	var found bool
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "worker's renamed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("escaped server name missing from SHOW SERVERS: %#v", manager.ShowServers().Rows)
	}
	if _, handled, err := server.executeAdminQuery(`DEALLOCATE DATABASES FROM SERVER 'worker''s renamed'`); err != nil || !handled {
		t.Fatalf("DEALLOCATE DATABASES with escaped server name: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery(`DROP SERVER 'worker''s renamed'`); err != nil || !handled {
		t.Fatalf("DROP SERVER with escaped server name: handled=%v err=%v", handled, err)
	}
}

func TestCreateDatabaseTopologyRoutesToEligiblePrimary(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "worker")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	server := NewServerWithManager(manager, "test")
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	if _, handled, err := server.executeAdminQuery(`CREATE SERVER 'worker' ADDRESS '` + address + `'`); err != nil || !handled {
		t.Fatalf("CREATE SERVER: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQuery(`ENABLE SERVER 'worker' OPTIONS {modeConstraint: 'PRIMARY', allowedDatabases: ['topologytarget']}`); err != nil || !handled {
		t.Fatalf("ENABLE SERVER: handled=%v err=%v", handled, err)
	}
	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "secondary")
	secondaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(secondaryListener)
	defer secondaryListener.Close()
	secondaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", secondaryListener.Addr().(*net.TCPAddr).Port)
	secondaryID, err := manager.CreateServer("secondary", secondaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(secondaryID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"topologytarget"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AlterServer("local", map[string]any{"deniedDatabases": []any{"topologytarget"}}); err != nil {
		t.Fatalf("exclude local primary for test database: %v", err)
	}
	if _, handled, err := server.executeAdminQuery(`CREATE DATABASE topologytarget TOPOLOGY 1 PRIMARY 1 SECONDARY WAIT`); err != nil || !handled {
		t.Fatalf("CREATE DATABASE with topology: handled=%v err=%v", handled, err)
	}
	servers := manager.ShowServers()
	allocated := false
	for _, row := range servers.Rows {
		if row[1] == "worker" {
			allocated = true
			if !reflect.DeepEqual(row[5], []any{"topologytarget"}) {
				t.Fatalf("requested primary was not allocated to worker: %#v", row)
			}
		}
		if row[0] == secondaryID && !reflect.DeepEqual(row[5], []any{"topologytarget"}) {
			t.Fatalf("secondary database was not provisioned/placed: %#v", row)
		}
	}
	if !allocated {
		t.Fatal("worker disappeared from SHOW SERVERS")
	}
	if _, err := manager.QueryParams("topologytarget", `CREATE (:RoutedByTopology {value: 42})`, nil); err != nil {
		t.Fatalf("write through selected primary: %v", err)
	}
	result, err := remoteManager.QueryParams("topologytarget", `MATCH (n:RoutedByTopology) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("database query did not execute on allocated primary: %#v err=%v", result, err)
	}
	if _, err := manager.QueryParams("topologytarget", `CYPHER 25 CREATE INDEX routed_prefixed_schema FOR (n:RoutedByTopology) ON (n.value)`, nil); err != nil {
		t.Fatalf("create prefixed schema on allocated primary: %v", err)
	}
	primaryIndexes, err := remoteManager.QueryParams("topologytarget", `SHOW INDEXES YIELD name WHERE name = 'routed_prefixed_schema' RETURN name`, nil)
	if err != nil || !reflect.DeepEqual(primaryIndexes.Rows, [][]any{{"routed_prefixed_schema"}}) {
		t.Fatalf("CYPHER-prefixed schema change missing on primary: %#v err=%v", primaryIndexes, err)
	}
	secondaryIndexes, err := secondaryManager.QueryParams("topologytarget", `SHOW INDEXES YIELD name WHERE name = 'routed_prefixed_schema' RETURN name`, nil)
	if err != nil {
		t.Fatalf("show schema on secondary after prefixed DDL: %v", err)
	}
	if !reflect.DeepEqual(secondaryIndexes.Rows, [][]any{{"routed_prefixed_schema"}}) {
		t.Fatalf("CYPHER-prefixed schema change was not synchronized to secondary: %#v", secondaryIndexes.Rows)
	}
	result, err = secondaryManager.QueryParams("topologytarget", `MATCH (n:RoutedByTopology) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("remote primary commit was not synchronized to secondary: %#v err=%v", result, err)
	}
	if _, err := secondaryManager.QueryParams("topologytarget", `CREATE (:RoutedByTopology {value: -1})`, nil); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("secondary accepted a direct write: %v", err)
	}
	secondaryDriver := newDriver(t, secondaryAddress)
	defer secondaryDriver.Close()
	readerSession := secondaryDriver.NewSession(neo4j.SessionConfig{DatabaseName: "topologytarget", AccessMode: neo4j.AccessModeRead})
	readerTx, err := readerSession.BeginTransaction()
	if err != nil {
		t.Fatalf("begin read transaction against secondary: %v", err)
	}
	readResult, err := readerTx.Run(`MATCH (n:RoutedByTopology) RETURN count(n)`, nil)
	if err == nil {
		_, err = readResult.Consume()
	}
	if err != nil {
		_ = readerTx.Rollback()
		t.Fatalf("read transaction against secondary failed: %v", err)
	}
	if err := readerTx.Commit(); err != nil {
		t.Fatalf("commit read transaction against secondary: %v", err)
	}
	if err := readerSession.Close(); err != nil {
		t.Fatal(err)
	}
	writerSession := secondaryDriver.NewSession(neo4j.SessionConfig{DatabaseName: "topologytarget", AccessMode: neo4j.AccessModeWrite})
	writeResult, err := writerSession.Run(`CREATE (:RoutedByTopology {value: -3})`, nil)
	if err == nil {
		_, err = writeResult.Consume()
	}
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("Bolt write against secondary error = %v, want read-only rejection", err)
	}
	if err := writerSession.Close(); err != nil {
		t.Fatal(err)
	}
	frontServer := NewServerWithManager(manager, "front")
	frontListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go frontServer.Serve(frontListener)
	defer frontListener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", frontListener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "topologytarget"})
	tx, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(`CREATE (:RoutedByTopology {value: 43})`, nil); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit explicit transaction on remote primary: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	result, err = secondaryManager.QueryParams("topologytarget", `MATCH (n:RoutedByTopology) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(42)}, {int64(43)}}) {
		t.Fatalf("explicit remote-primary commit was not synchronized: %#v err=%v", result, err)
	}
	if _, err := secondaryManager.QueryParams("topologytarget", `CREATE (:RoutedByTopology {value: -2})`, nil); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("secondary was not returned to read-only mode after replication: %v", err)
	}
	if err := manager.Drop("topologytarget"); err != nil {
		t.Fatalf("DROP DATABASE did not remove remote primary and replica copies: %v", err)
	}
	if manager.HasDatabase("topologytarget") || remoteManager.HasDatabase("topologytarget") || secondaryManager.HasDatabase("topologytarget") {
		t.Fatal("DROP DATABASE left a local, primary, or secondary database behind")
	}
	for _, row := range manager.ShowServers().Rows {
		if hosting, ok := row[5].([]any); ok {
			for _, database := range hosting {
				if database == "topologytarget" {
					t.Fatalf("DROP DATABASE left server placement: %#v", row)
				}
			}
		}
	}
}

func TestAllocatedDatabaseStartStopControlsManagedRemotePrimary(t *testing.T) {
	primaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer primaryManager.Close()
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "remote-worker")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)

	if err := primaryManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := primaryManager.QueryParams("analytics", `CREATE (:Lifecycle {value: 42})`, nil); err != nil {
		t.Fatal(err)
	}
	workerID, err := primaryManager.CreateServer("worker", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := primaryManager.EnableServer(workerID, map[string]any{"modeConstraint": "PRIMARY", "allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	var localID string
	for _, row := range primaryManager.ShowServers().Rows {
		if row[1] == "local" {
			localID = row[0].(string)
			break
		}
	}
	if localID == "" {
		t.Fatal("topology omitted the local server")
	}
	if _, err := primaryManager.DeallocateDatabaseFromServer(localID, "analytics", false); err != nil {
		t.Fatalf("allocate database to remote worker: %v", err)
	}
	primaryServer := NewServerWithManager(primaryManager, "primary")
	primaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go primaryServer.Serve(primaryListener)
	defer primaryListener.Close()
	primaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", primaryListener.Addr().(*net.TCPAddr).Port)
	primaryDriver := newDriver(t, primaryAddress)
	defer primaryDriver.Close()
	adminSession := primaryDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	adminResult, err := adminSession.Run(`ALTER DATABASE analytics SET DEFAULT LANGUAGE CYPHER 25 WAIT`, nil)
	if err != nil {
		t.Fatalf("set remote primary default language over Bolt: %v", err)
	}
	if _, err := adminResult.Consume(); err != nil {
		t.Fatalf("consume ALTER DATABASE default language result: %v", err)
	}
	_ = adminSession.Close()

	analyticsSession := primaryDriver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	defer analyticsSession.Close()
	languageResult, err := analyticsSession.Run(`RETURN cardinality([1, 2]) AS count`, nil)
	if err != nil {
		t.Fatalf("remote default CYPHER 25 query over Bolt: %v", err)
	}
	languageRecords, err := languageResult.Collect()
	if err != nil || len(languageRecords) != 1 || languageRecords[0].Values[0] != int64(2) {
		t.Fatalf("remote default CYPHER 25 records = %#v err=%v", languageRecords, err)
	}
	explicitFive, err := analyticsSession.Run(`CYPHER 5 RETURN cardinality([1, 2]) AS count`, nil)
	if err == nil {
		_, err = explicitFive.Consume()
	}
	if err == nil {
		t.Fatal("remote default language overrode the explicit CYPHER 5 prefix")
	}
	remoteTransaction, err := analyticsSession.BeginTransaction()
	if err != nil {
		t.Fatalf("begin remote Bolt transaction with default CYPHER 25: %v", err)
	}
	transactionResult, err := remoteTransaction.Run(`RETURN cardinality([1, 2]) AS count`, nil)
	if err == nil {
		var transactionRecords []*neo4j.Record
		transactionRecords, err = transactionResult.Collect()
		if err == nil && (len(transactionRecords) != 1 || transactionRecords[0].Values[0] != int64(2)) {
			err = fmt.Errorf("unexpected rows: %#v", transactionRecords)
		}
	}
	if err != nil {
		_ = remoteTransaction.Rollback()
		t.Fatalf("remote Bolt transaction default CYPHER 25 query failed: %v", err)
	}
	if err := remoteTransaction.Commit(); err != nil {
		t.Fatalf("commit read-only remote transaction: %v", err)
	}
	if err := primaryManager.SetAccess("analytics", true); err != nil {
		t.Fatalf("set remote primary read-only: %v", err)
	}
	remoteDatabase, err := remoteManager.Get("analytics")
	if err != nil || !remoteDatabase.ReadOnly() {
		t.Fatalf("remote primary access mode = %v, err=%v", remoteDatabase != nil && remoteDatabase.ReadOnly(), err)
	}
	if _, err := primaryManager.QueryParams("analytics", `CREATE (:BlockedByRemoteReadOnly)`, nil); err == nil {
		t.Fatal("write succeeded after setting remote database READ ONLY")
	}
	if err := primaryManager.SetAccess("analytics", false); err != nil {
		t.Fatalf("restore remote primary read-write: %v", err)
	}
	driver := newDriver(t, address)
	defer driver.Close()
	systemSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	systemResult, err := systemSession.Run("SHOW DATABASES", nil)
	if err != nil {
		t.Fatalf("system-database Bolt session preflight: %v", err)
	}
	if _, err := systemResult.Collect(); err != nil {
		t.Fatalf("consume system-database Bolt session preflight: %v", err)
	}
	_ = systemSession.Close()

	if err := primaryManager.Stop("analytics"); err != nil {
		t.Fatalf("STOP DATABASE did not reach remote primary: %v", err)
	}
	if _, err := remoteManager.Get("analytics"); err == nil {
		t.Fatal("STOP DATABASE left the remote primary online")
	}
	if _, err := primaryManager.Get("analytics"); err == nil {
		t.Fatal("STOP DATABASE left the remote primary or routing catalog online")
	}
	if err := primaryManager.Start("analytics"); err != nil {
		t.Fatalf("START DATABASE did not reach remote primary: %v", err)
	}
	if _, err := remoteManager.Get("analytics"); err != nil {
		t.Fatalf("START DATABASE left the remote primary offline: %v", err)
	}
	if _, err := primaryManager.Get("analytics"); err != nil {
		t.Fatal("START DATABASE did not restore the remote primary and routing catalog")
	}
	result, err := primaryManager.QueryParams("analytics", `MATCH (n:Lifecycle) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("remote database data after START = %#v err=%v", result, err)
	}
}

func TestDeallocatePromotesExistingSecondaryWhenNoPrimaryHostIsAvailable(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("promote"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("promote", `CREATE (:Promoted {value: "authoritative"})`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("promote", `CREATE INDEX promoted_value FOR (n:Promoted) ON (n.value)`, nil); err != nil {
		t.Fatal(err)
	}

	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "promotion-target")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("promotion-target", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{"allowedDatabases": []any{"promote"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("promote", serverID); err != nil {
		t.Fatalf("seed secondary replica: %v", err)
	}
	localID := ""
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "local" {
			localID = row[0].(string)
			break
		}
	}
	if localID == "" {
		t.Fatal("topology omitted local server")
	}

	moved, err := manager.DeallocateDatabaseFromServers([]string{localID}, "promote", false)
	if err != nil {
		t.Fatalf("deallocate local primary onto its existing secondary: %v", err)
	}
	if moved.RowCount() != 1 || moved.Rows[0][4] != serverID {
		t.Fatalf("promotion move result = %#v, want destination %q", moved.Rows, serverID)
	}
	if result, err := manager.QueryParams("promote", `MATCH (n:Promoted) RETURN n.value`, nil); err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"authoritative"}}) {
		t.Fatalf("routed query after promotion = %#v, err=%v", result, err)
	}
	if result, err := secondaryManager.QueryParams("promote", `SHOW INDEXES YIELD name RETURN name`, nil); err != nil {
		t.Fatalf("inspect promoted schema: %v", err)
	} else {
		found := false
		for _, row := range result.Rows {
			if len(row) == 1 && row[0] == "promoted_value" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("schema after promotion = %#v", result.Rows)
		}
	}
	if local, err := manager.Get("promote"); err != nil || !local.ReadOnly() || len(local.GraphSnapshot().Nodes()) != 0 {
		t.Fatalf("old primary was not cleared and fenced: readOnly=%v err=%v", local != nil && local.ReadOnly(), err)
	}
	if promoted, err := secondaryManager.Get("promote"); err != nil || promoted.ReadOnly() {
		t.Fatalf("promoted database is not writable: readOnly=%v err=%v", promoted != nil && promoted.ReadOnly(), err)
	}

	thirdManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer thirdManager.Close()
	thirdServer := NewServerWithManager(thirdManager, "second-promotion-target")
	thirdListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go thirdServer.Serve(thirdListener)
	defer thirdListener.Close()
	thirdAddress := fmt.Sprintf("bolt://127.0.0.1:%d", thirdListener.Addr().(*net.TCPAddr).Port)
	thirdID, err := manager.CreateServer("second-promotion-target", thirdAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(thirdID, map[string]any{"allowedDatabases": []any{"promote"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("promote", thirdID); err != nil {
		t.Fatalf("seed replica for remote-primary promotion: %v", err)
	}
	remoteMove, err := manager.DeallocateDatabaseFromServers([]string{serverID, localID}, "promote", false)
	if err != nil {
		t.Fatalf("promote secondary from remote primary: %v", err)
	}
	if remoteMove.RowCount() != 1 || remoteMove.Rows[0][4] != thirdID {
		t.Fatalf("remote-primary promotion result = %#v, want destination %q", remoteMove.Rows, thirdID)
	}
	if result, err := manager.QueryParams("promote", `MATCH (n:Promoted) RETURN n.value`, nil); err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"authoritative"}}) {
		t.Fatalf("routed query after remote promotion = %#v, err=%v", result, err)
	}
}

func TestSecondaryReplicaCopiesGraphAndPersistsPlacement(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("replicated"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("replicated", `CREATE (:ReplicaNode {value: "copied"}), (:ReplicaNode {value: "connected"})`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("replicated", `MATCH (a:ReplicaNode {value: "copied"}), (b:ReplicaNode {value: "connected"}) CREATE (a)-[:REPLICA_LINK {weight: 3}]->(b)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("replicated", `CREATE INDEX replica_node_value FOR (n:ReplicaNode) ON (n.value)`, nil); err != nil {
		t.Fatal(err)
	}

	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "secondary")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("secondary", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"replicated"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("replicated", serverID); err != nil {
		t.Fatalf("initial secondary copy: %v", err)
	}
	if err := manager.AlterServer(serverID, map[string]any{"modeConstraint": "PRIMARY"}); err == nil {
		t.Fatal("ALTER SERVER made an existing secondary placement incompatible")
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] == serverID && (row[7] != "SECONDARY" || !reflect.DeepEqual(row[5], []any{"replicated"})) {
			t.Fatalf("rejected ALTER SERVER changed options or placement: %#v", row)
		}
	}
	replacementManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer replacementManager.Close()
	replacementServer := NewServerWithManager(replacementManager, "replacement-secondary")
	replacementListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go replacementServer.Serve(replacementListener)
	defer replacementListener.Close()
	replacementAddress := fmt.Sprintf("bolt://127.0.0.1:%d", replacementListener.Addr().(*net.TCPAddr).Port)
	replacementID, err := manager.CreateServer("replacement-secondary", replacementAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(replacementID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"replicated"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AlterServer(serverID, map[string]any{"modeConstraint": "PRIMARY"}); err != nil {
		t.Fatalf("ALTER SERVER did not relocate its secondary placement: %v", err)
	}
	placements := map[string][]any{}
	for _, row := range manager.ShowServers().Rows {
		placements[row[0].(string)], _ = row[5].([]any)
	}
	if !reflect.DeepEqual(placements[replacementID], []any{"replicated"}) || len(placements[serverID]) != 0 {
		t.Fatalf("ALTER SERVER secondary placement source=%v replacement=%v", placements[serverID], placements[replacementID])
	}
	result, err := secondaryManager.QueryParams("replicated", `MATCH (a:ReplicaNode)-[r:REPLICA_LINK]->(b:ReplicaNode) RETURN a.value, r.weight, b.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"copied", int64(3), "connected"}}) {
		t.Fatalf("secondary data/schema copy = %#v, err=%v", result, err)
	}
	if _, err := manager.QueryParams("replicated", `CREATE (:ReplicaNode {value: "autocommit"})`, nil); err != nil {
		t.Fatalf("autocommit write with secondary replication: %v", err)
	}
	result, err = replacementManager.QueryParams("replicated", `MATCH (n:ReplicaNode {value: "autocommit"}) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"autocommit"}}) {
		t.Fatalf("replacement secondary did not receive commits after ALTER SERVER: %#v err=%v", result, err)
	}
	boltServer := NewServerWithManager(manager, "primary")
	primaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go boltServer.Serve(primaryListener)
	defer primaryListener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", primaryListener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "replicated"})
	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.Run(`CREATE (:ReplicaNode {value: "explicit"})`, nil); err != nil {
		_ = transaction.Rollback()
		t.Fatal(err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatalf("explicit primary commit with replica sync: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	result, err = replacementManager.QueryParams("replicated", `MATCH (n:ReplicaNode) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"autocommit"}, {"connected"}, {"copied"}, {"explicit"}}) {
		t.Fatalf("secondary was not synchronized after both commit modes: %#v err=%v", result, err)
	}
	if _, err := manager.QueryParams("replicated", `CREATE INDEX replica_node_second FOR (n:ReplicaNode) ON (n.secondary)`, nil); err != nil {
		t.Fatalf("create schema on primary and synchronize secondary: %v", err)
	}
	indexes, err := replacementManager.QueryParams("replicated", `SHOW INDEXES`, nil)
	if err != nil {
		t.Fatal(err)
	}
	indexFound := false
	for _, row := range indexes.Rows {
		if len(row) > 1 && row[1] == "replica_node_second" {
			indexFound = true
		}
	}
	if !indexFound {
		t.Fatalf("schema DDL was not replicated: %#v", indexes.Rows)
	}
	if _, err := manager.QueryParams("replicated", `DROP INDEX replica_node_second`, nil); err != nil {
		t.Fatalf("drop schema on primary and synchronize secondary: %v", err)
	}
	indexes, err = replacementManager.QueryParams("replicated", `SHOW INDEXES`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range indexes.Rows {
		if len(row) > 1 && row[1] == "replica_node_second" {
			t.Fatalf("dropped schema object remained on secondary: %#v", row)
		}
	}
	servers := manager.ShowServers()
	found := false
	for _, row := range servers.Rows {
		if row[0] == replacementID {
			found = true
			if !reflect.DeepEqual(row[5], []any{"replicated"}) {
				t.Fatalf("replacement secondary hosting metadata = %#v", row[5])
			}
		}
	}
	if !found {
		t.Fatal("replacement secondary server missing from SHOW SERVERS")
	}
	tertiaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tertiaryManager.Close()
	tertiaryServer := NewServerWithManager(tertiaryManager, "tertiary")
	tertiaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go tertiaryServer.Serve(tertiaryListener)
	defer tertiaryListener.Close()
	tertiaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", tertiaryListener.Addr().(*net.TCPAddr).Port)
	tertiaryID, err := manager.CreateServer("tertiary", tertiaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(tertiaryID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"replicated"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateServers([]string{replacementID}, false); err != nil {
		t.Fatalf("deallocate server by relocating secondary: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	servers = manager.ShowServers()
	found = false
	for _, row := range servers.Rows {
		if row[0] == replacementID {
			found = true
			if !reflect.DeepEqual(row[5], []any{}) {
				t.Fatalf("deallocated server still has a placement after reopen: %#v", row[5])
			}
		}
		if row[0] == tertiaryID {
			if !reflect.DeepEqual(row[5], []any{"replicated"}) {
				t.Fatalf("relocated secondary placement did not survive reopen: %#v", row[5])
			}
		}
	}
	if !found {
		t.Fatal("deallocated secondary server missing after reopen")
	}
}

func TestAlterServerRelocatesIneligiblePrimaryOverBolt(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("movealter"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("movealter", `CREATE (:MoveAlter {value: "before"})`, nil); err != nil {
		t.Fatal(err)
	}

	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "primary-target")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	serverID, err := manager.CreateServer("primary-target", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, map[string]any{"modeConstraint": "PRIMARY", "allowedDatabases": []any{"movealter"}}); err != nil {
		t.Fatal(err)
	}

	admin := NewServerWithManager(manager, "admin")
	if _, handled, err := admin.executeAdminQuery(`ALTER SERVER 'local' SET OPTIONS {deniedDatabases: ['movealter']}`); err != nil || !handled {
		t.Fatalf("ALTER SERVER did not move an ineligible primary over the admin query path: handled=%v err=%v", handled, err)
	}
	rows, err := manager.QueryParams("movealter", `MATCH (n:MoveAlter) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"before"}}) {
		t.Fatalf("query through relocated primary = %#v err=%v", rows, err)
	}
	if _, err := manager.QueryParams("movealter", `CREATE (:MoveAlter {value: "after"})`, nil); err != nil {
		t.Fatalf("write through relocated primary: %v", err)
	}
	rows, err = remoteManager.QueryParams("movealter", `MATCH (n:MoveAlter) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{"after"}, {"before"}}) {
		t.Fatalf("moved primary data = %#v err=%v", rows, err)
	}
	if !remoteManager.HasDatabase("movealter") {
		t.Fatal("primary transfer did not provision the destination database")
	}
}

func TestTopologyAdministrationQueriesManagePersistentAllocations(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	if err := remoteManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := remoteManager.Create("reporting"); err != nil {
		t.Fatal(err)
	}
	remoteServer := NewServerWithManager(remoteManager, "worker")
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer remoteListener.Close()
	server := NewServerWithManager(manager, "test")
	run := func(query string) *cypher.Result {
		t.Helper()
		result, handled, err := server.executeAdminQuery(query)
		if err != nil || !handled {
			t.Fatalf("admin query %q handled=%v err=%v", query, handled, err)
		}
		return result
	}
	run(`CREATE DATABASE analytics`)
	run(`CREATE DATABASE reporting`)
	remoteAddress := fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port)
	_, handled, err := server.executeAdminQuery(`CREATE SERVER 'invalid-worker' OPTIONS {address: '` + remoteAddress + `', allowedDatabases: ['analytics'], deniedDatabases: ['reporting']}`)
	if !handled || err == nil {
		t.Fatalf("CREATE SERVER accepted mutually exclusive database filters: handled=%v err=%v", handled, err)
	}
	basicServers := run(`SHOW SERVERS`)
	if !reflect.DeepEqual(basicServers.Columns, []string{"name", "address", "state", "health", "hosting"}) {
		t.Fatalf("SHOW SERVERS default columns = %v", basicServers.Columns)
	}
	for _, row := range basicServers.Rows {
		if row[0] == "invalid-worker" {
			t.Fatal("rejected CREATE SERVER options left a partial server entry")
		}
	}
	run(`CREATE SERVER 'worker' OPTIONS {address: 'bolt://127.0.0.1:` + fmt.Sprint(remoteListener.Addr().(*net.TCPAddr).Port) + `', modeConstraint: 'PRIMARY', allowedDatabases: ['analytics'], tags: ['zone-a'], driver: {ssl_enforced: false, connection_timeout: duration({seconds: 1})}}`)
	servers := run(`SHOW SERVERS YIELD name, serverId, state, modeConstraint, allowedDatabases, tags RETURN name, serverId, state, modeConstraint, allowedDatabases, tags ORDER BY name`)
	if servers.RowCount() != 2 {
		t.Fatalf("SHOW SERVERS projection = %#v", servers.Rows)
	}
	workerID := ""
	for _, row := range servers.Rows {
		if row[0] == "worker" {
			workerID = row[1].(string)
			if row[2] != "Free" || row[3] != "PRIMARY" || !reflect.DeepEqual(row[4], []any{"analytics"}) || !reflect.DeepEqual(row[5], []any{"zone-a"}) {
				t.Fatalf("CREATE SERVER options were not visible in topology catalog: %#v", row)
			}
		}
	}
	if workerID == "" {
		t.Fatalf("worker missing from SHOW SERVERS: %#v", servers.Rows)
	}
	workerHealth := run(`SHOW SERVERS YIELD name, health WHERE name = 'worker' RETURN health`)
	if !reflect.DeepEqual(workerHealth.Rows, [][]any{{"Available"}}) {
		t.Fatalf("live worker health = %#v, want Available", workerHealth.Rows)
	}
	filteredServers := run(`SHOW SERVERS WHERE name = 'worker'`)
	if filteredServers.RowCount() != 1 || filteredServers.Columns[0] != "name" || filteredServers.Rows[0][0] != "worker" {
		t.Fatalf("SHOW SERVERS WHERE did not filter the topology catalog: %#v", filteredServers.Rows)
	}
	run(`ENABLE SERVER '` + workerID + `' OPTIONS {modeConstraint: 'PRIMARY', allowedDatabases: ['analytics'], tags: ['zone-a'], driver: {ssl_enforced: false, connection_timeout: duration({seconds: 1})}}`)
	dryRun := run(`DRYRUN REALLOCATE DATABASES`)
	if dryRun.RowCount() != 1 || dryRun.Rows[0][0] != "analytics" || dryRun.Rows[0][3] != "worker" {
		t.Fatalf("DRYRUN REALLOCATE DATABASES = %#v", dryRun.Rows)
	}
	reportingReallocation, handled, err := server.executeAdminQuery(`CALL dbms.cluster.reallocateDatabase('reporting', true) YIELD database RETURN database`)
	if err != nil || !handled || reportingReallocation.RowCount() != 0 {
		t.Fatalf("reallocation of ineligible reporting database = %#v handled=%v err=%v", reportingReallocation, handled, err)
	}
	analyticsDryRun, handled, err := server.executeAdminQuery(`CALL dbms.cluster.reallocateDatabase('analytics', true) YIELD database, toServerName RETURN database, toServerName`)
	if err != nil || !handled || !reflect.DeepEqual(analyticsDryRun.Rows, [][]any{{"analytics", "worker"}}) {
		t.Fatalf("single-database reallocation dry run = %#v handled=%v err=%v", analyticsDryRun, handled, err)
	}
	analyticsMove, handled, err := server.executeAdminQuery(`CALL dbms.cluster.reallocateDatabase('analytics') YIELD database, toServerName RETURN database, toServerName`)
	if err != nil || !handled || !reflect.DeepEqual(analyticsMove.Rows, [][]any{{"analytics", "worker"}}) {
		t.Fatalf("single-database reallocation commit = %#v handled=%v err=%v", analyticsMove, handled, err)
	}
	run(`REALLOCATE DATABASES`)
	specificDryRun, handled, err := server.executeAdminQueryWithParams(nil,
		`CALL dbms.cluster.deallocateNumberOfDatabases($server, $number, true) YIELD database, toServerName RETURN database, toServerName`,
		cypher.Params{"server": workerID, "number": int64(1)})
	if err != nil || !handled || specificDryRun.RowCount() != 1 || !reflect.DeepEqual(specificDryRun.Columns, []string{"database", "toServerName"}) || !reflect.DeepEqual(specificDryRun.Rows, [][]any{{"analytics", "local"}}) {
		t.Fatalf("numbered deallocation dry run = %#v handled=%v err=%v", specificDryRun, handled, err)
	}
	specificMove, handled, err := server.executeAdminQueryWithParams(nil,
		`CALL dbms.cluster.deallocateNumberOfDatabases($server, $number)`,
		cypher.Params{"server": workerID, "number": int64(1)})
	if err != nil || !handled || specificMove.RowCount() != 1 || specificMove.Rows[0][3] != "local" {
		t.Fatalf("numbered database deallocation = %#v handled=%v err=%v", specificMove, handled, err)
	}
	serversAfterMove := run(`SHOW SERVERS YIELD name, state, hosting RETURN name, state, hosting ORDER BY name`)
	for _, row := range serversAfterMove.Rows {
		if row[0] == "worker" && (row[1] != "Enabled" || len(row[2].([]any)) != 0) {
			t.Fatalf("specific deallocation changed server lifecycle/hosting: %#v", row)
		}
	}
	run(`RENAME SERVER '` + workerID + `' TO 'worker-renamed'`)
	run(`ALTER SERVER '` + workerID + `' SET OPTIONS {modeConstraint: 'PRIMARY', allowedDatabases: ['analytics'], tags: ['zone-a', 'blue']}`)
	run(`DEALLOCATE DATABASES FROM SERVER '` + workerID + `'`)
	run(`DROP SERVER '` + workerID + `'`)
	if err := manager.Create("drain"); err != nil {
		t.Fatal(err)
	}
	if err := remoteManager.Create("drain"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("drain", `CREATE (:DrainCheck {value: 7})`, nil); err != nil {
		t.Fatal(err)
	}
	drainWorkerID, err := manager.CreateServer("drain-worker", fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(drainWorkerID, map[string]any{"allowedDatabases": []any{"drain"}}); err != nil {
		t.Fatal(err)
	}
	localID := ""
	for _, row := range servers.Rows {
		if row[0] == "local" {
			localID = row[1].(string)
		}
	}
	if _, err := manager.DeallocateDatabaseFromServer(localID, "drain", false); err != nil {
		t.Fatalf("allocate drain database to live worker: %v", err)
	}
	drained, err := manager.DeallocateServers([]string{drainWorkerID}, false)
	if err != nil || drained.RowCount() != 1 || drained.Rows[0][0] != "drain" {
		t.Fatalf("deallocate live worker with a database transfer = %#v, err=%v", drained, err)
	}
	restored, err := manager.QueryParams("drain", `MATCH (n:DrainCheck) RETURN n.value`, nil)
	if err != nil || !reflect.DeepEqual(restored.Rows, [][]any{{int64(7)}}) {
		t.Fatalf("server deallocation lost its database data: %#v, err=%v", restored, err)
	}
	if err := manager.DropServer(drainWorkerID); err != nil {
		t.Fatalf("drop deallocated drain server: %v", err)
	}
	rows := run(`SHOW SERVERS YIELD name, state, hosting RETURN name, state, hosting ORDER BY name`)
	if rows.RowCount() != 3 {
		t.Fatalf("SHOW SERVERS after lifecycle = %#v", rows.Rows)
	}
	foundDropped := false
	for _, row := range rows.Rows {
		if row[0] == "worker-renamed" {
			foundDropped = row[1] == "Dropped" && len(row[2].([]any)) == 0
		}
	}
	if !foundDropped {
		t.Fatalf("worker lifecycle not visible in SHOW SERVERS: %#v", rows.Rows)
	}
	run(`CREATE SERVER 'cordon-target' ADDRESS 'localhost:7689'`)
	run(`ENABLE SERVER 'cordon-target'`)
	if _, handled, err := server.executeAdminQueryWithParams(nil, `CALL dbms.cluster.cordonServer($server)`, cypher.Params{"server": "cordon-target"}); err != nil || !handled {
		t.Fatalf("parameterized cordonServer call handled=%v err=%v", handled, err)
	}
	cordoned := run(`SHOW SERVERS YIELD name, state RETURN name, state ORDER BY name`)
	foundCordoned := false
	for _, row := range cordoned.Rows {
		if row[0] == "cordon-target" {
			foundCordoned = row[1] == "Cordoned"
		}
	}
	if !foundCordoned {
		t.Fatalf("cordonServer state missing from SHOW SERVERS: %#v", cordoned.Rows)
	}
	uncordon, handled, err := server.executeAdminQueryWithParams(nil,
		`CALL dbms.cluster.uncordonServer($server)`, cypher.Params{"server": "cordon-target"})
	if err != nil || !handled || uncordon.RowCount() != 0 {
		t.Fatalf("parameterized uncordonServer handled=%v result=%#v err=%v", handled, uncordon, err)
	}
	if _, handled, err := server.executeAdminQuery(`CYPHER 25 CALL dbms.cluster.uncordonServer('cordon-target')`); !handled || err == nil {
		t.Fatalf("Cypher 25 should reject removed uncordonServer: handled=%v err=%v", handled, err)
	}
	uncordoned := run(`SHOW SERVERS YIELD name, state RETURN name, state ORDER BY name`)
	foundUncordoned := false
	for _, row := range uncordoned.Rows {
		if row[0] == "cordon-target" {
			foundUncordoned = row[1] == "Enabled"
		}
	}
	if !foundUncordoned {
		t.Fatalf("uncordonServer state missing from SHOW SERVERS: %#v", uncordoned.Rows)
	}
	if _, handled, err := server.executeAdminQuery(`CALL dbms.cluster.setAutomaticallyEnableFreeServers(true)`); err != nil || !handled {
		t.Fatalf("enable automatic free-server lifecycle handled=%v err=%v", handled, err)
	}
	run(`CREATE SERVER 'automatic-target' ADDRESS 'localhost:7692'`)
	automatic := run(`SHOW SERVERS YIELD name, state RETURN name, state ORDER BY name`)
	foundAutomatic := false
	for _, row := range automatic.Rows {
		if row[0] == "automatic-target" {
			foundAutomatic = row[1] == "Enabled"
		}
	}
	if !foundAutomatic {
		t.Fatalf("automatic free-server enablement not applied: %#v", automatic.Rows)
	}
	if _, handled, err := server.executeAdminQuery(`CALL dbms.cluster.setAutomaticallyEnableFreeServers(false)`); err != nil || !handled {
		t.Fatalf("disable automatic free-server lifecycle handled=%v err=%v", handled, err)
	}
	run(`CREATE SERVER 'manual-target' ADDRESS 'localhost:7693'`)
	manual := run(`SHOW SERVERS YIELD name, state RETURN name, state ORDER BY name`)
	foundManual := false
	for _, row := range manual.Rows {
		if row[0] == "manual-target" {
			foundManual = row[1] == "Free"
		}
	}
	if !foundManual {
		t.Fatalf("disabled automatic free-server setting not applied: %#v", manual.Rows)
	}
	run(`ENABLE SERVER 'cordon-target'`)
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server = NewServerWithManager(manager, "test")
	persisted, handled, err := server.executeAdminQuery(`SHOW SERVERS YIELD name, state RETURN name, state ORDER BY name`)
	if err != nil || !handled || persisted.RowCount() != 6 {
		t.Fatalf("reopened SHOW SERVERS = %#v, handled=%v, err=%v", persisted, handled, err)
	}
}

func TestDeallocateLocalServerMovesAllDatabasesToManagedServer(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close manager: %v", err)
		}
	}()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("gql", `CREATE (:DefaultMove {value: 1})`, nil); err != nil {
		t.Fatalf("seed default database: %v", err)
	}
	if _, err := manager.QueryParams("analytics", `CREATE (:AnalyticsMove {value: 2})`, nil); err != nil {
		t.Fatalf("seed named database: %v", err)
	}
	localID := ""
	for _, row := range manager.ShowServers().Rows {
		if row[1] == "local" {
			localID = row[0].(string)
			break
		}
	}
	if localID == "" {
		t.Fatal("local server missing from topology")
	}
	if _, err := manager.DeallocateServers([]string{"missing"}, false); err == nil {
		t.Fatal("deallocation accepted an unknown server")
	}
	if _, err := manager.DeallocateServers([]string{localID}, true); err == nil ||
		!strings.Contains(err.Error(), "Can't move databases with only one primary") || boltErrorCode(err) != "Neo.ClientError.Statement.ArgumentError" {
		t.Fatalf("single-server deallocation without a target = %v; want Neo4j-shaped ArgumentError", err)
	}

	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "worker")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()

	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	workerID, err := manager.CreateServer("worker", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(workerID, nil); err != nil {
		t.Fatal(err)
	}
	secondaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondaryManager.Close()
	secondaryServer := NewServerWithManager(secondaryManager, "secondary")
	secondaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondaryServer.Serve(secondaryListener)
	defer secondaryListener.Close()
	secondaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", secondaryListener.Addr().(*net.TCPAddr).Port)
	secondaryID, err := manager.CreateServer("secondary", secondaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(secondaryID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecondaryReplica("analytics", secondaryID); err != nil {
		t.Fatalf("create secondary placement: %v", err)
	}
	beforeDryRun := manager.ShowServers()
	dryRun, err := manager.DeallocateServers([]string{localID}, true)
	if err != nil || dryRun.RowCount() != 2 {
		t.Fatalf("local deallocation dry run = %#v, err=%v; want two moves", dryRun, err)
	}
	if afterDryRun := manager.ShowServers(); !reflect.DeepEqual(beforeDryRun.Rows, afterDryRun.Rows) {
		t.Fatalf("local deallocation dry run changed topology: before=%#v after=%#v", beforeDryRun.Rows, afterDryRun.Rows)
	}

	localServer := NewServerWithManager(manager, "local")
	localListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer localListener.Close()
	go localServer.Serve(localListener)
	localAddress := fmt.Sprintf("bolt://127.0.0.1:%d", localListener.Addr().(*net.TCPAddr).Port)
	driver := newDriver(t, localAddress)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	moved, err := session.Run(`DEALLOCATE DATABASES FROM SERVER '`+localID+`'`, nil)
	if err != nil {
		t.Fatalf("deallocate local server over Bolt: %v", err)
	}
	movedRecords, err := moved.Collect()
	if err != nil || len(movedRecords) != 2 {
		t.Fatalf("local server deallocation over Bolt rows=%d err=%v; want both graph databases transferred", len(movedRecords), err)
	}
	for _, row := range manager.ShowServers().Rows {
		switch row[0] {
		case localID:
			if row[3] != "Deallocated" || !reflect.DeepEqual(row[5], []any{}) {
				t.Fatalf("local server after deallocation = %#v", row)
			}
		case workerID:
			if row[3] != "Enabled" || !reflect.DeepEqual(row[5], []any{"analytics", "gql"}) {
				t.Fatalf("worker after local deallocation = %#v", row)
			}
		case secondaryID:
			if row[3] != "Enabled" || !reflect.DeepEqual(row[5], []any{"analytics"}) {
				t.Fatalf("secondary after local deallocation = %#v", row)
			}
		}
	}
	if _, err := manager.DeallocateServers([]string{secondaryID}, true); err == nil || !strings.Contains(err.Error(), "no eligible target for secondary replica") {
		t.Fatalf("secondary deallocation without a replica target = %v", err)
	}
	unavailableReplicaID, err := manager.CreateServer("unavailable-secondary", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(unavailableReplicaID, map[string]any{"modeConstraint": "SECONDARY", "allowedDatabases": []any{"analytics"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateServers([]string{secondaryID}, false); err == nil {
		t.Fatal("secondary deallocation succeeded despite an unreachable replacement target")
	}
	foundSecondary := false
	for _, row := range manager.ShowServers().Rows {
		if row[0] == secondaryID {
			foundSecondary = reflect.DeepEqual(row[5], []any{"analytics"})
		}
	}
	if !foundSecondary {
		t.Fatalf("failed secondary move lost or changed its source placement: %#v", manager.ShowServers().Rows)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close Bolt session: %v", err)
	}
	if err := driver.Close(); err != nil {
		t.Fatalf("close Bolt driver: %v", err)
	}
	if err := localListener.Close(); err != nil {
		t.Fatalf("close local Bolt listener: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close manager after deallocation: %v", err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatalf("reopen manager after deallocation: %v", err)
	}
	for _, row := range manager.ShowServers().Rows {
		if row[0] == localID && (row[3] != "Deallocated" || !reflect.DeepEqual(row[5], []any{})) {
			t.Fatalf("local server after restart = %#v", row)
		}
		if row[0] == workerID && !reflect.DeepEqual(row[5], []any{"analytics", "gql"}) {
			t.Fatalf("worker placements after restart = %#v", row)
		}
	}
	for database, test := range map[string]struct {
		query string
		want  [][]any
	}{
		"gql":       {`MATCH (n:DefaultMove) RETURN n.value`, [][]any{{int64(1)}}},
		"analytics": {`MATCH (n:AnalyticsMove) RETURN n.value`, [][]any{{int64(2)}}},
	} {
		result, err := manager.QueryParams(database, test.query, nil)
		if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
			t.Fatalf("query through moved allocation %q = %#v, err=%v; want %#v", database, result, err, test.want)
		}
		remoteResult, err := remoteManager.QueryParams(database, test.query, nil)
		if err != nil || !reflect.DeepEqual(remoteResult.Rows, test.want) {
			t.Fatalf("remote data for %q = %#v, err=%v; want %#v", database, remoteResult, err, test.want)
		}
	}
}

func TestShowAliasForDatabaseSelectorsAndFilters(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	for _, query := range []string{
		`CREATE DATABASE analytics`,
		`CREATE DATABASE reporting`,
		`CREATE ALIAS primary FOR DATABASE analytics`,
		`CREATE ALIAS archive FOR DATABASE reporting`,
	} {
		if _, handled, err := server.executeAdminQuery(query); err != nil || !handled {
			t.Fatalf("admin query %q handled=%v err=%v", query, handled, err)
		}
	}

	selected, handled, err := server.executeAdminQuery(`SHOW ALIAS primary FOR DATABASE`)
	if err != nil || !handled || selected.RowCount() != 1 || selected.Rows[0][0] != "primary" || selected.Rows[0][1] != "analytics" {
		t.Fatalf("named SHOW ALIAS = %#v handled=%v err=%v", selected, handled, err)
	}
	filtered, handled, err := server.executeAdminQuery(`SHOW ALIASES FOR DATABASES WHERE database = 'analytics' RETURN name, database`)
	if err != nil || !handled || !reflect.DeepEqual(filtered.Columns, []string{"name", "database"}) ||
		!reflect.DeepEqual(filtered.Rows, [][]any{{"primary", "analytics"}}) {
		t.Fatalf("filtered SHOW ALIASES = %#v handled=%v err=%v", filtered, handled, err)
	}
	projected, handled, err := server.executeAdminQuery(`SHOW ALIAS FOR DATABASES YIELD name, database ORDER BY name RETURN name AS alias`)
	if err != nil || !handled || !reflect.DeepEqual(projected.Columns, []string{"alias"}) ||
		!reflect.DeepEqual(projected.Rows, [][]any{{"archive"}, {"primary"}}) {
		t.Fatalf("projected SHOW ALIAS = %#v handled=%v err=%v", projected, handled, err)
	}
	if requirement, ok := adminPrivilegeRequirement(`SHOW ALIAS primary FOR DATABASE`); !ok || requirement.Scope != "DBMS" || requirement.Action != "SHOW ALIAS" {
		t.Fatalf("singular SHOW ALIAS privilege requirement = %#v, %v", requirement, ok)
	}
	secured := &Server{
		users:          map[string]User{"alice": {Roles: []string{"catalog-reader"}}},
		rolePrivileges: map[string][]Privilege{"catalog-reader": {}},
	}
	requester := &connState{principal: "alice", roles: []string{"catalog-reader"}, database: "gql"}
	if err := secured.authorizeQuery(requester, `SHOW ALIAS primary FOR DATABASE`); err == nil {
		t.Fatal("singular SHOW ALIAS bypassed SHOW ALIAS privilege authorization")
	}
	secured.rolePrivileges["catalog-reader"] = append(secured.rolePrivileges["catalog-reader"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SHOW ALIAS"})
	if err := secured.authorizeQuery(requester, `SHOW ALIAS primary FOR DATABASE`); err != nil {
		t.Fatalf("SHOW ALIAS grant did not authorize singular alias listing: %v", err)
	}
	database, handled, err := server.executeAdminQuery(`SHOW DATABASE analytics YIELD *`)
	if err != nil || !handled || database.RowCount() != 1 || database.Rows[0][0] != "analytics" {
		t.Fatalf("named SHOW DATABASE = %#v handled=%v err=%v", database, handled, err)
	}
	databaseFilter, handled, err := server.executeAdminQuery(`SHOW DATABASES WHERE name = 'analytics' RETURN name`)
	if err != nil || !handled || !reflect.DeepEqual(databaseFilter.Columns, []string{"name"}) ||
		!reflect.DeepEqual(databaseFilter.Rows, [][]any{{"analytics"}}) {
		t.Fatalf("filtered SHOW DATABASES = %#v handled=%v err=%v", databaseFilter, handled, err)
	}
}

func TestCompositeDatabaseAdministrationAndQueryRouting(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	run := func(query string) *cypher.Result {
		t.Helper()
		result, handled, err := server.executeAdminQuery(query)
		if err != nil || !handled {
			t.Fatalf("admin query %q handled=%v err=%v", query, handled, err)
		}
		return result
	}
	run(`CREATE DATABASE analytics`)
	run(`CREATE COMPOSITE DATABASE federated`)
	run(`CREATE ALIAS federated.reports FOR DATABASE analytics PROPERTIES {number: 7, tags: ["A", "B"]}`)
	aliases := run(`SHOW ALIASES YIELD name, database RETURN name, database`)
	if aliases.RowCount() != 1 || aliases.Rows[0][0] != "federated.reports" || aliases.Rows[0][1] != "analytics" {
		t.Fatalf("SHOW ALIASES = %#v", aliases.Rows)
	}
	cs := &connState{database: "gql"}
	graphProperties, err := server.executeQuery(cs, `USE federated RETURN graph.propertiesByName("federated.reports")`, nil)
	if err != nil || graphProperties.RowCount() != 1 || !reflect.DeepEqual(graphProperties.Rows[0][0], map[string]any{"number": int64(7), "tags": []any{"A", "B"}}) {
		t.Fatalf("graph.propertiesByName query = %#v err=%v", graphProperties, err)
	}
	if _, err := server.executeQuery(cs, `USE federated.reports CREATE (:Report {name: "monthly"})`, nil); err != nil {
		t.Fatal(err)
	}
	result, err := server.executeQuery(cs, `USE federated.reports MATCH (r:Report) RETURN r.name`, nil)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != "monthly" {
		t.Fatalf("routed composite query = %#v, %v", result, err)
	}
	if _, handled, err := server.executeAdminQuery(`DROP COMPOSITE DATABASE federated`); !handled || err == nil {
		t.Fatalf("drop without cascade handled=%v err=%v", handled, err)
	}
	run(`DROP COMPOSITE DATABASE federated CASCADE ALIASES`)
	if _, err := manager.Get("federated.reports"); err == nil {
		t.Fatal("composite constituent alias remained after cascade")
	}
}

func TestCypherUseRoutesBoltQueryWithoutChangingSessionDatabase(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithManager(m, "test")
	cs := &connState{database: "gql"}
	if _, err := s.executeQuery(cs, `CREATE (:DefaultOnly)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.executeQuery(cs, `USE analytics CREATE (:AnalyticsOnly)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.executeQuery(cs, `USE $database CREATE (:ParamOnly)`, cypher.Params{"database": "analytics"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`MATCH (n:DefaultOnly) RETURN count(n)`, 1},
		{`MATCH (n:AnalyticsOnly) RETURN count(n)`, 0},
		{`USE analytics MATCH (n:AnalyticsOnly) RETURN count(n)`, 1},
		{`USE analytics MATCH (n:ParamOnly) RETURN count(n)`, 1},
	} {
		res, err := s.executeQuery(cs, tc.query, nil)
		if err != nil || res.RowCount() != 1 || res.Rows[0][0] != tc.want {
			t.Fatalf("execute %q = %#v, %v; want %d", tc.query, res, err, tc.want)
		}
	}
	if cs.database != "gql" {
		t.Fatalf("query-scoped USE changed the Bolt session database to %q", cs.database)
	}
	cs.txn = mdbWorking(t, m, "gql")
	if _, err := s.executeQuery(cs, `USE analytics RETURN 1`, nil); err == nil {
		t.Fatal("cross-database USE was accepted inside an explicit transaction")
	}
	cs.txn = nil
}

func mdbWorking(t *testing.T, manager *db.Manager, name string) *db.WorkingTxn {
	t.Helper()
	database, err := manager.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return database.BeginWorking()
}

func TestTerminateTransactionsMarksExplicitBoltTransaction(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServer(d, "test")
	peer := &connState{
		database:     "gql",
		connectionID: "bolt-peer",
		principal:    "alice",
		txn:          d.BeginWorking(),
	}
	peer.txOpen.Store(true)
	s.registerConnection(peer)

	res, handled, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-bolt-peer'")
	if err != nil || !handled {
		t.Fatalf("TERMINATE TRANSACTION handled=%v err=%v", handled, err)
	}
	if res.RowCount() != 1 || res.Columns[0] != "transactionId" || res.Rows[0][2] != "Transaction terminated." {
		t.Fatalf("termination result = %#v", res)
	}
	if !peer.terminated.Load() {
		t.Fatal("termination did not mark the peer transaction")
	}
	if _, _, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-missing'"); err != nil {
		t.Fatalf("missing transaction should return a result row: %v", err)
	}
	peer.terminated.Store(false)
	peer.txOpen.Store(true)
	res, handled, err = s.executeAdminQueryWithParams(nil, "TERMINATE TRANSACTIONS $ids", cypher.Params{
		"ids": []any{"gql-transaction-bolt-peer"},
	})
	if err != nil || !handled || res.Rows[0][2] != "Transaction terminated." {
		t.Fatalf("parameterized termination handled=%v result=%#v err=%v", handled, res, err)
	}
}

func TestTerminateTransactionDenialIsIndistinguishableFromMissingID(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServer(d, "test")
	s.users = make(map[string]User)
	s.rolePrivileges = make(map[string][]Privilege)
	s.users["observer"] = User{Roles: []string{"reader"}}
	s.rolePrivileges["reader"] = []Privilege{{
		Effect: "DENY", Scope: "DATABASE", Graph: "gql", Action: "TERMINATE TRANSACTION", Users: []string{"alice"},
	}}
	peer := &connState{database: "gql", connectionID: "bolt-peer", principal: "alice"}
	peer.txOpen.Store(true)
	s.registerConnection(peer)
	requester := &connState{database: "gql", principal: "observer", roles: []string{"reader"}}

	denied, handled, err := s.executeAdminQueryFor(requester, "TERMINATE TRANSACTION 'gql-transaction-bolt-peer'")
	if err != nil || !handled || denied.RowCount() != 1 {
		t.Fatalf("denied termination handled=%v result=%#v err=%v", handled, denied, err)
	}
	if denied.Rows[0][1] != nil || denied.Rows[0][2] != "Transaction not found." {
		t.Fatalf("denied termination revealed the target: %#v", denied.Rows[0])
	}
	if peer.terminated.Load() {
		t.Fatal("denied termination changed the target transaction")
	}

	missing, handled, err := s.executeAdminQueryFor(requester, "TERMINATE TRANSACTION 'gql-transaction-missing'")
	if err != nil || !handled || missing.RowCount() != 1 || missing.Rows[0][1] != denied.Rows[0][1] || missing.Rows[0][2] != denied.Rows[0][2] {
		t.Fatalf("unauthorized and missing transaction responses differ: denied=%#v missing=%#v err=%v", denied, missing, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(requester, "TERMINATE TRANSACTION $id", nil); err == nil || !handled {
		t.Fatalf("missing transaction-id parameter handled=%v err=%v", handled, err)
	}
}

func TestTerminateTransactionsCancelsActiveLocalRemoteAndSelf(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServer(d, "test")

	local := &connState{database: "gql", connectionID: "local-query", principal: "alice"}
	localCancel := &queryCancellation{}
	local.queryCancel.Store(localCancel)
	s.registerConnection(local)
	localResult, handled, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-local-query'")
	if err != nil || !handled || localResult.Rows[0][2] != "Transaction terminated." || !localCancel.Load() {
		t.Fatalf("local running-query termination result=%#v handled=%v err=%v", localResult, handled, err)
	}

	remote := &killRemoteTransaction{}
	remoteState := &connState{database: "gql", connectionID: "remote-query", principal: "bob"}
	remoteState.txOpen.Store(true)
	remoteState.remoteTxCancel.Store(&remoteTransactionHandle{transaction: remote})
	s.registerConnection(remoteState)
	remoteResult, handled, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-remote-query'")
	if err != nil || !handled || remoteResult.Rows[0][2] != "Transaction terminated." || !remote.cancelled.Load() {
		t.Fatalf("remote transaction termination result=%#v handled=%v err=%v", remoteResult, handled, err)
	}

	self := &connState{database: "gql", connectionID: "self-query", principal: "carol"}
	s.registerConnection(self)
	selfResult, handled, err := s.executeAdminQueryFor(self, "TERMINATE TRANSACTION 'gql-transaction-self-query'")
	if err != nil || !handled || selfResult.Rows[0][1] != "carol" || selfResult.Rows[0][2] != "Transaction not found." {
		t.Fatalf("self-missing transaction result=%#v handled=%v err=%v", selfResult, handled, err)
	}
}
