package cypher

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryOptionsAreThoseOfNeo4j(t *testing.T) {
	for prefix, want := range map[string]string{
		"runtime=slotted":                               "",
		"runtime=PIPELINED planner=COST":                "",
		"runtime=interpreted":                           "",
		"runtime=legacy":                                "",
		"runtime=parallel":                              "",
		"runtime=default planner=default":               "",
		"planner=idp planner=IDP":                       "",
		"updateStrategy=eager replan=force":             "",
		"replan=skip expressionEngine=only_when_hot":    "",
		"runtime=pipelined operatorEngine=compiled":     "",
		"interpretedPipesFallback=all":                  "",
		"eagerAnalyzer=ir inferSchemaParts=off":         "",
		"statefulShortestPlanningMode=into_only":        "",
		"parallelRuntimeSupport=all":                    "",
		"planVarExpandInto=single_row":                  "",
		"connectComponentsPlanner=greedy":               "",
		"runtime=foo":                                   "foo is not a valid option for runtime. Valid options are: interpreted, legacy, parallel, pipelined, slotted",
		"foo=bar runtime=foo planner=rule":              "rule is not a valid option for planner. Valid options are: cost, dp, idp",
		"updateStrategy=foo":                            "foo is not a valid option for updateStrategy. Valid options are: default, eager",
		"replan=foo":                                    "foo is not a valid option for replan. Valid options are: force, skip",
		"parallelRuntimeSupport=experimental":           "experimental is not a valid option for parallelRuntimeSupport. Valid options are: all, disabled",
		"5 parallelRuntimeSupport=experimental":         "experimental is not a valid option for parallelRuntimeSupport. Valid options are: all, disabled",
		"25 parallelRuntimeSupport=experimental":        "",
		"25 parallelRuntimeSupport=foo":                 "foo is not a valid option for parallelRuntimeSupport. Valid options are: all, disabled, experimental",
		"foo=bar":                                       "Unsupported options: foo",
		"plannerVersion=2026.03":                        "",
		"5 plannerVersion=2026.05":                      "",
		"25 plannerversion=NEXT runtime=slotted":        "",
		"plannerVersion=2026.11":                        "2026.11 is not a valid option for plannerVersion. Valid options are: experimental, next, 2026.05, 2026.04, 2026.03",
		"plannerversion=next plannerVersion=2026.04":    "Can't specify multiple conflicting values for plannerVersion",
		"updatestrategy=eager updatestrategy=default":   "Can't specify multiple conflicting values for updateStrategy",
		"runtime=slotted runtime=pipelined":             "Can't specify multiple conflicting values for runtime",
		"runtime=interpreted expressionEngine=compiled": "Cannot combine EXPRESSION ENGINE 'compiled' with RUNTIME 'interpreted'",
		"runtime=slotted expressionEngine=compiled":     "",
		"runtime=slotted operatorEngine=compiled":       "Cannot combine OPERATOR ENGINE 'compiled' with RUNTIME 'slotted'",
		"runtime=slotted interpretedPipesFallback=all":  "Cannot combine INTERPRETED PIPES FALLBACK 'all' with RUNTIME 'slotted'",
		"5 CYPHER runtime=slotted":                      "",
		"runtime=slotted CYPHER 25":                     "",
		"5 CYPHER 25":                                   "Can't specify multiple conflicting values for cypher version",
		"6":                                             "6 is not a valid option for cypher version. Valid options are: 5, 25",
		"4.4":                                           "4.4 is not a valid option for cypher version. Valid options are: 5, 25",
	} {
		query, err := Parse("CYPHER " + prefix + " RETURN 1 AS x")
		if err == nil {
			_, err = Exec(graph.New(), query)
		}
		if want == "" {
			if err != nil {
				t.Errorf("CYPHER %s: %v", prefix, err)
			}
			continue
		}
		if !errors.As(err, new(*ArgumentError)) || err.Error() != "cypher: "+want {
			t.Errorf("CYPHER %s: got %v, want %s", prefix, err, want)
		}
	}
	if _, err := Parse("CYPHER foo=1 RETURN 1"); !errors.As(err, new(*SyntaxError)) {
		t.Errorf("CYPHER foo=1: got %v, want a syntax error", err)
	}
	if _, err := Parse("CYPHER foo RETURN 1"); !errors.As(err, new(*SyntaxError)) {
		t.Errorf("CYPHER foo: got %v, want a syntax error", err)
	}
}

