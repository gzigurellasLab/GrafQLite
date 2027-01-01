package db

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

func TestChangeEventsNameOnlyWhatChanged(t *testing.T) {
	const create = `CREATE (:A {n: 1}), (:B {n: 2}) WITH 1 AS x MATCH (a:A), (b:B) CREATE (a)-[:R]->(b)`
	for statement, want := range map[string]string{
		`MATCH (a:A), (b:B) CREATE (b)-[:S]->(a)`:                           "c r S",
		`MATCH ()-[r:R]->() DELETE r`:                                       "d r R",
		`MATCH ()-[r:R]->() SET r.since = 1`:                                "u r R",
		`MATCH (a:A) DETACH DELETE a`:                                       "d n A, d r R",
		`MATCH (a:A) CREATE (a)-[:S]->(:C)`:                                 "c n C, c r S",
		`MATCH (a:A)-[r]->() SET a.m = 1 DELETE r`:                          "u n A, d r R",
		`MATCH (a:A)-[r]->() DELETE r CREATE (a)-[:R {again: true}]->(a)`:   "c r R, d r R",
		`MATCH (a:A) SET a.n = 1`:                                           "",
		`MATCH (a:A), (b:B) MERGE (a)-[:R]->(b) ON CREATE SET a.m = 1`:      "",
		`MATCH (a:A), (b:B) CREATE (a)-[s:S]->(b) DELETE s`:                 "",
		`MATCH (a:A) CREATE (a)-[s:S]->(x:X) DELETE s, x SET a.m = 'alone'`: "u n A",
	} {
		var got []string
		for _, event := range changesOf(t, capturing(t, "FULL"), create, statement) {
			name := event["type"]
			if event["eventType"] == "n" {
				name = event["labels"].([]any)[0]
			}
			got = append(got, fmt.Sprintf("%s %s %s", event["operation"], event["eventType"], name))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s\n got %s\nwant %s", statement, strings.Join(got, ", "), want)
		}
	}
}

// Whoever applies the events to a copy gets the same graph. Each event has to
// fit to what the copy has.
func TestChangeEventsReplayTheGraph(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	d := capturing(t, "FULL")
	from, err := d.CDCCurrentID()
	must(t, err)
	copy := map[string]any{} // states by kind and element ID
	ends := map[string][2]any{}
	node := func() string { return fmt.Sprintf("{k: %d}", random.IntN(12)) }
	for step := range 400 {
		statement := []string{
			`MERGE (a:A ` + node() + `) SET a.step = ` + fmt.Sprint(step),
			`MATCH (a ` + node() + `), (b ` + node() + `) CREATE (a)-[:R {step: ` + fmt.Sprint(step) + `}]->(b)`,
			`MATCH (a ` + node() + `)-[r]->() DELETE r`,
			`MATCH (a ` + node() + `) DETACH DELETE a`,
			`MATCH (a ` + node() + `)-[r]-(b) SET r.seen = ` + fmt.Sprint(step) + `, b:Seen REMOVE a:Seen`,
			`MATCH (a ` + node() + `)-[r]->(b) CREATE (b)-[:BACK]->(a) DELETE r`,
			`MATCH (a ` + node() + `) SET a = {k: a.k}`,
		}[random.IntN(7)]
		mustQuery(t, d, statement)
		rows, err := d.CDCQuery(from, nil)
		must(t, err)
		for _, row := range rows {
			from = row[0].(string)
			event := row[4].(map[string]any)
			key := fmt.Sprint(event["eventType"], event["elementId"])
			states := event["state"].(map[string]any)
			if known, exists := copy[key]; exists != (event["operation"] != "c") || exists && !reflect.DeepEqual(known, states["before"]) {
				t.Fatalf("%s\nthe copy has %v\nthe event is %v", statement, known, event)
			}
			if copy[key] = states["after"]; event["operation"] == "d" {
				delete(copy, key)
			}
			if event["eventType"] == "r" {
				ends[key] = [2]any{event["start"].(map[string]any)["elementId"], event["end"].(map[string]any)["elementId"]}
			}
		}
	}
	want := map[string]any{}
	for _, row := range rowsOf(t, d, `MATCH (n) RETURN elementId(n), labels(n), properties(n)`) {
		want["n"+row[0].(string)] = state(row[1].([]any), row[2].(map[string]any))
	}
	for _, row := range rowsOf(t, d, `MATCH (a)-[r]->(b) RETURN elementId(r), properties(r), elementId(a), elementId(b)`) {
		key := "r" + row[0].(string)
		want[key] = map[string]any{"properties": row[1]}
		if ends[key] != [2]any{row[2], row[3]} {
			t.Errorf("%s has the ends %v, want %v and %v", key, ends[key], row[2], row[3])
		}
	}
	if !reflect.DeepEqual(copy, want) {
		t.Errorf("the copy is\n%v\nand the graph\n%v", copy, want)
	}
	if len(want) < 5 {
		t.Errorf("only %d elements are left", len(want))
	}
}
