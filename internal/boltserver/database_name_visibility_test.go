package boltserver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestDatabaseNameVisibleToHonorsAccessAndManagementPrivileges(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}

	server := &Server{
		manager: manager,
		rolePrivileges: map[string][]Privilege{
			"analyst": nil,
		},
	}
	cs := &connState{database: "neo4j", principal: "alice", roles: []string{"analyst"}}
	if server.databaseNameVisibleTo(nil, "neo4j") || server.databaseNameVisibleTo(cs, "   ") {
		t.Fatal("nil requester or blank database name must not be visible")
	}
	if !server.databaseNameVisibleTo(cs, "neo4j") {
		t.Fatal("PUBLIC home-database ACCESS should expose the current home database")
	}
	server.rolePrivileges["analyst"] = []Privilege{{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "HOME",
	}}
	if server.databaseNameVisibleTo(cs, "neo4j") {
		t.Fatal("selecting the current database must not bypass DENY ACCESS")
	}
	server.rolePrivileges["analyst"] = nil
	if server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("other database should be hidden without ACCESS or management privilege")
	}

	server.rolePrivileges["analyst"] = []Privilege{{
		Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	}}
	if !server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("database ACCESS grant should expose the database name")
	}
	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	})
	if server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("database ACCESS deny should override its grant")
	}

	for _, action := range []string{"DATABASE MANAGEMENT", "CREATE DATABASE", "DROP DATABASE", "ALTER DATABASE", "SET DATABASE ACCESS"} {
		server.rolePrivileges["analyst"] = []Privilege{{
			Effect: "GRANT", Scope: "DBMS", Action: action,
		}}
		if !server.databaseNameVisibleTo(cs, "analytics") {
			t.Errorf("DBMS %s privilege should expose the database name", action)
		}
	}
	server.rolePrivileges["analyst"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "DENY", Scope: "DBMS", Action: "DROP DATABASE"},
	}
	if !server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("DENY DROP DATABASE hid metadata despite an unrelated CREATE DATABASE grant")
	}
	server.rolePrivileges["analyst"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "DENY", Scope: "DBMS", Action: "CREATE DATABASE"},
	}
	if server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("DENY CREATE DATABASE failed to override the matching metadata grant")
	}
	server.rolePrivileges["analyst"] = []Privilege{
		{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
	}
	if !server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("CREATE DATABASE should expose metadata despite DENY ACCESS")
	}
	server.rolePrivileges["analyst"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "DENY", Scope: "DBMS", Action: "DATABASE MANAGEMENT"},
		{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
	}
	if server.databaseNameVisibleTo(cs, "analytics") {
		t.Fatal("broad DBMS deny should override a specific database-management grant")
	}
}

func TestDatabaseAccessDeniedDistinguishesKnownFromUnknown(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	requester := &connState{principal: "alice", roles: []string{"writer", "analyst"}}
	server := &Server{manager: manager}

	knownErr := server.databaseAccessDenied(requester, "analytics")
	wantKnown := "ACCESS on database 'analytics' is not allowed for user 'alice' with roles [PUBLIC, analyst, writer]."
	if knownErr == nil || knownErr.Error() != wantKnown || boltErrorCode(knownErr) != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("known database ACCESS error = %v (%v), want %q / Security.Forbidden", knownErr, boltErrorCode(knownErr), wantKnown)
	}

	unknownErr := server.databaseAccessDenied(requester, "missing")
	wantUnknown := "Graph not found: missing"
	if unknownErr == nil || unknownErr.Error() != wantUnknown || boltErrorCode(unknownErr) != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown database error = %v (%v), want %q / DatabaseNotFound", unknownErr, boltErrorCode(unknownErr), wantUnknown)
	}

	noContextErr := server.databaseAccessDenied(nil, "analytics")
	wantNoContext := "ACCESS on database 'analytics' is not allowed for user with roles [PUBLIC]."
	if noContextErr == nil || noContextErr.Error() != wantNoContext || boltErrorCode(noContextErr) != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("known database ACCESS error without connection = %v (%v), want %q / Security.Forbidden", noContextErr, boltErrorCode(noContextErr), wantNoContext)
	}

	standalone := &Server{db: &db.DB{}}
	standaloneErr := standalone.databaseAccessDenied(requester, "neo4j")
	if standaloneErr == nil || boltErrorCode(standaloneErr) != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("standalone default database ACCESS error = %v (%v), want Security.Forbidden", standaloneErr, boltErrorCode(standaloneErr))
	}
	unknownStandaloneErr := standalone.databaseAccessDenied(requester, "analytics")
	if unknownStandaloneErr == nil || boltErrorCode(unknownStandaloneErr) != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown standalone database error = %v (%v), want DatabaseNotFound", unknownStandaloneErr, boltErrorCode(unknownStandaloneErr))
	}
}

