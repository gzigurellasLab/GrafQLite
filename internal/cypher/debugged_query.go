package cypher

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// debuggedQuery is a query that is attached to a debug session. It runs on the
// connection of its user and waits where the other users of the session want.
type debuggedQuery struct {
	id      string
	session *debugSession // once it is attached
	cancel  Cancellation  // or nil

	mu        sync.Mutex
	changed   chan struct{} // gets a value after a change for a query that waits
	operators []watchedOperator
	status    string
	pausedAt  map[string]any // the event, or nil
	detached  bool
	breakNext bool  // at the next row
	steps     int64 // the rows until the next pause, or 0
	// breakpoints are in the order in which they were set.
	breakpoints    []*breakpoint
	lastBreakpoint int64
	untold         []map[string]any // events that the query has to send
	data           *dataStream      // or nil
}

const (
	queryRuns          = "Running"
	queryPausedAtStart = "PausedAtStart"
	queryPaused        = "Paused"
)

type breakpoint struct {
	id, operator         int64
	kind, state          string
	row                  int64 // of a row breakpoint
	text                 string
	predicate            *rowPredicate // of a conditional breakpoint
	params               map[string]any
	hits, errors, unread int64
	lastError            any
}

const (
	everyRow    = "unconditional"
	oneRow      = "row"
	conditional = "conditional"
)

const (
	debugSessionOption = "debugsession"
	debugParam         = "cypher.debug"
)

// execDebugged runs a query that asks for a debug session.
func execDebugged(q *Query, params Params, execute func(Params) (*Result, error)) (*Result, error) {
	watch, leave, err := attachToDebugSession(q, params)
	if err != nil {
		return nil, err
	}
	result, err := execute(withParam(params, queryWatchParam, watch))
	leave(err)
	return result, err
}

// attachToDebugSession returns the watch of a query, and what to call when the
// query ends.
func attachToDebugSession(q *Query, params Params) (*queryWatch, func(error), error) {
	switch {
	case !debuggerEnabled():
		return nil, nil, argumentError("The Cypher Debugger is disabled. The setting `%s` enables it.", debuggerSetting)
	case q.selectsGraph:
		return nil, nil, argumentError("A query with USE cannot attach to a debug session. Run it in the database of the query.")
	case q.Profile:
		return nil, nil, argumentError("A query with PROFILE cannot attach to a debug session.")
	case strings.EqualFold(q.Options["runtime"], "parallel"):
		return nil, nil, argumentError("A query with the parallel runtime cannot attach to a debug session.")
	}
	given, _ := params[debugParam].(map[string]any)
	id, ok := given["sessionId"].(string)
	if !ok {
		return nil, nil, argumentError("The query option debugSession needs the id of the debug session in the key `sessionId` of the parameter `%s`, a map.", debugParam)
	}
	user, _ := params["__gql.principal"].(string)
	query := &debuggedQuery{id: nextDebuggedQuery(), changed: make(chan struct{}, 1), status: queryRuns}
	query.cancel, _ = params["__gql.cancel"].(Cancellation)
	watch := &queryWatch{
		planned: func(operators []watchedOperator) error {
			query.operators = operators
			err := inDebugSession(id, user, runnerRole, func(session *debugSession) error {
				session.queries, query.session = append(session.queries, query), session
				if session.config.breakOnStart {
					query.status = queryPausedAtStart
				}
				attached := planEvent(operators)
				attached["type"], attached["queryId"], attached["user"], attached["status"] = "QueryAttached", query.id, user, query.status
				session.tell(attached)
				return nil
			})
			if err != nil {
				return err
			}
			return query.wait()
		},
		row: func(ctx *EvalCtx, operator *watchedOperator, number int64, values row) error {
			if err := query.pass(ctx, operator, number, values); err != nil {
				return err
			}
			return query.wait()
		},
	}
	// Who may not attach learns it before the query is planned.
	err := inDebugSession(id, user, runnerRole, func(*debugSession) error { return nil })
	return watch, query.leave, err
}

func nextDebuggedQuery() string { return strconv.FormatInt(debuggedQueries.Add(1), 10) }

func debuggerEnabled() bool { return settingNamed(debuggerSetting).current() == "true" }

