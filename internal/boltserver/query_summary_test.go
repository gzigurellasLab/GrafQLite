package boltserver

import (
	"net"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestBoltSummaryNamesTheSessionDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("other_alias", "other"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go NewServerWithManager(manager, "graphdb 1.0").Serve(listener)
	driver := newDriver(t, "bolt://"+listener.Addr().String())
	defer driver.Close()

	for _, test := range []struct{ session, query, want string }{
		{"", "RETURN 1", "neo4j"},
		{"", "SHOW DATABASES", "neo4j"},
		{"system", "SHOW DATABASES", "system"},
		{"other", "RETURN 1", "other"},
		{"other_alias", "RETURN 1", "other"},
		// As in Neo4j, USE does not change the reported database.
		{"", "USE other RETURN 1", "neo4j"},
	} {
		t.Run(test.session+" "+test.query, func(t *testing.T) {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: test.session})
			defer session.Close()
			result, err := session.Run(test.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			summary, err := result.Consume()
			if err != nil {
				t.Fatal(err)
			}
			if got := summaryDatabase(summary); got != test.want {
				t.Errorf("autocommit database = %q; want %q", got, test.want)
			}
			if test.session == "system" || strings.HasPrefix(test.query, "USE ") {
				return // not available in an explicit transaction
			}
			transaction, err := session.BeginTransaction()
			if err != nil {
				t.Fatal(err)
			}
			defer transaction.Close()
			result, err = transaction.Run(test.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			if summary, err = result.Consume(); err != nil {
				t.Fatal(err)
			}
			if got := summaryDatabase(summary); got != test.want {
				t.Errorf("transaction database = %q; want %q", got, test.want)
			}
		})
	}
}

// A client that discards the rows still gets the plan and notifications.
func TestBoltDiscardKeepsTheSummary(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{FetchSize: 1})
	defer session.Close()

	result, err := session.Run("EXPLAIN MATCH (a)-[:MISSING]->(b) RETURN a", nil)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := result.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if summary.Plan() == nil || len(summary.Notifications()) == 0 || summaryDatabase(summary) != "neo4j" {
		t.Fatalf("plan = %v, notifications = %v, database = %q", summary.Plan(), summary.Notifications(), summaryDatabase(summary))
	}
}

func summaryDatabase(summary neo4j.ResultSummary) string {
	if summary.Database() == nil {
		return ""
	}
	return summary.Database().Name()
}

func TestBoltSummaryCountsUpdates(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()
	run := func(query string) neo4j.ResultSummary {
		t.Helper()
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return summary
	}

	summary := run("CREATE (:A {x: 1})-[:R {y: 1}]->(:B:C)")
	counters := summary.Counters()
	if counters.NodesCreated() != 2 || counters.RelationshipsCreated() != 1 || counters.LabelsAdded() != 3 || counters.PropertiesSet() != 2 {
		t.Errorf("CREATE counters = %+v", counters)
	}
	if summary.StatementType() != neo4j.StatementTypeWriteOnly {
		t.Errorf("CREATE type = %v; want write only", summary.StatementType())
	}
	if summary.ResultAvailableAfter() < 0 || summary.ResultConsumedAfter() < 0 {
		t.Errorf("timings = %v, %v; want both reported", summary.ResultAvailableAfter(), summary.ResultConsumedAfter())
	}
	if run("MATCH (n:A) RETURN n").Counters().ContainsUpdates() {
		t.Error("a read reports updates")
	}
	if got := run("CREATE INDEX a_x FOR (n:A) ON (n.x)").Counters().IndexesAdded(); got != 1 {
		t.Errorf("indexes added = %d; want 1", got)
	}
	if run("CREATE INDEX a_x IF NOT EXISTS FOR (n:A) ON (n.x)").Counters().ContainsUpdates() {
		t.Error("an index that already exists reports updates")
	}
	if got := run("DROP INDEX a_x").Counters().IndexesRemoved(); got != 1 {
		t.Errorf("indexes removed = %d; want 1", got)
	}
	if run("DROP INDEX a_x IF EXISTS").Counters().ContainsUpdates() {
		t.Error("dropping a missing index reports updates")
	}
	if got := run("MATCH (n) DETACH DELETE n").Counters(); got.NodesDeleted() != 2 || got.RelationshipsDeleted() != 1 {
		t.Errorf("DELETE counters = %+v", got)
	}
}

func TestBoltSummaryCountsUserChanges(t *testing.T) {
	uri, stop := startAuthServer(t)
	defer stop()
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close()
	for _, test := range []struct {
		query string
		want  int
	}{
		{"CREATE USER bob SET PASSWORD 'password1'", 1},
		{"CREATE USER bob IF NOT EXISTS SET PASSWORD 'password1'", 0},
		{"CREATE OR REPLACE USER bob SET PASSWORD 'password2'", 2},
		{"CREATE OR REPLACE USER carol SET PASSWORD 'password2'", 1},
		{"ALTER USER bob SET PASSWORD 'password3'", 1},
		{"ALTER USER bob IF EXISTS SET PASSWORD 'password4' CHANGE NOT REQUIRED", 1},
		{"ALTER USER nobody IF EXISTS SET PASSWORD 'password4'", 0},
		{"RENAME USER bob TO dave", 1},
		{"RENAME USER bob IF EXISTS TO erin", 0},
		{"DROP USER dave", 1},
		{"DROP USER dave IF EXISTS", 0},
		{"SHOW USERS", 0},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		counters := summary.Counters()
		if counters.SystemUpdates() != test.want || counters.ContainsSystemUpdates() != (test.want != 0) || counters.ContainsUpdates() {
			t.Errorf("%s: system updates = %d (%t), graph updates = %t; want %d", test.query, counters.SystemUpdates(), counters.ContainsSystemUpdates(), counters.ContainsUpdates(), test.want)
		}
	}
}