func TestPublicHomeDatabaseAccessPrivilegeUsesUserHome(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager: manager,
		users:   map[string]User{"alice": {HomeDatabase: "analytics"}},
	}
	user := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	if !server.databaseNameVisibleTo(user, "analytics") {
		t.Fatal("PUBLIC ACCESS ON HOME DATABASE did not expose the user's home database")
	}
	if server.databaseNameVisibleTo(user, "other") {
		t.Fatal("home database access exposed an unrelated database")
	}
	server.rolePrivileges = map[string][]Privilege{"public": {}}
	if server.databaseNameVisibleTo(user, "analytics") {
		t.Fatal("revoked PUBLIC home-database access remained effective")
	}
}

func TestShowDatabasesFiltersRowsByEffectiveVisibilityPrivileges(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"analytics", "secret"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"analyst"}}},
		rolePrivileges: map[string][]Privilege{
			"public": defaultPublicPrivileges(),
			"analyst": {
				{Effect: "GRANT", Scope: "DBMS", Action: "SHOW DATABASE"},
				{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
			},
		},
	}
	requester := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	query := `SHOW DATABASES YIELD name ORDER BY name`
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("authorize SHOW DATABASES: %v", err)
	}
	result, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
	want := [][]any{{"analytics"}, {"neo4j"}, {"system"}}
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("SHOW DATABASES visible rows = %#v handled=%v err=%v; want %#v", result, handled, err, want)
	}

	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "CREATE COMPOSITE DATABASE",
	})
	result, handled, err = server.executeAdminQueryWithParams(requester, query, nil)
	want = [][]any{{"analytics"}, {"federated"}, {"neo4j"}, {"system"}}
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("composite database management visibility = %#v handled=%v err=%v; want %#v", result, handled, err, want)
	}

	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	})
	result, handled, err = server.executeAdminQueryWithParams(requester, query, nil)
	want = [][]any{{"federated"}, {"neo4j"}, {"system"}}
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("database ACCESS deny visibility = %#v handled=%v err=%v; want %#v", result, handled, err, want)
	}
	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE",
	})
	result, handled, err = server.executeAdminQueryWithParams(requester, query, nil)
	want = [][]any{{"analytics"}, {"federated"}, {"neo4j"}, {"secret"}, {"system"}}
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("database metadata management visibility despite ACCESS deny = %#v handled=%v err=%v; want %#v", result, handled, err, want)
	}
	server.rolePrivileges["analyst"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "SHOW DATABASE"},
		{Effect: "GRANT", Scope: "DBMS", Action: "SET DATABASE DEFAULT LANGUAGE"},
	}
	result, handled, err = server.executeAdminQueryWithParams(requester, query, nil)
	want = [][]any{{"neo4j"}, {"system"}}
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("database visibility through SET DATABASE DEFAULT LANGUAGE = %#v handled=%v err=%v; want %#v", result, handled, err, want)
	}
}