// leave takes a query that has ended from its session.
func (q *debuggedQuery) leave(failure error) {
	if q.session == nil {
		return
	}
	debugSessions.Lock()
	index := slices.Index(q.session.queries, q)
	if index >= 0 {
		q.session.queries = slices.Delete(q.session.queries, index, index+1)
	}
	debugSessions.Unlock()
	if index < 0 {
		return // detached
	}
	ended := map[string]any{"type": "QueryEnded", "queryId": q.id, "status": "completed"}
	if failure != nil {
		ended["status"], ended["error"] = "failed", strings.TrimPrefix(failure.Error(), "cypher: ")
	}
	q.mu.Lock()
	q.endData(ended["status"].(string), ended["error"])
	q.mu.Unlock()
	_ = q.tell(ended)
}

// pass tells the query to wait if there is a reason for it at a row.
func (q *debuggedQuery) pass(ctx *EvalCtx, operator *watchedOperator, number int64, values row) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.detached {
		return nil
	}
	if err := q.sendRow(ctx, operator, number, values); err != nil || q.detached {
		return err
	}
	event := map[string]any{}
	hit := q.breakpointAt(ctx, operator.id, number, values)
	step := q.steps == 1
	q.steps = max(q.steps-1, 0)
	switch {
	case hit != nil:
		event["type"], event["breakpointId"] = "BreakpointHit", hit.id
	case step:
		event["type"] = "StepCompleted"
	case q.breakNext:
		event["type"] = "Break"
	default:
		return nil
	}
	variables, err := variablesAt(ctx, operator, values, nil, "properties")
	if err != nil {
		return err
	}
	event["queryId"], event["operatorId"], event["rowNumber"] = q.id, operator.id, number
	event["variables"], event["cachedProperties"] = variables, map[string]any{}
	q.status, q.pausedAt, q.steps, q.breakNext = queryPaused, event, 0, false
	q.untold = append(q.untold, event)
	return nil
}

func (q *debuggedQuery) breakpointAt(ctx *EvalCtx, operator, number int64, values row) *breakpoint {
	for _, point := range q.breakpoints {
		if point.operator != operator || point.state != "enabled" {
			continue
		}
		hits := point.kind == everyRow || point.kind == oneRow && point.row == number
		if point.kind == conditional {
			var err error
			if hits, err = point.predicate.matches(ctx, number, values); err != nil {
				point.state, point.errors = "disabledByError", point.errors+1
				point.lastError = strings.TrimPrefix(err.Error(), "cypher: ")
				q.untold = append(q.untold, map[string]any{
					"type": "BreakpointDisabled", "queryId": q.id, "operatorId": operator, "rowNumber": number, "breakpointId": point.id, "error": point.lastError,
				})
			}
		}
		if hits {
			point.hits++
			return point
		}
	}
	return nil
}

// wait returns once the query may go on.
func (q *debuggedQuery) wait() error {
	for {
		q.mu.Lock()
		paused, events := q.status != queryRuns && !q.detached, q.untold
		q.untold = nil
		q.mu.Unlock()
		if len(events) != 0 {
			if err := q.tell(events...); err != nil {
				return err
			}
			continue // the query may go on by now
		}
		if !paused {
			return nil
		}
		if q.cancel != nil && q.cancel.IsCancelled() {
			return ErrQueryTerminated
		}
		select {
		case <-q.changed:
		case <-time.After(20 * time.Millisecond):
			debugSessions.Lock()
			endUnusedSessions()
			debugSessions.Unlock()
		}
	}
}

func (q *debuggedQuery) goOn(steps int64) {
	q.status, q.pausedAt, q.steps, q.breakNext = queryRuns, nil, steps, false
	select {
	case q.changed <- struct{}{}:
	default:
	}
}

func (q *debuggedQuery) detach(reason string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.endData(reason, nil)
	q.detached = true
	q.goOn(0)
}

func (q *debuggedQuery) breakExecution() {
	if q.status == queryRuns {
		q.breakNext = true
	}
}

