package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const debuggerSetting = "server.cypher.debugger.enabled"

// A trace shows what the user can read and nothing else, and needs the
// privileges of the query that it runs.
func TestTraceKeepsThePrivileges(t *testing.T) {
	server, run := roleServer(t)
	changeSetting(t, dialBolt(t, newProtocolServer(t)), debuggerSetting, "true")
	fails := func(user, query, want string) {
		t.Helper()
		err := runForError(t, serveUsers(t, server)(user), "", query)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s> %s: %v, want %s", user, query, err, want)
		}
	}
	trace := func(query string) string {
		return fmt.Sprintf("CALL debug.trace(%q, {}, {limit: 1000}, {plan: false, resultRows: 100}) YIELD event "+
			"WITH event WHERE event.type = 'Result' RETURN event.row.x AS x ORDER BY x", query)
	}
	run("CREATE (:Person {name: 'Ann', secret: 1})-[:KNOWS]->(:Hidden {name: 'Bob'})")

	all := "MATCH (n) RETURN n.name AS x"
	fails("ann", trace(all), "DEBUG")
	if got := run("ann> CALL debug.help('') YIELD topic RETURN count(*) > 10"); fmt.Sprint(got) != "[true]" {
		t.Errorf("help: %s", got)
	}
	run("CREATE ROLE debugging")
	run("GRANT DEBUG ON DBMS TO debugging")
	run("GRANT ROLE debugging TO ann, bob")
	if got := fmt.Sprint(run("ann> " + trace(all))); got != "[Ann Bob]" {
		t.Errorf("all names: %s", got)
	}
	run("DENY TRAVERSE ON GRAPH * NODES Hidden TO reader")
	run("DENY READ {secret} ON GRAPH * NODES Person TO reader")
	for query, want := range map[string]string{
		all:                                     "[Ann]",
		"MATCH (n:Person) RETURN n.secret AS x": "[<nil>]",
		"MATCH (n)-->(m) RETURN m.name AS x":    "[]",
	} {
		if got := fmt.Sprint(run("ann> " + trace(query))); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	// The intermediate rows hide the same.
	rows := run("ann> CALL debug.trace('MATCH (n) WITH n, n.secret AS s RETURN count(*) AS c', {}, {}, {populateEntities: 'properties'}) YIELD event " +
		"WITH event.variables AS v WHERE v.n IS NOT NULL RETURN v.n.name, v.n.secret, v.s")
	for _, row := range rows {
		if row != "Ann <nil> <nil>" {
			t.Errorf("row %s", row)
		}
	}
	if len(rows) == 0 {
		t.Error("no rows")
	}
	predicate := "CALL debug.trace('MATCH (n:Person) RETURN n', {}, {operators: [{id: 0, where: 'n.secret = 1'}]}, {plan: false}) YIELD event RETURN event.type"
	if got := fmt.Sprint(run("ann> " + predicate)); got != "[EndOfStream]" {
		t.Errorf("predicate on a hidden property: %s", got)
	}
	if got := fmt.Sprint(run(predicate)); got != "[RowData EndOfStream]" {
		t.Errorf("predicate of the administrator: %s", got)
	}

	// Procedures and functions in the query need their own privileges, and the
	// query cannot bring parameters of the server.
	run("DENY EXECUTE PROCEDURE db.labels ON DBMS TO reader")
	fails("ann", trace("CALL db.labels() YIELD label RETURN label AS x"), "db.labels")
	fails("ann", "CALL debug.trace('RETURN 1 AS x', {`"+cypher.EntityAccessFilterParam+"`: NULL}) YIELD event RETURN event", "not available")
	fails("bob", trace("CREATE (n) RETURN n AS x"), "only read queries")
	fails("bob", trace("SHOW USERS"), "only read queries")
	fails("bob", trace("USE system MATCH (n) RETURN n AS x"), "USE")

	run("GRANT EXECUTE BOOSTED PROCEDURE debug.trace ON DBMS TO debugging")
	if got := fmt.Sprint(run("ann> " + trace(all))); got != "[Ann Bob]" {
		t.Errorf("boosted: %s", got)
	}
	run("DENY DEBUG ON DBMS TO reader")
	fails("ann", trace(all), "DEBUG")
}

func TestDebugSessionsBelongToTheirUsers(t *testing.T) {
	server, run := roleServer(t)
	changeSetting(t, dialBolt(t, newProtocolServer(t)), debuggerSetting, "true")
	for _, call := range []string{"debug.startSession()", "debug.listSessions()", "debug.session.status('x')"} {
		if err := runForError(t, serveUsers(t, server)("ann"), "", "CALL "+call); !strings.Contains(err.Error(), "DEBUG") {
			t.Errorf("%s: %v", call, err)
		}
	}
	run("CREATE ROLE debugging")
	run("GRANT DEBUG ON DBMS TO debugging")
	run("GRANT ROLE debugging TO ann, bob")
	id := run("ann> CALL debug.startSession({breakOnStart: false})")[0]
	if got := run("CALL debug.listSessions()"); len(got) != 0 { // not even for an administrator
		t.Errorf("sessions of neo4j: %s", got)
	}
	run("ann> CALL debug.session.grantUser('" + id + "', 'bob', 'Runner')")
	if got := fmt.Sprint(run("bob> CALL debug.listSessions() YIELD sessionId, role")); got != "["+id+" Runner]" {
		t.Errorf("sessions of bob: %s", got)
	}
}