func TestShowAliasesRedactsTargetsBeforeYieldAndWhere(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"analytics", "secret"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	for alias, target := range map[string]string{"analyst_view": "analytics", "private_view": "secret"} {
		if err := manager.CreateAlias(alias, target); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateRemoteAlias("remote_view", "remote_secret", "bolt+s://remote.invalid:7687", "remote-user", "remote-password"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"analyst"}}},
		rolePrivileges: map[string][]Privilege{"analyst": {
			{Effect: "GRANT", Scope: "DBMS", Action: "SHOW ALIAS"},
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	query := `SHOW ALIASES YIELD name, database ORDER BY name`
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("authorize aliases: %v", err)
	}
	result, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
	if err != nil || !handled || !reflect.DeepEqual(result.Rows, [][]any{{"analyst_view", "analytics"}, {"private_view", nil}, {"remote_view", nil}}) {
		t.Fatalf("SHOW ALIASES target visibility = %#v handled=%v err=%v", result, handled, err)
	}
	filtered, handled, err := server.executeAdminQueryWithParams(requester,
		`SHOW ALIASES YIELD name, database WHERE database = 'secret' RETURN name`, nil)
	if err != nil || !handled || filtered.RowCount() != 0 {
		t.Fatalf("WHERE recovered a redacted target: %#v handled=%v err=%v", filtered, handled, err)
	}
	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "DATABASE MANAGEMENT",
	})
	managerView, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
	if err != nil || !handled || !reflect.DeepEqual(managerView.Rows, [][]any{{"analyst_view", "analytics"}, {"private_view", "secret"}, {"remote_view", "remote_secret"}}) {
		t.Fatalf("DATABASE MANAGEMENT did not expose alias targets: %#v handled=%v err=%v", managerView, handled, err)
	}
	server.rolePrivileges["analyst"] = append(server.rolePrivileges["analyst"], Privilege{
		Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "remote_view",
	})
	remoteAccess, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
	if err != nil || !handled || !reflect.DeepEqual(remoteAccess.Rows[2], []any{"remote_view", "remote_secret"}) {
		t.Fatalf("ACCESS on remote alias did not expose its remote target: %#v handled=%v err=%v", remoteAccess, handled, err)
	}
}

func TestDatabaseManagementPrivilegeDoesNotGrantQueryAccess(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager: manager,
		users:   map[string]User{"alice": {Roles: []string{"db_operator"}}},
		rolePrivileges: map[string][]Privilege{"db_operator": {
			{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
			{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"db_operator"}, database: "neo4j"}
	if err := server.authorizeQuery(requester, `USE analytics RETURN 1`); err == nil {
		t.Fatal("CREATE DATABASE metadata privilege bypassed DENY ACCESS in USE")
	}
	requester.database = "analytics"
	if err := server.authorizeQuery(requester, `RETURN 1`); err == nil {
		t.Fatal("query on selected database bypassed DENY ACCESS")
	}
	requester.database = "neo4j"
	server.rolePrivileges["db_operator"] = append(server.rolePrivileges["db_operator"], Privilege{
		Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	})
	if err := server.authorizeQuery(requester, `USE analytics RETURN 1`); err == nil {
		t.Fatal("ordinary ACCESS grant overrode explicit DENY ACCESS")
	}
	server.rolePrivileges["db_operator"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
	}
	if err := server.authorizeQuery(requester, `USE analytics RETURN 1`); err != nil {
		t.Fatalf("ACCESS grant did not permit USE: %v", err)
	}
}

func TestDatabaseManagementDoesNotGrantShowAliases(t *testing.T) {
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"db_operator"}}},
		rolePrivileges: map[string][]Privilege{"db_operator": {{
			Effect: "GRANT", Scope: "DBMS", Action: "DATABASE MANAGEMENT",
		}}},
	}
	requester := &connState{principal: "alice", roles: []string{"db_operator"}, database: "neo4j"}
	if err := server.authorizeQuery(requester, "SHOW ALIASES FOR DATABASE"); err == nil {
		t.Fatal("DATABASE MANAGEMENT must not imply the separate SHOW ALIAS privilege")
	}
}

// Everybody sees the databases they have access to, and system.
func TestShowDatabasesNeedsNoPrivilege(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"analytics", "secret"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"low":   {Password: "password"},
	})
	connect := serveUsers(t, server)
	names := func(query string) string {
		t.Helper()
		var names []string
		for _, record := range runQuery(t, connect("low"), query, nil) {
			names = append(names, record.Values[0].(string))
		}
		return strings.Join(names, " ")
	}
	check := func(query, want string) {
		t.Helper()
		if got := names(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	check("SHOW DATABASES YIELD name", "neo4j system") // PUBLIC has access to the home database
	check("SHOW DATABASE secret YIELD name", "")
	check("SHOW DEFAULT DATABASE YIELD name", "neo4j")
	check("SHOW HOME DATABASE YIELD name", "neo4j")
	check("SHOW DATABASES YIELD name ORDER BY name DESC RETURN name", "system neo4j")
	if err := changePrivilege(server, "REVOKE ACCESS ON HOME DATABASE FROM PUBLIC"); err != nil {
		t.Fatal(err)
	}
	check("SHOW DATABASES YIELD name", "system")
}