func TestBoltSummaryCountsChangesOfCatalogs(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	driver := serveUsers(t, NewServerWithManagerUsers(manager, "test", map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}}))("neo4j")
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close()
	updates := func(query string) int {
		t.Helper()
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return summary.Counters().SystemUpdates()
	}
	for _, test := range []struct {
		query string
		want  int
	}{
		{"CREATE USER una SET PASSWORD 'password1'", 1},
		// Roles.
		{"CREATE ROLE one", 1},
		{"CREATE ROLE one IF NOT EXISTS", 0},
		{"CREATE OR REPLACE ROLE one", 2},
		{"CREATE OR REPLACE ROLE two", 1},
		{"GRANT ROLE one, two TO una", 2},
		{"GRANT ROLE one, two TO una", 0},
		{"REVOKE ROLE one FROM una", 1},
		{"REVOKE ROLE one, two FROM una", 1},
		// Privileges: one for each row of SHOW PRIVILEGES.
		{"GRANT ACCESS ON DATABASE neo4j, system TO one, two", 4},
		{"GRANT ACCESS ON DATABASE neo4j TO one", 0},
		{"GRANT READ {a, b} ON GRAPH * NODES A, B TO one", 4},
		{"GRANT READ {a, c} ON GRAPH * NODES A TO one", 1},
		{"GRANT MATCH {*} ON GRAPH * TO one", 2},
		{"GRANT WRITE ON GRAPH * TO one", 2},
		{"GRANT CREATE ON GRAPH * TO one", 2},
		{"GRANT SET LABEL A, B ON GRAPH * TO one", 2},
		{"DENY ACCESS ON DATABASE neo4j TO one", 1},
		{"CREATE ROLE three AS COPY OF one", 3},
		{"CREATE ROLE four AS COPY OF two", 2},
		{"CREATE OR REPLACE ROLE four AS COPY OF one", 4},
		{"REVOKE ACCESS ON DATABASE neo4j, system FROM one", 3},
		{"REVOKE GRANT WRITE ON GRAPH * FROM one", 2},
		{"REVOKE WRITE ON GRAPH * FROM one", 0},
		{"RENAME ROLE three TO five", 1},
		{"DROP ROLE four", 1},
		{"DROP ROLE four IF EXISTS", 0},
		// Auth rules.
		{"CYPHER 25 CREATE AUTH RULE r SET CONDITION abac.oidc.user_attribute('x') = 'y'", 1},
		{"CYPHER 25 CREATE AUTH RULE r IF NOT EXISTS SET CONDITION abac.oidc.user_attribute('x') = 'y'", 0},
		{"CYPHER 25 CREATE OR REPLACE AUTH RULE r SET CONDITION abac.oidc.user_attribute('x') = 'y'", 2},
		{"CYPHER 25 ALTER AUTH RULE r SET ENABLED false", 1},
		{"CYPHER 25 GRANT ROLE two TO AUTH RULE r", 1},
		{"CYPHER 25 RENAME AUTH RULE r TO s", 1},
		{"CYPHER 25 DROP AUTH RULE s", 1},
		{"CYPHER 25 DROP AUTH RULE s IF EXISTS", 0},
		// Databases and aliases.
		{"CREATE DATABASE films", 1},
		{"CREATE DATABASE films IF NOT EXISTS WAIT", 0},
		{"CREATE OR REPLACE DATABASE films WAIT", 2},
		{"STOP DATABASE films WAIT", 1},
		{"STOP DATABASE films WAIT", 1},
		{"START DATABASE films WAIT", 1},
		{"ALTER DATABASE films SET ACCESS READ ONLY WAIT", 1},
		{"ALTER DATABASE none IF EXISTS SET ACCESS READ ONLY", 0},
		{"CREATE ALIAS cinema FOR DATABASE films", 1},
		{"CREATE ALIAS cinema IF NOT EXISTS FOR DATABASE films", 0},
		{"CREATE OR REPLACE ALIAS cinema FOR DATABASE films", 2},
		{"CREATE OR REPLACE ALIAS theatre FOR DATABASE films", 1},
		{"ALTER ALIAS cinema SET DATABASE TARGET neo4j", 1},
		{"DROP ALIAS cinema FOR DATABASE", 1},
		{"DROP ALIAS cinema IF EXISTS FOR DATABASE", 0},
		{"DROP DATABASE films CASCADE ALIASES WAIT", 2},
		{"DROP DATABASE films IF EXISTS", 0},
		{"CREATE COMPOSITE DATABASE both WAIT", 1},
		{"CREATE ALIAS both.a FOR DATABASE neo4j", 1},
		{"CREATE ALIAS both.b FOR DATABASE neo4j", 1},
		{"DROP COMPOSITE DATABASE both CASCADE ALIASES WAIT", 3},
		{"SHOW DATABASES", 0},
	} {
		if got := updates(test.query); got != test.want {
			t.Errorf("%s: system updates = %d; want %d", test.query, got, test.want)
		}
	}
}