// setBreakpoint returns the id of a new breakpoint, or of the same one that is
// already there.
func (q *debuggedQuery) setBreakpoint(point breakpoint) (int64, error) {
	if !slices.ContainsFunc(q.operators, func(operator watchedOperator) bool { return operator.id == point.operator && operator.variables != nil }) {
		return 0, unknownOperator(point.operator, q.operators)
	}
	for _, other := range q.breakpoints {
		if point.kind != conditional && other.kind == point.kind && other.operator == point.operator && other.row == point.row {
			return other.id, nil
		}
	}
	q.lastBreakpoint++
	point.id, point.state = q.lastBreakpoint, "enabled"
	q.breakpoints = append(q.breakpoints, &point)
	return point.id, nil
}

func (q *debuggedQuery) variablesOf(operator int64) []string {
	for _, known := range q.operators {
		if known.id == operator {
			return known.variables
		}
	}
	return nil
}

func (q *debuggedQuery) breakpointNamed(id int64) (int, error) {
	index := slices.IndexFunc(q.breakpoints, func(point *breakpoint) bool { return point.id == id })
	if index < 0 {
		return 0, argumentError("The query has no breakpoint %d.", id)
	}
	return index, nil
}

func (p *breakpoint) values() []any {
	var onRow, text, params any
	switch p.kind {
	case oneRow:
		onRow = p.row
	case conditional:
		text, params = p.text, p.params
	}
	return []any{p.id, p.operator, p.kind, onRow, text, params, p.state, p.hits, p.errors, p.unread, p.lastError}
}

func (s *debugSession) queryNamed(id any) (*debuggedQuery, error) {
	for _, query := range s.queries {
		if query.id == id {
			return query, nil
		}
	}
	return nil, argumentError("There is no query `%v` in the debug session.", id)
}

func (s *debugSession) queryIDs() []any {
	ids := make([]any, len(s.queries))
	for index, query := range s.queries {
		ids[index] = query.id
	}
	return ids
}

// registerDebuggedQueriesLocked registers what controls the queries of a
// session.
func registerDebuggedQueriesLocked() {
	steps := ProcParam{Name: "numSteps", Type: "INTEGER", Description: "The number of steps to execute."}
	wantSteps := func(value any) (int64, error) {
		count, _ := value.(int64)
		if count < 1 {
			return 0, argumentError("The number of steps must be at least 1: %s", OptionValueText(value))
		}
		return count, nil
	}
	all := func(name, description, of string, args []ProcParam, do func(*debuggedQuery, []any) error) {
		registerInSession("session."+name, description, of, controllerRole, args, nil, func(session *debugSession, args []any) ([][]any, error) {
			for _, query := range session.queries {
				query.mu.Lock()
				err := do(query, args)
				query.mu.Unlock()
				if err != nil {
					return nil, err
				}
			}
			return nil, nil
		})
	}
	all("break", "Break execution of all attached queries.", "to break the queries in", nil, func(query *debuggedQuery, _ []any) error {
		query.breakExecution()
		return nil
	})
	all("continue", "Continue execution of all attached queries.", "to continue the queries in", nil, func(query *debuggedQuery, _ []any) error {
		query.goOn(0)
		return nil
	})
	all("step", "Step execution of all attached queries.", "to step the queries in", []ProcParam{steps}, func(query *debuggedQuery, args []any) error {
		count, err := wantSteps(args[0])
		if err == nil && query.status != queryRuns {
			query.goOn(count)
		}
		return err
	})

	one := func(name, description, of, query string, args []ProcParam, outs []ProcOut, do func(*debuggedQuery, []any) ([][]any, error)) {
		args = append([]ProcParam{{Name: "queryId", Type: "STRING", Description: "The id of the query" + query + "."}}, args...)
		registerInSession("query."+name, description, of, controllerRole, args, outs, func(session *debugSession, args []any) ([][]any, error) {
			query, err := session.queryNamed(args[0])
			if err != nil {
				return nil, err
			}
			query.mu.Lock()
			defer query.mu.Unlock()
			return do(query, args[1:])
		})
	}
	one("break", "Break execution of a query.", " to break the query in", " to break execution of", nil, nil, func(query *debuggedQuery, _ []any) ([][]any, error) {
		query.breakExecution()
		return nil, nil
	})
	one("continue", "Continue execution of a query.", " to continue the query in", " to continue execution of", nil, nil, func(query *debuggedQuery, _ []any) ([][]any, error) {
		query.goOn(0)
		return nil, nil
	})
	one("step", "Step execution of a query.", " to step the query in", " to step", []ProcParam{steps}, nil, func(query *debuggedQuery, args []any) ([][]any, error) {
		count, err := wantSteps(args[0])
		if err != nil {
			return nil, err
		}
		if query.status == queryRuns {
			return nil, argumentError("The query `%s` is not paused.", query.id)
		}
		query.goOn(count)
		return nil, nil
	})
	registerInSession("query.detach", "Detach a query from its debug session, so it runs to completion without the debugger.", "to detach the query from", controllerRole,
		[]ProcParam{{Name: "queryId", Type: "STRING", Description: "The id of the query to detach."}}, nil,
		func(session *debugSession, args []any) ([][]any, error) {
			query, err := session.queryNamed(args[0])
			if err != nil {
				return nil, err
			}
			query.detach("detached")
			session.queries = slices.DeleteFunc(session.queries, func(other *debuggedQuery) bool { return other == query })
			session.tell(map[string]any{"type": "QueryDetached", "queryId": query.id})
			return nil, nil
		})
	one("status", "Whether a query runs or is paused, and where it is paused.", " of the query", "", nil, []ProcOut{
		{Name: "queryId", Type: "STRING", Description: "The id of the query."},
		{Name: "status", Type: "STRING", Description: "The status of the query: `Running`, `PausedAtStart` or `Paused`."},
		{Name: "pausedAt", Type: "MAP", Description: "The breakpoint or step event of the row the query is paused at, or `null`."},
	}, func(query *debuggedQuery, _ []any) ([][]any, error) {
		var at any
		if query.pausedAt != nil {
			at = maps.Clone(query.pausedAt)
		}
		return [][]any{{query.id, query.status, at}}, nil
	})
	registerBreakpoints(one)
	registerDataStreams(one)
}

