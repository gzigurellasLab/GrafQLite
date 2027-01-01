package queryapi

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

var updates = []string{
	"containsUpdates", "nodesCreated", "nodesDeleted", "propertiesSet", "relationshipsCreated", "relationshipsDeleted", "labelsAdded", "labelsRemoved",
	"indexesAdded", "indexesRemoved", "constraintsAdded", "constraintsRemoved", "containsSystemUpdates", "systemUpdates",
}

// countersOf returns the counters with the given values.
func countersOf(changed map[string]string) string {
	fields := make([]string, len(updates))
	for i, name := range updates {
		value := "0"
		if strings.HasPrefix(name, "contains") {
			value = "false"
		}
		if changed[name] != "" {
			value = changed[name]
		}
		fields[i] = `"` + name + `":` + value
	}
	return `"counters":{` + strings.Join(fields, ",") + "}"
}

func TestCounters(t *testing.T) {
	api := newTestAPI(t)
	for _, test := range []struct {
		database, query, kind string
		changed               map[string]string
	}{
		{"neo4j", "CREATE (a:A {x: 1})-[:R]->(:A) SET a.y = 2 REMOVE a.x", "w", map[string]string{
			"containsUpdates": "true", "nodesCreated": "2", "propertiesSet": "3", "relationshipsCreated": "1", "labelsAdded": "2"}},
		{"neo4j", "MATCH (n:A) DETACH DELETE n", "w", map[string]string{"containsUpdates": "true", "nodesDeleted": "2", "relationshipsDeleted": "1"}},
		{"neo4j", "CREATE INDEX i FOR (n:A) ON (n.i)", "s", map[string]string{"containsUpdates": "true", "indexesAdded": "1"}},
		{"system", "CREATE USER u SET PASSWORD 'password'", "s", map[string]string{"containsSystemUpdates": "true", "systemUpdates": "1"}},
		{"neo4j", "MATCH (n) WHERE false SET n.x = 1", "w", nil},
	} {
		body := strings.TrimSuffix(statement(test.query), "}") + `,"includeCounters":true}`
		got := api.ask("POST", "/db/"+test.database+"/query/v2", body)
		api.want(test.query, got, 202, `{"data":{"fields":[],"values":[]},`+countersOf(test.changed)+`,"queryType":"`+test.kind+`","bookmarks":["B"]}`)
	}
	path := api.begin(`{"statement":"RETURN 1","includeCounters":"true"}`)
	if got := api.ask("POST", path, `{"statement":"RETURN 1 AS x","includeCounters":true}`); got.body != `{"data":{"fields":["x"],"values":[[1]]},`+countersOf(nil)+`,"queryType":"r",`+opened {
		t.Errorf("transaction: %s", got.body)
	}
	api.want("wrong", api.query(`{"statement":"RETURN 1","includeCounters":"x"}`), 400, errorBody(invalid, "Bad Request"))
}

// Numbers are texts too.
func TestStatementIsANumber(t *testing.T) {
	api := newTestAPI(t)
	if got := api.query(`{"statement":5}`); got.status != 400 || !strings.Contains(got.body, "SyntaxError") {
		t.Errorf("%d %s", got.status, got.body)
	}
	api.want("list", api.query(`{"statement":["RETURN 1"]}`), 400, errorBody(invalid, "Bad Request"))
}

func TestNotifications(t *testing.T) {
	api := newTestAPI(t)
	ask := func(filter string) answer {
		return api.query(`{"statement":"MATCH (n:NoSuch), (m) RETURN n LIMIT 1","notificationsFilter":` + filter + `}`)
	}
	none := `{"data":{"fields":["n"],"values":[]},"queryType":"r","bookmarks":["B"]}`
	label := `{"code":"Neo.ClientNotification.Statement.UnknownLabelWarning","description":"One of the labels in your query is not available in the database, make sure you didn't misspell it or that the label is available when you run this statement in your application (the missing label name is: NoSuch)",` +
		`"severity":"WARNING","title":"The provided label is not in the database.","position":{"offset":9,"line":1,"column":10},"category":"UNRECOGNIZED"}`
	with := func(list string) string {
		return strings.Replace(none, `,"queryType"`, `,"notifications":[`+list+`],"queryType"`, 1)
	}
	all := ask("{}")
	if !strings.Contains(all.body, `"notifications":[`+label+`,{"code":"Neo.ClientNotification.Statement.CartesianProduct"`) || !strings.Contains(all.body, `"severity":"INFORMATION"`) {
		t.Errorf("all: %s", all.body)
	}
	api.want("minimum", ask(`{"minimumSeverityLevel":"WARNING"}`), 202, with(label))
	api.want("category", ask(`{"disabledCategories":["PERFORMANCE"]}`), 202, with(label))
	api.want("categories", ask(`{"disabledCategories":["PERFORMANCE","UNRECOGNIZED"]}`), 202, none)
	api.want("off", ask(`{"minimumSeverityLevel":"OFF"}`), 202, none)
	for _, wrong := range []string{`{"minimumSeverityLevel":"warning"}`, `{"disabledCategories":["x"]}`, `{"other":1}`, `"OFF"`} {
		api.want(wrong, ask(wrong), 400, errorBody(invalid, "Bad Request"))
	}
}

func TestPlans(t *testing.T) {
	api := newTestAPI(t)
	type plan struct {
		OperatorType      string
		Arguments         map[string]any
		Identifiers       []string
		DbHits, Records   *int64
		PageCacheHitRatio *float64
		HasPageCacheStats *bool
		Children          []plan
	}
	var got struct{ QueryPlan, ProfiledQueryPlan *plan }
	read := func(answer answer) {
		t.Helper()
		got.QueryPlan, got.ProfiledQueryPlan = nil, nil
		if err := json.Unmarshal([]byte(answer.body), &got); err != nil {
			t.Fatalf("%v: %s", err, answer.body)
		}
	}
	read(api.query(statement("EXPLAIN MATCH (n:A) RETURN n")))
	if p := got.QueryPlan; p == nil || got.ProfiledQueryPlan != nil || p.OperatorType != "ProduceResults@neo4j" || p.Arguments["Details"] != "n" || len(p.Identifiers) != 1 || p.Records != nil ||
		len(p.Children) != 1 || p.Children[0].OperatorType != "NodeByLabelScan@neo4j" || p.Children[0].Children == nil {
		t.Errorf("EXPLAIN: %+v", p)
	}
	read(api.query(statement("PROFILE MATCH (n:A) RETURN n")))
	if p := got.ProfiledQueryPlan; p == nil || got.QueryPlan != nil || p.Records == nil || p.DbHits == nil || p.PageCacheHitRatio == nil || p.HasPageCacheStats == nil || len(p.Children) != 1 {
		t.Errorf("PROFILE: %+v", p)
	}
	typed := api.query(statement("EXPLAIN RETURN 1"), "Accept: "+typedJSON).body
	if !regexp.MustCompile(`"queryPlan":\{"operatorType":"ProduceResults@neo4j","arguments":\{.*"planner":\{"\$type":"String","_value":"COST"\}.*\},"identifiers":\[`).MatchString(typed) {
		t.Errorf("with types: %s", typed)
	}
}
