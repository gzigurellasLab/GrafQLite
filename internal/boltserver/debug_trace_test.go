package boltserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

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

// A query in the debugger holds its connection, and nothing that the other
// connections need.
func TestDebugQueryOfAnotherConnection(t *testing.T) {
	server, run := roleServer(t)
	changeSetting(t, dialBolt(t, newProtocolServer(t)), debuggerSetting, "true")
	connect := serveUsers(t, server)
	type end struct {
		rows string
		err  error
	}
	var session string
	attach := func(user, query string, configure ...func(*neo4j.TransactionConfig)) (string, chan end) {
		t.Helper()
		ended := make(chan end, 1)
		client := connect(user).NewSession(neo4j.SessionConfig{})
		go func() {
			defer client.Close()
			params := map[string]any{"cypher.debug": map[string]any{"sessionId": session}}
			result, err := client.Run("CYPHER debugSession=attach "+query, params, configure...)
			var rows []string
			for err == nil && result.Next() {
				rows = append(rows, fmt.Sprint(result.Record().Values...))
			}
			if err == nil {
				err = result.Err()
			}
			ended <- end{strings.Join(rows, " "), err}
		}()
		for range 500 {
			if ids := run("CALL debug.session.status('" + session + "') YIELD queryIdList UNWIND queryIdList AS id RETURN id"); len(ids) != 0 {
				return ids[0], ended
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("%s does not attach: %v", query, (<-ended).err)
		return "", nil
	}
	control := func(call, query string) {
		t.Helper()
		run("CALL debug.query." + strings.Replace(call, "$", "'"+session+"', '"+query+"'", 1))
	}
	run("CREATE (:Person {name: 'Ann', secret: 1})")
	session = run("CALL debug.startSession()")[0]
	run("CALL debug.session.grantUser('" + session + "', 'ann', 'Runner')") // without the privilege DEBUG
	run("DENY READ {secret} ON GRAPH * NODES Person TO reader")

	query, ended := attach("ann", "MATCH (n:Person) RETURN n, n.secret AS secret")
	control("step($, 2)", query)
	at := ""
	for range 500 {
		if got := run("CALL debug.query.status('" + session + "', '" + query + "') YIELD pausedAt AS at RETURN at.variables.n.name, at.variables.n.secret, at.variables.secret"); len(got) != 0 {
			if at = got[0]; strings.Contains(at, "Ann") {
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if at != "Ann <nil> <nil>" {
		t.Errorf("the row is %s", at)
	}
	control("continue($)", query)
	if got := <-ended; got.err != nil || !strings.HasSuffix(got.rows, "<nil>") {
		t.Errorf("result %s, %v", got.rows, got.err)
	}

	query, ended = attach("neo4j", "MATCH (n:Person) SET n.age = 38 CREATE (m:New) RETURN n.age")
	run("CREATE (:Other)") // the other query has not changed anything yet
	control("step($, 1)", query)
	run("CREATE (:Other)")
	if got := fmt.Sprint(run("MATCH (n:New) RETURN n")); got != "[]" {
		t.Errorf("the change of the paused query is visible: %s", got)
	}
	control("detach($)", query)
	if got := <-ended; got.err != nil || got.rows != "38" {
		t.Errorf("result %s, %v", got.rows, got.err)
	}
	if got := fmt.Sprint(run("MATCH (n) WHERE n:New OR n:Other RETURN labels(n)[0] ORDER BY labels(n)[0]")); got != "[New Other Other]" {
		t.Errorf("nodes %s", got)
	}

	_, ended = attach("neo4j", "RETURN 1", neo4j.WithTxTimeout(300*time.Millisecond))
	select {
	case got := <-ended:
		if got.err == nil {
			t.Error("the timeout of the transaction does not end the query")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the timeout of the transaction does not end the query")
	}
}

// The events arrive while the queries run, and not when the stream ends.
func TestEventStreamOverBolt(t *testing.T) {
	server, run := roleServer(t)
	changeSetting(t, dialBolt(t, newProtocolServer(t)), debuggerSetting, "true")
	connect := serveUsers(t, server)
	id := run("CALL debug.startSession({breakOnStart: false})")[0]
	open := "CALL debug.event.stream($id)"
	login := func() *boltClient {
		client := connectBolt(t, server, 0)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1", "scheme": "basic", "principal": "neo4j", "credentials": "password"})
		return client
	}
	other := login()
	// wantClosed opens another stream, which needs the last one to be closed.
	wantClosed := func() {
		t.Helper()
		for range 500 {
			answer := other.ask(msgRun, open, map[string]any{"id": id}, map[string]any{})
			other.expect(msgSuccess, msgReset)
			if answer.tag == msgSuccess {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Error("the stream stays open")
	}

	stream := func(configure ...func(*neo4j.TransactionConfig)) (neo4j.Session, neo4j.Result) {
		t.Helper()
		session := connect("neo4j").NewSession(neo4j.SessionConfig{})
		result, err := session.Run("CALL debug.event.stream($id) YIELD event RETURN event.type AS type, event.queryId AS query", map[string]any{"id": id}, configure...)
		if err != nil {
			t.Fatal(err)
		}
		return session, result
	}
	session, events := stream()
	defer session.Close()
	wantEvent := func(want string) string {
		t.Helper()
		if !events.Next() {
			t.Fatalf("no event %s: %v", want, events.Err())
		}
		if got := events.Record().Values[0]; got != want {
			t.Errorf("event %v, want %s", got, want)
		}
		query, _ := events.Record().Values[1].(string)
		return query
	}
	debugged := connect("neo4j").NewSession(neo4j.SessionConfig{})
	defer debugged.Close()
	for range 3 {
		result, err := debugged.Run("CYPHER debugSession=attach RETURN 1", map[string]any{"cypher.debug": map[string]any{"sessionId": id}})
		if err != nil {
			t.Fatal(err)
		}
		if query := wantEvent("QueryAttached"); query != wantEvent("QueryEnded") {
			t.Error("the events are of different queries")
		}
		if _, err := result.Consume(); err != nil {
			t.Fatal(err)
		}
	}
	run("CALL debug.event.closeStream('" + id + "')")
	wantEvent("EndOfStream")
	if events.Next() || events.Err() != nil {
		t.Errorf("more events: %v", events.Err())
	}
	if summary, err := events.Consume(); err != nil || summary.Query().Text() == "" {
		t.Errorf("summary %v", err)
	}

	// Who reads no more closes the stream, in each way.
	_, events = stream(neo4j.WithTxTimeout(200 * time.Millisecond))
	if events.Next() || events.Err() == nil {
		t.Error("the timeout does not end the stream")
	}
	wantClosed()

	client := login()
	client.expect(msgSuccess, msgRun, open, map[string]any{"id": id}, map[string]any{})
	client.expect(msgSuccess, msgReset)
	wantClosed()
	client.expect(msgSuccess, msgRun, open, map[string]any{"id": id}, map[string]any{})
	client.expect(msgSuccess, msgDiscardAll, map[string]any{"n": int64(-1)})
	wantClosed()
	client.expect(msgSuccess, msgRun, open, map[string]any{"id": id}, map[string]any{})
	client.conn.Close()
	wantClosed()
}
