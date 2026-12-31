package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRepeatedRelationshipWarnings(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH (a)-[r]-(b)-[r]-(c) RETURN a":                                    {"21 r (a)-[r]-(b)-[r]-(c)"},
		"MATCH (a)-[r]-(b), (c)<-[ r:K ]-(d) RETURN a":                          {"21 r (a)-[r]-(b), (c)<-[r:K]-(d)"},
		"MATCH p = (a)-[r:K|L {x:1}]->(b)<-[r]-(c)-[r]-() RETURN a":             {"25 r p = (a)-[r:K|L {x: 1}]->(b)<-[r]-(c)-[r]-()"},
		"MATCH (a)-[r]-(b)-[s]-(c)-[s]-(d)-[r]-(e) RETURN a":                    {"21 r (a)-[r]-(b)-[s]-(c)-[s]-(d)-[r]-(e)", "29 s (a)-[r]-(b)-[s]-(c)-[s]-(d)-[r]-(e)"},
		"MATCH (a)-[r*1..2]-(b)-[r*1..2]-(c) RETURN a":                          {"21 r* (a)-[r*1..2]-(b)-[r*1..2]-(c)"},
		"MATCH ((a)-[r]-(b)-[r]-(c)){1,2} RETURN a":                             {"22 r ((a)-[r]-(b)-[r]-(c)){1, 2}"},
		"MATCH ANY SHORTEST (a)-[r]-(b)-[r]-(c) RETURN a":                       {"34 r SHORTEST 1 PATHS (a)-[r]-(b)-[r]-(c)"},
		"MATCH p = SHORTEST 2 GROUPS (a)-[r]-(b)-[r]-(c) RETURN a":              {"43 r p = SHORTEST 2 PATH GROUPS (a)-[r]-(b)-[r]-(c)"},
		"MATCH ALL SHORTEST PATHS (a)-[r]-(b)-[r]-(c) RETURN a":                 {"40 r ALL SHORTEST PATHS (a)-[r]-(b)-[r]-(c)"},
		"MATCH ALL PATHS (a)-[r]-(b)-[r]-(c) RETURN a":                          {"31 r (a)-[r]-(b)-[r]-(c)"},
		"MATCH ANY 3 TRAIL PATHS (a)-[r]-(b)-[r]-(c) RETURN a":                  {"39 r ANY 3 TRAIL PATHS (a)-[r]-(b)-[r]-(c)"},
		"MATCH TRAIL (a)-[r]-(b)-[r WHERE r.x = 1]-(c) RETURN a":                {"27 r TRAIL (a)-[r]-(b)-[r WHERE r.x = 1]-(c)"},
		"MATCH (a)-[r]-(b) MATCH (a)-[r]-(d)-[r]-(e) RETURN a":                  {"39 r (a)-[r]-(d)-[r]-(e)"},
		"MATCH (a) RETURN [(a)-[r]-(b)-[r]-(c) | 1] AS x":                       {"33 r (a)-[r]-(b)-[r]-(c)"},
		"MATCH (a) WHERE EXISTS { (a)-[r]-(b)-[r]-(c) } RETURN a":               {"40 r (a)-[r]-(b)-[r]-(c)"},
		"MATCH (a) WHERE COUNT { MATCH (a)-[r]-(b)-[r]-(c) } > 1 RETURN a":      {"45 r (a)-[r]-(b)-[r]-(c)"},
		"MATCH (a)-[r]-(b) WHERE (a)-[r]-()-[r]-() RETURN a":                    {"39 r (a)-[r]-()-[r]-()"},
		"MATCH (a)-[r]-(b)-[r]-(c) WHERE EXISTS { (a)-[s]-()-[s]-() } RETURN a": {"21 r (a)-[r]-(b)-[r]-(c)", "56 s (a)-[s]-()-[s]-()"},
		"MATCH REPEATABLE ELEMENTS (a)-[r]-(b)-[r]-(c) RETURN a":                nil,
		"MATCH (a)-[r]-(b) MATCH (a)-[r]-(c) RETURN a":                          nil,
		"MATCH (a)-[r]-(b) WHERE EXISTS { (c)-[r]-(d) } RETURN a":               nil,
		"MATCH (a)-[r]-(b WHERE EXISTS { (c)-[r]-(d) }) RETURN a":               nil,
		"MATCH (a)-[r]-(b)-[R]-()-[]-()-[]-(c) RETURN a":                        nil,
	} {
		var got []string
		for _, warning := range RepeatedRelationshipWarnings(mustParse(t, "CYPHER 25 "+query)) {
			status := warning.(map[string]any)
			text := strings.TrimPrefix(status["status_description"].(string), "warn: repeated relationship pattern variable. ")
			variable, pattern, _ := strings.Cut(strings.TrimSuffix(text, "', which leads to no results."), " is repeated in '")
			variable = strings.Trim(variable, "`")
			description := "A relationship is referenced more than once in the query, which leads to no results because relationships must not occur more than once in each result. (Relationship `" + variable + "` was repeated)"
			if status["description"] == "A variable-length relationship variable is bound more than once, which leads to no results because relationships must not occur more than once in each result. (the repeated variable-length relationship is: "+variable+")" {
				variable += "*"
			} else if status["description"] != description {
				t.Errorf("%s: description %q", query, status["description"])
			}
			position := status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)
			got = append(got, fmt.Sprint(position["offset"], " ", variable, " ", pattern))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}
