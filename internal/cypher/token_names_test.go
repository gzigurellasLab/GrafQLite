package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestInvalidTokenNamesInQueryText(t *testing.T) {
	const empty = "'' is not a valid token name. Token names cannot be empty or contain any null-bytes."
	for query, want := range map[string]struct {
		column int
		kind   string
	}{
		"CREATE (n:``)":                  {11, "label"},
		"MATCH (n:A|``) RETURN n":        {11, "label"}, // at the operator
		"MATCH (n:!``) RETURN n":         {10, "label"},
		"MATCH (n:(A|B)&``) RETURN n":    {15, "label"},
		"CREATE (n:A:``)":                {12, "label"},
		"MATCH (n) WHERE n:`` RETURN n":  {19, "label"},
		"MATCH (n) SET n.a = 1, n:``":    {24, "label"}, // at the variable
		"MATCH (n) REMOVE n:A:``":        {18, "label"},
		"MATCH (n) SET n:$('')":          {15, "label"},
		"MATCH (n) SET n:A CREATE (:``)": {28, "label"},
		"CREATE (n:$(''))":               {11, "label"},
		"CREATE (n:$(['A', '']))":        {11, "label"},
		"MATCH (n:$any([''])) RETURN n":  {10, "label"},
		"CREATE ()-[r:$('')]->()":        {14, "relationship type"},
		"MATCH ()-[r:A|``]->() RETURN r": {14, "relationship type"},
		"MERGE ()-[:``]->()":             {12, "relationship type"},
		"MATCH ()-[:R]->(n:``) RETURN n": {19, "label"},
		"CREATE (n {a: 1, ``: 2})":       {18, "property key"},
		"MATCH (n) RETURN n.``":          {20, "property key"},
		"MATCH (n) RETURN n {.``}":       {22, "property key"},
		"MATCH (n) SET n.`` = 1":         {17, "property key"},
		"MATCH (n) SET n[''] = 1":        {15, "property key"},
		"MATCH (n) REMOVE n['']":         {18, "property key"},
	} {
		err := runErr(t, graph.New(), query)
		status := gqlstatus.Of(err)
		if err.Error() != "cypher: "+empty || status == nil || status.Cause == nil || status.Cause.Code != "42I11" {
			t.Errorf("%s: %v, %+v", query, err, status)
			continue
		}
		if _, position := ErrorPlace(err, query); position["column"] != int64(want.column) {
			t.Errorf("%s: at %v, want column %d", query, position, want.column)
		}
		if text := "error: syntax error or access rule violation - invalid name. A " + want.kind + " name cannot be empty or contain any null-bytes: ''."; status.Cause.Description() != text {
			t.Errorf("%s: %q, want %q", query, status.Cause.Description(), text)
		}
	}
}

func TestComputedTokenNames(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A)-[:R]->(:B)")
	for _, query := range []string{
		"CREATE (n:$('' + ''))",
		"CREATE (n:$(['A', '' + '']))",
		"CREATE ()-[:$('' + '')]->()",
		"MATCH (n:A) SET n:$('' + '')",
		"MATCH (n:A) REMOVE n:$('' + '')",
		"MATCH (n:$('' + '')) RETURN n",
		"MATCH ()-[r:$('' + '')]->() RETURN r",
	} {
		if err := runErr(t, g, query); !errors.As(err, new(*TokenNameError)) {
			t.Errorf("%s: %v", query, err)
		}
	}
	for query, want := range map[string]string{
		"CREATE (n:$(toString(null)))":                   "Expected node label to be a string or list of strings.",
		"CREATE (n:$(['A', toString(null)]))":            "Expected node label to be a string or list of strings.",
		"CREATE ()-[:$(toString(null))]->()":             "Expected relationship type to be a string or list of strings.",
		"MATCH ()-[r:$(toString(null))]->() RETURN r":    "Expected relationship type to be a string or list of strings.",
		"UNWIND [1] AS x MATCH (n:A) SET n:$(head([x]))": "Expected node label to be a string or list of strings.",
	} {
		err := runErr(t, g, query)
		if err.Error() != "cypher: "+want || !errors.As(err, new(*TypeError)) {
			t.Errorf("%s: %v", query, err)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != "22N01" {
			t.Errorf("%s: %+v", query, status)
		}
	}
}
