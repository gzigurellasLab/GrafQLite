package cypher

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type endOfQuery struct {
	result *Result
	err    error
}

type stopToken struct{ atomic.Bool }

func (s *stopToken) IsCancelled() bool { return s.Load() }

// attach runs a query in a session and returns its id, once it is there.
func (c debugClient) attach(user, session, query string, params Params) (string, chan endOfQuery) {
	c.t.Helper()
	before, _ := c.call("ann", "session.status($p0) YIELD queryIdList RETURN queryIdList", session)
	all := Params{"__gql.principal": user, "cypher.debug": map[string]any{"sessionId": session}}
	for name, value := range params {
		all[name] = value
	}
	parsed, ended := mustParse(c.t, "CYPHER debugSession=attach "+query), make(chan endOfQuery, 1)
	go func() {
		result, err := ExecParams(c.g, parsed, all)
		ended <- endOfQuery{result, err}
	}()
	for range 1000 {
		ids, err := c.call("ann", "session.status($p0) YIELD queryIdList RETURN last(queryIdList)", session)
		if err != nil {
			c.t.Fatal(err)
		}
		if id := strings.Trim(ids, `[]"`); id != "<null>" && !strings.Contains(before, `"`+id+`"`) {
			return id, ended
		}
		select {
		case end := <-ended:
			ended <- end
			return "", ended
		case <-time.After(time.Millisecond):
		}
	}
	c.t.Fatal("the query does not attach")
	return "", nil
}

