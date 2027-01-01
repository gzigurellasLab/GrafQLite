package cypher

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// queryOption is an option of the CYPHER prefix. Neo4j accepts "default" as a
// value of each. Only the planner and the runtime have an effect here: the
// others tune parts of Neo4j that GrafQLite does not have.
type queryOption struct {
	name   string
	values []string
	added  []string // values that only Cypher 25 has
}

var queryOptions = []queryOption{
	{name: "planner", values: []string{"cost", "dp", "idp"}},
	{name: "plannerVersion", values: []string{"experimental", "next", "2026.05", "2026.04", oldestPlanner}},
	{name: "runtime", values: []string{"interpreted", "legacy", "parallel", "pipelined", "slotted"}},
	{name: "updateStrategy", values: []string{"default", "eager"}},
	{name: "expressionEngine", values: []string{"compiled", "interpreted", "only_when_hot"}},
	{name: "operatorEngine", values: []string{"compiled", "interpreted"}},
	{name: "interpretedPipesFallback", values: []string{"all", "disabled", "whitelisted_plans_only"}},
	{name: "replan", values: []string{"force", "skip"}},
	{name: "connectComponentsPlanner", values: []string{"greedy", "idp"}},
	{name: "eagerAnalyzer", values: []string{"ir", "lp"}},
	{name: "inferSchemaParts", values: []string{"most_selective_label", "off"}},
	{name: "statefulShortestPlanningMode", values: []string{"all_if_possible", "cardinality_heuristic", "into_only"}},
	{name: "planVarExpandInto", values: []string{"minimum_cost", "single_row"}},
	{name: "debugSession", values: []string{"attach"}},
	{name: "parallelRuntimeSupport", values: []string{"all", "disabled"}, added: []string{"experimental"}},
}

// oldestPlanner is a planner version that Neo4j knows but no longer has.
const oldestPlanner = "2026.03"

// multiPathSelectorsOption is an option of GrafQLite, and has no counterpart in Neo4j.
const multiPathSelectorsOption = "gqlite_multi_path_selectors"

// optionError is the error of an option, whose cause has a GQL status.
func optionError(message, code string, arguments ...any) error {
	return &statusError{argumentError("%s", message), gqlstatus.New("22000").Because(code, arguments...)}
}

func unknownOptionValue(value, option string, valid []string) error {
	message := fmt.Sprintf("%s is not a valid option for %s. Valid options are: %s", value, option, strings.Join(valid, ", "))
	return optionError(message, "22N10", value, option, listOfColumns(valid, "'"))
}

// conflictingOptionValues is the error of an option with two values. The name
// can be in lower case.
func conflictingOptionValues(option string) error {
	for _, known := range queryOptions {
		if strings.EqualFold(known.name, option) {
			option = known.name
		}
	}
	return optionError("Can't specify multiple conflicting values for "+option, "22N09", option)
}

// checkQueryOptions checks the options of a query, whose names are also in
// their order.
func checkQueryOptions(options map[string]string, names []string, version string) error {
	for _, option := range queryOptions {
		key := strings.ToLower(option.name)
		value, given := options[key]
		names = slices.DeleteFunc(names, func(name string) bool { return name == key })
		valid := option.values
		if version == "25" {
			valid = append(slices.Clone(valid), option.added...)
		}
		if given && value != "default" && !slices.Contains(valid, value) {
			return unknownOptionValue(value, option.name, valid)
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool { return name == multiPathSelectorsOption })
	if len(names) != 0 {
		return optionError("Unsupported options: "+strings.Join(names, ", "), "22N07", "'"+strings.Join(names, "', '")+"'")
	}
	return checkRuntimeOptions(options)
}

// checkRuntimeOptions rejects the options that a runtime does not have.
func checkRuntimeOptions(options map[string]string) error {
	runtime := options["runtime"]
	interpreted := runtime == "interpreted" || runtime == "legacy"
	conflict := func(name, value string) error {
		message := fmt.Sprintf("Cannot combine %s '%s' with RUNTIME '%s'", name, value, runtime)
		return optionError(message, "22N08", name, value, "RUNTIME", runtime)
	}
	if interpreted && options["expressionengine"] == "compiled" {
		return conflict("EXPRESSION ENGINE", "compiled")
	}
	if !interpreted && runtime != "slotted" {
		return nil
	}
	if options["operatorengine"] == "compiled" {
		return conflict("OPERATOR ENGINE", "compiled")
	}
	if fallback := options["interpretedpipesfallback"]; fallback == "all" || fallback == "whitelisted_plans_only" {
		return conflict("INTERPRETED PIPES FALLBACK", fallback)
	}
	return nil
}

// effectiveQueryRuntime returns the runtime that a query uses: SLOTTED, the one
// of Neo4j Community, unless the query asks for PIPELINED.
func effectiveQueryRuntime(query *Query) string {
	if query != nil && strings.EqualFold(query.Options["runtime"], "pipelined") {
		return "pipelined"
	}
	return "slotted"
}

// RuntimeWarnings returns a notification for a query that asks for a runtime
// that GrafQLite does not have.
func RuntimeWarnings(query *Query) []any {
	if query == nil || !strings.EqualFold(query.Options["runtime"], "parallel") {
		return nil
	}
	const cause = "This version of Neo4j does not support the requested runtime: `parallel`"
	return []any{map[string]any{
		"gql_status":         "01N40",
		"neo4j_code":         "Neo.ClientNotification.Statement.RuntimeUnsupportedWarning",
		"title":              "This query is not supported by the chosen runtime.",
		"description":        "Selected runtime is unsupported for this query, please use a different runtime instead or fallback to default. (" + cause + ")",
		"status_description": fmt.Sprintf("warn: unsupported runtime. The query cannot be executed with 'runtime=parallel'; instead, 'runtime=%s' is used. Cause: %s.", effectiveQueryRuntime(query), cause),
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "UNSUPPORTED", "_severity": "WARNING",
		},
	}}
}
