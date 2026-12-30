package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryNeedsAllItsParameters(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN $zz, $yy, $aa, $zz AS w":            "zz, yy, aa",
		"RETURN $`a b` AS a":                        "a b",
		"RETURN $1 AS a, $given AS b":               "1",
		"MATCH (n:Missing {v: $p.v}) RETURN n":      "p",
		"MATCH (n:Missing) WHERE n.v = $p RETURN n": "p",
		"MATCH (n:$($a)) SET n:$($b) RETURN n":      "a, b",
		"CYPHER 25 MATCH (n:$any($a)) RETURN n":     "a",
		"RETURN 1 AS a UNION RETURN $b AS a":        "b",
		"CALL { RETURN $a AS a } RETURN a, $b AS b": "a, b",
		"CALL db.index.fulltext.queryNodes":         "indexName, queryString",
	} {
		_, err := ExecParams(graph.New(), mustParse(t, query), Params{"given": nil})
		if !errors.As(err, new(*MissingParameterError)) || err.Error() != "cypher: Expected parameter(s): "+want {
			t.Errorf("%s: got %v, want the missing parameters %s", query, err, want)
		}
	}
}

func TestExplainReportsMissingParameters(t *testing.T) {
	query := mustParse(t, "EXPLAIN RETURN $zz, $given, $yy, $aa")
	if _, err := Exec(graph.New(), query); err != nil {
		t.Fatal(err)
	}
	warnings := MissingParameterWarnings(query, Params{"given": 1})
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want 1", len(warnings))
	}
	status := warnings[0].(map[string]any)
	want := "warn: parameter missing. The query plan cannot be cached and is not executable without 'EXPLAIN' " +
		"due to the undefined parameter(s) $`zz`, $`yy` and $`aa`. Provide the parameter(s)."
	if status["gql_status"] != "01N60" || status["status_description"] != want {
		t.Errorf("got %v", status)
	}
	for _, text := range []string{"RETURN $zz", "EXPLAIN RETURN $given"} {
		if warnings := MissingParameterWarnings(mustParse(t, text), Params{"given": 1}); len(warnings) != 0 {
			t.Errorf("%s: got %v, want no warning", text, warnings)
		}
	}
}
