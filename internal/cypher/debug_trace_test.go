package cypher

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The graph, the queries and the results are those of the Cypher manual of
// Neo4j 2026.12, which begins with another scan.
func friends(t *testing.T) *graph.Graph {
	t.Helper()
	startWith(t, debuggerSetting+"=true")
	g := graph.New()
	run(t, g, `CREATE (alice:Person {name: 'Alice', age: 38}), (bob:Person {name: 'Bob', age: 25}),
		(carol:Person {name: 'Carol', age: 51}), (dave:Person {name: 'Dave'}), (erin:Person {name: 'Erin', age: 33}),
		(alice)-[:KNOWS]->(bob), (alice)-[:KNOWS]->(carol), (alice)-[:KNOWS]->(dave),
		(bob)-[:KNOWS]->(carol), (bob)-[:KNOWS]->(erin), (carol)-[:KNOWS]->(dave)`)
	return g
}

const friendsQuery = `MATCH (p:Person)-[:KNOWS]->(f:Person)
	WITH p.name AS name, f.age AS age
	WHERE age > $minAge
	RETURN name, count(*) AS friends`

// traced returns the events of debug.trace, without the ids of the query.
func traced(t *testing.T, g *graph.Graph, arguments string, params Params) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, values := range runP(t, g, "CALL debug.trace("+arguments+") YIELD event RETURN event", params).RawRows {
		event := values[0].(map[string]any)
		delete(event, "queryId")
		events = append(events, event)
	}
	return events
}

func eventTexts(events []map[string]any) string {
	texts := make([]string, len(events))
	for index, event := range events {
		texts[index] = OptionValueText(event)
	}
	return strings.Join(texts, "\n")
}

func TestTraceShowsThePlan(t *testing.T) {
	events := traced(t, friends(t), "$query, {minAge: 30}, {limit: 0}", Params{"query": friendsQuery})
	if len(events) != 2 || events[0]["type"] != "Plan" {
		t.Fatalf("events:\n%s", eventTexts(events))
	}
	var operators []string
	for _, operator := range events[0]["operators"].([]any) {
		operator := operator.(map[string]any)
		operators = append(operators, fmt.Sprint(operator["id"], " ", operator["name"], " ", operator["details"], " ", operator["variables"]))
	}
	want := []string{
		"0 ProduceResults name, friends [name friends]",
		"1 EagerAggregation name, count(*) AS friends [name friends]",
		"2 Filter age > $minAge [name age]",
		"3 Projection p.name AS name, f.age AS age [name age]",
		"4 Filter f:Person [p f]",
		"5 Expand(All) (p)-[:KNOWS]->(f) []",
		"6 NodeByLabelScan p:Person []",
	}
	if !slices.Equal(operators, want) {
		t.Errorf("operators:\n%s", strings.Join(operators, "\n"))
	}
	if got := OptionValueText(events[1]); got != `{errors: 0, resultRows: 0, rows: 0, stopReason: "limit", type: "EndOfStream", undefined: 0}` {
		t.Errorf("end: %s", got)
	}
}

func TestTraceShowsTheRowsThatAFilterDrops(t *testing.T) {
	events := traced(t, friends(t), `$query, {minAge: 30}, {
		operators: [{id: 3, where: 'age IS NULL OR age <= $minAge'}], variables: ['name', 'age'], params: {minAge: 30}
	}, {plan: false, resultRows: 10}`, Params{"query": friendsQuery})
	want := `{cachedProperties: {}, filterVersion: 1, operatorId: 3, rowNumber: 0, type: "RowData", variables: {age: 25, name: "Alice"}}
{cachedProperties: {}, filterVersion: 1, operatorId: 3, rowNumber: 2, type: "RowData", variables: {age: <null>, name: "Alice"}}
{cachedProperties: {}, filterVersion: 1, operatorId: 3, rowNumber: 5, type: "RowData", variables: {age: <null>, name: "Carol"}}
{row: {friends: 1, name: "Alice"}, type: "Result"}
{row: {friends: 2, name: "Bob"}, type: "Result"}
{errors: 0, resultRows: 2, rows: 3, stopReason: "completed", type: "EndOfStream", undefined: 0}`
	if got := eventTexts(events); got != want {
		t.Errorf("events:\n%s", got)
	}
}

