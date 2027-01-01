package cypher

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

func withDebuggerMemory(t *testing.T, limit int64) {
	t.Helper()
	before := debuggerMemoryLimit
	debuggerMemoryLimit = func() int64 { return limit }
	t.Cleanup(func() {
		debuggerMemoryLimit = before
		if used := debuggerMemory.Load(); used != 0 {
			t.Errorf("%d bytes are still in use", used)
		}
	})
}

// As in Neo4j, a row without room ends the stream and not the query.
func TestStreamWithoutRoomEnds(t *testing.T) {
	c := newDebugClient(t)
	withDebuggerMemory(t, 40_000)
	session := c.start("ann", nil)
	query, ended := c.attach("ann", session, "UNWIND range(1, 100) AS x WITH x, toString(x) + $text AS text RETURN count(text) AS n", Params{"text": strings.Repeat("x", 1000)})
	rows := c.watchRows("ann", session, query, nil)
	c.want("", "ann", "query.continue($p0, $p1)", session, query)
	c.ends("[[100]]", ended)
	var err error
	sent := 0
	for more := true; more && err == nil; {
		var next [][]any
		next, more, err = rows.Next(time.Second)
		sent += len(next)
	}
	if !errors.As(err, new(*memlimit.Error)) || !strings.Contains(err.Error(), "Cypher Debugger") || sent == 0 {
		t.Errorf("%d events and the error %v", sent, err)
	}
}

func TestTraceWithoutRoomFails(t *testing.T) {
	g := friends(t)
	withDebuggerMemory(t, 40_000)
	trace := "CALL debug.trace('UNWIND range(1, 100) AS x RETURN x, $text AS text', {text: $text}, {limit: %d}) YIELD event RETURN count(event) AS n"
	params := Params{"text": strings.Repeat("x", 1000)}
	if _, err := ExecParams(g, mustParse(t, fmt.Sprintf(trace, 1000)), params); !errors.As(err, new(*memlimit.Error)) {
		t.Errorf("error %v", err)
	}
	if got := runP(t, g, fmt.Sprintf(trace, 10), params).Rows[0][0]; got != int64(12) {
		t.Errorf("%v events, want 12", got)
	}
}

func TestDebuggerMemoryIsFreeAfterTheStream(t *testing.T) {
	c := newDebugClient(t)
	withDebuggerMemory(t, 1<<20)
	pool := func() string {
		return fmt.Sprint(run(t, c.g, "CALL dbms.listPools() YIELD pool, databaseName, heapMemoryUsedBytes, freeMemoryBytes, totalPoolMemoryBytes WHERE pool = 'Cypher Debugger' RETURN databaseName, heapMemoryUsedBytes, freeMemoryBytes, totalPoolMemoryBytes").Rows)
	}
	empty := "[[<nil> 0 1048576 1048576]]"
	if got := pool(); got != empty {
		t.Errorf("pool %s", got)
	}
	session := c.start("ann", nil)
	for _, read := range []bool{true, false} {
		query, ended := c.attach("ann", session, friendsQuery, Params{"minAge": int64(30)})
		rows := c.watchRows("ann", session, query, nil)
		c.want("", "ann", "query.continue($p0, $p1)", session, query)
		c.ends(friendsResult, ended)
		if got := pool(); got == empty {
			t.Error("the rows that wait take no memory")
		}
		if read {
			c.rest(rows)
		}
		rows.Close()
		if got := pool(); got != empty {
			t.Errorf("pool %s", got)
		}
	}
	if err := setSetting(debuggerSetting, "false"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setSetting(debuggerSetting, "") })
	if got := pool(); got != "[]" {
		t.Errorf("a server without the debugger has the pool %s", got)
	}
}
