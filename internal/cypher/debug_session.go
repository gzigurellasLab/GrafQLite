package cypher

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// debugSession is where users control the queries that they debug. It lasts
// until somebody ends it, or nobody uses it.
type debugSession struct {
	id      string
	started int64 // numbers the sessions
	users   map[string]sessionRole
	config  sessionConfig
	used    time.Time
	queries []*debuggedQuery        // the attached ones, in their order
	events  map[string]*debugStream // of the users who follow the session
}

// debugSessions has the sessions of this process. Its lock is also for what is
// in them.
var debugSessions struct {
	sync.Mutex
	open    map[string]*debugSession
	started int64
}

var debuggerClock = time.Now

// sessionRole is the role of a user in a debug session. Each can do what the
// ones before can.
type sessionRole int

const (
	runnerRole sessionRole = iota + 1
	controllerRole
	ownerRole
)

var sessionRoleNames = []string{runnerRole: "Runner", controllerRole: "Controller", ownerRole: "Owner"}

func (r sessionRole) String() string { return sessionRoleNames[r] }

type sessionConfig struct {
	breakOnStart        bool
	idleTimeout         DurationValue // 0 for no limit
	streamReaderTimeout DurationValue // 0 for no limit
}

var defaultSessionConfig = sessionConfig{
	breakOnStart: true, idleTimeout: DurationValue{Seconds: 8 * 60 * 60}, streamReaderTimeout: DurationValue{Seconds: 10 * 60},
}

// with returns the configuration with the values of a map, of which null stands
// for the default.
func (c sessionConfig) with(given map[string]any) (sessionConfig, error) {
	for _, key := range slices.Sorted(maps.Keys(given)) {
		value, valid := given[key], true
		switch key {
		case "breakOnStart":
			if value == nil {
				value = defaultSessionConfig.breakOnStart
			}
			c.breakOnStart, valid = value.(bool)
		case "idleTimeout":
			c.idleTimeout, valid = timeoutOf(value, defaultSessionConfig.idleTimeout)
		case "streamReaderTimeout":
			c.streamReaderTimeout, valid = timeoutOf(value, defaultSessionConfig.streamReaderTimeout)
		default:
			return c, argumentError("Unknown key `%s` in the configuration of the debug session. The keys are %s.", key, fmtKeys("breakOnStart", "idleTimeout", "streamReaderTimeout"))
		}
		if !valid {
			return c, argumentError("Wrong value for `%s` in the configuration of the debug session: %s", key, OptionValueText(value))
		}
	}
	return c, nil
}

func (c sessionConfig) values() map[string]any {
	return map[string]any{"breakOnStart": c.breakOnStart, "idleTimeout": c.idleTimeout, "streamReaderTimeout": c.streamReaderTimeout}
}

// readerTimeout returns how long a query waits for a client, or -1 for no limit.
func (c sessionConfig) readerTimeout() time.Duration {
	if limit := goDuration(c.streamReaderTimeout); limit != 0 {
		return limit
	}
	return -1
}

func timeoutOf(value any, standard DurationValue) (DurationValue, bool) {
	if value == nil {
		return standard, true
	}
	timeout, ok := value.(DurationValue)
	return timeout, ok && (timeout == DurationValue{} || goDuration(timeout) > 0)
}

// goDuration returns a duration with months of 30 days.
func goDuration(duration DurationValue) time.Duration {
	days := float64(duration.Months)*30 + float64(duration.Days)
	seconds := days*24*60*60 + float64(duration.Seconds) + float64(duration.Nanos)/1e9
	const most = 100 * 365 * 24 * 60 * 60
	return time.Duration(min(max(seconds, -most), most) * float64(time.Second))
}

func startDebugSession(user string, config sessionConfig) (string, error) {
	id := randomUUID()
	if id == "" {
		return "", argumentError("There is no random number for the id of a debug session.")
	}
	debugSessions.Lock()
	defer debugSessions.Unlock()
	if debugSessions.open == nil {
		debugSessions.open = map[string]*debugSession{}
	}
	debugSessions.started++
	debugSessions.open[id] = &debugSession{
		id: id, started: debugSessions.started, users: map[string]sessionRole{user: ownerRole}, config: config, used: debuggerClock(),
		events: map[string]*debugStream{},
	}
	return id, nil
}

