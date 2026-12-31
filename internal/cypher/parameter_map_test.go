package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestParameterMapOutsideCreate(t *testing.T) {
	for query, clause := range map[string]string{
		"MATCH (n:A ^$p) RETURN m":                   "MATCH",
		"MATCH (n)-[r:A* ^$p]->() RETURN n":          "MATCH",
		"RETURN m MATCH (n ^$p) RETURN n":            "MATCH",
		"MATCH (n) WHERE (n ^$p)-->() RETURN n":      "MATCH",
		"MATCH (n) RETURN [(n)-[^$p]->() | 1]":       "MATCH",
		"MATCH (n) RETURN COUNT { (n ^$p) }":         "MATCH",
		"CREATE (n {a: COUNT { (m ^$p) }}) RETURN 1": "MATCH",
		"MERGE (n ^$p)-[r:A $q]->(m) RETURN n":       "MERGE",
		"MERGE (n {a: COUNT { (m ^$p) }}) RETURN 1":  "MATCH",
		"FOREACH (x IN [1] | MERGE (n ^$p))":         "MERGE",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		_, err := Parse(query)
		if err == nil {
			t.Errorf("%s: no error", query)
			continue
		}
		_, place := ErrorPlace(err, query)
		want := "Parameter maps cannot be used in `" + clause + "` patterns (use a literal map instead, e.g. `{id: $p.id}`)"
		if !strings.Contains(err.Error(), want) || place["offset"] != int64(offset) {
			t.Errorf("%s: got %q at %v, want %q at %d", query, err, place["offset"], want, offset)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != "42N32" {
			t.Errorf("%s: got the status %+v, want 42N32", query, status)
		}
	}
	// What cannot be read is reported first.
	if _, err := Parse("MATCH (n $p {a: 1}) RETURN n"); err == nil || !strings.Contains(err.Error(), "Invalid input '{'") {
		t.Errorf("a parameter before a map: got %v", err)
	}
	for _, query := range []string{"RETURN ($p)", "RETURN [($p)]", "RETURN [($p), 1 IN ($p)]", "RETURN ($p) + 1"} {
		if _, err := Parse(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