type queryProcedure func(name, description, of, query string, args []ProcParam, outs []ProcOut, do func(*debuggedQuery, []any) ([][]any, error))

func registerBreakpoints(one queryProcedure) {
	operator := func(description string) ProcParam {
		return ProcParam{Name: "operatorId", Type: "INTEGER", Description: description}
	}
	point := func(description string) ProcParam {
		return ProcParam{Name: "breakpointId", Type: "INTEGER", Description: description}
	}
	id := []ProcOut{{Name: "breakpointId", Type: "INTEGER", Description: "The id of the breakpoint."}}
	set := func(query *debuggedQuery, point breakpoint) ([][]any, error) {
		id, err := query.setBreakpoint(point)
		return [][]any{{id}}, err
	}
	one("setBreakpoint", "Set an `unconditional` breakpoint on an operator in a query. Returns its id. If the operator already has one, returns the id of that one.", "", "",
		[]ProcParam{operator("The id of the operator to set an `unconditional` breakpoint on.")}, id,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			on, _ := args[0].(int64)
			return set(query, breakpoint{operator: on, kind: everyRow})
		})
	one("setRowBreakpoint", "Set a row breakpoint on an operator in a query. Returns its id. If the operator already has one on that row, returns the id of that one.", "", "",
		[]ProcParam{operator("The id of the operator."), {Name: "row", Type: "INTEGER", Description: "The row number, counting from zero, to set the breakpoint on."}}, id,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			on, _ := args[0].(int64)
			number, ok := args[1].(int64)
			if !ok || number < 0 {
				return nil, argumentError("The number of a row must be at least 0: %s", OptionValueText(args[1]))
			}
			return set(query, breakpoint{operator: on, kind: oneRow, row: number})
		})
	one("setConditionalBreakpoint", "Set a conditional breakpoint on an operator in a query, which breaks on the rows where the predicate is `true`. Returns its id. "+
		"The predicate can read only the operator's variables, the properties cached at the operator, the parameters in `params`, and `debug.rowNumber()`.", "", "",
		[]ProcParam{
			operator("The id of the operator."),
			{Name: "predicate", Type: "STRING", Description: "A Cypher boolean expression over the operator's row."},
			{Name: "params", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "Parameters for the predicate."},
		}, id,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			on, _ := args[0].(int64)
			text, _ := args[1].(string)
			params := map[string]any{}
			if len(args) > 2 && args[2] != nil {
				params, _ = args[2].(map[string]any)
			}
			variables := query.variablesOf(on)
			if variables == nil {
				return nil, unknownOperator(on, query.operators)
			}
			predicate, err := readRowPredicate(text, variables, params)
			if err != nil {
				return nil, err
			}
			return set(query, breakpoint{operator: on, kind: conditional, text: text, predicate: predicate, params: params})
		})
	one("setBreakpointEnabled", "Enable or disable a breakpoint of any kind, keeping its id, statistics and evaluation order.", "", "",
		[]ProcParam{point("The id of the breakpoint."), {Name: "enabled", Type: "BOOLEAN", Description: "True to enable the breakpoint, `false` to disable it."}}, nil,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			id, _ := args[0].(int64)
			index, err := query.breakpointNamed(id)
			if err != nil {
				return nil, err
			}
			enabled, ok := args[1].(bool)
			if !ok {
				return nil, argumentError("Whether the breakpoint is enabled must be a boolean: %s", OptionValueText(args[1]))
			}
			query.breakpoints[index].state = map[bool]string{true: "enabled", false: "disabled"}[enabled]
			return nil, nil
		})
	one("removeBreakpoint", "Remove a breakpoint of any kind from a query.", "", "", []ProcParam{point("The id of the breakpoint to remove.")}, nil,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			id, _ := args[0].(int64)
			index, err := query.breakpointNamed(id)
			if err == nil {
				query.breakpoints = slices.Delete(query.breakpoints, index, index+1)
			}
			return nil, err
		})
	one("clearBreakpoints", "Remove all breakpoints of a query, or of one operator. Returns how many were removed. A query parked at a break stays parked.", "", "",
		[]ProcParam{{Name: "operatorId", Type: "INTEGER", Optional: true, HasDefault: true, Description: "The id of the operator to clear breakpoints of, or `null` for all operators."}},
		[]ProcOut{{Name: "removed", Type: "INTEGER", Description: "The number of breakpoints removed."}},
		func(query *debuggedQuery, args []any) ([][]any, error) {
			before := len(query.breakpoints)
			query.breakpoints = slices.DeleteFunc(query.breakpoints, func(point *breakpoint) bool {
				return len(args) == 0 || args[0] == nil || args[0] == point.operator
			})
			return [][]any{{int64(before - len(query.breakpoints))}}, nil
		})
	one("listBreakpoints", "List the breakpoints of a query, in the order they were set.", "", "", nil, []ProcOut{
		{Name: "breakpointId", Type: "INTEGER", Description: "The id of the breakpoint."},
		{Name: "operatorId", Type: "INTEGER", Description: "The id of the operator."},
		{Name: "kind", Type: "STRING", Description: "The kind of breakpoint: `unconditional`, `row` or `conditional`."},
		{Name: "row", Type: "INTEGER", Description: "The row number of a row breakpoint, otherwise `null`."},
		{Name: "predicate", Type: "STRING", Description: "The predicate of a conditional breakpoint, otherwise `null`."},
		{Name: "params", Type: "MAP", Description: "The predicate parameters of a conditional breakpoint, otherwise `null`."},
		{Name: "state", Type: "STRING", Description: "The state of the breakpoint: `enabled`, `disabled`, or `disabledByError` for a conditional breakpoint whose evaluation failed."},
		{Name: "hits", Type: "INTEGER", Description: "The number of times the breakpoint broke execution."},
		{Name: "errors", Type: "INTEGER", Description: "The number of failed predicate evaluations."},
		{Name: "undefined", Type: "INTEGER", Description: "The number of predicate evaluations that read an undefined value."},
		{Name: "lastError", Type: "STRING", Description: "The message of the last failed predicate evaluation, or `null`."},
	}, func(query *debuggedQuery, _ []any) ([][]any, error) {
		rows := make([][]any, len(query.breakpoints))
		for index, point := range query.breakpoints {
			rows[index] = point.values()
		}
		return rows, nil
	})
}
