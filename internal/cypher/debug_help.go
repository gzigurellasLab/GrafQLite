package cypher

import "strings"

// debuggerHelp has the topics of debug.help: the name, the title and the text.
var debuggerHelp = [][3]string{
	{"overview", "Cypher Debugger",
		"The debugger shows the rows that pass between the operators of a running query. `debug.trace()` runs a read query and returns these rows in one call. In a debug session, a query on one connection can be paused and followed from another. Start with `tracing-a-query` and `recipes`.\n\nTopics: `overview`, `configuration`, `access-control`, `attaching-a-query`, `connections`, `recipes`, `tracing-a-query`, `procedure-api`, `sessions`, `execution-control`, `breakpoints`, `predicates`, `data-inspection`, `events`, `not-yet-implemented`."},
	{"configuration", "Configuration",
		"The procedures `debug.*` exist only while the setting `server.cypher.debugger.enabled` is `true`. It is `false` by default and can change while the server runs: `CALL dbms.setConfigValue('server.cypher.debugger.enabled', 'true')`."},
	{"access-control", "Access control",
		"All procedures except `debug.help` need the privilege to execute them and `GRANT DEBUG ON DBMS TO role`. A traced query has the privileges of the user who calls the procedure: the events do not show what the user cannot read. With `GRANT EXECUTE BOOSTED PROCEDURE debug.trace ON DBMS TO role` the query reads the whole graph."},
	{"attaching-a-query", "Attaching a query",
		"Start a query with `CYPHER debugSession=attach` and give it the parameter `cypher.debug` with the map `{sessionId: '...'}`. The user needs a role in the session, and no privilege for the debugger. The query keeps the privileges of its user, and the others in the session see in its rows what this user can read. `debug.session.status()` shows the id of the query. Queries can also write. One that has to run again because of a simultaneous write attaches again with a new id.\n\nQueries with `PROFILE`, `USE` or the parallel runtime cannot attach."},
	{"connections", "Connections",
		"An attached query holds its connection until it ends, so control it from another one. A client that follows the events with `debug.event.stream()` or the rows with `debug.query.stream()` needs one more for each. A timeout of the transaction, `TERMINATE TRANSACTIONS` and the end of the connection also end a query that is paused. Locks of a paused query stay, so other writes can wait for it."},
	{"recipes", "Recipes",
		"Show the operators without running the query:\n`CALL debug.trace('MATCH (n) RETURN n.name AS name', {}, {limit: 0})`\n\nFind the rows of operator 3 in which a value is missing:\n`CALL debug.trace($query, {}, {operators: [{id: 3, where: 'age IS NULL'}], variables: ['name', 'age']})`"},
	{"tracing-a-query", "Tracing a query",
		"`CALL debug.trace(query, params, filter, config)` returns a `Plan` event with the operators and their numbers, which are those of `EXPLAIN`, a `RowData` event for each row that the filter selects, and an `EndOfStream` event. Its `stopReason` is `completed`, `limit` if the query stopped because the limit was reached, or `failed` with the message in `error`. The query must only read, return rows, and stay in the current database.\n\nKeys of `config`: `resultRows` (default 0) is the number of rows of the result to return as `Result` events, `plan` (default `true`) says whether to return the plan, and `populateEntities` says how much to return of nodes and relationships: `'none'` (default), `'structure'` for labels and types, or `'properties'`."},
	{"procedure-api", "Procedure API",
		"`debug.help(topic)` returns these texts, all of them for an empty topic. `debug.trace(query, params, filter, config)` runs a query and returns events. `SHOW PROCEDURES YIELD name, signature WHERE name STARTS WITH 'debug.'` shows the signatures."},
	{"sessions", "Sessions",
		"`debug.startSession(config)` starts a session and returns its id. Who starts it has the role `Owner` and can give others a role with `debug.session.grantUser()`: a `Runner` can attach queries, a `Controller` can also control and inspect them, and an `Owner` can also manage the users and end the session with `debug.terminateSession()`. There is always an owner.\n\nKeys of `config`: `breakOnStart` (default `true`), `idleTimeout` (default 8 hours), after which a session that nobody uses ends, and `streamReaderTimeout` (default 10 minutes). `debug.session.status()` shows them and `debug.session.setConfig()` changes them. Sessions are lost when the server stops or the debugger is disabled."},
	{"execution-control", "Execution control",
		"A query pauses before its first row, unless the session has `breakOnStart: false`. `debug.query.step()` lets it run for a number of rows, counted over all operators, `debug.query.continue()` until the next breakpoint, and `debug.query.break()` pauses it at its next row. `debug.query.detach()` lets it run to its end without the debugger. `debug.session.break()`, `.continue()` and `.step()` do the same for all queries of the session. `debug.query.status()` returns `Running`, `PausedAtStart` or `Paused`, and the event of the row in `pausedAt`."},
	{"breakpoints", "Breakpoints",
		"A breakpoint is on an operator, with its number in the plan of `EXPLAIN`. `debug.query.setBreakpoint()` breaks at every row, `debug.query.setRowBreakpoint()` at the row with a number, and `debug.query.setConditionalBreakpoint()` at the rows for which a predicate is true; see the topic `predicates`. At each row they are checked in the order in which they were set, until one breaks. A predicate that fails disables its breakpoint. `debug.query.listBreakpoints()` shows them with their hits and errors."},
	{"predicates", "Predicates",
		"The key `where` of an operator in the filter has a Cypher expression. It can use the variables of the operator and their properties, `debug.rowNumber()`, which counts the rows of the operator from 0, and the parameters in the key `params` of the filter. It cannot use the parameters of the query, and it cannot read the database with patterns or subqueries. A row for which the expression fails is not returned, and counts in `errors` at the end."},
	{"data-inspection", "Data inspection",
		"Keys of the filter: `operators` is a list of numbers, or of maps with the number as `id` and optionally `where`, `from` and `to`, the numbers of the first and last row. `variables` is a list of names. `params` is a map for the predicates. `limit` (default 100) is the number of rows after which the query stops, and with 0 it does not start. Without `operators` all of them are selected.\n\n`debug.query.stream(sessionId, queryId, filter)` sends the rows of an attached query while it runs: a `Plan` event, a `RowData` event for each row that the filter selects, and an `EndOfStream` event. Its filter is that of `debug.trace()`, without a limit by default, and nodes and relationships have their properties. At the limit the stream ends and the query goes on. `debug.query.setStreamFilter()` replaces the filter; the `filterVersion` of a row tells which one selected it. A query has one data stream. To see all its rows, open the stream while the query is `PausedAtStart`, and then continue the query.\n\nEvents that wait for a client take memory of the pool `Cypher Debugger`, which has 10 % of the memory for values; `dbms.listPools()` shows it. Without room for the next event, a stream ends with an error and its query goes on, and `debug.trace()` fails."},
	{"events", "Events",
		"`Plan` has `operators`, each with `id`, `name`, `details`, `variables` and `cachedProperties`. `RowData` has `queryId`, `operatorId`, `rowNumber`, `variables`, `cachedProperties` and `filterVersion`. `Result` has `row`. `EndOfStream` has `stopReason`, `rows`, `resultRows`, `errors` and `undefined`.\n\nThe event in `pausedAt` is `BreakpointHit` with `breakpointId`, `StepCompleted` or `Break`, and has `queryId`, `operatorId`, `rowNumber`, `variables` with their properties, and `cachedProperties`.\n\n`debug.event.stream()` sends the events of a session: these three, `QueryAttached` with `queryId`, `user`, `status` and `operators`, `QueryDetached`, `QueryEnded` with `status` (`completed` or `failed`) and `error`, and `BreakpointDisabled` with `breakpointId` and `error`. `EndOfStream` has the `stopReason` `closed` or `sessionEnded`, and in a data stream also `completed`, `failed`, `limit` or `detached`. If a client reads too slowly, `EventsLost` says how many `events` are missing. Over Bolt the events arrive when they happen if the query only passes them on with `YIELD`, `WHERE`, `WITH`, `UNWIND` and `RETURN`. With an aggregation, `ORDER BY`, `LIMIT` or other clauses, and over HTTP, they arrive at the end of the stream. A user has one event stream for each session; `debug.event.closeStream()` ends it."},
	{"not-yet-implemented", "Not yet implemented",
		"GrafQLite does the work of some operators together with that of the next one, for example a scan with the expansion after it. The plan shows such operators without variables, and a filter cannot select them. Cached properties are always empty."},
}

func debuggerTopics(_ *Tx, args []any) ([][]any, error) {
	wanted := ""
	if len(args) != 0 {
		wanted, _ = args[0].(string)
	}
	var rows [][]any
	var names []string
	for _, topic := range debuggerHelp {
		names = append(names, topic[0])
		if wanted == "" || strings.EqualFold(wanted, topic[0]) {
			rows = append(rows, []any{topic[0], topic[1], topic[2]})
		}
	}
	if len(rows) == 0 {
		return nil, argumentError("Unknown topic `%s`. The topics are %s.", wanted, fmtKeys(names...))
	}
	return rows, nil
}
