package cypher

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// watchRows opens the data stream of a query.
func (c debugClient) watchRows(user, session, query string, filter map[string]any) *LiveRows {
	c.t.Helper()
	result, err := ExecParams(c.g, mustParse(c.t, "CALL debug.query.stream($session, $query, $filter)"),
		Params{"__gql.principal": user, "session": session, "query": query, "filter": filter, LiveResultsParam: true})
	if err != nil {
		c.t.Fatal(err)
	}
	return result.Live
}

// rest returns the events until the end of a stream.
func (c debugClient) rest(rows *LiveRows) []map[string]any {
	c.t.Helper()
	var events []map[string]any
	for started := time.Now(); time.Since(started) < 10*time.Second; {
		next, more, err := rows.Next(time.Second)
		if err != nil {
			c.t.Fatal(err)
		}
		for _, values := range next {
			events = append(events, values[0].(map[string]any))
		}
		if !more {
			return events
		}
	}
	c.t.Fatalf("the stream does not end: %s", eventTexts(events))
	return nil
}

func TestDataStream(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
	rows := c.watchRows("ann", session, query, map[string]any{"operators": []any{map[string]any{"id": int64(3), "where": "age > $least", "from": int64(2)}}, "params": map[string]any{"least": int64(35)}, "variables": []any{"name", "age"}})
	c.fails("already", "ann", "query.stream($p0, $p1)", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(friendsResult, ended)
	events := c.rest(rows)
	if events[0]["type"] != "Plan" || events[0]["queryId"] != query {
		t.Errorf("first event %s", OptionValueText(events[0]))
	}
	want := `{cachedProperties: {}, filterVersion: 1, operatorId: 3, queryId: "` + query + `", rowNumber: 3, type: "RowData", variables: {age: 51, name: "Bob"}}
{errors: 0, queryId: "` + query + `", rows: 1, stopReason: "completed", type: "EndOfStream", undefined: 0}`
	if got := eventTexts(events[1:]); got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
}

func TestDataStreamFilterCanChange(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, "UNWIND range(1, 6) AS x WITH x WHERE x > 0 RETURN x", nil)
	c.fails("no data stream", "ann", "query.setStreamFilter($p0, $p1, {})", session, query)
	c.fails("no operator 99", "ann", "query.stream($p0, $p1, {operators: [99]})", session, query) // and it stays closed
	rows := c.watchRows("ann", session, query, map[string]any{"operators": []any{int64(0)}})
	c.want("[1]", "ann", "query.setBreakpoint($p0, $p1, 0)", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.at("Paused, BreakpointHit, 0, 0, 1", session, query)
	c.fails("no operator 99", "ann", "query.setStreamFilter($p0, $p1, {operators: [99]})", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.at("Paused, BreakpointHit, 0, 1, 1", session, query)
	c.want("", "ann", "query.setStreamFilter($p0, $p1, {operators: [{id: 0, from: 3, where: '1 / (x - 4) > -5'}], limit: 1})", session, query)
	c.want("[1]", "ann", "query.clearBreakpoints($p0, $p1)", session, query)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends("[[1] [2] [3] [4] [5] [6]]", ended) // the limit is only for the stream
	var got []string
	for _, event := range c.rest(rows)[1:] {
		got = append(got, strings.Trim(fmt.Sprint(event["type"], event["rowNumber"], event["filterVersion"], event["stopReason"], event["rows"], event["errors"]), "<nil>"))
	}
	want := "[RowData0 1 RowData1 1 RowData4 2 EndOfStream limit3 1]"
	if got := strings.Join(strings.Fields(strings.ReplaceAll(fmt.Sprint(got), "<nil>", "")), " "); got != want {
		t.Errorf("events %s, want %s", got, want)
	}
}

func TestDataStreamEndsWithItsQuery(t *testing.T) {
	c := newDebugClient(t)
	for want, end := range map[string]func(session, query string, rows *LiveRows){
		"detached":     func(session, query string, _ *LiveRows) { c.want("", "ann", "query.detach($p0, $p1)", session, query) },
		"sessionEnded": func(session, _ string, _ *LiveRows) { c.want("", "ann", "terminateSession($p0)", session) },
		"failed": func(session, query string, _ *LiveRows) {
			c.want("", "ann", "query.continue($p0, $p1)", session, query)
		},
		"closed": func(session, query string, rows *LiveRows) {
			rows.Close()
			// Another client can follow the query now.
			c.watchRows("ann", session, query, nil).Close()
			c.want("", "ann", "query.continue($p0, $p1)", session, query)
		},
	} {
		session := c.start("ann", nil)
		query, ended := c.attach("ann", session, "UNWIND [1, 0] AS x RETURN 1 / x AS y", nil)
		rows := c.watchRows("ann", session, query, nil)
		end(session, query, rows)
		if end := <-ended; end.err == nil {
			t.Errorf("%s: no error", want)
		}
		events := c.rest(rows)
		if want == "closed" {
			if len(events) != 0 {
				t.Errorf("events after the end: %s", eventTexts(events))
			}
			continue
		}
		last := events[len(events)-1]
		if last["stopReason"] != want || want == "failed" && last["error"] != "/ by zero" {
			t.Errorf("end %s, want %s", OptionValueText(last), want)
		}
	}
}

// Who loses the role loses the rows too.
func TestDataStreamNeedsTheRole(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	c.want("", "ann", "session.grantUser($p0, 'bob', 'Controller')", session)
	query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
	rows := c.watchRows("bob", session, query, nil)
	c.want("", "ann", "session.revokeUser($p0, 'bob')", session)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(friendsResult, ended)
	if events := c.rest(rows); len(events) != 2 || events[1]["stopReason"] != "closed" {
		t.Errorf("events:\n%s", eventTexts(events))
	}
}

func TestSlowReaderOfRows(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", map[string]any{"streamReaderTimeout": DurationValue{Nanos: 30e6}})
	query, ended := c.attach("ann", session, fmt.Sprintf("UNWIND range(1, %d) AS x RETURN count(x) AS n", 3*mostWaitingEvents), nil)
	rows := c.watchRows("ann", session, query, map[string]any{"operators": []any{int64(2)}})
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends(fmt.Sprintf("[[%d]]", 3*mostWaitingEvents), ended)
	sent, lost := 0, int64(0)
	events := c.rest(rows)
	for _, event := range events {
		switch event["type"] {
		case "RowData":
			sent++
		case "EventsLost":
			lost += event["events"].(int64)
		}
	}
	if sent == 0 || lost == 0 || sent+int(lost) != 3*mostWaitingEvents {
		t.Errorf("%d rows are sent and %d are lost, want %d", sent, lost, 3*mostWaitingEvents)
	}
}

// A client can still read the rows when the query changes their nodes again.
func TestDataStreamOfWrites(t *testing.T) {
	c := newDebugClient(t)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, "MATCH (p:Person {name: 'Bob'}) WITH p UNWIND range(1, 50) AS x CALL (p, x) { SET p.age = x } RETURN p.age AS age", nil)
	rows := c.watchRows("ann", session, query, nil)
	events := c.follow("ann", session)
	c.want(`[1]`, "ann", "query.setRowBreakpoint($p0, $p1, 1, 2)", session, query)
	continued := make(chan struct{})
	go func() {
		defer close(continued)
		for range 200 {
			if _, err := c.call("ann", "query.continue($p0, $p1)", session, query); err != nil {
				return // the query has ended
			}
			time.Sleep(time.Millisecond / 2)
		}
	}()
	texts := len(eventTexts(c.rest(rows)))
	if end := <-ended; end.err != nil || texts == 0 {
		t.Errorf("error %v", end.err)
	}
	<-continued
	c.want("", "ann", "terminateSession($p0)", session)
	typesOf(t, events)
}