// Each operator shows its rows, and the result is that of the query.
func TestTraceOfManyQueries(t *testing.T) {
	g := friends(t)
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "ages", Label: "Person", EntityType: "NODE", Properties: []string{"age"}, Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	for _, query := range []string{
		"MATCH (n:Person) RETURN n.name AS name ORDER BY name DESC SKIP 1 LIMIT 2",
		"MATCH (n:Person) WHERE n.age > 30 RETURN n.name AS name ORDER BY n.age",
		"MATCH (n:Person) WHERE n.age > 30 AND n.name <> 'Bob' RETURN count(n) AS number",
		"MATCH (a:Person)-->(b)-->(c) WHERE a.age > c.age RETURN a.name, b.name, c.name ORDER BY a.name, b.name, c.name",
		"MATCH (a:Person), (b:Person) WHERE a.age < b.age RETURN count(*) AS pairs",
		"MATCH (a:Person) MATCH (a)-->(b) RETURN a.name AS a, collect(b.name) AS friends ORDER BY a",
		"MATCH (a:Person) OPTIONAL MATCH (a)-->(b) WHERE b.age > 40 RETURN a.name AS a, b.name AS b ORDER BY a",
		"MATCH (a:Person) WITH DISTINCT a.age > 30 AS old WHERE old IS NOT NULL RETURN old ORDER BY old",
		"MATCH (a:Person) WITH a ORDER BY a.age LIMIT 3 WHERE a.name STARTS WITH 'A' OR a.age > 30 RETURN a.name ORDER BY a.name",
		"MATCH (a:Person) WHERE EXISTS { (a)-->({name: 'Dave'}) } RETURN a.name ORDER BY a.name",
		"MATCH p = (a {name: 'Alice'})-[*1..2]->(b) RETURN length(p) AS length, b.name ORDER BY length, b.name",
		"UNWIND range(1, 5) AS x WITH x WHERE x % 2 = 1 RETURN sum(x) AS sum",
		"UNWIND [1, 2] AS x RETURN x UNION UNWIND [2, 3] AS x RETURN x",
		"CALL db.labels() YIELD label RETURN label",
		"CYPHER 25 UNWIND [1, 2, 3] AS x RETURN x AS y NEXT FILTER y > 1 RETURN y * 2 AS z",
		"CYPHER 25 MATCH (a:Person) CALL (a) { MATCH (a)-->(b) RETURN count(b) AS n } RETURN a.name, n ORDER BY a.name",
		"CYPHER 25 MATCH (a:Person) LET half = a.age / 2 FILTER half > 15 RETURN a.name, half ORDER BY half",
		"MATCH (n:Person) RETURN count(n) AS number",
		"MATCH ()-[r:KNOWS]->() RETURN count(r) AS number",
		"RETURN 1 AS one, $p AS p",
	} {
		want := runP(t, g, query, Params{"p": "x"})
		events := traced(t, g, "$query, {p: 'x'}, {limit: 1000}, {resultRows: 100}", Params{"query": query})
		rows := map[any]int{}
		var result [][]any
		for _, event := range events[1:] {
			switch event["type"] {
			case "RowData":
				rows[event["operatorId"]]++
			case "Result":
				values := make([]any, len(want.Columns))
				for index, column := range want.Columns {
					values[index] = event["row"].(map[string]any)[column]
				}
				result = append(result, values)
			}
		}
		if got := fmt.Sprint(result); got != fmt.Sprint(want.WireRows()) {
			t.Errorf("%s\nresult %s\nwant   %v", query, got, want.WireRows())
		}
		if end := events[len(events)-1]; end["stopReason"] != "completed" {
			t.Errorf("%s: %v", query, end)
		}
		for _, operator := range events[0]["operators"].([]any) {
			operator := operator.(map[string]any)
			if operator["name"] == "ProduceResults" && !strings.Contains(query, "UNION") && rows[operator["id"]] != len(want.WireRows()) {
				t.Errorf("%s: %d rows of ProduceResults, want %d", query, rows[operator["id"]], len(want.WireRows()))
			}
		}
	}
}

func TestTraceStopsAtItsLimit(t *testing.T) {
	g := friends(t)
	query := Params{"query": "UNWIND range(1, 1000) AS x RETURN x"}
	if events := traced(t, g, "$query, {}, {operators: [1]}, {plan: false}", query); len(events) != 101 || events[100]["stopReason"] != "limit" {
		t.Errorf("%d events, %v", len(events), events[len(events)-1])
	}
	got := eventTexts(traced(t, g, "$query, {}, {operators: [{id: 1, from: 3, to: 9, where: 'debug.rowNumber() % 2 = 1 AND x < 9'}]}, {plan: false}", query))
	want := `{cachedProperties: {}, filterVersion: 1, operatorId: 1, rowNumber: 3, type: "RowData", variables: {x: 4}}
{cachedProperties: {}, filterVersion: 1, operatorId: 1, rowNumber: 5, type: "RowData", variables: {x: 6}}
{cachedProperties: {}, filterVersion: 1, operatorId: 1, rowNumber: 7, type: "RowData", variables: {x: 8}}
{errors: 0, resultRows: 0, rows: 3, stopReason: "completed", type: "EndOfStream", undefined: 0}`
	if got != want {
		t.Errorf("events:\n%s", got)
	}
}

func TestTraceOfAQueryThatFails(t *testing.T) {
	events := traced(t, friends(t), "'UNWIND [2, 1, 0] AS x RETURN 10 / x AS y', {}, {variables: ['x']}, {plan: false}", nil)
	end := events[len(events)-1]
	if len(events) != 4 || end["stopReason"] != "failed" || end["error"] != "/ by zero" {
		t.Errorf("events:\n%s", eventTexts(events))
	}
}

