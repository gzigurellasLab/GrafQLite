package boltserver

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// privilegeCase is something that a user can do only with a privilege.
type privilegeCase struct {
	action    string   // in SHOW SUPPORTED PRIVILEGES
	privilege string   // as in GRANT, without the role
	with      []string // other privileges that it takes
	before    []string // what an administrator does first
	database  string   // or system
	statement string   // $ann is a transaction of this user
	as        string   // whom the user impersonates
	hidden    string   // the result without the privilege, if it is no error
	after     []string // what undoes the statement
}

const anyProperty = "GRANT MATCH {*} ON GRAPH neo4j TO tested"

var privilegeCases = []privilegeCase{
	// Graphs
	{action: "traverse", privilege: "TRAVERSE ON GRAPH neo4j", database: "neo4j", statement: "MATCH (p:Person) RETURN count(p) AS n", hidden: "0"},
	{action: "read", privilege: "READ {name} ON GRAPH neo4j", with: []string{"GRANT TRAVERSE ON GRAPH neo4j TO tested"}, database: "neo4j",
		statement: "MATCH (p:Person) RETURN p.name AS n", hidden: "<nil>"},
	{action: "match", privilege: "MATCH {*} ON GRAPH neo4j", database: "neo4j", statement: "MATCH (p:Person) RETURN p.name AS n", hidden: "none"},
	{action: "create", privilege: "CREATE ON GRAPH neo4j", database: "neo4j", statement: "CREATE (:Person)"},
	{action: "create", privilege: "CREATE ON GRAPH neo4j RELATIONSHIP KNOWS", with: []string{anyProperty}, database: "neo4j", statement: "MATCH (p:Person) CREATE (p)-[:KNOWS]->(p)"},
	{action: "delete", privilege: "DELETE ON GRAPH neo4j", with: []string{anyProperty}, before: []string{"CREATE (:Animal)"}, database: "neo4j", statement: "MATCH (a:Animal) DELETE a"},
	{action: "set label", privilege: "SET LABEL Animal ON GRAPH neo4j", with: []string{anyProperty}, database: "neo4j", statement: "MATCH (p:Person) SET p:Animal", after: []string{"MATCH (p:Person) REMOVE p:Animal"}},
	{action: "remove label", privilege: "REMOVE LABEL Animal ON GRAPH neo4j", with: []string{anyProperty}, before: []string{"MATCH (p:Person) SET p:Animal"}, database: "neo4j", statement: "MATCH (p:Person) REMOVE p:Animal"},
	{action: "set property", privilege: "SET PROPERTY {name} ON GRAPH neo4j", with: []string{anyProperty}, database: "neo4j", statement: "MATCH (p:Person) SET p.name = 'Ann'"},
	{action: "merge", privilege: "MERGE {name} ON GRAPH neo4j", database: "neo4j", statement: "MERGE (:Person {name: 'Bea'})"},
	{action: "write", privilege: "WRITE ON GRAPH neo4j", with: []string{anyProperty}, database: "neo4j", statement: "MATCH (p:Person) SET p.name = 'Ann', p:Animal CREATE (:Person)", after: []string{"MATCH (p:Person) REMOVE p:Animal"}},
	{action: "all graph privileges", privilege: "ALL GRAPH PRIVILEGES ON GRAPH neo4j", database: "neo4j", statement: "CREATE (:Person)"},
	// Databases
	{action: "access", privilege: "ACCESS ON DATABASE old", database: "old", statement: "RETURN 1 AS n"},
	{action: "start", privilege: "START ON DATABASE old", before: []string{"STOP DATABASE old WAIT"}, database: "system", statement: "START DATABASE old", after: []string{"START DATABASE old WAIT"}},
	{action: "stop", privilege: "STOP ON DATABASE old", database: "system", statement: "STOP DATABASE old", after: []string{"START DATABASE old WAIT"}},
	{action: "create indexes", privilege: "CREATE INDEX ON DATABASE neo4j", database: "neo4j", statement: "CREATE INDEX made FOR (p:Person) ON (p.name)", after: []string{"DROP INDEX made"}},
	{action: "drop indexes", privilege: "DROP INDEX ON DATABASE neo4j", before: []string{"CREATE INDEX made FOR (p:Person) ON (p.name)"}, database: "neo4j", statement: "DROP INDEX made", after: []string{"DROP INDEX made IF EXISTS"}},
	{action: "show indexes", privilege: "SHOW INDEX ON DATABASE neo4j", database: "neo4j", statement: "SHOW INDEXES"},
	{action: "index management", privilege: "INDEX MANAGEMENT ON DATABASE neo4j", database: "neo4j", statement: "CREATE INDEX made FOR (p:Person) ON (p.name)", after: []string{"DROP INDEX made"}},
	{action: "create constraints", privilege: "CREATE CONSTRAINT ON DATABASE neo4j", database: "neo4j", statement: "CREATE CONSTRAINT made FOR (c:City) REQUIRE c.name IS UNIQUE", after: []string{"DROP CONSTRAINT made"}},
	{action: "drop constraints", privilege: "DROP CONSTRAINT ON DATABASE neo4j", before: []string{"CREATE CONSTRAINT made FOR (c:City) REQUIRE c.name IS UNIQUE"}, database: "neo4j", statement: "DROP CONSTRAINT made", after: []string{"DROP CONSTRAINT made IF EXISTS"}},
	{action: "show constraints", privilege: "SHOW CONSTRAINT ON DATABASE neo4j", database: "neo4j", statement: "SHOW CONSTRAINTS"},
	{action: "constraint management", privilege: "CONSTRAINT MANAGEMENT ON DATABASE neo4j", database: "neo4j", statement: "CREATE CONSTRAINT made FOR (c:City) REQUIRE c.name IS UNIQUE", after: []string{"DROP CONSTRAINT made"}},
	{action: "create new node labels", privilege: "CREATE NEW NODE LABEL ON DATABASE neo4j", with: []string{"GRANT WRITE ON GRAPH neo4j TO tested"}, database: "neo4j", statement: "CREATE (:New#)"},
	{action: "create new relationship types", privilege: "CREATE NEW RELATIONSHIP TYPE ON DATABASE neo4j", with: []string{"GRANT WRITE ON GRAPH neo4j TO tested"}, database: "neo4j", statement: "CREATE (:Person)-[:NEW#]->(:Person)"},
	{action: "create new property names", privilege: "CREATE NEW PROPERTY NAME ON DATABASE neo4j", with: []string{"GRANT WRITE ON GRAPH neo4j TO tested"}, database: "neo4j", statement: "CREATE (:Person {new#: 1})"},
	{action: "name management", privilege: "NAME MANAGEMENT ON DATABASE neo4j", with: []string{"GRANT WRITE ON GRAPH neo4j TO tested"}, database: "neo4j", statement: "CREATE (:New# {new#: 1})-[:NEW#]->(:New#)"},
	{action: "all database privileges", privilege: "ALL DATABASE PRIVILEGES ON DATABASE neo4j", database: "neo4j", statement: "CREATE INDEX made FOR (p:Person) ON (p.name)", after: []string{"DROP INDEX made"}},
	{action: "show transactions", privilege: "SHOW TRANSACTION (ann) ON DATABASE *", database: "neo4j", statement: "SHOW TRANSACTIONS YIELD transactionId WHERE transactionId = '$ann' RETURN count(*) AS n", hidden: "0"},
	{action: "terminate transactions", privilege: "TERMINATE TRANSACTION (ann) ON DATABASE *", database: "neo4j", statement: "TERMINATE TRANSACTIONS '$ann' YIELD message WHERE message = 'Transaction terminated.' RETURN count(*) AS n", hidden: "0"},
	{action: "transaction management", privilege: "TRANSACTION MANAGEMENT (ann) ON DATABASE *", database: "neo4j", statement: "TERMINATE TRANSACTIONS '$ann' YIELD message WHERE message = 'Transaction terminated.' RETURN count(*) AS n", hidden: "0"},
	// The DBMS
	{action: "create role", privilege: "CREATE ROLE ON DBMS", database: "system", statement: "CREATE ROLE made", after: []string{"DROP ROLE made"}},
	{action: "rename role", privilege: "RENAME ROLE ON DBMS", before: []string{"CREATE ROLE made"}, database: "system", statement: "RENAME ROLE made TO renamed", after: []string{"DROP ROLE made IF EXISTS", "DROP ROLE renamed IF EXISTS"}},
	{action: "drop role", privilege: "DROP ROLE ON DBMS", before: []string{"CREATE ROLE made"}, database: "system", statement: "DROP ROLE made", after: []string{"DROP ROLE made IF EXISTS"}},
	{action: "assign role", privilege: "ASSIGN ROLE ON DBMS", database: "system", statement: "GRANT ROLE titles TO eve", after: []string{"REVOKE ROLE titles FROM eve"}},
	{action: "remove role", privilege: "REMOVE ROLE ON DBMS", before: []string{"GRANT ROLE titles TO eve"}, database: "system", statement: "REVOKE ROLE titles FROM eve"},
	{action: "show role", privilege: "SHOW ROLE ON DBMS", database: "system", statement: "SHOW ROLES"},
	{action: "role management", privilege: "ROLE MANAGEMENT ON DBMS", database: "system", statement: "CREATE ROLE made", after: []string{"DROP ROLE made"}},
	{action: "create user", privilege: "CREATE USER ON DBMS", database: "system", statement: "CREATE USER made SET PASSWORD 'password'", after: []string{"DROP USER made"}},
	{action: "rename user", privilege: "RENAME USER ON DBMS", before: []string{"CREATE USER made SET PASSWORD 'password'"}, database: "system", statement: "RENAME USER made TO renamed", after: []string{"DROP USER made IF EXISTS", "DROP USER renamed IF EXISTS"}},
	{action: "alter user", privilege: "ALTER USER ON DBMS", database: "system", statement: "ALTER USER eve SET STATUS ACTIVE SET PASSWORD CHANGE NOT REQUIRED"},
	{action: "set password", privilege: "SET PASSWORDS ON DBMS", database: "system", statement: "ALTER USER eve SET PASSWORD CHANGE NOT REQUIRED"},
	{action: "set auth", privilege: "SET AUTH ON DBMS", database: "system", statement: "ALTER USER eve SET AUTH 'oidc-test' {SET ID 'eve'}", after: []string{"ALTER USER eve REMOVE AUTH 'oidc-test'"}},
	{action: "set user status", privilege: "SET USER STATUS ON DBMS", database: "system", statement: "ALTER USER eve SET STATUS ACTIVE"},
	{action: "set home database", privilege: "SET USER HOME DATABASE ON DBMS", database: "system", statement: "ALTER USER eve SET HOME DATABASE neo4j"},
	{action: "set user metadata", privilege: "SET USER METADATA ON DBMS", database: "system", statement: "ALTER USER eve SET TAGS ['x']", after: []string{"ALTER USER eve REMOVE ALL TAGS"}},
	{action: "user metadata management", privilege: "USER METADATA MANAGEMENT ON DBMS", database: "system", statement: "ALTER USER eve SET TAGS ['x']", after: []string{"ALTER USER eve REMOVE ALL TAGS"}},
	{action: "drop user", privilege: "DROP USER ON DBMS", before: []string{"CREATE USER made SET PASSWORD 'password'"}, database: "system", statement: "DROP USER made", after: []string{"DROP USER made IF EXISTS"}},
	{action: "show user", privilege: "SHOW USER ON DBMS", database: "system", statement: "SHOW USERS"},
	{action: "user management", privilege: "USER MANAGEMENT ON DBMS", database: "system", statement: "CREATE USER made SET PASSWORD 'password'", after: []string{"DROP USER made"}},
	{action: "impersonate", privilege: "IMPERSONATE (ann) ON DBMS", database: "neo4j", statement: "RETURN 1 AS n", as: "ann"},
	{action: "create database", privilege: "CREATE DATABASE ON DBMS", database: "system", statement: "CREATE DATABASE made", after: []string{"DROP DATABASE made WAIT"}},
	{action: "drop database", privilege: "DROP DATABASE ON DBMS", before: []string{"CREATE DATABASE made WAIT"}, database: "system", statement: "DROP DATABASE made", after: []string{"DROP DATABASE made IF EXISTS WAIT"}},
	{action: "create composite database", privilege: "CREATE COMPOSITE DATABASE ON DBMS", database: "system", statement: "CREATE COMPOSITE DATABASE made", after: []string{"DROP COMPOSITE DATABASE made WAIT"}},
	{action: "drop composite database", privilege: "DROP COMPOSITE DATABASE ON DBMS", before: []string{"CREATE COMPOSITE DATABASE made WAIT"}, database: "system", statement: "DROP COMPOSITE DATABASE made", after: []string{"DROP COMPOSITE DATABASE made IF EXISTS WAIT"}},
	{action: "composite database management", privilege: "COMPOSITE DATABASE MANAGEMENT ON DBMS", database: "system", statement: "CREATE COMPOSITE DATABASE made", after: []string{"DROP COMPOSITE DATABASE made WAIT"}},
	{action: "alter database", privilege: "ALTER DATABASE ON DBMS", database: "system", statement: "ALTER DATABASE old SET ACCESS READ WRITE"},
	{action: "set database access", privilege: "SET DATABASE ACCESS ON DBMS", database: "system", statement: "ALTER DATABASE old SET ACCESS READ WRITE"},
	{action: "set database default language", privilege: "SET DATABASE DEFAULT LANGUAGE ON DBMS", database: "system", statement: "ALTER DATABASE old SET DEFAULT LANGUAGE CYPHER 5"},
	{action: "alter composite database", privilege: "ALTER COMPOSITE DATABASE ON DBMS", database: "system", statement: "ALTER DATABASE films SET DEFAULT LANGUAGE CYPHER 5"},
	{action: "database management", privilege: "DATABASE MANAGEMENT ON DBMS", database: "system", statement: "CREATE DATABASE made", after: []string{"DROP DATABASE made WAIT"}},
	{action: "create alias", privilege: "CREATE ALIAS ON DBMS", database: "system", statement: "CREATE ALIAS made FOR DATABASE old", after: []string{"DROP ALIAS made FOR DATABASE"}},
	{action: "alter alias", privilege: "ALTER ALIAS ON DBMS", before: []string{"CREATE ALIAS made FOR DATABASE old"}, database: "system", statement: "ALTER ALIAS made SET DATABASE TARGET new", after: []string{"DROP ALIAS made FOR DATABASE"}},
	{action: "drop alias", privilege: "DROP ALIAS ON DBMS", before: []string{"CREATE ALIAS made FOR DATABASE old"}, database: "system", statement: "DROP ALIAS made FOR DATABASE", after: []string{"DROP ALIAS made IF EXISTS FOR DATABASE"}},
	{action: "show alias", privilege: "SHOW ALIAS ON DBMS", database: "system", statement: "SHOW ALIASES FOR DATABASE"},
	{action: "alias management", privilege: "ALIAS MANAGEMENT ON DBMS", database: "system", statement: "CREATE ALIAS made FOR DATABASE old", after: []string{"DROP ALIAS made FOR DATABASE"}},
	{action: "show privilege", privilege: "SHOW PRIVILEGE ON DBMS", database: "system", statement: "SHOW PRIVILEGES"},
	{action: "assign privilege", privilege: "ASSIGN PRIVILEGE ON DBMS", database: "system", statement: "GRANT TRAVERSE ON GRAPH old TO titles", after: []string{"REVOKE TRAVERSE ON GRAPH old FROM titles"}},
	{action: "remove privilege", privilege: "REMOVE PRIVILEGE ON DBMS", before: []string{"GRANT TRAVERSE ON GRAPH old TO titles"}, database: "system", statement: "REVOKE TRAVERSE ON GRAPH old FROM titles"},
	{action: "privilege management", privilege: "PRIVILEGE MANAGEMENT ON DBMS", database: "system", statement: "GRANT TRAVERSE ON GRAPH old TO titles", after: []string{"REVOKE TRAVERSE ON GRAPH old FROM titles"}},
	{action: "execute procedure", privilege: "EXECUTE PROCEDURE db.labels ON DBMS", database: "neo4j", statement: "CALL db.labels() YIELD label RETURN count(*) AS n"},
	{action: "execute boosted procedure", privilege: "EXECUTE BOOSTED PROCEDURE db.labels ON DBMS", with: []string{"GRANT EXECUTE PROCEDURE db.labels ON DBMS TO tested"}, database: "neo4j", statement: "CALL db.labels() YIELD label RETURN count(*) > 0 AS n", hidden: "false"},
	{action: "execute admin procedures", privilege: "EXECUTE ADMIN PROCEDURES ON DBMS", database: "neo4j", statement: "CALL dbms.listConfig('x') YIELD name RETURN count(*) AS n"},
	{action: "show settings", privilege: "SHOW SETTING db.checkpoint ON DBMS", database: "neo4j", statement: "SHOW SETTINGS YIELD name WHERE name = 'db.checkpoint' RETURN count(*) > 0 AS n", hidden: "false"},
	{action: "all dbms privileges", privilege: "ALL DBMS PRIVILEGES ON DBMS", database: "system", statement: "CREATE ROLE made", after: []string{"DROP ROLE made"}},
	{action: "create auth rule", privilege: "CREATE AUTH RULE ON DBMS", database: "system", statement: "CREATE AUTH RULE made SET CONDITION true", after: []string{"DROP AUTH RULE made"}},
	{action: "rename auth rule", privilege: "RENAME AUTH RULE ON DBMS", before: []string{"CREATE AUTH RULE made SET CONDITION true"}, database: "system", statement: "RENAME AUTH RULE made TO renamed", after: []string{"DROP AUTH RULE made IF EXISTS", "DROP AUTH RULE renamed IF EXISTS"}},
	{action: "alter auth rule", privilege: "ALTER AUTH RULE ON DBMS", before: []string{"CREATE AUTH RULE made SET CONDITION true"}, database: "system", statement: "ALTER AUTH RULE made SET ENABLED false", after: []string{"DROP AUTH RULE made"}},
	{action: "drop auth rule", privilege: "DROP AUTH RULE ON DBMS", before: []string{"CREATE AUTH RULE made SET CONDITION true"}, database: "system", statement: "DROP AUTH RULE made", after: []string{"DROP AUTH RULE made IF EXISTS"}},
	{action: "show auth rule", privilege: "SHOW AUTH RULE ON DBMS", database: "system", statement: "SHOW AUTH RULES"},
	{action: "auth rule management", privilege: "AUTH RULE MANAGEMENT ON DBMS", database: "system", statement: "CREATE AUTH RULE made SET CONDITION true", after: []string{"DROP AUTH RULE made"}},
	{action: "show servers", privilege: "SHOW SERVERS ON DBMS", database: "system", statement: "SHOW SERVERS"},
	{action: "server management", privilege: "SERVER MANAGEMENT ON DBMS", database: "system", statement: "SHOW SERVERS"},
	{action: "enable server", privilege: "ENABLE SERVER ON DBMS", before: []string{"CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}"}, database: "system", statement: "ENABLE SERVER 'made#'"},
	{action: "alter server", privilege: "ALTER SERVER ON DBMS", before: []string{"CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}", "ENABLE SERVER 'made#'"}, database: "system", statement: "ALTER SERVER 'made#' SET OPTIONS {modeConstraint: 'NONE'}"},
	{action: "rename server", privilege: "RENAME SERVER ON DBMS", before: []string{"CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}", "ENABLE SERVER 'made#'"}, database: "system", statement: "RENAME SERVER 'made#' TO 'renamed#'"},
	{action: "drop server", privilege: "DROP SERVER ON DBMS", before: []string{"CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}"}, database: "system", statement: "DROP SERVER 'made#'"},
	{action: "deallocate database", privilege: "DEALLOCATE DATABASE ON DBMS", before: []string{"CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}", "ENABLE SERVER 'made#'"}, database: "system", statement: "DRYRUN DEALLOCATE DATABASES FROM SERVER 'made#'"},
	{action: "create server", privilege: "CREATE SERVER ON DBMS", database: "system", statement: "CREATE SERVER 'made#' OPTIONS {address: 'localhost:9'}"},
	{action: "reallocate database", privilege: "REALLOCATE DATABASE ON DBMS", database: "system", statement: "DRYRUN REALLOCATE DATABASES"},
	{action: "show user credentials", privilege: "SHOW USER CREDENTIALS ON DBMS", with: []string{"GRANT SHOW USER ON DBMS TO tested"}, database: "system", statement: "SHOW USERS AS COMMANDS"},
	{action: "show user metadata", privilege: "SHOW USER METADATA ON DBMS", with: []string{"GRANT SHOW USER ON DBMS TO tested"}, before: []string{"ALTER USER eve SET TAGS ['x']"}, database: "system",
		statement: "SHOW USERS YIELD user, tags WHERE user = 'eve' RETURN tags", hidden: "<nil>", after: []string{"ALTER USER eve REMOVE ALL TAGS"}},
	{action: "execute function", privilege: "EXECUTE USER DEFINED FUNCTION test.double ON DBMS", database: "neo4j", statement: "RETURN test.double(1) AS n"},
	{action: "execute boosted function", privilege: "EXECUTE BOOSTED USER DEFINED FUNCTION test.boosted ON DBMS", with: []string{"GRANT EXECUTE USER DEFINED FUNCTION test.boosted ON DBMS TO tested"}, database: "neo4j", statement: "RETURN test.boosted() AS n", hidden: "false"},
	{action: "debug", privilege: "DEBUG ON DBMS", with: []string{"GRANT EXECUTE PROCEDURE debug.trace ON DBMS TO tested"}, database: "neo4j", statement: "CALL debug.trace('RETURN 1 AS n')"},
	// Files
	{action: "load", privilege: "LOAD ON ALL DATA", database: "neo4j", statement: "LOAD CSV FROM '$file' AS row RETURN count(*) AS n"},
	{action: "load", privilege: "LOAD ON CIDR '127.0.0.1/32'", database: "neo4j", statement: "LOAD CSV FROM '$url' AS row RETURN count(*) AS n"},
}

