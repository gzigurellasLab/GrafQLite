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
