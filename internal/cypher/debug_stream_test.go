package cypher

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// follow opens the event stream of a session and returns what it has sent once
// it ends.
func (c debugClient) follow(user, session string) chan endOfQuery {
	c.t.Helper()
	ended := make(chan endOfQuery, 1)
	query := mustParse(c.t, "CALL debug.event.stream($session) YIELD event RETURN event.type AS type, event.queryId AS query, event")
	go func() {
		result, err := ExecParams(c.g, query, Params{"__gql.principal": user, "session": session})
		ended <- endOfQuery{result, err}
	}()
	for range 1000 {
		debugSessions.Lock()
		open := debugSessions.open[session]
		opened := open != nil && open.events[user] != nil
		debugSessions.Unlock()
		if opened {
			return ended
		}
		select {
		case end := <-ended:
			ended <- end
			return ended
		case <-time.After(time.Millisecond):
		}
	}
	c.t.Fatal("the stream does not open")
	return nil
}

// typesOf returns the types of events, and checks that they are of one query.
func typesOf(t *testing.T, ended chan endOfQuery) string {
	t.Helper()
	select {
	case end := <-ended:
		if end.err != nil {
			t.Fatal(end.err)
		}
		var types []string
		for _, values := range end.result.WireRows() {
			types = append(types, fmt.Sprint(values[0]))
		}
		return strings.Join(types, " ")
	case <-time.After(10 * time.Second):
		t.Fatal("the stream does not end")
		return ""
	}
}