// at waits until the status of a query is the wanted one.
func (c debugClient) at(want, session, query string) {
	c.t.Helper()
	got := ""
	for range 1000 {
		status, err := c.call("ann", "query.status($p0, $p1) YIELD status, pausedAt AS at RETURN [status, at.type, at.operatorId, at.rowNumber, at.breakpointId]", session, query)
		if err != nil {
			c.t.Fatal(err)
		}
		if got = strings.NewReplacer("[", "", "]", "", ", <null>", "", `"`, "").Replace(status); got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	c.t.Fatalf("status %s, want %s", got, want)
}

func (c debugClient) ends(want string, ended chan endOfQuery) {
	c.t.Helper()
	select {
	case end := <-ended:
		if end.err != nil {
			c.t.Errorf("error %v, want %s", end.err, want)
		} else if got := fmt.Sprint(end.result.WireRows()); got != want {
			c.t.Errorf("result %s, want %s", got, want)
		}
	case <-time.After(10 * time.Second):
		c.t.Fatal("the query does not end")
	}
}

const friendsResult = "[[Alice 1] [Bob 2]]"

func TestAttachedQueryPausesAndSteps(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
	c.at("PausedAtStart", session, query)
	c.want("", "ann", "query.step($p0, $p1, 1)", session, query)
	c.at("Paused, StepCompleted, 4, 0", session, query)
	c.want("", "ann", "query.step($p0, $p1, 4)", session, query) // the other rows of Alice, and two of the next operator
	c.at("Paused, StepCompleted, 3, 1", session, query)
	c.want(`["Alice", 51]`, "ann", "query.status($p0, $p1) YIELD pausedAt AS at RETURN at.variables.name, at.variables.age", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(friendsResult, ended)
	c.want(`[[]]`, "ann", "session.status($p0) YIELD queryIdList RETURN queryIdList", session)
	c.fails("no query", "ann", "query.continue($p0, $p1)", session, query)
}

func TestBreakpoints(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
	c.want(`[1]`, "ann", "query.setRowBreakpoint($p0, $p1, 4, 2)", session, query)
	c.want(`[2]`, "ann", "query.setConditionalBreakpoint($p0, $p1, 3, 'age < $least OR age IS NULL AND debug.rowNumber() > 2', {least: 26})", session, query)
	c.want(`[3]`, "ann", "query.setBreakpoint($p0, $p1, 1)", session, query)
	c.want(`[3]`, "ann", "query.setBreakpoint($p0, $p1, 1)", session, query)
	c.want(`[1]`, "ann", "query.setRowBreakpoint($p0, $p1, 4, 2)", session, query)
	c.want(`[4]`, "ann", "query.setConditionalBreakpoint($p0, $p1, 2, '1 / (age - age) = 1')", session, query)
	for call, want := range map[string]string{
		"query.setBreakpoint($p0, $p1, 77)":                                   "no operator 77",
		"query.setBreakpoint($p0, $p1, 5)":                                    "operator 5",
		"query.setRowBreakpoint($p0, $p1, 4, -1)":                             "row",
		"query.setConditionalBreakpoint($p0, $p1, 3, 'nope = 1')":             "nope",
		"query.setConditionalBreakpoint($p0, $p1, 3, 'EXISTS { MATCH (n) }')": "database",
		"query.removeBreakpoint($p0, $p1, 9)":                                 "no breakpoint 9",
		"query.step($p0, $p1, 0)":                                             "step",
	} {
		c.fails(want, "ann", call, session, query)
	}

	step := func(want string) {
		t.Helper()
		c.want("", "ann", "query.continue($p0, $p1)", session, query)
		c.at(want, session, query)
	}
	step("Paused, BreakpointHit, 4, 2, 1")
	step("Paused, BreakpointHit, 3, 0, 2")
	step("Paused, BreakpointHit, 3, 5, 2")
	step("Paused, BreakpointHit, 1, 0, 3")
	c.want(`[1, 4, "row", 2, <null>, <null>, "enabled", 1, 0, 0, <null>] `+
		`[2, 3, "conditional", <null>, "age < $least OR age IS NULL AND debug.rowNumber() > 2", {least: 26}, "enabled", 2, 0, 0, <null>] `+
		`[3, 1, "unconditional", <null>, <null>, <null>, "enabled", 1, 0, 0, <null>] `+
		`[4, 2, "conditional", <null>, "1 / (age - age) = 1", {}, "disabledByError", 0, 1, 0, "/ by zero"]`,
		"ann", "query.listBreakpoints($p0, $p1)", session, query)
	c.want("", "ann", "query.setBreakpointEnabled($p0, $p1, 3, false)", session, query)
	c.want("", "ann", "query.removeBreakpoint($p0, $p1, 2)", session, query)
	c.want(`["disabled"]`, "ann", "query.listBreakpoints($p0, $p1) YIELD state, operatorId WHERE operatorId = 1 RETURN state", session, query)
	c.want(`[1]`, "ann", "query.clearBreakpoints($p0, $p1, 1)", session, query)
	c.want(`[2]`, "ann", "query.clearBreakpoints($p0, $p1)", session, query)
	c.at("Paused, BreakpointHit, 1, 0, 3", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(friendsResult, ended)
}

func TestBreakStopsARunningQuery(t *testing.T) {
	c := newDebugClient(t)
	session, stop := c.start("ann", map[string]any{"breakOnStart": false}), &stopToken{}
	query, ended := c.attach("ann", session, "UNWIND range(1, 1000000000000) AS x RETURN count(x) AS n", Params{"__gql.cancel": stop})
	c.at("Running", session, query)
	c.fails("not paused", "ann", "query.step($p0, $p1, 1)", session, query)
	c.want("", "ann", "query.break($p0, $p1)", session, query)
	for range 1000 {
		if status, _ := c.call("ann", "query.status($p0, $p1) YIELD status, pausedAt RETURN status, pausedAt.type", session, query); status == `["Paused", "Break"]` {
			break
		}
		time.Sleep(time.Millisecond)
	}
	c.want(`["Paused", "Break"]`, "ann", "query.status($p0, $p1) YIELD status, pausedAt RETURN status, pausedAt.type", session, query)
	c.want("", "ann", "session.continue($p0)", session)
	c.at("Running", session, query)
	c.want("", "ann", "session.break($p0)", session)
	c.want("", "ann", "query.detach($p0, $p1)", session, query)
	c.want(`[[]]`, "ann", "session.status($p0) YIELD queryIdList RETURN queryIdList", session)
	select {
	case end := <-ended:
		t.Errorf("ended with %v", end.err)
	case <-time.After(20 * time.Millisecond):
	}
	stop.Store(true)
	<-ended
}

func TestQueriesGoOnWithoutTheirSession(t *testing.T) {
	c := newDebugClient(t)
	for name, end := range map[string]func(session, query string){
		"terminate": func(session, _ string) { c.want("", "ann", "terminateSession($p0)", session) },
		"detach":    func(session, query string) { c.want("", "ann", "query.detach($p0, $p1)", session, query) },
		"disable": func(string, string) {
			if err := setSetting(debuggerSetting, "false"); err != nil {
				t.Error(err)
			}
			if err := setSetting(debuggerSetting, ""); err != nil {
				t.Error(err)
			}
		},
		"unused": func(session, _ string) {
			c.want("", "ann", "session.setConfig($p0, {idleTimeout: duration('PT0.05S')})", session)
		},
	} {
		session := c.start("ann", nil)
		query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
		if query == "" {
			t.Fatalf("%s: %v", name, (<-ended).err)
		}
		end(session, query)
		c.ends(friendsResult, ended)
	}
}

func TestPausedQueryCanBeTerminated(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	stop := &stopToken{}
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30), "__gql.cancel": stop})
	c.at("PausedAtStart", session, query)
	stop.Store(true)
	if end := <-ended; !errors.Is(end.err, ErrQueryTerminated) {
		t.Errorf("error %v", end.err)
	}
	c.want(`[[]]`, "ann", "session.status($p0) YIELD queryIdList RETURN queryIdList", session)
}