func TestParallelRuntimeIsReportedAsUnsupported(t *testing.T) {
	warnings := RuntimeWarnings(mustParse(t, "CYPHER runtime=PARALLEL RETURN 1"))
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want 1", len(warnings))
	}
	status := warnings[0].(map[string]any)
	want := "warn: unsupported runtime. The query cannot be executed with 'runtime=parallel'; instead, 'runtime=slotted' is used. " +
		"Cause: This version of Neo4j does not support the requested runtime: `parallel`."
	if status["gql_status"] != "01N40" || status["status_description"] != want {
		t.Errorf("got %v", status)
	}
	for _, query := range []string{"RETURN 1", "CYPHER runtime=slotted RETURN 1", "CYPHER runtime=pipelined RETURN 1", "CYPHER runtime=interpreted RETURN 1"} {
		if warnings := RuntimeWarnings(mustParse(t, query)); len(warnings) != 0 {
			t.Errorf("%s: got %v, want no warning", query, warnings)
		}
	}
}

func TestWrongQueryOptionStatus(t *testing.T) {
	for query, want := range map[string]struct{ code, description string }{
		"CYPHER 6 RETURN 1":                                       {"22N10", "specified '6' is not valid for option 'cypher version'. Valid options are: '5' and '25'."},
		"CYPHER planner=Foo RETURN 1":                             {"22N10", "specified 'foo' is not valid for option 'planner'. Valid options are: 'cost', 'dp' and 'idp'."},
		"CYPHER runtime= RETURN 1":                                {"22N10", "specified 'return' is not valid for option 'runtime'. Valid options are: 'interpreted', 'legacy', 'parallel', 'pipelined' and 'slotted'."},
		"CYPHER Foo=bar CYPHER 5 baz=x RETURN 1":                  {"22N07", "Invalid pre-parser option(s): 'foo', 'baz'."},
		"CYPHER foo=bar RETRN 1":                                  {"22N07", "Invalid pre-parser option(s): 'foo'."},
		"CYPHER 25 runtime=slotted return=1 RETURN 1":             {"22N07", "Invalid pre-parser option(s): 'return'."},
		"CYPHER 25 CYPHER 5 RETURN 1":                             {"22N09", "cannot specify multiple conflicting values for 'cypher version'."},
		"CYPHER PLANNER=cost Planner=dp RETURN 1":                 {"22N09", "cannot specify multiple conflicting values for 'planner'."},
		"CYPHER runtime=slotted operatorEngine=compiled RETURN 1": {"22N08", "cannot combine 'OPERATOR ENGINE: compiled' with 'RUNTIME: slotted'."},
	} {
		_, err := Parse(query)
		status := gqlstatus.Of(err)
		if !errors.As(err, new(*ArgumentError)) || status == nil || status.Code != "22000" || status.Cause.Code != want.code || !strings.HasSuffix(status.Cause.Description(), want.description) {
			t.Errorf("%s: got %v, %+v; want %v", query, err, status, want)
		}
	}
}

func TestUnsupportedPlannerVersion(t *testing.T) {
	for query, want := range map[string]string{
		"CYPHER plannerVersion=2026.03 RETURN 1":                              "2026.03 7",
		"EXPLAIN CYPHER 25 runtime=slotted PlannerVersion = 2026.03 RETURN 1": "2026.03 34",
		"CYPHER plannerVersion=2026.04 RETURN 1":                              "",
		"CYPHER plannerVersion=experimental RETURN 1":                         "",
	} {
		got := ""
		for _, warning := range DeprecationWarnings(mustParse(t, query), "") {
			status := warning.(map[string]any)
			record := status["diagnostic_record"].(map[string]any)
			if status["gql_status"] != "01N84" || record["_classification"] != "UNSUPPORTED" || record["_severity"] != "WARNING" {
				t.Errorf("%s: %v", query, status)
			}
			version, _, _ := strings.Cut(strings.TrimPrefix(status["status_description"].(string), "warn: unsupported planner version. The Cypher planner version "), " ")
			got += fmt.Sprint(version, " ", record["_position"].(map[string]any)["offset"])
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
}
