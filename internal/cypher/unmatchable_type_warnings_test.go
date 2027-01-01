package cypher

import (
	"fmt"
	"strings"
	"testing"
)

func TestTypesThatNoRelationshipHasAreReported(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH ()-[r:R1&R2]->() RETURN r":                  "R1&R2 14",
		"MATCH ()-[r:!R1 & R1]->() RETURN r":               "!R1&R1 16",
		"MATCH ()-[r:!(%)]->() RETURN r":                   "!% 12",
		"MATCH ()-[r:%&!%]->() RETURN r":                   "%&!% 13",
		"MATCH ()-[r:(R1&R2)|(R3&R4)]->() RETURN r":        "(R1&R2)|(R3&R4) 19",
		"MATCH ()-[r:((R1&R2))]->() RETURN r":              "R1&R2 16",
		"MATCH ()-[r:R1&R2&R3 {k: 1}]->() RETURN r":        "R1&R2&R3 17",
		"MATCH ()-[r:!(!R1&!`R 2`)&R3]->() RETURN r":       "!(!R1&!`R 2`)&R3 25",
		"MATCH ()-[:A&B]->()-[:C&D]->() RETURN 1":          "A&B 12, C&D 23",
		"MATCH (n) WHERE (n)-[:A&B]->() RETURN 1":          "A&B 23",
		"RETURN COUNT { MATCH ()-[:A&B]->() }":             "A&B 27",
		"CYPHER 25 MATCH ()-[r IS A&B]->() RETURN r":       "A&B 26",
		"MATCH ()-[r:!%|R1]->() RETURN r":                  "",
		"MATCH ()-[r:R1&R1]->() RETURN r":                  "",
		"MATCH ()-[r:!R1&!R2]->() RETURN r":                "",
		"MATCH ()-[r:(R1|R2)&R1]->() RETURN r":             "",
		"MATCH ()-[r]->() WHERE r:R1&R2 RETURN r":          "",
		"MATCH (n:A&B) RETURN n":                           "",
		"CYPHER 25 MATCH ()-[r:$('R1')&R2]->() RETURN r":   "",
		"CYPHER 25 MATCH ()-[r:$all([])&A&B]->() RETURN r": "",
	} {
		var got []string
		for _, warning := range UnmatchableTypeWarnings(mustParse(t, query)) {
			status := warning.(map[string]any)
			text := status["status_description"].(string)
			text = text[strings.Index(text, "'")+1 : strings.LastIndex(text, "'")]
			if status["gql_status"] != "01N61" || !strings.Contains(status["description"].(string), "(`"+text+"` can never") {
				t.Errorf("%s: got %v", query, status)
			}
			got = append(got, text+" "+fmt.Sprint(status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)["offset"]))
		}
		if text := strings.Join(got, ", "); text != want {
			t.Errorf("%s: got %q, want %q", query, text, want)
		}
	}
}
