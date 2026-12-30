package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"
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
	{name: "parallelRuntimeSupport", values: []string{"all", "disabled"}, added: []string{"experimental"}},
}

// multiPathSelectorsOption is an option of GrafQLite, and has no counterpart in Neo4j.
const multiPathSelectorsOption = "gqlite_multi_path_selectors"

// ValidateQueryOptions checks the options of a query and of its parts.
func ValidateQueryOptions(query *Query) error {
	if query == nil {
		return nil
	}
	if err := checkQueryOptions(query.Options, query.CypherVersion); err != nil {
		return err
	}
	for _, part := range []*Query{query.UnionLeft, query.Union, query.NextQuery} {
		if err := ValidateQueryOptions(part); err != nil {
			return err
		}
	}
	return nil
}

func checkQueryOptions(options map[string]string, version string) error {
	if len(options) == 0 {
		return nil
	}
	unknown := maps.Clone(options)
	delete(unknown, multiPathSelectorsOption)
	for _, option := range queryOptions {
		key := strings.ToLower(option.name)
		value, given := options[key]
		delete(unknown, key)
		valid := option.values
		if version == "25" {
			valid = append(slices.Clone(valid), option.added...)
		}
		if value = strings.ToLower(value); given && value != "default" && !slices.Contains(valid, value) {
			return argumentError("%s is not a valid option for %s. Valid options are: %s", value, option.name, strings.Join(valid, ", "))
		}
	}
	if len(unknown) != 0 {
		return argumentError("Unsupported options: %s", strings.Join(slices.Sorted(maps.Keys(unknown)), ", "))
	}
	return checkRuntimeOptions(options)
}

// checkRuntimeOptions rejects the options that a runtime does not have.
func checkRuntimeOptions(options map[string]string) error {
	value := func(name string) string { return strings.ToLower(options[name]) }
	runtime := value("runtime")
	interpreted := runtime == "interpreted" || runtime == "legacy"
	conflict := func(name, value string) error {
		return argumentError("Cannot combine %s '%s' with RUNTIME '%s'", name, value, runtime)
	}
	if interpreted && value("expressionengine") == "compiled" {
		return conflict("EXPRESSION ENGINE", "compiled")
	}
	if !interpreted && runtime != "slotted" {
		return nil
	}
	if value("operatorengine") == "compiled" {
		return conflict("OPERATOR ENGINE", "compiled")
	}
	if fallback := value("interpretedpipesfallback"); fallback == "all" || fallback == "whitelisted_plans_only" {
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
