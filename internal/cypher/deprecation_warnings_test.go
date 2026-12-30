package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// deprecationsIn returns the code, offset and message of each warning.
func deprecationsIn(t *testing.T, query, version string) []string {
	t.Helper()
	var found []string
	for _, warning := range DeprecationWarnings(mustParse(t, query), version) {
		status := warning.(map[string]any)
		at := "-"
		if position, ok := status["diagnostic_record"].(map[string]any)["_position"]; ok {
			at = fmt.Sprint(position.(map[string]any)["offset"])
		}
		text, _, _ := strings.Cut(status["status_description"].(string), " and will be removed")
		found = append(found, fmt.Sprint(status["gql_status"], " ", at, " ", strings.TrimPrefix(text, "warn: feature deprecated")))
	}
	return found
}

func TestDeprecatedSyntax(t *testing.T) {
	const scope = " CALL subquery without a variable scope clause is deprecated. Use CALL "
	const routing = " with replacement. dbms.cluster.routing.getRoutingTable is deprecated. It is replaced by dbms.routing.getRoutingTable."
	for query, want := range map[string][]string{
		"MATCH (n) RETURN id(n) AS a, max(ID( n )) AS b":                                            {"01N02 17  without replacement. id is deprecated", "01N02 33  without replacement. id is deprecated"},
		"MATCH (n) WHERE EXISTS { (n) WHERE id(n) = 1 } RETURN n":                                   {"01N02 35  without replacement. id is deprecated"},
		"MATCH (n) RETURN elementId(n) AS id, n.id":                                                 nil,
		"CALL { RETURN 1 AS x } RETURN x":                                                           {"01N00 0 ." + scope + "() { ... }"},
		"CALL { CALL { RETURN 1 AS y } RETURN y AS x } RETURN x":                                    {"01N00 0 ." + scope + "() { ... }", "01N00 7 ." + scope + "() { ... }"},
		"MATCH (n) OPTIONAL CALL { WITH n RETURN 1 AS x } RETURN x":                                 {"01N00 10 ." + scope + "(n) { ... }"},
		"MATCH (n) CALL { WITH * RETURN 1 AS x } RETURN x":                                          {"01N00 10 ." + scope + "(*) { ... }"},
		"MATCH (n) CALL { WITH n RETURN 1 AS x UNION WITH n RETURN 2 AS x } RETURN x":               {"01N00 10 ." + scope + "(n, n) { ... }"},
		"RETURN COLLECT { CALL { RETURN 1 AS x } RETURN x } AS r":                                   {"01N00 17 ." + scope + "() { ... }"},
		"MATCH (n) CALL (n) { RETURN 1 AS x } RETURN x, 'CALL {'":                                   nil,
		"CALL dbms.cluster.routing.getRoutingTable({})":                                             {"01N01 0 " + routing},
		"MATCH (n) OPTIONAL CALL dbms.cluster.routing.getRoutingTable({}) YIELD ttl RETURN ttl":     {"01N01 10 " + routing},
		"CALL () { CALL dbms.cluster.routing.getRoutingTable({}) YIELD ttl RETURN ttl } RETURN ttl": {"01N01 10 " + routing},
		"CALL db.labels()": nil,
		"CREATE TEXT INDEX t FOR (n:A) ON (n.a) OPTIONS {indexProvider: 'text-1.0'}":                        {"01N01 0  with replacement. text-1.0 is deprecated. It is replaced by text-2.0."},
		"EXPLAIN CREATE TEXT INDEX FOR (n:A) ON (n.a) OPTIONS {INDEXPROVIDER: 'Text-1.0', indexConfig: {}}": {"01N01 8  with replacement. text-1.0 is deprecated. It is replaced by text-2.0."},
		"CREATE TEXT INDEX t FOR (n:A) ON (n.a) OPTIONS {indexProvider: 'text-2.0'}":                        nil,
		"CREATE TEXT INDEX t FOR (n:A) ON (n.a) OPTIONS {indexProvider: $p}":                                nil,
		"CREATE INDEX t FOR (n:A) ON (n.a) OPTIONS {indexProvider: 'text-1.0'}":                             nil,
		"MATCH ()-[:A|:B]->() RETURN 1":                                                                     {"01N01 12  with replacement. ':A|:B' is deprecated. It is replaced by ':A|B'."},
		"MATCH ()-[:A|B|:`C d`]->() RETURN 1":                                                               {"01N01 14  with replacement. ':(A|B)|:`C d`' is deprecated. It is replaced by ':A|B|`C d`'."},
		"MATCH ()-[:A|:B|:C|D]->() RETURN 1":                                                                {"01N01 15  with replacement. ':(A|:B|:C)|D' is deprecated. It is replaced by ':A|B|C|D'."},
		"MATCH ()-[:A|:$('B')]->() RETURN 1":                                                                {"01N01 12  with replacement. ':A|:$all(\"B\")' is deprecated. It is replaced by ':A|$all(\"B\")'."},
		"MATCH (n) WHERE (n)-[:A|:B]->() RETURN 1":                                                          {"01N01 23  with replacement. ':A|:B' is deprecated. It is replaced by ':A|B'."},
		"MATCH ()-[:A|B]->() RETURN 1":                                                                      nil,
		"CYPHER planner=idp runtime=INTERPRETED RETURN 1":                                                   {"01N01 -  with replacement. runtime=interpreted is deprecated. It is replaced by runtime=slotted."},
		"CYPHER planner=idp connectComponentsPlanner=greedy RETURN 1":                                       {"01N02 19  without replacement. connectComponentsPlanner is deprecated"},
		"CYPHER eagerAnalyzer=lp runtime=slotted RETURN 1":                                                  nil,
	} {
		if got := deprecationsIn(t, query, "5"); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestDeprecatedSyntaxInCypher25(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH (n) RETURN id(n)":                                                      "01N01 17  with replacement. id is deprecated. It is replaced by elementId or consider using an application-generated id.",
		"CALL { RETURN 1 AS x } RETURN x":                                             "01N00 0 . CALL subquery without a variable scope clause is deprecated. Use CALL () { ... }",
		"MATCH (n) OPTIONAL CALL { WITH n RETURN 1 AS x } RETURN x":                   "01N00 10 . OPTIONAL CALL subquery without a variable scope clause is deprecated. Use OPTIONAL CALL (n) { ... }",
		"MATCH (n) CALL { WITH n RETURN 1 AS x UNION WITH n RETURN 2 AS x } RETURN x": "01N00 10 . CALL subquery without a variable scope clause is deprecated. Use CALL (n) { ... }",
		"CYPHER 25 eagerAnalyzer=lp RETURN 1":                                         "01N02 10  without replacement. eagerAnalyzer is deprecated",
	} {
		if got := deprecationsIn(t, query, "25"); !slices.Equal(got, []string{want}) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
	subquery := DeprecationWarnings(mustParse(t, "CALL { RETURN 1 AS x } RETURN x"), "25")[0].(map[string]any)
	if want := "CALL subquery without a variable scope clause is deprecated. Use CALL () { ... }"; subquery["description"] != want {
		t.Errorf("description %q, want %q", subquery["description"], want)
	}
}

func TestProcedureOutputWarnings(t *testing.T) {
	const warning = "warn: procedure or function execution warning. Execution of the procedure %s() generated the warning " +
		"The field `propertyTypes` will change output format in the next major version."
	nodes, relationships := fmt.Sprintf(warning, "db.schema.nodeTypeProperties"), fmt.Sprintf(warning, "db.schema.relTypeProperties")
	for query, want := range map[string][]string{
		"CALL db.schema.nodeTypeProperties()": {"01N62 0 " + nodes},
		"CALL db.schema.relTypeProperties() YIELD relType CALL db.schema.nodeTypeProperties() YIELD nodeType RETURN 1": {"01N62 0 " + relationships, "01N62 49 " + nodes},
		"CYPHER 25 CALL db.schema.nodeTypeProperties()":                                                                nil,
	} {
		if got := deprecationsIn(t, query, "5"); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
	status := DeprecationWarnings(mustParse(t, "CALL db.schema.nodeTypeProperties()"), "5")[0].(map[string]any)
	if status["neo4j_code"] != "Neo.ClientNotification.Procedure.ProcedureWarning" || status["diagnostic_record"].(map[string]any)["_classification"] != "GENERIC" {
		t.Errorf("got %v", status)
	}
}