// inDebugSession calls a function for a session in which a user has at least a
// role.
func inDebugSession(id, user string, least sessionRole, do func(*debugSession) error) error {
	debugSessions.Lock()
	defer debugSessions.Unlock()
	endUnusedSessions()
	session := debugSessions.open[id]
	if session == nil || session.users[user] == 0 {
		return argumentError("There is no debug session `%s` in which the user has a role.", id)
	}
	if session.users[user] < least {
		return argumentError("This needs the role `%s` in the debug session. The user has the role `%s`.", least, session.users[user])
	}
	session.used = debuggerClock()
	return do(session)
}

func endUnusedSessions() {
	for _, session := range debugSessions.open {
		if limit := goDuration(session.config.idleTimeout); limit > 0 && debuggerClock().Sub(session.used) >= limit {
			session.end()
		}
	}
}

func closeDebugSessions() {
	debugSessions.Lock()
	defer debugSessions.Unlock()
	for _, session := range debugSessions.open {
		session.end()
	}
}

// end closes the session, and its queries go on without it.
func (s *debugSession) end() {
	delete(debugSessions.open, s.id)
	for _, query := range s.queries {
		query.detach("sessionEnded")
	}
	for user := range s.events {
		s.closeEvents(user, "sessionEnded")
	}
}

func (s *debugSession) setRole(user string, role sessionRole) error {
	if s.users[user] == ownerRole && role != ownerRole {
		owners := 0
		for _, other := range s.users {
			if other == ownerRole {
				owners++
			}
		}
		if owners == 1 {
			return argumentError("The user `%s` is the last owner of the debug session, which needs one.", user)
		}
	}
	if role < controllerRole {
		s.closeEvents(user, "closed")
		for _, query := range s.queries {
			query.closeData(user)
		}
	}
	if role == 0 {
		delete(s.users, user)
	} else {
		s.users[user] = role
	}
	return nil
}

func (t *Tx) user() string {
	user, _ := t.params["__gql.principal"].(string)
	return user
}

func registerDebugProcedure(name, description string, args []ProcParam, outs []ProcOut, fn func(*Tx, []any) ([][]any, error)) {
	storeUnlocked(&Procedure{
		Name: "debug." + name, DisplayMode: "DBMS", Description: description + " See `debug.help()`.", Args: args, Outs: outs, Fn: fn,
	})
}

// registerInSession registers a procedure whose first argument is a session, in
// which the user needs at least a role.
func registerInSession(name, description, of string, least sessionRole, args []ProcParam, outs []ProcOut, fn func(*debugSession, []any) ([][]any, error)) {
	if of = strings.TrimSpace(of); of != "" {
		of = " " + of
	}
	args = append([]ProcParam{{Name: "sessionId", Type: "STRING", Description: "The id of the session" + of + "."}}, args...)
	registerDebugProcedure(name, description, args, outs, func(tx *Tx, args []any) (rows [][]any, err error) {
		id, _ := args[0].(string)
		err = inDebugSession(id, tx.user(), least, func(session *debugSession) error {
			rows, err = fn(session, args[1:])
			return err
		})
		return rows, err
	})
}