func TestTraceReadsEntitiesIfAsked(t *testing.T) {
	g := friends(t)
	for populate, want := range map[string]string{
		"none": "[] map[]", "structure": "[Person] map[]", "properties": "[Person] map[age:38 name:Alice]",
	} {
		events := traced(t, g, "\"MATCH (n {name: 'Alice'}) RETURN n\", {}, {operators: [0]}, {plan: false, populateEntities: $populate}", Params{"populate": populate})
		node, ok := events[0]["variables"].(map[string]any)["n"].(*graph.Node)
		if !ok || fmt.Sprint(node.Labels, " ", node.Props) != want {
			t.Errorf("%s: %v", populate, events[0])
		}
	}
}

func TestWrongTraces(t *testing.T) {
	g := friends(t)
	for arguments, want := range map[string]string{
		"'CREATE (n) RETURN n'":                                                      "only read queries",
		"'MATCH (n) FINISH'":                                                         "only read queries",
		"'EXPLAIN RETURN 1'":                                                         "EXPLAIN",
		"'PROFILE RETURN 1'":                                                         "PROFILE",
		"'CREATE INDEX FOR (n:A) ON (n.a)'":                                          "only read queries",
		"'RETURN 1 AS x', {}, {operators: [7]}":                                      "operator 7",
		"'RETURN 1 AS x', {}, {variables: ['y']}":                                    "variable `y`",
		"'RETURN 1 AS x', {}, {nope: 1}":                                             "nope",
		"'RETURN 1 AS x', {}, {limit: -1}":                                           "limit",
		"'RETURN 1 AS x', {}, {}, {nope: 1}":                                         "nope",
		"'RETURN 1 AS x', {}, {}, {resultRows: 'a'}":                                 "resultRows",
		"'RETURN 1 AS x', {}, {}, {populateEntities: 1}":                             "populateEntities",
		"'RETURN 1 AS x', {}, {operators: [{where: ''}]}":                            "id",
		"'RETURN 1 AS x', {}, {operators: [{id: 0, where: 'y = 1'}]}":                "y",
		"'RETURN 1 AS x', {}, {operators: [{id: 0, where: 'x = $z'}]}":               "z",
		"'RETURN 1 AS x', {}, {operators: [{id: 0, where: 'x = '}]}":                 "predicate",
		"'RETURN 1 AS x', {}, {operators: [{id: 0, where: 'EXISTS { MATCH (n) }'}]}": "database",
		"'MATCH (a)-->(b) RETURN a', {}, {operators: [2]}":                           "operator 2",
		"'RETURN $x AS x'":                                                           "x",
	} {
		_, err := ExecParams(g, mustParse(t, "CALL debug.trace("+arguments+") YIELD event RETURN event"), nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", arguments, err)
		}
	}
}

func TestDebuggerIsOffByDefault(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, "CALL debug.trace('RETURN 1') YIELD event RETURN event")); err == nil || errors.As(err, new(*ArgumentError)) {
		t.Errorf("error %v", err)
	}
	visible := func() bool {
		return slices.ContainsFunc(RegisteredProceduresForCypherVersion("25"), func(p Procedure) bool { return p.Name == "debug.trace" })
	}
	if visible() {
		t.Error("the procedure is listed")
	}
	startWith(t, debuggerSetting+"=true")
	if !visible() {
		t.Error("the procedure is not listed")
	}
}

func TestDebuggerHelp(t *testing.T) {
	g := friends(t)
	if got := len(run(t, g, "CALL debug.help() YIELD topic, text WHERE text <> '' RETURN topic").Rows); got != len(debuggerHelp) {
		t.Errorf("%d topics", got)
	}
	overview := run(t, g, "CALL debug.help('overview') YIELD title, text RETURN title, text").Rows
	if len(overview) != 1 || overview[0][0] != "Cypher Debugger" {
		t.Fatalf("overview: %v", overview)
	}
	for _, topic := range debuggerHelp {
		if !strings.Contains(overview[0][1].(string), "`"+topic[0]+"`") {
			t.Errorf("the overview does not name %s", topic[0])
		}
	}
	if err := runErr(t, g, "CALL debug.help('nope') YIELD text RETURN text"); err == nil || !strings.Contains(err.Error(), "`nope`") {
		t.Errorf("unknown topic: %v", err)
	}
}

func TestTraceStaysInItsDatabase(t *testing.T) {
	g := friends(t)
	for _, query := range []string{
		"USE other MATCH (n) RETURN n", "MATCH (n) CALL { USE other MATCH (m) RETURN m } RETURN n",
		"RETURN 1 AS x UNION USE other RETURN 2 AS x", "CYPHER 25 RETURN 1 AS x NEXT USE other RETURN x",
		"RETURN EXISTS { USE other MATCH (n) } AS x", "CYPHER 25 WHEN true THEN { USE other RETURN 1 AS x }",
	} {
		_, err := ExecParams(g, mustParse(t, "CALL debug.trace($query) YIELD event RETURN event"), Params{"query": query})
		if err == nil || !strings.Contains(err.Error(), "USE cannot be traced") {
			t.Errorf("%s: %v", query, err)
		}
	}
}
