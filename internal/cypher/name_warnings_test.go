package cypher

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// onlyNames is a database that has the label NtA, the relationship type NtR
// and the property x.
type onlyNames struct{}

func (onlyNames) HasLabel(name string) bool            { return name == "NtA" }
func (onlyNames) HasRelationshipType(name string) bool { return name == "NtR" }
func (onlyNames) HasPropertyKey(name string) bool      { return name == "x" }

// unknownNamesIn lists the warnings as "kind name offset".
func unknownNamesIn(t *testing.T, query string) []string {
	t.Helper()
	parsed := mustParse(t, query)
	warnings := UnknownNameWarnings(parsed, "5", onlyNames{}, "db")
	found := make([]string, len(warnings))
	for index, warning := range warnings {
		status := warning.(map[string]any)
		description := status["status_description"].(string)
		kind := map[any]string{"01N50": "label", "01N51": "type", "01N52": "property"}[status["gql_status"]]
		position := status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)
		found[index] = fmt.Sprint(kind, " ", strings.Split(description, "`")[1], " ", position["offset"])
	}
	return found
}

func TestUnknownNamesInQueries(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH (n:NtA)-[:NtR]->() RETURN n.x":                                      nil,
		"MATCH (n:Missing) RETURN n":                                               {"label Missing 9"},
		"MATCH (n:NtA|Missing) RETURN n":                                           {"label Missing 13"},
		"MATCH (n:!Missing) RETURN count(n)":                                       {"label Missing 10"},
		"MATCH (n:Missing:Missing2) RETURN n":                                      {"label Missing 9", "label Missing2 17"},
		"MATCH (n IS Missing) RETURN n":                                            {"label Missing 12"},
		"MATCH (n:$('Missing')) RETURN n":                                          nil,
		"MATCH (n:NtA) WHERE n:Missing RETURN n":                                   {"label Missing 22"},
		"MATCH (n:NtA) WHERE n IS Missing RETURN n":                                {"label Missing 25"},
		"MATCH (n:NtA) WITH n AS q WHERE q:Missing RETURN q":                       {"label Missing 34"},
		"MATCH (n:NtA) RETURN n:Missing|Missing2":                                  {"label Missing 23", "label Missing2 31"},
		"RETURN EXISTS { (:Missing) }":                                             {"label Missing 18"},
		"MATCH ()-[r:Missing|NtR]->() RETURN r":                                    {"type Missing 12"},
		"MATCH ()-[r:`Missing T`]->() RETURN r":                                    {"type Missing T 12"},
		"MATCH ()-[r:Missing*1..2]->() RETURN r":                                   {"type Missing 12"},
		"MATCH ()-[r IS Missing]->() RETURN r":                                     {"type Missing 15"},
		"MATCH ()-[r]->() WHERE r:Missing RETURN r":                                {"type Missing 25"},
		"MATCH p=()-->() UNWIND relationships(p) AS q RETURN q:Missing":            {"type Missing 54"},
		"MATCH (n:NtA) WHERE (n)-[:Missing]->(:Missing) RETURN 1":                  {"type Missing 26", "label Missing 38"},
		"WITH $m AS q RETURN q:Missing":                                            nil,
		"MATCH (n:NtA) RETURN n.nope":                                              {"property nope 23"},
		"MATCH (n:NtA) RETURN (n).nope":                                            {"property nope 25"},
		"MATCH (n:NtA {nope: 1}) RETURN n":                                         {"property nope 14"},
		"MATCH ()-[r:NtR {nope: 1}]->() RETURN r":                                  {"property nope 17"},
		"MATCH (n:NtA) RETURN n['nope']":                                           {"property nope 23"},
		"MATCH (n:NtA) RETURN n[('nope')]":                                         {"property nope 24"},
		"MATCH (n:NtA) RETURN n {.x, .nope}":                                       {"property nope 29"},
		"MATCH (n:NtA) RETURN n {a: n.nope, .*}":                                   {"property nope 29"},
		"MATCH (n:NtA) WITH collect(n) AS c RETURN c[0].nope":                      {"property nope 47"},
		"MATCH ()-[r]->() RETURN startNode(r).nope":                                {"property nope 37"},
		"MATCH (n:NtA) RETURN [z IN collect(n) | z.nope]":                          {"property nope 42"},
		"MATCH (n:NtA) RETURN 1 + n.nope, -n.nope, n.nope IS NULL":                 {"property nope 27", "property nope 36", "property nope 44"},
		"MATCH (n:NtA) RETURN n.x AS a ORDER BY n.nope":                            {"property nope 41"},
		"MATCH (n:NtA) UNWIND n.nope AS x RETURN x":                                {"property nope 23"},
		"MATCH (n:NtA) CALL (n) { RETURN n.nope AS z } RETURN z":                   {"property nope 34"},
		"MATCH (n:NtA) WHERE EXISTS { (n)-->(m) WHERE m.nope = 1 } RETURN n":       {"property nope 47"},
		"MATCH (n:NtA) RETURN [(n)-[:Missing]->(m:Missing2) | m.nope]":             {"type Missing 28", "label Missing2 41", "property nope 55"},
		"MATCH ((a:NtA)-->(b) WHERE a.nope = b.x){1,2} RETURN [z IN a | z.nope]":   {"property nope 29", "property nope 65"},
		"MATCH (n:NtA) RETURN n.x AS a UNION MATCH (n:Missing) RETURN n.nope AS a": {"label Missing 45", "property nope 63"},
		"RETURN {a: 1}.nope":                                                       nil,
		"UNWIND [{a: 1}] AS row RETURN row.nope":                                   nil,
		"MATCH (n:NtA) RETURN properties(n).nope":                                  nil,
		"RETURN date().year":                                                       nil,
		// A query that writes can create the names.
		"MATCH (n:Missing) SET n.x = 1":                        nil,
		"MATCH (n:Missing) DETACH DELETE n":                    nil,
		"MERGE (n:NtA) WITH n MATCH (m:Missing) RETURN m.nope": nil,
		"EXPLAIN MATCH (n:Missing) RETURN n":                   {"label Missing 17"},
	} {
		if got := unknownNamesIn(t, query); len(got)+len(want) != 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestUnknownNamePositionsCountUTF16Units(t *testing.T) {
	warnings := UnknownNameWarnings(mustParse(t, "MATCH (n:NtA)\n  WHERE '𝄞' = n.nope RETURN n"), "5", onlyNames{}, "db")
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want one", warnings)
	}
	record := warnings[0].(map[string]any)["diagnostic_record"].(map[string]any)
	want := map[string]any{"offset": int64(31), "line": int64(2), "column": int64(18)}
	if !reflect.DeepEqual(record["_position"], want) {
		t.Fatalf("position = %v, want %v", record["_position"], want)
	}
}

