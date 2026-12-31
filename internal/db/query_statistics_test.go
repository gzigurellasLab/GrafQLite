package db

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// collectedQueries returns the section QUERIES by the text of the query.
func collectedQueries(t *testing.T, d *DB, call string) map[string]map[string]any {
	t.Helper()
	queries := map[string]map[string]any{}
	for _, row := range rowsOf(t, d, call+" YIELD section, data WHERE section = 'QUERIES' RETURN data") {
		data := row[0].(map[string]any)
		queries[data["query"].(string)] = data
	}
	return queries
}

func TestQueryStatisticsCollectQueries(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "RETURN 'too early'")
	mustQuery(t, d, "CALL db.stats.collect('QUERIES')")
	for _, x := range []any{int64(5), []any{int64(1), "a"}, map[string]any{"a": "b"}} {
		if _, err := d.QueryParams("RETURN $x AS x", cypher.Params{"x": x}); err != nil {
			t.Fatal(err)
		}
	}
	mustQuery(t, d, "CREATE (:A)-[:R]->(:B)")
	mustQuery(t, d, "MATCH (n:A)-->(m) RETURN count(*)")
	mustQuery(t, d, "PROFILE CREATE (:C)")
	if _, err := d.QueryParams("RETURN 1 / 0", nil); err == nil {
		t.Fatal("1 / 0 gives no error")
	}
	inTransaction := d.BeginWorking()
	query, err := cypher.Parse("MATCH (n:B) RETURN n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RunWorking(inTransaction, query, "MATCH (n:B) RETURN n", cypher.Params{}); err != nil {
		t.Fatal(err)
	}
	d.ReleaseWorkingTxnLocks(inTransaction)
	mustQuery(t, d, "CALL db.stats.stop('QUERIES')")
	mustQuery(t, d, "RETURN 'too late'")

	queries := collectedQueries(t, d, "CALL db.stats.retrieve('QUERIES')")
	names := []string{}
	for name := range queries {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{"CREATE (:A)-[:R]->(:B)", "MATCH (n:A)-->(m) RETURN count(*)", "MATCH (n:B) RETURN n", "PROFILE CREATE (:C)", "RETURN $x AS x"}
	if !slices.Equal(names, want) {
		t.Fatalf("collected %q, want %q", names, want)
	}
	repeated := queries["RETURN $x AS x"]
	parameters := []string{}
	for _, invocation := range repeated["invocations"].([]any) {
		invocation := invocation.(map[string]any)
		parameters = append(parameters, fmt.Sprint(invocation["params"]))
		if started := invocation["startTimestampMillis"].(int64); time.Since(time.UnixMilli(started)) > time.Minute {
			t.Errorf("the query started at %d", started)
		}
	}
	if want := []string{"map[x:5]", "map[x:§LIST[2]]", "map[x:§MAP[1]]"}; !slices.Equal(parameters, want) {
		t.Errorf("the parameters are %q, want %q", parameters, want)
	}
	if summary := repeated["invocationSummary"].(map[string]any); fmt.Sprint(summary["invocationCount"]) != "3" {
		t.Errorf("the summary is %v", summary)
	}
	plan := queries["MATCH (n:A)-->(m) RETURN count(*)"]["queryExecutionPlan"].(map[string]any)
	text := fmt.Sprint(plan)
	if plan["operator"] != "ProduceResults" || fmt.Sprint(plan["id"]) != "0" || !strings.Contains(text, "EagerAggregation") {
		t.Errorf("the plan is %v", plan)
	}
	if estimates := queries["MATCH (n:A)-->(m) RETURN count(*)"]["estimatedRows"].([]any); len(estimates) != strings.Count(text, "operator:") {
		t.Errorf("the estimates %v do not match the plan %v", estimates, plan)
	}

	if created := rowsOf(t, d, "MATCH (n:C) RETURN count(n)"); created[0][0] != int64(1) {
		t.Errorf("one CREATE made %v nodes", created[0][0])
	}
	if plan := fmt.Sprint(queries["PROFILE CREATE (:C)"]["queryExecutionPlan"]); !strings.Contains(plan, "operator:Create") {
		t.Errorf("the plan of PROFILE is %s", plan)
	}

	limited := collectedQueries(t, d, "CALL db.stats.retrieve('QUERIES', {maxInvocations: 1})")
	if invocations := limited["RETURN $x AS x"]["invocations"].([]any); len(invocations) != 1 {
		t.Errorf("maxInvocations: 1 gives %d invocations", len(invocations))
	}
	mustQuery(t, d, "CALL db.stats.clear('QUERIES')")
	if queries := collectedQueries(t, d, "CALL db.stats.retrieve('QUERIES')"); len(queries) != 0 {
		t.Errorf("after clear, there still is %v", queries)
	}
}