// databaseOf returns where an administrator runs a command.
func databaseOf(command string) string {
	for _, word := range []string{" DATABASE", "SERVER", "ROLE", "USER", "ALIAS", "GRANT", "DENY", "REVOKE", "RULE"} {
		if strings.Contains(command, word) {
			return "system"
		}
	}
	return "neo4j"
}

func TestEveryPrivilege(t *testing.T) {
	connect, _ := compositeServerWithDrivers(t)
	administrator := connect("neo4j")
	run := func(database, query string) string {
		session := administrator.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		return rowsText(session.Run(query, nil))
	}
	path := filepath.Join(t.TempDir(), "people.csv")
	if err := os.WriteFile(path, []byte("Ann\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := httptest.NewServer(http.FileServer(http.Dir(filepath.Dir(path))))
	defer file.Close()
	file.URL += "/people.csv"
	if err := cypher.RegisterUserFunction("test.double", "", "test.double(n :: INTEGER) :: INTEGER", "", 1, 1, nil, func(values []any) (any, error) {
		return 2 * values[0].(int64), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := cypher.RegisterContextualUserFunction("test.boosted", "", "test.boosted() :: BOOLEAN", "", 0, 0, nil, nil, func(c cypher.UserFunctionContext, _ []any) (any, error) {
		return c.IsBoosted(), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := cypher.SetAtStartup("server.cypher.debugger.enabled=true"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cypher.SetAtStartup("server.cypher.debugger.enabled=false") }()
	admin := func(t *testing.T, commands ...string) {
		t.Helper()
		for _, command := range commands {
			if got := run(databaseOf(command), command); strings.Contains(got, "Neo4jError") {
				t.Fatalf("%s: %s", command, got)
			}
		}
	}
	admin(t, "CREATE (:Person {name: 'Ann'})-[:KNOWS]->(:Person {name: 'Bob'}), (:Animal), (:City)", "MATCH (p:Person {name: 'Bob'}) DETACH DELETE p",
		"REVOKE EXECUTE PROCEDURE * ON DBMS FROM PUBLIC", "REVOKE EXECUTE USER DEFINED FUNCTION * ON DBMS FROM PUBLIC", "REVOKE LOAD ON ALL DATA FROM PUBLIC", "CREATE USER joe SET PASSWORD 'password' CHANGE NOT REQUIRED")
	names := 0 // that are new
	for _, c := range privilegeCases {
		t.Run(c.privilege, func(t *testing.T) {
			admin(t, "CREATE ROLE tested", "GRANT ROLE tested TO joe", "GRANT ACCESS ON DATABASE neo4j TO tested")
			defer admin(t, "DROP ROLE tested")
			admin(t, c.with...)
			check := func(when string, allowed bool) {
				t.Helper()
				names++
				number := strconv.Itoa(names)
				for _, command := range c.before {
					admin(t, strings.ReplaceAll(command, "#", number))
				}
				statement := strings.NewReplacer("#", number, "$url", file.URL, "$file", path).Replace(c.statement)
				if strings.Contains(statement, "$ann") {
					transaction, id := transactionOf(t, connect("ann"), run)
					defer transaction.Close()
					statement = strings.ReplaceAll(statement, "$ann", id)
				}
				session := connect("joe").NewSession(neo4j.SessionConfig{DatabaseName: c.database, ImpersonatedUser: c.as})
				defer session.Close()
				got := rowsText(session.Run(statement, nil))
				for _, command := range c.after {
					_ = run(databaseOf(command), command) // there is nothing to undo after a refusal
				}
				refused := strings.Contains(got, "Neo.ClientError.Security.Forbidden")
				if c.hidden != "" {
					refused = refused || cmp.Or(got, "none") == c.hidden
				}
				if refused == allowed || allowed && strings.Contains(got, "Neo4jError") {
					t.Errorf("%s: %.300s", when, got)
				}
			}
			check("without it", false)
			admin(t, "GRANT "+c.privilege+" TO tested")
			check("with it", true)
			if c.action != "merge" {
				admin(t, "DENY "+c.privilege+" TO tested")
				check("denied", false)
			}
		})
	}
}

// transactionOf begins a transaction that runs until the test closes it.
func transactionOf(t *testing.T, driver neo4j.Driver, run func(database, query string) string) (neo4j.Transaction, string) {
	t.Helper()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	t.Cleanup(func() { _ = session.Close() })
	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsText(transaction.Run("RETURN 1 AS n", nil)); got != "1" {
		t.Fatal(got)
	}
	ids := strings.Split(run("neo4j", "SHOW TRANSACTIONS YIELD transactionId, username, startTime WHERE username = 'ann' RETURN transactionId ORDER BY startTime DESC LIMIT 1"), ", ")
	return transaction, ids[0]
}

// Nothing in GrafQLite is about the secrets of a provider, apart from
// procedures that write them. Everybody can use SHOW DATABASES.
var privilegesWithoutUse = []string{"show database", "read secrets", "write secrets", "show secrets", "secrets management"}

func TestPrivilegeCasesAreComplete(t *testing.T) {
	for _, row := range showSupportedPrivileges().Rows {
		action := row[0].(string)
		if !slices.Contains(privilegesWithoutUse, action) && !slices.ContainsFunc(privilegeCases, func(c privilegeCase) bool { return c.action == action }) {
			t.Errorf("no case for %q", action)
		}
	}
}

func TestPrivilegesToSeeDatabases(t *testing.T) {
	_, run := compositeServerWithDrivers(t)
	const names = "joe> SHOW DATABASES YIELD name RETURN name ORDER BY name"
	for _, step := range []struct{ command, want string }{
		{"CREATE USER joe SET PASSWORD 'password' CHANGE NOT REQUIRED", "neo4j, system"},
		{"CREATE ROLE tested", "neo4j, system"},
		{"GRANT ROLE tested TO joe", "neo4j, system"},
		{"DENY ALL DBMS PRIVILEGES ON DBMS TO tested", "neo4j, system"},
		{"GRANT ALTER DATABASE ON DATABASE old TO tested", "neo4j, old, system"},
		{"DENY DATABASE MANAGEMENT ON DBMS TO tested", "neo4j, old, system"},
	} {
		if got := run("system", step.command); got != "" {
			t.Fatal(got)
		}
		if got := run("system", names); got != step.want {
			t.Errorf("after %s: %s, want %s", step.command, got, step.want)
		}
	}
}