func registerDebugSessionsLocked() {
	const (
		config = "The session configuration, with optional keys. `breakOnStart` (`BOOLEAN`, default `true`): whether a newly attached query pauses before its first row. " +
			"`idleTimeout` (`DURATION`, default 8 hours): how long the session may go without a session procedure call, or a query attached, by one of its users. " +
			"`streamReaderTimeout` (`DURATION`, default 10 minutes): how long a debugged query waits for a stream reader that is behind before it drops events. `PT0S` means no limit."
		roles = "`Owner`, `Controller` or `Runner`."
	)
	registerDebugProcedure("startSession", "Start a new debug session.",
		[]ProcParam{{Name: "config", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: config}},
		[]ProcOut{{Name: "sessionId", Type: "STRING", Description: "The id of the debug session."}},
		func(tx *Tx, args []any) ([][]any, error) {
			var given map[string]any
			if len(args) != 0 {
				given, _ = args[0].(map[string]any)
			}
			config, err := defaultSessionConfig.with(given)
			if err != nil {
				return nil, err
			}
			id, err := startDebugSession(tx.user(), config)
			return [][]any{{id}}, err
		})
	registerDebugProcedure("listSessions", "List the debug sessions where the current user has a role.", nil, []ProcOut{
		{Name: "sessionId", Type: "STRING", Description: "The id of the debug session."},
		{Name: "role", Type: "STRING", Description: "The role of the current user in the session: " + roles},
		{Name: "queryIdList", Type: "LIST<STRING>", Description: "The ids of the attached queries, or `null` for a `Runner`."},
	}, func(tx *Tx, _ []any) ([][]any, error) { return listDebugSessions(tx.user()), nil })
	registerInSession("terminateSession", "Terminate a debug session.", "to terminate", ownerRole, nil, nil, func(session *debugSession, _ []any) ([][]any, error) {
		session.end()
		return nil, nil
	})
	registerInSession("session.status", "Check the status of a debug session.", "to check status of", controllerRole, nil, []ProcOut{
		{Name: "queryIdList", Type: "LIST<STRING>", Description: "The ids of the attached queries."},
		{Name: "config", Type: "MAP", Description: "The effective session configuration."},
	}, func(session *debugSession, _ []any) ([][]any, error) {
		return [][]any{{session.queryIDs(), session.config.values()}}, nil
	})
	registerInSession("session.setConfig", "Change the configuration of a debug session. Keys present are updated, absent keys are kept, and a `null` value resets a key to its default.",
		"to configure", controllerRole, []ProcParam{{Name: "config", Type: "MAP", Description: config}}, nil,
		func(session *debugSession, args []any) ([][]any, error) {
			given, _ := args[0].(map[string]any)
			config, err := session.config.with(given)
			if err == nil {
				session.config = config
			}
			return nil, err
		})
	registerInSession("session.grantUser", "Grant a role on a debug session to a user.", "to grant access on", ownerRole, []ProcParam{
		{Name: "user", Type: "STRING", Description: "The user to grant access to."},
		{Name: "role", Type: "STRING", Description: "The role to grant: " + roles},
	}, nil, func(session *debugSession, args []any) ([][]any, error) {
		user, _ := args[0].(string)
		name, _ := args[1].(string)
		role := slices.IndexFunc(sessionRoleNames, func(known string) bool { return known != "" && strings.EqualFold(known, name) })
		if role < 0 {
			return nil, argumentError("There is no role `%s` in a debug session. The roles are %s.", name, fmtKeys(sessionRoleNames[1:]...))
		}
		return nil, session.setRole(user, sessionRole(role))
	})
	registerInSession("session.revokeUser", "Revoke a user's access to a debug session.", "to revoke access from", ownerRole, []ProcParam{
		{Name: "user", Type: "STRING", Description: "The user to revoke access from."},
	}, nil, func(session *debugSession, args []any) ([][]any, error) {
		user, _ := args[0].(string)
		if session.users[user] == 0 {
			return nil, argumentError("The user `%s` has no role in the debug session.", user)
		}
		return nil, session.setRole(user, 0)
	})
	registerInSession("session.listUsers", "List the users of a debug session and their roles.", "to list the users of", ownerRole, nil, []ProcOut{
		{Name: "user", Type: "STRING", Description: "The name of the user."},
		{Name: "role", Type: "STRING", Description: "The role of the user in the session: " + roles},
	}, func(session *debugSession, _ []any) ([][]any, error) {
		var rows [][]any
		for _, user := range slices.Sorted(maps.Keys(session.users)) {
			rows = append(rows, []any{user, session.users[user].String()})
		}
		return rows, nil
	})
}

func listDebugSessions(user string) [][]any {
	debugSessions.Lock()
	defer debugSessions.Unlock()
	endUnusedSessions()
	sessions := slices.SortedFunc(maps.Values(debugSessions.open), func(a, b *debugSession) int { return int(a.started - b.started) })
	var rows [][]any
	for _, session := range sessions {
		role := session.users[user]
		if role == 0 {
			continue
		}
		var queries any
		if role >= controllerRole {
			queries = session.queryIDs()
		}
		rows = append(rows, []any{session.id, role.String(), queries})
	}
	return rows
}
