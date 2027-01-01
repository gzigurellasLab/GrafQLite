package cypher

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// QueryAuthorizer checks a query that a procedure runs for a user of a server,
// as if the user ran it on the database. It adds to the parameters what
// restricts the query.
type QueryAuthorizer func(database, text string, params Params) error

const QueryAuthorizerParam = "__gql.queryAuthorizer"

func registerDebuggerBuiltinsLocked() {
	registerDebugSessionsLocked()
	registerDebuggedQueriesLocked()
	registerDebugStreamsLocked()
	storeUnlocked(&Procedure{
		Name:        "debug.help",
		DisplayMode: "DBMS",
		Description: "How to use the Cypher Debugger: one row per section of its guide, or the section of one topic. Needs no privilege. Start with the topic 'overview', which lists the topics.",
		Args:        []ProcParam{{Name: "topic", Type: "STRING", Optional: true, Default: "", HasDefault: true, Description: "The topic of one section, or empty for all sections."}},
		Outs: []ProcOut{
			{Name: "topic", Type: "STRING", Description: "The topic of the section, to use as the argument of `debug.help`."},
			{Name: "title", Type: "STRING", Description: "The section heading."},
			{Name: "text", Type: "STRING", Description: "The section text, in Markdown."},
		},
		Fn: debuggerTopics,
	})
	storeUnlocked(&Procedure{
		Name: "debug.trace",
		Description: "Run a read query with the debugger attached, in this transaction, and return the intermediate rows that the stream filter selects: " +
			"a `Plan` event, `RowData` events, and an `EndOfStream` event. Needs no second connection. See `debug.help()`.",
		Args: []ProcParam{
			{Name: "query", Type: "STRING", Description: "The read query to trace, without `EXPLAIN`, `PROFILE` or the `debugSession` query option."},
			{Name: "params", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "The parameters of the query."},
			{Name: "filter", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "The stream filter, as for `debug.query.stream`. Its limit defaults to 100."},
			{Name: "config", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "The trace configuration, with optional keys. " +
				"`resultRows` (`INTEGER`, default 0): how many result rows of the query to return as `Result` events. " +
				"`plan` (`BOOLEAN`, default `true`): whether to return the `Plan` event. " +
				"`populateEntities` (`STRING`, default `'none'`): how much of the streamed nodes and relationships to read: `'none'`, `'structure'` or `'properties'`."},
		},
		Outs: []ProcOut{{Name: "event", Type: "MAP", Description: "An event, as a map with the event type in the `type` key."}},
		Fn:   trace,
	})
}

// isDebugger reports whether a procedure exists only while the debugger is
// enabled.
func (p *Procedure) isDebugger() bool { return p.engineOwned && strings.HasPrefix(p.Name, "debug.") }

// NeedsDebugPrivilege reports whether a procedure needs the privilege DEBUG.
func NeedsDebugPrivilege(name string) bool {
	procedure, ok := lookupProcedure(name)
	return ok && procedure.isDebugger() && name != "debug.help"
}

// traceConfig is the last argument of debug.trace.
type traceConfig struct {
	resultRows int64
	plan       bool
	populate   string
}

func readTraceConfig(given map[string]any) (traceConfig, error) {
	config := traceConfig{plan: true, populate: "none"}
	for _, key := range slices.Sorted(maps.Keys(given)) {
		value, valid := given[key], true
		switch key {
		case "resultRows":
			config.resultRows, valid = value.(int64)
			valid = valid && config.resultRows >= 0
		case "plan":
			config.plan, valid = value.(bool)
		case "populateEntities":
			config.populate, valid = value.(string)
			valid = valid && slices.Contains([]string{"none", "structure", "properties"}, config.populate)
		default:
			return config, argumentError("Unknown key `%s` in the configuration of the trace. The keys are `plan`, `populateEntities` and `resultRows`.", key)
		}
		if !valid {
			return config, argumentError("Wrong value for `%s` in the configuration of the trace: %s", key, OptionValueText(value))
		}
	}
	return config, nil
}

var debuggedQueries atomic.Int64

func trace(tx *Tx, args []any) ([][]any, error) {
	maps := make([]map[string]any, 3)
	for index := range maps {
		if index+1 < len(args) {
			maps[index], _ = args[index+1].(map[string]any)
		}
	}
	text, _ := args[0].(string)
	config, err := readTraceConfig(maps[2])
	if err != nil {
		return nil, err
	}
	query, err := tracedQuery(text)
	if err != nil {
		return nil, err
	}
	params, err := tx.paramsOfQuery(text, maps[0])
	if err != nil {
		return nil, err
	}

	var events [][]any
	taken := int64(0)
	defer func() { debuggerMemory.Add(-taken) }()
	send := func(event map[string]any) error {
		size := memoryOf(event)
		if err := takeDebuggerMemory(size); err != nil {
			return err
		}
		events, taken = append(events, []any{event}), taken+size
		return nil
	}
	id := nextDebuggedQuery()
	var filter *streamFilter
	watch := &queryWatch{}
	watch.planned = func(operators []watchedOperator) error {
		var err error
		if filter, err = readStreamFilter(maps[1], operators, 100); err != nil {
			return err
		}
		if config.plan {
			if err := send(planEvent(operators)); err != nil {
				return err
			}
		}
		if filter.limit == 0 {
			return errWatchedEnough
		}
		return nil
	}
	watch.row = func(ctx *EvalCtx, operator *watchedOperator, number int64, values row) error {
		event, err := filter.event(ctx, operator, number, values, config.populate)
		if err != nil || event == nil {
			return err
		}
		event["queryId"] = id
		if err := send(event); err != nil {
			return err
		}
		if filter.full() {
			return errWatchedEnough
		}
		return nil
	}
	params[queryWatchParam] = watch
	result, err := ExecParams(tx.g, query, params)
	end := map[string]any{"type": "EndOfStream", "stopReason": "completed", "resultRows": int64(0), "errors": int64(0), "undefined": int64(0)}
	switch {
	case errors.Is(err, errWatchedEnough):
		end["stopReason"] = "limit"
	case err != nil && (filter == nil || tx.CheckCancelled() != nil || errors.As(err, new(*memlimit.Error))):
		return nil, err
	case err != nil:
		end["stopReason"], end["error"] = "failed", strings.TrimPrefix(err.Error(), "cypher: ")
	default:
		for _, values := range result.WireRows()[:min(int64(len(result.WireRows())), config.resultRows)] {
			columns := make(map[string]any, len(values))
			for index, value := range values {
				columns[result.Columns[index]] = value
			}
			if err := send(map[string]any{"type": "Result", "row": columns}); err != nil {
				return nil, err
			}
			end["resultRows"] = end["resultRows"].(int64) + 1
		}
	}
	end["rows"], end["errors"] = filter.sent, filter.errors
	return events, send(end)
}