func TestWhoCanAttachQueries(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", map[string]any{"breakOnStart": false})
	refused := func(want, user, query string, params Params) {
		t.Helper()
		params["__gql.principal"] = user
		_, err := ExecParams(c.g, mustParse(t, query), params)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s> %s: %v, want %s", user, query, err, want)
		}
	}
	given := func() Params { return Params{"cypher.debug": map[string]any{"sessionId": session}} }
	const query = "CYPHER debugSession=attach RETURN 1 AS x"
	refused("no debug session", "bob", query, given())
	refused("`cypher.debug`", "ann", query, Params{})
	refused("`cypher.debug`", "ann", query, Params{"cypher.debug": map[string]any{"sessionId": int64(1)}})
	refused("PROFILE", "ann", "CYPHER debugSession=attach PROFILE RETURN 1 AS x", given())
	refused("parallel", "ann", "CYPHER debugSession=attach runtime=parallel RETURN 1 AS x", given())
	refused("with USE cannot attach", "ann", "CYPHER debugSession=attach MATCH (n) CALL { USE other MATCH (m) RETURN m } RETURN 1 AS x", given())
	refused("debugSession", "ann", "CALL debug.trace('"+query+"') YIELD event RETURN event", given())
	c.want("", "ann", "session.grantUser($p0, 'bob', 'Runner')", session)
	_, ended := c.attach("bob", session, "RETURN 1 AS x", nil)
	c.ends("[[1]]", ended)
	if _, err := Parse("CYPHER debugSession=start RETURN 1"); err == nil {
		t.Error("another value is accepted")
	}
	_ = setSetting(debuggerSetting, "false")
	t.Cleanup(func() { _ = setSetting(debuggerSetting, "") })
	refused("disabled", "ann", query, given())
}

func TestAttachedQueryKeepsCommittedBatches(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", map[string]any{"breakOnStart": false})
	_, err := ExecParams(c.g, mustParse(t, "CYPHER 25 debugSession=attach LOAD CSV WITH HEADERS FROM $file AS line CALL (line) { CREATE (:New {id: line.id}) } IN TRANSACTIONS OF 10 ROWS"),
		Params{"__gql.principal": "ann", "cypher.debug": map[string]any{"sessionId": session}, "file": brokenAfter(t, 25)})
	if err == nil {
		t.Error("no error for the wrong line")
	}
	if got := run(t, c.g, "MATCH (n:New) RETURN count(n)").Rows[0][0]; got != int64(20) {
		t.Errorf("%v new nodes, want 20", got)
	}
}

// Another connection can still send the row when the query changes its nodes
// again. Only the race detector sees the mistake.
func TestPausedRowIsACopy(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, "MATCH (p:Person {name: 'Bob'}) UNWIND range(1, 50) AS x CALL (p, x) { SET p.age = x } RETURN p.age AS age", nil)
	c.want("", "ann", "query.step($p0, $p1, 60)", session, query)
	var at any
	for at == nil {
		status, err := ExecParams(c.g, mustParse(t, "CALL debug.query.status($session, $query) YIELD pausedAt"), Params{"__gql.principal": "ann", "session": session, "query": query})
		if err != nil {
			t.Fatal(err)
		}
		at = status.WireRows()[0][0]
	}
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	for range 1000 {
		_ = OptionValueText(at)
	}
	if end := <-ended; end.err != nil {
		t.Error(end.err)
	}
}