func TestUnknownNameMessages(t *testing.T) {
	const text = " in your query is not available in the database, make sure you didn't misspell it or that the label is available " +
		"when you run this statement in your application (the missing "
	warnings := UnknownNameWarnings(mustParse(t, "MATCH (n:L)-[:T]->() RETURN n.p"), "5", onlyNames{}, "db")
	want := [][]string{
		{"01N50", "Neo.ClientNotification.Statement.UnknownLabelWarning", "The provided label is not in the database.",
			"One of the labels" + text + "label name is: L)",
			"warn: label does not exist. The label `L` does not exist. Verify that the spelling is correct."},
		{"01N51", "Neo.ClientNotification.Statement.UnknownRelationshipTypeWarning", "The provided relationship type is not in the database.",
			"One of the relationship types" + text + "relationship type is: T)",
			"warn: relationship type does not exist. The relationship type `T` does not exist. Verify that the spelling is correct."},
		{"01N52", "Neo.ClientNotification.Statement.UnknownPropertyKeyWarning", "The provided property key is not in the database",
			"One of the property names" + text + "property name is: p)",
			"warn: property key does not exist. The property `p` does not exist. Verify that the spelling is correct."},
	}
	var got [][]string
	for _, warning := range warnings {
		status := warning.(map[string]any)
		var fields []string
		for _, key := range []string{"gql_status", "neo4j_code", "title", "description", "status_description"} {
			fields = append(fields, status[key].(string))
		}
		got = append(got, fields)
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("messages = %q\nwant %q", got, want)
	}
}

func TestNotificationPositionCountsUTF16Units(t *testing.T) {
	query := "RETURN '𝄞',\n '€' AS x"
	got := NotificationPosition(query, len("RETURN '𝄞',\n '€'"))
	want := map[string]any{"offset": int64(17), "line": int64(2), "column": int64(5)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("position = %v, want %v", got, want)
	}
}

// The names of a part that runs on another graph are not those of the database.
func TestNoNameWarningsForOtherGraphs(t *testing.T) {
	for query, want := range map[string]int{
		"USE db MATCH (n:Nope) RETURN n":                                                                    1,
		"USE db MATCH (n:Nope) RETURN n.a UNION USE other MATCH (n:Gone) RETURN n.a":                        2,
		"MATCH (n:Nope) RETURN count(*) AS c UNION USE db MATCH (n:Gone) RETURN count(*) AS c":              2,
		"MATCH (n:Nope) RETURN count(*) AS c UNION USE other MATCH (n:Gone) RETURN count(*) AS c":           1,
		"CALL { USE other MATCH (n:Gone) RETURN n.b AS b } RETURN b":                                        0,
		"CALL { USE db MATCH (n:Nope) RETURN n.b AS b } RETURN b":                                           2,
		"CALL { USE graph.byName('db') MATCH (n:Gone) RETURN 1 AS b } RETURN b":                             0,
		"CALL { USE other CALL { USE db MATCH (n:Nope) RETURN 1 AS a } RETURN a } RETURN a":                 1,
		"MATCH (n:Nope) CALL { USE other MATCH (n:Gone) RETURN 1 AS b } MATCH (m:Nada) RETURN b":            2,
		"RETURN EXISTS { USE other MATCH (n:Gone) }":                                                        0,
		"CYPHER 25 WHEN true THEN USE other MATCH (n:Gone) RETURN 1 AS a ELSE MATCH (n:Nope) RETURN 1 AS a": 1,
	} {
		if got := UnknownNameWarnings(mustParse(t, query), "5", onlyNames{}, "db"); len(got) != want {
			t.Errorf("%s: %d warnings, want %d", query, len(got), want)
		}
	}
}