func tracedQuery(text string) (*Query, error) {
	query, err := Parse(text)
	if err != nil {
		return nil, err
	}
	switch {
	case query.Explain:
		return nil, argumentError("A query with EXPLAIN cannot be traced.")
	case query.Profile:
		return nil, argumentError("A query with PROFILE cannot be traced.")
	case query.Options[debugSessionOption] != "":
		return nil, argumentError("A query with the option debugSession cannot be traced.")
	case query.selectsGraph:
		return nil, argumentError("A query with USE cannot be traced. Call `debug.trace` in the database of the query.")
	case query.SchemaCommand() != nil, IsCommandPlaceholder(query), HasWrite(query), HasTransactionalSubquery(query), len(queryColumns(query)) == 0:
		return nil, argumentError("The debugger can trace only read queries that return rows.")
	}
	return query, nil
}

// paramsOfQuery returns the parameters to run a query for the caller of a
// procedure, with the privileges of the procedure.
func (t *Tx) paramsOfQuery(text string, given map[string]any) (Params, error) {
	params := Params{}
	for name, value := range given {
		if strings.HasPrefix(name, "__gql") {
			return nil, argumentError("The name `%s` is not available for a parameter.", name)
		}
		params[name] = value
	}
	inherited := slices.Concat(inheritedParams, []string{
		CypherVersionParam, ResolvedDatabaseParam, ShowTableParam, GraphNamesParam, GraphPropertiesParam, RoutingTableParam,
		DatabaseListLocksParam, DatabaseListActiveLocksParam, QueryAuthorizerParam, "__gql.schemaTokens", "__gql.statsIndexRows",
		"__gql.principal", "__gql.roles", "__gql.showCurrentUserRoles", "__gql.connection", "__gql.connections", "__gql.listTransactions",
	})
	for _, name := range inherited {
		if value, exists := t.params[name]; exists {
			params[name] = value
		}
	}
	authorize, restricted := t.params[QueryAuthorizerParam].(QueryAuthorizer)
	if !restricted {
		if t.params[UserFunctionAuthorizerParam] != nil {
			return nil, errors.New("cypher: a procedure cannot run queries for a user of the server")
		}
		return params, nil
	}
	database, _ := t.params[ResolvedDatabaseParam].(string)
	if err := authorize(database, text, params); err != nil {
		return nil, err
	}
	if t.access.entity == nil && t.access.property == nil && t.access.name == nil {
		params = boostedParams(params)
	}
	return params, nil
}

func planEvent(operators []watchedOperator) map[string]any {
	list := make([]any, len(operators))
	for index, operator := range operators {
		list[index] = map[string]any{
			"id": operator.id, "name": operator.name, "details": operator.details,
			"variables": stringValues(operator.variables), "cachedProperties": []any{},
		}
	}
	return map[string]any{"type": "Plan", "operators": list}
}

// populatedValue returns a value with as much of its nodes and relationships as
// the client wants. It copies them, because the query can change them while the
// client reads them.
func populatedValue(value any, populate string) any {
	switch value := value.(type) {
	case *graph.Node:
		if value.IsVirtual() {
			return value
		}
		node := &graph.Node{ID: value.ID}
		if populate != "none" {
			node.Labels, node.Deleted = slices.Clone(value.Labels), value.Deleted
		}
		if populate == "properties" {
			node.Props = maps.Clone(value.Props)
		}
		return node
	case *graph.Relationship:
		if value.IsVirtual() {
			return value
		}
		relationship := &graph.Relationship{ID: value.ID, Start: value.Start, End: value.End}
		if populate != "none" {
			relationship.Type, relationship.Deleted = value.Type, value.Deleted
		}
		if populate == "properties" {
			relationship.Props = maps.Clone(value.Props)
		}
		return relationship
	case PathValue:
		return PathValue(populatedValue([]any(value), populate).([]any))
	case []any:
		list := make([]any, len(value))
		for index, item := range value {
			list[index] = populatedValue(item, populate)
		}
		return list
	case map[string]any:
		entries := make(map[string]any, len(value))
		for key, item := range value {
			entries[key] = populatedValue(item, populate)
		}
		return entries
	}
	return value
}

func unknownOperator(id int64, operators []watchedOperator) error {
	for _, operator := range operators {
		if operator.id == id {
			return argumentError("The rows of %s cannot be observed, because GrafQLite does its work together with that of another operator. Those with variables in the plan can.", &operator)
		}
	}
	return argumentError("The query has no operator %d.", id)
}

// fmtKeys writes the names of the keys of a map for an error.
func fmtKeys(keys ...string) string {
	return fmt.Sprintf("`%s`", strings.Join(keys, "`, `"))
}
