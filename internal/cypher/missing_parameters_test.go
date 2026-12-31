package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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

func TestMissingParameterStatus(t *testing.T) {
	for _, test := range []struct {
		query  string
		params Params
		want   string
	}{
		{"RETURN $p", nil, "Expected $`p`, but got nothing."},
		{"RETURN $p", Params{TransactionTimeParam: 1}, "Expected $`p`, but got nothing."},
		{"RETURN $q, $p, $r", Params{"r": 1}, "Expected $`q` and $`p`, but got $`r`."},
		{"CALL db.createLabel", Params{"c": 1, "b": 2, "a": 3}, "Expected $`newLabel`, but got $`a`, $`b` and $`c`."},
	} {
		_, err := ExecParams(graph.New(), mustParse(t, test.query), test.params)
		status := gqlstatus.Of(err)
		if status == nil || status.Cause == nil || status.Cause.Code != "42N81" || !strings.HasSuffix(status.Cause.Description(), test.want) {
			t.Errorf("%s: %v, %+v, want %q", test.query, err, status, test.want)
		}
	}
}
