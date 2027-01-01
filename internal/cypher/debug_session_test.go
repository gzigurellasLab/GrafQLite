package cypher

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// debugClient calls the procedures of the debugger for several users.
type debugClient struct {
	t *testing.T
	g *graph.Graph
}

func newDebugClient(t *testing.T) debugClient {
	t.Helper()
	t.Cleanup(closeDebugSessions)
	return debugClient{t, friends(t)}
}

// call runs "CALL debug.<call>" for a user and returns its rows.
func (c debugClient) call(user, call string, params ...any) (string, error) {
	c.t.Helper()
	all := Params{"__gql.principal": user}
	for index, value := range params {
		all[fmt.Sprint("p", index)] = value
	}
	result, err := ExecParams(c.g, mustParse(c.t, "CALL debug."+call), all)
	if err != nil {
		return "", err
	}
	rows := make([]string, 0, len(result.RawRows))
	for _, values := range result.WireRows() {
		rows = append(rows, OptionValueText(values))
	}
	return strings.Join(rows, " "), nil
}

func (c debugClient) want(want, user, call string, params ...any) {
	c.t.Helper()
	if got, err := c.call(user, call, params...); err != nil || got != want {
		c.t.Errorf("%s> %s: %s %v, want %s", user, call, got, err, want)
	}
}

func (c debugClient) fails(want, user, call string, params ...any) {
	c.t.Helper()
	if got, err := c.call(user, call, params...); err == nil || !strings.Contains(err.Error(), want) {
		c.t.Errorf("%s> %s: %s %v, want the error %s", user, call, got, err, want)
	}
}

func (c debugClient) start(user string, config map[string]any) string {
	c.t.Helper()
	result, err := ExecParams(c.g, mustParse(c.t, "CALL debug.startSession($config) YIELD sessionId RETURN sessionId"), Params{"__gql.principal": user, "config": config})
	if err != nil {
		c.t.Fatal(err)
	}
	return result.RawRows[0][0].(string)
}

func TestDebugSessionRoles(t *testing.T) {
	c := newDebugClient(t)
	id := c.start("ann", nil)
	c.want(`["`+id+`", "Owner", []]`, "ann", "listSessions()")
	c.want("", "bob", "listSessions()")
	c.want(`["ann", "Owner"]`, "ann", "session.listUsers($p0)", id)

	// Who has no role in a session does not learn that it exists.
	unknown := "no debug session"
	c.fails(unknown, "bob", "session.status($p0)", id)
	c.fails(unknown, "ann", "session.status('nope')")
	c.fails(unknown, "bob", "terminateSession($p0)", id)

	c.want("", "ann", "session.grantUser($p0, 'bob', 'Runner')", id)
	c.want(`["`+id+`", "Runner", <null>]`, "bob", "listSessions()")
	c.fails("role `Controller`", "bob", "session.status($p0)", id)
	c.fails("role `Controller`", "bob", "session.setConfig($p0, {breakOnStart: false})", id)
	c.fails("role `Owner`", "bob", "session.listUsers($p0)", id)

	c.want("", "ann", "session.grantUser($p0, 'bob', 'Controller')", id)
	c.want(`["ann", "Owner"] ["bob", "Controller"]`, "ann", "session.listUsers($p0)", id)
	c.want(`[[], {breakOnStart: true, idleTimeout: PT8H, streamReaderTimeout: PT10M}]`, "bob", "session.status($p0)", id)
	for _, call := range []string{"session.grantUser($p0, 'bob', 'Owner')", "session.revokeUser($p0, 'ann')", "session.listUsers($p0)", "terminateSession($p0)"} {
		c.fails("role `Owner`", "bob", call, id)
	}

	// There is always an owner.
	c.fails("last owner", "ann", "session.revokeUser($p0, 'ann')", id)
	c.fails("last owner", "ann", "session.grantUser($p0, 'ann', 'Runner')", id)
	c.fails("`Boss`", "ann", "session.grantUser($p0, 'bob', 'Boss')", id)
	c.fails("`eve`", "ann", "session.revokeUser($p0, 'eve')", id)
	c.want("", "ann", "session.grantUser($p0, 'bob', 'Owner')", id)
	c.want("", "ann", "session.revokeUser($p0, 'ann')", id)
	c.fails(unknown, "ann", "session.status($p0)", id)

	c.want("", "bob", "terminateSession($p0)", id)
	c.fails(unknown, "bob", "session.status($p0)", id)
	c.want("", "bob", "listSessions()")
}

func TestDebugSessionConfiguration(t *testing.T) {
	c := newDebugClient(t)
	id := c.start("ann", map[string]any{"breakOnStart": false, "streamReaderTimeout": DurationValue{}})
	c.want(`[[], {breakOnStart: false, idleTimeout: PT8H, streamReaderTimeout: PT0S}]`, "ann", "session.status($p0)", id)
	c.want("", "ann", "session.setConfig($p0, {idleTimeout: duration('PT1H'), streamReaderTimeout: null})", id)
	status := `[[], {breakOnStart: false, idleTimeout: PT1H, streamReaderTimeout: PT10M}]`
	c.want(status, "ann", "session.status($p0)", id)
	for config, want := range map[string]string{
		"{breakOnStart: true, nope: 1}":                            "`nope`",
		"{breakOnStart: 1}":                                        "`breakOnStart`",
		"{breakOnStart: true, idleTimeout: 5}":                     "`idleTimeout`",
		"{breakOnStart: true, idleTimeout: duration('-PT5S')}":     "`idleTimeout`",
		"{streamReaderTimeout: duration({seconds: -1, hours: 0})}": "`streamReaderTimeout`",
	} {
		c.fails(want, "ann", "session.setConfig($p0, "+config+")", id)
		c.fails(want, "ann", "startSession("+config+")")
	}
	c.want(status, "ann", "session.status($p0)", id) // nothing of a wrong map counts
}

func TestUnusedDebugSessionsEnd(t *testing.T) {
	c := newDebugClient(t)
	now := time.Now()
	debuggerClock = func() time.Time { return now }
	t.Cleanup(func() { debuggerClock = time.Now })
	short, long := c.start("ann", map[string]any{"idleTimeout": DurationValue{Seconds: 60}}), c.start("ann", map[string]any{"idleTimeout": DurationValue{}})
	now = now.Add(59 * time.Second)
	if _, err := c.call("ann", "session.status($p0)", short); err != nil {
		t.Fatal(err)
	}
	now = now.Add(59 * time.Second) // the last call was less than a minute ago
	c.fails("no debug session", "eve", "session.status($p0)", short)
	c.want(`["`+short+`", "Owner", []] ["`+long+`", "Owner", []]`, "ann", "listSessions()")
	now = now.Add(time.Second) // neither the list nor a stranger used the session
	c.fails("no debug session", "ann", "session.status($p0)", short)
	now = now.Add(1000 * time.Hour)
	c.want(`["`+long+`", "Owner", []]`, "ann", "listSessions()")
}

func TestDisablingTheDebuggerClosesItsSessions(t *testing.T) {
	c := newDebugClient(t)
	t.Cleanup(func() { _ = setSetting(debuggerSetting, "") })
	c.start("ann", nil)
	for _, value := range []string{"false", "true"} {
		if err := setSetting(debuggerSetting, value); err != nil {
			t.Fatal(err)
		}
	}
	c.want("", "ann", "listSessions()")
}