func TestQueryStatisticsBelongToOneDatabase(t *testing.T) {
	first, second := openTestDB(t), openTestDB(t)
	mustQuery(t, first, "CALL db.stats.collect('QUERIES')")
	if status := rowsOf(t, second, "CALL db.stats.status()"); status[0][1] != "idle" {
		t.Errorf("the other database is %v", status[0][1])
	}
	mustQuery(t, second, "RETURN 1")
	if queries := collectedQueries(t, first, "CALL db.stats.retrieve('QUERIES')"); len(queries) != 0 {
		t.Errorf("collected %v of the other database", queries)
	}
}

func TestQueryStatisticsStopAfterTheirDuration(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CALL db.stats.collect('QUERIES', {durationSeconds: 1})")
	mustQuery(t, d, "RETURN 'before'")
	if status := rowsOf(t, d, "CALL db.stats.status()"); status[0][1] != "collecting" {
		t.Errorf("the status is %v", status[0][1])
	}
	time.Sleep(1100 * time.Millisecond)
	if status := rowsOf(t, d, "CALL db.stats.status()"); status[0][1] != "idle" {
		t.Errorf("after the duration, the status is %v", status[0][1])
	}
	mustQuery(t, d, "RETURN 'after'")
	if queries := collectedQueries(t, d, "CALL db.stats.retrieve('QUERIES')"); len(queries) != 1 || queries["RETURN 'before'"] == nil {
		t.Errorf("collected %v", queries)
	}
}

func TestQueryStatisticsCheckOptions(t *testing.T) {
	d := openTestDB(t)
	for call, want := range map[string]string{
		"collect('QUERIES', {durationSeconds: 'a'})": "Option `durationSeconds` requires integer argument, got `a`",
		"collect('QUERIES', {durationSeconds: 1.5})": "Option `durationSeconds` requires integer argument, got `1.5`",
		"collect('QUERIES', {durationSeconds: -1})":  "Option `durationSeconds` requires positive integer argument, got `-1`",
		"retrieve('QUERIES', {maxInvocations: -1})":  "Option `maxInvocations` requires positive integer argument, got `-1`",
	} {
		if _, err := d.QueryParams("CALL db.stats."+call, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s gives %v, want %s", call, err, want)
		}
	}
}

// The text without names is what people send to others, so no name or string
// of the query may be left in it.
func TestAnonymizedQueriesHideNamesAndText(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (:Patient {diagnosis: 'x'})-[:TREATED_BY]->(:Doctor)")
	mustQuery(t, d, "CALL db.stats.collect('QUERIES')")
	want := map[string]string{
		"MATCH (alice:Patient {diagnosis: 'flu'})-[t:TREATED_BY*1..2]->(d) WHERE alice.diagnosis STARTS WITH 'f' RETURN alice.missing AS secret, count(d) ORDER BY secret LIMIT 5": `MATCH (var0:L1 {p0: "string[3]"})-[var1:R0*1..2]->(var2) WHERE var0.p0 STARTS WITH "string[1]" RETURN var0.UNKNOWN0 AS var3, count(var2) ORDER BY var3 LIMIT 5`,
		"RETURN $password AS p, toUpper(\"b\") /* alice */ AS q, {key: 1.5} AS `limit`":                                                                                            `RETURN $param0 AS var0, toUpper("string[1]") AS var1, {UNKNOWN0: 1.5} AS var2`,
		"MATCH (n:Patient|Unknown) WHERE n:Doctor RETURN labels(n), [x IN [1] WHERE x > 0 | x]":                                                                                    `MATCH (var0:L1|UNKNOWN0) WHERE var0:L0 RETURN labels(var0), [var1 IN [1] WHERE var1 > 0 | var1]`,
		"CALL db.labels() YIELD label AS bob RETURN bob":                                                                                                                           `CALL db.labels() YIELD LABEL AS var0 RETURN var0`,
		"CREATE INDEX hidden IF NOT EXISTS FOR (n:Patient) ON (n.diagnosis)":                                                                                                       `CREATE INDEX var0 IF NOT EXISTS FOR (var1:L1) ON (var1.p0)`,
	}
	for query := range want {
		if _, err := d.QueryParams(query, cypher.Params{"password": "hunter2"}); err != nil {
			t.Fatal(query, err)
		}
	}
	queries := collectedQueries(t, d, "CALL db.stats.retrieveAllAnonymized('token')")
	for query, anonymous := range want {
		if queries[anonymous] == nil {
			t.Errorf("%s has no text %s", query, anonymous)
		}
	}
	if len(queries) != len(want) || t.Failed() {
		for query := range queries {
			t.Errorf("  collected %s", query)
		}
	}
	if text := fmt.Sprint(queries); strings.Contains(text, "hunter2") {
		t.Errorf("the anonymized queries show a parameter: %s", text)
	}
}