func TestEventStream(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	events := c.follow("ann", session)
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
	c.at("PausedAtStart", session, query)
	c.want(`[1]`, "ann", "query.setRowBreakpoint($p0, $p1, 4, 2)", session, query)
	c.want(`[2]`, "ann", "query.setConditionalBreakpoint($p0, $p1, 3, '1 / 0 = 1')", session, query)
	c.want("", "ann", "query.step($p0, $p1, 1)", session, query)
	c.at("Paused, StepCompleted, 4, 0", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.at("Paused, BreakpointHit, 4, 2, 1", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(friendsResult, ended)
	detached, ended := c.attach("ann", session, "RETURN 1 AS x", nil)
	c.want("", "ann", "query.detach($p0, $p1)", session, detached)
	c.ends("[[1]]", ended)
	c.want("", "ann", "terminateSession($p0)", session)

	end := <-events
	events <- end
	if got, want := typesOf(t, events), "QueryAttached StepCompleted BreakpointHit BreakpointDisabled QueryEnded QueryAttached QueryDetached EndOfStream"; got != want {
		t.Errorf("events %s, want %s", got, want)
	}
	rows := end.result.WireRows()
	for index, want := range []string{
		`{operators: [`,
		`operatorId: 4, queryId: "` + query + `", rowNumber: 0, type: "StepCompleted", variables: {`,
		`breakpointId: 1`,
		`{breakpointId: 2, error: "/ by zero", operatorId: 3, queryId: "` + query + `", rowNumber: 0, type: "BreakpointDisabled"}`,
		`{queryId: "` + query + `", status: "completed", type: "QueryEnded"}`,
		`queryId: "` + detached + `", status: "PausedAtStart", type: "QueryAttached", user: "ann"}`,
		`{queryId: "` + detached + `", type: "QueryDetached"}`,
		`{stopReason: "sessionEnded", type: "EndOfStream"}`,
	} {
		if got := OptionValueText(rows[index][2]); !strings.Contains(got, want) {
			t.Errorf("event %d: %s, want %s", index, got, want)
		}
	}
}

func TestOneEventStreamPerUser(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	first := c.follow("ann", session)
	c.fails("already", "ann", "event.stream($p0)", session)
	c.want("", "ann", "session.grantUser($p0, 'bob', 'Controller')", session)
	second := c.follow("bob", session)
	c.want("", "ann", "event.closeStream($p0)", session)
	c.fails("no event stream", "ann", "event.closeStream($p0)", session)
	if got := typesOf(t, first); got != "EndOfStream" {
		t.Errorf("events %s", got)
	}
	again := c.follow("ann", session)
	c.want("", "ann", "session.grantUser($p0, 'bob', 'Runner')", session) // who may no longer read
	if got := typesOf(t, second); got != "EndOfStream" {
		t.Errorf("events %s", got)
	}
	c.fails("role `Controller`", "bob", "event.stream($p0)", session)
	c.want("", "ann", "terminateSession($p0)", session)
	typesOf(t, again)
}

func TestFailedQueryInEventStream(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", map[string]any{"breakOnStart": false})
	events := c.follow("ann", session)
	_, ended := c.attach("ann", session, "UNWIND [1, 0] AS x RETURN 1 / x AS y", nil)
	if end := <-ended; end.err == nil {
		t.Error("no error")
	}
	c.want("", "ann", "event.closeStream($p0)", session)
	end := <-events
	if got := OptionValueText(end.result.WireRows()[1][2]); !strings.Contains(got, `{error: "/ by zero", `) || !strings.Contains(got, `status: "failed", type: "QueryEnded"}`) {
		t.Errorf("event %s", got)
	}
}

// A query waits for who reads its events, but not for ever.
func TestSlowReaderOfEvents(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", map[string]any{"breakOnStart": false, "streamReaderTimeout": DurationValue{Nanos: 30e6}})
	result, err := ExecParams(c.g, mustParse(t, "CALL debug.event.stream($session) YIELD event WHERE event.type <> 'QueryAttached' RETURN event.type AS type, event.events AS lost"),
		Params{"__gql.principal": "ann", "session": session, LiveResultsParam: true})
	if err != nil || result.Live == nil || len(result.WireRows()) != 0 || fmt.Sprint(result.Columns) != "[type lost]" {
		t.Fatalf("%v %v", result, err)
	}
	const extra = 50
	for range mostWaitingEvents/2 + extra { // two events each
		_, ended := c.attach("ann", session, "RETURN 1 AS x", nil)
		c.ends("[[1]]", ended)
	}
	var types []string
	lost := int64(0)
	read := func() bool {
		rows, more, err := result.Live.Next(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for _, values := range rows {
			types = append(types, values[0].(string))
			if values[1] != nil {
				lost += values[1].(int64)
			}
		}
		return more
	}
	read()
	_, ended := c.attach("ann", session, "RETURN 1 AS x", nil)
	c.ends("[[1]]", ended)
	read()
	if lost != 2*extra {
		t.Errorf("%d events are lost, want %d", lost, 2*extra)
	}
	if last := types[len(types)-1]; last != "QueryEnded" {
		t.Errorf("the last event is %s", last)
	}
	c.want("", "ann", "terminateSession($p0)", session)
	if read() || types[len(types)-1] != "EndOfStream" {
		t.Errorf("the last event is %s", types[len(types)-1])
	}
}

func TestLiveResults(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	for query, live := range map[string]bool{
		"CALL debug.event.stream($session)":                                                           true,
		"CALL debug.event.stream($session) YIELD event":                                               true,
		"CALL debug.event.stream($session) YIELD event AS e WITH e WHERE e.queryId = '1' RETURN e":    true,
		"CALL debug.event.stream($session) YIELD event WITH event UNWIND [1, 2] AS x RETURN x, event": true,
		"CALL db.labels()": false,
	} {
		result, err := ExecParams(c.g, mustParse(t, query), Params{"__gql.principal": "ann", "session": session, LiveResultsParam: true})
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if (result.Live != nil) != live {
			t.Errorf("%s: live %t", query, !live)
		}
		if result.Live != nil {
			result.Live.Close() // lets the next one open
		}
	}
	for _, query := range []string{
		"CALL debug.event.stream($session) YIELD event RETURN count(event) AS n",
		"CALL debug.event.stream($session) YIELD event RETURN event ORDER BY event.type",
		"CALL debug.event.stream($session) YIELD event RETURN event.type AS type UNION RETURN 'x' AS type",
	} {
		stop := &stopToken{}
		time.AfterFunc(20*time.Millisecond, func() { stop.Store(true) })
		// These need all events, and the end of the query closes the stream.
		if result, err := ExecParams(c.g, mustParse(t, query), Params{"__gql.principal": "ann", "session": session, LiveResultsParam: true, "__gql.cancel": stop}); err == nil {
			t.Errorf("%s: %v", query, result)
		}
	}
}
